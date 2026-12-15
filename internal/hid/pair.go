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

type radioStatus struct {
	addr                        string
	on, bonded, pairing, linked bool
}

func readRadioStatus(uart Device) (radioStatus, error) {
	line, err := uart.Command("BT STATUS")
	if err != nil {
		return radioStatus{}, fmt.Errorf("BT STATUS: %w", err)
	}
	var addr string
	var on, bonded, pairing, linked uint8
	const format = "OK ADDR=%s ON=%d BONDED=%d PAIR=%d LINK=%d"
	n, err := fmt.Sscanf(line, format, &addr, &on, &bonded, &pairing, &linked)
	if err != nil || n != 5 || max(on, bonded, pairing, linked) > 1 ||
		line != fmt.Sprintf(format, addr, on, bonded, pairing, linked) {
		return radioStatus{}, errors.New("invalid BT STATUS")
	}
	addr, err = address(addr)
	if err != nil {
		return radioStatus{}, err
	}
	return radioStatus{addr, on == 1, bonded == 1, pairing == 1, linked == 1}, nil
}

// Check both ends before starting discovery. Never erase a bond or close
// another caller's pairing window to recover from mismatched records.
func pairingPlan(s radioStatus, all objects) (adapter dbus.ObjectPath, existing bool, err error) {
	for path, interfaces := range all {
		if interfaces[adapterIF]["Powered"].Value() == true {
			if adapter != "" {
				return "", false, errors.New("请仅启用一个蓝牙适配器后重试")
			}
			adapter = path
		}
	}
	if adapter == "" {
		return "", false, errors.New("请先开启本机蓝牙")
	}
	dev := all.device(s.addr, true)
	switch {
	case s.bonded && dev == "":
		return "", false, errors.New("开发板已有绑定，本机当前适配器无配对记录。请检查原适配器，或按 BLE.md 重新配对")
	case s.bonded && all[dev][deviceIF]["Bonded"].Value() == false:
		return "", false, errors.New("本机未保存蓝牙绑定密钥，请按 BLE.md 检查两端记录后重新配对")
	case s.bonded && !s.on:
		return "", false, errors.New("已配对，开发板蓝牙已关闭。请通过串口执行 BT ON 后重试")
	case s.bonded:
		return adapter, true, nil
	case s.pairing:
		return "", false, errors.New("开发板配对窗口已开启，请等待本次配对完成或超时")
	case s.linked:
		return "", false, errors.New("开发板已有蓝牙连接，请先断开该连接再配对")
	case dev != "":
		return "", false, errors.New("仅本机保留了配对记录，请在系统蓝牙设置中移除 " + s.addr + " 后重新配对")
	}
	return adapter, false, nil
}

func discover(ctx context.Context, bus *dbus.Conn, adapter dbus.ObjectPath, addr string) (dbus.ObjectPath, error) {
	obj := bus.Object(bluez, adapter)
	if err := obj.CallWithContext(ctx, adapterIF+".StartDiscovery", 0).Err; err != nil {
		return "", err
	}
	defer obj.Call(adapterIF+".StopDiscovery", dbus.FlagNoReplyExpected)
	for {
		all, err := managed(ctx, bus)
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

func PairBLE(parent context.Context, uart *Bridge) (port string, existing bool, err error) {
	ctx, cancel := context.WithTimeout(parent, 60*time.Second)
	defer cancel()
	bus, err := dbus.ConnectSystemBus()
	if err != nil {
		return "", false, err
	}
	defer bus.Close()
	var owner string
	if err = bus.BusObject().CallWithContext(ctx, "org.freedesktop.DBus.GetNameOwner", 0, bluez).Store(&owner); err != nil {
		return "", false, fmt.Errorf("BlueZ: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return "", false, err
	}
	state, err := readRadioStatus(uart)
	if err != nil {
		return "", false, err
	}
	all, err := managed(ctx, bus)
	if err != nil {
		return "", false, err
	}
	adapter, existing, err := pairingPlan(state, all)
	if err != nil {
		return "", false, err
	}
	if !existing {
		if err := pairNew(ctx, uart, bus, adapter, owner, state.addr); err != nil {
			return "", false, err
		}
	}
	return BLEPrefix + state.addr, existing, nil
}

func pairNew(ctx context.Context, uart *Bridge, bus *dbus.Conn, adapter dbus.ObjectPath, owner, addr string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	line, err := uart.Command("BT PAIR 60")
	if errors.Is(err, ProtocolError("ERR BUSY")) {
		return errors.New("开发板绑定或连接状态已变化，请再次点击配对以核对状态")
	}
	if err != nil {
		return fmt.Errorf("open BLE pairing window: %w", err)
	}
	defer uart.Command("BT CANCEL")
	if line != "OK ADDR="+addr {
		return errors.New("unexpected BLE pairing address")
	}
	dev, err := discover(ctx, bus, adapter, addr)
	if err != nil {
		return fmt.Errorf("discover %s: %w", addr, err)
	}
	const path = dbus.ObjectPath("/io/kvmhub/agent")
	agent := &pairingAgent{ctx: ctx, owner: owner, device: dev, uart: uart}
	if err = bus.Export(agent, path, bluez+".Agent1"); err != nil {
		return err
	}
	mgr := bus.Object(bluez, "/org/bluez")
	if err = mgr.CallWithContext(ctx, bluez+".AgentManager1.RegisterAgent", 0, path, "KeyboardOnly").Err; err != nil {
		return err
	}
	defer mgr.Call(bluez+".AgentManager1.UnregisterAgent", dbus.FlagNoReplyExpected, path)
	obj := bus.Object(bluez, dev)
	if err = obj.CallWithContext(ctx, deviceIF+".Pair", 0).Err; err != nil {
		if ctx.Err() != nil {
			obj.Call(deviceIF+".CancelPairing", dbus.FlagNoReplyExpected)
		}
		return fmt.Errorf("BlueZ pair: %w", err)
	}
	for ctx.Err() == nil {
		status, err := readRadioStatus(uart)
		if err != nil {
			return err
		}
		if status.addr == addr && status.bonded {
			return nil
		}
		select {
		case <-ctx.Done():
		case <-time.After(150 * time.Millisecond):
		}
	}
	return errors.New("board did not confirm BLE bond")
}
