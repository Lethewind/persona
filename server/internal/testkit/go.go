package testkit

import "testing"

// Go starts fn in a goroutine and joins it during t.Cleanup so the goroutine
// cannot call t.Error, t.Fatal, or t.Log after the test has completed.
func Go(t testing.TB, fn func()) {
	t.Helper()
	done := make(chan struct{})
	t.Cleanup(func() { <-done })
	go func() {
		defer close(done)
		fn()
	}()
}
