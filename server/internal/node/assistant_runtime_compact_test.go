//go:build !node_shard || node_assistant

package node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/transcript"
)

func TestAssistantRuntimeCompaction(t *testing.T) {
	for _, test := range []struct {
		name, turnError, state string
		sawWorking             bool
	}{
		{"done", "", proto.CompactionDone, true},
		{"fast", "", proto.CompactionDone, false},
		{"failed", "Compaction failed", proto.CompactionFailed, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			n, host, push := runtimeCompactFixture(t)
			id := runtimeCompactTestID
			n.mu.Lock()
			n.ctxSent = map[string]map[string]string{id: {"snapshot": "previous context"}}
			n.mu.Unlock()
			params := map[string]any{"session_id": id}
			if _, err := nodeCall(t, n, "assistant.compact", params); err != nil {
				t.Fatal(err)
			}
			sends := host.got("session.send")
			want := map[string]any{"session_id": id, "text": "/compact", "assistant": true}
			var got map[string]any
			if len(sends) != 1 || json.Unmarshal(sends[0], &got) != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("runtime sends: %s", sends)
			}
			if began := listed(t, n)[id].Compaction; began == nil || began.State != proto.CompactionRunning || began.StartedAt.IsZero() {
				t.Fatalf("running compaction: %+v", began)
			}
			if _, err := nodeCall(t, n, "assistant.compact", params); refusalCode(err) != "compacting" {
				t.Fatalf("duplicate compaction: %v", err)
			}
			n.sweepCompactions()
			if test.sawWorking {
				push(proto.StatusWorking, 2, "")
			}
			push(proto.StatusDone, 2, test.turnError)
			waitFor(t, "compaction settled", func() bool {
				got := listed(t, n)[id].Compaction
				return got != nil && got.State == test.state && got.FinishedAt != nil && got.Error == test.turnError
			})
			n.mu.Lock()
			_, sent := n.ctxSent[id]
			n.mu.Unlock()
			if sent {
				t.Fatal("the next message would omit the context snapshot")
			}
		})
	}
}

func TestRuntimeCompactionSettlementKeepsInFlightRowClassified(t *testing.T) {
	n, companion, _ := runtimeCompactFixture(t)
	id := runtimeCompactTestID
	row, host, ok := n.runtimes.rowOf(id)
	if !ok {
		t.Fatal("missing runtime owner")
	}
	unlock := n.execution().Writes().Take(id)
	compact, err := n.startRuntimeCompactionLocked(t.Context(), host, id, true, true, false)
	unlock()
	if err != nil {
		t.Fatal(err)
	}
	row.Status = proto.StatusWorking
	row.Compaction = &proto.Compaction{State: proto.CompactionRunning, StartedAt: time.Now()}
	n.runtimes.setSessions(host, []proto.Session{row})
	if err := companion.peer.Notify("session.compaction.settled", map[string]any{"session_id": id}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-compact.done:
	case <-time.After(5 * time.Second):
		t.Fatal("compaction settlement did not arrive")
	}
	if got := listed(t, n)[id]; !got.Compaction.Running() {
		t.Fatalf("settlement relabeled the old working row: %+v", got.Compaction)
	}
	row.Compaction = nil // the next prompt starts without an intervening stopped list
	row.Rev++
	n.runtimes.setSessions(host, []proto.Session{row})
	if got := listed(t, n)[id]; got.Status != proto.StatusWorking || got.Compaction.Running() {
		t.Fatalf("ordinary work after compaction: %s, %+v", got.Status, got.Compaction)
	}
}

func TestAssistantRuntimeCompactionRefusals(t *testing.T) {
	n, host, push := runtimeCompactFixture(t)
	id := runtimeCompactTestID
	if err := n.assistantCompact(t.Context(), id, true); refusalCode(err) != "not_running" {
		t.Fatalf("only running: %v", err)
	}
	push(proto.StatusWorking, 2, "")
	if err := n.assistantCompact(t.Context(), id, false); refusalCode(err) != "busy" {
		t.Fatalf("busy: %v", err)
	}
	push(proto.StatusIdle, 3, "")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := n.assistantCompact(ctx, id, false); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled: %v", err)
	}
	if sends := host.got("session.send"); len(sends) != 0 {
		t.Fatalf("refused compaction sent input: %s", sends)
	}
	host.mu.Lock()
	host.answer = func(string, json.RawMessage) (any, error) {
		return nil, &rpc.Error{Code: "not_found", Message: "Conversation not found"}
	}
	host.mu.Unlock()
	if err := n.assistantCompact(t.Context(), id, false); refusalCode(err) != "not_found" {
		t.Fatalf("runtime refusal: %v", err)
	}
	if got := listed(t, n)[id].Compaction; got == nil || got.State != proto.CompactionFailed || got.FinishedAt == nil {
		t.Fatalf("failed compaction: %+v", got)
	}
}

func TestAssistantRuntimeCompactionSerializesSends(t *testing.T) {
	n, host, push := runtimeCompactFixture(t)
	id := runtimeCompactTestID
	sendStarted, releaseSend := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(releaseSend) })
	defer release()
	host.mu.Lock()
	host.answer = func(method string, raw json.RawMessage) (any, error) {
		if method == "session.send" && strings.Contains(string(raw), `"text":"First message"`) {
			close(sendStarted)
			<-releaseSend
		}
		return nil, nil
	}
	host.mu.Unlock()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	send := func(text string) error {
		_, err := nodeCall(t, n, "assistant.send", map[string]any{"session_id": id, "text": text})
		return err
	}
	sendResult, compactResult := make(chan error, 1), make(chan error, 1)
	go func() { sendResult <- send("First message") }()
	select {
	case <-sendStarted:
	case err := <-sendResult:
		t.Fatalf("send ended before reaching the runtime: %v", err)
	case <-ctx.Done():
		t.Fatal("send did not reach the runtime")
	}
	go func() { compactResult <- n.assistantCompact(ctx, id, false) }()
	select {
	case err := <-compactResult:
		t.Fatalf("compaction overtook an unacknowledged send: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	release()
	if err := <-sendResult; err != nil {
		t.Fatal(err)
	}
	if err := <-compactResult; refusalCode(err) != "busy" {
		t.Fatalf("compaction after send, before a runtime list update: %v", err)
	}
	if got := host.got("session.send"); len(got) != 1 || !strings.Contains(string(got[0]), "Example snapshot") {
		t.Fatalf("first runtime send: %s", got)
	}
	push(proto.StatusDone, 2, "")
	if err := n.assistantCompact(ctx, id, false); err != nil {
		t.Fatal(err)
	}
	if err := send("While compacting"); refusalCode(err) != "compacting" {
		t.Fatalf("send during compaction: %v", err)
	}
	if _, err := nodeCall(t, n, "session.interrupt", map[string]any{"session_id": id}); err != nil {
		t.Fatalf("interrupt during compaction: %v", err)
	}
	if got := host.got("session.interrupt"); len(got) != 1 {
		t.Fatalf("runtime interrupts: %s", got)
	}
	push(proto.StatusDone, 3, "")
	waitFor(t, "compaction settled", func() bool {
		got := listed(t, n)[id].Compaction
		return got != nil && got.State == proto.CompactionDone
	})
	if err := send("After compaction"); err != nil {
		t.Fatal(err)
	}
	if got := host.got("session.send"); len(got) != 3 || !strings.Contains(string(got[2]), "Example snapshot") {
		t.Fatalf("the next turn must resend the snapshot: %s", got)
	}
}

func TestAssistantRuntimeCompactionQueued(t *testing.T) {
	n, host, push := runtimeCompactFixture(t)
	id := runtimeCompactTestID
	_, commit := n.turnContext(id, contextAnswer{Text: "- Example snapshot"})
	commit()
	host.mu.Lock()
	host.answer = func(string, json.RawMessage) (any, error) {
		return map[string]bool{"queued": true}, nil
	}
	host.mu.Unlock()
	err := n.assistantCompact(t.Context(), id, false)
	if refusalCode(err) != "compaction_queued" {
		t.Fatalf("queued compaction: %v", err)
	}
	push(proto.StatusDone, 2, "")
	if got := listed(t, n)[id].Compaction; got == nil || got.State != proto.CompactionFailed || got.Error != err.Error() {
		t.Fatalf("the queued command was not tracked as failed: %+v", got)
	}
	if block, _ := n.turnContext(id, contextAnswer{Text: "- Example snapshot"}); block == "" {
		t.Fatal("the queued command might run, so the snapshot must be sent again")
	}
}

func TestAssistantRuntimeCompactionClaimsUnlistedSession(t *testing.T) {
	n, _ := runtimeNode(t)
	hello := assistantRuntimeHello()
	hello["runtime"], hello["name"], hello["launcher"] = "agy", "Antigravity", "agy"
	host := dialRuntime(t, n, hello)
	id := runtimeCompactTestID
	n.state.put(id, sessionState{Cwd: filepath.Join(n.home, ".persona", "assistant"), Launcher: "agy"})
	if err := n.assistantCompact(t.Context(), id, true); refusalCode(err) != "not_running" {
		t.Fatalf("only running: %v", err)
	}
	if len(host.got("session.items")) != 0 || len(host.got("session.send")) != 0 {
		t.Fatal("only-running compaction called the runtime")
	}
	if err := n.assistantCompact(t.Context(), id, false); err != nil {
		t.Fatal(err)
	}
	if len(host.got("session.items")) != 1 || len(host.got("session.send")) != 1 {
		t.Fatal("compaction did not claim and send to the unlisted session")
	}
}

func TestAssistantRuntimeCompactionCancelsPendingSend(t *testing.T) {
	n, host, _ := runtimeCompactFixture(t)
	started, release := make(chan struct{}), make(chan struct{})
	defer close(release)
	host.mu.Lock()
	host.answer = func(string, json.RawMessage) (any, error) {
		close(started)
		<-release
		return nil, nil
	}
	host.mu.Unlock()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	result := make(chan error, 1)
	go func() { result <- n.assistantCompact(ctx, runtimeCompactTestID, false) }()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("runtime did not receive the command")
	}
	cancel()
	if err := <-result; !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled send: %v", err)
	}
	if got := listed(t, n)[runtimeCompactTestID].Compaction; got == nil || got.State != proto.CompactionFailed || got.FinishedAt == nil {
		t.Fatalf("canceled compaction: %+v", got)
	}
}

func TestAssistantRuntimeHandoff(t *testing.T) {
	n, host, _ := runtimeCompactFixture(t)
	host.mu.Lock()
	host.answer = func(string, json.RawMessage) (any, error) {
		return map[string]any{"items": []proto.Item{
			{Seq: 1, Kind: proto.KindText, Role: "user", Text: "<persona-context kind=\"snapshot\">Snapshot</persona-context>\n\nQuestion"},
			{Seq: 2, Kind: proto.KindToolResult, Role: "assistant", Text: "Tool output"},
			{Seq: 3, Kind: proto.KindText, Role: "assistant", Text: "Answer"},
			{Seq: 4, Kind: proto.KindText, Role: "user", Text: "<persona-context>Internal context</persona-context>"},
		}}, nil
	}
	host.mu.Unlock()
	raw, err := nodeCall(t, n, "assistant.handoff", map[string]any{"session_id": runtimeCompactTestID})
	if err != nil {
		t.Fatal(err)
	}
	var got Handoff
	want := Handoff{Recent: []HandoffTurn{{Role: "user", Text: "Question"}, {Role: "assistant", Text: "Answer"}}}
	if err := json.Unmarshal(raw, &got); err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("handoff %s: %v", raw, err)
	}
	pages := host.got("session.items")
	var page struct {
		SessionID string `json:"session_id"`
		Limit     int    `json:"limit"`
	}
	if len(pages) != 1 || json.Unmarshal(pages[0], &page) != nil || page.SessionID != runtimeCompactTestID || page.Limit != 400 {
		t.Fatalf("runtime pages: %s", pages)
	}
}

func TestAssistantRuntimeCompactionSettledByRuntimeEventDespiteUnknownStatus(t *testing.T) {
	for _, tc := range []struct {
		name      string
		eventErr  string
		wantState string
	}{
		{name: "done", eventErr: "", wantState: proto.CompactionDone},
		{name: "failed", eventErr: "upstream compaction failed", wantState: proto.CompactionFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, hub := runtimeNode(t)
			hub.mu.Lock()
			hub.answer = func(method string, _ json.RawMessage) (any, error, bool) {
				return map[string]string{"text": "- Example snapshot"}, nil, method == "assistant.context"
			}
			hub.mu.Unlock()
			hello := assistantRuntimeHello()
			hello["runtime"], hello["name"], hello["launcher"] = "agy", "Antigravity", "agy"
			host := dialRuntime(t, n, hello)
			otherHello := assistantRuntimeHello()
			otherHello["runtime"], otherHello["name"], otherHello["launcher"] = "other", "Other", "other"
			other := dialRuntime(t, n, otherHello)

			id := runtimeCompactTestID
			cwd := filepath.Join(n.home, ".persona", "assistant")
			push := func(status string, rev int64) {
				t.Helper()
				row := proto.Session{SessionID: id, Cwd: cwd, Status: status, Rev: rev}
				if err := host.peer.Notify("runtime.sessions", map[string]any{"sessions": []proto.Session{row}}); err != nil {
					t.Fatal(err)
				}
				waitFor(t, "runtime row updated", func() bool {
					got, _, ok := n.runtimes.rowOf(id)
					return ok && got.Status == status && got.Rev == rev
				})
			}
			push(proto.StatusIdle, 1)

			if _, err := nodeCall(t, n, "assistant.compact", map[string]any{"session_id": id}); err != nil {
				t.Fatal(err)
			}
			// Simulate conversation_summaries.db lagging behind (summary_behind -> StatusUnknown, unchanged Rev).
			push(proto.StatusUnknown, 1)
			if !n.runtimes.compacting(id) {
				t.Fatal("compaction should remain running while only StatusUnknown arrives")
			}

			// An unrelated runtime connection must not be able to settle this compaction.
			if err := other.peer.Notify("session.compaction.settled", map[string]any{"session_id": id, "error": "spoofed"}); err != nil {
				t.Fatal(err)
			}
			// Synchronize with other connection by pushing an unrelated row on it, then verify compaction is still running.
			if err := other.peer.Notify("runtime.sessions", map[string]any{"sessions": []proto.Session{{SessionID: "other-1", Status: proto.StatusIdle}}}); err != nil {
				t.Fatal(err)
			}
			waitFor(t, "other runtime list processed", func() bool {
				_, _, ok := n.runtimes.rowOf("other-1")
				return ok
			})
			if !n.runtimes.compacting(id) {
				t.Fatal("unrelated runtime settled active compaction")
			}

			payload := map[string]any{"session_id": id}
			if tc.eventErr != "" {
				payload["error"] = tc.eventErr
			}
			if err := host.peer.Notify("session.compaction.settled", payload); err != nil {
				t.Fatal(err)
			}

			waitFor(t, "compaction settled via runtime event", func() bool {
				got := listed(t, n)[id].Compaction
				return got != nil && got.State == tc.wantState && got.FinishedAt != nil && got.Error == tc.eventErr
			})
			waitFor(t, "hub received terminal compaction state via sessions.changed", func() bool {
				for _, row := range hub.lastList() {
					if row.SessionID == id && row.Compaction != nil && row.Compaction.State == tc.wantState && row.Compaction.Error == tc.eventErr {
						return true
					}
				}
				return false
			})

			// Subsequent lagging runtime.sessions rows must not overwrite the settled compaction state.
			push(proto.StatusUnknown, 1)
			got := listed(t, n)[id].Compaction
			if got == nil || got.State != tc.wantState || got.Error != tc.eventErr {
				t.Fatalf("compaction state changed after trailing StatusUnknown: %+v", got)
			}

			// Sending a follow-up message must no longer be refused with compacting.
			if _, err := nodeCall(t, n, "assistant.send", map[string]any{"session_id": id, "text": "After settled"}); err != nil {
				t.Fatalf("assistant.send after settlement: %v", err)
			}
		})
	}
}

func TestSilentRuntimeCompactionSettledByEventDespiteUnknownStatus(t *testing.T) {
	n, host, push := runtimeCompactFixture(t)
	id := runtimeCompactTestID
	_, rtHost, ok := n.runtimes.rowOf(id)
	if !ok {
		t.Fatal("missing runtime owner")
	}
	unlock := n.execution().Writes().Take(id)
	compaction, err := n.startRuntimeCompactionLocked(t.Context(), rtHost, id, true, true, false)
	unlock()
	if err != nil {
		t.Fatal(err)
	}
	push(proto.StatusUnknown, 1, "")
	if err := host.peer.Notify("session.compaction.settled", map[string]any{"session_id": id}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-compaction.done:
	case <-time.After(5 * time.Second):
		t.Fatal("silent compaction did not unblock on session.compaction.settled")
	}
	if failure := compaction.result(); failure != nil {
		t.Fatalf("unexpected failure message: %q", failure)
	}
	if n.runtimes.compacting(id) {
		t.Fatal("compaction still reported running after settlement")
	}
}

func TestAssistantRuntimeHandoffExtractsAgyCheckpointSummary(t *testing.T) {
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", "")
	n, host, _ := runtimeCompactFixture(t)
	conv := strings.TrimPrefix(runtimeCompactTestID, agyAgent+"-")
	lines := strings.Join([]string{
		`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","created_at":"2026-11-30T10:00:00Z","content":"Old request"}`,
		`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-30T10:00:01Z","content":"Old answer"}`,
		`{"step_index":2,"type":"CHECKPOINT","source":"SYSTEM","status":"DONE","created_at":"2026-11-30T10:00:02Z","content":"Older checkpoint summary"}`,
		`{"step_index":3,"type":"USER_INPUT","source":"USER_EXPLICIT","created_at":"2026-11-30T10:00:03Z","content":"Middle request"}`,
		`{"step_index":4,"type":"CHECKPOINT","source":"SYSTEM","status":"DONE","created_at":"2026-11-30T10:00:04Z","content":"  # Latest summary\nOpen work: finish PR.  "}`,
		`{"step_index":5,"type":"USER_INPUT","source":"USER_EXPLICIT","created_at":"2026-11-30T10:00:05Z","content":"Recent question"}`,
		`{"step_index":6,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-30T10:00:06Z","content":"Recent answer"}`,
	}, "\n") + "\n"
	path := agyTestFile(t, n.agyDataRoot(), conv, lines)

	host.mu.Lock()
	host.answer = func(string, json.RawMessage) (any, error) {
		return map[string]any{"items": []proto.Item{
			{Seq: 1, Kind: proto.KindText, Role: "user", Text: "Old request"},
			{Seq: 2, Kind: proto.KindText, Role: "assistant", Text: "Old answer"},
			{Seq: 3, Kind: proto.KindNotice, Role: "system", Text: transcript.CompactedNotice, Compact: &proto.Compact{PreTokens: 1000}},
			{Seq: 4, Kind: proto.KindText, Role: "user", Text: "Middle request"},
			{Seq: 5, Kind: proto.KindNotice, Role: "system", Text: transcript.CompactedNotice, Compact: &proto.Compact{PreTokens: 2000}},
			{Seq: 6, Kind: proto.KindText, Role: "user", Text: "Recent question"},
			{Seq: 7, Kind: proto.KindText, Role: "assistant", Text: "Recent answer"},
		}}, nil
	}
	host.mu.Unlock()

	raw, err := nodeCall(t, n, "assistant.handoff", map[string]any{"session_id": runtimeCompactTestID, "include_reference": true})
	if err != nil {
		t.Fatal(err)
	}
	var got Handoff
	want := Handoff{
		NativeSessionID: conv, TranscriptPath: path,
		Summary: "# Latest summary\nOpen work: finish PR.",
		Recent: []HandoffTurn{
			{Role: "user", Text: "Recent question"},
			{Role: "assistant", Text: "Recent answer"},
		},
	}
	if err := json.Unmarshal(raw, &got); err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("handoff = %+v (raw %s), want %+v (err=%v)", got, raw, want, err)
	}
}

func TestAssistantRuntimeHandoffClipsAgyCheckpointSummaryUTF8Bytes(t *testing.T) {
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", "")
	n, host, _ := runtimeCompactFixture(t)
	conv := strings.TrimPrefix(runtimeCompactTestID, agyAgent+"-")
	bigSummary := strings.Repeat("界", 9000) // 27,000 UTF-8 bytes
	line := fmt.Sprintf(`{"step_index":0,"type":"CHECKPOINT","source":"SYSTEM","status":"DONE","created_at":"2026-11-30T10:00:00Z","content":%q}`+"\n", bigSummary)
	agyTestFile(t, n.agyDataRoot(), conv, line)

	host.mu.Lock()
	host.answer = func(string, json.RawMessage) (any, error) {
		return map[string]any{"items": []proto.Item{}}, nil
	}
	host.mu.Unlock()

	raw, err := nodeCall(t, n, "assistant.handoff", map[string]any{"session_id": runtimeCompactTestID})
	if err != nil {
		t.Fatal(err)
	}
	var got Handoff
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Summary) == 0 || len(got.Summary) > handoffSummaryMaxBytes || !utf8.ValidString(got.Summary) || !strings.HasSuffix(got.Summary, "…") {
		t.Fatalf("over-limit agy checkpoint was not safely truncated: bytes=%d valid=%v suffix=%v", len(got.Summary), utf8.ValidString(got.Summary), strings.HasSuffix(got.Summary, "…"))
	}
}

func TestAssistantRuntimeHandoffRestoresTruncatedAgyCheckpointFromFullExport(t *testing.T) {
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", "")
	n, host, _ := runtimeCompactFixture(t)
	conv := strings.TrimPrefix(runtimeCompactTestID, agyAgent+"-")
	middle := strings.Repeat("checkpoint detail ", 300)
	fullSummary := "Header\n" + middle + "\nFooter"
	preview := fmt.Sprintf("Header\n<truncated %d bytes>\nFooter", len(middle)+2)
	const record = `{"step_index":0,"type":"CHECKPOINT","source":"SYSTEM","status":"DONE","created_at":"2026-11-30T10:00:00Z","content":%q%s}` + "\n"
	agyTestFile(t, n.agyDataRoot(), conv, fmt.Sprintf(record, preview, `,"truncated_fields":["content"]`))
	agyTestWrite(t, filepath.Join(n.agyDataRoot(), "brain", conv, agyFullTranscriptPath), fmt.Sprintf(record, fullSummary, ""))

	host.mu.Lock()
	host.answer = func(string, json.RawMessage) (any, error) {
		return map[string]any{"items": []proto.Item{}}, nil
	}
	host.mu.Unlock()

	raw, err := nodeCall(t, n, "assistant.handoff", map[string]any{"session_id": runtimeCompactTestID})
	if err != nil {
		t.Fatal(err)
	}
	var got Handoff
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if got.Summary != fullSummary {
		t.Fatalf("truncated checkpoint was not restored from transcript_full.jsonl: got len=%d want len=%d", len(got.Summary), len(fullSummary))
	}
}

func TestAssistantRuntimeHandoffPreservesCoreSummaryWhenUserRequestsExceedBudget(t *testing.T) {
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", "")
	n, host, _ := runtimeCompactFixture(t)
	conv := strings.TrimPrefix(runtimeCompactTestID, agyAgent+"-")

	var reqs strings.Builder
	reqs.WriteString("# Resuming from a compaction\n\n# User Requests\n")
	reqs.WriteString("The following were user requests from the truncated conversation in chronological order:\n")
	for i := 1; i <= 10; i++ {
		fmt.Fprintf(&reqs, "%d. Request %d %s\n", i, i, strings.Repeat("verbose user context ", 110))
	}
	// ~23 KB of leading user requests + ~3.8 KB of core summary exceeds the shared 24 KiB ceiling.
	coreSummary := "<summary>\n## Decisions\n" + strings.Repeat("Keep protocol backward compatible.\n", 80) +
		"\n## Active Tasks\n- Verify handoff summary ordering.\n\n## Next Steps\n- Ship regression test.\n</summary>"
	checkpoint := reqs.String() + "\n" + coreSummary + "\n\n# Conversation Logs\n- /tmp/example/transcript.jsonl\n"
	if len(checkpoint) <= handoffSummaryMaxBytes {
		t.Fatalf("test fixture too small: %d bytes", len(checkpoint))
	}

	line := fmt.Sprintf(`{"step_index":0,"type":"CHECKPOINT","source":"SYSTEM","status":"DONE","created_at":"2026-11-30T10:00:00Z","content":%q}`+"\n", checkpoint)
	agyTestFile(t, n.agyDataRoot(), conv, line)

	host.mu.Lock()
	host.answer = func(string, json.RawMessage) (any, error) {
		return map[string]any{"items": []proto.Item{}}, nil
	}
	host.mu.Unlock()

	raw, err := nodeCall(t, n, "assistant.handoff", map[string]any{"session_id": runtimeCompactTestID})
	if err != nil {
		t.Fatal(err)
	}
	var got Handoff
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Summary) == 0 || len(got.Summary) > handoffSummaryMaxBytes || !utf8.ValidString(got.Summary) {
		t.Fatalf("handoff summary violated bounds: bytes=%d valid=%v", len(got.Summary), utf8.ValidString(got.Summary))
	}
	if !strings.HasPrefix(got.Summary, coreSummary) {
		t.Fatalf("core <summary> was not placed intact at the beginning of handoff summary (got len=%d)", len(got.Summary))
	}
	if !strings.Contains(got.Summary, "Ship regression test.") {
		t.Fatalf("tail of <summary> was lost during clipping")
	}
	if !strings.Contains(got.Summary, "# User Requests\n") || !strings.Contains(got.Summary, "10. Request 10") {
		t.Fatalf("remaining budget did not preserve recent user requests")
	}
}

func TestAssistantRuntimeHandoffPreservesPreviousSessionSummaryHeadingWithoutXML(t *testing.T) {
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", "")
	n, host, _ := runtimeCompactFixture(t)
	conv := strings.TrimPrefix(runtimeCompactTestID, agyAgent+"-")

	reqs := "# User Requests\n1. " + strings.Repeat("background prompt ", 1400) + "\n\n"
	core := "# Previous Session Summary:\n## Decisions\n- Retain priority clipping.\n\n## Open Todos\n- Confirm CI checks pass."
	checkpoint := reqs + core + "\n\n# Artifacts\n- plan.md\n"
	if len(checkpoint) <= handoffSummaryMaxBytes {
		checkpoint = "# User Requests\n1. " + strings.Repeat("background prompt ", 1500) + "\n\n" + core + "\n\n# Artifacts\n- plan.md\n"
	}

	line := fmt.Sprintf(`{"step_index":0,"type":"CHECKPOINT","source":"SYSTEM","status":"DONE","created_at":"2026-11-30T10:00:00Z","content":%q}`+"\n", checkpoint)
	agyTestFile(t, n.agyDataRoot(), conv, line)

	host.mu.Lock()
	host.answer = func(string, json.RawMessage) (any, error) {
		return map[string]any{"items": []proto.Item{}}, nil
	}
	host.mu.Unlock()

	raw, err := nodeCall(t, n, "assistant.handoff", map[string]any{"session_id": runtimeCompactTestID})
	if err != nil {
		t.Fatal(err)
	}
	var got Handoff
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Summary) > handoffSummaryMaxBytes || !utf8.ValidString(got.Summary) {
		t.Fatalf("invalid summary bounds: bytes=%d valid=%v", len(got.Summary), utf8.ValidString(got.Summary))
	}
	if !strings.HasPrefix(got.Summary, core) {
		t.Fatalf("expected # Previous Session Summary section intact at start, got prefix %q", got.Summary[:min(120, len(got.Summary))])
	}
}

func TestAssistantRuntimeHandoffClipsOversizedXMLSummaryUTF8Safely(t *testing.T) {
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", "")
	n, host, _ := runtimeCompactFixture(t)
	conv := strings.TrimPrefix(runtimeCompactTestID, agyAgent+"-")

	checkpoint := "# User Requests\n1. " + strings.Repeat("old prompt ", 300) + "\n\n" +
		"<summary>\n" + strings.Repeat("摘要✅", 3200) + "\n</summary>"
	line := fmt.Sprintf(`{"step_index":0,"type":"CHECKPOINT","source":"SYSTEM","status":"DONE","created_at":"2026-11-30T10:00:00Z","content":%q}`+"\n", checkpoint)
	agyTestFile(t, n.agyDataRoot(), conv, line)

	host.mu.Lock()
	host.answer = func(string, json.RawMessage) (any, error) {
		return map[string]any{"items": []proto.Item{}}, nil
	}
	host.mu.Unlock()

	raw, err := nodeCall(t, n, "assistant.handoff", map[string]any{"session_id": runtimeCompactTestID})
	if err != nil {
		t.Fatal(err)
	}
	var got Handoff
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Summary) == 0 || len(got.Summary) > handoffSummaryMaxBytes || !utf8.ValidString(got.Summary) || !strings.HasSuffix(got.Summary, "…") {
		t.Fatalf("oversized <summary> was not safely truncated: bytes=%d valid=%v", len(got.Summary), utf8.ValidString(got.Summary))
	}
	if !strings.HasPrefix(got.Summary, "<summary>\n摘要") || strings.Contains(got.Summary, "# User Requests") {
		t.Fatalf("oversized <summary> should spend full budget on core summary")
	}
}

func TestAssistantRuntimeHandoffPreservesLargeMultibyteCoreSummary(t *testing.T) {
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", "")
	n, host, _ := runtimeCompactFixture(t)
	conv := strings.TrimPrefix(runtimeCompactTestID, agyAgent+"-")

	core := "<summary>\n## Decisions\n" + strings.Repeat("€", 5000) +
		"\n## Active Tasks\n- Keep every active task.\n" + strings.Repeat("λ", 1000) +
		"\n## Next Steps\n- UNIQUE_NODE_CORE_TAIL\n</summary>"
	if len(core) < 16<<10 || len(core) > 20<<10 {
		t.Fatalf("core fixture must be 16-20 KiB, got %d bytes", len(core))
	}
	var reqs strings.Builder
	reqs.WriteString("# Resuming from a compaction\n\n# User Requests\n")
	for i := 1; i <= 8; i++ {
		fmt.Fprintf(&reqs, "%d. Request %d %s\n", i, i, strings.Repeat("request context ", 75))
	}
	checkpoint := reqs.String() + "\n" + core + "\n\n# Conversation Logs\n- log.jsonl\n"
	if len(checkpoint) <= handoffSummaryMaxBytes {
		t.Fatalf("checkpoint must exceed %d bytes, got %d", handoffSummaryMaxBytes, len(checkpoint))
	}

	line := fmt.Sprintf(`{"step_index":0,"type":"CHECKPOINT","source":"SYSTEM","status":"DONE","created_at":"2026-11-30T10:00:00Z","content":%q}`+"\n", checkpoint)
	agyTestFile(t, n.agyDataRoot(), conv, line)

	host.mu.Lock()
	host.answer = func(string, json.RawMessage) (any, error) {
		return map[string]any{"items": []proto.Item{}}, nil
	}
	host.mu.Unlock()

	raw, err := nodeCall(t, n, "assistant.handoff", map[string]any{"session_id": runtimeCompactTestID})
	if err != nil {
		t.Fatal(err)
	}
	var got Handoff
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Summary) == 0 || len(got.Summary) > handoffSummaryMaxBytes || !utf8.ValidString(got.Summary) {
		t.Fatalf("handoff summary violated bounds: bytes=%d valid=%v", len(got.Summary), utf8.ValidString(got.Summary))
	}
	if !strings.HasPrefix(got.Summary, core) {
		t.Fatalf("complete %d-byte core summary was not preserved first", len(core))
	}
	if !strings.Contains(got.Summary, "UNIQUE_NODE_CORE_TAIL") {
		t.Fatal("tail of the multibyte core summary was clipped during node extraction")
	}
}

// Only a silent (node-initiated) compaction keeps the published status at its pre-compaction idle/done value while the
// runtime reports working (#14686). Silent gating follows main (#16628): an explicit assistant.compact, including the
// manager's automatic main-conversation trigger, publishes the runtime's working status.
func TestAssistantRuntimeCompactionKeepsSilentStatus(t *testing.T) {
	n, _, push := runtimeCompactFixture(t)
	id := runtimeCompactTestID
	push(proto.StatusDone, 5, "")
	_, host, ok := n.runtimes.rowOf(id)
	if !ok {
		t.Fatal("missing runtime owner")
	}
	unlock := n.execution().Writes().Take(id)
	compaction, err := n.startRuntimeCompactionLocked(t.Context(), host, id, true, true, false)
	unlock()
	if err != nil {
		t.Fatal(err)
	}
	push(proto.StatusWorking, 5, "")
	during := listed(t, n)[id]
	if during.Compaction == nil || during.Compaction.State != proto.CompactionRunning {
		t.Fatalf("expected running compaction: %+v", during.Compaction)
	}
	if during.Status != proto.StatusDone {
		t.Fatalf("silent runtime compaction leaked working status %q, want %q", during.Status, proto.StatusDone)
	}
	push(proto.StatusDone, 6, "")
	select {
	case <-compaction.done:
	case <-time.After(5 * time.Second):
		t.Fatal("silent compaction did not settle after the runtime finished")
	}
	waitFor(t, "silent compaction settled", func() bool {
		got := listed(t, n)[id].Compaction
		return got != nil && got.State == proto.CompactionDone && got.FinishedAt != nil
	})
}

func TestAssistantRuntimeExplicitCompactionShowsWorking(t *testing.T) {
	n, _, push := runtimeCompactFixture(t)
	id := runtimeCompactTestID
	push(proto.StatusDone, 5, "")
	if _, err := nodeCall(t, n, "assistant.compact", map[string]any{"session_id": id}); err != nil {
		t.Fatal(err)
	}
	push(proto.StatusWorking, 5, "")
	during := listed(t, n)[id]
	if during.Compaction == nil || during.Compaction.State != proto.CompactionRunning {
		t.Fatalf("expected running compaction: %+v", during.Compaction)
	}
	if during.Status != proto.StatusWorking {
		t.Fatalf("explicit compaction status = %q, want %q", during.Status, proto.StatusWorking)
	}
	push(proto.StatusDone, 6, "")
	waitFor(t, "explicit compaction settled", func() bool {
		got := listed(t, n)[id].Compaction
		return got != nil && got.State == proto.CompactionDone && got.FinishedAt != nil
	})
}

func TestAssistantRuntimeCompactionForwardsEnvironment(t *testing.T) {
	n, hub := runtimeNode(t)
	assistantHub(hub)
	cwd := prepareRuntimeAssistantEnvironment(t, n, false)
	hello := assistantRuntimeHello()
	hello["runtime"], hello["name"], hello["launcher"] = "agy", "Antigravity", "agy"
	hello["caps"].(map[string]any)["assistant_environment"] = true
	host := dialRuntime(t, n, hello)
	id := runtimeCompactTestID
	row := proto.Session{SessionID: id, Cwd: cwd, Status: proto.StatusDone, Rev: 3}
	if err := host.peer.Notify("runtime.sessions", map[string]any{"sessions": []proto.Session{row}}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "runtime row listed", func() bool {
		got, _, ok := n.runtimes.rowOf(id)
		return ok && got.Rev == 3
	})
	if _, err := nodeCall(t, n, "assistant.compact", map[string]any{"session_id": id}); err != nil {
		t.Fatal(err)
	}
	sends := host.got("session.send")
	if len(sends) != 1 {
		t.Fatalf("runtime sends: %d", len(sends))
	}
	env := runtimeAssistantEnvironment(t, sends[0])
	wantEnv := n.assistantEnvForRuntime(n.runtimes.ownerOf(id), cwd, id)
	if len(env) == 0 || !maps.Equal(env, wantEnv) {
		t.Fatalf("compact env = %v, want %v", env, wantEnv)
	}
	if env["PERSONA_ASSISTANT_BIN"] != n.assistantBin(cwd) || env["PERSONA_SPACE"] != "main" {
		t.Fatalf("compact env missing assistant paths/space: %v", env)
	}
	if runtime.GOOS != "windows" && (env["EXAMPLE_ACCOUNT"] != "2" || env["EXAMPLE_TOKEN"] != "fake-credential-handle=with-equals") {
		t.Fatalf("compact env missing assistant credentials: %v", env)
	}
}
