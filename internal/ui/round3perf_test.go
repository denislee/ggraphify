package ui

import (
	"fmt"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/dns/ggraphify/internal/autofix"
	"github.com/dns/ggraphify/internal/board"
	"github.com/dns/ggraphify/internal/jobs"
	"github.com/dns/ggraphify/internal/ringbuf"
	"github.com/dns/ggraphify/internal/store"
)

// TestDockSkipsAnUnchangedTick pins W26: with the runner's Gen unchanged the
// dock tick builds neither the key nor the summary.
func TestDockSkipsAnUnchangedTick(t *testing.T) {
	entries := []dockEntry{
		{header: "Running", count: 1},
		{snap: jobs.Snapshot{ID: 1, Status: jobs.Running}},
		{header: "Queued"},
		{header: "Finished"},
	}
	d := &dockPane{key: dockKey(entries)}
	d.reloadJobsWith(entries)
	if n := testing.AllocsPerRun(100, func() { d.reloadJobsWith(entries) }); n != 0 {
		t.Fatalf("an unchanged tick allocated %.0f times, want 0", n)
	}
	if !sameEntries(entries, entries) || sameEntries(entries, slices.Clone(entries)) || sameEntries(nil, nil) {
		t.Fatal("sameEntries is not slice identity")
	}
}

// TestDiffJobRows pins W27: a transition in a 200-row J dialog rebuilds the
// rows that moved, not all of them.
func TestDiffJobRows(t *testing.T) {
	keys := func(ids []uint64, look func(uint64) string) []jobRowKey {
		out := make([]jobRowKey, len(ids))
		for i, id := range ids {
			out[i] = jobRowKey{id: id, look: look(id)}
		}
		return out
	}
	var oldIDs, curIDs []uint64
	for id := uint64(200); id >= 1; id-- {
		oldIDs = append(oldIDs, id)
	}
	curIDs = append(curIDs, 201)
	for id := uint64(200); id >= 2; id-- {
		curIDs = append(curIDs, id)
	}
	old := keys(oldIDs, func(id uint64) string {
		if id == 200 {
			return "run"
		}
		return "ok"
	})
	cur := keys(curIDs, func(id uint64) string {
		if id == 201 {
			return "queued"
		}
		return "ok"
	})
	from, ok := diffJobRows(old, cur)
	if !ok {
		t.Fatal("ordered lists were not diffed")
	}
	builds := 0
	for i, j := range from {
		if j < 0 {
			builds++
			if i > 1 {
				t.Errorf("row %d (id %d) rebuilt", i, cur[i].id)
			}
			continue
		}
		if old[j].id != cur[i].id {
			t.Errorf("row %d kept old row %d (id %d), want id %d", i, j, old[j].id, cur[i].id)
		}
	}
	if builds != 2 {
		t.Fatalf("built %d rows, want 2 of %d", builds, len(cur))
	}
	if from, _ := diffJobRows(old, old); slices.Contains(from, -1) {
		t.Fatal("an unchanged list rebuilt a row")
	}
	same := func(uint64) string { return "ok" }
	if _, ok := diffJobRows(keys([]uint64{3, 2, 1}, same), keys([]uint64{2, 3, 1}, same)); ok {
		t.Fatal("a reordered list was diffed")
	}
}

// TestTextSyncSlidingWindow pins W11: a log past its window is synced by
// trimming the head and appending the tail, not by a full redraw per tick —
// and the view is exactly the window every time.
func TestTextSyncSlidingWindow(t *testing.T) {
	sim := func(t *testing.T, buf *ringbuf.Buf, ticks int, line func(n int) string, window func() string) int {
		t.Helper()
		var ts textSync
		view, fulls, n := "", 0, 0
		for tick := 0; tick < ticks; tick++ {
			for k := 0; k < 3; k++ {
				_, _ = buf.WriteString(line(n))
				n++
			}
			s := window()
			op := ts.plan(s)
			if op.full {
				fulls++
				view = op.text
			} else {
				view = op.head + view[op.cutBytes:] + op.text
			}
			if view != s {
				t.Fatalf("tick %d: the view is not the window", tick)
			}
		}
		return fulls
	}
	numbered := func(n int) string { return fmt.Sprintf("line %d some output text\n", n) }

	tail := ringbuf.New(0)
	if fulls := sim(t, tail, 600, numbered, func() string { return tail.Tail(400) }); fulls > 2*1800/400 {
		t.Errorf("Tail(400): %d full redraws over 1800 lines", fulls)
	} else {
		t.Logf("Tail(400): %d full redraws over 1800 lines", fulls)
	}

	ring := ringbuf.New(4096)
	if fulls := sim(t, ring, 600, numbered, ring.String); fulls > 9 {
		t.Errorf("String() past cap: %d full redraws", fulls)
	} else {
		t.Logf("String() past cap: %d full redraws", fulls)
	}

	same := ringbuf.New(0)
	sim(t, same, 200, func(int) string { return "same\n" }, func() string { return same.Tail(50) })
}

// TestProgressMemoDoesNotPinBuffers pins W24: the progress memo does not keep
// a dropped log buffer alive.
func TestProgressMemoDoesNotPinBuffers(t *testing.T) {
	reset := func() {
		progressMu.Lock()
		clear(progressMemo)
		progressMu.Unlock()
	}
	reset()
	t.Cleanup(reset)
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	line := strings.Repeat("x", 1023) + "\n"
	for i := 0; i < 250; i++ {
		b := ringbuf.New(0)
		for j := 0; j < 250; j++ {
			_, _ = b.WriteString(line)
		}
		jobProgress(&jobs.Snapshot{Status: jobs.Running, Log: b})
	}
	runtime.GC()
	runtime.GC()
	runtime.ReadMemStats(&after)
	if delta := int64(after.HeapAlloc) - int64(before.HeapAlloc); delta > 1<<20 {
		t.Fatalf("250 dropped buffers still hold %.1f MB", float64(delta)/(1<<20))
	}
}

// TestFolderKeyAndLabels pins W39: the folder key is computed without the
// labels, and the labels are the dropdown's list.
func TestFolderKeyAndLabels(t *testing.T) {
	rows := []board.Row{row("/git/a", false), row("/git/b", false)}
	key, groups := folderKey(rows)
	if key != groupKeyOf(len(rows), board.Groups(rows)) {
		t.Fatalf("key %q", key)
	}
	labels, paths := folderLabels(len(rows), groups)
	if len(labels) != len(groups)+1 || len(paths) != len(labels) || paths[0] != "" {
		t.Fatalf("labels %q paths %q", labels, paths)
	}
	if !strings.HasPrefix(labels[0], groupAllLabel) || !strings.Contains(labels[0], "(2)") {
		t.Fatalf("first label %q", labels[0])
	}
	// The unchanged-key path — every scan on a settled board — builds no
	// label strings.
	got := testing.AllocsPerRun(50, func() { folderKey(rows) })
	want := testing.AllocsPerRun(50, func() { groupKeyOf(len(rows), board.Groups(rows)) })
	if got > want {
		t.Fatalf("folderKey allocates %.0f, the groups and key alone %.0f: it builds more", got, want)
	}
}

// TestAutoFixPolicyOnce pins W39: one scan resolves the auto-fix policy once
// for both of its passes.
func TestAutoFixPolicyOnce(t *testing.T) {
	var calls atomic.Int32
	p := autoFixPolicyOnce(store.Defaults(), func(store.Settings) autofix.Policy {
		calls.Add(1)
		return autofix.Policy{Max: 7}
	})
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); p() }()
	}
	wg.Wait()
	if p().Max != 7 || calls.Load() != 1 {
		t.Fatalf("resolved %d times", calls.Load())
	}
}
