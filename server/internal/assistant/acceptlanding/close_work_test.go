package acceptlanding

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestSessionActiveWork(t *testing.T) {
	now := time.Now().UTC()
	sess := proto.Session{
		Loop: &proto.LoopInfo{Kind: "cron", NextAt: now.Add(time.Minute)},
		Subagents: []proto.Subagent{
			{Running: true},
		},
	}
	items, kinds, wakeAt := SessionActiveWork(sess, time.Time{}, false, now)
	if len(items) != 2 || len(kinds) != 2 || !wakeAt.IsZero() {
		t.Fatalf("got items=%v kinds=%v wakeAt=%v", items, kinds, wakeAt)
	}
	if kinds[0] != assistantwire.TodoStillRunningKindLoop || kinds[1] != assistantwire.TodoStillRunningKindBackground {
		t.Fatalf("unexpected kinds: %v", kinds)
	}
}

func TestShouldConfirmOwnerPass(t *testing.T) {
	askedAt := time.Date(2026, 12, 20, 11, 20, 0, 0, time.UTC)
	askedKey := askedAt.Format(time.RFC3339Nano)

	cases := []struct {
		name      string
		done      bool
		userCheck bool
		accepted0 bool
		stale     bool
		card      string
		askedAt   string
		want      bool
	}{
		{name: "matching card", userCheck: true, accepted0: true, card: "msg_1", want: true},
		{name: "matching briefing asked_at", userCheck: true, accepted0: true, askedAt: askedKey, want: true},
		{name: "matching thread message", userCheck: true, accepted0: true, card: "msg_2", want: true},
		{name: "empty card and asked_at", userCheck: true, accepted0: true, want: true},
		{name: "wrong card", userCheck: true, accepted0: true, card: "msg_other", want: false},
		{name: "wrong asked_at", userCheck: true, accepted0: true, askedAt: "2026-12-20T11:21:00Z", want: false},
		{name: "done task", done: true, userCheck: true, accepted0: true, card: "msg_1", want: false},
		{name: "not user_check", userCheck: false, accepted0: true, card: "msg_1", want: false},
		{name: "already accepted", userCheck: true, accepted0: false, card: "msg_1", want: false},
		{name: "stale ask", userCheck: true, accepted0: true, stale: true, card: "msg_1", want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ShouldConfirmOwnerPass(
				tc.done, tc.userCheck, tc.accepted0, tc.stale,
				askedAt, "msg_1", []string{"msg_1", "msg_2"},
				tc.card, tc.askedAt, time.RFC3339Nano,
			)
			if got != tc.want {
				t.Fatalf("ShouldConfirmOwnerPass = %v, want %v", got, tc.want)
			}
		})
	}
}
