package filesystem

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

type Local struct{}

func (Local) List(ctx context.Context, current, requested string) (Directory, error) {
	if err := ctx.Err(); err != nil {
		return Directory{}, err
	}
	if current == "" || requested == "~" || strings.HasPrefix(requested, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return Directory{}, err
		}
		if requested == "~" {
			requested = home
		} else if strings.HasPrefix(requested, "~/") {
			requested = filepath.Join(home, requested[2:])
		}
		if current == "" {
			current = home
		}
	}
	if !filepath.IsAbs(requested) {
		requested = filepath.Join(current, requested)
	}
	canonical, err := filepath.EvalSymlinks(requested)
	if err != nil {
		return Directory{}, err
	}
	entries, err := os.ReadDir(canonical)
	if err != nil {
		return Directory{}, err
	}
	result := Directory{Path: canonical, Entries: make([]Entry, 0, len(entries))}
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return Directory{}, err
		}
		info, err := entry.Info()
		if errors.Is(err, os.ErrNotExist) {
			continue // An entry may disappear during navigation.
		}
		if err != nil {
			return Directory{}, err
		}
		result.Entries = append(result.Entries, Metadata(filepath.Join(canonical, entry.Name()), info))
	}
	return result, nil
}

func localChild(directory, name string) (string, error) {
	if err := ValidateName(name); err != nil {
		return "", err
	}
	if !filepath.IsAbs(directory) {
		return "", errors.New("本地目录必须为绝对路径")
	}
	return filepath.Join(directory, name), nil
}

func localEntry(path string) error {
	if !filepath.IsAbs(path) || filepath.Clean(path) == "/" {
		return errors.New("需要指定有效的本地文件或目录")
	}
	return nil
}

func (Local) Create(ctx context.Context, directory, name string, isDirectory bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	target, err := localChild(directory, name)
	if err != nil {
		return err
	}
	if isDirectory {
		return os.Mkdir(target, 0755)
	}
	file, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0644)
	if err != nil {
		return err
	}
	return file.Close()
}

func (Local) Rename(ctx context.Context, source, name string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := localEntry(source); err != nil {
		return err
	}
	target, err := localChild(filepath.Dir(source), name)
	if err != nil {
		return err
	}
	if target == source {
		_, err := os.Lstat(source)
		return err
	}
	if err := RenameExclusive(source, target); err != nil {
		return fmt.Errorf("无法重命名 %q: %w", filepath.Base(source), err)
	}
	return nil
}

func (Local) Delete(ctx context.Context, target string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := localEntry(target); err != nil {
		return err
	}
	return os.RemoveAll(target)
}

func (Local) Stat(ctx context.Context, target string) (Entry, error) {
	if err := ctx.Err(); err != nil {
		return Entry{}, err
	}
	if !filepath.IsAbs(target) {
		return Entry{}, errors.New("本地路径必须为绝对路径")
	}
	info, err := os.Lstat(target)
	if err != nil {
		return Entry{}, err
	}
	return Metadata(target, info), nil
}
