package board

import (
	"strings"
	"testing"
)

// TestCompareGroupsParity pins W30: CompareGroups orders rows exactly as
// comparing their GroupOf strings did, and allocates nothing on clean paths.
func TestCompareGroupsParity(t *testing.T) {
	rows := []Row{
		{Root: "/a", Group: "x", Path: "/a/x/r"},
		{Root: "/a-b", Path: "/a-b/r"},
		{Root: "/a", Path: "/a/r"},
		{Root: "/", Group: "srv", Path: "/srv/r"},
		{Root: "/a/", Group: "y/z", Path: "/a/y/z/r"},
		{Root: "", Path: "/loose/r"},
		{Root: "/a/../b", Group: "q", Path: "/b/q/r"},
		{Root: "/a", Group: "x/y", Path: "/a/x/y/r"},
	}
	for _, x := range rows {
		for _, y := range rows {
			want := strings.Compare(GroupOf(x), GroupOf(y))
			if got := CompareGroups(&x, &y); got != want {
				t.Errorf("CompareGroups(%q|%q, %q|%q) = %d, want %d", x.Root, x.Group, y.Root, y.Group, got, want)
			}
		}
	}
	a, b := rows[0], rows[7]
	if n := testing.AllocsPerRun(100, func() { CompareGroups(&a, &b) }); n != 0 {
		t.Fatalf("CompareGroups allocated %v times", n)
	}
}

func BenchmarkCompareGroups(b *testing.B) {
	x := Row{Root: "/home/u/git", Group: "team/x", Path: "/home/u/git/team/x/r"}
	y := Row{Root: "/home/u/git", Group: "team/y", Path: "/home/u/git/team/y/r"}
	for b.Loop() {
		CompareGroups(&x, &y)
	}
}
