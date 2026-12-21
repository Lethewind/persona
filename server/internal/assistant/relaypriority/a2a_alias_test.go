package relaypriority

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestA2AAliasTarget(t *testing.T) {
	rows := []proto.Session{
		{SessionID: "current-a", Hierarchy: &proto.SessionHierarchy{Aliases: []string{"old-a"}}},
		{SessionID: "current-b", Hierarchy: &proto.SessionHierarchy{Aliases: []string{"old-b"}}},
	}
	list := func() []proto.Session { return rows }
	if got := A2AAliasTarget("current-a", true, func() []proto.Session { t.Fatal("rows copied for a direct hit"); return nil }); got != "current-a" {
		t.Fatalf("direct target = %q", got)
	}
	if got := A2AAliasTarget("old-a", false, list); got != "current-a" {
		t.Fatalf("old-a resolved to %q, want current-a", got)
	}
	if got := A2AAliasTarget("missing", false, list); got != "missing" {
		t.Fatalf("missing id resolved to %q, want original reference", got)
	}
	rows = append(rows, proto.Session{SessionID: "current-c", Hierarchy: &proto.SessionHierarchy{Aliases: []string{"old-a"}}})
	if got := A2AAliasTarget("old-a", false, list); got != "old-a" {
		t.Fatalf("ambiguous alias resolved to %q, want original reference", got)
	}
}
