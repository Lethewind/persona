//go:build !race

package recall

// raceEnabled: the race detector instruments this test binary (see race_on_test.go).
const raceEnabled = false
