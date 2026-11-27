package gfy

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestSettingsHooksFollowsTheFile pins W26: both readers share one parse per
// version of settings.json, and an edit is seen.
func TestSettingsHooksFollowsTheFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "settings.json")
	write := func(body string, at time.Time) {
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		_ = os.Chtimes(p, at, at)
	}
	write(`{"hooks":{"PreToolUse":[{"hooks":[{"command":"graphify hook-guard"}]}]}}`, time.Now().Add(-time.Hour))
	if present, strict := graphifyGuard(p); !present || strict {
		t.Fatalf("guard = %v %v", present, strict)
	}
	write(`{"hooks":{"PreToolUse":[{"hooks":[{"command":"graphify hook-guard --strict"}]}]}}`, time.Now())
	if present, strict := graphifyGuard(p); !present || !strict {
		t.Fatalf("edit not seen: guard = %v %v", present, strict)
	}
	if _, _, err := graftHookEvents(p); err != nil {
		t.Fatal(err)
	}
	write(`{not json`, time.Now().Add(time.Hour))
	if present, _ := graphifyGuard(p); present {
		t.Fatal("a broken file still reported the guard")
	}
}
