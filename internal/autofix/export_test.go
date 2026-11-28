package autofix

// Spends reports whether acting on this policy can put a charge on the user's
// account — which is true of the billed backend and false of a local model, no
// matter how much LLM work either of them does.
func (p Policy) Spends() bool { return p.Metered && !p.Local }
