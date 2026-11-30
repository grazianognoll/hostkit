package actions

import "golang.org/x/sys/unix"

func (linuxHost) exchange(left, right string) error {
	return unix.Renameat2(unix.AT_FDCWD, left, unix.AT_FDCWD, right, unix.RENAME_EXCHANGE)
}
