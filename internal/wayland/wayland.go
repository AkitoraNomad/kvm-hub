// Package wayland adapts a MyGo GTK3 window. All calls belong on the UI
// thread, including cleanup before the native window goes away.
package wayland

type LockState int

const (
	Unavailable LockState = iota
	Pending
	Active
	Inactive
)

// ShortcutLock is scoped to the focused surface and its default seat.
type ShortcutLock interface {
	Inhibit() LockState
	State() LockState
	Restore()
}
