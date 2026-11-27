package ui

import (
	"testing"

	"github.com/dns/ggraphify/internal/usage"
)

// TestUsageAccountsServesTheWorkersAnswer pins W9: once a refresh has
// resolved the logins, the footer and report read that answer rather than
// listing $HOME again on the main thread.
func TestUsageAccountsServesTheWorkersAnswer(t *testing.T) {
	t.Setenv("HOME", t.TempDir()) // a home with no logins in it
	a := &App{usageAccts: []usage.Account{{Name: "cached", Dir: "/x"}}}
	got := a.usageAccounts()
	if len(got) != 1 || got[0].Name != "cached" {
		t.Fatalf("usageAccounts = %+v, want the cached answer", got)
	}
}
