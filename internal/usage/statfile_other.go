//go:build !linux

package usage

import (
	"os"
	"syscall"
)

// statFile is os.Stat reduced to size and mtime; see statfile_linux.go.
func statFile(path string, _ *syscall.Stat_t) (size, modNS int64, ok bool) {
	fi, err := os.Stat(path)
	if err != nil {
		return 0, 0, false
	}
	return fi.Size(), fi.ModTime().UnixNano(), true
}
