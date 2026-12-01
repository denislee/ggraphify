package graphstate

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func future() float64 { return float64(time.Now().Add(time.Hour).Unix()) }

// The bug this is the regression test for: a manifest entry the walk cannot
// reach — because its directory is gitignored, vendored or a nested checkout —
// was reported as removed on every tick, forever. The file is on disk and in
// the graph; nothing is missing. One real checkout showed −31 permanently.
func TestRemovedNeedsTheFileToBeGone(t *testing.T) {
	f := newFixture(t)
	f.graphJSON(1, 0, "")
	f.writeOut(".graphify_labels.json", `{"0":"Real"}`)
	f.write(".gitignore", ".pulumi-local/\n")
	f.write("a.go", "package a")
	f.write("stack/.pulumi-local/.pulumi/meta.yaml", "v: 1")
	f.write("vendor/dep/dep.go", "package dep")
	f.manifest(map[string]float64{
		"a.go":                                  future(),
		"stack/.pulumi-local/.pulumi/meta.yaml": future(),
		"vendor/dep/dep.go":                     future(),
	})

	g, _ := Read(Options{Repo: f.repo})
	if g.DriftRemoved != 0 {
		t.Fatalf("DriftRemoved = %d (%v), want 0 — the files are on disk",
			g.DriftRemoved, g.DriftFiles.Removed)
	}
	if g.State != StateFresh {
		t.Fatalf("State = %v, want fresh", g.State)
	}

	// A file that is genuinely deleted still counts, and is named.
	if err := os.Remove(filepath.Join(f.repo, "a.go")); err != nil {
		t.Fatal(err)
	}
	g, _ = Read(Options{Repo: f.repo})
	if g.DriftRemoved != 1 || len(g.DriftFiles.Removed) != 1 || g.DriftFiles.Removed[0] != "a.go" {
		t.Fatalf("DriftRemoved = %d %v, want exactly [a.go]", g.DriftRemoved, g.DriftFiles.Removed)
	}
}

// A .gitignore in a subdirectory is the ordinary way a monorepo ignores the
// artefacts next to the code that generates them. Reading only the root file
// counted every one of them as a file graphify forgot to extract.
func TestDriftHonoursNestedGitignore(t *testing.T) {
	f := newFixture(t)
	f.graphJSON(1, 0, "")
	f.writeOut(".graphify_labels.json", `{"0":"Real"}`)
	f.write(".gitignore", "*.tmp\n")
	f.write("scripts/.gitignore", "/import.json\ngenerated-*.go\n")
	f.write("scripts/real.go", "package s")
	f.write("scripts/import.json", "{}")
	f.write("scripts/generated-records.go", "package s")
	f.write("tools/.gitignore", "out/\n")
	f.write("tools/out/thing.go", "package out")
	f.manifest(map[string]float64{"scripts/real.go": future(), "a.json": future()})
	f.write("a.json", "{}")

	g, _ := Read(Options{Repo: f.repo})
	if g.DriftAdded != 0 {
		t.Fatalf("DriftAdded = %d (%v), want 0 — all nested-gitignored",
			g.DriftAdded, g.DriftFiles.Added)
	}
}

// A deeper .gitignore re-admitting something the root ignored is the rule that
// makes a nested file an override rather than an addition.
func TestNestedGitignoreNegationOverridesTheRoot(t *testing.T) {
	f := newFixture(t)
	f.graphJSON(1, 0, "")
	f.writeOut(".graphify_labels.json", `{"0":"Real"}`)
	f.write(".gitignore", "*.json\n")
	f.write("keep/.gitignore", "!wanted.json\n")
	f.write("keep/wanted.json", "{}")
	f.write("drop/other.json", "{}")
	f.manifest(map[string]float64{"a.json": future()})
	f.write("a.json", "{}")

	g, _ := Read(Options{Repo: f.repo})
	if g.DriftAdded != 1 || g.DriftFiles.Added[0] != "keep/wanted.json" {
		t.Fatalf("DriftAdded = %d %v, want exactly [keep/wanted.json]",
			g.DriftAdded, g.DriftFiles.Added)
	}
}

// graphify never extracts a lock file or a non-source file under a credential
// directory, so neither is a file it forgot.
func TestDriftSkipsWhatGraphifyRefuses(t *testing.T) {
	f := newFixture(t)
	f.graphJSON(1, 0, "")
	f.writeOut(".graphify_labels.json", `{"0":"Real"}`)
	f.write("a.go", "package a")
	f.write("app/package-lock.json", "{}")
	f.write("app/go.sum", "x")
	f.write("secrets/Pulumi.yaml", "name: x")
	f.write("secrets/main.go", "package main") // real source: still drift
	f.write("certs/server.pem", "-----BEGIN")
	f.manifest(map[string]float64{"a.go": future(), "x.yaml": future(), "x.sum": future(), "x.pem": future()})
	f.write("x.yaml", "a: 1")
	f.write("x.sum", "x")
	f.write("x.pem", "x")

	g, _ := Read(Options{Repo: f.repo})
	if g.DriftAdded != 1 || g.DriftFiles.Added[0] != "secrets/main.go" {
		t.Fatalf("DriftAdded = %d %v, want exactly [secrets/main.go]",
			g.DriftAdded, g.DriftFiles.Added)
	}
}

// graft's hook shims are vendored into .claude/helpers/ of every graft-wired
// checkout and are excluded from graphify's extraction, so they must not read
// as drift. The negative control pins that the exclusion is the directory and
// not a blanket over .cjs.
func TestDriftIgnoresGraftShims(t *testing.T) {
	f := newFixture(t)
	f.write("a.cjs", "module.exports = 1")
	f.write(".claude/helpers/graft-hooks.cjs", "module.exports = 2")
	// a.cjs in the manifest puts .cjs in scope, so an unfiltered walk would
	// report the shim as added.
	f.manifest(map[string]float64{"a.cjs": future()})

	d := DriftOf(f.repo, f.out, nil, Baseline{})
	if len(d.Added) != 0 || len(d.Removed) != 0 {
		t.Fatalf("Added = %v, Removed = %v, want neither — the shim is excluded",
			d.Added, d.Removed)
	}

	// The rule is a directory rule, not a blanket: an untracked .cjs at the
	// root is still drift.
	f.write("b.cjs", "module.exports = 3")
	d = DriftOf(f.repo, f.out, nil, Baseline{})
	if len(d.Added) != 1 || d.Added[0] != "b.cjs" {
		t.Fatalf("Added = %v, want exactly [b.cjs]", d.Added)
	}
}

// graft wires every checkout for its agent hosts by writing files graphify must
// not index: its skill copy under .claude/skills/graft/ and, at the root,
// AGENTS.md, .mcp.json and opencode.json. Untracked and usually not gitignored,
// they would otherwise read as drift in every graft-wired repository. The
// negative control pins that the rule is these paths and not a blanket over
// Markdown.
func TestDriftIgnoresGraftAgentFiles(t *testing.T) {
	f := newFixture(t)
	f.write("a.md", "# a")
	// a.md in the manifest puts .md in scope, so an unfiltered walk would
	// report the untracked graft files as added.
	f.manifest(map[string]float64{"a.md": future()})
	f.write("AGENTS.md", "# agents")
	f.write(".claude/skills/graft/SKILL.md", "# graft")

	d := DriftOf(f.repo, f.out, nil, Baseline{})
	if len(d.Added) != 0 || len(d.Removed) != 0 {
		t.Fatalf("Added = %v, Removed = %v, want neither — graft's files are excluded",
			d.Added, d.Removed)
	}

	// The rule is these paths, not a blanket: an unrelated untracked .md at
	// the root is still drift.
	f.write("b.md", "# b")
	d = DriftOf(f.repo, f.out, nil, Baseline{})
	if len(d.Added) != 1 || d.Added[0] != "b.md" {
		t.Fatalf("Added = %v, want exactly [b.md]", d.Added)
	}
}

// W1: a drift pass on an unchanged graft-wired checkout must not spawn git
// for its root files — the pass reruns every 45 s across every repository,
// and one `git ls-files` per root file per pass dominated its cost.
func TestDriftDoesNotRespawnGitForGraftRootFiles(t *testing.T) {
	gitBin, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git is not on PATH")
	}
	f := newFixture(t)
	if out, err := exec.Command("git", "-C", f.repo, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, out)
	}
	f.write("a.md", "# a")
	f.manifest(map[string]float64{"a.md": future()})
	f.write("AGENTS.md", "# agents")
	f.write(".mcp.json", "{}")
	f.write("opencode.json", "{}")

	bin, log := t.TempDir(), filepath.Join(t.TempDir(), "spawns")
	script := "#!/bin/sh\necho x >> '" + log + "'\nexec '" + gitBin + "' \"$@\"\n"
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	spawns := func() int { b, _ := os.ReadFile(log); return strings.Count(string(b), "x") }

	if d := DriftOf(f.repo, f.out, nil, Baseline{}); len(d.Added) != 0 {
		t.Fatalf("Added = %v, want none — graft's root files are excluded", d.Added)
	}
	first := spawns()
	if d := DriftOf(f.repo, f.out, nil, Baseline{}); len(d.Added) != 0 {
		t.Fatalf("second pass Added = %v, want none", d.Added)
	}
	if n := spawns() - first; n != 0 {
		t.Fatalf("second pass on an unchanged checkout spawned git %d times, want 0", n)
	}
}

// The baseline is the answer to drift that is real, permanent and not
// graphify's fault: a file it read and got nothing from is absent from the
// manifest forever. Once a successful run has settled it, it stops counting —
// until it is edited, when it is a real change again.
func TestBaselineSettlesUnexplainedDriftUntilItChanges(t *testing.T) {
	f := newFixture(t)
	f.graphJSON(1, 0, "")
	f.writeOut(".graphify_labels.json", `{"0":"Real"}`)
	f.write("a.go", "package a")
	f.write("data/huge.json", "{}") // graphify read it, got no nodes
	f.write("cfg.json", "{}")       // a .json it did graph, so .json is in scope
	f.manifest(map[string]float64{"a.go": future(), "cfg.json": future()})

	g, _ := Read(Options{Repo: f.repo})
	if g.DriftAdded != 1 {
		t.Fatalf("DriftAdded = %d %v, want 1 before any baseline", g.DriftAdded, g.DriftFiles.Added)
	}

	base := MakeBaseline(f.repo, g.DriftFiles, time.Now().Add(time.Minute))
	g, _ = Read(Options{Repo: f.repo, Baseline: base})
	if g.DriftAdded != 0 || g.DriftFiles.Acked != 1 {
		t.Fatalf("after the baseline: added %d, acked %d — want 0 and 1",
			g.DriftAdded, g.DriftFiles.Acked)
	}
	if g.State != StateFresh {
		t.Fatalf("State = %v, want fresh — a settled path must not pin the row to stale", g.State)
	}

	// Editing it makes it drift again: the baseline remembers an mtime, not a
	// permanent exemption.
	later := time.Now().Add(2 * time.Hour)
	if err := os.Chtimes(filepath.Join(f.repo, "data/huge.json"), later, later); err != nil {
		t.Fatal(err)
	}
	g, _ = Read(Options{Repo: f.repo, Baseline: base})
	if g.DriftAdded != 1 {
		t.Fatalf("DriftAdded = %d, want 1 — an edited path counts again", g.DriftAdded)
	}
}

// A baseline must not swallow an edit made while the run was in flight: that
// file may never have been seen, so it stays drift until the next run.
func TestBaselineSkipsPathsTouchedDuringTheRun(t *testing.T) {
	f := newFixture(t)
	f.write("late.json", "{}")
	d := Drift{Added: []string{"late.json"}}
	b := MakeBaseline(f.repo, d, time.Now().Add(-time.Hour))
	if len(b.Added) != 0 {
		t.Fatalf("baseline acked %v, want nothing — the file is newer than the run", b.Added)
	}
}

// A removed entry is settled the same way: graphify only rewrites its manifest
// when the graph's topology moves, so a deletion it does not care about would
// otherwise show forever.
func TestBaselineSettlesRemovals(t *testing.T) {
	f := newFixture(t)
	f.graphJSON(1, 0, "")
	f.writeOut(".graphify_labels.json", `{"0":"Real"}`)
	f.write("a.go", "package a")
	f.manifest(map[string]float64{"a.go": future(), "gone.go": future()})

	g, _ := Read(Options{Repo: f.repo})
	if g.DriftRemoved != 1 {
		t.Fatalf("DriftRemoved = %d, want 1", g.DriftRemoved)
	}
	base := MakeBaseline(f.repo, g.DriftFiles, time.Now())
	g, _ = Read(Options{Repo: f.repo, Baseline: base})
	if g.DriftRemoved != 0 || g.DriftFiles.Acked != 1 {
		t.Fatalf("after the baseline: removed %d, acked %d — want 0 and 1",
			g.DriftRemoved, g.DriftFiles.Acked)
	}
}

// The names are the point of the report; an edit has to be named too.
func TestDriftNamesChangedFiles(t *testing.T) {
	f := newFixture(t)
	f.graphJSON(1, 0, "")
	f.writeOut(".graphify_labels.json", `{"0":"Real"}`)
	f.write("a.go", "package a")
	f.manifest(map[string]float64{"a.go": float64(time.Now().Add(-time.Hour).Unix())})

	g, _ := Read(Options{Repo: f.repo})
	if g.DriftChanged != 1 || len(g.DriftFiles.Changed) != 1 || g.DriftFiles.Changed[0] != "a.go" {
		t.Fatalf("changed = %d %v, want [a.go]", g.DriftChanged, g.DriftFiles.Changed)
	}
}

// MaxBaselinePaths bounds the sidecar: a checkout with thousands of unexplained
// paths has something else wrong and must not grow the state file without limit.
func TestBaselineIsBounded(t *testing.T) {
	f := newFixture(t)
	var added []string
	for i := 0; i < MaxBaselinePaths+50; i++ {
		rel := "d/f" + strconv.Itoa(i) + ".json"
		f.write(rel, "{}")
		added = append(added, rel)
	}
	b := MakeBaseline(f.repo, Drift{Added: added}, time.Time{})
	if len(b.Added) != MaxBaselinePaths {
		t.Fatalf("baseline holds %d paths, want the cap of %d", len(b.Added), MaxBaselinePaths)
	}
}

// `**/coverage/` is git's "in every directory, the root included" — and the
// root is the case that matters, because that is where a Flutter checkout keeps
// its `.pub-cache/` and its `coverage/`. The matcher used to read the leading
// `**/` as an ordinary anchored path component, which never matched at depth
// zero: one real repository reported 26 091 added files, every one of them
// gitignored, which pinned the row to `stale` and made the auto-fix loop give
// up on drift it could never clear.
func TestDriftHonoursLeadingDoubleStar(t *testing.T) {
	f := newFixture(t)
	f.graphJSON(1, 0, "")
	f.writeOut(".graphify_labels.json", `{"0":"Real"}`)
	f.write(".gitignore", "**/coverage/\n**/.pub-cache/\n**/android/app/gen/\n")
	f.write("a.go", "package a")
	f.write("coverage/html/index.go", "package h")           // root: the regressed case
	f.write("modules/x/coverage/html/index.go", "package h") // and still at depth
	f.write(".pub-cache/hosted/pkg/lib.go", "package lib")
	f.write("android/app/gen/g.go", "package p")     // multi-segment, at the root
	f.write("x/y/android/app/gen/g.go", "package p") // and the same at depth
	f.manifest(map[string]float64{"a.go": future()})

	g, _ := Read(Options{Repo: f.repo})
	if g.DriftAdded != 0 {
		t.Fatalf("DriftAdded = %d (%v), want 0 — every one of them is gitignored",
			g.DriftAdded, g.DriftFiles.Added)
	}

	// The rule still has to be a rule and not a blanket: a file that matches
	// nothing counts exactly as before.
	f.write("real.go", "package r")
	g, _ = Read(Options{Repo: f.repo})
	if g.DriftAdded != 1 || g.DriftFiles.Added[0] != "real.go" {
		t.Fatalf("DriftAdded = %d %v, want [real.go]", g.DriftAdded, g.DriftFiles.Added)
	}
}

// W11: discover boards a symlinked checkout and keeps the link as the repo
// path. WalkDir Lstats its root, so the walk used to visit the link as one
// non-directory entry and report no drift at all, forever.
func TestDriftWalksASymlinkedCheckout(t *testing.T) {
	f := newFixture(t)
	f.write("a.go", "package a")
	f.write("b.go", "package a")
	f.manifest(map[string]float64{"a.go": 1})
	link := filepath.Join(t.TempDir(), "foo")
	if err := os.Symlink(f.repo, link); err != nil {
		t.Fatal(err)
	}
	d := DriftOf(link, filepath.Join(link, "graphify-out"), nil, Baseline{})
	if len(d.Added) != 1 || d.Added[0] != "b.go" || len(d.Changed) != 1 || d.Changed[0] != "a.go" {
		t.Fatalf("drift through link = %+v, want Added [b.go] Changed [a.go]", d)
	}
}

// W12: only the configured out directory is skipped, not every directory that
// happens to share its basename at any depth.
func TestDriftSkipsOnlyTheExactOutDir(t *testing.T) {
	repo := t.TempDir()
	out := filepath.Join(repo, ".kb", "graph")
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatal(err)
	}
	f := &fixture{t: t, repo: repo, out: out}
	f.write("a.go", "package a")
	f.write("internal/graph/new.go", "package graph")
	f.write(".kb/graph/cache/x.go", "package x")
	f.manifest(map[string]float64{"a.go": future()})
	d := DriftOf(repo, out, nil, Baseline{})
	if len(d.Added) != 1 || d.Added[0] != "internal/graph/new.go" {
		t.Fatalf("Added = %v, want exactly [internal/graph/new.go]", d.Added)
	}

	// An absolute out elsewhere must not hide cmd/<its basename>/ either.
	ext := filepath.Join(t.TempDir(), "acquiring")
	if err := os.MkdirAll(ext, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(repo, ".kb")); err != nil {
		t.Fatal(err)
	}
	f.out = ext
	f.manifest(map[string]float64{"a.go": future()})
	f.write("cmd/acquiring/main.go", "package main")
	d = DriftOf(repo, ext, nil, Baseline{})
	want := []string{"cmd/acquiring/main.go", "internal/graph/new.go"}
	if len(d.Added) != 2 || d.Added[0] != want[0] || d.Added[1] != want[1] {
		t.Fatalf("Added = %v, want %v", d.Added, want)
	}
}
