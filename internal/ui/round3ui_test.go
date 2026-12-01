package ui

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/dns/ggraphify/internal/jobs"
	"github.com/dns/ggraphify/internal/store"
)

// TestActivityKeyMarksPause pins W9: pausing a job moves the popover's key, so
// its row (button, tooltip) is rebuilt like the dock's.
func TestActivityKeyMarksPause(t *testing.T) {
	run := activityKey([]jobs.Snapshot{{ID: 1, Status: jobs.Running}})
	paused := activityKey([]jobs.Snapshot{{ID: 1, Status: jobs.Running, Paused: true}})
	if run == paused {
		t.Fatalf("paused and running share the key %q", run)
	}
}

// TestActivityClosedPopoverNeverFills pins W5: a closed popover is not rebuilt
// however often the live set moves; it is filled when it is shown.
func TestActivityClosedPopoverNeverFills(t *testing.T) {
	filled, fills := "", 0
	for i := 0; i < 300; i++ {
		key := "k" + strconv.Itoa(i)
		fill, tick := activityAction(filled, key, false)
		if tick {
			t.Fatalf("closed popover ticked at %d", i)
		}
		if fill {
			fills++
			filled = key
		}
	}
	if fills != 0 {
		t.Fatalf("300 key changes with the popover closed filled it %d times, want 0", fills)
	}
	if fill, tick := activityAction(filled, "k299", true); !fill || tick {
		t.Fatalf("open on a moved key: fill=%v tick=%v, want a fill", fill, tick)
	}
	if fill, tick := activityAction("k299", "k299", true); fill || !tick {
		t.Fatalf("open on the same key: fill=%v tick=%v, want a tick", fill, tick)
	}
}

// TestCapActivity pins W5: the popover lists every running job and at most
// dockMaxQueuedRows queued ones, counting the rest.
func TestCapActivity(t *testing.T) {
	mk := func(running, queued int) []jobs.Snapshot {
		var live []jobs.Snapshot
		for i := 0; i < running; i++ {
			live = append(live, jobs.Snapshot{ID: uint64(len(live) + 1), Status: jobs.Running})
		}
		for i := 0; i < queued; i++ {
			live = append(live, jobs.Snapshot{ID: uint64(len(live) + 1), Status: jobs.Queued})
		}
		return live
	}
	shown, more := capActivity(mk(3, 100))
	if len(shown) != 3+dockMaxQueuedRows || more != 100-dockMaxQueuedRows {
		t.Fatalf("3+100: shown %d more %d, want %d and %d", len(shown), more, 3+dockMaxQueuedRows, 100-dockMaxQueuedRows)
	}
	for i := 0; i < 3; i++ {
		if shown[i].Status != jobs.Running {
			t.Fatalf("row %d is %v, want the running jobs first", i, shown[i].Status)
		}
	}
	if shown, more := capActivity(mk(3, 10)); len(shown) != 13 || more != 0 {
		t.Fatalf("3+10: shown %d more %d, want 13 and 0", len(shown), more)
	}
}

// TestJobsMoveFilter pins W8: a job transition re-filters under the state
// chips, and only under those.
func TestJobsMoveFilter(t *testing.T) {
	for _, id := range []string{"running", "stale", "fresh", "broken", "raw", "none"} {
		if !jobsMoveFilter(id) {
			t.Errorf("%q: a transition must re-filter", id)
		}
	}
	for _, id := range []string{"", filterBehind, filterGap} {
		if jobsMoveFilter(id) {
			t.Errorf("%q: a transition cannot move this chip", id)
		}
	}
}

// TestRefreshKeepsAFullRequestMidScan pins W20: Rescan pressed while a scan
// runs is replayed as a full refresh, not an ordinary one.
func TestRefreshKeepsAFullRequestMidScan(t *testing.T) {
	a := &App{refreshing: true}
	a.refresh(true)
	a.refresh(false)
	if again, full := a.takeDirty(); !again || !full {
		t.Fatalf("replay = (%v, %v), want a full one", again, full)
	}
	if again, full := a.takeDirty(); again || full {
		t.Fatalf("second take = (%v, %v), want nothing", again, full)
	}
	b := &App{refreshing: true}
	b.refresh(false)
	if again, full := b.takeDirty(); !again || full {
		t.Fatalf("plain replay = (%v, %v), want (true, false)", again, full)
	}
}

type fakeWin struct{ w, h, max int }

func (f *fakeWin) SetDefaultSize(w, h int) { f.w, f.h = w, h }
func (f *fakeWin) Maximize()               { f.max++ }

// TestRestoreWindowMaximizes pins W32: a window saved maximized comes back
// maximized, at its saved size underneath.
func TestRestoreWindowMaximizes(t *testing.T) {
	var f fakeWin
	if w := restoreWindow(&f, store.Geometry{Width: 800, Height: 600, Maximized: true}, true, 1, 2); w != 800 || f.w != 800 || f.h != 600 || f.max != 1 {
		t.Fatalf("maximized restore: w=%d win=%+v", w, f)
	}
	f = fakeWin{}
	restoreWindow(&f, store.Geometry{Width: 800, Height: 600}, true, 1, 2)
	if f.max != 0 {
		t.Fatalf("unmaximized geometry maximized the window")
	}
	f = fakeWin{}
	restoreWindow(&f, store.Geometry{Width: 800, Height: 600, Maximized: true}, false, 1, 2)
	if f.w != 1 || f.h != 2 || f.max != 0 {
		t.Fatalf("no saved geometry: win=%+v, want the start size", f)
	}
}

// TestSaveWarningIsStableAcrossAttempts pins W10: two failing saves give one
// warning text, so it is logged and toasted once, and it names the cause.
func TestSaveWarningIsStableAcrossAttempts(t *testing.T) {
	p := filepath.Join(t.TempDir(), "state.json")
	if err := os.MkdirAll(filepath.Join(p, "x"), 0o755); err != nil {
		t.Fatal(err)
	}
	st := store.Open(p)
	_ = st.Save()
	w1 := saveWarning(st)
	_ = st.Save()
	w2 := saveWarning(st)
	if w1 == "" || w1 != w2 {
		t.Fatalf("warnings %q and %q, want one non-empty text", w1, w2)
	}
	if strings.Contains(w1, ".state-") {
		t.Fatalf("warning names the temp file: %q", w1)
	}
	// It ends on the reason, which the cut of the full error dropped.
	var le *os.LinkError
	if !errors.As(st.SaveError(), &le) || !strings.HasSuffix(w1, le.Err.Error()) {
		t.Fatalf("warning %q does not give the cause of %v", w1, st.SaveError())
	}
}

// TestPersistJobsReloadsHistory pins W7: the debounced persist, which lands
// after the flush that built History, drops the History key so the list is
// rebuilt with the finished run in it.
func TestPersistJobsReloadsHistory(t *testing.T) {
	st := store.Open(filepath.Join(t.TempDir(), "state.json"))
	r := jobs.New(jobs.Options{})
	t.Cleanup(r.Close)
	a := &App{opts: Options{Store: st}, runner: r}
	var timers []func() bool
	a.persistSoon.add = func(_ uint, f func() bool) { timers = append(timers, f) }
	a.detail = &detailPane{a: a, histKey: "built before the persist"}
	a.persistJobsSoon()
	if len(timers) != 1 {
		t.Fatalf("%d persists scheduled", len(timers))
	}
	timers[0]()
	if a.detail.histKey != "" {
		t.Fatalf("histKey = %q after the persist fired, want it dropped", a.detail.histKey)
	}
}

// TestFlushRepaintsOnlyJobColumns pins W25: a job transition re-renders the
// two runner-driven columns, a usage publish the Used column, not all 13.
func TestFlushRepaintsOnlyJobColumns(t *testing.T) {
	a := &App{}
	counts := map[string]int{}
	for _, c := range columns {
		id := c.ID
		a.repaints = append(a.repaints, colRepaint{id: id, f: func() { counts[id]++ }})
	}
	if len(columns) < 13 {
		t.Fatalf("%d columns", len(columns))
	}
	total := func() (n int) {
		for _, v := range counts {
			n += v
		}
		return n
	}
	a.repaintColumns(jobColumns...)
	if total() != 2 || counts["state"] != 1 || counts["job"] != 1 {
		t.Fatalf("job flush rendered %v", counts)
	}
	clear(counts)
	a.repaintColumns("usage")
	if total() != 1 || counts["usage"] != 1 {
		t.Fatalf("usage publish rendered %v", counts)
	}
}
