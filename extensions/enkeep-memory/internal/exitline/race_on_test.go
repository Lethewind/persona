//go:build race

package exitline

// raceEnabled: the race detector instruments this test binary, which inflates
// allocation counts; strict allocation budgets are enforced without -race.
const raceEnabled = true
