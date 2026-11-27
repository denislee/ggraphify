package graftstate

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestNewestFingerprintMemoFollowsTheDirectory pins W30: the memo answers as
// newestFingerprint does, and a fingerprint added later (which moves the
// directory) is picked up rather than served stale.
func TestNewestFingerprintMemoFollowsTheDirectory(t *testing.T) {
	cache := t.TempDir()
	a := filepath.Join(cache, fingerprintPr+"a.json")
	if err := os.WriteFile(a, []byte(`{}`), 0o644); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-time.Hour)
	_ = os.Chtimes(a, old, old)
	_ = os.Chtimes(cache, old, old)
	if got := newestFingerprintMemo(cache); got != a {
		t.Fatalf("memo = %q, want %q", got, a)
	}
	b := filepath.Join(cache, fingerprintPr+"b.json")
	if err := os.WriteFile(b, []byte(`{}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, want := newestFingerprintMemo(cache), newestFingerprint(cache); got != want || got != b {
		t.Fatalf("after a new fingerprint: memo = %q, scan = %q, want %q", got, want, b)
	}
	if got := newestFingerprintMemo(filepath.Join(cache, "missing")); got != "" {
		t.Fatalf("missing dir = %q", got)
	}
}
