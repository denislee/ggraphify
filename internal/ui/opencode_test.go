package ui

import (
	"strings"
	"testing"
	"unicode/utf8"
)

// W22: shortVerdict cut at byte 60, and the message it shortens carries em
// dashes — one straddling the cut went into a GtkStringList as invalid UTF-8.
func TestShortVerdictCutsByRune(t *testing.T) {
	detail := "model unavailable: " + strings.Repeat("a", 59) + "—tail of the gateway message"
	got := shortVerdict(detail)
	if !utf8.ValidString(got) {
		t.Fatalf("shortVerdict = %q, not valid UTF-8", got)
	}
	if !strings.HasSuffix(got, "…") || utf8.RuneCountInString(got) != 61 {
		t.Errorf("shortVerdict = %q (%d runes), want 60 runes and an ellipsis", got, utf8.RuneCountInString(got))
	}
	if short := shortVerdict("x: fine"); short != "fine" {
		t.Errorf("a short verdict was rewritten: %q", short)
	}
}
