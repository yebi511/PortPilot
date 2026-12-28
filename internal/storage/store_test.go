package storage

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"reflect"
	"testing"
)

func sampleProfile(id string) ServerProfile {
	return ServerProfile{
		ID:             id,
		Name:           id,
		Host:           id + ".example.test",
		Port:           22,
		Username:       "deploy",
		AuthMethod:     AuthPrivateKey,
		PrivateKeyPath: "/test/key",
		CredentialID:   "reference-" + id,
		JumpHostIDs:    []string{},
	}
}

func openTestStore(t *testing.T, path string) *Store {
	t.Helper()
	store, err := Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	return store
}

func TestProfileSurvivesDatabaseReopening(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "application", "data.sqlite3")
	store := openTestStore(t, path)
	var version int
	if err := store.db.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != len(migrations) {
		t.Fatalf("schema version: %d, %v", version, err)
	}
	if _, err := store.Profile(ctx, "missing"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("empty database returned %v", err)
	}
	for _, id := range []string{"jump-a", "jump-b"} {
		if err := store.SaveProfile(ctx, sampleProfile(id)); err != nil {
			t.Fatal(err)
		}
	}
	want := sampleProfile("destination")
	want.InitialRemoteDirectory = "/srv/data"
	want.ConnectionLimit = 2
	want.JumpHostIDs = []string{"jump-b", "jump-a"}
	if err := store.SaveProfile(ctx, want); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	store = openTestStore(t, path)
	defer store.Close()
	got, err := store.Profile(ctx, want.ID)
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("restored profile = %+v, %v; want %+v", got, err, want)
	}
}

func TestProfileSaveRollsBackInvalidJump(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t, filepath.Join(t.TempDir(), "data.sqlite3"))
	defer store.Close()
	want := sampleProfile("destination")
	if err := store.SaveProfile(ctx, want); err != nil {
		t.Fatal(err)
	}
	changed := want
	changed.Name = "renamed"
	changed.JumpHostIDs = []string{"not-saved"}
	if err := store.SaveProfile(ctx, changed); err == nil {
		t.Fatal("expected invalid foreign key to fail")
	}
	got, err := store.Profile(ctx, want.ID)
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("profile altered after failed transaction: %+v, %v", got, err)
	}
}

func TestSharedCredentialCleanupWaitsForLastReference(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t, filepath.Join(t.TempDir(), "data.sqlite3"))
	defer store.Close()
	first, second := sampleProfile("first"), sampleProfile("second")
	second.CredentialID = first.CredentialID
	for _, profile := range []ServerProfile{first, second} {
		if err := store.SaveProfile(ctx, profile); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.DeleteProfile(ctx, first.ID); err != nil {
		t.Fatal(err)
	}
	if ids, err := store.PendingCredentialCleanup(ctx); err != nil || len(ids) != 0 {
		t.Fatalf("credential still in use was queued for cleanup: %v, %v", ids, err)
	}
	if err := store.DeleteProfile(ctx, second.ID); err != nil {
		t.Fatal(err)
	}
	if ids, err := store.PendingCredentialCleanup(ctx); err != nil || len(ids) != 1 || ids[0] != first.CredentialID {
		t.Fatalf("last reference was not scheduled for cleanup: %v, %v", ids, err)
	}
}
