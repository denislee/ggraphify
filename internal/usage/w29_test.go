package usage

import (
	"math/rand"
	"sort"
	"strconv"
	"testing"
	"time"
)

// TestTopNMatchesSort pins W29: the top-n selection SessionRolls uses returns
// exactly the prefix a full sort would, ties on Last included.
func TestTopNMatchesSort(t *testing.T) {
	base := time.Now()
	rng := rand.New(rand.NewSource(1))
	var xs []*SessionRoll
	for i := 0; i < 500; i++ {
		xs = append(xs, &SessionRoll{Session: "s" + strconv.Itoa(i), Last: base.Add(time.Duration(rng.Intn(50)) * time.Second)})
	}
	less := func(a, b *SessionRoll) bool {
		if !a.Last.Equal(b.Last) {
			return a.Last.After(b.Last)
		}
		return a.Session < b.Session
	}
	want := append([]*SessionRoll(nil), xs...)
	sort.Slice(want, func(i, j int) bool { return less(want[i], want[j]) })
	for _, n := range []int{1, 16, 100, 499} {
		got := topN(append([]*SessionRoll(nil), xs...), n, less)
		if len(got) != n {
			t.Fatalf("n=%d: len %d", n, len(got))
		}
		for i := range got {
			if got[i] != want[i] {
				t.Fatalf("n=%d: [%d] = %s, want %s", n, i, got[i].Session, want[i].Session)
			}
		}
	}
}

// TestSplitFailNoAlloc pins W29's splitFail change, and that it still inverts
// failKey.
func TestSplitFailNoAlloc(t *testing.T) {
	k := failKey(Graft, FailNoGraph, "explain")
	tool, reason, verb := splitFail(k)
	if tool != Graft || reason != FailNoGraph || verb != "explain" {
		t.Fatalf("splitFail(%q) = %v %v %q", k, tool, reason, verb)
	}
	if n := testing.AllocsPerRun(100, func() { splitFail(k) }); n != 0 {
		t.Fatalf("splitFail allocated %v times", n)
	}
	if tool, reason, verb := splitFail("junk"); tool != Graphify || reason != FailOther || verb != "junk" {
		t.Fatalf("malformed key = %v %v %q", tool, reason, verb)
	}
}

// TestForgetReposShrinks pins W31: session-dir stamps of repositories that
// left the board are dropped.
func TestForgetReposShrinks(t *testing.T) {
	var sc scanCache
	for _, r := range []string{"/a", "/b", "/c"} {
		sc.sessionDirChanged(r)
	}
	sc.forgetRepos([]string{"/a"})
	if len(sc.sessDirs) != 1 || sc.sessDirs["/a"] == nil {
		t.Fatalf("sessDirs = %v", sc.sessDirs)
	}
}
