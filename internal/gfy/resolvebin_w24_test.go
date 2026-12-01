package gfy

import (
	"os"
	"path/filepath"
	"testing"
)

// TestResolveBinMemo pins W24's caching: a found binary is remembered for its
// $PATH, a different $PATH searches again, and a miss is never remembered.
// Round-3 W16: a remembered binary that has since been deleted is searched for
// again, so a reinstall elsewhere is seen without a restart.
func TestResolveBinMemo(t *testing.T) {
	t.Setenv(GraftBinVar, "")
	t.Setenv("HOME", t.TempDir())
	first, second := t.TempDir(), t.TempDir()
	bin := filepath.Join(second, "graft")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", first+string(os.PathListSeparator)+second)
	if got := graftBin(); got != bin {
		t.Fatalf("graftBin = %q, want %q", got, bin)
	}
	// An earlier PATH entry appears: the memo still answers, unsearched.
	moved := filepath.Join(first, "graft")
	if err := os.WriteFile(moved, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := graftBin(); got != bin {
		t.Fatalf("second call searched again: %q", got)
	}
	// The remembered one is uninstalled: the live one is found.
	if err := os.Remove(bin); err != nil {
		t.Fatal(err)
	}
	if got := GraftReprobe(t.Context()).Bin; got != moved {
		t.Fatalf("GraftReprobe().Bin = %q after the memoised binary was removed, want %q", got, moved)
	}
	t.Setenv("PATH", t.TempDir())
	if got := graftBin(); got != "graft" {
		t.Fatalf("new PATH served the old answer: %q", got)
	}
	// A miss, then an install: seen without a restart.
	other := filepath.Join(os.Getenv("PATH"), "graft")
	if err := os.WriteFile(other, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := graftBin(); got != other {
		t.Fatalf("install after a miss not seen: %q", got)
	}
}
