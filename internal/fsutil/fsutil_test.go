package fsutil

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestWriteFileAtomic(t *testing.T) {
	for _, perm := range []os.FileMode{0o600, 0o644, 0o640} {
		t.Run(perm.String(), func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "out.txt")
			data := []byte("hello atomic")

			if err := WriteFileAtomic(path, data, perm); err != nil {
				t.Fatalf("WriteFileAtomic: %v", err)
			}

			got, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("ReadFile: %v", err)
			}
			if string(got) != string(data) {
				t.Fatalf("content = %q, want %q", got, data)
			}

			fi, err := os.Stat(path)
			if err != nil {
				t.Fatalf("Stat: %v", err)
			}
			if fi.Mode().Perm() != perm {
				t.Fatalf("perm = %v, want %v", fi.Mode().Perm(), perm)
			}

			entries, err := os.ReadDir(dir)
			if err != nil {
				t.Fatalf("ReadDir: %v", err)
			}
			if len(entries) != 1 || entries[0].Name() != "out.txt" {
				t.Fatalf("directory entries = %v, want exactly [out.txt]", entryNames(entries))
			}
		})
	}

	t.Run("rewrite replaces content", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "out.txt")
		if err := WriteFileAtomic(path, []byte("first content"), 0o644); err != nil {
			t.Fatalf("first write: %v", err)
		}
		if err := WriteFileAtomic(path, []byte("second"), 0o644); err != nil {
			t.Fatalf("second write: %v", err)
		}
		got, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("ReadFile: %v", err)
		}
		if string(got) != "second" {
			t.Fatalf("content = %q, want %q", got, "second")
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatalf("ReadDir: %v", err)
		}
		if len(entries) != 1 {
			t.Fatalf("directory entries = %v, want exactly one", entryNames(entries))
		}
	})
}

func TestWriteFileAtomicLeavesNoTempOnFailure(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "target")
	if err := os.Mkdir(path, 0o755); err != nil {
		t.Fatalf("Mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(path, "inside"), []byte("x"), 0o644); err != nil {
		t.Fatalf("WriteFile inside: %v", err)
	}

	if err := WriteFileAtomic(path, []byte("data"), 0o644); err == nil {
		t.Fatal("WriteFileAtomic over a non-empty directory returned nil error")
	}

	prefix := "." + filepath.Base(path) + ".tmp-"
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), prefix) {
			t.Fatalf("leftover temp file %q in %s", e.Name(), dir)
		}
	}
}

func entryNames(entries []os.DirEntry) []string {
	names := make([]string, len(entries))
	for i, e := range entries {
		names[i] = e.Name()
	}
	return names
}

func TestSkipValue(t *testing.T) {
	docs := []struct {
		name  string
		value string
	}{
		{"number", `42`},
		{"string with escapes", `"a\"}{["`},
		{"true", `true`},
		{"null", `null`},
		{"empty object", `{}`},
		{"empty array", `[]`},
		{"nested four levels", `{"a": [{"b": [{"c": "]"}]}, "}"], "d": {"e": [{"f": "}"}]}}`},
	}

	for _, tc := range docs {
		t.Run(tc.name, func(t *testing.T) {
			doc := `{"skip": ` + tc.value + `, "next": 1}`
			dec := json.NewDecoder(strings.NewReader(doc))

			tok, err := dec.Token()
			if err != nil {
				t.Fatalf("opening token: %v", err)
			}
			if d, ok := tok.(json.Delim); !ok || d != '{' {
				t.Fatalf("opening token = %#v, want '{'", tok)
			}

			tok, err = dec.Token()
			if err != nil {
				t.Fatalf("key token: %v", err)
			}
			if key, ok := tok.(string); !ok || key != "skip" {
				t.Fatalf("key token = %#v, want %q", tok, "skip")
			}

			if err := SkipValue(dec); err != nil {
				t.Fatalf("SkipValue(%s): %v", tc.value, err)
			}

			tok, err = dec.Token()
			if err != nil {
				t.Fatalf("next token: %v", err)
			}
			if next, ok := tok.(string); !ok || next != "next" {
				t.Fatalf("token after SkipValue = %#v, want %q", tok, "next")
			}
		})
	}

	t.Run("truncated mid-value", func(t *testing.T) {
		dec := json.NewDecoder(strings.NewReader(`{"skip": [1, {"a": `))
		if _, err := dec.Token(); err != nil {
			t.Fatalf("opening token: %v", err)
		}
		if _, err := dec.Token(); err != nil {
			t.Fatalf("key token: %v", err)
		}
		if err := SkipValue(dec); err == nil {
			t.Fatal("SkipValue on truncated stream returned nil error")
		}
	})
}

func TestAppendStat(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "f")
	if err := os.WriteFile(path, []byte("1234567"), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	size := strconv.FormatInt(fi.Size(), 10)
	mtime := strconv.FormatInt(fi.ModTime().UnixNano(), 10)
	want := "n:" + size + "@" + mtime + "|"
	if got := string(AppendStat(nil, "n", path)); got != want {
		t.Fatalf("AppendStat = %q, want %q", got, want)
	}

	if got := string(AppendStat(nil, "n", filepath.Join(dir, "missing"))); got != "n:-|" {
		t.Fatalf("AppendStat(missing) = %q, want %q", got, "n:-|")
	}

	b := AppendStat(nil, "a", path)
	b = AppendStat(b, "b", path)
	wantTwo := "a:" + size + "@" + mtime + "|" + "b:" + size + "@" + mtime + "|"
	if string(b) != wantTwo {
		t.Fatalf("AppendStat twice = %q, want %q", b, wantTwo)
	}
}

func TestLstatHelpers(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "file")
	content := []byte("some content")
	if err := os.WriteFile(path, content, 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}

	if !Lexists(path) {
		t.Fatal("Lexists(file) = false, want true")
	}

	link := filepath.Join(dir, "dangling")
	if err := os.Symlink(filepath.Join(dir, "no-such-target"), link); err != nil {
		t.Fatalf("Symlink: %v", err)
	}
	if !Lexists(link) {
		t.Fatal("Lexists(dangling symlink) = false, want true")
	}

	if Lexists(filepath.Join(dir, "missing")) {
		t.Fatal("Lexists(missing) = true, want false")
	}

	mod, ok := LstatMod(path)
	if !ok {
		t.Fatal("LstatMod(file) ok = false, want true")
	}
	if mod != fi.ModTime().UnixNano() {
		t.Fatalf("LstatMod = %d, want %d", mod, fi.ModTime().UnixNano())
	}

	before := StatID(path)
	if before == (FileID{}) {
		t.Fatal("StatID(file) = zero FileID, want non-zero")
	}
	if before.Size != int64(len(content)) {
		t.Fatalf("StatID size = %d, want %d", before.Size, len(content))
	}
	if got := StatID(filepath.Join(dir, "missing")); got != (FileID{}) {
		t.Fatalf("StatID(missing) = %+v, want zero FileID", got)
	}

	replacement := filepath.Join(dir, "replacement")
	if err := os.WriteFile(replacement, content, 0o644); err != nil {
		t.Fatalf("WriteFile replacement: %v", err)
	}
	if err := os.Rename(replacement, path); err != nil {
		t.Fatalf("Rename: %v", err)
	}
	if after := StatID(path); after == before {
		t.Fatalf("StatID unchanged after rename: %+v", after)
	}
}

func TestDirSize(t *testing.T) {
	dir := t.TempDir()
	sub := filepath.Join(dir, "sub")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatalf("Mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "a"), []byte("abc"), 0o644); err != nil {
		t.Fatalf("WriteFile a: %v", err)
	}
	if err := os.WriteFile(filepath.Join(sub, "b"), []byte("12345"), 0o644); err != nil {
		t.Fatalf("WriteFile b: %v", err)
	}
	if got := DirSize(dir); got != 8 {
		t.Fatalf("DirSize = %d, want 8", got)
	}
	if got := DirSize(filepath.Join(dir, "missing")); got != 0 {
		t.Fatalf("DirSize(missing) = %d, want 0", got)
	}
}
