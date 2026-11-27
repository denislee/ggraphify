package ui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dns/ggraphify/internal/store"
)

// TestSaveWarningSurfacesAFailedSave pins W34: a store whose save failed puts
// a warning on the status bar; a healthy one puts nothing.
func TestSaveWarningSurfacesAFailedSave(t *testing.T) {
	if w := saveWarning(nil); w != "" {
		t.Fatalf("nil store warned %q", w)
	}
	blocker := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	st := store.Open(filepath.Join(blocker, "state.json")) // parent is a file
	if w := saveWarning(st); w != "" {
		t.Fatalf("warned before any save: %q", w)
	}
	_ = st.Save()
	if w := saveWarning(st); !strings.Contains(w, "not saved") {
		t.Fatalf("failed save not surfaced: %q", w)
	}
	ok := store.Open(filepath.Join(t.TempDir(), "state.json"))
	_ = ok.Save()
	if w := saveWarning(ok); w != "" {
		t.Fatalf("healthy store warned %q", w)
	}
}
