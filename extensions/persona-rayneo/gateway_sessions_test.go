package main

import "testing"

func TestGatewaySessionsUsesPortalSessionAsTopLevelRecord(t *testing.T) {
	groups := []segment{
		{Source: "官方传送门字段：Session、At、End、Text、Speaker。标题、摘要、章节为本地推导。", Lines: []line{{Key: hashID("a"), Session: "aaaaaaaa", At: 1000, End: 2000, Text: "第一段"}}},
		makeSegment([]line{{Key: hashID("b"), Session: "aaaaaaaa", At: 10 * 60 * 1000, End: 11 * 60 * 1000, Text: "第二段"}}),
		makeSegment([]line{{Key: hashID("c"), Session: "bbbbbbbb", At: 12 * 60 * 1000, End: 13 * 60 * 1000, Text: "另一会话"}}),
	}
	out := gatewaySessions(groups)
	if len(out) != 2 {
		t.Fatalf("got %d top-level sessions, want 2", len(out))
	}
	if len(out[0].Lines) != 2 || out[0].Lines[0].Session != "aaaaaaaa" || out[0].From != 1000 || out[0].To != 11*60*1000 {
		t.Fatalf("first session was not merged: %#v", out[0])
	}
	if out[0].Key == groups[0].Key || out[0].Key == groups[1].Key {
		t.Fatalf("merged session reused an episode key: %q", out[0].Key)
	}
	if out[0].Source != groups[0].Source {
		t.Fatalf("merged session lost source: got %q want %q", out[0].Source, groups[0].Source)
	}
}
