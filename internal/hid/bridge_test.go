package hid

import (
	"bufio"
	"os"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

func TestCommands(t *testing.T) {
	for _, s := range []string{"", "KEY A\nCLICK LEFT", "字", strings.Repeat("a", 97), strings.Repeat("a ", 16)} {
		if Validate(s) == nil {
			t.Fatal(s)
		}
	}
	s := Status{USB: 1, X: -1, Y: -1, Width: 1920, Height: 1080}
	got, e := ParseStatus("OK " + s.String())
	if e != nil || got != s {
		t.Fatal(got, e)
	}
	if _, e = ParseStatus("OK USB=1"); e == nil {
		t.Fatal("partial reply")
	}
}

func TestSerial(t *testing.T) {
	f, e := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM, 0)
	if e != nil {
		t.Skip(e)
	}
	b := Bridge{fd: f[0]}
	defer b.Close()
	peer := os.NewFile(uintptr(f[1]), "mock")
	defer peer.Close()
	go func() {
		r := bufio.NewReader(peer)
		r.ReadString('\n')
		peer.WriteString("ERR RANGE\n")
		r.ReadString('\n')
		peer.WriteString("OK PONG\n")
	}()
	if _, e = b.Command("ABS 99999 0"); e != ProtocolError("ERR RANGE") {
		t.Fatal(e)
	}
	if r, e := b.Command("PING"); r != "OK PONG" || e != nil {
		t.Fatal(r, e)
	}
	if _, e = b.Command("CLICK LEFT"); e == nil {
		t.Fatal("expected timeout")
	}
	if _, e = b.Command("CLICK LEFT"); e != os.ErrClosed {
		t.Fatal("timeout must close link")
	}
}

func TestASCII(t *testing.T) {
	got, e := ASCII("Go!\t#\n")
	if e != nil || strings.Join(got, ";") != "KEY SHIFT G;KEY O;KEY SHIFT 1;KEY TAB;KEY SHIFT 3;KEY ENTER" {
		t.Fatal(got, e)
	}
	if got, e = ASCII("ab你"); got != nil || e == nil {
		t.Fatal("partial type")
	}
}
