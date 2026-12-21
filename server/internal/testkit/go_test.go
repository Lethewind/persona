package testkit

import (
	"sync/atomic"
	"testing"
)

func TestGoJoinsBeforeCleanupReturns(t *testing.T) {
	var finished atomic.Bool
	t.Run("child", func(t *testing.T) {
		gate := make(chan struct{})
		Go(t, func() {
			<-gate
			t.Log("reported safely before test completed")
			finished.Store(true)
		})
		close(gate)
	})
	if !finished.Load() {
		t.Fatal("goroutine started by testkit.Go had not finished when subtest returned")
	}
}
