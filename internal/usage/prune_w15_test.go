package usage

import (
	"strconv"
	"testing"
	"time"
)

// TestPruneSteadyStateIsCheap pins W15: once Owners has been swept, a prune
// that drops nothing allocates nothing — no live-session set, no sort scratch.
// An expiring session still gets its owner swept.
func TestPruneSteadyStateIsCheap(t *testing.T) {
	now := time.Now()
	x := New()
	day := DayKey(now)
	x.Days[day] = &Day{Repos: map[string]*RepoDay{}}
	rd := &RepoDay{}
	x.Days[day].Repos["/r"] = rd
	for i := 0; i < 3000; i++ {
		id := "s" + strconv.Itoa(i)
		x.Sessions[id] = &SessionRoll{Last: now}
		x.Owners[id] = "acct"
		rd.Sessions = append(rd.Sessions, id)
	}
	for i := 0; i < 100; i++ {
		x.Recent = append(x.Recent, Event{At: now.Add(time.Duration(i) * time.Second)})
	}
	since, stale := now.Add(-24*time.Hour), now.Add(-48*time.Hour)
	x.prune(since, stale)
	if n := testing.AllocsPerRun(20, func() { x.prune(since, stale) }); n != 0 {
		t.Fatalf("steady prune allocated %v times", n)
	}
	// A session expiring removes its owner on that same prune.
	x.Owners["gone"] = "acct"
	x.Sessions["gone"] = &SessionRoll{Last: now.Add(-72 * time.Hour)}
	x.prune(since, stale)
	if _, ok := x.Owners["gone"]; ok {
		t.Fatal("owner of an expired session survived")
	}
}
