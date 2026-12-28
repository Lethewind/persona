package taskapp

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
	"pgregory.net/rapid"
)

func TestProvenStoppedRow(t *testing.T) {
	now := time.Date(2026, 12, 15, 16, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name string
		row  proto.Session
		want bool
	}{
		{
			name: "codex_history read-only offline subagent",
			row: proto.Session{
				SessionID: "child1", Agent: "codex", SourceKind: "codex_history",
				Status: proto.StatusOffline, State: proto.StateOffline,
				IsSubagent: true, Capabilities: &proto.SessionCapabilities{Read: true},
				ReadOnlyReason: "Agent stopped",
			},
			want: true,
		},
		{
			name: "archived offline session",
			row: proto.Session{
				SessionID: "arch1", Status: proto.StatusOffline, State: proto.StateOffline,
				Archived: true,
			},
			want: true,
		},
		{
			name: "archived unknown session with no active evidence",
			row: proto.Session{
				SessionID: "arch2", Status: proto.StatusUnknown, State: proto.StateUnknown,
				Archived: true,
			},
			want: true,
		},
		{
			name: "archived unknown session with queued input",
			row: proto.Session{
				SessionID: "arch3", Status: proto.StatusUnknown, State: proto.StateUnknown,
				Archived: true, QueuedRelayed: 1,
			},
			want: false,
		},
		{
			name: "archived unknown session awaiting a reply",
			row: proto.Session{
				SessionID: "arch4", Status: proto.StatusUnknown, State: proto.StateUnknown,
				Archived: true, AwaitsReply: true,
			},
			want: false,
		},
		{
			name: "archived unknown session with a working turn",
			row: proto.Session{
				SessionID: "arch5", Status: proto.StatusUnknown, State: proto.StateUnknown,
				Archived: true, Work: &proto.WorkState{Phase: proto.WorkWorking},
			},
			want: false,
		},
		{
			name: "archived unknown session with running child work",
			row: proto.Session{
				SessionID: "arch6", Status: proto.StatusUnknown, State: proto.StateUnknown,
				Archived: true, Work: &proto.WorkState{Running: 1},
			},
			want: false,
		},
		{
			name: "archived unknown session with undelivered input",
			row: proto.Session{
				SessionID: "arch7", Status: proto.StatusUnknown, State: proto.StateUnknown,
				Archived: true, Undelivered: &[]proto.UndeliveredMessage{{State: proto.UndeliveredWaiting}},
			},
			want: false,
		},
		{
			name: "archived unknown session with terminal attach",
			row: proto.Session{
				SessionID: "arch8", Status: proto.StatusUnknown, State: proto.StateUnknown,
				Archived: true, Capabilities: &proto.SessionCapabilities{Attach: true},
			},
			want: false,
		},
		{
			name: "archived unknown session with plugin input",
			row: proto.Session{
				SessionID: "arch9", Status: proto.StatusUnknown, State: proto.StateUnknown,
				Archived: true, Capabilities: &proto.SessionCapabilities{PluginInput: true},
			},
			want: false,
		},
		{
			name: "archived unknown session with A2A wake",
			row: proto.Session{
				SessionID: "arch10", Status: proto.StatusUnknown, State: proto.StateUnknown,
				Archived: true, Capabilities: &proto.SessionCapabilities{A2AWakeOnSend: true},
			},
			want: false,
		},
		{
			name: "archived unknown session with a running takeover",
			row: proto.Session{
				SessionID: "arch11", Status: proto.StatusUnknown, State: proto.StateUnknown,
				Archived: true, Capabilities: &proto.SessionCapabilities{Takeover: &proto.CodexTakeover{Running: true}},
			},
			want: false,
		},
		{
			name: "archived unknown session with needs-you child work",
			row: proto.Session{
				SessionID: "arch12", Status: proto.StatusUnknown, State: proto.StateUnknown,
				Archived: true, Work: &proto.WorkState{NeedsYou: 1},
			},
			want: false,
		},
		{
			name: "archived unknown session with a running workflow status",
			row: proto.Session{
				SessionID: "arch13", Status: proto.StatusUnknown, State: proto.StateUnknown,
				Archived: true, Workflows: []proto.Workflow{{Status: proto.WorkflowRunning}},
			},
			want: false,
		},
		{
			name: "archived unknown session with a pending native archive",
			row: proto.Session{
				SessionID: "arch14", Status: proto.StatusUnknown, State: proto.StateUnknown,
				Archived: true, NativeArchive: &proto.NativeArchive{State: "pending"},
			},
			want: false,
		},
		{
			name: "archived unknown session with a usage-limit reset time",
			row: proto.Session{
				SessionID: "arch15", Status: proto.StatusUnknown, State: proto.StateUnknown,
				Archived: true, Work: &proto.WorkState{ResetsAt: now},
			},
			want: false,
		},
		{
			name: "archived unknown session with a turn-error reset time",
			row: proto.Session{
				SessionID: "arch16", Status: proto.StatusUnknown, State: proto.StateUnknown,
				Archived: true, TurnErrorResetsAt: &now,
			},
			want: false,
		},
		{
			name: "node stopped terminal agent",
			row: proto.Session{
				SessionID: "stop1", Status: proto.StatusOffline, State: proto.StateOffline,
				Capabilities:   &proto.SessionCapabilities{Read: true, Terminal: true, StopCause: proto.StopExit},
				ReadOnlyReason: "Agent stopped",
			},
			want: true,
		},
		{
			name: "bare offline without stop evidence",
			row: proto.Session{
				SessionID: "bare1", Status: proto.StatusOffline, State: proto.StateOffline,
			},
			want: false,
		},
		{
			name: "unknown status",
			row: proto.Session{
				SessionID: "unk1", SourceKind: "codex_history", Status: proto.StatusUnknown,
				Capabilities: &proto.SessionCapabilities{Read: true},
			},
			want: false,
		},
		{
			name: "working codex_history",
			row: proto.Session{
				SessionID: "wrk1", SourceKind: "codex_history", Status: proto.StatusWorking,
				Capabilities: &proto.SessionCapabilities{Read: true},
			},
			want: false,
		},
		{
			name: "sendable codex_history desktop thread",
			row: proto.Session{
				SessionID: "desk1", SourceKind: "codex_history", Status: proto.StatusOffline,
				Capabilities: &proto.SessionCapabilities{Read: true, Send: true},
			},
			want: false,
		},
		{
			name: "pane still attached",
			row: proto.Session{
				SessionID: "pane1", SourceKind: "codex_history", Status: proto.StatusOffline,
				PaneID: "pane-1", Capabilities: &proto.SessionCapabilities{Read: true},
			},
			want: false,
		},
		{
			name: "compaction running",
			row: proto.Session{
				SessionID: "cmp1", SourceKind: "codex_history", Status: proto.StatusOffline,
				Compaction:   &proto.Compaction{State: proto.CompactionRunning},
				Capabilities: &proto.SessionCapabilities{Read: true},
			},
			want: false,
		},
		{
			name: "pending interaction",
			row: proto.Session{
				SessionID: "ask1", SourceKind: "codex_history", Status: proto.StatusOffline,
				PendingInteractions: 1, Capabilities: &proto.SessionCapabilities{Read: true},
			},
			want: false,
		},
		{
			name: "background task running",
			row: proto.Session{
				SessionID: "bg1", SourceKind: "codex_history", Status: proto.StatusOffline,
				Background:   []proto.BackgroundTask{{ID: "sh1", Kind: proto.BackgroundTaskKindShell}},
				Capabilities: &proto.SessionCapabilities{Read: true},
			},
			want: false,
		},
		{
			name: "transient wait wake pending",
			row: proto.Session{
				SessionID: "tw1", SourceKind: "codex_history", Status: proto.StatusOffline,
				Work:         &proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitTransient, WakeAt: now.Add(time.Minute)},
				Capabilities: &proto.SessionCapabilities{Read: true},
			},
			want: false,
		},
		{
			name: "usage limit stop cause is not proven terminal stop",
			row: proto.Session{
				SessionID: "ul1", Status: proto.StatusOffline, State: proto.StateOffline,
				Capabilities: &proto.SessionCapabilities{Read: true, StopCause: proto.StopUsageLimit},
			},
			want: false,
		},
		{
			name: "codex multiple owners conflict is not proven stopped",
			row: proto.Session{
				SessionID: "mo1", SourceKind: "codex_history", Status: proto.StatusOffline,
				Capabilities:   &proto.SessionCapabilities{Read: true},
				ReadOnlyReason: "仅查看：多个 app-server 声称运行这个会话，不能确定发送目标", // i18n-ignore: matches errCodexMultipleOwners
			},
			want: false,
		},
		{
			name: "identity conflict is not proven stopped",
			row: proto.Session{
				SessionID: "ic1", SourceKind: "identity_conflict", Status: proto.StatusOffline,
				Capabilities: &proto.SessionCapabilities{Read: true},
			},
			want: false,
		},
		{
			name: "awaits reply is not proven stopped",
			row: proto.Session{
				SessionID: "ar1", SourceKind: "codex_history", Status: proto.StatusOffline,
				AwaitsReply:  true,
				Capabilities: &proto.SessionCapabilities{Read: true},
			},
			want: false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := ProvenStoppedRow(tc.row); got != tc.want {
				t.Fatalf("ProvenStoppedRow() = %v, want %v", got, tc.want)
			}
		})
	}
	external := proto.Session{SessionID: "arch-external", Status: proto.StatusUnknown, Archived: true}
	external.SetExternalTurn(true)
	if ProvenStoppedRow(external) {
		t.Fatal("an external active turn must keep an archived unknown row unproven")
	}
}

func TestFormatSettleHoldersAndResumedAcceptWait(t *testing.T) {
	type item struct {
		machine, sid, title              string
		listed, unreachable, settled, aw bool
		row                              proto.Session
	}
	items := []item{
		{
			machine: "box-a", sid: "parent-01", title: "Parent worker", listed: true, settled: true,
			row: proto.Session{MachineID: "box-a", SessionID: "parent-01", Title: "Parent worker", Status: proto.StatusDone, State: proto.StateIdle},
		},
		{
			machine: "box-a", sid: "child-02", title: "Codex helper", listed: true, settled: false,
			row: proto.Session{MachineID: "box-a", SessionID: "child-02", Title: "Codex helper", SourceKind: "codex_history", Status: proto.StatusOffline, State: proto.StateOffline},
		},
		{
			machine: "box-b", sid: "remote-03", title: "Remote worker", listed: false, unreachable: true, settled: false,
		},
	}
	holders := FormatSettleHolders(len(items), func(i int) (string, string, string, bool, bool, bool, proto.Session) {
		it := items[i]
		return it.machine, it.sid, it.title, it.listed, it.unreachable, it.settled, it.row
	})
	for _, want := range []string{
		"box-a / Codex helper (offline (codex_history))",
		"box-b / Remote worker (machine unreachable)",
	} {
		if !strings.Contains(holders, want) {
			t.Fatalf("holders = %q, want substring %q", holders, want)
		}
	}
	if strings.Contains(holders, "Parent worker") {
		t.Fatalf("settled parent should not be listed as settle holder: %q", holders)
	}

	// All agents stopped with an unreachable machine: refusal must NOT claim all agents stopped and guides recovery.
	wait := FormatResumedAcceptWait(len(items), func(i int) (string, string, string, bool, bool, bool, bool, proto.Session) {
		it := items[i]
		return it.machine, it.sid, it.title, it.listed, it.unreachable, it.settled, it.aw, it.row
	})
	err := StaleAcceptRefusalWithDetail("todo_1", "accepted", true, true, new(time.Now()), wait)
	if err == nil || !strings.Contains(err.Error(), "waiting to confirm agent status") || strings.Contains(err.Error(), "all agents have stopped") || !strings.Contains(err.Error(), "box-a / Codex helper") || !strings.Contains(err.Error(), "reconnect or re-dispatch") {
		t.Fatalf("unexpected refusal with unreachable machine: %v", err)
	}

	// Reachable machine with an unlisted (missing) session: guides checking transcript or re-dispatching.
	missingOnly := []item{{machine: "box-a", sid: "gone-04", title: "Gone worker", listed: false, unreachable: false, settled: false}}
	waitMissing := FormatResumedAcceptWait(len(missingOnly), func(i int) (string, string, string, bool, bool, bool, bool, proto.Session) {
		it := missingOnly[i]
		return it.machine, it.sid, it.title, it.listed, it.unreachable, it.settled, it.aw, it.row
	})
	errMissing := StaleAcceptRefusalWithDetail("todo_1", "accepted", true, true, new(time.Now()), waitMissing)
	if errMissing == nil || !strings.Contains(errMissing.Error(), "box-a / Gone worker (missing)") || !strings.Contains(errMissing.Error(), "check the unlisted session's transcript or re-dispatch work to a new agent") {
		t.Fatalf("unexpected refusal for missing unlisted session: %v", errMissing)
	}

	// All agents listed and stopped with a settle holder: accept refusal says all agents stopped and names holder.
	listedItems := items[:2]
	waitListed := FormatResumedAcceptWait(len(listedItems), func(i int) (string, string, string, bool, bool, bool, bool, proto.Session) {
		it := listedItems[i]
		return it.machine, it.sid, it.title, it.listed, it.unreachable, it.settled, it.aw, it.row
	})
	errListed := StaleAcceptRefusalWithDetail("todo_1", "accepted", true, true, new(time.Now()), waitListed)
	if errListed == nil || !strings.Contains(errListed.Error(), "all agents have stopped") || !strings.Contains(errListed.Error(), "box-a / Codex helper") {
		t.Fatalf("unexpected refusal for listed stopped agents: %v", errListed)
	}

	// All agents stopped and settled: accept refusal explains it awaits completion judgment.
	settledOnly := items[:1]
	waitSettled := FormatResumedAcceptWait(len(settledOnly), func(i int) (string, string, string, bool, bool, bool, bool, proto.Session) {
		it := settledOnly[i]
		return it.machine, it.sid, it.title, it.listed, it.unreachable, it.settled, it.aw, it.row
	})
	errSettled := StaleAcceptRefusalWithDetail("todo_1", "accepted", true, true, new(time.Now()), waitSettled)
	if errSettled == nil || !strings.Contains(errSettled.Error(), "completion judgment") {
		t.Fatalf("unexpected settled refusal: %v", errSettled)
	}

	// Active working agent: falls back to standard in-progress refusal.
	items[1].aw = true
	waitActive := FormatResumedAcceptWait(len(items), func(i int) (string, string, string, bool, bool, bool, bool, proto.Session) {
		it := items[i]
		return it.machine, it.sid, it.title, it.listed, it.unreachable, it.settled, it.aw, it.row
	})
	if waitActive != "" {
		t.Fatalf("active worker should yield empty wait detail, got %q", waitActive)
	}
}

func TestSelectRepresentativeSessionPrefersLiveOverProvenStopped(t *testing.T) {
	base := time.Date(2026, 12, 15, 16, 0, 0, 0, time.UTC)
	parent := proto.Session{SessionID: "parent", Status: proto.StatusDone, UpdatedAt: base}
	child := proto.Session{
		SessionID: "child", SourceKind: "codex_history", Status: proto.StatusOffline,
		Capabilities: &proto.SessionCapabilities{Read: true}, UpdatedAt: base.Add(5 * time.Minute),
	}
	got, ok := SelectRepresentativeSession([]proto.Session{child, parent}, func(c proto.Session) bool {
		return !ProvenStoppedRow(c)
	})
	if !ok || got.SessionID != "parent" {
		t.Fatalf("got = %q (ok=%v), want parent", got.SessionID, ok)
	}
	// When all sessions are proven stopped, pick the most recently updated one.
	older := child
	older.SessionID = "older"
	older.UpdatedAt = base
	got, ok = SelectRepresentativeSession([]proto.Session{older, child}, func(c proto.Session) bool {
		return !ProvenStoppedRow(c)
	})
	if !ok || got.SessionID != "child" {
		t.Fatalf("got = %q (ok=%v), want child", got.SessionID, ok)
	}
}

func TestAllStoppedSinceProvenStopped(t *testing.T) {
	now := time.Date(2026, 12, 15, 16, 0, 0, 0, time.UTC)
	old := now.Add(-40 * time.Minute)
	bareOffline := proto.Session{SessionID: "s1", Status: proto.StatusOffline, State: proto.StateOffline, UpdatedAt: old}
	if _, ok := AllStoppedSince(bareOffline, now); ok {
		t.Fatal("bare offline must not count as all_stopped")
	}
	codexStopped := proto.Session{
		SessionID: "s2", SourceKind: "codex_history", Status: proto.StatusOffline, State: proto.StateOffline,
		Capabilities: &proto.SessionCapabilities{Read: true}, ReadOnlyReason: "Agent stopped", UpdatedAt: old,
	}
	// Unproven history row must NOT trigger all_stopped (prevents suppressing orphanSignal).
	if _, ok := AllStoppedSince(codexStopped, now); ok {
		t.Fatal("unproven codex_history must not count as all_stopped")
	}
	if _, ok := AllStoppedSinceProven(codexStopped, now, false); ok {
		t.Fatal("unproven codex_history with provenClosed=false must not count as all_stopped")
	}
	if since, ok := AllStoppedSinceProven(codexStopped, now, true); !ok || !since.Equal(old) {
		t.Fatalf("proven codex_history stopped = (%v, %v), want (%v, true)", since, ok, old)
	}
}

func TestTurnEndInterruptedAndSettleVeto(t *testing.T) {
	now := time.Date(2026, 12, 15, 16, 0, 0, 0, time.UTC)
	if !TurnEndInterrupted([]proto.Item{
		{Kind: proto.KindText, Role: "assistant", Text: "halfway"},
		{ID: "n1", Kind: proto.KindNotice, Role: "system", Text: "已中断", TS: now},
	}) {
		t.Fatal("expected InterruptedNotice to be classified as interrupted")
	}
	if TurnEndInterrupted([]proto.Item{
		{Kind: proto.KindText, Role: "assistant", Text: "done"},
		{ID: "d1", Kind: "turn_duration", TS: now},
	}) {
		t.Fatal("turn_duration must not be classified as interrupted")
	}
	if !SessionPendingWorkVeto(proto.Session{Status: proto.StatusIdle, Starting: true}) {
		t.Fatal("Starting session must be vetoed")
	}
	if !SessionPendingWorkVeto(proto.Session{Status: proto.StatusDone, Queued: []string{"next"}}) {
		t.Fatal("queued input must be vetoed")
	}
	if !SessionSettleVeto(proto.Session{Status: proto.StatusDone, Work: &proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitAgent, WakeAt: now.Add(time.Hour)}}, now) {
		t.Fatal("future WakeAt must be vetoed")
	}
	if ProvenStoppedRow(proto.Session{Status: proto.StatusOffline, SourceKind: "codex_history", Capabilities: &proto.SessionCapabilities{Read: true, StopCause: proto.StopUsageLimit}}) {
		t.Fatal("codex_history with StopUsageLimit must not be proven stopped")
	}
	if ProvenStoppedRow(proto.Session{Status: proto.StatusOffline, Capabilities: &proto.SessionCapabilities{Read: true, Terminal: true, StopCause: proto.StopUsageLimit}}) {
		t.Fatal("terminal read-only with StopUsageLimit must not be proven stopped")
	}
	if ProvenStoppedRow(proto.Session{Status: proto.StatusOffline, Archived: true, Capabilities: &proto.SessionCapabilities{Read: true, StopCause: proto.StopTransientError}}) {
		t.Fatal("archived with StopTransientError must not be proven stopped")
	}
	if !NonRunnableStoppedChild(proto.Session{Status: proto.StatusOffline, SourceKind: "codex_history", Capabilities: &proto.SessionCapabilities{Read: true}}) {
		t.Fatal("read-only codex_history should satisfy NonRunnableStoppedChild")
	}
	if NonRunnableStoppedChild(proto.Session{Status: proto.StatusOffline, Archived: true, Capabilities: &proto.SessionCapabilities{Read: true, Send: true}}) {
		t.Fatal("sendable archived row must not satisfy NonRunnableStoppedChild")
	}
	if got := ReconnectBackoff(0, 30*time.Second, 10*time.Minute); got != 30*time.Second {
		t.Fatalf("backoff(0) = %v, want 30s", got)
	}
	if got := ReconnectBackoff(3, 30*time.Second, 10*time.Minute); got != 4*time.Minute {
		t.Fatalf("backoff(3) = %v, want 4m", got)
	}
	if got := ReconnectBackoff(10, 30*time.Second, 10*time.Minute); got != 10*time.Minute {
		t.Fatalf("backoff(10) = %v, want 10m cap", got)
	}
	if got := FormatResumedAcceptWaitForRound(1, func(int) (string, string, string, bool, bool, bool, bool, string, proto.Session) {
		return "box", "s1", "Worker", true, false, true, false, "", proto.Session{Status: proto.StatusDone, State: proto.StateIdle}
	}, InterruptedRound); !strings.Contains(got, "interrupted") || strings.Contains(got, "waiting for completion judgment") {
		t.Fatalf("interrupted round refusal = %q", got)
	}
	if got := AnnotateAbortedSubagentReply("partial"); !strings.Contains(got, "interrupted/aborted") || !strings.Contains(got, "partial") {
		t.Fatalf("AnnotateAbortedSubagentReply = %q", got)
	}
	if got := AnnotateAbortedSubagentReceipt("Parent done", []string{"box / Aborted child"}); !strings.Contains(got, "Aborted child") {
		t.Fatalf("AnnotateAbortedSubagentReceipt = %q", got)
	}
	if v, key, sentinel, ok := TaskDoneWithoutModel(1, func(int) string { return "API Error: 529" }, func(string) bool { return true }, false, true, false); !ok || v != "not_done" || key != "assistant-tasks.interrupted" || sentinel {
		t.Fatalf("TaskDoneWithoutModel(cutoff) = (%q, %q, %v, %v)", v, key, sentinel, ok)
	}
	if v, key, sentinel, ok := TaskDoneWithoutModel(1, func(int) string { return "No response requested." }, func(string) bool { return false }, false, true, false); !ok || v != "not_done" || key != "assistant-tasks.interrupted" || !sentinel {
		t.Fatalf("TaskDoneWithoutModel(sentinel) = (%q, %q, %v, %v)", v, key, sentinel, ok)
	}
}

func TestIsLateNativeAbortAfterTurnEnd(t *testing.T) {
	u := proto.Item{ID: "u1", Role: "user", Kind: proto.KindText, Text: "Do work"}
	a := proto.Item{ID: "a1", Role: "assistant", Kind: proto.KindText, Text: "Done."}
	end := proto.Item{ID: "e1", Kind: "turn_duration", TurnDuration: &proto.TurnDuration{TurnID: "t1"}}
	info := proto.Item{ID: "i1", Role: "system", Kind: proto.KindNotice, Text: "info"}
	abort := proto.Item{ID: "n1", Role: "system", Kind: proto.KindNotice, Text: transcript.InterruptedNotice}

	cases := []struct {
		name  string
		items []proto.Item
		want  bool
	}{
		{"abort directly after turn_duration", []proto.Item{u, a, end, abort}, true},
		{"abort after turn_duration with non-abort notice between", []proto.Item{u, a, end, info, abort}, true},
		{"real abort after partial reply", []proto.Item{u, a, abort}, false},
		{"real abort with no output", []proto.Item{u, abort}, false},
		{"new prompt then immediate abort after prior closed round", []proto.Item{u, a, end, u, abort}, false},
		{"new assistant text then abort after prior closed round", []proto.Item{u, a, end, a, abort}, false},
		{"clean closed turn without abort", []proto.Item{u, a, end}, false},
		{"empty transcript", nil, false},
	}
	for _, tc := range cases {
		if got := IsLateNativeAbortAfterTurnEnd(tc.items); got != tc.want {
			t.Errorf("%s: IsLateNativeAbortAfterTurnEnd = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestWritesNativeTurnEndAndNativeTurnEndClosed(t *testing.T) {
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	if !WritesNativeTurnEnd(proto.Session{Agent: "agy"}) {
		t.Fatal("expected agy agent to write native turn end")
	}
	if !WritesNativeTurnEnd(proto.Session{Agent: "antigravity"}) {
		t.Fatal("expected antigravity agent to write native turn end")
	}
	if WritesNativeTurnEnd(proto.Session{Agent: "antigravity-desktop"}) || WritesNativeTurnEnd(proto.Session{Launcher: "antigravity-desktop"}) ||
		!KnownNoNativeTurnEnd(proto.Session{Agent: "antigravity-desktop"}) || !KnownNoNativeTurnEnd(proto.Session{Launcher: "antigravity-desktop"}) {
		t.Fatal("antigravity-desktop does not emit turnEnded markers and must classify as KnownNoNativeTurnEnd, not WritesNativeTurnEnd")
	}
	if !WritesNativeTurnEnd(proto.Session{Launcher: "agy"}) || !WritesNativeTurnEnd(proto.Session{Launcher: "agy-remote-cli"}) {
		t.Fatal("expected agy and agy-remote-cli launchers to write native turn end")
	}
	if !WritesNativeTurnEnd(proto.Session{Agent: "claude"}) || !WritesNativeTurnEnd(proto.Session{Agent: "codex"}) {
		t.Fatal("expected claude and codex to write native turn end")
	}
	if WritesNativeTurnEnd(proto.Session{Agent: "pi"}) || !KnownNoNativeTurnEnd(proto.Session{Agent: "pi"}) {
		t.Fatal("pi should be classified as KnownNoNativeTurnEnd, not WritesNativeTurnEnd")
	}
	if KnownNoNativeTurnEnd(proto.Session{Agent: "custom_unknown"}) {
		t.Fatal("unknown runtime must not be classified as KnownNoNativeTurnEnd")
	}
	if RequiresNativeTurnEnd(proto.Session{Agent: "agy"}) {
		t.Fatal("RequiresNativeTurnEnd must keep existing claude/codex scope")
	}

	agyRow := proto.Session{Agent: "agy", Status: proto.StatusDone}
	openWithReply := []proto.Item{
		{ID: "u1", Role: "user", Kind: proto.KindText, Text: "Run suite", TS: now.Add(-4 * time.Second)},
		{ID: "t1", Role: "assistant", Kind: proto.KindToolUse, Text: "run_command", TS: now.Add(-3 * time.Second)},
		{ID: "a1", Role: "assistant", Kind: proto.KindText, Text: "Still running...", TS: now.Add(-2 * time.Second)},
	}
	if NativeTurnEndClosed(agyRow, openWithReply) {
		t.Fatal("agy open turn with assistant text but no agy_turn_end must not be treated as closed")
	}
	if AgyErrorTurnClosed(agyRow, openWithReply, "", now) {
		t.Fatal("agy open turn without TurnError must not pass AgyErrorTurnClosed")
	}
	apiErr := `API Error: 400 {"type":"error","error":{"type":"invalid_request_error","message":"prompt is too long"}}`
	errItems := []proto.Item{
		{ID: "s0#0", Role: "user", Kind: proto.KindText, Text: "Run suite", TS: now.Add(-5 * time.Second)},
		{ID: "s1#0", Role: "assistant", Kind: proto.KindText, Text: "Working", TS: now.Add(-4 * time.Second)},
		{ID: "s1#1", Role: "assistant", Kind: proto.KindToolUse, Text: "run_command", TS: now.Add(-4 * time.Second)},
		{ID: "s2#0", Role: "assistant", Kind: proto.KindText, Text: apiErr, TS: now.Add(-3 * time.Second)},
	}
	errRow := proto.Session{Agent: "agy", Status: proto.StatusDone, State: proto.StateIdle, TurnError: apiErr}
	if !AgyErrorTurnClosed(errRow, errItems, apiErr, now) {
		t.Fatal("agy turn ending in matching model error text must pass AgyErrorTurnClosed")
	}
	errRowWorking := errRow
	errRowWorking.Status = proto.StatusWorking
	if AgyErrorTurnClosed(errRowWorking, errItems, apiErr, now) {
		t.Fatal("working agy row must fail AgyErrorTurnClosed")
	}
	if AgyErrorTurnClosed(proto.Session{Agent: "claude", Status: proto.StatusDone, TurnError: apiErr}, errItems, apiErr, now) {
		t.Fatal("claude row must not use AgyErrorTurnClosed fallback")
	}
	errThenTool := append(append([]proto.Item(nil), errItems...), proto.Item{ID: "s3#0", Role: "assistant", Kind: proto.KindToolUse, Text: "run_command", TS: now})
	if AgyErrorTurnClosed(errRow, errThenTool, apiErr, now) {
		t.Fatal("agy row with tool call after error must fail AgyErrorTurnClosed")
	}
	echoedErr := []proto.Item{
		{ID: "s4#0", Role: "user", Kind: proto.KindText, Text: "Retry", TS: now.Add(-2 * time.Second)},
		{ID: "s5#0", Role: "assistant", Kind: proto.KindText, Text: "The last run failed with " + apiErr + " - retrying", TS: now.Add(-time.Second)},
	}
	if AgyErrorTurnClosed(errRow, echoedErr, apiErr, now) {
		t.Fatal("agy open turn echoing stale error mid-sentence must fail AgyErrorTurnClosed")
	}
	fragErr := []proto.Item{
		{ID: "s4#0", Role: "user", Kind: proto.KindText, Text: "Retry", TS: now.Add(-2 * time.Second)},
		{ID: "s5#0", Role: "assistant", Kind: proto.KindText, Text: "prompt is too long", TS: now.Add(-time.Second)},
	}
	if AgyErrorTurnClosed(errRow, fragErr, apiErr, now) {
		t.Fatal("agy open turn matching only an error fragment must fail AgyErrorTurnClosed")
	}
	rawErrItems := []proto.Item{
		{ID: "s0#0", Role: "user", Kind: proto.KindText, Text: "Run", TS: now.Add(-2 * time.Second)},
		{ID: "s1#0", Role: "assistant", Kind: proto.KindText, Text: "API Error: Boom", TS: now.Add(-time.Second)},
	}
	if !AgyErrorTurnClosed(proto.Session{Agent: "agy", Status: proto.StatusDone, State: proto.StateIdle, TurnError: "Boom"}, rawErrItems, "Boom", now) {
		t.Fatal("agy error with API Error: prefix must pass AgyErrorTurnClosed")
	}
	if HasTurnDurationItem(openWithReply) {
		t.Fatal("openWithReply should not report HasTurnDurationItem")
	}
	closedAgy := append(append([]proto.Item(nil), openWithReply...), proto.Item{
		ID: "e1#turn_duration", Role: "system", Kind: "turn_duration", TS: now,
		TurnDuration: &proto.TurnDuration{Source: "agy_turn_end", ParentUUID: "a1", UserItemID: "u1"},
	})
	if !NativeTurnEndClosed(agyRow, closedAgy) || !HasTurnDurationItem(closedAgy) {
		t.Fatal("closed agy turn with agy_turn_end must report closed and HasTurnDurationItem")
	}
	openRound2 := append(append([]proto.Item(nil), closedAgy...), proto.Item{
		ID: "u2", Role: "user", Kind: proto.KindText, Text: "Next step", TS: now.Add(time.Second),
	})
	if !HasTurnDurationItem(openRound2) || NativeTurnEndClosed(proto.Session{Agent: "future", Status: proto.StatusDone}, openRound2) {
		t.Fatal("runtime with prior turn_duration and open follow-up turn must report HasTurnDurationItem=true, NativeTurnEndClosed=false")
	}
}

func TestShippedRuntimesClassifiedAndUnheardPeerSettled(t *testing.T) {
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	checkIntegrationsDir := func(t *testing.T, root string) {
		t.Helper()
		agentsOf := map[string][]string{
			"antigravity":    {"agy", "antigravity-desktop"},
			"cursor-cli":     {"cursor"},
			"dsh":            {"dsh"},
			"grok":           {"grok"},
			"hermes":         {"hermes"},
			"kiro":           {"kiro"},
			"managed-agents": {"managed-agents"},
			"omp":            {"omp"},
			"opencode":       {"opencode"},
			"paseo":          {"paseo"},
			"pi":             {"pi"},
			"traex":          {"traex"},
		}
		notRuntimes := map[string]bool{"claude-code-plugin": true, "guacamole-rdp": true, "runtime-sdk": true, "runtime-sdk-go": true, "codex-sdk-go": true}
		entries, err := os.ReadDir(root)
		if err != nil {
			t.Fatalf("read integrations dir %s: %v", root, err)
		}
		for _, e := range entries {
			name := e.Name()
			if strings.HasPrefix(name, ".") || name == "node_modules" || notRuntimes[name] {
				continue
			}
			info, err := os.Stat(filepath.Join(root, name))
			if err != nil || !info.IsDir() {
				continue
			}
			ids, ok := agentsOf[name]
			if !ok {
				t.Errorf("integrations/%s is not mapped to agent IDs in runtime classification guard", name)
				continue
			}
			for _, id := range ids {
				row := proto.Session{Agent: id}
				if !WritesNativeTurnEnd(row) && !KnownNoNativeTurnEnd(row) {
					t.Errorf("integrations/%s agent %q must be classified in WritesNativeTurnEnd or KnownNoNativeTurnEnd", name, id)
				}
			}
		}
	}
	checkIntegrationsDir(t, filepath.Join("..", "..", "..", "..", "..", "integrations"))
	for _, agent := range []string{"claude", "codex", "traex"} {
		row := proto.Session{Agent: agent}
		if !WritesNativeTurnEnd(row) && !KnownNoNativeTurnEnd(row) {
			t.Errorf("built-in runtime %q must be classified in WritesNativeTurnEnd or KnownNoNativeTurnEnd", agent)
		}
	}
	if KnownNoNativeTurnEnd(proto.Session{Agent: "PI"}) || WritesNativeTurnEnd(proto.Session{Agent: "AGY"}) {
		t.Fatal("WritesNativeTurnEnd and KnownNoNativeTurnEnd must both match exact lowercase names consistently")
	}

	replyOnly := []proto.Item{
		{ID: "u1", Role: "user", Kind: proto.KindText, Text: "Write docs", TS: now.Add(-10 * time.Second)},
		{ID: "a1", Role: "assistant", Kind: proto.KindText, Text: "Done.", TS: now.Add(-5 * time.Second)},
	}
	for _, agent := range []string{"antigravity-desktop", "dsh", "managed-agents", "custom-managed-runtime"} {
		for _, status := range []string{proto.StatusIdle, proto.StatusDone} {
			skip, closed := UnheardPeerSettled(proto.Session{Agent: agent, Status: status}, nil, replyOnly, true, "", now)
			if !skip || !closed {
				t.Errorf("agent %q status=%q readable reply-only without turn_duration = (%v, %v), want (true, true)", agent, status, skip, closed)
			}
		}
	}
	if skip, closed := UnheardPeerSettled(proto.Session{Agent: "antigravity-desktop", Launcher: "antigravity-desktop", Status: proto.StatusIdle}, nil, nil, false, "", now); !skip || !closed {
		t.Fatalf("unreadable antigravity-desktop runtime = (%v, %v), want (true, true)", skip, closed)
	}
	if skip, closed := UnheardPeerSettled(proto.Session{Agent: "future_native", Status: proto.StatusIdle}, nil, nil, false, "", now); skip || closed {
		t.Fatalf("unreadable unknown runtime = (%v, %v), want (false, false)", skip, closed)
	}
}

func TestAnnotateInterruptedReply(t *testing.T) {
	if got := AnnotateInterruptedReply("All tests pass. Running lint.", false); !strings.Contains(got, "interrupted") || !strings.Contains(got, "All tests pass. Running lint.") {
		t.Fatalf("AnnotateInterruptedReply(live) = %q, want interrupted marker + original text", got)
	}
	if got := AnnotateInterruptedReply("", false); !strings.Contains(got, "interrupted") {
		t.Fatalf("AnnotateInterruptedReply(live empty) = %q, want interrupted marker", got)
	}
	if got := AnnotateInterruptedReply("partial", true); got != AnnotateAbortedSubagentReply("partial") {
		t.Fatalf("AnnotateInterruptedReply(stoppedChild=true) = %q, want %q", got, AnnotateAbortedSubagentReply("partial"))
	}
}

func TestTurnEndInterruptedCancelledTool(t *testing.T) {
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	toolUse := proto.Item{ID: "t1", Role: "assistant", Kind: proto.KindToolUse, Text: "run_command", TS: now.Add(-4 * time.Second)}
	cancelled := []proto.Item{
		{ID: "u1", Role: "user", Kind: proto.KindText, Text: "Run suite", TS: now.Add(-5 * time.Second)},
		toolUse,
		{ID: "n1", Role: "system", Kind: proto.KindNotice, Text: "已中断", TS: now.Add(-3 * time.Second)}, // i18n-ignore: transcript.InterruptedNotice
	}
	if !TurnEndInterrupted(cancelled) || !NativeTurnEndClosed(proto.Session{Agent: "agy"}, cancelled) {
		t.Fatal("cancelled tool ending with InterruptedNotice must report TurnEndInterrupted and NativeTurnEndClosed")
	}
	if TurnEndInterrupted(cancelled[:2]) {
		t.Fatal("open tool call without InterruptedNotice must not report TurnEndInterrupted")
	}
	resumedTool := append(append([]proto.Item(nil), cancelled...), proto.Item{ID: "t2", Role: "assistant", Kind: proto.KindToolUse, Text: "run_command", TS: now})
	if TurnEndInterrupted(resumedTool) || NativeTurnEndClosed(proto.Session{Agent: "agy"}, resumedTool) {
		t.Fatal("new tool call after earlier InterruptedNotice must not report closed or interrupted")
	}
}

func TestDistinctActiveAgentCount(t *testing.T) {
	type link struct {
		m, s   string
		active bool
	}
	links := []link{
		{m: "box", s: "s1", active: true},
		{m: "box", s: "s1", active: true},
		{m: "box", s: "s2", active: false},
		{m: "box", s: "", active: true},
	}
	if got := DistinctActiveAgentCount(len(links), func(i int) (string, string, bool) {
		return links[i].m, links[i].s, links[i].active
	}); got != 1 {
		t.Fatalf("DistinctActiveAgentCount(alias dup + inactive) = %d, want 1", got)
	}
	sessions := []proto.Session{
		{MachineID: "box", SessionID: "s1"},
		{MachineID: "box", SessionID: "s1"},
		{MachineID: "mac", SessionID: "s1"},
	}
	if got := DistinctSessionCount(sessions); got != 2 {
		t.Fatalf("DistinctSessionCount = %d, want 2", got)
	}
}

func TestDeferredStartPreservesNewSettleTimer(t *testing.T) {
	var timers SettleTimers[string]
	defer timers.Stop()
	start := time.Now()
	arm := func(end time.Time) {
		timers.Arm(t.Context(), "agent", end, end.Add(time.Hour), time.Hour, nil, func(context.Context, string) {
			t.Error("unexpected settle callback")
		})
	}
	arm(start.Add(-time.Second))
	timers.CancelBefore("agent", start)
	if _, _, _, ok := timers.Lookup("agent"); ok {
		t.Fatal("the previous turn's timer survived a new start")
	}
	// A deferred start has just seen an empty slot. Its turn ends before it can cancel.
	for _, end := range []time.Time{start, start.Add(time.Second)} {
		arm(end)
		timers.CancelBefore("agent", start)
		if _, got, _, ok := timers.Lookup("agent"); !ok || !got.Equal(end) {
			t.Fatalf("lost the settle timer for the turn ending at %v", end)
		}
	}
	timers.Cancel("agent")
	if _, _, _, ok := timers.Lookup("agent"); ok {
		t.Fatal("unconditional cancellation left a pending timer")
	}
}

func TestStoppableTimerDisarmsAndDrainsWithoutRace(t *testing.T) {
	var tm StoppableTimer
	entered, release := make(chan struct{}), make(chan struct{})
	firedAfterStop := make(chan struct{}, 1)
	if !tm.Arm(time.Millisecond, func() {
		close(entered)
		<-release
		if tm.Replace(time.Millisecond, func() { firedAfterStop <- struct{}{} }) {
			t.Error("Replace armed after Stop")
		}
	}) {
		t.Fatal("Arm failed before Stop")
	}
	<-entered
	tm.Stop()
	waited := make(chan struct{})
	go func() { tm.Wait(); close(waited) }()
	if tm.Arm(time.Millisecond, func() { firedAfterStop <- struct{}{} }) {
		t.Fatal("Arm succeeded after Stop")
	}
	close(release)
	<-waited
	select {
	case <-firedAfterStop:
		t.Fatal("callback fired after Stop")
	default:
	}
}

// What settles a task's Agent with background commands left (#16418): stalled ones alone always; after a done
// report in the round under way, ones that only wait, were moved from the foreground or stalled. Never a command
// still at work, a subagent, a workflow, a Monitor, a question, or the Agent's own turn going on.
func TestTaskAgentSettledWithLeftOverShells(t *testing.T) {
	stalled := proto.UnixTime32Of(time.Now().Add(-5 * time.Minute))
	moved := proto.BackgroundTask{ID: "b1", Kind: "shell", MovedFromForeground: true}
	started := proto.BackgroundTask{ID: "b2", Kind: "shell"}
	bg := func(state string, tasks ...proto.BackgroundTask) proto.Session {
		return proto.Session{Status: proto.StatusDone, State: state, BackgroundWorking: state == proto.StateWorking, Background: tasks}
	}
	with := func(c proto.Session, f func(*proto.Session)) proto.Session { f(&c); return c }
	for _, tc := range []struct {
		name           string
		c              proto.Session
		plain, onEarly bool // settled without a done report, and with one
	}{
		{"nothing left", bg(proto.StateUnread), true, true},
		{"daemon only", bg(proto.StateUnread, proto.BackgroundTask{Kind: "shell", Daemon: true}), true, true},
		{"stalled shell, downgraded", with(bg(proto.StateUnread, started), func(c *proto.Session) { c.BackgroundStalledSince = stalled }), true, true},
		{"stalled shell, raw row", with(bg("", started), func(c *proto.Session) { c.BackgroundStalledSince = stalled }), true, true},
		{"a running shell", bg(proto.StateWorking, started), false, false},
		{"a moved shell", bg(proto.StateWorking, moved), false, true},
		{"a waiting shell", with(bg(proto.StateWorking, started), func(c *proto.Session) { c.BackgroundWaiting = true }), false, true},
		{"a moved shell beside a running one", bg(proto.StateWorking, moved, started), false, false},
		{"a moved shell beside a Monitor", bg(proto.StateWorking, moved, proto.BackgroundTask{ID: "m1", Kind: "monitor"}), false, false},
		{"a stalled shell beside a subagent", with(bg(proto.StateWorking, moved, proto.BackgroundTask{ID: "a1", Kind: "agent"}),
			func(c *proto.Session) { c.BackgroundStalledSince = stalled }), false, false},
		{"a moved shell and a running workflow", with(bg(proto.StateWorking, moved), func(c *proto.Session) {
			c.Workflows = []proto.Workflow{{TaskID: "w1", Running: true, Status: proto.WorkflowRunning}}
		}), false, false},
		{"its own turn working", with(bg(proto.StateWorking, moved), func(c *proto.Session) {
			c.BackgroundWorking, c.BackgroundStalledSince = false, stalled
		}), false, false},
		{"a question waits", with(bg(proto.StateUnread, started), func(c *proto.Session) {
			c.BackgroundStalledSince, c.PendingInteractions = stalled, 1
		}), false, false},
		{"needs you", with(bg(proto.StateNeedsYou, moved), func(c *proto.Session) { c.BackgroundStalledSince = stalled }), false, false},
		{"turn going on", with(bg(proto.StateWorking, moved), func(c *proto.Session) { c.Status = proto.StatusWorking }), false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := AgentSettled(tc.c, false, time.Time{}, false); got != tc.plain {
				t.Errorf("without a done report: settled %v, want %v", got, tc.plain)
			}
			if got := AgentSettled(tc.c, true, time.Time{}, false); got != tc.onEarly {
				t.Errorf("after a done report: settled %v, want %v", got, tc.onEarly)
			}
		})
	}
}

// A rule may refuse a task's Agent something in the middle of its turn. Persona says so there, and the turn stays the task's.
func TestTaskTurnSourceKeepsATurnWithARefusal(t *testing.T) {
	own := func(proto.Item, *proto.MessageSource) bool { return false }
	refused := proto.Item{ID: "u1#0", Seq: 1, Role: "system", Kind: proto.KindNotice, Text: transcript.RefusedNotice}
	if from, src := TaskTurnSource("Lead", []proto.Item{refused}, own); from != "" || src != "" {
		t.Errorf("the turn is (%q, %q)", from, src)
	}
	words := proto.Item{ID: "u1#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: prompts.RenderRefusedByPersona("Read only."), From: "OtherAgent"}
	if _, src := TaskTurnSource("Lead", []proto.Item{words}, own); src != "peer" {
		t.Errorf("another Agent's message with the same words: %q", src)
	}
}

func TestTaskTurnSourcePictures(t *testing.T) {
	own := func(proto.Item, *proto.MessageSource) bool { return false }
	pic := func(from string, src *proto.MessageSource, inj *proto.Injected) proto.Item {
		return proto.Item{ID: "p1#0", Seq: 1, Role: "user", Kind: proto.KindImage, From: from, Source: src, Injected: inj,
			Image: &proto.Image{Mime: "image/png", Lazy: true}}
	}
	if from, src := TaskTurnSource("Lead", []proto.Item{pic("", nil, nil)}, own); from != "" || src != "" {
		t.Fatalf("owner picture = (%q, %q), want empty", from, src)
	}
	if from, src := TaskTurnSource("Lead", []proto.Item{pic("OtherAgent", nil, nil)}, own); from != "OtherAgent" || src != "peer" {
		t.Fatalf("peer picture = (%q, %q), want (OtherAgent, peer)", from, src)
	}
	if from, src := TaskTurnSource("Lead", []proto.Item{pic("", &proto.MessageSource{Kind: proto.SourceConversation, ConversationID: "conv-side"}, nil)}, own); from != "conv-side" || src != "side-conversation" {
		t.Fatalf("side-conversation picture = (%q, %q), want (conv-side, side-conversation)", from, src)
	}
	if _, src := TaskTurnSource("Lead", []proto.Item{pic("", nil, &proto.Injected{Kind: proto.InjectedSystem})}, own); src != "injected" {
		t.Fatalf("injected picture source = %q, want injected", src)
	}
	toolImg := pic("OtherAgent", nil, nil)
	toolImg.ToolUseID = "call-1"
	if from, src := TaskTurnSource("Lead", []proto.Item{toolImg}, own); from != "" || src != "" {
		t.Fatalf("tool-result image = (%q, %q), want empty", from, src)
	}
}

func TestAllStoppedSummaryChildWakeAt(t *testing.T) {
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	const after = 30 * time.Minute
	old := now.Add(-60 * time.Minute)
	future := now.Add(time.Hour)
	keyAt := func(machine, sid string, at time.Time) string {
		return machine + "/" + sid + "@" + at.UTC().Format(time.RFC3339Nano)
	}
	member := func(machine, sid string, updated time.Time) proto.Session {
		return proto.Session{
			MachineID: machine,
			SessionID: sid,
			Status:    proto.StatusDone,
			State:     proto.StateIdle,
			UpdatedAt: updated,
			LastText:  "waiting on child",
		}
	}
	runningChild := func(machine, sid, parent, root string, updated time.Time) proto.Session {
		return proto.Session{
			MachineID:       machine,
			SessionID:       sid,
			ParentSessionID: parent,
			RootSessionID:   root,
			Status:          proto.StatusWorking,
			State:           proto.StateWorking,
			UpdatedAt:       updated,
		}
	}

	type testCase struct {
		name        string
		members     map[[2]string]proto.Session
		sessions    []proto.Session
		wantOK      bool
		wantMinutes int
		wantKey     string
	}
	baseMembers := func() map[[2]string]proto.Session {
		return map[[2]string]proto.Session{
			{"box-a", "parent-1"}: member("box-a", "parent-1", old),
		}
	}
	withWork := func(s proto.Session, w *proto.WorkState) proto.Session {
		s.Work = w
		return s
	}

	cases := []testCase{
		{
			name:    "quiet 60m member and child with child wake just reached suppresses alert",
			members: baseMembers(),
			sessions: []proto.Session{
				withWork(runningChild("box-a", "child-1", "parent-1", "", old), &proto.WorkState{WakeAt: now}),
			},
			wantOK: false,
		},
		{
			name:    "child wake overdue 29m59.999s suppresses alert",
			members: baseMembers(),
			sessions: []proto.Session{
				withWork(runningChild("box-a", "child-1", "parent-1", "", old), &proto.WorkState{WakeAt: now.Add(-after + time.Millisecond)}),
			},
			wantOK: false,
		},
		{
			name:    "child wake overdue exactly 30m alerts with wake timestamp and 30 minutes",
			members: baseMembers(),
			sessions: []proto.Session{
				withWork(runningChild("box-a", "child-1", "parent-1", "", old), &proto.WorkState{WakeAt: now.Add(-after)}),
			},
			wantOK:      true,
			wantMinutes: 30,
			wantKey:     keyAt("box-a", "parent-1", now.Add(-after)),
		},
		{
			name:    "expired child wake later than latest activity advances effective time",
			members: baseMembers(),
			sessions: []proto.Session{
				withWork(runningChild("box-a", "child-1", "parent-1", "", now.Add(-55*time.Minute)), &proto.WorkState{WakeAt: now.Add(-40 * time.Minute)}),
			},
			wantOK:      true,
			wantMinutes: 40,
			wantKey:     keyAt("box-a", "parent-1", now.Add(-40*time.Minute)),
		},
		{
			name:    "expired child wake earlier than latest activity keeps latest activity time",
			members: baseMembers(),
			sessions: []proto.Session{
				withWork(runningChild("box-a", "child-1", "parent-1", "", now.Add(-40*time.Minute)), &proto.WorkState{WakeAt: now.Add(-50 * time.Minute)}),
			},
			wantOK:      true,
			wantMinutes: 40,
			wantKey:     keyAt("box-a", "parent-1", now.Add(-40*time.Minute)),
		},
		{
			name:    "future child wake suppresses alert",
			members: baseMembers(),
			sessions: []proto.Session{
				withWork(runningChild("box-a", "child-1", "parent-1", "", old), &proto.WorkState{WakeAt: now.Add(time.Millisecond)}),
			},
			wantOK: false,
		},
		{
			name:    "child with nil Work uses activity timestamp",
			members: baseMembers(),
			sessions: []proto.Session{
				runningChild("box-a", "child-1", "parent-1", "", now.Add(-45*time.Minute)),
			},
			wantOK:      true,
			wantMinutes: 45,
			wantKey:     keyAt("box-a", "parent-1", now.Add(-45*time.Minute)),
		},
		{
			name:    "child with zero WakeAt uses activity timestamp",
			members: baseMembers(),
			sessions: []proto.Session{
				withWork(runningChild("box-a", "child-1", "parent-1", "", now.Add(-45*time.Minute)), &proto.WorkState{}),
			},
			wantOK:      true,
			wantMinutes: 45,
			wantKey:     keyAt("box-a", "parent-1", now.Add(-45*time.Minute)),
		},
		{
			name:    "child with expired wake only and missing activity timestamp keeps unknown-age veto",
			members: baseMembers(),
			sessions: []proto.Session{
				withWork(runningChild("box-a", "child-1", "parent-1", "", time.Time{}), &proto.WorkState{WakeAt: now.Add(-45 * time.Minute)}),
			},
			wantOK: false,
		},
		{
			name:    "shell child with expired wake only and zero timestamps keeps unknown-age veto",
			members: baseMembers(),
			sessions: []proto.Session{
				{
					MachineID:       "box-a",
					SessionID:       "child-shell-zero",
					ParentSessionID: "parent-1",
					Status:          proto.StatusDone,
					State:           proto.StateIdle,
					Background:      []proto.BackgroundTask{{Kind: "shell"}},
					Work:            &proto.WorkState{WakeAt: now.Add(-45 * time.Minute)},
				},
			},
			wantOK: false,
		},
		{
			name:    "same-machine ParentSessionID expired wake suppresses within window",
			members: baseMembers(),
			sessions: []proto.Session{
				withWork(runningChild("box-a", "child-p", "parent-1", "", old), &proto.WorkState{WakeAt: now.Add(-15 * time.Minute)}),
			},
			wantOK: false,
		},
		{
			name:    "same-machine RootSessionID expired wake suppresses within window",
			members: baseMembers(),
			sessions: []proto.Session{
				withWork(runningChild("box-a", "child-r", "intermediate-1", "parent-1", old), &proto.WorkState{WakeAt: now.Add(-15 * time.Minute)}),
			},
			wantOK: false,
		},
		{
			name:    "same-machine RootSessionID expired wake at 35m updates key and minutes",
			members: baseMembers(),
			sessions: []proto.Session{
				withWork(runningChild("box-a", "child-r", "intermediate-1", "parent-1", old), &proto.WorkState{WakeAt: now.Add(-35 * time.Minute)}),
			},
			wantOK:      true,
			wantMinutes: 35,
			wantKey:     keyAt("box-a", "parent-1", now.Add(-35*time.Minute)),
		},
		{
			name:    "cross-machine child with matching parent and root session IDs is isolated",
			members: baseMembers(),
			sessions: []proto.Session{
				withWork(runningChild("box-b", "child-other", "parent-1", "parent-1", now.Add(-5*time.Minute)), &proto.WorkState{WakeAt: now}),
				withWork(runningChild("box-c", "child-future", "parent-1", "parent-1", old), &proto.WorkState{WakeAt: future}),
			},
			wantOK:      true,
			wantMinutes: 60,
			wantKey:     keyAt("box-a", "parent-1", old),
		},
		{
			name: "idle root-linked child advances only the same-machine member",
			members: map[[2]string]proto.Session{
				{"box-a", "shared"}: member("box-a", "shared", old),
				{"box-b", "shared"}: member("box-b", "shared", now.Add(-35*time.Minute)),
			},
			sessions: []proto.Session{
				{
					MachineID: "box-a", SessionID: "child", ParentSessionID: "middle", RootSessionID: "shared",
					State: proto.StateIdle, Status: proto.StatusIdle, Work: &proto.WorkState{WakeAt: now.Add(-40 * time.Minute)},
				},
				{
					MachineID: "box-a", SessionID: "unrelated", ParentSessionID: "other", RootSessionID: "other",
					State: proto.StateIdle, Status: proto.StatusDone, Work: &proto.WorkState{WakeAt: now},
				},
				{
					MachineID: "box-c", SessionID: "child", ParentSessionID: "shared", RootSessionID: "shared",
					State: proto.StateIdle, Status: proto.StatusDone, Work: &proto.WorkState{WakeAt: now},
				},
			},
			wantOK:      true,
			wantMinutes: 35,
			wantKey:     keyAt("box-a", "shared", now.Add(-40*time.Minute)) + "|" + keyAt("box-b", "shared", now.Add(-35*time.Minute)),
		},
		{
			name: "cross-machine members with identical session IDs keep independent effective times",
			members: map[[2]string]proto.Session{
				{"box-a", "shared-1"}: member("box-a", "shared-1", old),
				{"box-b", "shared-1"}: member("box-b", "shared-1", old),
			},
			sessions: []proto.Session{
				withWork(runningChild("box-b", "child-b", "shared-1", "", old), &proto.WorkState{WakeAt: now.Add(-35 * time.Minute)}),
			},
			wantOK:      true,
			wantMinutes: 35,
			wantKey:     keyAt("box-a", "shared-1", old) + "|" + keyAt("box-b", "shared-1", now.Add(-35*time.Minute)),
		},
		{
			name:    "child with future monitor suppresses alert even when wake is overdue",
			members: baseMembers(),
			sessions: []proto.Session{
				{
					MachineID:       "box-a",
					SessionID:       "child-mon",
					ParentSessionID: "parent-1",
					Status:          proto.StatusDone,
					State:           proto.StateIdle,
					UpdatedAt:       old,
					Background:      []proto.BackgroundTask{{Kind: "monitor", StartedAt: old, ExpiresAt: &future}},
					Work:            &proto.WorkState{WakeAt: now.Add(-40 * time.Minute)},
				},
			},
			wantOK: false,
		},
		{
			name:    "child with running workflow with recent activity suppresses alert",
			members: baseMembers(),
			sessions: []proto.Session{
				{
					MachineID:       "box-a",
					SessionID:       "child-wf",
					ParentSessionID: "parent-1",
					Status:          proto.StatusDone,
					State:           proto.StateIdle,
					UpdatedAt:       old,
					Workflows: []proto.Workflow{{
						Running:   true,
						StartedAt: old,
						Agents:    []proto.WorkflowAgent{{Running: true, UpdatedAt: now.Add(-10 * time.Minute)}},
					}},
					Work: &proto.WorkState{WakeAt: now.Add(-40 * time.Minute)},
				},
			},
			wantOK: false,
		},
		{
			name:    "child with silent running workflow respects overdue child wake",
			members: baseMembers(),
			sessions: []proto.Session{
				{
					MachineID:     "box-a",
					SessionID:     "child-wf-quiet",
					RootSessionID: "parent-1",
					Status:        proto.StatusDone,
					State:         proto.StateIdle,
					UpdatedAt:     old,
					Workflows:     []proto.Workflow{{Running: true, StartedAt: old, UpdatedAt: old}},
					Work:          &proto.WorkState{WakeAt: now.Add(-35 * time.Minute)},
				},
			},
			wantOK:      true,
			wantMinutes: 35,
			wantKey:     keyAt("box-a", "parent-1", now.Add(-35*time.Minute)),
		},
		{
			name:    "child with active subagent suppresses alert even when wake is overdue",
			members: baseMembers(),
			sessions: []proto.Session{
				{
					MachineID:       "box-a",
					SessionID:       "child-sub",
					ParentSessionID: "parent-1",
					Status:          proto.StatusDone,
					State:           proto.StateIdle,
					UpdatedAt:       old,
					Subagents:       []proto.Subagent{{Running: true, StartedAt: old, UpdatedAt: now.Add(-10 * time.Minute)}},
					Work:            &proto.WorkState{WakeAt: now.Add(-40 * time.Minute)},
				},
			},
			wantOK: false,
		},
		{
			name: "formal member old shell at exactly 30m must alert",
			members: map[[2]string]proto.Session{
				{"box-a", "parent-1"}: {
					MachineID:         "box-a",
					SessionID:         "parent-1",
					Status:            proto.StatusDone,
					State:             proto.StateWorking,
					BackgroundWorking: true,
					UpdatedAt:         old,
					Background:        []proto.BackgroundTask{{Kind: "shell", StartedAt: now.Add(-after)}},
				},
			},
			wantOK:      true,
			wantMinutes: 30,
			wantKey:     keyAt("box-a", "parent-1", now.Add(-after)),
		},
		{
			name:    "child old shell at exactly 30m must alert",
			members: baseMembers(),
			sessions: []proto.Session{
				{
					MachineID:         "box-a",
					SessionID:         "child-shell-30m",
					ParentSessionID:   "parent-1",
					Status:            proto.StatusDone,
					State:             proto.StateWorking,
					BackgroundWorking: true,
					UpdatedAt:         old,
					Background:        []proto.BackgroundTask{{Kind: "shell", StartedAt: now.Add(-after)}},
					Work:              &proto.WorkState{WakeAt: now.Add(-45 * time.Minute)},
				},
			},
			wantOK:      true,
			wantMinutes: 30,
			wantKey:     keyAt("box-a", "parent-1", now.Add(-after)),
		},
		{
			name:    "child old shell at 60m with expired wake at 30m must alert at 30m",
			members: baseMembers(),
			sessions: []proto.Session{
				{
					MachineID:         "box-a",
					SessionID:         "child-shell-wake-30m",
					ParentSessionID:   "parent-1",
					Status:            proto.StatusDone,
					State:             proto.StateWorking,
					BackgroundWorking: true,
					UpdatedAt:         old,
					Background:        []proto.BackgroundTask{{Kind: "shell", StartedAt: old}},
					Work:              &proto.WorkState{WakeAt: now.Add(-after)},
				},
			},
			wantOK:      true,
			wantMinutes: 30,
			wantKey:     keyAt("box-a", "parent-1", now.Add(-after)),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			key, _, minutes, ok := AllStoppedSummary(tc.members, tc.sessions, now, after, "", nil)
			if ok != tc.wantOK {
				t.Fatalf("AllStoppedSummary() ok = %v (key=%q, minutes=%d), want %v", ok, key, minutes, tc.wantOK)
			}
			if !tc.wantOK {
				return
			}
			if minutes != tc.wantMinutes {
				t.Fatalf("AllStoppedSummary() minutes = %d, want %d (key=%q)", minutes, tc.wantMinutes, key)
			}
			if key != tc.wantKey {
				t.Fatalf("AllStoppedSummary() key = %q, want %q", key, tc.wantKey)
			}
		})
	}
}

func TestAllStoppedSummaryIdleChildWakeAt(t *testing.T) {
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	const after = 30 * time.Minute
	old, boundary := now.Add(-time.Hour), now.Add(-after)
	var zero time.Time
	wake := func(at time.Time) *proto.WorkState { return &proto.WorkState{WakeAt: at} }
	parent := proto.Session{MachineID: "box", SessionID: "parent", Status: proto.StatusDone, State: proto.StateIdle, UpdatedAt: old}
	members := map[[2]string]proto.Session{{"box", "parent"}: parent}

	for _, tc := range []struct {
		name      string
		updated   time.Time
		work      *proto.WorkState
		wantSince time.Time // zero means the whole summary is suppressed
	}{
		{"just due", old, wake(now), zero},
		{"one millisecond short", old, wake(boundary.Add(time.Millisecond)), zero},
		{"exactly thirty minutes", old, wake(boundary), boundary},
		{"wake before parent", zero, wake(old.Add(-time.Minute)), old},
		{"wake after parent", old, wake(boundary.Add(-time.Millisecond)), boundary.Add(-time.Millisecond)},
		{"recent update after wake", now, wake(boundary), zero},
		{"quiet update after wake", boundary, wake(old), boundary},
		{"only wake just due", zero, wake(now), zero},
		{"only wake fully overdue", zero, wake(boundary), boundary},
		{"future wake", old, wake(now.Add(time.Millisecond)), zero},
		{"no work", now, nil, old},
		{"zero wake", now, &proto.WorkState{TurnAt: now}, old},
	} {
		t.Run(tc.name, func(t *testing.T) {
			child := proto.Session{
				MachineID: "box", SessionID: "child", ParentSessionID: "parent",
				Status: proto.StatusDone, State: proto.StateIdle, UpdatedAt: tc.updated, Work: tc.work,
			}
			key, detail, minutes, ok := AllStoppedSummary(members, []proto.Session{child}, now, after, "", nil)
			if tc.wantSince.IsZero() {
				if ok || key != "" || detail != "" || minutes != 0 {
					t.Fatalf("expected suppression, got (%q, %q, %d, %v)", key, detail, minutes, ok)
				}
				return
			}
			wantKey := "box/parent@" + tc.wantSince.Format(time.RFC3339Nano)
			wantMinutes := int(now.Sub(tc.wantSince) / time.Minute)
			if !ok || key != wantKey || minutes != wantMinutes {
				t.Fatalf("got (%q, %d, %v), want (%q, %d, true)", key, minutes, ok, wantKey, wantMinutes)
			}
		})
	}
}

func TestRapidAllStoppedSummaryMonotonicAlertTime(t *testing.T) {
	baseNow := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	const after = 30 * time.Minute
	machines := []string{"box-a", "box-b"}

	rapid.Check(t, func(rt *rapid.T) {
		nMembers := rapid.IntRange(1, 3).Draw(rt, "nMembers")
		membersA := make(map[[2]string]proto.Session, nMembers)
		membersB := make(map[[2]string]proto.Session, nMembers)
		mkeys := make([][2]string, 0, nMembers)

		var maxA, maxB time.Time
		updateMax := func(dst *time.Time, cand time.Time) {
			if cand.After(*dst) {
				*dst = cand
			}
		}

		for i := range nMembers {
			m := rapid.SampledFrom(machines).Draw(rt, fmt.Sprintf("m%d", i))
			sid := fmt.Sprintf("member-%d", i)
			k := [2]string{m, sid}
			mkeys = append(mkeys, k)

			ageA := time.Duration(rapid.IntRange(1, 120).Draw(rt, fmt.Sprintf("mAgeA_%d", i))) * time.Minute
			adv := time.Duration(rapid.IntRange(0, int(ageA/time.Minute)).Draw(rt, fmt.Sprintf("mAdv_%d", i))) * time.Minute
			tA := baseNow.Add(-ageA)
			tB := tA.Add(adv)
			updateMax(&maxA, tA)
			updateMax(&maxB, tB)

			membersA[k] = proto.Session{MachineID: m, SessionID: sid, Status: proto.StatusDone, State: proto.StateIdle, UpdatedAt: tA}
			membersB[k] = proto.Session{MachineID: m, SessionID: sid, Status: proto.StatusDone, State: proto.StateIdle, UpdatedAt: tB}
		}

		nChildren := rapid.IntRange(0, 5).Draw(rt, "nChildren")
		sessionsA := make([]proto.Session, 0, nChildren)
		sessionsB := make([]proto.Session, 0, nChildren)
		for i := range nChildren {
			owner := mkeys[rapid.IntRange(0, len(mkeys)-1).Draw(rt, fmt.Sprintf("owner_%d", i))]
			useRoot := rapid.Bool().Draw(rt, fmt.Sprintf("useRoot_%d", i))
			crossMachine := rapid.Bool().Draw(rt, fmt.Sprintf("cross_%d", i))
			childMachine := owner[0]
			if crossMachine {
				childMachine = "box-other"
			}
			actAgeA := time.Duration(rapid.IntRange(1, 120).Draw(rt, fmt.Sprintf("cActA_%d", i))) * time.Minute
			actAdv := time.Duration(rapid.IntRange(0, int(actAgeA/time.Minute)).Draw(rt, fmt.Sprintf("cActAdv_%d", i))) * time.Minute
			actA := baseNow.Add(-actAgeA)
			actB := actA.Add(actAdv)

			hasWakeA := rapid.Bool().Draw(rt, fmt.Sprintf("cHasWakeA_%d", i))
			hasWakeB := hasWakeA || rapid.Bool().Draw(rt, fmt.Sprintf("cHasWakeB_%d", i))
			var wakeA, wakeB time.Time
			if hasWakeA {
				wakeAgeA := time.Duration(rapid.IntRange(0, 120).Draw(rt, fmt.Sprintf("cWakeA_%d", i))) * time.Minute
				wakeAdv := time.Duration(rapid.IntRange(0, int(wakeAgeA/time.Minute)).Draw(rt, fmt.Sprintf("cWakeAdv_%d", i))) * time.Minute
				wakeA = baseNow.Add(-wakeAgeA)
				wakeB = wakeA.Add(wakeAdv)
			} else if hasWakeB {
				wakeAgeB := time.Duration(rapid.IntRange(0, 120).Draw(rt, fmt.Sprintf("cWakeOnlyB_%d", i))) * time.Minute
				wakeB = baseNow.Add(-wakeAgeB)
			}

			makeChild := func(act, wake time.Time) proto.Session {
				c := proto.Session{
					MachineID: childMachine,
					SessionID: fmt.Sprintf("child-%d", i),
					Status:    proto.StatusWorking,
					State:     proto.StateWorking,
					UpdatedAt: act,
				}
				if useRoot {
					c.RootSessionID = owner[1]
				} else {
					c.ParentSessionID = owner[1]
				}
				if !wake.IsZero() {
					c.Work = &proto.WorkState{WakeAt: wake}
				}
				return c
			}
			sessionsA = append(sessionsA, makeChild(actA, wakeA))
			sessionsB = append(sessionsB, makeChild(actB, wakeB))

			if !crossMachine {
				effA := actA
				if !wakeA.IsZero() && wakeA.After(effA) {
					effA = wakeA
				}
				effB := actB
				if !wakeB.IsZero() && wakeB.After(effB) {
					effB = wakeB
				}
				updateMax(&maxA, effA)
				updateMax(&maxB, effB)
			}
		}

		alertA := maxA.Add(after)
		alertB := maxB.Add(after)
		if alertB.Before(alertA) {
			rt.Fatalf("constructed alertB %v < alertA %v", alertB, alertA)
		}

		for _, probe := range []time.Time{
			baseNow,
			alertA.Add(-time.Millisecond),
			alertA,
			alertB.Add(-time.Millisecond),
			alertB,
			alertB.Add(15 * time.Minute),
		} {
			if probe.Before(baseNow) {
				continue
			}
			_, _, minA, okA := AllStoppedSummary(membersA, sessionsA, probe, after, "", nil)
			_, _, minB, okB := AllStoppedSummary(membersB, sessionsB, probe, after, "", nil)
			if okB && !okA {
				rt.Fatalf("advancing known activity caused earlier alert at %v: okA=%v okB=%v", probe, okA, okB)
			}
			if okA && okB && minB > minA {
				rt.Fatalf("advancing known activity increased elapsed minutes at %v: minA=%d minB=%d", probe, minA, minB)
			}
			wantA := !probe.Before(alertA)
			wantB := !probe.Before(alertB)
			if okA != wantA || okB != wantB {
				rt.Fatalf("at %v: okA=%v (want %v) okB=%v (want %v)", probe, okA, wantA, okB, wantB)
			}
		}
	})
}

func TestRapidAllStoppedSummaryOrderIndependence(t *testing.T) {
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	const after = 30 * time.Minute
	machines := []string{"box-a", "box-b", "box-c"}

	rapid.Check(t, func(rt *rapid.T) {
		nMembers := rapid.IntRange(1, 4).Draw(rt, "nMembers")
		memberList := make([]proto.Session, 0, nMembers)
		for i := range nMembers {
			m := rapid.SampledFrom(machines).Draw(rt, fmt.Sprintf("m_%d", i))
			age := time.Duration(rapid.IntRange(20, 90).Draw(rt, fmt.Sprintf("mAge_%d", i))) * time.Minute
			s := proto.Session{
				MachineID: m,
				SessionID: fmt.Sprintf("s-%d", i),
				Status:    proto.StatusDone,
				State:     proto.StateIdle,
				UpdatedAt: now.Add(-age),
				LastText:  fmt.Sprintf("state-%d", i),
			}
			if rapid.Bool().Draw(rt, fmt.Sprintf("mHasWake_%d", i)) {
				wOffset := time.Duration(rapid.IntRange(-90, 5).Draw(rt, fmt.Sprintf("mWake_%d", i))) * time.Minute
				s.Work = &proto.WorkState{WakeAt: now.Add(wOffset)}
			}
			memberList = append(memberList, s)
		}

		nChildren := rapid.IntRange(0, 7).Draw(rt, "nChildren")
		sessions := make([]proto.Session, 0, nChildren)
		for i := range nChildren {
			owner := memberList[rapid.IntRange(0, len(memberList)-1).Draw(rt, fmt.Sprintf("cOwner_%d", i))]
			m := owner.MachineID
			if rapid.Bool().Draw(rt, fmt.Sprintf("cCross_%d", i)) {
				m = rapid.SampledFrom(machines).Draw(rt, fmt.Sprintf("cMachine_%d", i))
			}
			c := proto.Session{
				MachineID: m,
				SessionID: fmt.Sprintf("child-%d", i),
				Status:    proto.StatusDone,
				State:     proto.StateIdle,
			}
			switch rapid.IntRange(0, 2).Draw(rt, fmt.Sprintf("cLink_%d", i)) {
			case 0:
				c.ParentSessionID = owner.SessionID
			case 1:
				c.RootSessionID = owner.SessionID
			case 2:
				c.ParentSessionID = owner.SessionID
				c.RootSessionID = owner.SessionID
			}
			if rapid.Bool().Draw(rt, fmt.Sprintf("cRunning_%d", i)) {
				switch rapid.IntRange(0, 3).Draw(rt, fmt.Sprintf("cKind_%d", i)) {
				case 0:
					c.State = proto.StateWorking
					c.Status = proto.StatusWorking
				case 1:
					c.BackgroundWorking = true
					c.Background = []proto.BackgroundTask{{Kind: "shell", StartedAt: now.Add(-time.Duration(rapid.IntRange(20, 90).Draw(rt, fmt.Sprintf("cSh_%d", i))) * time.Minute)}}
				case 2:
					c.Subagents = []proto.Subagent{{Running: true, UpdatedAt: now.Add(-time.Duration(rapid.IntRange(20, 90).Draw(rt, fmt.Sprintf("cSub_%d", i))) * time.Minute)}}
				case 3:
					c.Workflows = []proto.Workflow{{Running: true, UpdatedAt: now.Add(-time.Duration(rapid.IntRange(20, 90).Draw(rt, fmt.Sprintf("cWf_%d", i))) * time.Minute)}}
				}
			}
			if rapid.Bool().Draw(rt, fmt.Sprintf("cHasUpdated_%d", i)) {
				c.UpdatedAt = now.Add(-time.Duration(rapid.IntRange(20, 90).Draw(rt, fmt.Sprintf("cUpd_%d", i))) * time.Minute)
			}
			if rapid.Bool().Draw(rt, fmt.Sprintf("cHasWake_%d", i)) {
				wOffset := time.Duration(rapid.IntRange(-90, 5).Draw(rt, fmt.Sprintf("cWake_%d", i))) * time.Minute
				c.Work = &proto.WorkState{WakeAt: now.Add(wOffset)}
			}
			sessions = append(sessions, c)
		}

		members1 := make(map[[2]string]proto.Session, len(memberList))
		for _, m := range memberList {
			members1[[2]string{m.MachineID, m.SessionID}] = m
		}
		members2 := make(map[[2]string]proto.Session, len(memberList))
		for i := len(memberList) - 1; i >= 0; i-- {
			m := memberList[i]
			members2[[2]string{m.MachineID, m.SessionID}] = m
		}

		perm := rapid.Permutation(sessions).Draw(rt, "sessionsPerm")
		k1, d1, min1, ok1 := AllStoppedSummary(members1, sessions, now, after, "extra", nil)
		k2, d2, min2, ok2 := AllStoppedSummary(members2, perm, now, after, "extra", nil)
		if ok1 != ok2 || k1 != k2 || d1 != d2 || min1 != min2 {
			rt.Fatalf("order changed result: (%q,%q,%d,%v) vs (%q,%q,%d,%v)", k1, d1, min1, ok1, k2, d2, min2, ok2)
		}
	})
}

func TestRapidAllStoppedSummarySameEffectiveTimesSameKey(t *testing.T) {
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	const after = 30 * time.Minute
	machines := []string{"box-a", "box-b"}

	rapid.Check(t, func(rt *rapid.T) {
		nMembers := rapid.IntRange(1, 3).Draw(rt, "nMembers")
		membersDirect := make(map[[2]string]proto.Session, nMembers)
		membersViaChild := make(map[[2]string]proto.Session, nMembers)
		var childSessions []proto.Session

		var latestEff time.Time
		for i := range nMembers {
			m := rapid.SampledFrom(machines).Draw(rt, fmt.Sprintf("m_%d", i))
			sid := fmt.Sprintf("sess-%d", i)
			k := [2]string{m, sid}
			effAge := time.Duration(rapid.IntRange(30, 120).Draw(rt, fmt.Sprintf("effAge_%d", i))) * time.Minute
			eff := now.Add(-effAge)
			if eff.After(latestEff) {
				latestEff = eff
			}

			membersDirect[k] = proto.Session{
				MachineID: m, SessionID: sid, Status: proto.StatusDone, State: proto.StateIdle, UpdatedAt: eff, LastText: "stopped",
			}

			// Second representation pushes the member older and reaches the exact same effective
			// timestamp through a running child's activity or a due wake on either kind of child.
			memberLag := time.Duration(rapid.IntRange(1, 60).Draw(rt, fmt.Sprintf("mLag_%d", i))) * time.Minute
			membersViaChild[k] = proto.Session{
				MachineID: m, SessionID: sid, Status: proto.StatusDone, State: proto.StateIdle, UpdatedAt: eff.Add(-memberLag), LastText: "stopped",
			}
			child := proto.Session{
				MachineID: m,
				SessionID: fmt.Sprintf("child-%d", i),
				Status:    proto.StatusWorking,
				State:     proto.StateWorking,
			}
			if rapid.Bool().Draw(rt, fmt.Sprintf("viaRoot_%d", i)) {
				child.RootSessionID = sid
			} else {
				child.ParentSessionID = sid
			}
			if rapid.Bool().Draw(rt, fmt.Sprintf("viaWake_%d", i)) {
				childLag := time.Duration(rapid.IntRange(1, 30).Draw(rt, fmt.Sprintf("cLag_%d", i))) * time.Minute
				child.UpdatedAt = eff.Add(-childLag)
				child.Work = &proto.WorkState{WakeAt: eff}
			} else {
				child.UpdatedAt = eff
				if rapid.Bool().Draw(rt, fmt.Sprintf("earlierWake_%d", i)) {
					earlierLag := time.Duration(rapid.IntRange(0, 30).Draw(rt, fmt.Sprintf("eLag_%d", i))) * time.Minute
					child.Work = &proto.WorkState{WakeAt: eff.Add(-earlierLag)}
				}
			}
			if child.Work != nil && rapid.Bool().Draw(rt, fmt.Sprintf("idle_%d", i)) {
				child.State, child.Status = proto.StateIdle, proto.StatusDone
				if child.UpdatedAt.Before(eff) && rapid.Bool().Draw(rt, fmt.Sprintf("wakeOnly_%d", i)) {
					child.UpdatedAt = time.Time{}
				}
			}
			childSessions = append(childSessions, child)

			// Add a cross-machine decoy with the same session ID that must never alter this member.
			if rapid.Bool().Draw(rt, fmt.Sprintf("decoy_%d", i)) {
				childSessions = append(childSessions, proto.Session{
					MachineID:       "box-decoy",
					SessionID:       fmt.Sprintf("decoy-%d", i),
					ParentSessionID: sid,
					RootSessionID:   sid,
					Status:          proto.StatusWorking,
					State:           proto.StateWorking,
					UpdatedAt:       now,
					Work:            &proto.WorkState{WakeAt: now.Add(time.Hour)},
				})
			}
		}

		k1, _, min1, ok1 := AllStoppedSummary(membersDirect, nil, now, after, "", nil)
		k2, _, min2, ok2 := AllStoppedSummary(membersViaChild, childSessions, now, after, "", nil)
		wantMin := int(now.Sub(latestEff).Minutes())
		if !ok1 || !ok2 {
			rt.Fatalf("both representations must alert: ok1=%v ok2=%v", ok1, ok2)
		}
		if k1 != k2 || min1 != min2 || min1 != wantMin {
			rt.Fatalf("mismatch for identical effective timestamps: (%q, %d) vs (%q, %d), want min=%d", k1, min1, k2, min2, wantMin)
		}

		// Advancing now without new activity preserves the exact dedup key while minutes grow.
		extraMin := rapid.IntRange(1, 60).Draw(rt, "extraMin")
		later := now.Add(time.Duration(extraMin) * time.Minute)
		kLater, _, minLater, okLater := AllStoppedSummary(membersViaChild, childSessions, later, after, "", nil)
		if !okLater || kLater != k2 || minLater != wantMin+extraMin {
			rt.Fatalf("elapsed tick altered dedup key: (%q, %d, %v), want key=%q min=%d", kLater, minLater, okLater, k2, wantMin+extraMin)
		}
	})
}

func TestRapidAllStoppedSummaryRearmAfterNewActivity(t *testing.T) {
	t1 := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	const after = 30 * time.Minute

	rapid.Check(t, func(rt *rapid.T) {
		nMembers := rapid.IntRange(1, 3).Draw(rt, "nMembers")
		members := make(map[[2]string]proto.Session, nMembers)
		mkeys := make([][2]string, 0, nMembers)
		effAtT1 := make(map[[2]string]time.Time, nMembers)
		for i := range nMembers {
			k := [2]string{"box-a", fmt.Sprintf("m-%d", i)}
			mkeys = append(mkeys, k)
			age := time.Duration(rapid.IntRange(30, 90).Draw(rt, fmt.Sprintf("age_%d", i))) * time.Minute
			at := t1.Add(-age)
			effAtT1[k] = at
			members[k] = proto.Session{
				MachineID: k[0], SessionID: k[1], Status: proto.StatusDone, State: proto.StateIdle, UpdatedAt: at,
			}
		}

		// Attach one running child per member, initially quiet at or before the member's timestamp.
		children := make([]proto.Session, nMembers)
		for i, k := range mkeys {
			lag := time.Duration(rapid.IntRange(0, 30).Draw(rt, fmt.Sprintf("cLag_%d", i))) * time.Minute
			c := proto.Session{
				MachineID: k[0],
				SessionID: fmt.Sprintf("child-%d", i),
				Status:    proto.StatusWorking,
				State:     proto.StateWorking,
				UpdatedAt: effAtT1[k].Add(-lag),
			}
			if rapid.Bool().Draw(rt, fmt.Sprintf("cRoot_%d", i)) {
				c.RootSessionID = k[1]
			} else {
				c.ParentSessionID = k[1]
			}
			children[i] = c
		}

		key1, _, _, ok1 := AllStoppedSummary(members, children, t1, after, "", nil)
		if !ok1 {
			rt.Fatal("initial quiet state must alert")
		}

		// Record genuine new activity (either on a member, on a child's activity, or via a child's
		// newly expired wake) strictly after that member's earlier effective timestamp.
		target := rapid.IntRange(0, nMembers-1).Draw(rt, "target")
		k := mkeys[target]
		newAt := t1.Add(time.Duration(rapid.IntRange(1, 30).Draw(rt, "newOffset")) * time.Minute)
		switch rapid.IntRange(0, 2).Draw(rt, "activitySource") {
		case 0:
			m := members[k]
			m.UpdatedAt = newAt
			members[k] = m
		case 1:
			children[target].UpdatedAt = newAt
		case 2:
			children[target].Work = &proto.WorkState{WakeAt: newAt}
			if rapid.Bool().Draw(rt, "idleAtWake") {
				children[target].State, children[target].Status = proto.StateIdle, proto.StatusDone
			}
		}

		// Before a full after-window elapses from newAt, alerting must stay suppressed.
		subDelay := time.Duration(rapid.IntRange(0, int(after/time.Millisecond)-1).Draw(rt, "subDelayMs")) * time.Millisecond
		if _, _, _, okSub := AllStoppedSummary(members, children, newAt.Add(subDelay), after, "", nil); okSub {
			rt.Fatalf("rearmed too early at newAt+%v (< %v)", subDelay, after)
		}

		// Once a full after-window elapses from newAt, alerting re-arms with a distinct dedup key.
		extra := time.Duration(rapid.IntRange(0, 30).Draw(rt, "postWindowMin")) * time.Minute
		t2 := newAt.Add(after + extra)
		key2, _, min2, ok2 := AllStoppedSummary(members, children, t2, after, "", nil)
		if !ok2 {
			rt.Fatalf("failed to rearm after full window at %v", t2)
		}
		if key2 == key1 {
			rt.Fatalf("rearmed alert reused old dedup key %q", key1)
		}
		if wantMin := int((after + extra).Minutes()); min2 != wantMin {
			rt.Fatalf("rearmed minutes = %d, want %d", min2, wantMin)
		}
	})
}
