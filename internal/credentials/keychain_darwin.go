//go:build darwin && cgo

package credentials

/*
#cgo CFLAGS: -x objective-c -fobjc-arc
#cgo LDFLAGS: -framework Foundation -framework Security
#include <Security/Security.h>
#include <stdlib.h>

OSStatus ppKeychainPut(const char *service, const char *account, const void *bytes, size_t length);
OSStatus ppKeychainGet(const char *service, const char *account, void **bytes, size_t *length);
OSStatus ppKeychainDelete(const char *service, const char *account);
*/
import "C"

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"
	"unsafe"
)

const ServiceName = "io.github.yebi511.PortPilot.credentials"

var (
	ErrNotFound     = errors.New("credential is not available in Keychain")
	ErrAccessDenied = errors.New("Keychain access was denied or requires user interaction")
	ErrUnavailable  = errors.New("Keychain is unavailable")
)

// Keychain stores generic password items in the user's macOS Keychain under
// one application-specific service name. The account is an opaque credential ID.
type Keychain struct {
	service string
}

func NewKeychain(service string) *Keychain {
	return &Keychain{service: service}
}

func Default() *Keychain {
	return NewKeychain(ServiceName)
}

func (k *Keychain) validate(ctx context.Context, id string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if k.service == "" || id == "" || !utf8.ValidString(k.service) || !utf8.ValidString(id) || strings.ContainsRune(k.service, 0) || strings.ContainsRune(id, 0) {
		return errors.New("invalid Keychain credential reference")
	}
	return nil
}

func (k *Keychain) Put(ctx context.Context, id, secret string) error {
	if err := k.validate(ctx, id); err != nil {
		return err
	}
	service, account := C.CString(k.service), C.CString(id)
	data := C.CBytes([]byte(secret))
	defer C.free(unsafe.Pointer(service))
	defer C.free(unsafe.Pointer(account))
	defer C.free(data)
	return statusError(C.ppKeychainPut(service, account, data, C.size_t(len(secret))))
}

func (k *Keychain) Get(ctx context.Context, id string) (string, error) {
	if err := k.validate(ctx, id); err != nil {
		return "", err
	}
	service, account := C.CString(k.service), C.CString(id)
	defer C.free(unsafe.Pointer(service))
	defer C.free(unsafe.Pointer(account))
	var data unsafe.Pointer
	var length C.size_t
	if err := statusError(C.ppKeychainGet(service, account, &data, &length)); err != nil {
		return "", err
	}
	defer C.free(data)
	if length > 1<<31-1 {
		return "", errors.New("Keychain item is too large")
	}
	return string(C.GoBytes(data, C.int(length))), nil
}

func (k *Keychain) Delete(ctx context.Context, id string) error {
	if err := k.validate(ctx, id); err != nil {
		return err
	}
	service, account := C.CString(k.service), C.CString(id)
	defer C.free(unsafe.Pointer(service))
	defer C.free(unsafe.Pointer(account))
	err := statusError(C.ppKeychainDelete(service, account))
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	return err
}

func statusError(status C.OSStatus) error {
	switch status {
	case C.errSecSuccess:
		return nil
	case C.errSecItemNotFound:
		return ErrNotFound
	case C.errSecAuthFailed, C.errSecInteractionNotAllowed, C.errSecUserCanceled:
		return ErrAccessDenied
	case C.errSecNotAvailable:
		return ErrUnavailable
	default:
		return fmt.Errorf("Keychain operation failed (OSStatus %d)", int32(status))
	}
}
