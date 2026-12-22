//go:build race

package main

// raceEnabled: the race detector instruments this test binary, which makes code slower and allocate more; the tests
// that skip under it are run by scripts/ci.sh's limits step without -race.
const raceEnabled = true
