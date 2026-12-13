package mcp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync"
	"syscall"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

func SocketPath() string {
	dir := os.Getenv("XDG_RUNTIME_DIR")
	if dir == "" {
		dir = os.TempDir()
	}
	return filepath.Join(dir, fmt.Sprintf("kvm-hub-%d", os.Getuid()), "mcp.sock")
}
func checkDir(path string) error {
	i, e := os.Lstat(path)
	if e != nil {
		return e
	}
	if !i.IsDir() || i.Mode().Perm()&0077 != 0 || i.Sys().(*syscall.Stat_t).Uid != uint32(os.Getuid()) {
		return errors.New("MCP directory must be private to the current user")
	}
	return nil
}

type Listener struct {
	gateway  *Gateway
	cancel   context.CancelFunc
	listener *net.UnixListener
	done     chan struct{}
	once     sync.Once
}

func (g *Gateway) Listen(path string) (*Listener, error) {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	if err := checkDir(dir); err != nil {
		return nil, err
	}
	addr := &net.UnixAddr{Name: path, Net: "unix"}
	l, e := net.ListenUnix("unix", addr)
	if errors.Is(e, syscall.EADDRINUSE) {
		if fi, err := os.Lstat(path); err == nil && fi.Mode()&os.ModeSocket != 0 {
			conn, err := net.DialUnix("unix", nil, addr)
			if err == nil {
				conn.Close()
			} else if errors.Is(err, syscall.ECONNREFUSED) {
				if err = os.Remove(path); err == nil {
					l, e = net.ListenUnix("unix", addr)
				}
			}
		}
	}
	if e != nil {
		return nil, e
	}
	if e = os.Chmod(path, 0600); e != nil {
		l.Close()
		return nil, e
	}
	ctx, cancel := context.WithCancel(context.Background())
	s := &Listener{gateway: g, listener: l, cancel: cancel, done: make(chan struct{})}
	go func() {
		var clients sync.WaitGroup
		defer close(s.done)
		defer clients.Wait()
		limit := make(chan struct{}, 4)
		for {
			c, e := l.AcceptUnix()
			if e != nil {
				return
			}
			select {
			case limit <- struct{}{}:
			default:
				c.Close()
				continue
			}
			clients.Add(1)
			go func() {
				defer clients.Done()
				defer func() { <-limit }()
				defer c.Close()
				_ = g.Run(ctx, &sdk.IOTransport{Reader: c, Writer: c, MaxLineLength: 64 << 10})
			}()
		}
	}()
	return s, nil
}
func (l *Listener) Close() {
	l.once.Do(func() { l.gateway.cancelInput(true); l.cancel(); l.listener.Close() })
}
func (l *Listener) Done() <-chan struct{} { return l.done }

// Relay forwards newline-delimited MCP without opening a second video or
// serial handle. If the GUI is down it never falls back to direct access.
func Relay(ctx context.Context, path string) error {
	if err := checkDir(filepath.Dir(path)); err != nil {
		return err
	}
	c, e := net.DialUnix("unix", nil, &net.UnixAddr{Net: "unix", Name: path})
	if e != nil {
		return e
	}
	defer c.Close()
	stop := context.AfterFunc(ctx, func() { c.Close() })
	defer stop()
	go func() { _, _ = io.Copy(c, os.Stdin); c.CloseWrite() }()
	_, e = io.Copy(os.Stdout, c)
	if ctx.Err() != nil {
		return nil
	}
	return e
}
