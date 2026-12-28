package transfers

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/yebi511/PortPilot/internal/storage"
)

func testStore(t *testing.T) (*storage.Store, []storage.ServerProfile) {
	t.Helper()
	ctx := context.Background()
	store, err := storage.Open(ctx, filepath.Join(t.TempDir(), "queue.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	profiles := []storage.ServerProfile{
		{ID: "jump", Name: "Jump", Host: "jump.test", Port: 22, Username: "user", AuthMethod: storage.AuthAgent},
		{ID: "target", Name: "Target", Host: "target.test", Port: 2222, Username: "user", AuthMethod: storage.AuthPassword, CredentialID: "keychain-reference", JumpHostIDs: []string{"jump"}},
	}
	for _, p := range profiles {
		if err := store.SaveProfile(ctx, p); err != nil {
			t.Fatal(err)
		}
		if err := store.ConfirmTrustedKey(ctx, storage.TrustedHostKey{
			Host: p.Host, Port: p.Port, Algorithm: "ssh-ed25519", PublicKey: []byte(p.ID), Fingerprint: "fingerprint-" + p.ID,
		}, nil); err != nil {
			t.Fatal(err)
		}
	}
	return store, profiles
}

func TestDurableTaskIdentity(t *testing.T) {
	ctx := context.Background()
	file := filepath.Join(t.TempDir(), "queue.sqlite3")
	store, err := storage.Open(ctx, file)
	if err != nil {
		t.Fatal(err)
	}
	profile := storage.ServerProfile{ID: "target", Name: "Test", Host: "target.test", Port: 22, Username: "user", AuthMethod: storage.AuthPassword, CredentialID: "keychain-ref"}
	if err := store.SaveProfile(ctx, profile); err != nil {
		t.Fatal(err)
	}
	if err := store.ConfirmTrustedKey(ctx, storage.TrustedHostKey{Host: profile.Host, Port: 22, Algorithm: "key", PublicKey: []byte("key"), Fingerprint: "fingerprint"}, nil); err != nil {
		t.Fatal(err)
	}
	queue := NewQueue(store)
	tasks, err := queue.Enqueue(ctx, []storage.ServerProfile{profile}, Request{Direction: storage.Upload, Sources: []string{"/local/root"}, TargetDirectory: "/remote"})
	if err != nil {
		t.Fatal(err)
	}
	root := tasks[0]
	root.Kind = "directory"
	root.Status = storage.Scanning
	if err := store.UpdateTransfer(ctx, &root); err != nil {
		t.Fatal(err)
	}
	child := newTask(root.Direction, "/local/root/file", "/remote/root/file", root.Route, root.ID)
	child.Kind = "file"
	if err := store.CreateTransfers(ctx, []storage.TransferTask{child}); err != nil {
		t.Fatal(err)
	}
	stale := child
	child.Status = storage.Running
	child.Bytes = 4096
	child.Total = 8192
	child.Decision = storage.Overwrite
	child.PartPath = "/remote/root/.part"
	if err := store.UpdateTransfer(ctx, &child); err != nil {
		t.Fatal(err)
	}
	if err := store.UpdateTransfer(ctx, &stale); !errors.Is(err, storage.ErrStaleTransfer) {
		t.Fatalf("stale update: %v", err)
	}
	if err := store.DeleteProfile(ctx, profile.ID); err == nil {
		t.Fatal("unfinished task did not protect profile")
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	store, err = storage.Open(ctx, file)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	restored, err := NewQueue(store).Snapshot(ctx)
	if err != nil || len(restored) != 2 {
		t.Fatalf("restored tasks: %+v %v", restored, err)
	}
	if !reflect.DeepEqual(restored[0], root) || !reflect.DeepEqual(restored[1], child) {
		t.Fatalf("task identity was not preserved: %+v", restored)
	}
	for i := range restored {
		restored[i].Status = storage.Completed
		if err := store.UpdateTransfer(ctx, &restored[i]); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.DeleteProfile(ctx, profile.ID); err != nil {
		t.Fatalf("completed tasks retained configuration reference: %v", err)
	}
}
