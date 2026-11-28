package gfy

import "time"

// InspectClaude reads the Claude Code side of the integration and reports what
// it found. v is the board's graphify version probe; pass the one it already
// has rather than probing again.
//
// It inspects the directory the environment resolves to. Use InspectClaudeIn
// when a specific account is selected in settings — a board that checked
// ~/.claude while its jobs ran against ~/.claude-work would be answering about
// an install nobody is using.
func InspectClaude(v Version) ClaudeSetup { return InspectClaudeIn(v, "") }

// Suspended reports whether this lease is currently given back, for a caller
// deciding whether a resume has anything to do.
func (l *OllamaLease) Suspended() bool {
	if l == nil {
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.state == leaseSuspended
}

// invalidateUnitFacts drops ollamaUnits' answer, for tests and for a caller
// that has just changed a unit.
func invalidateUnitFacts() {
	unitFactsCache.Lock()
	unitFactsCache.at = time.Time{}
	unitFactsCache.Unlock()
}
