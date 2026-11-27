package store

import (
	"os"
	"testing"
)

// TestSaveSkipsUnchangedBytes pins W20: a save whose bytes match the last
// write does not rewrite the file, a changed state does, and a file deleted
// behind the store's back is written again.
func TestSaveSkipsUnchangedBytes(t *testing.T) {
	s, path := tempStore(t)
	writes := 0
	s.beforeRename = func() { writes++ }

	if err := s.Save(); err != nil {
		t.Fatal(err)
	}
	if err := s.Save(); err != nil {
		t.Fatal(err)
	}
	if writes != 1 {
		t.Fatalf("two saves of one state wrote %d times, want 1", writes)
	}
	s.SetScheme("dark")
	if err := s.Flush(); err != nil {
		t.Fatal(err)
	}
	if writes != 2 {
		t.Fatalf("a changed state was not written (%d)", writes)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := s.Save(); err != nil {
		t.Fatal(err)
	}
	if writes != 3 {
		t.Fatalf("a deleted file was not rewritten (%d)", writes)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal(err)
	}
}
