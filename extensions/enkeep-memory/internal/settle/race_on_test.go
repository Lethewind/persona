//go:build race

package settle

// raceEnabled: the race detector instruments this test binary, which inflates
// allocation counts; strict allocation budgets are enforced without -race in
// scripts/ci.sh's limits step.
const raceEnabled = true
