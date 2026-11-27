package gfy

import (
	"os"
	"path/filepath"
	"testing"
)

// TestResolveBinMemo pins W24's caching: a found binary is remembered for its
// $PATH, a different $PATH searches again, and a miss is never remembered.
func TestResolveBinMemo(t *testing.T) {
	t.Setenv(GraftBinVar, "")
	t.Setenv("HOME", t.TempDir())
	dir := t.TempDir()
	bin := filepath.Join(dir, "graft")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	if got := GraftBin(); got != bin {
		t.Fatalf("GraftBin = %q, want %q", got, bin)
	}
	if err := os.Remove(bin); err != nil {
		t.Fatal(err)
	}
	if got := GraftBin(); got != bin {
		t.Fatalf("second call searched again: %q", got)
	}
	t.Setenv("PATH", t.TempDir())
	if got := GraftBin(); got != "graft" {
		t.Fatalf("new PATH served the old answer: %q", got)
	}
	// A miss, then an install: seen without a restart.
	other := filepath.Join(os.Getenv("PATH"), "graft")
	if err := os.WriteFile(other, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := GraftBin(); got != other {
		t.Fatalf("install after a miss not seen: %q", got)
	}
}
