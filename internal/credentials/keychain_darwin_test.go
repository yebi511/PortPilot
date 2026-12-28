//go:build darwin && cgo

package credentials

import (
	"context"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"
)

func TestKeychainRoundTrip(t *testing.T) {
	if os.Getenv("PORTPILOT_TEST_KEYCHAIN") != "1" {
		t.Skip("set PORTPILOT_TEST_KEYCHAIN=1 to use isolated synthetic Keychain items")
	}
	ctx := context.Background()
	service := fmt.Sprintf("%s.test.%d", ServiceName, time.Now().UnixNano())
	keychain := NewKeychain(service)
	items := []struct {
		id    string
		value string
	}{
		{"password", "synthetic-test-password"},
		{"private-key-passphrase", "synthetic-key-passphrase"},
	}
	for _, item := range items {
		t.Run(item.id, func(t *testing.T) {
			t.Cleanup(func() {
				if err := keychain.Delete(ctx, item.id); err != nil {
					t.Error(err)
				}
			})
			if _, err := keychain.Get(ctx, item.id); !errors.Is(err, ErrNotFound) {
				t.Fatalf("missing credential returned %v", err)
			}
			if err := keychain.Put(ctx, item.id, item.value); err != nil {
				t.Fatal(err)
			}
			if got, err := NewKeychain(service).Get(ctx, item.id); err != nil || got != item.value {
				t.Fatalf("saved credential was not restored: %v", err)
			}
			if err := keychain.Put(ctx, item.id, "updated-"+item.value); err != nil {
				t.Fatal(err)
			}
			if got, err := keychain.Get(ctx, item.id); err != nil || got != "updated-"+item.value {
				t.Fatalf("credential update was not persisted: %v", err)
			}
			if err := keychain.Delete(ctx, item.id); err != nil {
				t.Fatal(err)
			}
			if _, err := keychain.Get(ctx, item.id); !errors.Is(err, ErrNotFound) {
				t.Fatalf("deleted credential returned %v", err)
			}
		})
	}
}

func TestKeychainUnavailableStatusMapping(t *testing.T) {
	// macOS Security/SecBase.h defines these OSStatus values.
	if !errors.Is(statusError(-25300), ErrNotFound) ||
		!errors.Is(statusError(-25308), ErrAccessDenied) ||
		!errors.Is(statusError(-25293), ErrAccessDenied) ||
		!errors.Is(statusError(-128), ErrAccessDenied) ||
		!errors.Is(statusError(-25291), ErrUnavailable) {
		t.Fatal("Keychain absence, denied access, and unavailability must have distinct errors")
	}
}
