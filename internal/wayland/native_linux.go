//go:build linux && cgo

package wayland

/*
#cgo pkg-config: gtk+-3.0 wayland-client wayland-egl egl glesv2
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

type Layer struct {
	ptr   *C.HubVideo
	bytes int
}

func (w *Window) NewLayer(width, height int) *Layer {
	if w == nil || w.ptr == nil || width < 2 || height < 2 || width%2 != 0 {
		return nil
	}
	v := C.video_open(w.ptr, C.int(width), C.int(height))
	if v == nil {
		return nil
	}
	return &Layer{v, width * height * 2}
}

func (l *Layer) Present(data []byte, matrix [4]float32, full, sharpen bool, x, y, width, height int) bool {
	if l == nil || l.ptr == nil || len(data) < l.bytes || width <= 0 || height <= 0 {
		return false
	}
	var rangeFlag, sharpFlag C.int
	if sharpen {
		sharpFlag = 1
	}
	if full {
		rangeFlag = 1
	}
	return C.video_draw(l.ptr, (*C.uint8_t)(&data[0]), (*C.float)(&matrix[0]), rangeFlag, sharpFlag, C.int(x), C.int(y), C.int(width), C.int(height)) != 0
}

func (l *Layer) Close() {
	if l != nil && l.ptr != nil {
		C.video_close(l.ptr)
		l.ptr = nil
	}
}
