//go:build race

package store

// raceEnabled: the race detector instruments this test binary, which makes code slower and allocate more; time and
// allocation limits are checked by scripts/ci.sh's run of these tests without -race.
const raceEnabled = true
