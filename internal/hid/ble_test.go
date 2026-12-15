package hid

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
	"golang.org/x/sys/unix"
)

const (
	boardAddr   = "AA:BB:CC:DD:EE:FF"
	adapterPath = dbus.ObjectPath("/org/bluez/hci0")
	devicePath  = adapterPath + "/dev_AA_BB_CC_DD_EE_FF"
	servicePath = devicePath + "/service0010"
	charPath    = servicePath + "/char0011"
)

// Use a private D-Bus daemon, not the user's Bluetooth service.
type testBlueZ struct {
	bus    *dbus.Conn
	paired atomic.Bool
	seq    atomic.Uint32
	closed atomic.Bool
}

func (f *testBlueZ) GetManagedObjects() (objects, *dbus.Error) {
	return objects{
		adapterPath: {adapterIF: {"Powered": dbus.MakeVariant(true)}},
		devicePath:  {deviceIF: {"Adapter": dbus.MakeVariant(adapterPath), "Address": dbus.MakeVariant(boardAddr), "Paired": dbus.MakeVariant(f.paired.Load()), "Connected": dbus.MakeVariant(true), "ServicesResolved": dbus.MakeVariant(true), "UUIDs": dbus.MakeVariant([]string{serviceUUID})}},
		servicePath: {bluez + ".GattService1": {"UUID": dbus.MakeVariant(serviceUUID), "Device": dbus.MakeVariant(devicePath)}},
		charPath:    {charIF: {"UUID": dbus.MakeVariant(commandUUID), "Service": dbus.MakeVariant(servicePath)}},
	}, nil
}
func (*testBlueZ) StartDiscovery() *dbus.Error { return nil }
func (*testBlueZ) StopDiscovery() *dbus.Error  { return nil }
func (*testBlueZ) StartNotify() *dbus.Error    { return nil }
func (*testBlueZ) RegisterAgent(path dbus.ObjectPath, capability string) *dbus.Error {
	if path != "/io/kvmhub/agent" || capability != "KeyboardOnly" {
		return dbus.MakeFailedError(errors.New("wrong agent"))
	}
	return nil
}
func (*testBlueZ) UnregisterAgent(dbus.ObjectPath) *dbus.Error { return nil }
func (f *testBlueZ) Pair(sender dbus.Sender) *dbus.Error {
	var pin uint32
	if err := f.bus.Object(string(sender), "/io/kvmhub/agent").Call(bluez+".Agent1.RequestPasskey", 0, devicePath).Store(&pin); err != nil {
		return dbus.MakeFailedError(err)
	}
	if pin != 1234 {
		return dbus.MakeFailedError(errors.New("incorrect passkey"))
	}
	f.paired.Store(true)
	return nil
}
func (f *testBlueZ) WriteValue(data []byte, opts map[string]dbus.Variant) *dbus.Error {
	if len(data) < 9 || opts["type"].Value() != "request" || binary.LittleEndian.Uint32(data[4:]) != f.seq.Add(1) {
		return dbus.MakeFailedError(errors.New("invalid request"))
	}
	line := "OK"
	switch string(data[8:]) {
	case "OPEN":
	case "PING":
		line = "OK PONG"
	case "STATUS":
		line = "OK " + (Status{USB: 1, X: -1, Y: -1}).String()
	case "CLOSE":
		f.closed.Store(true)
	default:
		line = "ERR SYNTAX"
	}
	// Stale notifications must never acknowledge a different request.
	for _, msg := range [][]byte{append(make([]byte, 8), "ERR STALE"...), append(data[:8:8], line...)} {
		if err := f.bus.Emit(charPath, propertiesIF+".PropertiesChanged", charIF, map[string]dbus.Variant{"Value": dbus.MakeVariant(msg)}, []string{}); err != nil {
			return dbus.MakeFailedError(err)
		}
	}
	return nil
}

func TestBLEPairedTransport(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	path, err := exec.LookPath("dbus-daemon")
	if err != nil {
		t.Skip(err)
	}
	daemon := exec.Command(path, "--session", "--nofork", "--print-address=1")
	r, err := daemon.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	daemon.Stderr = os.Stderr
	if err = daemon.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { daemon.Process.Kill(); daemon.Wait() }()
	scan := bufio.NewScanner(r)
	if !scan.Scan() || scan.Text() == "" {
		t.Fatal("could not start private D-Bus")
	}
	t.Setenv("DBUS_SYSTEM_BUS_ADDRESS", scan.Text())
	bus, err := dbus.ConnectSystemBus()
	if err != nil {
		t.Fatal(err)
	}
	defer bus.Close()
	f := &testBlueZ{bus: bus}
	if _, err = bus.RequestName(bluez, dbus.NameFlagDoNotQueue); err != nil {
		t.Fatal(err)
	}
	for path, iface := range map[dbus.ObjectPath]string{"/": "org.freedesktop.DBus.ObjectManager", "/org/bluez": bluez + ".AgentManager1", adapterPath: adapterIF, devicePath: deviceIF, charPath: charIF} {
		if err = bus.Export(f, path, iface); err != nil {
			t.Fatal(err)
		}
	}
	if b, err := OpenDevice(BLEPrefix + boardAddr); err == nil {
		b.Close()
		t.Fatal("unpaired board accepted")
	}
	fd, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	uart := &Bridge{fd: fd[0]}
	defer uart.Close()
	peer := os.NewFile(uintptr(fd[1]), "pairing")
	defer peer.Close()
	var windows atomic.Int32
	cancelled := make(chan struct{})
	go func() {
		lines := bufio.NewScanner(peer)
		for lines.Scan() {
			switch lines.Text() {
			case "BT PAIR 60":
				if windows.Add(1) > 1 {
					fmt.Fprintln(peer, "ERR BUSY")
					continue
				}
				fmt.Fprintln(peer, "OK ADDR="+boardAddr)
			case "BT PASSKEY":
				fmt.Fprintln(peer, "OK PASSKEY=001234")
			case "BT STATUS":
				if f.paired.Load() {
					fmt.Fprintln(peer, "OK ADDR="+boardAddr+" ON=1 BONDED=1 PAIR=0 LINK=1")
				} else {
					fmt.Fprintln(peer, "OK ADDR="+boardAddr+" ON=0 BONDED=0 PAIR=0 LINK=0")
				}
			case "BT CANCEL":
				fmt.Fprintln(peer, "OK")
				select {
				case <-cancelled:
					t.Error("unexpected BT CANCEL")
				default:
					close(cancelled)
				}
			default:
				fmt.Fprintln(peer, "ERR SYNTAX")
			}
		}
	}()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	port, existing, err := PairBLE(ctx, uart)
	if err != nil || existing || port != BLEPrefix+boardAddr {
		t.Fatal(port, err)
	}
	select {
	case <-cancelled:
	case <-ctx.Done():
		t.Fatal("pairing window not closed")
	}
	again, existing, err := PairBLE(ctx, uart)
	if err != nil || !existing || again != port || windows.Load() != 1 {
		t.Fatal("expected reuse without another pairing window", again, existing, err)
	}
	if ports := BLEPorts(); len(ports) != 1 || ports[0] != port {
		t.Fatal(ports)
	}
	b, err := OpenDevice(port)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	if s, err := ReadStatus(b); err != nil || !s.Released() || s.USB != 1 {
		t.Fatal(s, err)
	}
	if _, err := b.Command("bad"); err != ProtocolError("ERR SYNTAX") {
		t.Fatal(err)
	}
	if reply, err := b.Command("PING"); err != nil || reply != "OK PONG" {
		t.Fatal(reply, err)
	}
	b.Close()
	if !f.closed.Load() || f.seq.Load() != 5 {
		t.Fatal("unexpected dispatch count", f.seq.Load())
	}
	if _, err := b.Command("PING"); !errors.Is(err, os.ErrClosed) {
		t.Fatal(err)
	}
}

func TestPairingPlan(t *testing.T) {
	for _, tc := range []struct {
		name             string
		board            radioStatus
		paired, existing bool
		message          string
	}{
		{"first", radioStatus{}, false, false, ""},
		{"connected", radioStatus{on: true, bonded: true, linked: true}, true, true, ""},
		{"disconnected", radioStatus{on: true, bonded: true}, true, true, ""},
		{"board only", radioStatus{on: true, bonded: true}, false, false, "开发板已有绑定"},
		{"host only", radioStatus{on: true}, true, false, "仅本机"},
		{"disabled", radioStatus{bonded: true}, true, false, "BT ON"},
		{"in progress", radioStatus{on: true, pairing: true, linked: true}, false, false, "配对窗口已开启"},
		{"other connection", radioStatus{on: true, linked: true}, false, false, "已有蓝牙连接"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := new(testBlueZ)
			f.paired.Store(tc.paired)
			all, _ := f.GetManagedObjects()
			tc.board.addr = boardAddr
			adapter, existing, err := pairingPlan(tc.board, all)
			if tc.message != "" {
				if err == nil || !strings.Contains(err.Error(), tc.message) {
					t.Fatal("expected", tc.message, "got", err)
				}
			} else if err != nil || adapter != adapterPath || existing != tc.existing {
				t.Fatal(adapter, existing, err)
			}
		})
	}
}

func TestPairingWithoutLocalBond(t *testing.T) {
	f := new(testBlueZ)
	f.paired.Store(true)
	all, _ := f.GetManagedObjects()
	all[devicePath][deviceIF]["Bonded"] = dbus.MakeVariant(false)
	if _, existing, err := pairingPlan(radioStatus{addr: boardAddr, on: true, bonded: true}, all); existing || err == nil {
		t.Fatal("missing local key was treated as a usable bond")
	}
}

func TestBLEGuards(t *testing.T) {
	for _, s := range []string{"", "../dev", "ff:00", "00:00:00:00:00:00:00:00"} {
		if _, err := address(s); err == nil {
			t.Fatal("invalid address accepted", s)
		}
	}
	a := &pairingAgent{ctx: t.Context(), owner: ":1.7", device: devicePath}
	if _, err := a.RequestPasskey(":1.8", devicePath); err == nil {
		t.Fatal("unexpected sender")
	}
	if _, err := a.RequestPasskey(":1.7", "/other"); err == nil {
		t.Fatal("unexpected device")
	}
	b := bleBridge{signals: make(chan *dbus.Signal, 1), device: devicePath}
	b.signals <- &dbus.Signal{Path: devicePath, Name: propertiesIF + ".PropertiesChanged", Body: []any{deviceIF, map[string]dbus.Variant{"Connected": dbus.MakeVariant(false)}}}
	if _, err := b.response(t.Context(), nil); err == nil {
		t.Fatal("expected disconnection")
	}
}
