package jobs

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/dns/ggraphify/internal/gfy"
)

// TestGraftDeepSubmitProbesASharedProxyOnce pins round-3 W29: a graft-deep
// row on an OpenCode plan, against a proxy another ggraphify serves, asks that
// proxy once per SubmitCmd (GraftTargetFor) — not again from GraftDeepEnv, and
// not from a providers.json registration graft never reads.
func TestGraftDeepSubmitProbesASharedProxyOnce(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv(gfy.OpenCodeKeyVar, "sk-test")
	graft := filepath.Join(t.TempDir(), "graft")
	if err := os.WriteFile(graft, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv(gfy.GraftBinVar, graft)

	// The gateway the preflight asks for one token: it answers.
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"ok"}}]}`))
	}))
	t.Cleanup(gw.Close)
	t.Setenv(gfy.OpenCodeBaseURLVar, gw.URL+"/v1")

	// Another ggraphify's proxy, holding the port.
	var probes atomic.Int32
	sibling := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/__ggraphify/opencode" {
			probes.Add(1)
			_, _ = w.Write([]byte("ggraphify opencode-go proxy plans=go,zen,ollama"))
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(sibling.Close)
	t.Setenv(gfy.OpenCodePortVar, strings.TrimPrefix(sibling.URL, "http://127.0.0.1:"))

	r := New(Options{})
	defer r.Close()
	repo := repoDir(t)
	p := gfy.Params{Repo: repo, Backend: gfy.OpenCodeBackend, Model: "glm-5.3-flash", Deep: true}
	if _, err := r.SubmitCmd(gfy.GraftDeepKind, repo, "Deep", p, nil); err != nil {
		t.Fatalf("SubmitCmd: %v", err)
	}
	if got := probes.Load(); got != 1 {
		t.Fatalf("one graft-deep SubmitCmd probed the shared proxy %d times, want 1", got)
	}
}
