//go:build !assistant_shard || assistant_fleet

package assistant

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/archiveread"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func archiveTool(t *testing.T, ft *fleetTest, name string, args map[string]any) (string, error) {
	t.Helper()
	return runJSON(t, ft.s, "conv1", name, args)
}

func blockedDiscoveredCodex(row *proto.Session) {
	row.Agent, row.SessionID, row.PaneID = "codex", "external-thread", ""
	row.StartedByPersona = false
	row.SourceKind, row.SourceInstanceID = "codex_app_server", "discovered-1234"
	row.Status, row.State = proto.StatusBlocked, proto.StateNeedsYou
	row.Capabilities = &proto.SessionCapabilities{Read: true}
}

func TestAgentArchiveReadOnlyDiscoveredCodex(t *testing.T) {
	for _, restore := range []string{"unarchive", "working", "timestamp", "approval"} {
		t.Run(restore, func(t *testing.T) {
			ft, row := closeTestService(t, blockedDiscoveredCodex)
			args := map[string]any{"machine": "mac", "session_id": row.SessionID, "close": false}
			if _, err := archiveTool(t, ft, "agent_archive", args); err != nil {
				t.Fatal(err)
			}
			ft.d.setSessions("mac", []proto.Session{row})
			got, ok := archivedRow(t, ft.s, row.SessionID)
			if !ok || got.ArchiveSource() == nil || got.ArchiveSource().Kind != proto.ArchiveSourceAssistant {
				t.Fatal("unchanged blocked session lost its assistant archive")
			}
			if ft.s.nativeArchiveView("mac", row.SessionID) != nil || len(retiredOf(ft)) != 0 {
				t.Fatal("archive affected the external agent")
			}
			switch restore {
			case "unarchive":
				store := ft.st
				ft, _ = closeTestService(t, blockedDiscoveredCodex)
				ft.s.setStore(func() Store { return store })
				if _, err := archiveTool(t, ft, "agent_unarchive", args); err != nil {
					t.Fatal(err)
				}
			case "working":
				row.Status, row.State = proto.StatusWorking, proto.StateWorking
			case "timestamp":
				row.UpdatedAt = row.UpdatedAt.Add(time.Minute)
			case "approval":
				row.Capabilities = &proto.SessionCapabilities{Read: true, Approve: true}
			}
			ft.d.setSessions("mac", []proto.Session{row})
			if list := ft.s.decorated("mac"); len(list) != 1 || list[0].Archived || archivedIDs(t, ft.s)[row.SessionID] {
				t.Fatal("session did not return to the active list")
			}
			if ft.s.nativeArchiveView("mac", row.SessionID) != nil {
				t.Fatal("restore requested a native change")
			}
		})
	}
}

func TestAgentArchiveControllableCodexWait(t *testing.T) {
	ft, row := closeTestService(t, func(row *proto.Session) {
		blockedDiscoveredCodex(row)
		row.SourceInstanceID = "managed"
		row.Capabilities.Send, row.Capabilities.Interrupt = true, true
	})
	args := map[string]any{"machine": "mac", "session_id": row.SessionID, "close": false}
	_, err := archiveTool(t, ft, "agent_archive", args)
	if err == nil || !strings.Contains(err.Error(), "waiting at a dialog") || archivedIDs(t, ft.s)[row.SessionID] {
		t.Fatalf("controllable blocked session: %v", err)
	}
}

func TestAgentArchiveDiscoveredCodexCloseRefused(t *testing.T) {
	ft, row := closeTestService(t, blockedDiscoveredCodex)
	setSettings(t, ft.s, func(settings *Settings) { settings.Main = "conv1" })
	ft.d.setArchiveCall(row.MachineID, func(method string, raw json.RawMessage) (any, error) {
		if method == "session.close" {
			return nil, &rpc.Error{Code: "codex_read_only", Message: "external owner"}
		}
		return nil, nil
	})
	args := map[string]any{"machine": "mac", "session_id": row.SessionID, "close": true}
	if _, err := archiveTool(t, ft, "agent_archive", args); err == nil || !strings.Contains(err.Error(), "waiting") {
		t.Fatalf("close: %v", err)
	}
	args["force"] = true
	if _, err := archiveTool(t, ft, "agent_archive", args); err == nil || !strings.Contains(err.Error(), "external owner") {
		t.Fatalf("forced close: %v", err)
	}
	if archivedIDs(t, ft.s)[row.SessionID] || ft.s.nativeArchiveView("mac", row.SessionID) != nil {
		t.Fatal("refused close changed the archive")
	}
}

func TestAgentArchiveDiscoveredCodexGuards(t *testing.T) {
	for name, edit := range map[string]func(*proto.Session){
		"queued":     func(row *proto.Session) { row.Queued = []string{"Stop"} },
		"pane":       func(row *proto.Session) { row.PaneID = "w1:p1" },
		"ordinary":   func(row *proto.Session) { row.SourceInstanceID = "managed" },
		"history":    func(row *proto.Session) { row.SourceKind = "codex_history" },
		"unknown":    func(row *proto.Session) { row.Capabilities = nil },
		"send":       func(row *proto.Session) { row.Capabilities.Send = true },
		"interrupt":  func(row *proto.Session) { row.Capabilities.Interrupt = true },
		"approve":    func(row *proto.Session) { row.Capabilities.Approve = true },
		"answer":     func(row *proto.Session) { row.Capabilities.AnswerQuestions = true },
		"terminal":   func(row *proto.Session) { row.Capabilities.Terminal = true },
		"attach":     func(row *proto.Session) { row.Capabilities.Attach = true },
		"close":      func(row *proto.Session) { row.Capabilities.Close = proto.Bool(true) },
		"pending":    func(row *proto.Session) { row.PendingInteractions = 1 },
		"background": func(row *proto.Session) { row.BackgroundWorking = true },
	} {
		t.Run(name, func(t *testing.T) {
			var row proto.Session
			blockedDiscoveredCodex(&row)
			edit(&row)
			if !archiveread.ArchiveBusy(row) {
				t.Fatal("blocked session lost archive protection")
			}
		})
	}
}

// agent_archive / agent_unarchive: the apps' reversible archive, without a card; agents_list leaves archived ones out
// unless asked for them; already archived / not archived change nothing; unknown sessions and Persona's own
// conversations are refused.
func TestAgentArchiveTool(t *testing.T) {
	ft, row := closeTestService(t, nil)
	args := map[string]any{"machine": "mac", "session_id": row.SessionID}
	res, err := archiveTool(t, ft, "agent_archive", args)
	if err != nil || !strings.Contains(res, "Archived") || !strings.Contains(res, "still open on the computer") {
		t.Fatalf("archive: %s %v", res, err)
	}
	if !archivedIDs(t, ft.s)[row.SessionID] || len(retiredOf(ft)) != 0 || len(ft.s.pendingQuestions()) != 0 {
		t.Fatal("archive: not archived, or closed, or asked")
	}
	if list := ft.s.describeAgents(context.Background(), "all", "", ""); !strings.Contains(list, row.SessionID+" ") ||
		!strings.Contains(list, "· archived") {
		t.Fatalf("all: %s", list)
	}
	if list := ft.s.describeAgents(context.Background(), "idle", "", ""); strings.Contains(list, row.SessionID) {
		t.Fatalf("idle lists an archived session: %s", list)
	}
	if list := ft.s.describeAgents(context.Background(), "archived", "", ""); !strings.Contains(list, row.SessionID) {
		t.Fatalf("archived: %s", list)
	}
	if res, err := archiveTool(t, ft, "agent_archive", args); err != nil || !strings.Contains(res, "archived already") {
		t.Fatalf("again: %s %v", res, err)
	}

	res, err = archiveTool(t, ft, "agent_unarchive", args)
	if err != nil || !strings.Contains(res, "Restored") {
		t.Fatalf("unarchive: %s %v", res, err)
	}
	if archivedIDs(t, ft.s)[row.SessionID] {
		t.Fatal("still archived")
	}
	if list := ft.s.describeAgents(context.Background(), "archived", "", ""); strings.Contains(list, row.SessionID) {
		t.Fatalf("archived lists a restored session: %s", list)
	}
	if res, err := archiveTool(t, ft, "agent_unarchive", args); err != nil || !strings.Contains(res, "not archived") {
		t.Fatalf("unarchive again: %s %v", res, err)
	}

	if _, err := archiveTool(t, ft, "agent_archive", map[string]any{"machine": "mac", "session_id": "no-such-session"}); err == nil ||
		!strings.Contains(err.Error(), "no agent") {
		t.Fatalf("unknown session: %v", err)
	}
	machine, _ := ft.s.fleetMachine("mac")
	conv := proto.Session{SessionID: "persona-conv", Agent: "claude", Cwd: machine.assistantCwd(), Status: proto.StatusIdle,
		UpdatedAt: time.Now().Add(-time.Hour)}
	ft.d.setSessions("mac", []proto.Session{row, conv})
	if _, err := archiveTool(t, ft, "agent_archive", map[string]any{"machine": "mac", "session_id": conv.SessionID}); err == nil ||
		!strings.Contains(err.Error(), "conversation_archive") {
		t.Fatalf("assistant conversation: %v", err)
	}
	if archivedIDs(t, ft.s)[conv.SessionID] {
		t.Fatal("archived an assistant conversation")
	}
}

// A live external session blocks archive until the node reports its exit.
func TestAgentArchiveToolRefusesBusyUntilExternalAgyExits(t *testing.T) {
	ft, row := closeTestService(t, func(s *proto.Session) {
		*s = externalRuntimeAgent()
		s.Agent, s.Background = "agy", []proto.BackgroundTask{{ID: "task-1", Kind: "shell"}}
	})
	args := map[string]any{"machine": "mac", "session_id": row.SessionID}
	if _, err := archiveTool(t, ft, "agent_archive", args); err == nil || !strings.Contains(err.Error(), "refused") || len(archivedIDs(t, ft.s)) != 0 {
		t.Fatalf("archiving live work: %v", err)
	}
	row.Status, row.State, row.Background = proto.StatusOffline, "", nil
	ft.d.setSessions("mac", []proto.Session{row})
	if out, err := archiveTool(t, ft, "agent_archive", args); err != nil || !strings.Contains(out, "Archived") || !archivedIDs(t, ft.s)[row.SessionID] {
		t.Fatalf("archiving after exit: %s %v", out, err)
	}
}

// agent_archive close asks on the phone for an Agent on a pending computer: declined changes nothing; allowed closes.
func TestAgentArchiveCloseToolConfirms(t *testing.T) {
	ft, row := closeTestService(t, nil)
	ft.f.hello.Assistant.AutoApproveReversibleSettings, ft.s.trustSrc = true, &trustStore{pending: []string{"mac"}}
	args := map[string]any{"machine": "mac", "session_id": row.SessionID, "close": true}
	shown := make(chan proto.Interaction, 1)
	go answerArchiveCard(t, ft.s, false, shown)
	res, err := archiveTool(t, ft, "agent_archive", args)
	if err != nil || !strings.Contains(res, "declined") {
		t.Fatalf("declined: %s %v", res, err)
	}
	if card := <-shown; card.Kind != proto.IxPermission || card.ToolName != "agent_archive" || card.SessionID != "conv1" ||
		!strings.Contains(card.Summary, "mac") {
		t.Fatalf("card: %+v", card)
	}
	if len(retiredOf(ft)) != 0 || len(archivedIDs(t, ft.s)) != 0 {
		t.Fatal("a declined archive and close changed something")
	}

	go answerArchiveCard(t, ft.s, true, shown)
	res, err = archiveTool(t, ft, "agent_archive", args)
	if err != nil || !strings.Contains(res, "close: closed") {
		t.Fatalf("allowed: %s %v", res, err)
	}
	<-shown
	if got := retiredOf(ft); len(got) != 1 || got[0] != row.SessionID || !archivedIDs(t, ft.s)[row.SessionID] {
		t.Fatalf("retired %v, archived %v", got, archivedIDs(t, ft.s))
	}
}

// A busy agent is refused before the card; one that runs a /loop can still be archived without close.
func TestAgentArchiveCloseToolRefusesBusy(t *testing.T) {
	ft, row := closeTestService(t, func(s *proto.Session) { s.Loop = &proto.LoopInfo{} })
	args := map[string]any{"machine": "mac", "session_id": row.SessionID, "close": true}
	_, err := archiveTool(t, ft, "agent_archive", args)
	if err == nil || !strings.Contains(err.Error(), "refused") || !strings.Contains(err.Error(), "without close") {
		t.Fatalf("busy: %v", err)
	}
	if len(ft.s.pendingQuestions()) != 0 || len(retiredOf(ft)) != 0 || len(archivedIDs(t, ft.s)) != 0 {
		t.Fatal("a refused archive and close asked or changed something")
	}
	delete(args, "close")
	if res, err := archiveTool(t, ft, "agent_archive", args); err != nil || !strings.Contains(res, "Archived") {
		t.Fatalf("archive only: %s %v", res, err)
	}
}

// When the close does not happen (here with no card: the user's own conversation, a confirmed computer) the session
// stays archived, and the answer says it is still open and why.
func TestAgentArchiveCloseToolReportsPartialFailure(t *testing.T) {
	ft, row := closeTestService(t, nil)
	seedVerifiedOwnerTurn(t, ft.s, ft.f, "server", "conv1", "Archive and close that idle Agent") // an owner turn, not a scheduled one
	ft.f.mu.Lock()
	ft.f.retireErr = &rpc.Error{Code: "not_retirable", Message: "this session belongs to another tool"}
	ft.f.mu.Unlock()
	res, err := archiveTool(t, ft, "agent_archive", map[string]any{"machine": "mac", "session_id": row.SessionID, "close": true})
	if err != nil || !strings.Contains(res, "still open on the computer (close: refused)") ||
		!strings.Contains(res, "this session belongs to another tool") || !strings.Contains(res, "agent_unarchive") {
		t.Fatalf("refused close: %s %v", res, err)
	}
	if !archivedIDs(t, ft.s)[row.SessionID] || len(retiredOf(ft)) != 0 || len(ft.s.pendingQuestions()) != 0 {
		t.Fatal("a refused close undid the archive, closed it, or asked on the phone")
	}
}
