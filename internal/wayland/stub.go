//go:build !linux || !cgo

package wayland

type Window struct{}

func Open(handle uintptr) *Window  { return nil }
func (*Window) Close()             {}
func (*Window) Inhibit() LockState { return Unavailable }
func (*Window) State() LockState   { return Unavailable }
func (*Window) Restore()           {}

type Layer struct{}

func (*Window) NewLayer(width, height int) *Layer                              { return nil }
func (*Layer) Present([]byte, [4]float32, bool, bool, int, int, int, int) bool { return false }
func (*Layer) Close()                                                          {}
