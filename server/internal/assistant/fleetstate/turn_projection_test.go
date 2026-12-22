package fleetstate

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// Moved with AwaitsReply from the assistant root package (agents_reply_test.go).
func TestAwaitsReply(t *testing.T) {
	asking := proto.Session{SessionID: "s1", Status: proto.StatusDone, State: proto.StateIdle, Asks: "要推到 beta 吗？"}
	for _, c := range []struct {
		name string
		edit func(*proto.Session)
		want bool
	}{
		{"seen question", func(*proto.Session) {}, true},
		{"unread question", func(s *proto.Session) { s.State = proto.StateUnread }, true},
		{"no question", func(s *proto.Session) { s.Asks = "" }, false},
		{"working", func(s *proto.Session) { s.State = proto.StateWorking }, false},
		{"needs you (a card)", func(s *proto.Session) { s.State, s.PendingInteractions = proto.StateNeedsYou, 1 }, false},
		{"model error", func(s *proto.Session) { s.TurnError = "API Error: 529" }, false},
		{"loop", func(s *proto.Session) { s.Loop = &proto.LoopInfo{} }, false},
		{"background", func(s *proto.Session) { s.Background = []proto.BackgroundTask{{ID: "b1"}} }, false},
		{"assistant", func(s *proto.Session) { s.Assistant = true }, false},
		{"triage done", func(s *proto.Session) { s.Work = &proto.WorkState{Phase: proto.WorkDone} }, false},
		{"triage waits on the user, no words", func(s *proto.Session) {
			s.Asks, s.Work = "", &proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitUser, Line: "等你选方案"}
		}, true},
		{"put off on its card", func(s *proto.Session) {
			s.Work = &proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitUser, Line: "你说先不管", Deferred: true}
		}, false},
		{"triage waits on CI", func(s *proto.Session) {
			s.Work = &proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitExternal}
		}, false},
	} {
		s := asking
		c.edit(&s)
		if got := AwaitsReply(s); got != c.want {
			t.Errorf("%s: AwaitsReply = %v, want %v", c.name, got, c.want)
		}
	}
}

// Moved with TurnError from fleet_states_test.go.
func TestTurnErrorFromNode(t *testing.T) {
	codex := proto.Session{State: proto.StateUnread, LastText: "我先跑一下测试", TurnError: "unexpected status 503 Service Unavailable",
		TurnErrorKind: proto.TurnErrorTransient}
	if got, kind := TurnError(codex); got != codex.TurnError || kind != proto.TurnErrorTransient {
		t.Errorf("stopped: %q, %q", got, kind)
	}
	codex.State = proto.StateIdle
	if got, _ := TurnError(codex); got != codex.TurnError {
		t.Errorf("seen: %q", got)
	}
	codex.State = proto.StateWorking // it took the "Continue" up: the old error is gone
	if got, kind := TurnError(codex); got != "" || kind != "" {
		t.Errorf("working: %q, %q", got, kind)
	}
	// Without the node's word, Claude Code's answer still says it.
	claude := proto.Session{State: proto.StateUnread, LastText: "API Error: 529 Overloaded"}
	if got, kind := TurnError(claude); got != claude.LastText || kind != "" {
		t.Errorf("claude: %q, %q", got, kind)
	}
	// StateUnknown preserves an explicit runtime TurnError (e.g. an agy crash) without
	// inferring one from LastText alone.
	unknownErr := proto.Session{State: proto.StateUnknown, TurnError: "runtime crashed: exit status 1", TurnErrorKind: proto.TurnErrorTransient}
	if got, kind := TurnError(unknownErr); got != unknownErr.TurnError || kind != proto.TurnErrorTransient {
		t.Errorf("unknown with runtime TurnError: got (%q, %q), want (%q, %q)", got, kind, unknownErr.TurnError, proto.TurnErrorTransient)
	}
	unknownNoErr := proto.Session{State: proto.StateUnknown, LastText: "API Error: 529 Overloaded"}
	if got, kind := TurnError(unknownNoErr); got != "" || kind != "" {
		t.Errorf("unknown without explicit TurnError: got (%q, %q), want empty", got, kind)
	}
	needsYouErr := proto.Session{State: proto.StateNeedsYou, TurnError: "runtime crashed"}
	if got, kind := TurnError(needsYouErr); got != "" || kind != "" {
		t.Errorf("needs_you with TurnError: got (%q, %q), want empty", got, kind)
	}
}

func TestTurnError(t *testing.T) {
	for _, tc := range []struct {
		state, text string
		cut         bool
	}{
		{proto.StateUnread, "API Error: Connection lost mid-response.", true},
		{proto.StateIdle, "  API Error: 529 Overloaded", true},
		{proto.StateUnread, "There's an issue with the selected model (x). It may not exist.", true},
		{proto.StateUnread, "修好了 API Error: Connection lost 时的崩溃", false},
		{proto.StateUnread, "修好了", false},
		{proto.StateWorking, "API Error: Connection lost mid-response.", false},
		{proto.StateNeedsYou, "API Error: Connection lost mid-response.", false},
	} {
		got, kind := TurnError(proto.Session{State: tc.state, LastText: tc.text})
		if (got != "") != tc.cut || kind != "" {
			t.Errorf("TurnError(%s, %q) = %q, %q", tc.state, tc.text, got, kind)
		}
	}
}
