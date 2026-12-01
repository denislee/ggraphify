//go:build race

package ui

// raceOn is true under -race, whose checkptr trips on gotk4 v0.4.1 marshalling
// a container's existing child (FirstChild) — so a test that repaints a
// built page a second time can only do that half without it.
const raceOn = true
