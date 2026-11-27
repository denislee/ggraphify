package applog

import (
	"strings"
	"testing"
)

// TestTextSinceAppends pins W8: what TextSince returns after a render is
// exactly what TextFrom gained, level filter included; an eviction or a Clear
// refuses so the caller redraws.
func TestTextSinceAppends(t *testing.T) {
	l := New(8)
	l.SetMirror(nil)
	l.Add(Info, "one")
	l.Add(Debug, "noise")
	before, gen := l.TextFromGen(Info)
	l.Add(Info, "two")
	l.Add(Debug, "more noise")
	l.Add(Warn, "three")
	delta, gen2, ok := l.TextSince(gen, Info)
	if !ok {
		t.Fatal("append refused with nothing evicted")
	}
	if after := l.TextFrom(Info); before+delta != after {
		t.Fatalf("before+delta != after:\n%q\n%q", before+delta, after)
	}
	if strings.Contains(delta, "noise") {
		t.Fatalf("delta ignored the level: %q", delta)
	}
	if d, _, ok := l.TextSince(gen2, Info); !ok || d != "" {
		t.Fatalf("nothing new = %q %v", d, ok)
	}
	for i := 0; i < 10; i++ {
		l.Add(Info, "fill")
	}
	if _, _, ok := l.TextSince(gen2, Info); ok {
		t.Fatal("append allowed across an eviction")
	}
	_, g3 := l.TextFromGen(Info)
	l.Clear()
	if _, _, ok := l.TextSince(g3, Info); ok {
		t.Fatal("append allowed across a Clear")
	}
}
