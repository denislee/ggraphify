package usage

import (
	"strconv"
	"testing"
	"time"
)

// TestPendingSetRestoresOldestFirst pins W35: a restored set orders its calls
// by when they were first seen, so the maxPending eviction drops the oldest.
func TestPendingSetRestoresOldestFirst(t *testing.T) {
	base := time.Now()
	prev := map[string]pendingCall{}
	for i := 0; i < 50; i++ {
		prev["id"+strconv.Itoa(i)] = pendingCall{Seen: base.Add(time.Duration(50-i) * time.Second)}
	}
	p := newPendingSet(prev, base.Add(-time.Hour))
	for i := 1; i < len(p.order); i++ {
		if prev[p.order[i-1]].Seen.After(prev[p.order[i]].Seen) {
			t.Fatalf("order not oldest-first at %d: %v", i, p.order[:i+1])
		}
	}
	if p.order[0] != "id49" {
		t.Fatalf("oldest = %s, want id49", p.order[0])
	}
}
