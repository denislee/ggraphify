// Package statecache is the bookkeeping graphstate.Cache and graftstate.Cache
// share: entries by repository, and the invalidation generations that keep a
// derivation already in flight when its repository was invalidated from
// storing a result computed from superseded inputs.
package statecache

import (
	"sync"
	"time"
)

// Store holds one entry per repository. The zero value is ready to use.
type Store[E any] struct {
	mu sync.Mutex
	m  map[string]E
	// gen counts invalidations per repository, clears board-wide ones.
	gen    map[string]uint64
	clears uint64
}

// Stamp is the invalidation state a derivation was started under. Put stores
// only when the stamp has not moved since.
type Stamp struct {
	clears uint64
	repo   uint64
}

// Get returns repo's entry, whether there is one, and the stamp to hand to
// Put once a fresh derivation is ready.
func (s *Store[E]) Get(repo string) (E, bool, Stamp) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.m[repo]
	return e, ok, Stamp{clears: s.clears, repo: s.gen[repo]}
}

// Has reports whether repo has an entry.
func (s *Store[E]) Has(repo string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.m[repo]
	return ok
}

// Put stores e for repo unless repo — or the whole store — was invalidated
// since at was taken, and reports whether it stored.
func (s *Store[E]) Put(repo string, at Stamp, e E) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if (Stamp{clears: s.clears, repo: s.gen[repo]}) != at {
		return false
	}
	if s.m == nil {
		s.m = map[string]E{}
	}
	s.m[repo] = e
	return true
}

// Invalidate drops one repository's entry and moves its generation.
func (s *Store[E]) Invalidate(repo string) {
	s.mu.Lock()
	delete(s.m, repo)
	if s.gen == nil {
		s.gen = map[string]uint64{}
	}
	s.gen[repo]++
	s.mu.Unlock()
}

// Prune drops every repository not in keep, both its entry and its
// generation, and returns how many entries it dropped.
//
// Dropping a generation resets it to zero, which would let a read stamped
// before the prune match a later Invalidate's count and store a superseded
// answer — or simply put the pruned key straight back. So a prune that drops
// anything also moves the board-wide epoch, as Clear does.
func (s *Store[E]) Prune(keep map[string]bool) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n, dropped := 0, false
	for repo := range s.m {
		if !keep[repo] {
			delete(s.m, repo)
			n++
			dropped = true
		}
	}
	for repo := range s.gen {
		if !keep[repo] {
			delete(s.gen, repo)
			dropped = true
		}
	}
	if dropped {
		s.clears++
	}
	return n
}

// Clear drops everything.
func (s *Store[E]) Clear() {
	s.mu.Lock()
	s.m = nil
	s.gen = nil
	s.clears++
	s.mu.Unlock()
}

// Or is d, or def when d is not positive: a TTL field's zero means default.
func Or(d, def time.Duration) time.Duration {
	if d <= 0 {
		return def
	}
	return d
}
