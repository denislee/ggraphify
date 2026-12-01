package ui

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/diamondburned/gotk4-adwaita/pkg/adw"
	"github.com/diamondburned/gotk4/pkg/glib/v2"
	"github.com/diamondburned/gotk4/pkg/gtk/v4"

	"github.com/dns/ggraphify/internal/gfy"
	"github.com/dns/ggraphify/internal/store"
)

// pumpFor runs the default main context for d, so idle callbacks land.
func pumpFor(d time.Duration, done func() bool) {
	ctx := glib.MainContextDefault()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) && (done == nil || !done()) {
		ctx.Iteration(false)
		time.Sleep(time.Millisecond)
	}
}

// setupOrderApp is an App with a store, for the account-switch tests below.
func setupOrderApp(t *testing.T) (*App, func(acct string)) {
	t.Helper()
	gtkOrSkip(t)
	adw.Init()
	a := &App{}
	a.opts.Store = store.Open(filepath.Join(t.TempDir(), "state.json"))
	return a, func(acct string) {
		s := a.opts.Store.Settings()
		s.ClaudeAccount = acct
		a.opts.Store.SetSettings(s)
	}
}

// W23: checkGraftSetup is fire-and-forget, and the first launch pays an
// uncached probe subprocess, so after an account switch the older result can
// land last. It used to win.
func TestCheckGraftSetupKeepsTheNewestLaunch(t *testing.T) {
	a, switchTo := setupOrderApp(t)
	a.graftGroup = adw.NewPreferencesGroup()
	a.graftSummary = adw.NewActionRow()
	a.graftFixBtn = gtk.NewButton()

	release := make(chan struct{})
	origP, origI := graftProbe, inspectGraft
	graftProbe = func(context.Context) gfy.GraftVersion { return gfy.GraftVersion{} }
	inspectGraft = func(_ gfy.GraftVersion, sel string) gfy.GraftSetup {
		if sel == "old" {
			<-release
		}
		return gfy.GraftSetup{Dir: sel}
	}
	t.Cleanup(func() { graftProbe, inspectGraft = origP, origI })

	switchTo("old")
	a.checkGraftSetup(false)
	switchTo("new")
	a.checkGraftSetup(false)
	pumpFor(5*time.Second, func() bool { return a.graftSetup.Dir == "new" })
	close(release)
	pumpFor(200*time.Millisecond, nil)
	if a.graftSetup.Dir != "new" {
		t.Errorf("graftSetup describes %q, want the newest launch's account", a.graftSetup.Dir)
	}
}

// W23, the same race one group up.
func TestCheckClaudeKeepsTheNewestLaunch(t *testing.T) {
	a, switchTo := setupOrderApp(t)
	a.claudeGroup = adw.NewPreferencesGroup()
	a.claudeSummary = adw.NewActionRow()
	a.claudeFixBtn = gtk.NewButton()

	release := make(chan struct{})
	orig := inspectClaude
	inspectClaude = func(_ gfy.Version, sel string) gfy.ClaudeSetup {
		if sel == "old" {
			<-release
		}
		return gfy.ClaudeSetup{Dir: sel}
	}
	t.Cleanup(func() { inspectClaude = orig })

	switchTo("old")
	a.checkClaude(false)
	switchTo("new")
	a.checkClaude(false)
	pumpFor(5*time.Second, func() bool { return a.claudeSetup.Dir == "new" })
	close(release)
	pumpFor(200*time.Millisecond, nil)
	if a.claudeSetup.Dir != "new" {
		t.Errorf("claudeSetup describes %q, want the newest launch's account", a.claudeSetup.Dir)
	}
}
