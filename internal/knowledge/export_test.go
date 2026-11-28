package knowledge

import "path/filepath"

// Lookup answers the one question a consumer asks: where is this checkout's
// graph? It is here so that ggraphify's own commands resolve through the same
// file they publish, rather than keeping a second path of their own.
func Lookup(base, repo string) (Entry, bool) {
	path := Path(base)
	if path == "" {
		return Entry{}, false
	}
	ix, err := Load(path)
	if err != nil {
		return Entry{}, false
	}
	if abs, err := filepath.Abs(repo); err == nil {
		repo = abs
	}
	e, ok := ix.Entries[filepath.Clean(repo)]
	return e, ok
}
