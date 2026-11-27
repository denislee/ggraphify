package gfy

import (
	"os"
	"path/filepath"
	"testing"
)

// refAccountFor is the pre-W25 ClaudeAccountFor: list everything, pick one.
func refAccountFor(sel string) ClaudeAccount {
	dir := ClaudeDirFor(sel)
	for _, a := range ClaudeAccounts(sel) {
		if sameDirSpelling(a.Dir, dir) {
			return a
		}
	}
	return ClaudeAccount{Dir: dir, Name: claudeAccountName(dir), Missing: true}
}

// TestClaudeAccountForMatchesTheList pins W25: resolving one account directly
// gives the same answer the full listing did, across the default, a named
// sibling, a missing selection, an inherited directory and a bare one.
func TestClaudeAccountForMatchesTheList(t *testing.T) {
	home, dirs := fakeClaudeAccounts(t, "nova", "work")
	bare := filepath.Join(home, ".claude-bare") // no credential, no shape
	if err := os.MkdirAll(bare, 0o755); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "elsewhere")
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	sels := []string{"", dirs["default"], dirs["nova"], dirs["work"] + "/",
		filepath.Join(home, ".claude-gone"), bare, outside}
	check := func(label string) {
		for _, sel := range sels {
			if got, want := ClaudeAccountFor(sel), refAccountFor(sel); got != want {
				t.Errorf("%s sel=%q:\n got  %+v\n want %+v", label, sel, got, want)
			}
		}
	}
	check("plain")
	t.Setenv(ClaudeConfigDirVar, dirs["work"])
	check("inherited")
	t.Setenv(ClaudeConfigDirVar, outside)
	check("inherited outside home")
	if err := os.RemoveAll(dirs["default"]); err != nil {
		t.Fatal(err)
	}
	t.Setenv(ClaudeConfigDirVar, "")
	check("no default")
}
