package devices

import "testing"

func TestPrivateOutboxRoute(t *testing.T) {
	// The guarded archive must keep its lifecycle lane when adding focus controls.
	if !isSessionWriteMethod("session.archive_guarded") || methodLanes["session.archive_guarded"] != sessionLaneLifecycle {
		t.Fatal("guarded archive must retain its lifecycle lane and write lease")
	}
	if methodLanes["session.focus"] == methodLanes["session.archive_guarded"] {
		t.Fatal("outbox control must not use the lifecycle lane")
	}
}
