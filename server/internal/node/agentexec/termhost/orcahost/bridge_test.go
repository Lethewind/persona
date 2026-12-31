package orcahost

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost/orcaisotest"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost/orcawire"
	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/orcart/orcarttest"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

const orcaStartHubID = "0d000000-0000-4000-8000-00000000c0de"

type startLocal struct{ BridgeLocal }

func (startLocal) BotQuestions() []orcawire.BotQuestion    { return nil }
func (startLocal) KeepBotQuestions([]orcawire.BotQuestion) {}
func (startLocal) StartID(id string) string                { return id }
func (startLocal) BotsChanged(map[string]proto.BotRef)     {}
func (startLocal) StartPrefix() string                     { return "persona-" }
func (startLocal) Images([]proto.Image) ([]string, error)  { return nil, nil }
func (startLocal) NoteChat(e orcawire.BookEntry, _ time.Time) orcawire.BookEntry {
	e.Persona = orcaStartHubID
	return e
}

// On an Orca whose agent.launch has no chat surface, a start goes through agentSession.create, its envelope naming no
// fence and its first message in the chat's body.
func TestOrcaBridgeStartCreatesOnAnOlderOrca(t *testing.T) {
	fake := orcaisotest.NewChats(t).Fake
	fake.SetStatus(map[string]any{"capabilities": orcaisotest.ControlsCaps})
	fake.Handle("agentSession.create", func(map[string]any) any { return map[string]any{"ok": true, "value": map[string]any{}} })
	bridge := NewBridge(&Runtime{MetaPath: fake.MetaPath}, nil, startLocal{}, t.Logf)
	params, _ := json.Marshal(map[string]any{"cwd": "/w/app", "prompt": "Fix the flaky test", "launcher": "orca-claude",
		"session_id": orcaStartHubID, "client_msg_id": "m-1"})
	res, err := bridge.start(t.Context(), params)
	if err != nil {
		t.Fatal(err)
	}
	if reply, ok := res.(startSessionReply); !ok || reply.Session.SessionID != orcaStartHubID || !reply.Session.StartedByPersona {
		t.Fatalf("started %v", res)
	}
	creates := fake.Params("agentSession.create")
	if len(creates) != 1 {
		t.Fatalf("creates %v (launches %v)", creates, fake.Params("agent.launch"))
	}
	first, _ := creates[0]["firstMessage"].(map[string]any)
	if creates[0]["agent"] != "claude" || creates[0]["worktree"] != "id:repo::/w/app" || first["clientMessageId"] != "m-1" {
		t.Fatalf("create %v", creates[0])
	}
	if bad := fake.Invalid(); len(bad) > 0 {
		t.Fatalf("Orca's schema refused %v", bad)
	}
}

// #3828: a row blocked by a subagent waiting on the user is blocked, though its main agent works on (it waits for the
// subagent) or has settled: the pane needs the user. A row working only because of its background subagents is not.
func TestOrcaChatSubagentWaitingNeedsYou(t *testing.T) {
	for _, c := range []struct{ row, main, want string }{
		{"blocked", "working", proto.StatusBlocked},
		{"waiting", "done", proto.StatusBlocked},
		{"working", "done", proto.StatusDone},
		{"blocked", "", proto.StatusBlocked},
	} {
		row := orcart.AgentRow{AgentType: "claude", State: c.row}
		if c.main != "" {
			row.MainAgent = &struct {
				State string `json:"state"`
			}{State: c.main}
		}
		if got := orcaChatStatus(row); got != c.want {
			t.Errorf("chat: row %s, main %s: %s, want %s", c.row, c.main, got, c.want)
		}
	}
}

// A new completion can reach Orca before the bridge's next poll, even while a receipt reads the journal.
func TestOrcaBridgeReadOvertakenDuringJournalRead(t *testing.T) {
	fake := orcaisotest.NewChats(t).Fake
	fake.SetStatus(map[string]any{"capabilities": []string{orcart.CapActivityMarks, orcart.CapAttentionAck}})
	client := &orcart.Client{MetaPath: fake.MetaPath}
	b := NewBridge(client, nil, startLocal{}, t.Logf)
	_, snapshot, _, err := client.Worktrees(t.Context(), "")
	if err != nil {
		t.Fatal(err)
	}
	b.readSnapshot = snapshot
	key := "structured-agent-session-" + orcaisotest.ChatID + ":aa"
	b.readTargets = map[string]readTarget{orcaisotest.ChatID: {turn: "first", host: client.RuntimeID(), pane: key, at: 100}}
	fake.Handle("agentSession.history", func(map[string]any) any {
		fake.SetWorktrees(map[string]any{"worktreeId": "app", "agents": []any{map[string]any{
			"paneKey": key, "state": "done", "stateStartedAt": 200}}})
		return map[string]any{"ok": true, "page": map[string]any{"epoch": "ep", "items": []any{}}}
	})
	if err := b.seen(t.Context(), orcaisotest.ChatID, "first"); err != nil {
		t.Fatal(err)
	}
	if len(fake.Params("agentSession.history")) != 1 || len(fake.Params("agentActivity.setRead")) != 0 || len(fake.Params("agentSession.acknowledgeAttention")) != 0 {
		t.Fatal("a delayed receipt reached the next result")
	}
}

func TestOrcaBridgeWriteErrors(t *testing.T) {
	for _, tc := range []struct {
		err          error
		code, reason string
	}{
		{orcart.ErrNotRunning, "runtime_away", "orca_away"},
		{&orcart.Error{Code: "agent_session_busy", Message: "busy"}, "refused", "orca_refused"},
		{&orcart.Error{Code: "agent_session_operation_unknown"}, "unknown", "orca_unknown"},
	} {
		re, ok := orcaWriteErr(tc.err).(*rpc.Error)
		if !ok || re.Code != tc.code || !strings.Contains(string(re.Data), `"reason":"`+tc.reason+`"`) {
			t.Errorf("%v: %#v", tc.err, orcaWriteErr(tc.err))
		}
	}
}

func TestOrcaBridgeWriteReplay(t *testing.T) {
	// Sent again after all (a node that restarted, its log of sends gone): the same operation, which Orca replays.
	bridge := NewBridge(nil, nil, nil, t.Logf)
	if a1, a2 := bridge.write(orcaisotest.ChatID, "k"), bridge.write(orcaisotest.ChatID, "k"); a1.OperationID != a2.OperationID {
		t.Errorf("operation ids %s / %s", a1.OperationID, a2.OperationID)
	}
	if bridge.write(orcaisotest.ChatID, "").OperationID == bridge.write(orcaisotest.ChatID, "").OperationID {
		t.Error("unkeyed writes share an operation id")
	}
}

func TestOrcaBridgeUnsupportedModes(t *testing.T) {
	for _, takes := range []bool{true, false} {
		row := &orcawire.SessionRow{}
		orcaControls(row, "pi", &orcart.Options{InteractionMode: ""}, nil, takes)
		if row.Capabilities.PermissionModes != nil {
			t.Fatalf("pi (takes=%v) offered %v", takes, row.Capabilities.PermissionModes)
		}
	}
}

func TestOrcaBridgeMissingLaunchSupport(t *testing.T) {
	if ls := orcaLaunchers([]string{"claude"}, nil, nil, 200); ls != nil {
		t.Fatalf("launchers of an Orca not running: %v", ls)
	}
	for _, code := range []string{"agent_launch_unsupported", "method_not_found"} {
		re, ok := orcaStartErr(&orcart.Error{Code: code}, "claude").(*rpc.Error)
		if !ok || !strings.Contains(string(re.Data), `"reason":"orca_start_unsupported"`) {
			t.Errorf("%s: %#v", code, orcaStartErr(&orcart.Error{Code: code}, "claude"))
		}
	}
}

type readLocal struct{ startLocal }

func (readLocal) LauncherModelLimit() int        { return 20 }
func (readLocal) PublishChats(map[string]string) {}
func (readLocal) AppendClosed(rows []*orcawire.SessionRow, _ map[string]bool, _ map[string]string, _ map[string]bool, _ time.Time) []*orcawire.SessionRow {
	return rows
}

// An Orca chat can be read, then marked unread again without another turn or worktree snapshot.
func TestOrcaBridgeActivityReadBothWays(t *testing.T) {
	o := orcaisotest.NewChats(t)
	o.Fake.SetStatus(map[string]any{"capabilities": []string{orcart.CapActivityMarks, orcart.CapAttentionAck}})
	const key = "structured-agent-session-" + orcaisotest.ChatID + ":leaf"
	const end = int64(1793850000000)
	list := func(state string, stamp int64) {
		o.Fake.SetWorktrees(orcarttest.Params{"worktreeId": "repo::/w/app", "path": "/w/app", "hostId": "local",
			"agents": []any{orcarttest.Params{"paneKey": key, "agentType": "claude", "state": state,
				"stateStartedAt": stamp, "updatedAt": stamp + 100, "activity": orcarttest.Params{"listed": false}}}})
	}
	marks := func(revision int, read, unread any) {
		o.Fake.Handle("agentActivity.marks", func(map[string]any) any {
			return orcarttest.Params{"epoch": "test", "revision": revision, "reset": true, "marks": orcarttest.Params{
				"acknowledgedAgentsByPaneKey":  orcarttest.Params{key: read},
				"manuallyUnreadTurnsByPaneKey": orcarttest.Params{key: unread},
				"activityClearedAtByPaneKey":   orcarttest.Params{key: end + 200},
			}}
		})
	}
	list("done", end)
	marks(1, end, nil)
	b := NewBridge(&orcart.Client{MetaPath: o.Fake.MetaPath}, nil, readLocal{}, t.Logf)
	b.peer = rpc.New("test", io.Discard)
	b.bots.at, b.botsPoll = time.Now(), time.Hour
	poll := func(want string) proto.Session {
		t.Helper()
		b.refresh(t.Context())
		var rows []proto.Session
		if err := json.Unmarshal([]byte(b.pushed), &rows); err != nil || len(rows) != 1 || rows[0].Status != want {
			t.Fatalf("want %s, got %s, %v", want, b.pushed, err)
		}
		rows[0].SourceKind = proto.SourceRuntime
		return rows[0]
	}
	poll(proto.StatusIdle)
	marks(2, nil, nil)
	before := poll(proto.StatusDone) // cleared alone stays unread
	marks(3, nil, end)
	manual := poll(proto.StatusDone)
	if !manual.RuntimeMarkedUnread() {
		t.Fatal("missing manual unread")
	}
	if manual.RuntimeReadTurn() == before.RuntimeReadTurn() || !manual.UpdatedAt.Equal(before.UpdatedAt) || manual.Rev != before.Rev {
		t.Fatal("changing a reminder must change the receipt target alone")
	}
	o.Fake.Handle("agentSession.acknowledgeAttention", func(map[string]any) any { return orcarttest.Params{"acknowledged": true} })
	o.Fake.Handle("agentActivity.setRead", func(map[string]any) any {
		marks(4, end, nil)
		return orcarttest.Params{"applied": true}
	})
	see := func(s proto.Session) {
		t.Helper()
		receipt, err := json.Marshal(proto.NewRuntimeSeen(s.SessionID, s.RuntimeReadTurn()))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := b.request(t.Context(), "session.seen", receipt); err != nil {
			t.Fatal(err)
		}
	}
	see(before)
	if len(o.Fake.Params("agentActivity.setRead")) != 0 {
		t.Fatal("an old receipt cleared a manual reminder")
	}
	see(manual)
	poll(proto.StatusIdle)
	writes := o.Fake.Params("agentActivity.setRead")
	if len(writes) != 1 || writes[0]["read"] != true || writes[0]["upToTimestamp"] != float64(end) ||
		fmt.Sprint(writes[0]["paneKeys"]) != "["+key+"]" || len(o.Fake.Params("agentSession.acknowledgeAttention")) != 1 {
		t.Fatalf("expected one pane, bounded to its completion, plus notification ack: %v", writes)
	}
	list("done", end+1000)
	if next := poll(proto.StatusDone); !next.RuntimeReadAt().Equal(time.UnixMilli(end)) || !manual.RuntimeReadAt().Equal(time.UnixMilli(end)) {
		t.Fatalf("a turn not read says how far the chat was: %v, and with a reminder %v; want the reply before it", next.RuntimeReadAt(), manual.RuntimeReadAt())
	}
	see(manual)
	if len(o.Fake.Params("agentActivity.setRead")) != 1 {
		t.Fatal("previous read covered a later reply")
	}
	marks(5, end+5000, nil)
	list("working", end+2000)
	poll(proto.StatusWorking)
	list("waiting", end+3000)
	poll(proto.StatusBlocked)
	if bad := o.Fake.Invalid(); len(bad) > 0 {
		t.Fatal(bad)
	}
}
