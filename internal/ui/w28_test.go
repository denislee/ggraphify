package ui

import (
	"testing"

	"github.com/dns/ggraphify/internal/board"
)

// TestSearchMemo pins W28: the query is split and lowered once, a row's
// fields once per scan, and setRows' reset is what lets a renamed branch be
// searched by its new name.
func TestSearchMemo(t *testing.T) {
	if got := searchTerms("  Nova  GO "); len(got) != 2 || got[0] != "nova" || got[1] != "go" {
		t.Fatalf("searchTerms = %q", got)
	}
	a := &App{}
	r := &board.Row{Name: "Nova", Path: "/x/Nova", Branch: "Main"}
	if lw := a.loweredRow(r); lw.name != "nova" || lw.branch != "main" {
		t.Fatalf("loweredRow = %+v", lw)
	}
	if n := testing.AllocsPerRun(50, func() { a.loweredRow(r) }); n != 0 {
		t.Fatalf("memoised row re-lowered: %v allocs", n)
	}
	r.Branch = "Feature"
	a.lowered = nil // what setRows does
	if lw := a.loweredRow(r); lw.branch != "feature" {
		t.Fatalf("after a rescan = %+v", lw)
	}
}
