package fleetstate

import (
	"maps"
	"reflect"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func testInteraction(id string, at time.Time) proto.Interaction {
	return proto.Interaction{
		ID:        id,
		MachineID: "mac-1",
		SessionID: "sess-1",
		Kind:      proto.IxQuestion,
		ToolName:  "AskUserQuestion",
		CreatedAt: at,
	}
}

func finishWith(expired, claimed, hasLocal bool, by, reason string, answers map[string]string, code string) InteractionFinish {
	return NewInteractionFinish(expired, claimed, hasLocal, by, reason, answers, code)
}

// The same interaction ID can name several admissions. Each occurrence keeps
// its own timestamp and its own completion result; the transition must never
// collapse two occurrences that share an ID.
func TestInteractionSnapshotSameIDDifferentOccurrences(t *testing.T) {
	firstAt := time.Unix(1_700_000_000, 0).UTC()
	secondAt := firstAt.Add(time.Second)

	firstIx := testInteraction("ix-same-id", firstAt)
	firstIx.ToolName = "ask_user" // the expired assistant question becomes a to-do
	secondIx := testInteraction("ix-same-id", secondAt)
	secondIx.ToolName = "ask_user"

	first := NewInteractionSnapshot(firstIx, finishWith(true, false, false, "", "", nil, ""))
	second := NewInteractionSnapshot(secondIx, finishWith(false, false, false, "", "", nil, ""))

	if first.ID() != second.ID() {
		t.Fatalf("occurrences should share the wire id: %q vs %q", first.ID(), second.ID())
	}
	if !first.CreatedAt().Equal(firstAt) || !second.CreatedAt().Equal(secondAt) {
		t.Fatalf("occurrence timestamps not frozen separately: first=%v second=%v", first.CreatedAt(), second.CreatedAt())
	}

	firstDone := first.Complete()
	secondDone := second.Complete()
	if !firstDone.Resolved().CreatedAt.Equal(firstAt) || !secondDone.Resolved().CreatedAt.Equal(secondAt) {
		t.Fatalf("resolved events carry the wrong occurrence: first=%v second=%v", firstDone.Resolved().CreatedAt, secondDone.Resolved().CreatedAt)
	}
	// The older occurrence expired unanswered; the newer one is still open.
	if firstDone.Dismiss() == nil || firstDone.Dismiss().Reason != proto.DismissedExpired {
		t.Fatalf("older expired occurrence = %+v, want expired dismiss", firstDone.Dismiss())
	}
	if secondDone.Dismiss() != nil {
		t.Fatalf("newer open occurrence got a dismiss: %+v", secondDone.Dismiss())
	}
}

// Completion is a pure projection: repeating it on the same snapshot returns
// equal results and never mutates the snapshot.
func TestInteractionSnapshotCompletionIdempotent(t *testing.T) {
	ix := testInteraction("ix-idem", time.Unix(1_700_000_001, 0).UTC())
	answers := map[string]string{"answer": "yes"}
	snap := NewInteractionSnapshot(ix, finishWith(false, true, false, "owner", "allow", answers, proto.AnswerQueued))

	first := snap.Complete()
	second := snap.Complete()
	if !reflect.DeepEqual(first, second) {
		t.Fatalf("repeated completion differs:\nfirst=%+v\nsecond=%+v", first, second)
	}
	if first.Resolved().AnswerDelivery != proto.CodexAnswerGone {
		t.Fatalf("queued delivery finishing = %q, want %q", first.Resolved().AnswerDelivery, proto.CodexAnswerGone)
	}
	if first.Resolved().AnsweredBy != "owner" || first.Resolved().Reason != "allow" {
		t.Fatalf("answer provenance not projected: %+v", first.Resolved())
	}
	if got := first.Resolved().Answers["answer"]; got != "yes" {
		t.Fatalf("answers = %q, want yes", got)
	}
}

// The snapshot owns a copy of the answer map: later mutation of the source map
// and of a returned event cannot change the frozen snapshot or a later result.
func TestInteractionSnapshotAnswersAreIsolated(t *testing.T) {
	source := map[string]string{"k": "v"}
	snap := NewInteractionSnapshot(testInteraction("ix-iso", time.Unix(1_700_000_005, 0).UTC()),
		finishWith(false, true, false, "owner", "", source, ""))

	source["k"] = "mutated-source"
	source["added"] = "source-only"

	got := snap.Complete()
	if got.Resolved().Answers["k"] != "v" {
		t.Fatalf("source mutation leaked into snapshot: %+v", got.Resolved().Answers)
	}
	if _, ok := got.Resolved().Answers["added"]; ok {
		t.Fatalf("source-added key leaked into snapshot: %+v", got.Resolved().Answers)
	}

	// Mutating the event the caller received must not reach the snapshot.
	got.Resolved().Answers["k"] = "mutated-event"
	again := snap.Complete()
	if again.Resolved().Answers["k"] != "v" {
		t.Fatalf("event mutation reached the snapshot: %+v", again.Resolved().Answers)
	}
	if !maps.Equal(snap.answers, map[string]string{"k": "v"}) {
		t.Fatalf("snapshot internal answers aliased/mutated: %+v", snap.answers)
	}
}

func TestInteractionSnapshotExpiredAskUserDismiss(t *testing.T) {
	at := time.Unix(1_700_000_002, 0).UTC()

	t.Run("expired ask_user becomes an expired dismiss", func(t *testing.T) {
		ix := testInteraction("ix-ask", at)
		ix.ToolName = "ask_user"
		got := NewInteractionSnapshot(ix, finishWith(true, false, false, "", "", nil, "")).Complete()
		if got.Dismiss() == nil || !got.Dismiss().Dismiss || got.Dismiss().Reason != proto.DismissedExpired {
			t.Fatalf("Dismiss = %+v, want expired dismiss", got.Dismiss())
		}
	})

	t.Run("expired non-ask_user is not dismissed here", func(t *testing.T) {
		ix := testInteraction("ix-perm", at)
		ix.Kind = proto.IxPermission
		ix.ToolName = "Bash"
		got := NewInteractionSnapshot(ix, finishWith(true, false, false, "", "", nil, "")).Complete()
		if got.Dismiss() != nil {
			t.Fatalf("permission expiry produced a dismiss: %+v", got.Dismiss())
		}
	})

	t.Run("answered ask_user is not expired-dismissed", func(t *testing.T) {
		ix := testInteraction("ix-ask-answered", at)
		ix.ToolName = "ask_user"
		got := NewInteractionSnapshot(ix, finishWith(false, false, false, "owner", "", nil, "")).Complete()
		if got.Dismiss() != nil {
			t.Fatalf("answered ask_user produced an expiry dismiss: %+v", got.Dismiss())
		}
	})
}

func TestInteractionSnapshotResyncScreen(t *testing.T) {
	at := time.Unix(1_700_000_003, 0).UTC()
	cases := []struct {
		name       string
		kind       string
		tool       string
		expired    bool
		hasLocal   bool
		noHandBack bool
		want       bool
	}{
		{"expired permission, no local, hands back", proto.IxPermission, "Bash", true, false, false, true},
		{"expired AskUserQuestion, no local, hands back", proto.IxQuestion, "AskUserQuestion", true, false, false, true},
		{"expired permission but a local resolver", proto.IxPermission, "Bash", true, true, false, false},
		{"expired permission but no handback", proto.IxPermission, "Bash", true, false, true, false},
		{"unexpired permission", proto.IxPermission, "Bash", false, false, false, false},
		{"expired ordinary question tool", proto.IxQuestion, "ask_user", true, false, false, false},
		{"expired screen kind", "screen", "screen", true, false, false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ix := testInteraction("ix-resync", at)
			ix.Kind = tc.kind
			ix.ToolName = tc.tool
			ix.NoHandBack = tc.noHandBack
			got := NewInteractionSnapshot(ix, finishWith(tc.expired, false, tc.hasLocal, "", "", nil, "")).Complete()
			if got.ResyncScreen() != tc.want {
				t.Fatalf("ResyncScreen = %v, want %v", got.ResyncScreen(), tc.want)
			}
		})
	}
}

// A queued delivery code is corrected to codex_answer_gone only for the queued
// phase; other legacy wire codes pass through unchanged.
func TestInteractionSnapshotDeliveryCodeProjection(t *testing.T) {
	at := time.Unix(1_700_000_004, 0).UTC()
	cases := []struct {
		code string
		want string
	}{
		{proto.AnswerQueued, proto.CodexAnswerGone},
		{proto.CodexAnswerGone, proto.CodexAnswerGone},
		{proto.AnswerUnconfirmed, proto.AnswerUnconfirmed},
		{"input_draft", "input_draft"},
		{"", ""},
	}
	for _, tc := range cases {
		got := NewInteractionSnapshot(testInteraction("ix-deliv", at), finishWith(false, false, false, "", "", nil, tc.code)).Complete()
		if got.Resolved().AnswerDelivery != tc.want {
			t.Fatalf("code %q -> %q, want %q", tc.code, got.Resolved().AnswerDelivery, tc.want)
		}
	}
}
