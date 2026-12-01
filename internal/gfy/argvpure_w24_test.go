package gfy

import (
	"slices"
	"strconv"
	"strings"
	"testing"
)

// TestArgvGraftDeepStartsNothing pins W24: building a graft-deep argv for an
// OpenCode plan names the proxy's URL without binding or probing it — Argv is
// called from a hover tooltip on the GTK thread.
func TestArgvGraftDeepStartsNothing(t *testing.T) {
	plan := OpenCodePlanFor(OpenCodeBackend)
	t.Setenv(plan.KeyVar, "test-key")
	proxyState.Lock()
	saved := proxyState.root
	proxyState.root = ""
	proxyState.Unlock()
	t.Cleanup(func() {
		proxyState.Lock()
		proxyState.root = saved
		proxyState.Unlock()
	})

	argv := Argv(GraftDeepKind, Params{Repo: "/r", Backend: OpenCodeBackend, Model: "m"})
	if argv == nil {
		t.Fatal("no argv for a resolvable plan")
	}
	i := slices.Index(argv, "--base-url")
	if i < 0 || !strings.HasPrefix(argv[i+1], "http://127.0.0.1:"+strconv.Itoa(openCodeProxyPort())) {
		t.Fatalf("argv = %q", argv)
	}
	proxyState.Lock()
	root := proxyState.root
	proxyState.Unlock()
	if root != "" {
		t.Fatalf("Argv brought the proxy up at %s", root)
	}
}
