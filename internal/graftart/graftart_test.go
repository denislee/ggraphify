package graftart

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

type fixture struct {
	t   *testing.T
	dir string
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not on PATH")
	}
	f := &fixture{t: t, dir: t.TempDir()}
	f.git("init", "-q")
	return f
}

func (f *fixture) git(args ...string) {
	f.t.Helper()
	cmd := exec.Command("git", append([]string{"-C", f.dir}, args...)...)
	if out, err := cmd.CombinedOutput(); err != nil {
		f.t.Fatalf("git %v: %v: %s", args, err, out)
	}
}

func (f *fixture) write(rel, content string) {
	f.t.Helper()
	p := filepath.Join(f.dir, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		f.t.Fatal(err)
	}
}

func TestExcludes(t *testing.T) {
	f := newFixture(t)
	f.write("AGENTS.md", "# agents") // tracked: the repository's own copy
	f.git("add", "AGENTS.md")
	f.write(".mcp.json", "{}") // untracked: graft's
	// opencode.json is deliberately never created.

	want := []string{".claude/skills/graft/", "/.mcp.json"}
	if got := Excludes(f.dir); !reflect.DeepEqual(got, want) {
		t.Fatalf("Excludes = %v, want %v", got, want)
	}
	if got := UntrackedRootFiles(f.dir); !reflect.DeepEqual(got, []string{".mcp.json"}) {
		t.Fatalf("UntrackedRootFiles = %v, want [.mcp.json]: a tracked or absent root file is not graft's", got)
	}
	if got := UntrackedRootFiles(t.TempDir()); got != nil {
		t.Fatalf("UntrackedRootFiles of a never-wired dir = %v, want none", got)
	}
}

// countGit puts a `git` on PATH that logs each spawn and then runs the real
// one, so the count holds whichever code path spawns it.
func countGit(t *testing.T) func() int {
	t.Helper()
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git is not on PATH")
	}
	bin, log := t.TempDir(), filepath.Join(t.TempDir(), "spawns")
	script := "#!/bin/sh\necho x >> '" + log + "'\nexec '" + realGit + "' \"$@\"\n"
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return func() int {
		b, _ := os.ReadFile(log)
		return strings.Count(string(b), "x")
	}
}

// W1: the drift pass every 45 s and gfy.Argv on the GTK thread both ask about
// the same three root files. An unchanged checkout must not spawn git again;
// a moved index must, and `git add` must flip a file to tracked.
func TestUntrackedIsMemoisedOnTheIndex(t *testing.T) {
	f := newFixture(t)
	f.write("AGENTS.md", "# agents")
	f.write(".mcp.json", "{}")
	f.write("opencode.json", "{}")
	spawns := countGit(t)

	all := []string{"AGENTS.md", ".mcp.json", "opencode.json"}
	if got := UntrackedRootFiles(f.dir); !reflect.DeepEqual(got, all) {
		t.Fatalf("UntrackedRootFiles = %v, want %v", got, all)
	}
	first := spawns()
	if first < 1 {
		t.Fatalf("first ask spawned %d times, want at least one", first)
	}
	for range 3 {
		Excludes(f.dir)
		UntrackedRootFiles(f.dir)
	}
	if n := spawns() - first; n != 0 {
		t.Fatalf("an unchanged checkout spawned git %d more times, want 0", n)
	}

	// Control: `git add` rewrites the index, so the answer is re-asked.
	time.Sleep(10 * time.Millisecond) // a distinct index mtime even on coarse clocks
	f.git("add", "AGENTS.md")
	before := spawns()
	if got := UntrackedRootFiles(f.dir); !reflect.DeepEqual(got, all[1:]) {
		t.Fatalf("after git add, UntrackedRootFiles = %v, want %v", got, all[1:])
	}
	if spawns() == before {
		t.Fatal("a rewritten index must re-ask git")
	}

	// Removing a root file changes the key too, with no spawn needed to see it.
	if err := os.Remove(filepath.Join(f.dir, "opencode.json")); err != nil {
		t.Fatal(err)
	}
	if got := UntrackedRootFiles(f.dir); !reflect.DeepEqual(got, []string{".mcp.json"}) {
		t.Fatalf("after removing opencode.json, UntrackedRootFiles = %v", got)
	}
}

// A linked worktree's .git is a file naming its gitdir; the index the memo
// keys on lives there, not under the checkout.
func TestIndexPathFollowsAWorktreeGitFile(t *testing.T) {
	f := newFixture(t)
	f.write("README", "x")
	f.git("add", "README")
	f.git("-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", "init")
	wt := filepath.Join(t.TempDir(), "wt")
	f.git("worktree", "add", "-q", wt)

	idx, ok := indexPath(wt)
	if !ok {
		t.Fatal("indexPath found no index for a linked worktree")
	}
	if _, err := os.Stat(idx); err != nil || !strings.Contains(idx, filepath.Join(".git", "worktrees")) {
		t.Fatalf("indexPath = %q (%v), want the worktree's own index under .git/worktrees", idx, err)
	}
}
