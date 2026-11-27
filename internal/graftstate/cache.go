package graftstate

import (
	"path/filepath"
	"time"

	"github.com/dns/ggraphify/internal/fsutil"
	"github.com/dns/ggraphify/internal/statecache"
)

// Cache memoises derived graft state on the identity of the files it was
// derived from, exactly as graphstate.Cache does for graphify's output.
//
// The key is the graft directory's own identity — wiring.json's size and
// mtime, the newest fingerprint's, and the concept manifest's — so any graft
// run, from this board or from a terminal or from an agent's own MCP call,
// moves it and invalidates the entry.
//
// Drift is deliberately NOT part of the key: editing a source file changes
// nothing inside graft/, and a cached "no drift" answer would be exactly
// wrong. So an entry has two layers, as graphstate.Cache's does: the static
// layer (counters, size, Has*/Deep/Exposed, the file count) is keyed on the
// stamp alone and never expires, and only the drift layer — the fingerprint
// re-read and the per-file stat pass — runs on the TTL.
type Cache struct {
	// s holds the entries and counts invalidations, per repository and
	// board-wide, so a derivation that was already in flight when its
	// repository was invalidated does not store a result computed from
	// superseded inputs.
	s statecache.Store[entry]
	// TTL bounds how stale a cached derivation may be. Zero means DefaultTTL.
	TTL time.Duration
	// SizeTTL bounds how stale the Size column may be. Zero means
	// DefaultSizeTTL. See entry.sizeAt.
	SizeTTL time.Duration
}

// DefaultTTL matches graphstate's, for the same reason: short enough that an
// edit shows up as drift within a tick or two, long enough that most ticks
// skip the stat pass entirely.
const DefaultTTL = 45 * time.Second

// DefaultSizeTTL is how often the graft directory is re-walked for its size
// while its stamp holds still. The stamp cannot see growth inside .cache/ or
// the card subdirectories, so a size kept for as long as the stamp would never
// move again; a walk per drift tick would cost more than the column is worth.
const DefaultSizeTTL = 5 * time.Minute

// derived is called between a derivation and its store, by tests only.
var derived func(repo string)

type entry struct {
	key string
	// st is readStatic's result for key, without its fingerprint records:
	// those are re-read when the drift layer expires rather than kept.
	st static
	at time.Time // when the drift layer was last derived
	i  Index
	// sizeAt is when st.i.SizeBytes was last walked. Size is the one field
	// of the static layer the stamp does not cover, so it has its own TTL.
	sizeAt time.Time
}

// Read returns the cached derivation when the graft directory is unchanged and
// the entry is fresh, and derives it otherwise.
func (c *Cache) Read(opts Options) (Index, error) {
	dir := opts.Dir
	if dir == "" {
		dir = DirFor(opts.Repo)
	}
	key := dirKey(dir)
	if dir == DirFor(opts.Repo) {
		// exposedToGit reads the checkout's root .gitignore, which is
		// outside the graft directory and moves on its own.
		key = string(fsutil.AppendStat([]byte(key), ".gitignore", filepath.Join(opts.Repo, ".gitignore")))
	}
	ttl := statecache.Or(c.TTL, DefaultTTL)

	e, ok, at := c.s.Get(opts.Repo)
	if ok && e.key == key && time.Since(e.at) < ttl {
		return e.i, nil
	}

	sizeTTL := statecache.Or(c.SizeTTL, DefaultSizeTTL)

	var st static
	sizeAt := time.Now()
	if ok && e.key == key {
		// Only the drift layer has expired — and possibly the size, which
		// files added under .cache/ change without moving the stamp.
		st, sizeAt = e.st, e.sizeAt
		hasDir := !st.final || st.i.State != StateNone
		if hasDir && time.Since(sizeAt) >= sizeTTL {
			st.i.SizeBytes = fsutil.DirSize(dir)
			sizeAt = time.Now()
		}
		if !st.final && !opts.SkipDrift {
			st.fp, st.fpOK = readFingerprint(st.fpPath)
		}
	} else {
		var err error
		st, err = readStatic(opts)
		if err != nil {
			return st.i, err
		}
	}
	i := st.i
	if !st.final {
		i = finishRead(st.i, st.fp, st.fpOK, opts)
	}
	st.fp, st.fpOK = nil, false
	if derived != nil {
		derived(opts.Repo) // test seam, as in graphstate.Cache.Read
	}
	c.s.Put(opts.Repo, at, entry{key: key, st: st, at: time.Now(), i: i, sizeAt: sizeAt})
	return i, nil
}

// Invalidate drops one repository's entry. The board calls it the moment a
// graft job for that repository finishes.
func (c *Cache) Invalidate(repo string) { c.s.Invalidate(repo) }

// Prune drops every repository not in keep, both its entry and its
// invalidation counter, and returns how many entries it dropped. Checkouts
// come and go — agent worktrees above all — and a cache that only adds keys
// holds every one it has ever seen.
//
// Dropping a counter resets it to zero, which would let a read stamped before
// the prune match a later Invalidate's count and store a superseded answer —
// or simply put the pruned key straight back. So a prune that drops anything
// also moves the board-wide epoch, exactly as Clear does.
func (c *Cache) Prune(keep map[string]bool) int { return c.s.Prune(keep) }

// Clear drops everything, for an explicit rescan.
func (c *Cache) Clear() { c.s.Clear() }

// dirKey fingerprints a graft directory cheaply: three stats and one small
// directory read, no file contents.
func dirKey(dir string) string {
	var b []byte
	b = fsutil.AppendStat(b, ".", dir) // a file created or removed at the top
	for _, rel := range []string{
		filepath.Join(graphDir, wiringFile),
		manifestFile,
		indexFile,
	} {
		b = fsutil.AppendStat(b, rel, filepath.Join(dir, rel))
	}
	if fp := newestFingerprintMemo(filepath.Join(dir, cacheDir)); fp != "" {
		b = fsutil.AppendStat(b, fingerprintPr, fp)
	} else {
		b = append(b, fingerprintPr...)
		b = append(b, "-|"...)
	}
	return string(b)
}
