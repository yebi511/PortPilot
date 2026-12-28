package profiles

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/yebi511/PortPilot/internal/storage"
)

type testCredentials struct {
	values     map[string]string
	deleteFail bool
}

func (c *testCredentials) Put(_ context.Context, id, secret string) error {
	c.values[id] = secret
	return nil
}

func (c *testCredentials) Get(_ context.Context, id string) (string, error) {
	value, ok := c.values[id]
	if !ok {
		return "", errors.New("missing credential")
	}
	return value, nil
}

func (c *testCredentials) Delete(_ context.Context, id string) error {
	if c.deleteFail {
		return errors.New("Keychain requires access")
	}
	delete(c.values, id)
	return nil
}

func newTestService(t *testing.T) (*Service, *storage.Store, *testCredentials, string) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "portpilot.sqlite3")
	store, err := storage.Open(context.Background(), dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	credentials := &testCredentials{values: make(map[string]string)}
	return NewService(store, credentials), store, credentials, dbPath
}

func profileRequest(name string) SaveRequest {
	return SaveRequest{Profile: storage.ServerProfile{
		Name:       name,
		Host:       name + ".example.test",
		Username:   "deploy",
		AuthMethod: storage.AuthPassword,
	}}
}

func TestCreateEditDeleteProfileWithCredential(t *testing.T) {
	ctx := context.Background()
	service, _, credentials, dbPath := newTestService(t)
	request := profileRequest("server")
	secret := "synthetic-profile-password"
	request.RememberCredential = true
	request.Credential = &secret
	saved, err := service.Save(ctx, request)
	if err != nil || saved.Profile.ID == "" || saved.Profile.CredentialID == "" || saved.Profile.Port != 22 {
		t.Fatalf("save profile: %v", err)
	}
	if credentials.values[saved.Profile.CredentialID] != secret {
		t.Fatal("saved credential did not reach Keychain adapter")
	}
	request.Profile = saved.Profile
	request.Profile.Name = "renamed"
	request.Credential = nil
	edited, err := service.Save(ctx, request)
	if err != nil || edited.Profile.ID != saved.Profile.ID || edited.Profile.CredentialID != saved.Profile.CredentialID {
		t.Fatalf("profile identity or credential changed: %v", err)
	}
	list, err := service.List(ctx)
	if err != nil || len(list) != 1 || list[0].Name != "renamed" {
		t.Fatalf("list profiles: %+v, %v", list, err)
	}
	for _, path := range []string{dbPath, dbPath + "-wal"} {
		data, err := os.ReadFile(path)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		if bytes.Contains(data, []byte(secret)) {
			t.Fatal("database contains the credential's plaintext")
		}
	}
	if _, err := service.Delete(ctx, saved.Profile.ID); err != nil {
		t.Fatal(err)
	}
	if len(credentials.values) != 0 {
		t.Fatal("unreferenced Keychain credential was not deleted")
	}
	if _, err := service.Get(ctx, saved.Profile.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("deleted profile: %v", err)
	}
}

func TestReferencesPreventProfileDeletion(t *testing.T) {
	ctx := context.Background()
	service, store, _, _ := newTestService(t)
	jump, err := service.Save(ctx, profileRequest("jump"))
	if err != nil {
		t.Fatal(err)
	}
	request := profileRequest("destination")
	request.Profile.JumpHostIDs = []string{jump.Profile.ID}
	destination, err := service.Save(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetTransferProfileReferences(ctx, "pending-task", []string{jump.Profile.ID}); err != nil {
		t.Fatal(err)
	}
	_, err = service.Delete(ctx, jump.Profile.ID)
	var dependency *storage.ProfileInUseError
	if !errors.As(err, &dependency) || len(dependency.Profiles) != 1 || dependency.Profiles[0] != "destination" || len(dependency.Transfers) != 1 {
		t.Fatalf("missing deletion dependencies: %v", err)
	}
	if err := store.SetTransferProfileReferences(ctx, "pending-task", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := service.Delete(ctx, destination.Profile.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := service.Delete(ctx, jump.Profile.ID); err != nil {
		t.Fatal(err)
	}
}

func TestFailedSaveCleansNewCredential(t *testing.T) {
	ctx := context.Background()
	service, _, credentials, _ := newTestService(t)
	request := profileRequest("destination")
	request.Profile.JumpHostIDs = []string{"missing"}
	request.RememberCredential = true
	secret := "synthetic-invalid-save-credential"
	request.Credential = &secret
	if _, err := service.Save(ctx, request); err == nil {
		t.Fatal("invalid jump was saved")
	}
	if len(credentials.values) != 0 {
		t.Fatal("credential remained after failed profile transaction")
	}
}

func TestCredentialCleanupCanBeRetriedAfterDeletion(t *testing.T) {
	ctx := context.Background()
	service, store, credentials, _ := newTestService(t)
	request := profileRequest("server")
	request.RememberCredential = true
	secret := "synthetic-cleanup-credential"
	request.Credential = &secret
	saved, err := service.Save(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	credentials.deleteFail = true
	result, err := service.Delete(ctx, saved.Profile.ID)
	if err != nil || result.Warning == "" {
		t.Fatalf("profile deletion should report pending cleanup: %+v, %v", result, err)
	}
	pending, err := store.PendingCredentialCleanup(ctx)
	if err != nil || len(pending) != 1 {
		t.Fatalf("missing recoverable cleanup: %v, %v", pending, err)
	}
	credentials.deleteFail = false
	if err := NewService(store, credentials).CleanupPending(ctx); err != nil {
		t.Fatal(err)
	}
	if len(credentials.values) != 0 {
		t.Fatal("credential cleanup was not retried")
	}
}

func TestPrivateKeyReferenceValidation(t *testing.T) {
	ctx := context.Background()
	service, _, _, _ := newTestService(t)
	request := profileRequest("key-server")
	request.Profile.AuthMethod = storage.AuthPrivateKey
	request.Profile.PrivateKeyPath = filepath.Join(t.TempDir(), "key")
	if _, err := service.Save(ctx, request); err == nil {
		t.Fatal("saved missing private key reference")
	}
	if err := os.WriteFile(request.Profile.PrivateKeyPath, []byte("test reference"), 0600); err != nil {
		t.Fatal(err)
	}
	saved, err := service.Save(ctx, request)
	if err != nil || saved.Profile.PrivateKeyPath != request.Profile.PrivateKeyPath {
		t.Fatalf("save private key reference: %v", err)
	}
}
