// Package kwin controls KDE's host-side touchpad typing filter.
package kwin

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/godbus/dbus/v5"
)

const (
	root       dbus.ObjectPath = "/org/kde/KWin/InputDevice"
	manager                    = "org.kde.KWin.InputDeviceManager"
	device                     = "org.kde.KWin.InputDevice"
	properties                 = "org.freedesktop.DBus.Properties."
	dwt                        = "disableWhileTyping"
	timeout                    = 500 * time.Millisecond
)

func read(ctx context.Context, obj dbus.BusObject) (map[string]dbus.Variant, error) {
	var values map[string]dbus.Variant
	err := obj.CallWithContext(ctx, properties+"GetAll", 0, device).Store(&values)
	return values, err
}

func set(ctx context.Context, obj dbus.BusObject, enabled bool) error {
	if err := obj.CallWithContext(ctx, properties+"Set", 0, device, dwt, dbus.MakeVariant(enabled)).Err; err != nil {
		return err
	}
	var current dbus.Variant
	if err := obj.CallWithContext(ctx, properties+"Get", 0, device, dwt).Store(&current); err != nil {
		return err
	}
	if current.Value() != enabled {
		return errors.New("KWin 未应用触控板设置")
	}
	return nil
}

// AllowWhileTyping is opt-in for one local control lease. The caller owns
// the returned restore function and must call it on release.
func AllowWhileTyping() (func() error, error) {
	bus, err := dbus.ConnectSessionBus()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	obj, name, err := find(ctx, bus)
	if err != nil {
		bus.Close()
		return nil, err
	}
	restore := func() error {
		defer bus.Close()
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		// eventN can be reused after hotplug.
		info, err := read(ctx, obj)
		if err != nil {
			return err
		}
		if info["touchpad"].Value() != true || info["name"].Value() != name {
			return errors.New("触控板已更换")
		}
		if info[dwt].Value() == true {
			return nil
		}
		return set(ctx, obj, true)
	}
	if err := set(ctx, obj, false); err != nil {
		// A timed-out write might have reached KWin.
		return nil, errors.Join(err, restore())
	}
	return restore, nil
}

func find(ctx context.Context, bus *dbus.Conn) (dbus.BusObject, string, error) {
	var names dbus.Variant
	mgr := bus.Object("org.kde.KWin", root)
	if err := mgr.CallWithContext(ctx, properties+"Get", 0, manager, "devicesSysNames").Store(&names); err != nil {
		return nil, "", err
	}
	ids, _ := names.Value().([]string)
	for _, id := range ids {
		obj := bus.Object("org.kde.KWin", root+"/"+dbus.ObjectPath(id))
		info, err := read(ctx, obj)
		if err != nil || info["touchpad"].Value() != true || info["enabled"].Value() != true || info["supportsDisableWhileTyping"].Value() != true {
			continue
		}
		name, _ := info["name"].Value().(string)
		if name == "" || info[dwt].Value() == nil {
			continue
		}
		if info[dwt].Value() != true {
			return nil, "", fmt.Errorf("%s 已允许打字时使用触控板", name)
		}
		return obj, name, nil
	}
	return nil, "", errors.New("未找到支持打字防误触的可用触控板")
}
