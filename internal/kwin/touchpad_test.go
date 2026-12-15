package kwin

import (
	"bufio"
	"os"
	"os/exec"
	"testing"

	"github.com/godbus/dbus/v5"
	"github.com/godbus/dbus/v5/prop"
)

// This optional probe never calls the setter on the real desktop.
func TestProbeTouchpad(t *testing.T) {
	if os.Getenv("KVM_TEST_KWIN") != "1" {
		t.Skip("set KVM_TEST_KWIN=1 for read-only KWin discovery")
	}
	bus, err := dbus.ConnectSessionBus()
	if err != nil {
		t.Fatal(err)
	}
	defer bus.Close()
	_, name, err := find(t.Context(), bus)
	if err != nil {
		t.Fatal(err)
	}
	t.Log("typing filter active on", name)
}

func TestAllowWhileTyping(t *testing.T) {
	path, err := exec.LookPath("dbus-daemon")
	if err != nil {
		t.Skip(err)
	}
	daemon := exec.Command(path, "--session", "--nofork", "--print-address=1")
	out, err := daemon.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := daemon.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { daemon.Process.Kill(); daemon.Wait() }()
	scan := bufio.NewScanner(out)
	if !scan.Scan() || scan.Text() == "" {
		t.Fatal("missing private bus address")
	}
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", scan.Text())
	bus, err := dbus.ConnectSessionBus()
	if err != nil {
		t.Fatal(err)
	}
	defer bus.Close()
	if _, err = bus.RequestName("org.kde.KWin", dbus.NameFlagDoNotQueue); err != nil {
		t.Fatal(err)
	}
	if _, err = prop.Export(bus, root, prop.Map{manager: {"devicesSysNames": {Value: []string{"event1", "event10"}}}}); err != nil {
		t.Fatal(err)
	}
	if _, err = prop.Export(bus, root+"/event1", prop.Map{device: {"touchpad": {Value: false}}}); err != nil {
		t.Fatal(err)
	}
	pad, err := prop.Export(bus, root+"/event10", prop.Map{device: {
		"name": {Value: "My touchpad"}, "touchpad": {Value: true}, "enabled": {Value: true},
		"supportsDisableWhileTyping": {Value: true}, dwt: {Value: true, Writable: true},
	}})
	if err != nil {
		t.Fatal(err)
	}
	restore, err := AllowWhileTyping()
	if err != nil || pad.GetMust(device, dwt) != false {
		t.Fatal("disable", err)
	}
	if again, err := AllowWhileTyping(); again != nil || err == nil || pad.GetMust(device, dwt) != false {
		t.Fatal("must leave a pre-disabled filter alone")
	}
	if err := restore(); err != nil || pad.GetMust(device, dwt) != true {
		t.Fatal("restore", err)
	}
	restore, err = AllowWhileTyping()
	if err != nil {
		t.Fatal(err)
	}
	pad.SetMust(device, "name", "replacement")
	if err := restore(); err == nil || pad.GetMust(device, dwt) != false {
		t.Fatal("wrote to replacement device")
	}
}
