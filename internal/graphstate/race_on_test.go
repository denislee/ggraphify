//go:build race

package graphstate

// raceEnabled: the race detector randomly drops sync.Pool items and adds its
// own allocations, so allocation budgets do not hold under -race.
const raceEnabled = true
