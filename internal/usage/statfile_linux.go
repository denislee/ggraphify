//go:build linux

package usage

import "syscall"

// statFile is os.Stat reduced to the two numbers Update compares, into a
// Stat_t the caller reuses. os.Stat allocates a FileInfo (and its name) per
// call, and a warm Update stats every transcript — about 3k per 2 s tick —
// to learn that almost none of them moved.
func statFile(path string, st *syscall.Stat_t) (size, modNS int64, ok bool) {
	if err := syscall.Stat(path, st); err != nil {
		return 0, 0, false
	}
	return st.Size, st.Mtim.Sec*1e9 + st.Mtim.Nsec, true
}
