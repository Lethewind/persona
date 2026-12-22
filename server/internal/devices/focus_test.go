package devices

import "testing"

func TestFocusLeaseAndControlLane(t *testing.T) {
	if !isSessionWriteMethod("session.focus") || methodLanes["session.focus"] != sessionLaneControl {
		t.Fatal("outbox control must respect the current session owner")
	}
}
