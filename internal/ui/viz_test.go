package ui

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestVizKeyMovesOnRegenerate pins W11: a regenerated graph.html at the same
// path must give a new key, so show loads it again instead of keeping the old
// document.
func TestVizKeyMovesOnRegenerate(t *testing.T) {
	p := filepath.Join(t.TempDir(), "graph.html")
	if err := os.WriteFile(p, []byte("<html>old</html>"), 0o644); err != nil {
		t.Fatal(err)
	}
	fi, _ := os.Stat(p)
	before := vizKey(p, fi)
	fi, _ = os.Stat(p)
	if vizKey(p, fi) != before {
		t.Fatal("key moved without the file changing")
	}
	if err := os.WriteFile(p, []byte("<html>new graph</html>"), 0o644); err != nil {
		t.Fatal(err)
	}
	later := time.Now().Add(time.Second)
	_ = os.Chtimes(p, later, later)
	fi, _ = os.Stat(p)
	if vizKey(p, fi) == before {
		t.Fatal("regenerated file kept the old key")
	}
}
