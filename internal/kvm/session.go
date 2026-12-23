// Package kvm owns input arbitration. Only the worker communicates with the
// bridge. UI and future network callbacks enqueue events without blocking.
package kvm

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"kvm-hub/internal/hid"
)

type Lease uint64
type State struct {
	Owner  string
	Lease  Lease
	Status hid.Status
	Ready  bool
	Err    error
}

type command struct {
	line   string
	result chan error
}

type Session struct {
	dev               hid.Device
	mu                sync.Mutex
	ttl               time.Duration
	state             State
	queue             []command
	expiry            time.Time
	next              Lease
	releasing, closed bool
	wake              chan struct{}
	done              chan struct{}
}

const ttl = 1200 * time.Millisecond

func NewSession(d hid.Device) *Session {
	s := &Session{dev: d, ttl: ttl, wake: make(chan struct{}, 1), done: make(chan struct{})}
	go s.run()
	return s
}

// SetTTL configures the lease inactivity timeout (used by networked nodes to
// tolerate WAN/Wi-Fi jitter and background browser tab timer throttling).
func (s *Session) SetTTL(d time.Duration) {
	if d <= 0 {
		return
	}
	s.mu.Lock()
	s.ttl = d
	if s.state.Lease != 0 {
		s.expiry = time.Now().Add(d)
	}
	s.mu.Unlock()
}

func (s *Session) leaseTTL() time.Duration {
	if s.ttl > 0 {
		return s.ttl
	}
	return ttl
}

// ClearInputs releases any currently held keys/buttons on the target without
// revoking the active control lease.
func (s *Session) ClearInputs(id Lease) error {
	return s.Send(id, "RELEASE")
}

func (s *Session) State() State { s.mu.Lock(); defer s.mu.Unlock(); return s.state }
func (s *Session) Acquire(owner string) (Lease, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if owner == "" || s.closed || !s.state.Ready || s.state.Lease != 0 || s.releasing {
		return 0, errors.New("control unavailable")
	}
	s.next++
	s.state.Owner, s.state.Lease = owner, s.next
	s.state.Err = nil
	s.expiry = time.Now().Add(s.leaseTTL())
	return s.next, nil
}

func (s *Session) alive(id Lease) bool {
	return id != 0 && s.state.Lease == id && time.Now().Before(s.expiry)
}

func (s *Session) Heartbeat(id Lease) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.alive(id) {
		return false
	}
	s.expiry = time.Now().Add(s.leaseTTL())
	return true
}

func (s *Session) signal() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *Session) revoke() {
	for _, q := range s.queue {
		if q.result != nil {
			q.result <- errors.New("input cancelled")
		}
	}
	s.queue = nil
	s.state.Lease, s.state.Owner = 0, ""
	s.releasing = true
	s.signal()
}

func (s *Session) Release() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state.Lease != 0 {
		s.revoke()
	}
}

// ReleaseLease cannot accidentally revoke a newer holder during cancellation.
func (s *Session) ReleaseLease(id Lease) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if id != 0 && id == s.state.Lease {
		s.revoke()
	}
}

// Execute awaits the serial response. An interrupted command may have reached
// the target. Never retry automatically, and drop any unsent commands.
func (s *Session) Execute(ctx context.Context, id Lease, cmd string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	result := make(chan error, 1)
	if err := s.enqueue(id, result, cmd); err != nil {
		return err
	}
	select {
	case <-ctx.Done():
		s.ReleaseLease(id)
		return ctx.Err()
	case err := <-result:
		return err
	}
}

func (s *Session) Close() {
	s.mu.Lock()
	if s.state.Lease != 0 {
		s.revoke()
	}
	s.closed = true
	s.signal()
	s.mu.Unlock()
	<-s.done
}

func (s *Session) Send(id Lease, cmds ...string) error {
	return s.enqueue(id, nil, cmds...)
}
func (s *Session) enqueue(id Lease, result chan error, cmds ...string) error {
	for _, cmd := range cmds {
		if err := hid.Validate(cmd); err != nil {
			return err
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.alive(id) {
		return errors.New("control expired")
	}
	for _, cmd := range cmds {
		n := len(s.queue)
		if n > 0 && result == nil && s.queue[n-1].result == nil && strings.HasPrefix(cmd, "ABS ") && strings.HasPrefix(s.queue[n-1].line, "ABS ") {
			s.queue[n-1].line = cmd
			continue
		}
		if n >= 128 {
			s.revoke()
			return errors.New("input backlog, released control")
		}
		s.queue = append(s.queue, command{cmd, result})
	}
	s.signal()
	return nil
}

func (s *Session) run() {
	defer close(s.done)
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	var poll, keep time.Time
	held := false
	for {
		now := time.Now()
		s.mu.Lock()
		if s.state.Lease != 0 && !now.Before(s.expiry) {
			s.revoke()
		}
		var cmd string
		var result chan error
		switch {
		case s.releasing:
			cmd = "RELEASE"
		case s.closed:
			s.mu.Unlock()
			return
		case !now.Before(poll):
			cmd = "STATUS"
			poll = now.Add(time.Second)
		case held && !now.Before(keep):
			cmd = "KEEP"
		case len(s.queue) > 0:
			cmd, result = s.queue[0].line, s.queue[0].result
			s.queue = s.queue[1:]
		}
		s.mu.Unlock()
		if cmd == "" {
			select {
			case <-tick.C:
			case <-s.wake:
			}
			continue
		}
		var st hid.Status
		var err error
		var refreshed bool
		switch cmd {
		case "STATUS":
			st, err = hid.ReadStatus(s.dev)
			refreshed = true
			if err == nil && st.Pending != 0 && s.State().Lease != 0 {
				err = errors.New("pending input after USB interruption")
			} else if err == nil && st.USB == 1 && !st.Released() && s.State().Lease == 0 {
				st, err = hid.Release(s.dev)
			}
		case "RELEASE":
			st, err = hid.Release(s.dev)
			refreshed = true
		default:
			_, err = s.dev.Command(cmd)
			if err == nil {
				switch strings.Fields(cmd)[0] {
				case "KEYDOWN", "DOWN":
					held = true
					keep = now.Add(500 * time.Millisecond)
				case "UP", "KEYUP":
					poll = time.Time{}
				case "KEEP":
					keep = now.Add(500 * time.Millisecond)
				}
			}
		}
		s.mu.Lock()
		if cmd == "RELEASE" {
			s.releasing = false
			held = false
		}
		if refreshed && err == nil {
			s.state.Status = st
			held = !st.Released() && s.state.Lease != 0
			s.state.Ready = st.USB == 1 && st.Pending == 0
			if !s.state.Ready {
				err = errors.New("target USB unavailable")
			} else if cmd == "STATUS" {
				s.state.Err = nil
			}
		}
		if err != nil {
			s.state.Err = fmt.Errorf("%s: %w", strings.Fields(cmd)[0], err)
			s.state.Ready = false
			if s.state.Lease != 0 {
				s.revoke()
			}
			held = false
		}
		if result != nil {
			result <- err
		}
		s.mu.Unlock()
	}
}
