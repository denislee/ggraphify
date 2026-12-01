// Package graftart describes the files graft writes into every checkout it
// wires for its agent hosts that graphify must not index.
//
// Three of them sit at the checkout root — AGENTS.md, .mcp.json and
// opencode.json — and the fourth is graft's copied skill under
// .claude/skills/graft/. Untracked and usually not gitignored, they put the
// same ~10 nodes into ~120 graphs and make ggq lookups of "graft" ambiguous. A
// root file the repository itself tracks (pulumi tracks AGENTS.md) is real
// content and stays in.
package graftart

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// SkillDir is where graft copies its agent skill, relative to the checkout
// root. The whole directory is graft's, so it is excluded as one path rather
// than file by file.
const SkillDir = ".claude/skills/graft"

// RootFiles are the files graft writes at the checkout root. Only the ones the
// repository does not track are graft's to exclude.
var RootFiles = []string{"AGENTS.md", ".mcp.json", "opencode.json"}

// gitLsFiles lists which of rels the index of repo tracks, NUL-separated. It
// is a variable so a test can count the spawns.
var gitLsFiles = func(repo string, rels []string) ([]byte, error) {
	args := append([]string{"-C", repo, "ls-files", "-z", "--"}, rels...)
	return exec.Command("git", args...).Output()
}

// rootKey is everything the tracked-or-not answer depends on: which root files
// exist, and the git index (`git add` rewrites it).
type rootKey struct {
	present   uint8 // bit i: RootFiles[i] exists
	indexSize int64
	indexMod  time.Time
}

type rootEntry struct {
	key       rootKey
	untracked uint8
}

// memo is each checkout's answer, so the drift pass every 45 s and gfy.Argv
// on the GTK thread re-ask git only when the index or the set of root files
// has moved — not once per file per call, which was a spawn each.
var memo struct {
	sync.Mutex
	m map[string]rootEntry
}

// indexPath is repo's git index, following a worktree's `.git` file to its
// gitdir. ok is false when repo is not the top of a checkout.
func indexPath(repo string) (string, bool) {
	dotgit := filepath.Join(repo, ".git")
	fi, err := os.Stat(dotgit)
	if err != nil {
		return "", false
	}
	if fi.IsDir() {
		return filepath.Join(dotgit, "index"), true
	}
	b, err := os.ReadFile(dotgit)
	if err != nil {
		return "", false
	}
	dir, ok := strings.CutPrefix(strings.TrimSpace(string(b)), "gitdir:")
	if !ok {
		return "", false
	}
	dir = strings.TrimSpace(dir)
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(repo, dir)
	}
	return filepath.Join(dir, "index"), true
}

// untrackedMask returns bit i set when RootFiles[i] exists under repo and git
// does not track it. A file that is not there at all is not untracked, so a
// repository that has never been graft-wired costs no spawn.
//
// A checkout that is not a git repository makes `git ls-files` fail, which
// reads as untracked — the conservative answer for a file that is present but
// whose ownership cannot be established. That answer is not memoised.
func untrackedMask(repo string) uint8 {
	var key rootKey
	for i, f := range RootFiles {
		if _, err := os.Stat(filepath.Join(repo, f)); err == nil {
			key.present |= 1 << i
		}
	}
	if key.present == 0 {
		return 0
	}
	idx, ok := indexPath(repo)
	if ok {
		// A fresh `git init` has no index yet: that is a state too (nothing
		// tracked), and the first `git add` moves it.
		key.indexSize = -1
		if fi, err := os.Stat(idx); err == nil {
			key.indexSize, key.indexMod = fi.Size(), fi.ModTime()
		}
	}
	if ok {
		memo.Lock()
		e, hit := memo.m[repo]
		memo.Unlock()
		if hit && e.key == key {
			return e.untracked
		}
	}

	rels := make([]string, 0, len(RootFiles))
	for i, f := range RootFiles {
		if key.present&(1<<i) != 0 {
			rels = append(rels, f)
		}
	}
	out, err := gitLsFiles(repo, rels)
	if err != nil {
		return key.present
	}
	var tracked uint8
	for _, name := range bytes.Split(out, []byte{0}) {
		for i, f := range RootFiles {
			if string(name) == f {
				tracked |= 1 << i
			}
		}
	}
	untracked := key.present &^ tracked
	if ok {
		memo.Lock()
		if memo.m == nil {
			memo.m = map[string]rootEntry{}
		}
		memo.m[repo] = rootEntry{key: key, untracked: untracked}
		memo.Unlock()
	}
	return untracked
}

// UntrackedRootFiles are the RootFiles that exist under repo and that git does
// not track, in RootFiles order: the ones that are graft's.
func UntrackedRootFiles(repo string) []string {
	m := untrackedMask(repo)
	if m == 0 {
		return nil
	}
	var out []string
	for i, f := range RootFiles {
		if m&(1<<i) != 0 {
			out = append(out, f)
		}
	}
	return out
}

// Excludes are the --exclude patterns that keep graft's agent-host files out of
// graphify's extraction. The skill directory always comes first; the root files
// follow in RootFiles order, and only those untracked in this checkout.
//
// A leading slash anchors a pattern at the checkout root, so `/.mcp.json` is
// the root file and a nested .mcp.json is untouched.
func Excludes(repo string) []string {
	out := []string{SkillDir + "/"}
	for _, f := range UntrackedRootFiles(repo) {
		out = append(out, "/"+f)
	}
	return out
}
