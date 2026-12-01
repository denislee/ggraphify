// Package fsutil holds the small filesystem helpers several packages had each
// written their own copy of: an existence test, a tree size, an atomic write,
// a JSON value skipper and the stat record the derivation caches key on.
package fsutil

import (
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
)

// Exists reports whether p can be stat'ed.
func Exists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// FileID is enough of a stat to tell that a file was rewritten: size, mtime
// and inode. git updates a ref by renaming a lock file into place, so the
// inode moves even when two writes of the same size land in one mtime tick.
// The zero FileID means the file could not be stat'ed.
type FileID struct {
	Size  int64
	ModNS int64
	Ino   uint64
}

// Lexists reports whether p can be lstat'ed, without allocating a FileInfo:
// the drift walk asks it of every directory it enters.
func Lexists(p string) bool {
	_, ok := lstatMod(p)
	return ok
}

// LstatMod is p's mtime in nanoseconds, not following a final symlink, without
// allocating a FileInfo. ok is false when p cannot be lstat'ed.
func LstatMod(p string) (modNS int64, ok bool) {
	return lstatMod(p)
}

// DirSize totals the regular files under dir, ignoring what it cannot read. A
// tree that is not there totals zero: the walk's own error is dropped on
// purpose, since every per-entry error is already swallowed.
func DirSize(dir string) int64 {
	var n int64
	_ = filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if fi, err := d.Info(); err == nil {
			n += fi.Size()
		}
		return nil
	})
	return n
}

// WriteFileAtomic writes data to path through a temp file in the same
// directory — chmod, write, fsync, close, rename — so a crash mid-write
// leaves the previous file rather than a truncated one. The temp file is
// removed on any failure.
func WriteFileAtomic(path string, data []byte, perm os.FileMode) (err error) {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = tmp.Close()
			_ = os.Remove(tmp.Name())
		}
	}()
	if err = tmp.Chmod(perm); err != nil {
		return err
	}
	if _, err = tmp.Write(data); err != nil {
		return err
	}
	if err = tmp.Sync(); err != nil {
		return err
	}
	if err = tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// SkipValue consumes one whole JSON value — scalar, object or array — from a
// token stream, so a streaming reader can step over a member it does not need.
func SkipValue(dec *json.Decoder) error {
	depth := 0
	for {
		tok, err := dec.Token()
		if err != nil {
			return err
		}
		if d, ok := tok.(json.Delim); ok {
			switch d {
			case '{', '[':
				depth++
			default:
				depth--
			}
		}
		if depth == 0 {
			return nil
		}
	}
}

// AppendStat appends name, then path's "size@mtime-ns" (or "-" when it cannot
// be stat'ed), then "|": the per-file record the graph and graft caches build
// their keys from.
func AppendStat(b []byte, name, path string) []byte {
	b = append(b, name...)
	b = append(b, ':')
	if size, mod, ok := statSizeMod(path); ok {
		b = strconv.AppendInt(b, size, 10)
		b = append(b, '@')
		b = strconv.AppendInt(b, mod, 10)
	} else {
		b = append(b, '-')
	}
	return append(b, '|')
}
