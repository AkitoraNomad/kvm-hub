package hid

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/godbus/dbus/v5"
)

// The application-specific BlueZ agent is only registered during Device1.Pair.
// The board displays a fresh passkey on its wired port. Do not expose this
// value in the GUI, the command line, or MCP logs.
type pairingAgent struct {
	ctx    context.Context
	owner  string
	device dbus.ObjectPath
	uart   Device
}

func (*pairingAgent) Release() *dbus.Error { return nil }
func (*pairingAgent) Cancel() *dbus.Error  { return nil }
func (a *pairingAgent) RequestPasskey(sender dbus.Sender, device dbus.ObjectPath) (uint32, *dbus.Error) {
	reject := dbus.NewError(bluez+".Error.Rejected", []any{"no active wired pairing for this device"})
	if string(sender) != a.owner || device != a.device {
		return 0, reject
	}
	// The central may ask before the peripheral's SMP callback runs.
	for i := 0; i < 40 && a.ctx.Err() == nil; i++ {
		s, err := a.uart.Command("BT PASSKEY")
		if err == nil {
			code, found := strings.CutPrefix(s, "OK PASSKEY=")
			key, err := strconv.ParseUint(code, 10, 32)
			if found && len(code) == 6 && err == nil && a.ctx.Err() == nil {
				return uint32(key), nil
			}
			break
		}
		if err != ProtocolError("ERR WAIT") {
			break
		}
		select {
		case <-a.ctx.Done():
			return 0, reject
		case <-time.After(100 * time.Millisecond):
		}
	}
	return 0, reject
}

func discover(ctx context.Context, bus *dbus.Conn, addr string) (dbus.ObjectPath, error) {
	all, err := managed(ctx, bus)
	if err != nil {
		return "", err
	}
	if all.device(addr, true) != "" {
		return "", errors.New("board already paired in BlueZ; check both bond records before pairing again")
	}
	var adapter dbus.ObjectPath
	for path, interfaces := range all {
		if interfaces[adapterIF]["Powered"].Value() == true {
			if adapter != "" {
				return "", errors.New("select a single powered Bluetooth adapter")
			}
			adapter = path
		}
	}
	if adapter == "" {
		return "", errors.New("no powered Bluetooth adapter")
	}
	obj := bus.Object(bluez, adapter)
	if err = obj.CallWithContext(ctx, adapterIF+".StartDiscovery", 0).Err; err != nil {
		return "", err
	}
	defer obj.Call(adapterIF+".StopDiscovery", dbus.FlagNoReplyExpected)
	for {
		all, err = managed(ctx, bus)
		if err != nil {
			return "", err
		}
		if dev := all.device(addr, false); dev != "" {
			return dev, nil
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
}

func PairBLE(parent context.Context, uart *Bridge) (string, error) {
	ctx, cancel := context.WithTimeout(parent, 60*time.Second)
	defer cancel()
	bus, err := dbus.ConnectSystemBus()
	if err != nil {
		return "", err
	}
	defer bus.Close()
	var owner string
	if err = bus.BusObject().CallWithContext(ctx, "org.freedesktop.DBus.GetNameOwner", 0, bluez).Store(&owner); err != nil {
		return "", fmt.Errorf("BlueZ: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	line, err := uart.Command("BT PAIR 60")
	if err != nil {
		return "", fmt.Errorf("open BLE pairing window: %w", err)
	}
	defer uart.Command("BT CANCEL")
	addr, err := address(strings.TrimPrefix(line, "OK ADDR="))
	if err != nil {
		return "", err
	}
	dev, err := discover(ctx, bus, addr)
	if err != nil {
		return "", fmt.Errorf("discover %s: %w", addr, err)
	}
	const path = dbus.ObjectPath("/io/kvmhub/agent")
	agent := &pairingAgent{ctx: ctx, owner: owner, device: dev, uart: uart}
	if err = bus.Export(agent, path, bluez+".Agent1"); err != nil {
		return "", err
	}
	mgr := bus.Object(bluez, "/org/bluez")
	if err = mgr.CallWithContext(ctx, bluez+".AgentManager1.RegisterAgent", 0, path, "KeyboardOnly").Err; err != nil {
		return "", err
	}
	defer mgr.Call(bluez+".AgentManager1.UnregisterAgent", dbus.FlagNoReplyExpected, path)
	obj := bus.Object(bluez, dev)
	if err = obj.CallWithContext(ctx, deviceIF+".Pair", 0).Err; err != nil {
		if ctx.Err() != nil {
			obj.Call(deviceIF+".CancelPairing", dbus.FlagNoReplyExpected)
		}
		return "", fmt.Errorf("BlueZ pair: %w", err)
	}
	for ctx.Err() == nil {
		status, err := uart.Command("BT STATUS")
		if err != nil {
			return "", err
		}
		if strings.Contains(status, " BONDED=1 ") {
			return BLEPrefix + addr, nil
		}
		select {
		case <-ctx.Done():
		case <-time.After(150 * time.Millisecond):
		}
	}
	return "", errors.New("board did not confirm BLE bond")
}
