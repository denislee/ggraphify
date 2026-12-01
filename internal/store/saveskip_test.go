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

// TestSaveRepairsAnExternalRewrite pins W34: the digest skip also needs the
// file to be the one this store wrote. Overwritten behind its back with other
// bytes, the next save writes again instead of trusting the old digest.
func TestSaveRepairsAnExternalRewrite(t *testing.T) {
	s, path := tempStore(t)
	writes := 0
	s.beforeRename = func() { writes++ }
	if err := s.Save(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("{\"version\":0}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.Save(); err != nil {
		t.Fatal(err)
	}
	if writes != 2 {
		t.Fatalf("a file rewritten externally was not repaired (%d writes, want 2)", writes)
	}
	if b, _ := os.ReadFile(path); string(b) == "{\"version\":0}\n" {
		t.Fatal("the foreign bytes are still on disk")
	}
}
