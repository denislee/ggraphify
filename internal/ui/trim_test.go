package ui

import (
	"sync/atomic"
	"testing"
	"time"
)

func TestTrimmerSoonIsThrottled(t *testing.T) {
	var calls atomic.Int32
	clock := time.Unix(1_000_000, 0)
	done := make(chan struct{}, 4)
	tr := &trimmer{
		now:  func() time.Time { return clock },
		trim: func() { calls.Add(1); done <- struct{}{} },
	}
	// settle waits for every trim started so far to finish, then reports how
	// many have run in total.
	settle := func(want int32) {
		t.Helper()
		deadline := time.After(2 * time.Second)
		for calls.Load() < want {
			select {
			case <-done:
			case <-deadline:
				t.Fatalf("trim calls = %d, want %d", calls.Load(), want)
			}
		}
		for tr.running.Load() {
			time.Sleep(time.Millisecond)
		}
		if got := calls.Load(); got != want {
			t.Fatalf("trim calls = %d, want %d", got, want)
		}
	}
	tr.soon()
	settle(1) // the first soon() trims
	clock = clock.Add(trimAfterGap / 2)
	tr.soon()
	time.Sleep(10 * time.Millisecond)
	settle(1) // within the gap it does not
	clock = clock.Add(trimAfterGap)
	tr.soon()
	settle(2) // after the gap it does
	// The periodic path ignores the gap.
	tr.run(false)
	settle(3)
	var nilT *trimmer
	nilT.soon() // a nil trimmer is a no-op, not a panic
}

func TestMallocTrimRuns(t *testing.T) {
	mallocTrim() // must not crash
}
