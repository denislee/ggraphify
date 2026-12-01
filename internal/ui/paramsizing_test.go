package ui

import (
	"path/filepath"
	"testing"

	"github.com/dns/ggraphify/internal/board"
	"github.com/dns/ggraphify/internal/discover"
	"github.com/dns/ggraphify/internal/gfy"
	"github.com/dns/ggraphify/internal/jobs"
	"github.com/dns/ggraphify/internal/store"
)

// W30: paramsFor sized every kind for the local server, so an update, an
// export or a tooltip's argv (params, kind "") paid a local probe — cold, up
// to ~2 s on the GTK thread — for flags none of them carries. Only a kind
// that talks to a model is sized, as ggraphify-job already does.
func TestParamsForSizesOnlyModelKinds(t *testing.T) {
	// Nothing listens on port 1: a probe, if one is made, fails fast.
	t.Setenv(gfy.OllamaBaseURLVar, "http://127.0.0.1:1")
	st := store.Open(filepath.Join(t.TempDir(), "state.json"))
	set := st.Settings()
	set.Backend = gfy.OllamaBackend
	st.SetSettings(set)
	r := jobs.New(jobs.Options{})
	t.Cleanup(r.Close)
	a := &App{opts: Options{Store: st}, runner: r}
	row := board.Row{Repo: discover.Repo{Name: "x", Path: t.TempDir()}}

	for _, kind := range []string{"update", ""} {
		p := a.paramsFor(kind, row)
		if p.Backend != gfy.OllamaBackend {
			t.Fatalf("%q: backend = %q, want ollama (the test is not exercising a local backend)", kind, p.Backend)
		}
		if p.APITimeout != 0 || p.TokenBudget != 0 || p.LocalLanes != 0 {
			t.Errorf("%q was sized for the local server: timeout=%d budget=%d lanes=%d",
				kind, p.APITimeout, p.TokenBudget, p.LocalLanes)
		}
	}
	if p := a.paramsFor("extract", row); p.APITimeout == 0 {
		t.Error("extract, which talks to the model, was not sized")
	}
}
