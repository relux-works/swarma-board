//go:build !unix

package localfs

import (
	"context"
	"os"
)

const processScopedLock = false

func fileLock(ctx context.Context, f *os.File, exclusive bool) (func(), error) {
	err := retry(ctx, func() (bool, error) { return tryOtherLock(f, exclusive) })
	return func() { releaseOtherLock(f) }, err
}
