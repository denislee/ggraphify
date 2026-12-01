package graftstate

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// W38: after a mass touch with no graft run since — a branch switch that
// restores identical bytes — every pass used to re-hash the same files. A
// file is now hashed once per stat; rewriting it hashes it again.
func TestTouchedFilesAreHashedOncePerStat(t *testing.T) {
	files := map[string]string{}
	for i := range 20 {
		files[fmt.Sprintf("f%02d.go", i)] = fmt.Sprintf("package f%d\n", i)
	}
	f := newFixture(t, true, files)
	for rel := range files {
		touch(t, filepath.Join(f.root, rel))
	}

	hashes := 0
	orig := hashFile
	hashFile = func(p string) (string, error) { hashes++; return orig(p) }
	t.Cleanup(func() { hashFile = orig })

	for pass := range 3 {
		i, _ := Read(Options{Repo: f.root})
		if i.Drift() {
			t.Fatalf("pass %d: touched but identical files drifted: %q", pass, i.DriftString())
		}
	}
	if hashes != len(files) {
		t.Fatalf("3 passes hashed %d times, want %d — once per touched file", hashes, len(files))
	}

	// Control: new bytes at a new stat are hashed again, and are drift.
	p := filepath.Join(f.root, "f00.go")
	write(t, p, "package changed\n")
	when := time.Now().Add(2 * time.Hour)
	if err := os.Chtimes(p, when, when); err != nil {
		t.Fatal(err)
	}
	hashes = 0
	i, _ := Read(Options{Repo: f.root})
	if hashes != 1 || i.DriftChanged != 1 {
		t.Fatalf("after a rewrite: %d hashes, DriftChanged %d; want 1 and 1", hashes, i.DriftChanged)
	}
}
