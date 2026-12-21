package nodeclient

import (
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/nodeproto"
)

func TestBuildNotifyRPCParamsDeadLetterAndUrgency(t *testing.T) {
	cut := func(s string, n int) string {
		if utf8.RuneCountInString(s) <= n {
			return s
		}
		return string([]rune(s)[:n-1]) + "…"
	}

	params, err := BuildNotifyRPCParams(NotifyRequest{
		Title:     "fallback",
		Body:      "fallback body",
		Silent:    true,
		PushLevel: assistantwire.LevelP2,
		DeadLetter: &nodeproto.DeadLetterNotify{
			Class:    nodeproto.DeadLetterClassOther,
			TodoID:   "todo_1",
			ReportID: "rep_1",
		},
	}, cut, 120, 1000)
	if err != nil {
		t.Fatal(err)
	}
	if params["level"] != "active" || params["silent"] != true || params["push_level"] != assistantwire.LevelP2 {
		t.Fatalf("unexpected P2 params: %+v", params)
	}
	if params["title"] != "fallback" {
		t.Fatalf("quiet P2 must not prepend warning prefix: %q", params["title"])
	}
	dl, ok := params["dead_letter"].(*nodeproto.DeadLetterNotify)
	if !ok || dl.Class != nodeproto.DeadLetterClassOther || dl.TodoID != "todo_1" || dl.ReportID != "rep_1" {
		t.Fatalf("dead_letter not forwarded: %+v", params["dead_letter"])
	}

	// Invalid dead_letter metadata is omitted while error urgency/fallback still forwards.
	params2, err := BuildNotifyRPCParams(NotifyRequest{
		Title:      "fallback 2",
		Body:       "body 2",
		Error:      true,
		PushLevel:  assistantwire.LevelP1,
		DeadLetter: &nodeproto.DeadLetterNotify{Class: "bogus"},
	}, cut, 120, 1000)
	if err != nil {
		t.Fatal(err)
	}
	if _, has := params2["dead_letter"]; has {
		t.Fatalf("invalid dead_letter must be omitted: %+v", params2)
	}
	if params2["level"] != "time-sensitive" || params2["push_level"] != assistantwire.LevelP1 || params2["title"] != "⚠️ fallback 2" {
		t.Fatalf("unexpected escalated P1 params: %+v", params2)
	}

	// Invalid push_level is rejected before reaching the hub.
	if _, err := BuildNotifyRPCParams(NotifyRequest{Title: "bad", PushLevel: "P9"}, cut, 120, 1000); err == nil {
		t.Fatal("expected invalid push_level error")
	}
}
