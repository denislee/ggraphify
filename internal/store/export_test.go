package store

// Overrides returns every stored override, for the settings dialog's list.
func (s *Store) Overrides() map[string]RepoOverride {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make(map[string]RepoOverride, len(s.s.Repos))
	for k, v := range s.s.Repos {
		out[k] = v
	}
	return out
}
