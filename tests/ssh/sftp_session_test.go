package sshfixture

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"strings"
	"testing"
	"time"

	"github.com/pkg/sftp"
	"github.com/yebi511/PortPilot/internal/connections"
	"github.com/yebi511/PortPilot/internal/storage"
)

func TestSFTPBrowser(t *testing.T) {
	f := loadFixture(t)
	ctx := context.Background()
	db, err := storage.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	trust := connections.NewTrustService(db)
	connector := connections.NewConnector(trust, nil)
	profile := profileFor(t, "direct", f.endpoints.Direct, storage.AuthPassword)
	secrets := map[string]string{profile.ID: fixturePassword}
	route := connectApproved(t, ctx, connector, trust, []storage.ServerProfile{profile}, secrets)
	session, err := connections.OpenSFTP(ctx, route)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	home, err := session.InitialDirectory(ctx, "")
	if err != nil || home.Path != "/home/portpilot" {
		t.Fatalf("initial home: %s %v", home.Path, err)
	}
	files, err := session.InitialDirectory(ctx, "files")
	if err != nil || files.Path != "/home/portpilot/files" {
		t.Fatalf("configured directory: %s %v", files.Path, err)
	}
	found := false
	for _, entry := range files.Entries {
		if entry.Name == "server.txt" && entry.Kind == "file" && entry.Size > 0 && !entry.ModifiedAt.IsZero() {
			found = true
		}
	}
	if !found {
		t.Fatal("missing server marker metadata")
	}
	dir := path.Join(files.Path, fmt.Sprintf("browser-%d", time.Now().UnixNano()))
	if err := session.Do(ctx, func(c *sftp.Client) error { return c.Mkdir(dir) }); err != nil {
		t.Fatal(err)
	}
	defer session.Do(ctx, func(c *sftp.Client) error { return c.RemoveAll(dir) })
	empty, err := session.List(ctx, files.Path, path.Base(dir))
	if err != nil || empty.Path != dir || len(empty.Entries) != 0 {
		t.Fatalf("empty directory: %+v %v", empty, err)
	}
	if err := session.Do(ctx, func(c *sftp.Client) error {
		for i := range 1200 {
			file, err := c.OpenFile(path.Join(dir, fmt.Sprintf("entry-%05d", i)), os.O_CREATE|os.O_EXCL|os.O_WRONLY)
			if err != nil {
				return err
			}
			if err := file.Close(); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	large, err := session.List(ctx, files.Path, dir)
	if err != nil || len(large.Entries) != 1200 {
		t.Fatalf("large directory: %d entries %v", len(large.Entries), err)
	}
	if _, err := session.List(ctx, "", "/root"); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("expected permission failure: %v", err)
	}
	if _, err := session.List(ctx, "", "/home/portpilot/does-not-exist"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected missing directory failure: %v", err)
	}

	profile = profileFor(t, "no-sftp", f.endpoints.NoSFTP, storage.AuthPassword)
	secrets[profile.ID] = fixturePassword
	route = connectApproved(t, ctx, connector, trust, []storage.ServerProfile{profile}, secrets)
	if _, err := connections.OpenSFTP(ctx, route); err == nil || !strings.Contains(err.Error(), "SFTP 子系统") {
		t.Fatalf("expected SFTP setup failure: %v", err)
	}
	select {
	case <-route.Done():
	case <-time.After(3 * time.Second):
		t.Fatal("failed SFTP subsystem retained SSH route")
	}
}
