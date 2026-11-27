package globalgraph

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func writeOneManifest(t *testing.T, src string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "global-manifest.json")
	body := `{"version":1,"repos":{"alpha":{"source_path":"` + src + `","node_count":3,"edge_count":2,"added_at":"2026-01-01T00:00:00Z"}}}`
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// TestByGraphResolvesOnce pins W16: a member found by its written spelling and
// a repeated miss each cost at most one symlink resolution, not one per ask.
func TestByGraphResolvesOnce(t *testing.T) {
	dir := t.TempDir()
	graph := filepath.Join(dir, "graph.json")
	if err := os.WriteFile(graph, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	m := Load(writeOneManifest(t, graph))
	calls := 0
	orig := evalSymlinks
	evalSymlinks = func(p string) (string, error) { calls++; return orig(p) }
	t.Cleanup(func() { evalSymlinks = orig })

	for i := 0; i < 50; i++ {
		if _, ok := m.ByGraph(graph); !ok {
			t.Fatal("member not found")
		}
	}
	miss := filepath.Join(dir, "other", "graph.json")
	for i := 0; i < 50; i++ {
		if _, ok := m.ByGraph(miss); ok {
			t.Fatal("non-member found")
		}
	}
	if calls > 1 {
		t.Fatalf("100 lookups resolved symlinks %d times", calls)
	}
}

// TestCacheKeepsUnchangedManifest pins W16: past the old 5 s window, an
// unchanged file is served from memory; a changed one is re-read.
func TestCacheKeepsUnchangedManifest(t *testing.T) {
	p := writeOneManifest(t, "/x/graph.json")
	var c Cache
	m1 := c.LoadFrom(p)
	c.at = time.Now().Add(-10 * time.Second)
	if m2 := c.LoadFrom(p); m2 != m1 {
		t.Fatal("unchanged manifest re-read after 10 s")
	}
	later := time.Now().Add(time.Minute)
	if err := os.WriteFile(p, []byte(`{"version":1,"repos":{}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(p, later, later)
	if m3 := c.LoadFrom(p); m3 == m1 || m3.Len() != 0 {
		t.Fatal("changed manifest not re-read")
	}
}
