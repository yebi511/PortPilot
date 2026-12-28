package transfers

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"strings"
	"syscall"

	"github.com/pkg/sftp"
	"github.com/yebi511/PortPilot/internal/filesystem"
	"github.com/yebi511/PortPilot/internal/storage"
)

func (f FileSystem) Lstat(ctx context.Context, name string) (os.FileInfo, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if f.Remote == nil {
		return os.Lstat(name)
	}
	var info os.FileInfo
	err := f.Remote.Do(ctx, func(c *sftp.Client) error { var err error; info, err = c.Lstat(name); return err })
	return info, err
}

func identity(info os.FileInfo) *storage.TransferIdentity {
	entry := filesystem.Metadata("", info)
	id := ""
	if stat, ok := info.Sys().(*syscall.Stat_t); ok {
		id = fmt.Sprintf("%d:%d", stat.Dev, stat.Ino)
	}
	return &storage.TransferIdentity{Kind: entry.Kind, Size: entry.Size, ModifiedAt: entry.ModifiedAt.UTC(), FileID: id, Mode: entry.Mode}
}

func sameIdentity(a, b *storage.TransferIdentity) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Kind == b.Kind && a.Size == b.Size && a.ModifiedAt.Equal(b.ModifiedAt) && a.FileID == b.FileID
}

func sameDirectory(a, b *storage.TransferIdentity) bool {
	return a != nil && b != nil && a.Kind == "directory" && b.Kind == "directory" && a.FileID == b.FileID
}

func (f FileSystem) Identity(ctx context.Context, name string) (*storage.TransferIdentity, error) {
	info, err := f.Lstat(ctx, name)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return identity(info), nil
}

func (f FileSystem) Private(ctx context.Context, name string) error {
	if f.Remote == nil {
		return os.Chmod(name, 0600)
	}
	return f.Remote.Do(ctx, func(c *sftp.Client) error { return c.Chmod(name, 0600) })
}

func targetKey(task storage.TransferTask) string {
	if task.Direction == storage.Download {
		return "local:" + strings.ToLower(path.Clean(task.OriginalTarget))
	}
	destination := task.Route[len(task.Route)-1]
	return "remote:" + destination.Fingerprint + ":" + path.Clean(task.OriginalTarget)
}

var ErrUnsafeReplace = errors.New("服务器不支持安全的原子覆盖")

func (f FileSystem) Commit(ctx context.Context, partial, target string, replace bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if f.Remote == nil {
		if replace {
			return os.Rename(partial, target)
		}
		return filesystem.RenameExclusive(partial, target)
	}
	return f.Remote.Do(ctx, func(c *sftp.Client) error {
		if !replace {
			return c.Rename(partial, target)
		}
		if _, ok := c.HasExtension("posix-rename@openssh.com"); !ok {
			return ErrUnsafeReplace
		}
		return c.PosixRename(partial, target)
	})
}

type directoryItem struct {
	name string
	info *storage.TransferIdentity
	err  error
}

func (f FileSystem) ReadDir(ctx context.Context, name string) ([]directoryItem, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if f.Remote == nil {
		items, err := os.ReadDir(name)
		if err != nil {
			return nil, err
		}
		result := make([]directoryItem, 0, len(items))
		for _, item := range items {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			info, err := item.Info()
			entry := directoryItem{name: item.Name(), err: err}
			if err == nil {
				entry.info = identity(info)
			}
			result = append(result, entry)
		}
		return result, nil
	}
	var result []directoryItem
	err := f.Remote.Do(ctx, func(c *sftp.Client) error {
		items, err := c.ReadDirContext(ctx, name)
		if err != nil {
			return err
		}
		result = make([]directoryItem, 0, len(items))
		for _, item := range items {
			result = append(result, directoryItem{name: item.Name(), info: identity(item)})
		}
		return nil
	})
	return result, err
}

func (f FileSystem) Mkdir(ctx context.Context, name string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if f.Remote == nil {
		return os.Mkdir(name, 0755)
	}
	return f.Remote.Do(ctx, func(c *sftp.Client) error { return c.Mkdir(name) })
}
