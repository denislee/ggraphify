package graphstate

import (
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing"
)

// refRuleMatch is the pre-W4 ignoreRule.match, kept verbatim as the oracle the
// sliced, precomputed matcher must agree with.
func refRuleMatch(r ignoreRule, rel string) bool {
	refPath := func(pattern, name string) bool {
		pattern = strings.ReplaceAll(pattern, "**", "*")
		ok, err := path.Match(pattern, name)
		return err == nil && ok
	}
	if r.anyDepth {
		segs := strings.Split(rel, "/")
		for i := range segs {
			rest := strings.Join(segs[i:], "/")
			if refPath(r.pattern, rest) || strings.HasPrefix(rest, r.pattern+"/") {
				return true
			}
		}
		return false
	}
	if r.anchored {
		if refPath(r.pattern, rel) {
			return true
		}
		return strings.HasPrefix(rel, r.pattern+"/")
	}
	for _, seg := range strings.Split(rel, "/") {
		if refPath(r.pattern, seg) {
			return true
		}
	}
	return false
}

func refVerdict(g *gitIgnore, rel string, isDir bool) (ignored, matched bool) {
	if g == nil {
		return false, false
	}
	for _, r := range g.rules {
		if r.dirOnly && !isDir {
			continue
		}
		if refRuleMatch(r, rel) {
			ignored, matched = !r.negate, true
		}
	}
	return ignored, matched
}

func refTreeMatch(t *ignoreTree, rel string, isDir bool) bool {
	ignored := false
	if v, ok := refVerdict(t.at(""), rel, isDir); ok {
		ignored = v
	}
	segs := strings.Split(rel, "/")
	for i := 1; i < len(segs); i++ {
		if v, ok := refVerdict(t.at(strings.Join(segs[:i], "/")), strings.Join(segs[i:], "/"), isDir); ok {
			ignored = v
		}
	}
	return ignored
}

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
**
!src/
src/**/*.go
\#hash
/vendor
out/
lib/**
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

var parityPaths = []string{
	"node_modules", "a/node_modules/b.js", "build", "build/x", "x/build/y", "app.log", "keep.log",
	"a/keep.log", "coverage", "a/b/coverage", "a/b/coverage/c", "gen", "x/gen", "docs/a.md",
	"docs/sub/a.md", ".cache", "a/.cache/b", "abc", "abcd", "x/axc", "Temp", "temp", "x/Temp/y",
	"src", "src/main.go", "src/a/b/c.go", "src/a/b/c.txt", "#hash", "vendor", "vendor/x", "x/vendor",
	"out", "x/out", "lib/a/b", "pkg/a.pb.go", "pkg/wanted.pb.go", "pkg/local", "pkg/x/local",
	"pkg/deep", "pkg/deep/y", "pkg/deep/x/z", "pkg/deep/x/z.keep", "pkg/deep/x/q/r.keep",
	"plain.txt", "a/b/c/d/e/f.txt", "", "a//b", "node_modulesX", "xnode_modules/y",
}

// TestIgnoreParity guards W4: the rewritten matcher returns the same verdict as
// the original for every path, file and directory, across nested .gitignores.
func TestIgnoreParity(t *testing.T) {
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
	tree := newIgnoreTree(repo)
	n := 0
	for _, p := range parityPaths {
		for _, isDir := range []bool{false, true} {
			n++
			if got, want := tree.Match(p, isDir), refTreeMatch(tree, p, isDir); got != want {
				t.Errorf("Match(%q, dir=%v) = %v, reference %v", p, isDir, got, want)
			}
		}
	}
	// Every rule on every path too, outside the tree's own ordering.
	for _, gi := range tree.dirs {
		for _, r := range gi.rules {
			for _, p := range parityPaths {
				if got, want := r.match(p), refRuleMatch(r, p); got != want {
					t.Errorf("rule %q match(%q) = %v, reference %v", r.pattern, p, got, want)
				}
			}
		}
	}
	if n == 0 {
		t.Fatal("no cases ran")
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

// TestIgnoreParityRealRepo compares against the reference over a real
// checkout when GGRAPHIFY_PARITY_REPO names one. Skipped otherwise.
func TestIgnoreParityRealRepo(t *testing.T) {
	repo := os.Getenv("GGRAPHIFY_PARITY_REPO")
	if repo == "" {
		t.Skip("set GGRAPHIFY_PARITY_REPO to a checkout to run")
	}
	tree := newIgnoreTree(repo)
	n := 0
	_ = filepath.WalkDir(repo, func(p string, d os.DirEntry, err error) error {
		if err != nil || p == repo {
			return nil
		}
		if d.IsDir() && d.Name() == ".git" {
			return filepath.SkipDir
		}
		rel, _ := filepath.Rel(repo, p)
		rel = filepath.ToSlash(rel)
		n++
		if got, want := tree.Match(rel, d.IsDir()), refTreeMatch(tree, rel, d.IsDir()); got != want {
			t.Errorf("Match(%q) = %v, reference %v", rel, got, want)
		}
		return nil
	})
	t.Logf("%d paths compared", n)
}

func benchTree(b *testing.B) *ignoreTree {
	repo := b.TempDir()
	for dir, body := range parityRules {
		d := filepath.Join(repo, filepath.FromSlash(dir))
		_ = os.MkdirAll(d, 0o755)
		_ = os.WriteFile(filepath.Join(d, ".gitignore"), []byte(body), 0o644)
	}
	t := newIgnoreTree(repo)
	for _, p := range parityPaths {
		t.Match(p, false)
	}
	return t
}

func BenchmarkIgnoreMatch(b *testing.B) {
	t := benchTree(b)
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		for _, p := range parityPaths {
			t.Match(p, false)
		}
	}
}

func BenchmarkIgnoreMatchReference(b *testing.B) {
	t := benchTree(b)
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		for _, p := range parityPaths {
			refTreeMatch(t, p, false)
		}
	}
}
