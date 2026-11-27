package discover

import "testing"

// TestRootKeyCarriesDepth pins W35: a changed depth is a different walk.
func TestRootKeyCarriesDepth(t *testing.T) {
	o := Options{Roots: []string{t.TempDir()}, Depth: 2}
	k := rootKey(o)
	o.Depth = 4
	if rootKey(o) == k {
		t.Fatal("depth missing from the walk cache key")
	}
}
