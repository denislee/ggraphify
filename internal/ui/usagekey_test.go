package ui

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/dns/ggraphify/internal/usage"
)

// appendBashCall writes one graphify call into a fake Claude Code account, in
// the transcript layout usage.Update reads.
func appendBashCall(t *testing.T, acct, repo string, at time.Time) {
	t.Helper()
	dir := filepath.Join(acct, "projects", "-tmp-repo")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(filepath.Join(dir, "sess-1.jsonl"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	b, _ := json.Marshal(map[string]any{
		"type": "assistant", "timestamp": at.Format(time.RFC3339Nano),
		"cwd": repo, "sessionId": "sess-1",
		"message": map[string]any{"content": []any{
			map[string]any{"type": "tool_use", "name": "Bash",
				"input": map[string]any{"command": `graphify query "how"`}},
		}},
	})
	if _, err := f.Write(append(b, '\n')); err != nil {
		t.Fatal(err)
	}
}

// W12: with Watch on, every 2 s republish ran Summarize, SessionCount,
// SessionRolls, Recents and a 10 KB signature before it could find that
// nothing had moved. A rollup whose generation has not moved is not asked.
func TestUsageRenderSkipsQueriesOnAnUnchangedRollup(t *testing.T) {
	gtkOrSkip(t)
	t.Setenv("HOME", t.TempDir())
	dir := t.TempDir()
	acct, repo := filepath.Join(dir, ".claude"), filepath.Join(dir, "repo")
	accts := []usage.Account{{Name: "default", Dir: acct}}
	appendBashCall(t, acct, repo, time.Now().Add(-time.Hour))

	a := &App{usage: usage.New(), usageAccts: accts}
	update := func() {
		t.Helper()
		if err := a.usage.Update(context.Background(), usage.Options{Accounts: accts}); err != nil {
			t.Fatal(err)
		}
	}
	update()
	p := a.newUsagePane()
	p.reload()

	calls := 0
	orig := usageSummarize
	usageSummarize = func(x *usage.Index, w usage.Window) usage.Summary { calls++; return orig(x, w) }
	t.Cleanup(func() { usageSummarize = orig })

	update() // nothing new on disk
	p.render(false)
	p.render(false)
	if calls != 0 {
		t.Errorf("two renders over an unchanged rollup ran Summarize %d times, want 0", calls)
	}

	// Control: a new call on disk moves the generation, and the page repaints.
	gen := a.usage.Gen()
	appendBashCall(t, acct, repo, time.Now())
	update()
	if a.usage.Gen() == gen {
		t.Fatal("a new event on disk did not move the rollup's generation")
	}
	if raceOn {
		t.Skip("the repaint half needs a build without -race (see raceOn)")
	}
	before := p.sig
	p.render(false)
	if calls != 1 || p.sig == before {
		t.Errorf("after a new event: Summarize ran %d times (want 1), repainted=%v", calls, p.sig != before)
	}
}

// W12: the board's per-row window is not recomputed for a rollup, a board and
// a day that have not moved.
func TestPublishUsageSkipsAnUnchangedRollup(t *testing.T) {
	a := &App{usage: usage.New(), usageUses: map[string]usage.RepoUse{}}
	calls := 0
	orig := usageRepoUses
	usageRepoUses = func(x *usage.Index, repos []string, w usage.Window) map[string]usage.RepoUse {
		calls++
		return orig(x, repos, w)
	}
	t.Cleanup(func() { usageRepoUses = orig })

	a.publishUsage(nil, 1)
	a.publishUsage(nil, 1)
	if calls != 1 {
		t.Errorf("two publishes of one rollup ran RepoUses %d times, want 1", calls)
	}
	a.publishUsage(nil, 2) // the board's rows moved
	if calls != 2 {
		t.Errorf("a new row generation did not recompute: %d calls", calls)
	}
}
