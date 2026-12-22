//go:build race

package memsrc

// raceEnabled: the race detector instruments this test binary, which slows execution;
// strict latency budgets are enforced when !raceEnabled.
const raceEnabled = true
