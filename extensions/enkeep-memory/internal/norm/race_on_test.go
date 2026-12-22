//go:build race

package norm

// raceEnabled: the race detector instruments this test binary, which inflates
// allocation counts; strict allocation budgets are enforced without -race.
const raceEnabled = true
