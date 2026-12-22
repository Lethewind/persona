package taskapp

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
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

	// All agents stopped with an unreachable machine: refusal must NOT claim all agents stopped.
	wait := FormatResumedAcceptWait(len(items), func(i int) (string, string, string, bool, bool, bool, bool, proto.Session) {
		it := items[i]
		return it.machine, it.sid, it.title, it.listed, it.unreachable, it.settled, it.aw, it.row
	})
	err := StaleAcceptRefusalWithDetail("todo_1", "accepted", true, true, new(time.Now()), wait)
	if err == nil || !strings.Contains(err.Error(), "waiting to confirm agent status") || strings.Contains(err.Error(), "all agents have stopped") || !strings.Contains(err.Error(), "box-a / Codex helper") {
		t.Fatalf("unexpected refusal with unreachable machine: %v", err)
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
	}, true); !strings.Contains(got, "interrupted") || strings.Contains(got, "waiting for completion judgment") {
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
