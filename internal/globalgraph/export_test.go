package globalgraph

// Len is how many repositories are in the global graph.
func (m *Manifest) Len() int {
	if m == nil {
		return 0
	}
	return len(m.Entries)
}
