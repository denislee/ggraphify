package statecache

import (
	"testing"
	"time"
)

func TestPutStoresUnderAnUnmovedStamp(t *testing.T) {
	var s Store[int]
	_, ok, at := s.Get("a")
	if ok {
		t.Fatal("a zero Store has an entry")
	}
	if !s.Put("a", at, 1) {
		t.Fatal("Put under an unmoved stamp did not store")
	}
	if v, ok, _ := s.Get("a"); !ok || v != 1 {
		t.Fatalf("Get = %d, %v; want 1, true", v, ok)
	}
}

// A derivation stamped before an invalidation must not store its now
// superseded answer — the whole point of the generations.
func TestGenerationMovesOnInvalidate(t *testing.T) {
	for _, tc := range []struct {
		name string
		op   func(*Store[int])
	}{
		{"Invalidate", func(s *Store[int]) { s.Invalidate("a") }},
		{"Clear", func(s *Store[int]) { s.Clear() }},
		{"Prune", func(s *Store[int]) { s.Prune(map[string]bool{}) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var s Store[int]
			_, _, at := s.Get("a")
			s.Put("a", at, 1)
			_, _, stale := s.Get("a")
			tc.op(&s)
			if s.Put("a", stale, 2) {
				t.Fatal("Put with a stamp from before the invalidation stored")
			}
			if v, ok, _ := s.Get("a"); ok && v == 2 {
				t.Fatal("the superseded answer is visible")
			}
			_, _, fresh := s.Get("a")
			if !s.Put("a", fresh, 3) {
				t.Fatal("Put with a stamp taken after the invalidation did not store")
			}
		})
	}
}

func TestInvalidateIsPerRepository(t *testing.T) {
	var s Store[int]
	_, _, atB := s.Get("b")
	s.Invalidate("a")
	if !s.Put("b", atB, 1) {
		t.Fatal("invalidating a moved b's generation")
	}
}

func TestPruneKeepsListed(t *testing.T) {
	var s Store[int]
	for _, r := range []string{"a", "b"} {
		_, _, at := s.Get(r)
		s.Put(r, at, 1)
	}
	if n := s.Prune(map[string]bool{"a": true}); n != 1 {
		t.Fatalf("Prune dropped %d, want 1", n)
	}
	if _, ok, _ := s.Get("a"); !ok {
		t.Fatal("Prune dropped a kept repository")
	}
	if _, ok, _ := s.Get("b"); ok {
		t.Fatal("Prune kept an unlisted repository")
	}

	// A prune that drops nothing leaves outstanding stamps valid.
	_, _, at := s.Get("a")
	if n := s.Prune(map[string]bool{"a": true}); n != 0 {
		t.Fatalf("second Prune dropped %d, want 0", n)
	}
	if !s.Put("a", at, 2) {
		t.Fatal("a no-op Prune invalidated an outstanding stamp")
	}
}

func TestOr(t *testing.T) {
	for _, tc := range []struct{ d, def, want time.Duration }{
		{0, time.Second, time.Second},
		{-time.Minute, time.Second, time.Second},
		{time.Minute, time.Second, time.Minute},
	} {
		if got := Or(tc.d, tc.def); got != tc.want {
			t.Errorf("Or(%v, %v) = %v, want %v", tc.d, tc.def, got, tc.want)
		}
	}
}
