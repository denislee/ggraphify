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

// StatID is p's FileID, or the zero FileID when p cannot be stat'ed. The inode
// is not portable and is left zero here.
func StatID(p string) FileID {
	fi, err := os.Stat(p)
	if err != nil {
		return FileID{}
	}
	return FileID{Size: fi.Size(), ModNS: fi.ModTime().UnixNano()}
}

func lstatMod(path string) (modNS int64, ok bool) {
	fi, err := os.Lstat(path)
	if err != nil {
		return 0, false
	}
	return fi.ModTime().UnixNano(), true
}
