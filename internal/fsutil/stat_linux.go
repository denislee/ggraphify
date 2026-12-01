//go:build linux

package fsutil

import "syscall"

// statSizeMod is os.Stat without the FileInfo: the caches stat a dozen files
// per repository per tick, and only ever compare these two numbers.
func statSizeMod(path string) (size, modNS int64, ok bool) {
	var st syscall.Stat_t
	if err := syscall.Stat(path, &st); err != nil {
		return 0, 0, false
	}
	return st.Size, st.Mtim.Sec*1e9 + st.Mtim.Nsec, true
}

// StatID is p's FileID, or the zero FileID when p cannot be stat'ed.
func StatID(p string) FileID {
	var st syscall.Stat_t
	if err := syscall.Stat(p, &st); err != nil {
		return FileID{}
	}
	return FileID{Size: st.Size, ModNS: st.Mtim.Sec*1e9 + st.Mtim.Nsec, Ino: st.Ino}
}

// lstatMod is os.Lstat reduced to the mtime, without the FileInfo.
func lstatMod(path string) (modNS int64, ok bool) {
	var st syscall.Stat_t
	if err := syscall.Lstat(path, &st); err != nil {
		return 0, false
	}
	return st.Mtim.Sec*1e9 + st.Mtim.Nsec, true
}
