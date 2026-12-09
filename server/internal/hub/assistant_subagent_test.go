package hub

import (
	"encoding/json"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessionlist"
)

func TestHubAssistantSubagentExclusionAndAgentsListIsolation(t *testing.T) {
	dir := "/home/me/.persona/assistant"
	meetingDir := "/home/me/.persona/guest-meeting/550e8400-e29b-41d4-a716-446655440000"

	// 1. isAssistantOf rejects new- and old-companion built-in subagents while preserving legitimate assistant chats.
	parent := proto.Session{SessionID: "agy2-parent", Cwd: dir, StartedByPersona: true, Status: proto.StatusIdle}
	aside := proto.Session{SessionID: "aside-1", Cwd: dir, StartedByPersona: true, Origin: "aside", Status: proto.StatusIdle}
	aside.SetParentAgentID("agy2-parent")
	meeting := proto.Session{SessionID: "meeting-1", Cwd: meetingDir, Origin: "meeting", Status: proto.StatusIdle}

	newSub := proto.Session{SessionID: "agy2-sub-new", Cwd: dir, SourceKind: proto.SourceRuntime, IsSubagent: true, ParentSessionID: "agy2-parent"}
	newSub.SetAgentIntroduced(true)
	oldSub := proto.Session{SessionID: "agy2-sub-old", Cwd: dir, SourceKind: proto.SourceRuntime}
	oldSub.SetAgentIntroduced(true)
	blockedSub := proto.Session{SessionID: "agy2-sub-blocked", Cwd: dir, SourceKind: proto.SourceRuntime}
	blockedSub.SetAskingParentSessionID("agy2-parent")

	for _, s := range []proto.Session{parent, aside, meeting} {
		if !isAssistantOf(s, dir, "") {
			t.Errorf("isAssistantOf(%s) = false, want true", s.SessionID)
		}
	}
	for _, s := range []proto.Session{newSub, oldSub, blockedSub} {
		if isAssistantOf(s, dir, "") {
			t.Errorf("isAssistantOf(%s) = true, want false", s.SessionID)
		}
	}

	// 2. In the hub's runtime session index (GET /api/v1/sessions), both folded new-companion and
	//    orphan old-companion assistant subagents must NOT leak into top-level Agents lists or counts,
	//    while a normal non-assistant coding Agent with agent_introduced=true keeps #19545 behavior.
	h := newTestHub(t)
	mac := newMachine(h, MachineConfig{ID: "mac"})
	h.machines, h.byID["mac"] = []*Machine{mac}, mac
	at := func(n int) time.Time { return time.Unix(int64(5000+n), 0) }

	asstParent := proto.Session{
		MachineID: "mac", SessionID: "agy2-parent", Title: "Guide", Cwd: dir,
		Assistant: true, StartedByPersona: true, SourceKind: proto.SourceRuntime,
		State: proto.StateIdle, UpdatedAt: at(1),
	}
	asstParent.SetFold("", "", "", &proto.SessionChildren{Total: 1})

	foldedImgSub := proto.Session{
		MachineID: "mac", SessionID: "agy2-sub-new", Title: "assistant", Cwd: dir,
		Assistant: false, IsSubagent: true, ParentSessionID: "agy2-parent",
		SourceKind: proto.SourceRuntime, State: proto.StateUnread, UpdatedAt: at(2),
	}
	foldedImgSub.SetAgentIntroduced(true)
	foldedImgSub.SetFold("agy2-parent", "", "", nil)

	orphanOldSub := proto.Session{
		MachineID: "mac", SessionID: "agy2-sub-old", Title: "assistant", Cwd: dir,
		Assistant: false, IsSubagent: true, SourceKind: proto.SourceRuntime,
		State: proto.StateUnread, UpdatedAt: at(3),
	}
	orphanOldSub.SetAgentIntroduced(true)

	codingIntro := proto.Session{
		MachineID: "mac", SessionID: "agy2-coding-intro", Title: "Coding worker", Cwd: "/code/app",
		Assistant: false, IsSubagent: false, SourceKind: proto.SourceRuntime,
		State: proto.StateUnread, UpdatedAt: at(4),
	}
	codingIntro.SetAgentIntroduced(true)

	codingUser := proto.Session{
		MachineID: "mac", SessionID: "agy2-coding-user", Title: "User coding", Cwd: "/code/app",
		Assistant: false, IsSubagent: false, SourceKind: proto.SourceRuntime,
		State: proto.StateUnread, UpdatedAt: at(5),
	}

	mac.sessions = []proto.Session{asstParent, foldedImgSub, orphanOldSub, codingIntro, codingUser}

	for _, query := range []string{
		"summary=1&limit=50&roots=1&agents_only=1&cross_machine_hierarchy=1",
		"summary=1&limit=50&roots=1&agents_only=1",
	} {
		page := runtimePage(t, h, query)
		want := []string{"mac/agy2-coding-user", "mac/agy2-coding-intro"}
		if got := pageIDs(page); !slices.Equal(got, want) || page.Total != 2 {
			t.Fatalf("%s: got %v (total %d), want %v", query, got, page.Total, want)
		}
	}

	// #19545 filter: agent_introduced=0 leaves only codingUser; counts.agent_introduced_unread counts only codingIntro (1).
	filtered := runtimePage(t, h, "summary=1&limit=50&roots=1&agents_only=1&agent_introduced=0")
	if got := pageIDs(filtered); !slices.Equal(got, []string{"mac/agy2-coding-user"}) {
		t.Fatalf("agent_introduced=0: got %v, want [mac/agy2-coding-user]", got)
	}
	cw := httptest.NewRecorder()
	h.listSessions(cw, httptest.NewRequest("GET", "/api/v1/sessions?counts=1&roots=1&agents_only=1&cross_machine_hierarchy=1", nil))
	if cw.Code != 200 {
		t.Fatalf("counts: %d %s", cw.Code, cw.Body.String())
	}
	var counts sessionlist.Counts
	if err := json.Unmarshal(cw.Body.Bytes(), &counts); err != nil {
		t.Fatal(err)
	}
	if counts.Total != 2 || counts.State["unread"] != 2 || counts.AgentIntroducedUnread != 1 {
		t.Fatalf("counts = %+v, want total=2 unread=2 agent_introduced_unread=1", counts)
	}

	// Folded subagent remains inspectable under its parent assistant conversation.
	under := runtimePage(t, h, "summary=1&machine_id=mac&parent_session_id=agy2-parent&cross_machine_hierarchy=1")
	if got := pageIDs(under); !slices.Equal(got, []string{"mac/agy2-sub-new"}) {
		t.Fatalf("under parent: got %v, want [mac/agy2-sub-new]", got)
	}
}
