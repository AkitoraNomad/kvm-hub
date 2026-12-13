//go:build !linux || !cgo

package wayland

type Window struct{}

func Open(handle uintptr) *Window  { return nil }
func (*Window) Close()             {}
func (*Window) Inhibit() LockState { return Unavailable }
func (*Window) State() LockState   { return Unavailable }
func (*Window) Restore()           {}
