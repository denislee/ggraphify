package discover

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writeRenamed writes the way git does: a lock file renamed into place.
func writeRenamed(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	tmp := path + ".lock"
	if err := os.WriteFile(tmp, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, path); err != nil {
		t.Fatal(err)
	}
}

// packedRepo is a repacked checkout: HEAD on main, main only in a 2 000-line
// packed-refs, which is the shape 113 of 154 real checkouts resolve through.
func packedRepo(t *testing.T, mainSHA string) string {
	gitDir := filepath.Join(t.TempDir(), ".git")
	writeRenamed(t, filepath.Join(gitDir, "HEAD"), "ref: refs/heads/main\n")
	writeRenamed(t, filepath.Join(gitDir, "packed-refs"), packedRefs(mainSHA))
	return gitDir
}

func packedRefs(mainSHA string) string {
	var b strings.Builder
	b.WriteString("# pack-refs with: peeled fully-peeled sorted \n")
	for i := range 2000 {
		fmt.Fprintf(&b, "%040x refs/tags/v%d\n", i+1, i)
	}
	b.WriteString(mainSHA + " refs/heads/main\n")
	return b.String()
}

// W36: an unchanged repository answers head without re-reading packed-refs.
func TestHeadIsMemoisedOnPackedRefs(t *testing.T) {
	sha := strings.Repeat("a", 40)
	gitDir := packedRepo(t, sha)
	if _, got := head(gitDir); got != sha {
		t.Fatalf("head = %q, want %q", got, sha)
	}
	n := testing.AllocsPerRun(20, func() { head(gitDir) })
	t.Logf("warm head: %.0f allocs", n)
	if n > 20 {
		t.Fatalf("warm head allocated %.0f times, want at most 20 — packed-refs re-read", n)
	}
}

// Every file that decided the answer moves it: a rewritten packed-refs, a
// loose ref appearing over it, and HEAD switching branch.
func TestHeadMemoSeesRefRewrites(t *testing.T) {
	a, b, c := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40)
	gitDir := packedRepo(t, a)
	head(gitDir)

	writeRenamed(t, filepath.Join(gitDir, "packed-refs"), packedRefs(b))
	if _, got := head(gitDir); got != b {
		t.Fatalf("after packed-refs rewrite head = %q, want %q", got, b)
	}

	writeRenamed(t, filepath.Join(gitDir, "refs", "heads", "main"), c+"\n")
	if _, got := head(gitDir); got != c {
		t.Fatalf("after a loose ref appeared head = %q, want %q", got, c)
	}

	writeRenamed(t, filepath.Join(gitDir, "refs", "heads", "dev"), a+"\n")
	writeRenamed(t, filepath.Join(gitDir, "HEAD"), "ref: refs/heads/dev\n")
	if br, got := head(gitDir); br != "dev" || got != a {
		t.Fatalf("after switching branch head = %q %q, want dev %q", br, got, a)
	}

	// A linked worktree resolves through its common dir: a commit there moves it.
	wt := filepath.Join(gitDir, "worktrees", "wt")
	writeRenamed(t, filepath.Join(wt, "HEAD"), "ref: refs/heads/main\n")
	writeRenamed(t, filepath.Join(wt, "commondir"), "../..\n")
	if _, got := head(wt); got != c {
		t.Fatalf("worktree head = %q, want %q", got, c)
	}
	writeRenamed(t, filepath.Join(gitDir, "refs", "heads", "main"), b+"\n")
	if _, got := head(wt); got != b {
		t.Fatalf("after a commit in the common dir worktree head = %q, want %q", got, b)
	}
}
