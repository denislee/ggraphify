package ui

import "testing"

// TestCoalescerFoldsABurst pins W1: any number of job transitions inside the
// delay schedule one flush, and a transition after it fires schedules the next.
func TestCoalescerFoldsABurst(t *testing.T) {
	var queued []func() bool
	c := coalescer{add: func(_ uint, f func() bool) { queued = append(queued, f) }}
	runs := 0
	run := func() { runs++ }
	for i := 0; i < 900; i++ {
		c.mark(jobsFlushDelay, run)
	}
	if len(queued) != 1 {
		t.Fatalf("900 marks scheduled %d flushes, want 1", len(queued))
	}
	if again := queued[0](); again {
		t.Fatal("flush asked to repeat")
	}
	if runs != 1 {
		t.Fatalf("runs = %d", runs)
	}
	c.mark(jobsFlushDelay, run)
	if len(queued) != 2 {
		t.Fatalf("a mark after the flush did not schedule another (%d)", len(queued))
	}
}

// TestTickLive pins W6: the tick repaints Job while something runs and the
// age columns once a minute, and never the scan-driven columns.
func TestTickLive(t *testing.T) {
	for _, c := range columns {
		idle := tickLive(c.ID, false, false)
		if idle {
			t.Errorf("%s repainted on an idle tick", c.ID)
		}
		want := c.ID == "job"
		if got := tickLive(c.ID, true, false); got != want {
			t.Errorf("%s running tick = %v, want %v", c.ID, got, want)
		}
		want = c.ID == "job" || c.ID == "built"
		if got := tickLive(c.ID, false, true); got != want {
			t.Errorf("%s minute tick = %v, want %v", c.ID, got, want)
		}
	}
}
