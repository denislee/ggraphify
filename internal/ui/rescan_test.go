package ui

import (
	"testing"
	"time"

	coreglib "github.com/diamondburned/gotk4/pkg/core/glib"
)

// TestRescanTimerRearms pins W10: changing the rescan interval replaces the
// armed source, so the new period applies without a restart. An unchanged
// period must leave the source alone.
func TestRescanTimerRearms(t *testing.T) {
	var periods []uint
	var removed []coreglib.SourceHandle
	next := coreglib.SourceHandle(0)
	rt := rescanTimer{
		add: func(sec uint, _ func() bool) coreglib.SourceHandle {
			periods = append(periods, sec)
			next++
			return next
		},
		remove: func(h coreglib.SourceHandle) { removed = append(removed, h) },
	}
	f := func() bool { return true }
	rt.set(30*time.Second, f)
	rt.set(30*time.Second, f)
	rt.set(10*time.Second, f)
	rt.set(time.Second, f) // floored at 2

	if want := []uint{30, 10, 2}; len(periods) != len(want) || periods[0] != 30 || periods[1] != 10 || periods[2] != 2 {
		t.Fatalf("armed periods = %v, want %v", periods, want)
	}
	if len(removed) != 2 || removed[0] != 1 || removed[1] != 2 {
		t.Fatalf("removed = %v, want [1 2]", removed)
	}
	if rt.every != 2 || rt.id != 3 {
		t.Fatalf("timer = every %d id %d", rt.every, rt.id)
	}
}
