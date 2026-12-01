// Package discover finds local checkouts under a set of roots and reads the
// little git metadata a board row needs.
//
// It imports no GTK and shells out to nothing. In particular it never runs
// `git`: 128 repositories × one `git status` per refresh tick is not a cost a
// 30-second timer can carry, so branch and HEAD are read straight out of
// .git/, and dirtiness is left to the caller to compute for one selected repo
// at a time.
package discover

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/dns/ggraphify/internal/fsutil"
)

// DefaultDepth is how far below a root a checkout may sit before the walk
// stops looking. ~/git here is flat at depth 1 with a handful of grouped
// repositories at depth 2; 3 leaves headroom without turning the walk into a
// full-disk crawl.
const DefaultDepth = 3

// SkipDirs are never descended into. They are large, they never contain a
// checkout worth boarding, and node_modules alone would dominate the walk.
var SkipDirs = map[string]bool{
	"node_modules": true, ".venv": true, "venv": true, "target": true,
	"vendor": true, "dist": true, "build": true, ".cache": true,
	"graphify-out": true, "__pycache__": true, ".mypy_cache": true,
	".pytest_cache": true, ".tox": true, ".next": true, ".gradle": true,
}

// Repo is one checkout, as the board renders it.
type Repo struct {
	Path       string `json:"path"`             // absolute checkout root
	Name       string `json:"name"`             // display name; disambiguated on collision
	Group      string `json:"group"`            // path from the root down to the parent dir
	Root       string `json:"root"`             // the scan root it was found under
	IsWorktree bool   `json:"is_worktree"`      // .git is a file → linked worktree
	Branch     string `json:"branch"`           // short branch name, or "" when detached
	HeadSHA    string `json:"head_sha"`         // resolved HEAD, full hex
	GitDir     string `json:"git_dir"`          // the real .git directory
	Origin     string `json:"origin,omitempty"` // normalized remote.origin.url ("github.com/owner/repo"); "" when there is none.
	Out        string `json:"out"`              // absolute graphify output dir in effect
	// NoGit marks a row boarded on its graph alone: a directory that carries
	// graphify knowledge but is not a checkout. It has no HEAD, so it is
	// never Behind, and drift is the only staleness signal it has.
	NoGit bool `json:"no_git"`
}

// ShortSHA is the seven-character form the board shows next to the branch.
func (r Repo) ShortSHA() string {
	if len(r.HeadSHA) > 7 {
		return r.HeadSHA[:7]
	}
	return r.HeadSHA
}

// Ref is what the Branch column renders: the branch when there is one, the
// short SHA when HEAD is detached.
func (r Repo) Ref() string {
	if r.Branch != "" {
		return r.Branch
	}
	if r.HeadSHA != "" {
		return "(" + r.ShortSHA() + ")"
	}
	return "—"
}

// Options configures a walk.
type Options struct {
	Roots []string // directories to scan; each is walked independently
	Depth int      // how deep below a root to look; <=0 means DefaultDepth
	// OutName is the directory graphify writes into, normally "graphify-out".
	// Honours $GRAPHIFY_OUT_NAME the way graphify itself does, so a board and
	// a terminal in the same environment agree on where a graph lives.
	OutName string
	// OutBase holds every repository's graph outside the checkouts, one
	// subdirectory each. Blank keeps them in-tree under OutName.
	OutBase string
	// ShowHidden descends into dot-named directories below a root, boarding
	// the checkouts inside them. The default — false — is the quieter one: a
	// hidden directory is hidden because its owner did not want it in a
	// listing, and that includes this one.
	//
	// A root that is itself hidden (~/.graphify/repos) is unaffected either
	// way: naming a root is asking for what is in it.
	ShowHidden bool
	// ShowWorktrees boards linked worktrees — checkouts whose .git is a file
	// pointing into another checkout's .git/worktrees/. The default hides
	// them: a worktree is the same repository on another branch, usually a
	// short-lived agent or PR park, and graphing each one pays for a full
	// extraction of code its main checkout's graph already covers. A root
	// that is itself a worktree is still boarded, for the same reason a
	// hidden root is.
	ShowWorktrees bool
}

// DefaultRoots are the three places checkouts live on a machine set up like
// this one: the working tree of record, the scratch area, and wherever
// `graphify clone` has put things.
func DefaultRoots() []string {
	home, err := os.UserHomeDir()
	if err != nil {
		return []string{"."}
	}
	return []string{
		filepath.Join(home, "git"),
		filepath.Join(home, "tmp"),
		filepath.Join(home, ".graphify", "repos"),
	}
}

// OutName resolves the output directory name graphify would use when nothing
// has been configured: $GRAPHIFY_OUT_NAME, else "graphify-out".
func OutName() string {
	if v := strings.TrimSpace(os.Getenv("GRAPHIFY_OUT_NAME")); v != "" {
		return v
	}
	return DefaultOutName
}

// DefaultOutName is graphify's own default output directory name.
const DefaultOutName = "graphify-out"

// OutSpec says where a repository's graphify knowledge lives. It is the single
// resolver both halves of ggraphify go through: the board reads state from the
// directory it names, and every job is launched with GRAPHIFY_OUT pointing at
// the same one. A board that read one directory while its jobs wrote another
// would report drift forever.
//
// The three fields are tried in order of how specific they are.
type OutSpec struct {
	// Name is the directory name inside each checkout — "graphify-out" unless
	// configured. Blank falls back to $GRAPHIFY_OUT_NAME, then the default.
	Name string
	// Base moves every graph out of the checkouts entirely, into one
	// directory holding a subdirectory per repository (see Slug). Blank keeps
	// graphs in-tree. A leading ~ is expanded.
	Base string
	// Repo is one repository's own override, absolute or relative to the
	// checkout. It outranks both of the above.
	Repo string
}

// OutName is the in-tree directory name this spec resolves to.
func (s OutSpec) OutName() string {
	if n := strings.TrimSpace(s.Name); n != "" {
		return n
	}
	return OutName()
}

// For resolves the output directory for one checkout.
//
// $GRAPHIFY_OUT is honoured only when nothing has been configured here, so a
// board and a terminal in the same environment agree by default while an
// explicit setting still wins over an inherited one.
func (s OutSpec) For(repo string) string {
	if v := strings.TrimSpace(s.Repo); v != "" {
		return underRepo(repo, v)
	}
	if v := strings.TrimSpace(s.Base); v != "" {
		return filepath.Join(Expand(v), Slug(repo))
	}
	if v := strings.TrimSpace(os.Getenv("GRAPHIFY_OUT")); v != "" {
		return underRepo(repo, v)
	}
	return filepath.Join(repo, s.OutName())
}

// Central reports whether graphs live outside the checkouts, which is the one
// thing the UI phrases differently.
func (s OutSpec) Central() bool {
	return strings.TrimSpace(s.Repo) == "" && strings.TrimSpace(s.Base) != ""
}

func underRepo(repo, out string) string {
	out = Expand(out)
	if filepath.IsAbs(out) {
		return filepath.Clean(out)
	}
	return filepath.Join(repo, out)
}

// Expand resolves a leading ~ against the home directory, because a path typed
// into a settings entry is typed the way it is typed in a shell.
func Expand(p string) string {
	p = strings.TrimSpace(p)
	if p != "~" && !strings.HasPrefix(p, "~/") {
		return p
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return p
	}
	return filepath.Join(home, strings.TrimPrefix(strings.TrimPrefix(p, "~"), "/"))
}

// Slug is the subdirectory one checkout gets under a central Base: its name
// plus a short digest of its absolute path.
//
// The digest is what makes a shared base directory safe — ~/git/api and
// ~/tmp/api are two repositories and must not collide on one graph — and it is
// stable across runs, so a graph built yesterday is still found today.
func Slug(repo string) string {
	clean := filepath.Clean(repo)
	sum := sha256.Sum256([]byte(clean))
	name := filepath.Base(clean)
	if name == "." || name == string(filepath.Separator) || name == "" {
		name = "repo"
	}
	return name + "-" + hex.EncodeToString(sum[:4])
}

// Walk finds every checkout under opts.Roots. The result is sorted by name
// then path, which is a stable order regardless of readdir ordering.
//
// Roots that do not exist are skipped silently: the default root set names
// three plausible locations and a given machine will rarely have all three.
func Walk(opts Options) ([]Repo, error) {
	if opts.Depth <= 0 {
		opts.Depth = DefaultDepth
	}
	if opts.OutName == "" {
		opts.OutName = OutName()
	}
	spec := OutSpec{Name: opts.OutName, Base: opts.OutBase}
	seen := map[string]bool{}
	var out []Repo
	for _, root := range opts.Roots {
		abs, err := filepath.Abs(root)
		if err != nil {
			continue
		}
		if fi, err := os.Stat(abs); err != nil || !fi.IsDir() {
			continue
		}
		walkRoot(abs, abs, 0, opts, spec, seen, &out)
	}
	resolve(out, spec)
	disambiguate(out)
	sort.Slice(out, func(i, j int) bool {
		if out[i].Name != out[j].Name {
			return out[i].Name < out[j].Name
		}
		return out[i].Path < out[j].Path
	})
	return out, nil
}

func walkRoot(root, dir string, depth int, opts Options, spec OutSpec, seen map[string]bool, out *[]Repo) {
	if depth > opts.Depth {
		return
	}
	// seen is keyed on the resolved directory, not the path the walk reached
	// it by. Symlinked directories are followed (isDirEntry), so `api` and an
	// `api-link` beside it — or a `loop -> ..` that leads back to an ancestor —
	// are one tree reached twice; keyed on the link path each was its own row,
	// with its own Busy flag and autofix record, and so its own concurrent
	// graphify jobs writing the same output directory. The first path to reach
	// a tree keeps it; ReadDir's sorted order makes that deterministic.
	resolved := dir
	if r, err := filepath.EvalSymlinks(dir); err == nil {
		resolved = r
	}
	if seen[resolved] {
		return
	}
	seen[resolved] = true
	ents, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	// A directory holding .git is a checkout, and below the root a checkout is
	// a leaf: we do not descend into one looking for submodules, because a
	// submodule shares its parent's working tree and would double-count rows
	// against one graph.
	//
	// The root itself is the exception, and it has to be: a scratch directory
	// like ~/tmp can be a checkout of its own while holding a hundred
	// unrelated ones, and stopping at it would find exactly one repository on
	// this machine and call that the answer.
	gitSeen := false
	for _, e := range ents {
		if e.Name() != ".git" {
			continue
		}
		gitSeen = true
		if r, ok := repoAt(root, dir, e); ok &&
			(!r.IsWorktree || opts.ShowWorktrees || depth == 0) {
			*out = append(*out, r)
		}
		if depth > 0 {
			return
		}
		break
	}
	// A directory with no .git but a graph of its own is still a row. Something
	// already built knowledge here, and keeping built knowledge current is the
	// whole job — but a .git-gated walk never sees it, so that graph ages
	// forever with nothing on the board admitting it exists. The case this was
	// written for is a plan-doc corpus that is deliberately not a checkout.
	//
	// It is opt-in by construction: only a directory that already holds a
	// graph qualifies, so this boards what is already graphed and never
	// invents a row for an arbitrary directory. Like a checkout it is a leaf —
	// one graph, one row — and like a checkout the root itself is exempt.
	if !gitSeen && depth > 0 {
		if r, ok := graphOnlyAt(root, dir, spec); ok {
			*out = append(*out, r)
			return
		}
	}
	for _, e := range ents {
		if !isDirEntry(e, dir) {
			continue
		}
		name := e.Name()
		if SkipDirs[name] {
			continue
		}
		// Dotted directories are hidden directories, and by default they stay
		// off the board. With ShowHidden on they are walked like any other,
		// which is how `.wt-tech17302` style worktree parks — a real pattern
		// on this machine — get boarded.
		if strings.HasPrefix(name, ".") && !opts.ShowHidden {
			continue
		}
		walkRoot(root, filepath.Join(dir, name), depth+1, opts, spec, seen, out)
	}
}

// isDirEntry reports whether e is a directory, following a symlink when the
// entry is one. Symlinked checkouts are common enough to matter and a
// DirEntry reports the link itself, not its target.
func isDirEntry(e os.DirEntry, parent string) bool {
	if e.IsDir() {
		return true
	}
	if e.Type()&os.ModeSymlink == 0 {
		return false
	}
	fi, err := os.Stat(filepath.Join(parent, e.Name()))
	return err == nil && fi.IsDir()
}

// graphOnlyAt boards a directory that carries a graph but no .git.
//
// It looks in both places a graph can be. The spec is where a job would put
// one, and in central-out mode that is the only place worth looking for most
// rows. But a corpus that predates the central layout keeps its graph in-tree,
// and the spec points at a directory that was never built — so checking the
// spec alone finds nothing and the corpus stays invisible, which is the exact
// bug this function exists to fix. When the graph is found in-tree the row
// carries that location itself, because resolving it through the spec later
// would send every read to the empty central path.
func graphOnlyAt(root, dir string, spec OutSpec) (Repo, bool) {
	out, ok := graphDir(spec.For(dir)), true
	if out == "" {
		out, ok = graphDir(filepath.Join(dir, spec.OutName())), false
	}
	if out == "" {
		return Repo{}, false
	}
	r := Repo{Path: dir, Root: root, Name: filepath.Base(dir), NoGit: true}
	if !ok {
		r.Out = out
	}
	if rel, err := filepath.Rel(root, filepath.Dir(dir)); err == nil && rel != "." && !strings.HasPrefix(rel, "..") {
		r.Group = rel
	}
	return r, true
}

// graphDir returns out when it holds a readable graph.json, else "".
func graphDir(out string) string {
	fi, err := os.Stat(filepath.Join(out, "graph.json"))
	if err != nil || fi.IsDir() {
		return ""
	}
	return out
}

func repoAt(root, dir string, git os.DirEntry) (Repo, bool) {
	r := Repo{Path: dir, Root: root, Name: filepath.Base(dir)}
	gitPath := filepath.Join(dir, ".git")
	switch {
	case git.IsDir():
		r.GitDir = gitPath
	default:
		// A linked worktree's .git is a file holding "gitdir: <path>". The
		// worktree is a first-class row: it has its own working tree and can
		// have its own graphify-out.
		b, err := os.ReadFile(gitPath)
		if err != nil {
			return Repo{}, false
		}
		line := strings.TrimSpace(string(b))
		if !strings.HasPrefix(line, "gitdir:") {
			return Repo{}, false
		}
		r.IsWorktree = true
		gd := strings.TrimSpace(strings.TrimPrefix(line, "gitdir:"))
		if !filepath.IsAbs(gd) {
			gd = filepath.Join(dir, gd)
		}
		r.GitDir = filepath.Clean(gd)
	}
	if rel, err := filepath.Rel(root, filepath.Dir(dir)); err == nil && rel != "." && !strings.HasPrefix(rel, "..") {
		r.Group = rel
	}
	if r.GitDir != "" {
		r.Origin = readOrigin(r.GitDir)
	}
	r.Branch, r.HeadSHA = head(r.GitDir)
	return r, true
}

// NormalizeOrigin reduces a remote URL to "host/owner/repo", so two spellings
// of the same remote — ssh and https, an upper-case owner, a trailing .git —
// compare equal without running git.
func NormalizeOrigin(url string) string {
	s := strings.TrimSpace(url)
	if s == "" {
		return ""
	}
	// An absolute path is a local clone, not a remote: leave it as one for the
	// caller to resolve.
	if strings.HasPrefix(s, "/") {
		return filepath.Clean(s)
	}
	for _, p := range []string{"ssh://", "git+ssh://", "https://", "http://", "git://"} {
		if strings.HasPrefix(s, p) {
			s = strings.TrimPrefix(s, p)
			break
		}
	}
	// A leading "user@" — anything up to and including the first "@", as long
	// as it comes before the first "/" (else it is part of a path).
	if i := strings.Index(s, "@"); i >= 0 {
		if j := strings.Index(s, "/"); j < 0 || i < j {
			s = s[i+1:]
		}
	}
	// scp form "host:owner/repo": a ":" before the first "/" and not followed
	// by "//" (which would make it a scheme).
	if i := strings.Index(s, ":"); i >= 0 {
		if j := strings.Index(s, "/"); j < 0 || i < j {
			if !strings.HasPrefix(s[i+1:], "//") {
				s = s[:i] + "/" + s[i+1:]
			}
		}
	}
	s = strings.ToLower(s)
	s = strings.TrimRight(s, "/")
	s = strings.TrimSuffix(s, ".git")
	return s
}

// readOrigin is the normalized remote.origin.url of the checkout whose real
// git directory is gitDir. It is a plain config read — no exec, like the rest
// of this package — and returns "" when there is no origin, or when a local
// clone's chain of origins cannot be resolved.
func readOrigin(gitDir string) string {
	return resolveOrigin(NormalizeOrigin(originURL(commonConfigDir(gitDir))), 3)
}

// commonConfigDir is where a checkout's config actually lives. A linked
// worktree's git directory is <main>/.git/worktrees/<name>, and the origin is
// recorded in the main repository's config, not the per-worktree one.
func commonConfigDir(gitDir string) string {
	if i := strings.Index(gitDir, "/.git/worktrees/"); i >= 0 {
		return gitDir[:i+len("/.git")]
	}
	return gitDir
}

// resolveOrigin follows a normalized origin that turned out to be a local
// path — a clone of a sibling checkout, whose own origin names the real
// remote — at most depth levels deep. An absolute path it cannot resolve to a
// remote is reported as "local:<path>" rather than as a remote it is not.
func resolveOrigin(origin string, depth int) string {
	if !strings.HasPrefix(origin, "/") {
		return origin
	}
	if depth <= 0 {
		return "local:" + origin
	}
	if fi, err := os.Stat(filepath.Join(origin, ".git")); err == nil && fi.IsDir() {
		return resolveOrigin(NormalizeOrigin(originURL(filepath.Join(origin, ".git"))), depth-1)
	}
	if fi, err := os.Stat(filepath.Join(origin, "config")); err == nil && !fi.IsDir() {
		return resolveOrigin(NormalizeOrigin(originURL(origin)), depth-1)
	}
	return "local:" + origin
}

// originURL reads the raw url of the [remote "origin"] section out of a git
// config file. The parser is deliberately small: section headers in brackets,
// key = value, comments starting with # or ;. Anything else is ignored, and a
// missing file or section is simply no origin.
func originURL(gitDir string) string {
	f, err := os.Open(filepath.Join(gitDir, "config"))
	if err != nil {
		return ""
	}
	defer f.Close()
	inOrigin := false
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || line[0] == '#' || line[0] == ';' {
			continue
		}
		if strings.HasPrefix(line, "[") {
			inOrigin = isOriginSection(line)
			continue
		}
		if !inOrigin {
			continue
		}
		key, val, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(key), "url") {
			return strings.TrimSpace(val)
		}
	}
	return ""
}

// isOriginSection reports whether a bracketed config header is [remote "origin"].
func isOriginSection(line string) bool {
	inner := strings.TrimSpace(strings.Trim(line, "[]"))
	name, val, ok := strings.Cut(inner, " ")
	if !ok || !strings.EqualFold(strings.TrimSpace(name), "remote") {
		return false
	}
	return strings.EqualFold(strings.Trim(strings.TrimSpace(val), `"`), "origin")
}

// HeadOf is the branch and resolved HEAD of one checkout, for the callers that
// have a path and no walk: a headless job publishing its own row into the
// knowledge index, and `ggraphify doctor`. It resolves .git in both of its
// shapes — a directory, and the file a linked worktree carries — and, like
// everything else in this package, it runs no git.
func HeadOf(repo string) (branch, sha string) {
	gitPath := filepath.Join(repo, ".git")
	fi, err := os.Stat(gitPath)
	if err != nil {
		return "", ""
	}
	gitDir := gitPath
	if !fi.IsDir() {
		b, err := os.ReadFile(gitPath)
		if err != nil {
			return "", ""
		}
		line := strings.TrimSpace(string(b))
		if !strings.HasPrefix(line, "gitdir:") {
			return "", ""
		}
		gd := strings.TrimSpace(strings.TrimPrefix(line, "gitdir:"))
		if !filepath.IsAbs(gd) {
			gd = filepath.Join(repo, gd)
		}
		gitDir = filepath.Clean(gd)
	}
	return head(gitDir)
}

// Worktrees is every linked worktree of the repository whose .git directory is
// gitDir, as absolute checkout paths, wherever on disk they live. It reads
// git's own registry — <gitDir>/worktrees/<id>/gitdir, which holds the path of
// the worktree's .git file — rather than walking for them, because a worktree
// is usually not under any scan root: an agent's .claude/worktrees/agent-*,
// a sibling ~/git/<repo>-wt-<branch>. An entry whose checkout has been deleted
// without `git worktree prune` is skipped. Like the rest of this package it
// runs no git.
func Worktrees(gitDir string) []string {
	ents, err := os.ReadDir(filepath.Join(gitDir, "worktrees"))
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range ents {
		if !e.IsDir() {
			continue
		}
		b, err := os.ReadFile(filepath.Join(gitDir, "worktrees", e.Name(), "gitdir"))
		if err != nil {
			continue
		}
		dotGit := strings.TrimSpace(string(b))
		if dotGit == "" {
			continue
		}
		if !filepath.IsAbs(dotGit) {
			dotGit = filepath.Join(gitDir, "worktrees", e.Name(), dotGit)
		}
		dotGit = filepath.Clean(dotGit)
		if fi, err := os.Stat(dotGit); err != nil || fi.IsDir() {
			continue
		}
		out = append(out, filepath.Dir(dotGit))
	}
	sort.Strings(out)
	return out
}

// headEntry is one git directory's resolved HEAD and the files that decided
// it, with their FileIDs when it was read.
type headEntry struct {
	paths       []string
	ids         []fsutil.FileID
	branch, sha string
}

// heads memoises head per git directory. refreshHeads re-resolves every
// checkout on every board scan, and most of them resolve through packed-refs:
// re-reading those was ~40% of a warm all-hit scan's allocations, to learn
// nothing had moved.
var heads struct {
	sync.Mutex
	m map[string]*headEntry
}

// head reads the branch and resolved HEAD out of a git directory without
// running git, answering from the memo while none of the files that decided
// the last answer has been rewritten.
func head(gitDir string) (branch, sha string) {
	heads.Lock()
	e := heads.m[gitDir]
	heads.Unlock()
	if e != nil && e.unchanged() {
		return e.branch, e.sha
	}
	// The first read only learns which files decide the answer; they are
	// stat'ed before the second read, so a write racing the two is seen as a
	// changed FileID next time rather than cached as current.
	_, _, paths := readHead(gitDir)
	ids := make([]fsutil.FileID, len(paths))
	for i, p := range paths {
		ids[i] = fsutil.StatID(p)
	}
	branch, sha, again := readHead(gitDir)
	if slices.Equal(paths, again) && (branch != "" || sha != "") {
		heads.Lock()
		if heads.m == nil {
			heads.m = map[string]*headEntry{}
		}
		heads.m[gitDir] = &headEntry{paths: paths, ids: ids, branch: branch, sha: sha}
		heads.Unlock()
	}
	return branch, sha
}

func (e *headEntry) unchanged() bool {
	for i, p := range e.paths {
		if fsutil.StatID(p) != e.ids[i] {
			return false
		}
	}
	return true
}

// readHead is head without the memo. It understands the three shapes that
// occur in practice: a symbolic ref into refs/heads, a loose ref file, and
// packed-refs. paths are every file the answer depends on, including the ones
// that do not exist now but would change it by appearing.
func readHead(gitDir string) (branch, sha string, paths []string) {
	headPath := filepath.Join(gitDir, "HEAD")
	paths = []string{headPath}
	b, err := os.ReadFile(headPath)
	if err != nil {
		return "", "", paths
	}
	line := strings.TrimSpace(string(b))
	if !strings.HasPrefix(line, "ref:") {
		// Detached HEAD: the file is the object id itself.
		return "", hexOnly(line), paths
	}
	ref := strings.TrimSpace(strings.TrimPrefix(line, "ref:"))
	branch = strings.TrimPrefix(ref, "refs/heads/")
	loose := filepath.Join(gitDir, filepath.FromSlash(ref))
	paths = append(paths, loose, filepath.Join(gitDir, "commondir"), filepath.Join(gitDir, "packed-refs"))
	cd := commonDir(gitDir)
	if cd != "" && cd != gitDir {
		paths = append(paths, filepath.Join(cd, filepath.FromSlash(ref)), filepath.Join(cd, "packed-refs"))
	}
	if v, err := os.ReadFile(loose); err == nil {
		return branch, hexOnly(strings.TrimSpace(string(v))), paths
	}
	// A worktree's own refs live in the common dir, and a repacked repository
	// has no loose ref file at all. commonDir resolves the first; packed-refs
	// answers the second.
	if cd != "" && cd != gitDir {
		if v, err := os.ReadFile(filepath.Join(cd, filepath.FromSlash(ref))); err == nil {
			return branch, hexOnly(strings.TrimSpace(string(v))), paths
		}
		if s := packed(cd, ref); s != "" {
			return branch, s, paths
		}
	}
	return branch, packed(gitDir, ref), paths
}

// commonDir is the shared .git of a linked worktree, or "" when this is an
// ordinary repository.
func commonDir(gitDir string) string {
	b, err := os.ReadFile(filepath.Join(gitDir, "commondir"))
	if err != nil {
		return ""
	}
	p := strings.TrimSpace(string(b))
	if !filepath.IsAbs(p) {
		p = filepath.Join(gitDir, p)
	}
	return filepath.Clean(p)
}

func packed(gitDir, ref string) string {
	f, err := os.Open(filepath.Join(gitDir, "packed-refs"))
	if err != nil {
		return ""
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		if line == "" || line[0] == '#' || line[0] == '^' {
			continue
		}
		sp, name, ok := strings.Cut(line, " ")
		if ok && name == ref {
			return hexOnly(sp)
		}
	}
	return ""
}

// hexOnly guards against a HEAD file holding something that is not an object
// id — a half-written ref during a checkout, say. A non-hex value is reported
// as no SHA rather than rendered as garbage in the Branch column.
func hexOnly(s string) string {
	if len(s) < 7 {
		return ""
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') && (c < 'A' || c > 'F') {
			return ""
		}
	}
	return s
}

// resolve fills in each repo's effective output directory from the spec, which
// is where the configured name, the configured central base and $GRAPHIFY_OUT
// are reconciled. The symlink is resolved so two worktrees sharing one output
// can be recognised as such.
//
// A per-repository override is not applied here: discover knows nothing about
// the sidecar, so the board layers that on afterwards (see board.derive).
func resolve(repos []Repo, spec OutSpec) {
	for i := range repos {
		// A row that already knows where its graph is keeps it: the walk only
		// pins Out when it found a graph somewhere the spec does not point.
		out := repos[i].Out
		if out == "" {
			out = spec.For(repos[i].Path)
		}
		if resolved, err := filepath.EvalSymlinks(out); err == nil {
			out = resolved
		}
		repos[i].Out = out
	}
}

// disambiguate gives colliding names enough of their parent path to tell them
// apart. Two checkouts called "api" under different groups are common.
func disambiguate(repos []Repo) {
	count := map[string]int{}
	for _, r := range repos {
		count[r.Name]++
	}
	for i := range repos {
		if count[repos[i].Name] < 2 {
			continue
		}
		parent := filepath.Base(filepath.Dir(repos[i].Path))
		if parent != "" && parent != "." && parent != string(filepath.Separator) {
			repos[i].Name = parent + "/" + repos[i].Name
		}
	}
}

// Cache memoises a walk keyed on the roots' modification times. A rescan tick
// that finds no root has been touched returns the previous slice without
// touching the filesystem beyond one Stat per root.
//
// The key is only the roots' own mtimes, which a repository appearing two
// levels down does not move — so the cache also expires on TTL. That keeps
// the steady-state tick free without letting a new checkout stay invisible
// until the next explicit rescan.
type Cache struct {
	mu    sync.Mutex
	key   string
	at    time.Time
	repos []Repo
	// TTL bounds how stale the cached listing may be. Zero means DefaultTTL.
	TTL time.Duration
}

// DefaultTTL is how long a cached walk is trusted when no root has been
// touched. The walk itself is tens of milliseconds over ~130 repositories, so
// this is about sparing the refresh tick, not about the walk being expensive.
const DefaultTTL = 2 * time.Minute

// Walk returns the cached result when the roots are unchanged, and a fresh
// walk otherwise.
func (c *Cache) Walk(opts Options) ([]Repo, error) {
	k := rootKey(opts)
	ttl := c.TTL
	if ttl <= 0 {
		ttl = DefaultTTL
	}
	c.mu.Lock()
	if c.key == k && c.repos != nil && time.Since(c.at) < ttl {
		repos := c.repos
		c.mu.Unlock()
		// The listing is cached; HEAD is not. A commit made in a terminal
		// moves .git/HEAD and nothing else — not the scan root's mtime, which
		// is this cache's key — so a branch, a short SHA and the board's
		// behind-HEAD verdict would all sit on the previous commit until the
		// TTL expired. Re-resolving is two small file reads per checkout,
		// which is a fraction of the walk this hit just skipped.
		return refreshHeads(repos), nil
	}
	c.mu.Unlock()

	repos, err := Walk(opts)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	c.key, c.repos, c.at = k, repos, time.Now()
	c.mu.Unlock()
	return repos, nil
}

// refreshHeads re-resolves every cached checkout's branch and HEAD.
//
// It returns a new slice rather than writing through the cached one: the
// cached slice has already been handed to callers, and the board reads it from
// the scan goroutine while the next tick is being served.
//
// A checkout whose HEAD cannot be read keeps the values it had. That case is a
// repository being deleted or a .git being rewritten mid-read, and blanking the
// Branch column for a tick would report it as something it is not.
func refreshHeads(repos []Repo) []Repo {
	out := make([]Repo, len(repos))
	copy(out, repos)
	for i := range out {
		if out[i].GitDir == "" {
			continue
		}
		branch, sha := head(out[i].GitDir)
		if branch == "" && sha == "" {
			continue
		}
		out[i].Branch, out[i].HeadSHA = branch, sha
	}
	return out
}

// Invalidate forces the next Walk to re-read the filesystem. The board calls
// it when the root set changes in settings.
func (c *Cache) Invalidate() {
	c.mu.Lock()
	c.key, c.repos, c.at = "", nil, time.Time{}
	c.mu.Unlock()
}

func rootKey(opts Options) string {
	var sb strings.Builder
	sb.WriteString(OutSpec{Name: opts.OutName, Base: opts.OutBase}.OutName())
	sb.WriteByte('|')
	sb.WriteString(opts.OutBase)
	sb.WriteByte('|')
	// Depth decides which checkouts a walk finds, so a changed depth must not
	// be answered from a walk at the old one for the rest of the TTL.
	sb.WriteString(strconv.Itoa(opts.Depth))
	sb.WriteByte('|')
	if opts.ShowHidden {
		sb.WriteString("hidden|")
	}
	if opts.ShowWorktrees {
		sb.WriteString("worktrees|")
	}
	for _, r := range opts.Roots {
		sb.WriteString(r)
		sb.WriteByte(':')
		if fi, err := os.Stat(r); err == nil {
			sb.WriteString(fi.ModTime().UTC().Format(time.RFC3339Nano))
		}
		sb.WriteByte('|')
	}
	return sb.String()
}
