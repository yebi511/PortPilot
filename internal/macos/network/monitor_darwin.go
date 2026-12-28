//go:build darwin && cgo

package network

/*
#cgo CFLAGS: -x objective-c -fobjc-arc
#cgo LDFLAGS: -framework Foundation -framework Network
#include <stdint.h>
void *ppNetworkStart(uintptr_t handle);
void ppNetworkStop(void *monitor);
*/
import "C"

import (
	"errors"
	"runtime/cgo"
	"sync"
	"unsafe"
)

type Monitor struct {
	pointer unsafe.Pointer
	handle  cgo.Handle
	once    sync.Once
}

func Start(callback func(bool)) (*Monitor, error) {
	if callback == nil {
		return nil, errors.New("network callback is required")
	}
	handle := cgo.NewHandle(callback)
	pointer := C.ppNetworkStart(C.uintptr_t(handle))
	if pointer == nil {
		handle.Delete()
		return nil, errors.New("cannot start macOS network monitor")
	}
	return &Monitor{pointer: pointer, handle: handle}, nil
}

func (m *Monitor) Close() {
	m.once.Do(func() {
		C.ppNetworkStop(m.pointer)
		m.handle.Delete()
	})
}

//export ppNetworkChanged
func ppNetworkChanged(handle C.uintptr_t, available C.int) {
	cgo.Handle(handle).Value().(func(bool))(available != 0)
}
