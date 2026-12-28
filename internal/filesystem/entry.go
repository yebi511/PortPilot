package filesystem

import (
	"io/fs"
	"time"
)

type Entry struct {
	Name       string    `json:"name"`
	Path       string    `json:"path"`
	Kind       string    `json:"kind"`
	Size       int64     `json:"size"`
	ModifiedAt time.Time `json:"modifiedAt"`
	Mode       uint32    `json:"mode"`
}

type Directory struct {
	Path    string  `json:"path"`
	Entries []Entry `json:"entries"`
}

func Metadata(path string, info fs.FileInfo) Entry {
	kind := "other"
	switch {
	case info.Mode()&fs.ModeSymlink != 0:
		kind = "symlink"
	case info.IsDir():
		kind = "directory"
	case info.Mode().IsRegular():
		kind = "file"
	}
	mode := uint32(info.Mode().Perm())
	if info.Mode()&fs.ModeSetuid != 0 {
		mode |= 04000
	}
	if info.Mode()&fs.ModeSetgid != 0 {
		mode |= 02000
	}
	if info.Mode()&fs.ModeSticky != 0 {
		mode |= 01000
	}
	return Entry{Name: info.Name(), Path: path, Kind: kind, Size: info.Size(), ModifiedAt: info.ModTime(), Mode: mode}
}
