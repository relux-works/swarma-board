//go:build !unix && !windows

package localfs

import (
	"errors"
	"io/fs"
	"os"
)

// On systems without a native file lock, an exclusive directory serializes
// access. An interrupted process can leave that directory behind.
func tryOtherLock(f *os.File, exclusive bool) (bool, error) {
	err := os.Mkdir(f.Name()+".held", 0700)
	if errors.Is(err, fs.ErrExist) {
		return false, nil
	}
	return err == nil, err
}

func releaseOtherLock(f *os.File) { _ = os.Remove(f.Name() + ".held") }
