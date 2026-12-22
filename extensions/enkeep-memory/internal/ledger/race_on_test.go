//go:build race

package ledger

// raceEnabled: the race detector instruments this test binary, which slows execution;
// strict latency thresholds are enforced when !raceEnabled.
const raceEnabled = true
