//go:build linux && cgo

package wayland

/*
#cgo pkg-config: gtk+-3.0 wayland-client
#include "native.h"
*/
import "C"

type Window struct{ ptr *C.HubWindow }

func Open(handle uintptr) *Window {
	if p := C.hub_open(C.uintptr_t(handle)); p != nil {
		return &Window{p}
	}
	return nil
}

func (w *Window) Inhibit() LockState { return LockState(C.hub_inhibit(w.ptr)) }
func (w *Window) State() LockState   { return LockState(C.hub_state(w.ptr)) }
func (w *Window) Restore()           { C.hub_restore(w.ptr) }
func (w *Window) Close() {
	if w != nil && w.ptr != nil {
		C.hub_close(w.ptr)
		w.ptr = nil
	}
}
