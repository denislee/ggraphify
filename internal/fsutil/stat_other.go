//go:build !linux

package fsutil

import "os"

func statSizeMod(path string) (size, modNS int64, ok bool) {
	fi, err := os.Stat(path)
	if err != nil {
		return 0, 0, false
	}
	return fi.Size(), fi.ModTime().UnixNano(), true
}
