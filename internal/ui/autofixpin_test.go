package ui

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/dns/ggraphify/internal/autofix"
	"github.com/dns/ggraphify/internal/gfy"
	"github.com/dns/ggraphify/internal/heal"
	"github.com/dns/ggraphify/internal/store"
)

// The local fallback follows Heavy work, not the general Backend. A board whose
// Backend is an OpenCode plan with an ollama tag left in Model, and whose Heavy
// pin is a local server, used to fall back to ollama with the stale tag; the
// Heavy pin and its own model are what the user chose for extractions.
func TestAutoFixLocalRunFollowsHeavyWork(t *testing.T) {
	t.Setenv(gfy.OllamaHostVar, "")
	if err := os.Unsetenv(gfy.OllamaHostVar); err != nil {
		t.Fatal(err)
	}
	t.Setenv(gfy.OllamaBaseURLVar, fakeModelServer(t, "qwen2.5-coder:7b", "qwen3:14b")+"/v1")
	gfy.InvalidateLocalProbe()
	t.Cleanup(gfy.InvalidateLocalProbe)

	set := store.Defaults()
	set.Backend, set.Model = gfy.OpenCodeBackend, "qwen2.5-coder:7b"
	set.HeavyBackend, set.HeavyModel = gfy.OllamaBackend, "qwen3:14b"
	if b, m, ok, why := autoFixLocalRun(set); !ok || b != gfy.OllamaBackend || m != "qwen3:14b" {
		t.Fatalf("local Heavy pin: got %s/%s ok=%v (%s), want ollama/qwen3:14b", b, m, ok, why)
	}

	// A billed Heavy pin: its model is not an ollama id, so the fallback asks
	// the server for its own default rather than for "opus".
	set.HeavyBackend, set.HeavyModel = gfy.ClaudeCLIBackend, "opus"
	if b, m, ok, why := autoFixLocalRun(set); !ok || b != gfy.OllamaBackend || m == "opus" || m == "" {
		t.Fatalf("billed Heavy pin: got %s/%s ok=%v (%s), want ollama with a served model", b, m, ok, why)
	}
}

// fakeModelServer answers the OpenAI-compatible model list, and ollama's
// native tags and ps with nothing loaded, for the given models.
func fakeModelServer(t *testing.T, models ...string) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		type entry struct {
			ID    string `json:"id,omitempty"`
			Name  string `json:"name,omitempty"`
			Model string `json:"model,omitempty"`
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/models":
			var data []entry
			for _, m := range models {
				data = append(data, entry{ID: m})
			}
			_ = json.NewEncoder(w).Encode(struct {
				Data []entry `json:"data"`
			}{data})
		case "/api/tags":
			var ms []entry
			for _, m := range models {
				ms = append(ms, entry{Name: m, Model: m})
			}
			_ = json.NewEncoder(w).Encode(struct {
				Models []entry `json:"models"`
			}{ms})
		case "/api/ps":
			_ = json.NewEncoder(w).Encode(struct {
				Models []entry `json:"models"`
			}{})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// The reroute table. The row that was the bug: Heavy work on claude-cli,
// metered fixes on, a local server up — the extraction went to ollama anyway.
func TestAutoFixToLocalHonoursThePin(t *testing.T) {
	local := autofix.Action{Local: true}
	cases := []struct {
		name    string
		pinned  string
		act     autofix.Action
		metered bool
		want    bool
	}{
		{"billed pin, metered on", gfy.ClaudeCLIBackend, local, true, false},
		{"billed pin, metered off", gfy.ClaudeCLIBackend, local, false, true},
		{"local pin, metered off", gfy.OllamaBackend, local, false, false},
		{"billed pin, no local model", gfy.ClaudeCLIBackend, autofix.Action{}, true, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			pol := autofix.Policy{Metered: c.metered, Local: c.act.Local}
			if got := autoFixToLocal(c.pinned, c.act, pol); got != c.want {
				t.Fatalf("autoFixToLocal(%s) = %v, want %v", c.pinned, got, c.want)
			}
		})
	}
}

// The log line names where the LLM steps actually went, and says METERED when
// one of them bills — it used to print the local model for every local policy.
func TestAutoFixPlanLineNamesTheRealBackend(t *testing.T) {
	act := autofix.Action{Local: true, Plan: heal.Plan{Steps: []heal.Step{{Kind: "extract"}}}}
	if !act.Plan.Metered() {
		t.Skip("extract is not metered in this build")
	}
	line := autoFixPlanLine(act, []string{gfy.ClaudeCLIBackend}, true)
	if !strings.Contains(line, gfy.ClaudeCLIBackend) || !strings.Contains(line, "METERED") {
		t.Fatalf("plan line %q does not name claude-cli as metered", line)
	}
	line = autoFixPlanLine(act, []string{"ollama/qwen3:14b"}, false)
	if !strings.Contains(line, "ollama/qwen3:14b") || !strings.Contains(line, "free") {
		t.Fatalf("plan line %q does not name the local model as free", line)
	}
}

// Following the work pins never invents a fallback: a billed pin with metered
// fixes off leaves the loop on the free plan, not on ollama.
func TestAutoFixFollowPinsHasNoFallback(t *testing.T) {
	set := store.Defaults()
	set.AutoFixFollowPins = true
	set.HeavyBackend, set.HeavyModel = gfy.ClaudeCLIBackend, "opus"
	set.LightBackend, set.LightModel = gfy.ClaudeCLIBackend, "haiku"

	if _, _, ok, why := autoFixPinsLocal(set); ok || !strings.Contains(why, "Heavy work") {
		t.Fatalf("billed Heavy pin: ok=%v why=%q, want not free and naming Heavy work", ok, why)
	}
	pol := autoFixPolicy(set)
	if pol.Local || pol.AllowMetered() {
		t.Fatalf("policy %+v: want no local fallback, no LLM steps", pol)
	}

	// Metered on: the pins themselves run, still with no reroute.
	set.AutoFixMetered = true
	pol = autoFixPolicy(set)
	if !pol.AllowMetered() || pol.Local {
		t.Fatalf("policy %+v: want the billed pins allowed and no local model", pol)
	}
	if autoFixToLocal(gfy.ClaudeCLIBackend, autofix.Action{Local: pol.Local}, pol) {
		t.Fatal("a followed billed pin was rerouted")
	}
}
