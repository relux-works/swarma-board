//go:build unix

package localfs

import (
	"context"
	"errors"
	"os"
	"syscall"
)

func fileLock(ctx context.Context, f *os.File, exclusive bool) (func(), error) {
	err := retry(ctx, func() (bool, error) {
		err := unixLock(f, exclusive, false)
		if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EINTR) || errors.Is(err, syscall.EAGAIN) {
			return false, nil
		}
		return err == nil, err
	})
	return func() { _ = unixLock(f, exclusive, true) }, err
}
