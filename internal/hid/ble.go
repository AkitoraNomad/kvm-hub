package hid

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/godbus/dbus/v5"
)

// BLE transports exactly the same command/reply pairs as the serial bridge.
// A new random session and monotonic request number fence late notifications.
const (
	BLEPrefix    = "ble://"
	serviceUUID  = "e12b1000-f2c5-4b28-9cd8-925e35cfe617"
	commandUUID  = "e12b1001-f2c5-4b28-9cd8-925e35cfe617"
	bluez        = "org.bluez"
	adapterIF    = bluez + ".Adapter1"
	deviceIF     = bluez + ".Device1"
	charIF       = bluez + ".GattCharacteristic1"
	propertiesIF = "org.freedesktop.DBus.Properties"
)

type Connection interface {
	Device
	Close()
}

func OpenDevice(port string) (Connection, error) {
	if strings.HasPrefix(port, GadgetPrefix) || port == "hidg" {
		return OpenGadget(port)
	}
	if !strings.HasPrefix(port, BLEPrefix) {
		return Open(port)
	}
	addr, err := address(strings.TrimPrefix(port, BLEPrefix))
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return openBLE(ctx, addr)
}

func address(s string) (string, error) {
	mac, err := net.ParseMAC(s)
	if err != nil || len(mac) != 6 || !strings.EqualFold(mac.String(), s) {
		return "", errors.New("expected BLE address AA:BB:CC:DD:EE:FF")
	}
	return strings.ToUpper(mac.String()), nil
}

type objects map[dbus.ObjectPath]map[string]map[string]dbus.Variant

func managed(ctx context.Context, bus *dbus.Conn) (objects, error) {
	var all objects
	err := bus.Object(bluez, "/").CallWithContext(ctx, "org.freedesktop.DBus.ObjectManager.GetManagedObjects", 0).Store(&all)
	return all, err
}

func (all objects) device(addr string, paired bool) dbus.ObjectPath {
	for path, interfaces := range all {
		d := interfaces[deviceIF]
		if d["Address"].Value() == addr && (!paired || d["Paired"].Value() == true) && all[pathOf(d["Adapter"])][adapterIF]["Powered"].Value() == true {
			return path
		}
	}
	return ""
}
func pathOf(v dbus.Variant) dbus.ObjectPath { p, _ := v.Value().(dbus.ObjectPath); return p }

func (all objects) characteristic(device dbus.ObjectPath) dbus.ObjectPath {
	for path, interfaces := range all {
		c := interfaces[charIF]
		if c["UUID"].Value() != commandUUID {
			continue
		}
		svc := all[pathOf(c["Service"])][bluez+".GattService1"]
		if svc["UUID"].Value() == serviceUUID && pathOf(svc["Device"]) == device {
			return path
		}
	}
	return ""
}

func BLEPorts() []string {
	bus, err := dbus.ConnectSystemBus()
	if err != nil {
		return nil
	}
	defer bus.Close()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	all, err := managed(ctx, bus)
	if err != nil {
		return nil
	}
	var ports []string
	for _, interfaces := range all {
		d := interfaces[deviceIF]
		if d["Paired"].Value() != true {
			continue
		}
		uuids, _ := d["UUIDs"].Value().([]string)
		for _, uuid := range uuids {
			if uuid == serviceUUID {
				if a, ok := d["Address"].Value().(string); ok {
					ports = append(ports, BLEPrefix+a)
				}
				break
			}
		}
	}
	return ports
}

type bleBridge struct {
	mu      sync.Mutex
	bus     *dbus.Conn
	char    dbus.ObjectPath
	device  dbus.ObjectPath
	signals chan *dbus.Signal
	session uint32
	seq     uint32
}

func openBLE(ctx context.Context, addr string) (*bleBridge, error) {
	bus, err := dbus.ConnectSystemBus()
	if err != nil {
		return nil, err
	}
	b := &bleBridge{bus: bus, signals: make(chan *dbus.Signal, 32)}
	success := false
	defer func() {
		if !success {
			b.close()
		}
	}()
	all, err := managed(ctx, bus)
	if err != nil {
		return nil, err
	}
	b.device = all.device(addr, true)
	if b.device == "" {
		return nil, errors.New("paired board unavailable, check BlueZ and pair over serial first")
	}
	if all[b.device][deviceIF]["Connected"].Value() != true {
		if err = bus.Object(bluez, b.device).CallWithContext(ctx, deviceIF+".Connect", 0).Err; err != nil {
			return nil, fmt.Errorf("BLE connect: %w", err)
		}
	}
	for {
		all, err = managed(ctx, bus)
		if err != nil {
			return nil, err
		}
		if all[b.device][deviceIF]["ServicesResolved"].Value() == true {
			b.char = all.characteristic(b.device)
			if b.char == "" {
				return nil, errors.New("missing KVM BLE service")
			}
			break
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
	bus.Signal(b.signals)
	if err = bus.AddMatchSignalContext(ctx, dbus.WithMatchSender(bluez), dbus.WithMatchPathNamespace(b.device), dbus.WithMatchInterface(propertiesIF), dbus.WithMatchMember("PropertiesChanged")); err != nil {
		return nil, err
	}
	if err = bus.Object(bluez, b.char).CallWithContext(ctx, charIF+".StartNotify", 0).Err; err != nil {
		return nil, fmt.Errorf("BLE subscribe: %w", err)
	}
	// No fragmentation: a short MTU must fail before any input is sent.
	if mtu, ok := all[b.char][charIF]["MTU"].Value().(uint16); ok && mtu < 139 {
		return nil, fmt.Errorf("BLE ATT MTU %d too small (need 139)", mtu)
	}
	var nonce [4]byte
	rand.Read(nonce[:])
	b.session = binary.LittleEndian.Uint32(nonce[:]) | 1
	if r, err := b.Command("OPEN"); err != nil {
		return nil, fmt.Errorf("BLE handshake: %w", err)
	} else if r != "OK" {
		return nil, errors.New("unexpected BLE handshake")
	}
	success = true
	return b, nil
}

func (b *bleBridge) Close() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.bus != nil && b.session != 0 {
		ctx, cancel := context.WithTimeout(context.Background(), 350*time.Millisecond)
		defer cancel()
		_, _ = b.exchange(ctx, "CLOSE")
	}
	b.close()
}

func (b *bleBridge) close() {
	if b.bus != nil {
		// Closing the private bus connection drops our notification subscription
		// and the device's input lease. Leave other BlueZ devices alone.
		b.bus.Close()
		b.bus = nil
	}
}

func (b *bleBridge) Command(cmd string) (string, error) {
	if err := Validate(cmd); err != nil {
		return "", err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.bus == nil {
		return "", os.ErrClosed
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	reply, err := b.exchange(ctx, cmd)
	if err != nil {
		var pe ProtocolError
		if !errors.As(err, &pe) || pe == "ERR SESSION" {
			b.close()
			return "", fmt.Errorf("BLE delivery unknown, reconnect before continuing: %w", err)
		}
	}
	return reply, err
}

func (b *bleBridge) exchange(ctx context.Context, cmd string) (string, error) {
	b.seq++
	packet := make([]byte, 8+len(cmd))
	binary.LittleEndian.PutUint32(packet, b.session)
	binary.LittleEndian.PutUint32(packet[4:], b.seq)
	copy(packet[8:], cmd)
	opts := map[string]dbus.Variant{"type": dbus.MakeVariant("request")}
	if err := b.bus.Object(bluez, b.char).CallWithContext(ctx, charIF+".WriteValue", 0, packet, opts).Err; err != nil {
		return "", err
	}
	return b.response(ctx, packet[:8])
}

func (b *bleBridge) response(ctx context.Context, header []byte) (string, error) {
	for {
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case s := <-b.signals:
			if s == nil {
				return "", os.ErrClosed
			}
			if s.Name != propertiesIF+".PropertiesChanged" || len(s.Body) < 2 {
				continue
			}
			props, _ := s.Body[1].(map[string]dbus.Variant)
			if s.Path == b.device && props["Connected"].Value() == false {
				return "", errors.New("BLE disconnected")
			}
			if s.Path != b.char || s.Body[0] != charIF {
				continue
			}
			if props["Notifying"].Value() == false {
				return "", errors.New("BLE notifications stopped")
			}
			value, _ := props["Value"].Value().([]byte)
			if len(value) < 8 || !bytes.Equal(value[:8], header) {
				continue
			}
			line := string(value[8:])
			if strings.HasPrefix(line, "ERR ") {
				return "", ProtocolError(line)
			}
			if line == "OK" || strings.HasPrefix(line, "OK ") {
				return line, nil
			}
			return "", errors.New("invalid BLE reply")
		}
	}
}
