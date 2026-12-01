package usage

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// W18: a transcript whose account is missing for one update, or whose
// projects directory cannot be listed for one, keeps its offset. Dropping it
// restarted the file at 0 when the account came back and counted every line
// in the window again: 2 events became 4, then 6.
func TestAccountFlapDoesNotDoubleCount(t *testing.T) {
	dir := t.TempDir()
	acct := filepath.Join(dir, ".claude")
	repo := filepath.Join(dir, "repo")
	now := time.Now()
	writeTranscript(t, acct, "sess-1",
		bashRec(repo, "sess-1", now.Add(-time.Hour), `graphify query "x"`),
		bashRec(repo, "sess-1", now.Add(-time.Minute), `graft ask "y"`))
	x := New()
	a := Options{Accounts: []Account{{Name: "default", Dir: acct}}, Now: now}
	events := func() int { return x.Summarize(Window{Days: 7, Now: now}).Events }
	update := func(o Options) {
		t.Helper()
		if err := x.Update(context.Background(), o); err != nil {
			t.Fatal(err)
		}
	}

	update(a)
	if n := events(); n != 2 {
		t.Fatalf("first update: %d events, want 2", n)
	}

	update(Options{Now: now}) // the account is not listed for one tick
	update(a)
	if n := events(); n != 2 {
		t.Fatalf("after the account flapped: %d events, want 2", n)
	}

	pd := filepath.Join(acct, "projects")
	if err := os.Chmod(pd, 0); err != nil {
		t.Fatal(err)
	}
	update(a) // its listing fails for one tick
	if err := os.Chmod(pd, 0o755); err != nil {
		t.Fatal(err)
	}
	update(a)
	if n := events(); n != 2 {
		t.Fatalf("after an unreadable projects dir: %d events, want 2", n)
	}

	// A transcript deleted from a directory that was listed is still forgotten.
	if err := os.Remove(filepath.Join(pd, "-tmp-repo", "sess-1.jsonl")); err != nil {
		t.Fatal(err)
	}
	update(a)
	if len(x.Files) != 0 {
		t.Fatalf("a deleted transcript is still tracked: %v", x.Files)
	}
}

// W37: a transcript untouched for a day is re-statted once a minute, not on
// every tick; a recent one is still picked up on the next tick.
func TestOldTranscriptsAreRestattedOnceAMinute(t *testing.T) {
	dir := t.TempDir()
	acct := filepath.Join(dir, ".claude")
	repo := filepath.Join(dir, "repo")
	now := time.Now()
	old := writeTranscript(t, acct, "old", bashRec(repo, "old", now.Add(-48*time.Hour), `graft ask "a"`))
	if err := os.Chtimes(old, now.Add(-48*time.Hour), now.Add(-48*time.Hour)); err != nil {
		t.Fatal(err)
	}
	writeTranscript(t, acct, "new", bashRec(repo, "new", now.Add(-time.Minute), `graft ask "b"`))
	x := New()
	at := func(d time.Duration) Options {
		return Options{Accounts: []Account{{Name: "default", Dir: acct}}, Now: now.Add(d)}
	}
	events := func() int { return x.Summarize(Window{Days: 7, Now: now}).Events }
	if err := x.Update(context.Background(), at(0)); err != nil {
		t.Fatal(err)
	}
	if n := events(); n != 2 {
		t.Fatalf("first update: %d events, want 2", n)
	}

	// Both sessions resume.
	writeTranscript(t, acct, "old", bashRec(repo, "old", now.Add(-30*time.Second), `graft ask "c"`))
	writeTranscript(t, acct, "new", bashRec(repo, "new", now.Add(-30*time.Second), `graft ask "d"`))

	if err := x.Update(context.Background(), at(10*time.Second)); err != nil {
		t.Fatal(err)
	}
	if n := events(); n != 3 {
		t.Fatalf("10 s later: %d events, want 3 — the recent transcript at once, the day-old one not yet", n)
	}
	if err := x.Update(context.Background(), at(61*time.Second)); err != nil {
		t.Fatal(err)
	}
	if n := events(); n != 4 {
		t.Fatalf("61 s later: %d events, want 4 — the day-old transcript re-statted", n)
	}
}

// TestWarmUpdateWithOldTranscriptsAllocs pins W37's cost: a warm update over
// 2 000 day-old transcripts allocated one per transcript for the stat's path
// copy (2 007 allocs on this fixture before, 7 after): it stats none of them.
func TestWarmUpdateWithOldTranscriptsAllocs(t *testing.T) {
	dir := t.TempDir()
	acct := filepath.Join(dir, ".claude")
	repo := filepath.Join(dir, "repo")
	now := time.Now()
	for i := range 2000 {
		s := fmt.Sprintf("s%04d", i)
		p := writeTranscript(t, acct, s, bashRec(repo, s, now.Add(-48*time.Hour), `graft ask "a"`))
		if err := os.Chtimes(p, now.Add(-48*time.Hour), now.Add(-48*time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	// Directories as old as their files, so their listings are trusted
	// (racyWindow) and the cost measured is the per-transcript one.
	for _, d := range []string{filepath.Join(acct, "projects"), filepath.Join(acct, "projects", "-tmp-repo")} {
		if err := os.Chtimes(d, now.Add(-48*time.Hour), now.Add(-48*time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	x := New()
	opts := Options{Accounts: []Account{{Name: "default", Dir: acct}}, Now: now}
	if err := x.Update(context.Background(), opts); err != nil {
		t.Fatal(err)
	}
	n := testing.AllocsPerRun(10, func() { _ = x.Update(context.Background(), opts) })
	t.Logf("warm Update over 2000 old transcripts: %.0f allocs", n)
	if n > 200 {
		t.Fatalf("warm Update allocated %.0f times, want at most 200", n)
	}
}
