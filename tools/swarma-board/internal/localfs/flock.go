//go:build unix && !aix && (!solaris || illumos)

package localfs

import (
	"os"
	"syscall"
)

const processScopedLock = false

func unixLock(f *os.File, exclusive, release bool) error {
	mode := syscall.LOCK_SH
	if exclusive {
		mode = syscall.LOCK_EX
	}
	if release {
		mode = syscall.LOCK_UN
	}
	return syscall.Flock(int(f.Fd()), mode|syscall.LOCK_NB)
}
