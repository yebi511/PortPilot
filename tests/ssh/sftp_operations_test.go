package sshfixture

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"testing"
	"time"

	"github.com/pkg/sftp"
	"github.com/yebi511/PortPilot/internal/connections"
	"github.com/yebi511/PortPilot/internal/sshroute"
	"golang.org/x/crypto/ssh"
)

func TestRemoteFileOperations(t *testing.T) {
	f := loadFixture(t)
	ctx := context.Background()
	route, err := sshroute.Dial(ctx, []sshroute.Hop{{Address: f.endpoints.Direct, Config: f.config(ssh.Password(fixturePassword))}})
	if err != nil {
		t.Fatal(err)
	}
	s, err := connections.OpenSFTP(ctx, route)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	root := "/home/portpilot/files"
	name := fmt.Sprintf("operations-%d", time.Now().UnixNano())
	dir := path.Join(root, name)
	if err := s.Create(ctx, root, name, true); err != nil {
		t.Fatal(err)
	}
	defer s.Delete(ctx, dir)
	if err := s.Create(ctx, root, name, true); !errors.Is(err, os.ErrExist) {
		t.Fatalf("same directory: %v", err)
	}
	if err := s.Create(ctx, dir, "first.txt", false); err != nil {
		t.Fatal(err)
	}
	if err := s.Create(ctx, dir, "first.txt", false); !errors.Is(err, os.ErrExist) {
		t.Fatalf("same file: %v", err)
	}
	if err := s.Create(ctx, dir, "second.txt", false); err != nil {
		t.Fatal(err)
	}
	first := path.Join(dir, "first.txt")
	if err := s.Rename(ctx, first, "second.txt"); !errors.Is(err, os.ErrExist) {
		t.Fatalf("rename conflict: %v", err)
	}
	if err := s.Rename(ctx, first, "renamed.txt"); err != nil {
		t.Fatal(err)
	}
	renamed := path.Join(dir, "renamed.txt")
	if err := s.Chmod(ctx, renamed, 0600); err != nil {
		t.Fatal(err)
	}
	if info, err := s.Stat(ctx, renamed); err != nil || info.Mode != 0600 || info.Size != 0 {
		t.Fatalf("empty file metadata: %+v %v", info, err)
	}
	if err := s.Create(ctx, "/root", "not-allowed", true); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("denied create: %v", err)
	}
	if err := s.Chmod(ctx, "/etc/passwd", 0600); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("denied chmod: %v", err)
	}
	if err := s.Do(ctx, func(c *sftp.Client) error {
		return c.Symlink("/home/portpilot/files/server.txt", path.Join(dir, "link"))
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(ctx, dir); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Stat(ctx, dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("directory still exists: %v", err)
	}
	if _, err := s.Stat(ctx, "/home/portpilot/files/server.txt"); err != nil {
		t.Fatalf("deletion followed symbolic link: %v", err)
	}
}
