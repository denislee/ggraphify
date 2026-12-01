package gfy

import (
	"strings"
	"testing"
	"time"
)

// TestOllamaUnitsOneShowPerScope pins W13: derivedSlots and derivedContext
// together spawn systemctl twice (one show per scope), and not at all again
// within the TTL; and the facts read the way cat/is-enabled/show did.
func TestOllamaUnitsOneShowPerScope(t *testing.T) {
	t.Setenv(OllamaContextSlotVar, "")
	t.Setenv(OllamaSlotsVar, "")
	calls := 0
	orig := systemctlOutput
	systemctlOutput = func(args ...string) ([]byte, error) {
		calls++
		if args[0] == "--user" {
			// A disabled per-user unit beside the system one: it must not count.
			return []byte("LoadState=loaded\nUnitFileState=disabled\nEnvironment=" + OllamaParallelVar + "=9\n"), nil
		}
		return []byte("LoadState=loaded\nUnitFileState=enabled\nEnvironment=HOME=/var/lib/ollama " +
			OllamaParallelVar + "=2 " + OllamaContextVar + "=32768\n"), nil
	}
	t.Cleanup(func() { systemctlOutput = orig; invalidateUnitFacts() })
	invalidateUnitFacts()

	base := "http://127.0.0.1:11434"
	n, why := derivedSlots(base)
	if n != 2 || !strings.Contains(why, "system ollama.service") {
		t.Fatalf("derivedSlots = %d %q", n, why)
	}
	ctx, why := derivedContext(base, n)
	if ctx != 16384 || !strings.Contains(why, "system ollama.service") {
		t.Fatalf("derivedContext = %d %q", ctx, why)
	}
	if calls != 2 {
		t.Fatalf("systemctl spawned %d times for one probe, want 2", calls)
	}
	derivedSlots(base)
	derivedContext(base, n)
	if calls != 2 {
		t.Fatalf("cached facts re-spawned systemctl (%d)", calls)
	}
}

func TestShowUnitNotFound(t *testing.T) {
	orig := systemctlOutput
	systemctlOutput = func(args ...string) ([]byte, error) {
		return []byte("LoadState=not-found\nUnitFileState=\nEnvironment=\n"), nil
	}
	t.Cleanup(func() { systemctlOutput = orig })
	f := showUnit("ollama.service", false, "x")
	if f.exists || f.enabled || f.applies() {
		t.Fatalf("not-found unit read as %+v", f)
	}
}

// TestWaitOllamaPollsCheaply pins W14: waiting for a starting server polls
// the reach test alone — no systemd reads while it is down — and stops as
// soon as it answers.
func TestWaitOllamaPollsCheaply(t *testing.T) {
	spawns := 0
	origCtl, origAns := systemctlOutput, ollamaAnswers
	systemctlOutput = func(args ...string) ([]byte, error) { spawns++; return nil, errStr("no") }
	polls := 0
	ollamaAnswers = func() bool { polls++; return polls >= 4 }
	t.Cleanup(func() { systemctlOutput, ollamaAnswers = origCtl, origAns; invalidateUnitFacts() })
	invalidateUnitFacts()

	if !waitOllama(5*time.Second, time.Millisecond) {
		t.Fatal("waitOllama gave up on a server that answered")
	}
	if polls != 4 || spawns != 0 {
		t.Fatalf("polls = %d, systemctl spawns = %d; want 4 and 0", polls, spawns)
	}
	polls = -1000
	if waitOllama(20*time.Millisecond, time.Millisecond) {
		t.Fatal("waitOllama reported a silent server as up")
	}
}

// TestCanStartOllamaReadsCachedUnits pins round-3 W15: the start route comes
// from ollamaUnits, so a sweep's worth of CanStartOllama calls costs the two
// cached `systemctl show` spawns and not two or three per call; and a disabled
// per-user unit beside an existing system one still routes to "needs root".
func TestCanStartOllamaReadsCachedUnits(t *testing.T) {
	t.Setenv(OllamaBinVar, "/fake/ollama")
	calls := 0
	orig := systemctlOutput
	systemctlOutput = func(args ...string) ([]byte, error) {
		calls++
		if args[0] == "--user" {
			return []byte("LoadState=loaded\nUnitFileState=disabled\n"), nil
		}
		return []byte("LoadState=loaded\nUnitFileState=enabled\n"), nil
	}
	t.Cleanup(func() { systemctlOutput = orig; invalidateUnitFacts() })
	invalidateUnitFacts()

	for range 100 {
		if err := CanStartOllama(); !NeedsRoot(err) {
			t.Fatalf("CanStartOllama = %v, want needs-root", err)
		}
	}
	if !systemOwnsOllama() {
		t.Fatal("systemOwnsOllama = false beside a disabled user unit")
	}
	if calls != 2 {
		t.Fatalf("100 CanStartOllama calls spawned systemctl %d times, want 2", calls)
	}
}
