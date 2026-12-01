package graphstate

import (
	"fmt"
	"testing"
)

// driftAllocsFixture is 40 directories of 10 files each, all in the manifest
// and unchanged: the warm shape of a drift pass, where nothing has moved and
// every allocation is overhead.
func driftAllocsFixture(t *testing.T) *fixture {
	f := newFixture(t)
	man := map[string]float64{}
	for d := range 40 {
		for i := range 10 {
			rel := fmt.Sprintf("pkg%02d/f%02d.go", d, i)
			f.write(rel, "package p")
			man[rel] = future()
		}
	}
	f.manifest(man)
	return f
}

// TestDriftOfAllocs pins W35: per walked entry the pass used to allocate a
// FileInfo (de.Info), a FileInfo per directory (isNestedCheckout's Lstat), a
// filepath.Rel result, plus a fresh 64 KB reader per manifest: 4 349 allocs and
// 385 KB a pass on this fixture before, 3 466 and 212 KB after.
func TestDriftOfAllocs(t *testing.T) {
	if raceEnabled {
		t.Skip("allocation budgets do not hold under -race")
	}
	f := driftAllocsFixture(t)
	DriftOf(f.repo, f.out, nil, Baseline{}) // warm the reader pool
	r := testing.Benchmark(func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if d := DriftOf(f.repo, f.out, nil, Baseline{}); len(d.Added)+len(d.Changed)+len(d.Removed) != 0 {
				b.Fatalf("unexpected drift %+v", d)
			}
		}
	})
	allocs, bytes := r.AllocsPerOp(), r.AllocedBytesPerOp()
	t.Logf("DriftOf: %d allocs, %d B per pass", allocs, bytes)
	if allocs > 3800 || bytes > 300<<10 {
		t.Fatalf("DriftOf: %d allocs, %d B per pass, want at most 3800 and 300 KiB", allocs, bytes)
	}
}
