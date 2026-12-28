//go:build darwin && cgo

package filepromise

/*
#cgo CFLAGS: -x objective-c -fobjc-arc
#cgo LDFLAGS: -framework AppKit -framework Foundation
#include <stdint.h>
#include <stdlib.h>

typedef struct {
    const char *name;
    const char *fileType;
    uintptr_t handle;
} PPPromiseItem;

int ppArmFilePromises(void *window, PPPromiseItem *items, int count, double x, double y, double width, double height);
void ppCancelFilePromises(void *window);
*/
import "C"

import (
	"errors"
	"fmt"
	"path/filepath"
	"runtime/cgo"
	"strings"
	"unsafe"
)

// WriteFunc receives the final destination URL chosen by the drop receiver.
// AppKit invokes it off the UI thread and waits for its completion.
type WriteFunc func(destination string) error

type DragState string

const (
	DragStarted  DragState = "started"
	DragAccepted DragState = "accepted"
	DragCanceled DragState = "canceled"
)

type Item struct {
	Name     string
	FileType string
	Write    WriteFunc
}

// Bounds is a rectangle in webview CSS coordinates. A zero width permits
// dragging from any part of the window (used by the independent probe).
type Bounds struct {
	X      float64 `json:"x"`
	Y      float64 `json:"y"`
	Width  float64 `json:"width"`
	Height float64 `json:"height"`
}

type callbacks struct {
	write WriteFunc
	state func(DragState)
}

func Arm(window unsafe.Pointer, name, fileType string, write WriteFunc, state func(DragState)) error {
	return ArmMany(window, []Item{{Name: name, FileType: fileType, Write: write}}, Bounds{}, state)
}

// ArmMany prepares one native dragging session with a provider per item.
// Every provider owns its Go callback until Finder releases the promise.
func ArmMany(window unsafe.Pointer, items []Item, bounds Bounds, state func(DragState)) error {
	if window == nil || len(items) == 0 {
		return errors.New("file promise requires a native window and items")
	}
	for _, item := range items {
		if item.Name == "" || item.Name == "." || item.Name == ".." || filepath.Base(item.Name) != item.Name || strings.ContainsRune(item.Name, 0) {
			return fmt.Errorf("invalid promised file name %q", item.Name)
		}
		if item.FileType == "" || item.Write == nil {
			return errors.New("file promise requires a type and write callback")
		}
	}
	native := make([]C.PPPromiseItem, len(items))
	for i, item := range items {
		name, kind := C.CString(item.Name), C.CString(item.FileType)
		defer C.free(unsafe.Pointer(name))
		defer C.free(unsafe.Pointer(kind))
		native[i].name, native[i].fileType = name, kind
		native[i].handle = C.uintptr_t(cgo.NewHandle(callbacks{write: item.Write, state: state}))
	}
	if C.ppArmFilePromises(window, &native[0], C.int(len(native)), C.double(bounds.X), C.double(bounds.Y), C.double(bounds.Width), C.double(bounds.Height)) == 0 {
		for _, item := range native {
			cgo.Handle(item.handle).Delete()
		}
		return errors.New("unable to arm native file drag")
	}
	return nil
}

func Cancel(window unsafe.Pointer) {
	if window != nil {
		C.ppCancelFilePromises(window)
	}
}

//export ppFilePromiseWrite
func ppFilePromiseWrite(handle C.uintptr_t, destination *C.char) (message *C.char) {
	defer func() {
		if recovered := recover(); recovered != nil {
			message = C.CString(fmt.Sprintf("file promise failed: %v", recovered))
		}
	}()
	callback := cgo.Handle(handle).Value().(callbacks)
	if err := callback.write(C.GoString(destination)); err != nil {
		return C.CString(err.Error())
	}
	return nil
}

//export ppFilePromiseState
func ppFilePromiseState(handle C.uintptr_t, state *C.char) {
	callback := cgo.Handle(handle).Value().(callbacks)
	if callback.state != nil {
		callback.state(DragState(C.GoString(state)))
	}
}

//export ppFilePromiseRelease
func ppFilePromiseRelease(handle C.uintptr_t) {
	cgo.Handle(handle).Delete()
}
