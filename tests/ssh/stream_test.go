package sshfixture

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/pkg/sftp"
	"github.com/yebi511/PortPilot/internal/connections"
	"github.com/yebi511/PortPilot/internal/sshroute"
	"github.com/yebi511/PortPilot/internal/transfers"
	"golang.org/x/crypto/ssh"
)

func TestStreamRoundTrip(t *testing.T) {
	f := loadFixture(t)
	size := int64(3<<20) + 19
	if os.Getenv("PORTPILOT_LARGE_TRANSFER") == "1" {
		size = 4<<30 + 65539
	}
	ctx := context.Background()
	route, err := sshroute.Dial(ctx, []sshroute.Hop{{Address: f.endpoints.Direct, Config: f.config(ssh.Password(fixturePassword))}})
	if err != nil {
		t.Fatal(err)
	}
	session, err := connections.OpenSFTP(ctx, route)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	local := transfers.FileSystem{}
	remote := transfers.FileSystem{Remote: session}
	dir := t.TempDir()
	src, err := local.Open(ctx, filepath.Join(dir, "source"), os.O_CREATE|os.O_EXCL|os.O_RDWR)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	if err := src.Truncate(size); err != nil {
		t.Fatal(err)
	}
	for _, off := range []int64{0, size / 2, size - 32} {
		if _, err := src.WriteAt([]byte("portpilot-stream-test"), off); err != nil {
			t.Fatal(err)
		}
	}
	remoteName := fmt.Sprintf("/home/portpilot/files/stream-%d.bin", time.Now().UnixNano())
	defer session.Do(ctx, func(c *sftp.Client) error { return c.Remove(remoteName) })
	dst, err := remote.Open(ctx, remoteName, os.O_CREATE|os.O_EXCL|os.O_RDWR)
	if err != nil {
		t.Fatal(err)
	}
	defer dst.Close()
	start := time.Now()
	offset, err := transfers.CopyBytes(ctx, src, dst, 0, size, nil)
	if err != nil || offset != size {
		t.Fatalf("upload: %d %v", offset, err)
	}
	if err := dst.Sync(); err != nil {
		t.Fatal(err)
	}
	if info, err := dst.Stat(); err != nil || info.Size() != size {
		t.Fatalf("uploaded size: %v %v", info, err)
	}
	t.Logf("uploaded %d bytes in %s", size, time.Since(start))
	start = time.Now()
	result, err := local.Open(ctx, filepath.Join(dir, "result"), os.O_CREATE|os.O_EXCL|os.O_RDWR)
	if err != nil {
		t.Fatal(err)
	}
	defer result.Close()
	offset, err = transfers.CopyBytes(ctx, dst, result, 0, size, nil)
	if err != nil || offset != size {
		t.Fatalf("download: %d %v", offset, err)
	}
	t.Logf("downloaded %d bytes in %s", size, time.Since(start))
	hash := func(r io.ReaderAt) string {
		h := sha256.New()
		if _, err := io.Copy(h, io.NewSectionReader(r, 0, size)); err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("%x", h.Sum(nil))
	}
	if info, err := result.Stat(); err != nil || info.Size() != size {
		t.Fatalf("downloaded size: %v %v", info, err)
	}
	if hash(src) != hash(result) {
		t.Fatal("round trip SHA-256 mismatch")
	}
}
