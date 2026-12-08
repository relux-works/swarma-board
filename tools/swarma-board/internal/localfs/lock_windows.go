package localfs

import (
	"errors"
	"os"
	"syscall"
	"unsafe"
)

var (
	kernel     = syscall.NewLazyDLL("kernel32.dll")
	lockFile   = kernel.NewProc("LockFileEx")
	unlockFile = kernel.NewProc("UnlockFileEx")
)

func tryOtherLock(f *os.File, exclusive bool) (bool, error) {
	const failImmediately = 1
	const exclusiveLock = 2
	const lockViolation = syscall.Errno(33)
	flags := uintptr(failImmediately)
	if exclusive {
		flags |= exclusiveLock
	}
	var offset syscall.Overlapped
	ok, _, err := lockFile.Call(f.Fd(), flags, 0, 1, 0, uintptr(unsafe.Pointer(&offset)))
	if ok != 0 {
		return true, nil
	}
	if errors.Is(err, lockViolation) {
		return false, nil
	}
	return false, err
}

func releaseOtherLock(f *os.File) {
	var offset syscall.Overlapped
	unlockFile.Call(f.Fd(), 0, 1, 0, uintptr(unsafe.Pointer(&offset)))
}
