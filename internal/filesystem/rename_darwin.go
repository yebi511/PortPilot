package filesystem

import "golang.org/x/sys/unix"

// macOS provides an atomic rename which fails if the destination already
// exists, including when a competing process creates it during a rename.
func RenameExclusive(source, target string) error {
	return unix.RenamexNp(source, target, unix.RENAME_EXCL)
}
