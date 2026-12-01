package ui

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/diamondburned/gotk4-adwaita/pkg/adw"
	"github.com/diamondburned/gotk4/pkg/glib/v2"

	"github.com/dns/ggraphify/internal/gfy"
	"github.com/dns/ggraphify/internal/store"
)

// W13: a settings change while a probe is in flight used to be dropped
// (`if backendBusy { return }`), so the in-flight verdict — for the settings
// as they were — was the one painted, and the new pin was never checked.
func TestCheckBackendRechecksAChangeMadeMidProbe(t *testing.T) {
	gtkOrSkip(t)
	adw.Init()

	release := make(chan struct{})
	var asked []string
	origV, origR := backendVerdict, readyBackends
	backendVerdict = func(backend, model string) (string, bool, string) {
		asked = append(asked, backend) // probes are serialised by backendBusy
		if len(asked) == 1 {
			<-release
		}
		return backend, false, "verdict for " + backend
	}
	readyBackends = func(string, string) []gfy.BackendChoice { return nil }
	t.Cleanup(func() { backendVerdict, readyBackends = origV, origR })

	a := &App{}
	a.opts.Store = store.Open(filepath.Join(t.TempDir(), "state.json"))
	a.backendBanner = adw.NewBanner("")
	pick := func(b string) {
		s := a.opts.Store.Settings()
		s.Backend = b
		a.opts.Store.SetSettings(s)
		a.checkBackend()
	}

	pick("first-pin")
	pick("second-pin") // lands while the first probe is still out
	close(release)

	ctx := glib.MainContextDefault()
	deadline := time.Now().Add(5 * time.Second)
	for (a.backendBusy || !a.backendBanner.Revealed()) && time.Now().Before(deadline) {
		ctx.Iteration(false)
		time.Sleep(time.Millisecond)
	}
	if got := a.backendBanner.Title(); !strings.Contains(got, "verdict for second-pin") {
		t.Errorf("banner = %q, want the verdict for the second choice (probes asked: %v)", got, asked)
	}
}
