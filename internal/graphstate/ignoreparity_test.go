package graphstate

import (
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

var parityRules = map[string]string{
	"": `# root
node_modules
/build/
*.log
!keep.log
**/coverage/
**/**/gen
docs/*.md
.cache
a?c
[Tt]emp
!src/
src/**/*.go
\#hash
/vendor
out/
lib/**
*.go
!keepgo
`,
	"pkg": `*.pb.go
!wanted.pb.go
/local
deep/
`,
	"pkg/deep/x": `*
!*.keep
`,
}

// parityFiles are the files of the fixture; every directory on their paths
// exists too, so the walk asks about both.
var parityFiles = []string{
	"node_modules/x.js", "a/node_modules/b.js", "build/x", "x/build/y", "app.log", "keep.log",
	"a/keep.log", "coverage/c", "a/b/coverage/c", "gen", "x/gen", "docs/a.md",
	"docs/sub/a.md", ".cache/z", "a/.cache/b", "abc", "abcd", "x/axc", "Temp", "temp/t", "x/Temp/y",
	"src/main.go", "src/a/b/c.go", "src/a/b/c.txt", "#hash", "vendor/x", "x/vendor",
	"out/o", "x/out/o", "lib/a/b", "pkg/a.pb.go", "pkg/wanted.pb.go", "pkg/local", "pkg/x/local",
	"pkg/deep/y", "pkg/x/deep/y", "plain.txt", "a/b/c/d/e/f.txt", "node_modulesX", "xnode_modules/y",
	"keepgo/x.go", "keepgo/y.txt", "main.go", "q/r.go",
}

func writeIgnoreFixture(t testing.TB) string {
	repo := t.TempDir()
	for dir, body := range parityRules {
		d := filepath.Join(repo, filepath.FromSlash(dir))
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d, ".gitignore"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range parityFiles {
		p := filepath.Join(repo, filepath.FromSlash(f))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return repo
}

// checkAgainstGit walks repo the way DriftOf does — the matcher is never asked
// about a path below a directory it ignored — and compares the effective
// verdict of every file with git check-ignore.
func checkAgainstGit(t *testing.T, repo string) int {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not on PATH")
	}
	if _, err := os.Stat(filepath.Join(repo, ".git")); err != nil {
		if out, err := exec.Command("git", "-C", repo, "init", "-q").CombinedOutput(); err != nil {
			t.Fatalf("git init: %v: %s", err, out)
		}
	}
	tree := newIgnoreTree(repo)
	var asked []string
	ours := map[string]bool{}
	var prunedUnder string // the ignored directory being walked through, + "/"
	_ = filepath.WalkDir(repo, func(p string, de fs.DirEntry, err error) error {
		if err != nil || p == repo {
			return nil
		}
		if de.IsDir() && (de.Name() == ".git" || driftSkip[de.Name()] || isNestedCheckout(p)) {
			return fs.SkipDir
		}
		rel := filepath.ToSlash(p[len(repo)+1:])
		if prunedUnder != "" && !strings.HasPrefix(rel, prunedUnder) {
			prunedUnder = ""
		}
		if de.IsDir() {
			if prunedUnder == "" && tree.Match(rel, true) {
				prunedUnder = rel + "/"
			}
			return nil
		}
		asked = append(asked, rel)
		if prunedUnder != "" || tree.Match(rel, false) {
			ours[rel] = true
		}
		return nil
	})
	// -v names the deciding rule: "source:line:pattern<TAB>path". A "!" pattern
	// re-admitted the path, and a rule from info/exclude or core.excludesFile is
	// one this matcher deliberately does not read, so that path is not compared.
	cmd := exec.Command("git", "-C", repo, "check-ignore", "--no-index", "-v", "--stdin")
	cmd.Stdin = strings.NewReader(strings.Join(asked, "\n") + "\n")
	out, _ := cmd.Output() // exit 1 means "nothing ignored"
	git, foreign := map[string]bool{}, map[string]bool{}
	for _, l := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		src, p, ok := strings.Cut(l, "\t")
		if !ok {
			continue
		}
		parts := strings.SplitN(src, ":", 3)
		if len(parts) != 3 || !strings.HasSuffix(parts[0], ".gitignore") {
			foreign[p] = true
			continue
		}
		git[p] = !strings.HasPrefix(parts[2], "!")
	}
	for _, q := range asked {
		if !foreign[q] && ours[q] != git[q] {
			t.Errorf("Match(%q) = %v, git check-ignore %v", q, ours[q], git[q])
		}
	}
	return len(asked)
}

// TestIgnoreMatchesGit pins the matcher to git itself rather than to a copy of
// an older matcher: every path the pruning walk reaches gets git's verdict.
func TestIgnoreMatchesGit(t *testing.T) {
	if n := checkAgainstGit(t, writeIgnoreFixture(t)); n == 0 {
		t.Fatal("no paths compared")
	}
}

// TestIgnoreNegatedDirDoesNotReadmitItsFiles is W17's regression: with `*.go`
// then `!a`, git ignores a/x.go — `!a` re-admits the directory, not the files
// a basename rule ignores inside it. Matching `!a` against every segment of
// the path let it re-admit a/x.go.
func TestIgnoreNegatedDirDoesNotReadmitItsFiles(t *testing.T) {
	repo := t.TempDir()
	if err := os.WriteFile(filepath.Join(repo, ".gitignore"), []byte("*.go\n!a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	tree := newIgnoreTree(repo)
	if tree.Match("a", true) {
		t.Fatal(`"a" itself must stay re-admitted`)
	}
	if !tree.Match("a/x.go", false) {
		t.Fatal("a/x.go must be ignored by *.go, as git ignores it")
	}
}

// TestIgnoreMatchAllocs pins W4's cost: a warm tree answers a deep path
// without allocating (the Split/Join version cost dozens per call).
func TestIgnoreMatchAllocs(t *testing.T) {
	repo := t.TempDir()
	if err := os.WriteFile(filepath.Join(repo, ".gitignore"), []byte(parityRules[""]), 0o644); err != nil {
		t.Fatal(err)
	}
	tree := newIgnoreTree(repo)
	rel := "a/b/c/d/e/f/g.txt"
	tree.Match(rel, false) // warm: reads each ancestor's (missing) .gitignore once
	if n := testing.AllocsPerRun(100, func() { tree.Match(rel, false) }); n != 0 {
		t.Fatalf("Match allocated %v times per call", n)
	}
}

// TestIgnoreParityRealRepo compares against git over a real checkout when
// GGRAPHIFY_PARITY_REPO names one. Skipped otherwise.
func TestIgnoreParityRealRepo(t *testing.T) {
	repo := os.Getenv("GGRAPHIFY_PARITY_REPO")
	if repo == "" {
		t.Skip("set GGRAPHIFY_PARITY_REPO to a checkout to run")
	}
	t.Logf("%d paths compared", checkAgainstGit(t, repo))
}

func BenchmarkIgnoreMatch(b *testing.B) {
	t := newIgnoreTree(writeIgnoreFixture(b))
	for _, p := range parityFiles {
		t.Match(p, false)
	}
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		for _, p := range parityFiles {
			t.Match(p, false)
		}
	}
}
