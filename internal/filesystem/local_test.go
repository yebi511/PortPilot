package filesystem

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestLocalOperations(t *testing.T) {
	ctx := context.Background()
	local := Local{}
	root := t.TempDir()
	canonical, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	root = canonical
	if err := local.Create(ctx, root, "folder", true); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "folder")
	if err := local.Create(ctx, root, "folder", true); !errors.Is(err, os.ErrExist) {
		t.Fatalf("duplicate directory: %v", err)
	}
	empty, err := local.List(ctx, root, "folder")
	if err != nil || empty.Path != dir || len(empty.Entries) != 0 {
		t.Fatalf("empty directory: %+v %v", empty, err)
	}
	if err := local.Create(ctx, dir, "first.txt", false); err != nil {
		t.Fatal(err)
	}
	if err := local.Create(ctx, dir, "first.txt", false); !errors.Is(err, os.ErrExist) {
		t.Fatalf("duplicate file: %v", err)
	}
	if err := local.Create(ctx, dir, "second.txt", false); err != nil {
		t.Fatal(err)
	}
	first := filepath.Join(dir, "first.txt")
	if err := local.Rename(ctx, first, "second.txt"); !errors.Is(err, os.ErrExist) {
		t.Fatalf("rename overwrite: %v", err)
	}
	if err := local.Rename(ctx, first, "renamed.txt"); err != nil {
		t.Fatal(err)
	}
	renamed := filepath.Join(dir, "renamed.txt")
	if info, err := local.Stat(ctx, renamed); err != nil || info.Kind != "file" || info.Size != 0 || info.Name != "renamed.txt" {
		t.Fatalf("metadata: %+v %v", info, err)
	}
	if err := os.Symlink(renamed, filepath.Join(root, "symbolic")); err != nil {
		t.Fatal(err)
	}
	if info, err := local.Stat(ctx, filepath.Join(root, "symbolic")); err != nil || info.Kind != "symlink" {
		t.Fatalf("symlink metadata: %+v %v", info, err)
	}
	if err := local.Delete(ctx, filepath.Join(root, "symbolic")); err != nil {
		t.Fatal(err)
	}
	if _, err := local.Stat(ctx, renamed); err != nil {
		t.Fatalf("deleted symlink target: %v", err)
	}
	if err := os.Chmod(dir, 0000); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(dir, 0755)
	if _, err := local.List(ctx, root, dir); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("permission denied: %v", err)
	}
	if err := os.Chmod(dir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := local.Delete(ctx, dir); err != nil {
		t.Fatal(err)
	}
	if _, err := local.Stat(ctx, dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("recursive deletion: %v", err)
	}
}
