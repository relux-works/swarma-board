//go:build aix || (solaris && !illumos)

package localfs

import (
	"errors"
	"os"
	"syscall"
)

// Closing any descriptor for the inode releases the process's record locks.
const processScopedLock = true

func unixLock(f *os.File, exclusive, release bool) error {
	lock := syscall.Flock_t{Type: syscall.F_RDLCK}
	if exclusive {
		lock.Type = syscall.F_WRLCK
	}
	if release {
		lock.Type = syscall.F_UNLCK
	}
	err := syscall.FcntlFlock(f.Fd(), syscall.F_SETLK, &lock)
	if errors.Is(err, syscall.EACCES) {
		return syscall.EAGAIN
	}
	return err
}
