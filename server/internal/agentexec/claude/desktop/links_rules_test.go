package desktop

import "testing"

func TestLoopsBack(t *testing.T) {
	parents := map[string]string{"a": "b", "b": "a", "c": "a", "d": "e"}
	for id, want := range map[string]bool{"a": true, "b": true, "c": false, "d": false, "x": false} {
		if got := LoopsBack(id, parents); got != want {
			t.Errorf("loopsBack(%s) = %v, want %v", id, got, want)
		}
	}
}
