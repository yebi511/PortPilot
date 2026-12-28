//go:build darwin && cgo

package power

/*
#cgo CFLAGS: -x objective-c -fobjc-arc
#cgo LDFLAGS: -framework Foundation -framework AppKit
#include <stdint.h>
void *ppPowerStart(uintptr_t handle);
void ppPowerStop(void *observer);
void ppPowerPostNotification(int sleeping);
*/
import "C"

import (
	"errors"
	"runtime/cgo"
	"sync"
	"unsafe"
)

type Observer struct {
	pointer unsafe.Pointer
	handle  cgo.Handle
	once    sync.Once
}

func Start(callback func(bool)) (*Observer, error) {
	if callback == nil {
		return nil, errors.New("power callback is required")
	}
	handle := cgo.NewHandle(callback)
	pointer := C.ppPowerStart(C.uintptr_t(handle))
	if pointer == nil {
		handle.Delete()
		return nil, errors.New("could not register macOS power notifications")
	}
	return &Observer{pointer: pointer, handle: handle}, nil
}

func (o *Observer) Close() {
	o.once.Do(func() { C.ppPowerStop(o.pointer); o.handle.Delete() })
}

//export ppPowerChanged
func ppPowerChanged(handle C.uintptr_t, sleeping C.int) {
	cgo.Handle(handle).Value().(func(bool))(sleeping != 0)
}

// postNotification exercises the same application-local NSWorkspace
// notification callback in tests without putting the user's Mac to sleep.
func postNotification(sleeping bool) {
	var value C.int
	if sleeping {
		value = 1
	}
	C.ppPowerPostNotification(value)
}
