package connections

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"

	"github.com/pkg/sftp"
	"github.com/yebi511/PortPilot/internal/filesystem"
)

func remoteChild(directory, name string) (string, error) {
	if err := filesystem.ValidateName(name); err != nil {
		return "", err
	}
	if !path.IsAbs(directory) {
		return "", errors.New("远程目录必须为绝对路径")
	}
	return path.Join(directory, name), nil
}

func remoteEntry(p string) error {
	if !path.IsAbs(p) || path.Clean(p) == "/" {
		return errors.New("需要指定有效的远程文件或目录")
	}
	return nil
}

func (s *Session) Create(ctx context.Context, directory, name string, isDirectory bool) error {
	target, err := remoteChild(directory, name)
	if err != nil {
		return err
	}
	return s.Do(ctx, func(client *sftp.Client) error {
		if _, err := client.Lstat(target); err == nil {
			return fmt.Errorf("%q: %w", name, os.ErrExist)
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if isDirectory {
			return client.Mkdir(target)
		}
		file, err := client.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL)
		if err != nil {
			return err
		}
		return file.Close()
	})
}

func (s *Session) Rename(ctx context.Context, source, name string) error {
	if err := remoteEntry(source); err != nil {
		return err
	}
	target, err := remoteChild(path.Dir(source), name)
	if err != nil {
		return err
	}
	return s.Do(ctx, func(client *sftp.Client) error {
		if target == source {
			_, err := client.Lstat(source)
			return err
		}
		if _, err := client.Lstat(target); err == nil {
			return fmt.Errorf("%q: %w", name, os.ErrExist)
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return client.Rename(source, target)
	})
}

func (s *Session) Delete(ctx context.Context, target string) error {
	if err := remoteEntry(target); err != nil {
		return err
	}
	return s.Do(ctx, func(client *sftp.Client) error {
		return client.RemoveAll(target)
	})
}

func (s *Session) Stat(ctx context.Context, target string) (filesystem.Entry, error) {
	var result filesystem.Entry
	if !path.IsAbs(target) {
		return result, errors.New("远程路径必须为绝对路径")
	}
	err := s.Do(ctx, func(client *sftp.Client) error {
		info, err := client.Lstat(target)
		if err == nil {
			result = filesystem.Metadata(target, info)
		}
		return err
	})
	return result, err
}

func (s *Session) Chmod(ctx context.Context, target string, mode uint32) error {
	if err := remoteEntry(target); err != nil {
		return err
	}
	if mode > 07777 {
		return errors.New("权限必须在 0000 至 7777 范围内")
	}
	permissions := os.FileMode(mode & 0777)
	if mode&04000 != 0 {
		permissions |= os.ModeSetuid
	}
	if mode&02000 != 0 {
		permissions |= os.ModeSetgid
	}
	if mode&01000 != 0 {
		permissions |= os.ModeSticky
	}
	return s.Do(ctx, func(client *sftp.Client) error {
		info, err := client.Lstat(target)
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return errors.New("请直接选择符号链接指向的文件以修改权限")
		}
		return client.Chmod(target, permissions)
	})
}
