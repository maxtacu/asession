package session

import "golang.org/x/sys/unix"

func renameExclusive(src, dest string) error {
	return unix.RenamexNp(src, dest, unix.RENAME_EXCL)
}
