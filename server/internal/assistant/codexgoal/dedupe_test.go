package codexgoal

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestDedupeBookSuppressesSameGenerationAndRetriesNew(t *testing.T) {
	ref := assistantwire.SessionRef{MachineID: "box", SessionID: "thread-1"}
	b := &DedupeBook{}
	if !b.ShouldSend(ref, true, "wait:1", false) {
		t.Fatal("first park must send")
	}
	b.Record(ref, "wait:1", true, false)
	if b.ShouldSend(ref, true, "wait:1", false) {
		t.Fatal("same generation/direction must not send twice")
	}
	if !b.ShouldSend(ref, true, "wait:2", false) {
		t.Fatal("a new wait generation must send")
	}
}

func TestDedupeBookFailedGenerationIsNotRetriedEvenOnReconnect(t *testing.T) {
	ref := assistantwire.SessionRef{MachineID: "box", SessionID: "thread-1"}
	b := &DedupeBook{}
	b.Record(ref, "wait:1", true, true)
	if b.ShouldSend(ref, true, "wait:1", true) {
		t.Fatal("a failed generation must not be retried by a reconnect")
	}
	if !b.ShouldSend(ref, true, "wait:2", true) {
		t.Fatal("a new generation is a new attempt even after failure")
	}
}

func TestDedupeBookSucceededResumeRecordsNonWaiting(t *testing.T) {
	ref := assistantwire.SessionRef{MachineID: "box", SessionID: "thread-1"}
	b := &DedupeBook{}
	b.MarkSucceeded(ref, "wake:wait:1")
	if b.ShouldSend(ref, false, "wake:wait:1", false) {
		t.Fatal("the recorded resume comparison must not resend the same direction")
	}
}

func TestDedupeBookFirstSendRecordsPendingBeforeRecord(t *testing.T) {
	ref := assistantwire.SessionRef{MachineID: "box", SessionID: "thread-1"}
	b := &DedupeBook{}
	if !b.ShouldSend(ref, true, "wait:1", false) {
		t.Fatal("first park must send")
	}
	if b.ShouldSend(ref, true, "wait:1", false) {
		t.Fatal("concurrent first-generation send before Record must be deduplicated")
	}
	if !b.ShouldSend(ref, true, "wait:2", false) {
		t.Fatal("a newer generation must send while earlier one is pending")
	}
	if b.ShouldSend(ref, true, "wait:2", false) {
		t.Fatal("duplicate of newly pending generation must be deduplicated")
	}
}

func TestDedupeBookReconnectRecordsNewGenerationPending(t *testing.T) {
	ref := assistantwire.SessionRef{MachineID: "box", SessionID: "thread-1"}
	b := &DedupeBook{}
	b.Record(ref, "wait:1", true, false)
	if !b.ShouldSend(ref, true, "wait:2", true) {
		t.Fatal("reconnect for a new generation must send")
	}
	if b.ShouldSend(ref, true, "wait:2", false) {
		t.Fatal("concurrent non-reconnect send for the in-flight reconnect generation must be deduplicated")
	}
}
