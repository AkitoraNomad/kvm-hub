package kvm

import "fmt"

// These helpers keep protocol details out of the event adapters. A move and
// its button / wheel action are always submitted as a single ordered batch.
type Button uint8

const (
	Left Button = iota
	Right
	Middle
	Back
	Forward
)

func (s *Session) Pointer(id Lease, x, y int) error {
	return s.Send(id, Move(x, y))
}

func (s *Session) Button(id Lease, b Button, down bool, x, y int) error {
	names := [...]string{"LEFT", "RIGHT", "MIDDLE", "BACK", "FORWARD"}
	if b > Forward {
		return fmt.Errorf("invalid button %d", b)
	}
	cmd := "UP " + names[b]
	if down {
		cmd = "DOWN " + names[b]
	}
	if !down && x < 0 {
		return s.Send(id, cmd)
	}
	return s.Send(id, Move(x, y), cmd)
}

func (s *Session) Wheel(id Lease, x, y, vertical, horizontal int) error {
	return s.Send(id, Move(x, y), fmt.Sprintf("WHEEL %d %d", vertical, horizontal))
}

func (s *Session) Key(id Lease, code int, down bool) error {
	if code < 4 || code > 231 {
		return fmt.Errorf("invalid key code %d", code)
	}
	op := "KEYUP"
	if down {
		op = "KEYDOWN"
	}
	return s.Send(id, fmt.Sprintf("%s #%d", op, code))
}

func (s *Session) Chord(id Lease, keys string) error { return s.Send(id, "KEY "+keys) }
