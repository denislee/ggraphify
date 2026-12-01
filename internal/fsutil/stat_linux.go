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

// lstatMod is os.Lstat reduced to the mtime, without the FileInfo.
func lstatMod(path string) (modNS int64, ok bool) {
	var st syscall.Stat_t
	if err := syscall.Lstat(path, &st); err != nil {
		return 0, false
	}
	return st.Mtim.Sec*1e9 + st.Mtim.Nsec, true
}
