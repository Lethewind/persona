//go:build !node_shard || node_assistant

package node

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

var idleCompactPolicy = assistantwire.IdleCompaction{Enabled: true, IdleMinutes: 30, ContextTokens: 300000}

func TestA2ADeliveryDefersDuringCompaction(t *testing.T) {
	n := &Node{}
	ctx := context.WithValue(t.Context(), a2aIdleKey{}, false)
	p := &assistantProc{compacting: true}
	if err := n.idleCompactBeforeInput(ctx, p); rpcCode(err) != "a2a_session_busy" {
		t.Fatalf("A2A should defer during compaction: %v", err)
	}
	p.compacting = false
	if err := n.idleCompactBeforeInput(ctx, p); err != nil {
		t.Fatalf("idle A2A delivery was refused: %v", err)
	}
}

type idleCompactSink struct {
	syncBuffer
	compact chan struct{}
}

func (s *idleCompactSink) Close() error { return nil }

func (s *idleCompactSink) Write(line []byte) (int, error) {
	n, err := s.syncBuffer.Write(line)
	var v struct {
		Type    string `json:"type"`
		Message struct {
			Content json.RawMessage `json:"content"`
		} `json:"message"`
	}
	if json.Unmarshal(line, &v) == nil && v.Type == "user" && string(v.Message.Content) == `"/compact"` {
		select {
		case s.compact <- struct{}{}:
		default:
		}
	}
	return n, err
}

func idleCompactFixture(t *testing.T) (*Node, *assistantProc, *idleCompactSink) {
	t.Helper()
	n := codexTestNode(t)
	// Record the fake process's launcher and profile as a real start would. The
	// compaction watchdog can then time delivery without discovering a legacy profile in the host shell.
	const launcher = "idle-compaction-test"
	n.setManaged([]proto.ManagedLauncher{{Name: launcher, Kind: "api", Agent: "claude"}})
	cachedAssistantProbe(t, launcher, proto.LauncherDetail{Agent: "claude"})
	sink := &idleCompactSink{compact: make(chan struct{}, 10)}
	p := viewErrorsClaude(t, n, sink)
	p.launcher = launcher
	p.model.IsMain = true
	p.model.ConfigDir = "default"
	p.fingerprint = n.executionFingerprint(launcher, p.model)
	p.context = idleCompactPolicy.ContextTokens
	p.stdin = &ackControlWriter{WriteCloser: sink, p: p}
	n.state.update(p.id, func(st *sessionState) bool {
		st.Launcher, st.ConfigDir = p.launcher, p.model.ConfigDir
		st.IsMain = true
		st.OriginKnown = true
		st.IdleCompaction = &idleCompactionState{
			Policy: idleCompactPolicy, Since: time.Now().Add(-time.Hour), Tokens: p.context,
		}
		return true
	})
	return n, p, sink
}

func idleCompactCall(ctx context.Context, n *Node, p *assistantProc, policy assistantwire.IdleCompaction, source *proto.MessageSource) error {
	params, _ := json.Marshal(map[string]any{
		"session_id": p.id, "text": "background wake", "is_main": true,
		"idle_compaction": policy, "message_source": source,
	})
	_, err := n.handle(ctx, "assistant.send", params)
	return err
}

func idleCompactStream(n *Node, p *assistantProc, lines ...string) {
	n.readAssistant(p, strings.NewReader(strings.Join(lines, "\n")+"\n"))
}

func idleCompactAwait(t *testing.T, done <-chan error) {
	t.Helper()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("unattended delivery did not finish")
	}
}

const emptyCompactionResult = `{"type":"result","subtype":"error_during_execution","is_error":true,"errors":["Error during compaction: summarization produced empty response"]}`
const gatewayCompactionResult = `{"type":"result","subtype":"error_during_execution","is_error":true,"errors":["Error during compaction: 502 Bad Gateway"]}`

func TestMainIdleReleaseCompactionReportsEmptySummary(t *testing.T) {
	n, p, sink := idleCompactFixture(t)
	previous, _ := n.state.get(p.id)
	p.lastActive = time.Now().Add(-time.Hour)
	p.compactIdleAt = p.context
	n.sweepAssistants()
	st, _ := n.state.get(p.id)
	if st.Compaction == nil || st.Compaction.State != proto.CompactionRunning || !strings.Contains(sink.String(), `"/compact"`) {
		t.Fatalf("release did not report its compaction: %+v", st.Compaction)
	}
	idleCompactStream(n, p, emptyCompactionResult)
	n.state.put(p.id, previous)
	st, _ = n.state.get(p.id)
	if st.Compaction == nil || st.Compaction.State != proto.CompactionFailed || !strings.Contains(st.Compaction.Error, "summarization produced empty response") {
		t.Fatalf("release lost the provider's reason: %+v", st.Compaction)
	}
	p.lastActive = time.Now().Add(-time.Hour)
	n.sweepAssistants()
	if got := strings.Count(sink.String(), `"/compact"`); got != 1 {
		t.Fatalf("the reaper repeated /compact %d times", got)
	}
}

func TestFailedIdleCompactionRetriesOnceOnALaterDelivery(t *testing.T) {
	n, p, sink := idleCompactFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	source := &proto.MessageSource{Kind: proto.SourceSupervision}
	deliver := func() error { return idleCompactCall(ctx, n, p, idleCompactPolicy, source) }
	failAttempt := func(result string) {
		t.Helper()
		done := make(chan error, 1)
		go func() { done <- deliver() }()
		select {
		case <-sink.compact:
		case <-time.After(3 * time.Second):
			t.Fatal("eligible delivery did not start /compact")
		}
		idleCompactStream(n, p, result)
		idleCompactAwait(t, done)
		idleCompactStream(n, p, `{"type":"result","subtype":"success"}`)
	}
	ageAndRestore := func() {
		t.Helper()
		st, _ := n.state.get(p.id)
		if st.Compaction == nil || st.Compaction.State != proto.CompactionFailed {
			t.Fatalf("compaction outcome was not saved: %+v", st.Compaction)
		}
		finished := time.Now().Add(-10 * time.Minute)
		run, idle := *st.Compaction, *st.IdleCompaction
		run.StartedAt, run.FinishedAt = finished.Add(-time.Second), &finished
		idle.AttemptStartedAt = run.StartedAt
		st.Compaction, st.IdleCompaction = &run, &idle
		raw, err := json.Marshal(st)
		if err != nil {
			t.Fatal(err)
		}
		var restored sessionState
		if err := json.Unmarshal(raw, &restored); err != nil {
			t.Fatal(err)
		}
		n.state.update(p.id, func(st *sessionState) bool {
			*st = restored
			return true
		})
	}
	failAttempt(gatewayCompactionResult)
	if err := deliver(); err != nil {
		t.Fatal(err)
	}
	idleCompactStream(n, p, `{"type":"result","subtype":"success"}`)
	if got := strings.Count(sink.String(), `"/compact"`); got != 1 {
		t.Fatalf("retried before the delay: %d", got)
	}
	ageAndRestore()
	failAttempt(emptyCompactionResult)
	ageAndRestore()
	if err := deliver(); err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(sink.String(), `"/compact"`); got != 2 {
		t.Fatalf("bounded recovery issued %d compactions, want 2", got)
	}
	if got := strings.Count(sink.String(), "background wake"); got != 4 {
		t.Fatalf("delivered %d of 4 unattended messages", got)
	}
}

// This exercises assistant.send all the way to Claude's stdin, not just the
// policy helper: removing the send hook makes it fail waiting for /compact.
func TestIdleCompactionBeforeUnattendedDelivery(t *testing.T) {
	for _, tc := range []struct {
		kind   string
		policy assistantwire.IdleCompaction
	}{
		{proto.SourceSupervision, idleCompactPolicy},
		{proto.SourceFollowup, idleCompactPolicy},
		{proto.SourcePatrol, idleCompactPolicy},
		{proto.SourceConversation, idleCompactPolicy},
		{"custom limits", assistantwire.IdleCompaction{Enabled: true, IdleMinutes: 5, ContextTokens: 25000}},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			n, p, sink := idleCompactFixture(t)
			p.context = tc.policy.ContextTokens
			n.state.update(p.id, func(st *sessionState) bool {
				a := *st.IdleCompaction
				a.Policy, a.Tokens = tc.policy, p.context
				st.IdleCompaction = &a
				return true
			})
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- idleCompactCall(ctx, n, p, tc.policy, &proto.MessageSource{Kind: tc.kind}) }()
			select {
			case <-sink.compact:
			case <-time.After(3 * time.Second):
				t.Fatal("eligible unattended delivery did not send /compact")
			}
			if strings.Contains(sink.String(), "background wake") {
				t.Fatal("original message was written before compaction")
			}
			idleCompactStream(n, p, `{"type":"system","subtype":"compact_boundary","compact_metadata":{"post_tokens":90000}}`)
			select {
			case err := <-done:
				t.Fatalf("boundary alone released delivery before the command ended: %v", err)
			default:
			}
			idleCompactStream(n, p, `{"type":"result","subtype":"success"}`)
			idleCompactAwait(t, done)
			if got := sink.String(); strings.Count(got, `"/compact"`) != 1 || !strings.Contains(got, "background wake") {
				t.Fatalf("expected one compaction followed by the original message: %s", got)
			}
			st, _ := n.state.get(p.id)
			if st.Compaction == nil || st.Compaction.State != proto.CompactionDone || st.IdleCompaction.Tokens != 90000 {
				t.Fatalf("compaction result not recorded: %+v", st)
			}
		})
	}
}

func TestIdleCompactionIneligibleDelivery(t *testing.T) {
	for _, name := range []string{"recent user", "small context", "unknown context", "disabled", "user message", "already attempted", "active turn"} {
		t.Run(name, func(t *testing.T) {
			n, p, sink := idleCompactFixture(t)
			policy := idleCompactPolicy
			source := &proto.MessageSource{Kind: proto.SourceSupervision}
			n.state.update(p.id, func(st *sessionState) bool {
				a := *st.IdleCompaction
				switch name {
				case "recent user":
					a.Since = time.Now().Add(-29 * time.Minute)
				case "small context":
					p.context, a.Tokens = 299999, 299999
				case "unknown context":
					p.context, a.Tokens = 0, 0
				case "disabled":
					policy.Enabled = false
					a.Policy = policy
				case "user message":
					source = nil
				case "already attempted":
					a.Attempted = true
				case "active turn":
					p.busy = true
				}
				st.IdleCompaction = &a
				return true
			})
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			if err := idleCompactCall(ctx, n, p, policy, source); err != nil {
				t.Fatal(err)
			}
			if got := sink.String(); strings.Contains(got, `"/compact"`) || !strings.Contains(got, "background wake") {
				t.Fatalf("ineligible message must go through without compaction: %s", got)
			}
		})
	}
}

func TestIdleCompactionLatchSurvivesRestartAndRearmsAfterDrop(t *testing.T) {
	n, p, sink := idleCompactFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	source := &proto.MessageSource{Kind: proto.SourceSupervision}
	done := make(chan error, 1)
	sendAndAwaitCompact := func(phase string) {
		t.Helper()
		var trace syncBuffer
		n.logger.SetOutput(&trace)
		go func() { done <- idleCompactCall(ctx, n, p, idleCompactPolicy, source) }()
		select {
		case <-sink.compact:
		case err := <-done:
			t.Fatalf("%s: assistant.send returned before the /compact response (err=%v, original sent=%t)\n%s", phase, err, strings.Contains(sink.String(), "background wake"), trace.String())
		case <-time.After(3 * time.Second):
			t.Fatalf("%s: no /compact within 3s\n%s", phase, trace.String())
		}
	}
	sendAndAwaitCompact("first unattended delivery")
	// A failed attempt must not spin, even if context is still large and a new
	// node has to recover the session's state from the hub.
	idleCompactStream(n, p, `{"type":"result","subtype":"success","result":"Not enough messages to compact."}`)
	idleCompactAwait(t, done)
	idleCompactStream(n, p, `{"type":"result","subtype":"success"}`)
	st, _ := n.state.get(p.id)
	raw, _ := json.Marshal(st)
	var restored sessionState
	if err := json.Unmarshal(raw, &restored); err != nil {
		t.Fatal(err)
	}
	beforeRestart := sink.String()
	n, p, sink = idleCompactFixture(t)
	restored.Cwd = p.cwd
	n.state.update(p.id, func(st *sessionState) bool { *st = restored; return true })
	p.context = 0 // a resumed process has no current usage yet
	if err := idleCompactCall(ctx, n, p, idleCompactPolicy, source); err != nil {
		t.Fatal(err)
	}
	if strings.Count(beforeRestart+sink.String(), `"/compact"`) != 1 {
		t.Fatal("the same idle interval compacted twice after a restart")
	}

	// A smaller observed context resets the idle clock; cumulative modelUsage
	// cannot replace this request's actual 90K context with a large total.
	idleCompactStream(n, p,
		`{"type":"stream_event","event":{"type":"message_start","message":{"usage":{"input_tokens":1000,"cache_read_input_tokens":80000,"cache_creation_input_tokens":9000}}}}`,
		`{"type":"result","subtype":"success","modelUsage":{"test-model":{"inputTokens":9000000}}}`)
	st, _ = n.state.get(p.id)
	if st.IdleCompaction.Tokens != 90000 || st.IdleCompaction.Attempted || time.Since(st.IdleCompaction.Since) > time.Minute {
		t.Fatalf("small actual context did not rearm from now: %+v", st.IdleCompaction)
	}
	// Growing over the threshold again is not enough without another idle gap.
	p.context = 300001
	if err := idleCompactCall(ctx, n, p, idleCompactPolicy, source); err != nil {
		t.Fatal(err)
	}
	if strings.Count(beforeRestart+sink.String(), `"/compact"`) != 1 {
		t.Fatal("context regrowth compacted before the new idle interval elapsed")
	}
	idleCompactStream(n, p, `{"type":"result","subtype":"success"}`)
	n.state.update(p.id, func(st *sessionState) bool {
		a := *st.IdleCompaction
		a.Since = time.Now().Add(-31 * time.Minute)
		st.IdleCompaction = &a
		return true
	})
	sendAndAwaitCompact("threshold recrossed after another idle interval")
	idleCompactStream(n, p,
		`{"type":"system","subtype":"compact_boundary","compact_metadata":{"post_tokens":90000}}`,
		`{"type":"result","subtype":"success"}`)
	idleCompactAwait(t, done)
}

func TestIdleCompactionUserReceiptResetsBeforeSendLock(t *testing.T) {
	n, p, _ := idleCompactFixture(t)
	unlock := n.execution().Writes().Take(p.id)
	defer func() {
		if unlock != nil {
			unlock()
		}
	}()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	done := make(chan error, 1)
	before := time.Now()
	go func() { done <- idleCompactCall(ctx, n, p, idleCompactPolicy, nil) }()
	waitFor(t, "user receipt while typing is locked", func() bool {
		st, _ := n.state.get(p.id)
		return !st.IdleCompaction.Since.Before(before)
	})
	unlock()
	unlock = nil
	idleCompactAwait(t, done)
}

func TestIdleCompactionCancelledDeliveryCanRetryWithoutRecompacting(t *testing.T) {
	n, p, sink := idleCompactFixture(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	source := &proto.MessageSource{Kind: proto.SourceSupervision}
	done := make(chan error, 1)
	go func() { done <- idleCompactCall(ctx, n, p, idleCompactPolicy, source) }()
	select {
	case <-sink.compact:
	case <-time.After(3 * time.Second):
		t.Fatal("eligible delivery did not compact")
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled wait: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("cancelled wait held the send lock")
	}
	if strings.Contains(sink.String(), "background wake") {
		t.Fatal("a cancelled wait delivered the original message")
	}
	idleCompactStream(n, p,
		`{"type":"system","subtype":"compact_boundary","compact_metadata":{"post_tokens":90000}}`,
		`{"type":"result","subtype":"success"}`)
	if err := idleCompactCall(t.Context(), n, p, idleCompactPolicy, source); err != nil {
		t.Fatal(err)
	}
	if got := sink.String(); strings.Count(got, `"/compact"`) != 1 || strings.Count(got, "background wake") != 1 {
		t.Fatalf("retry did not deliver exactly once without another compaction: %s", got)
	}
}

func TestIdleCompactionLeavesOtherAgentsAndSideChatsAlone(t *testing.T) {
	for _, name := range []string{"codex", "side chat", "older manager"} {
		t.Run(name, func(t *testing.T) {
			n, p, sink := idleCompactFixture(t)
			ctx := context.WithValue(t.Context(), idleCompactionInputKey{}, idleCompactionInput{
				At: time.Now(), Policy: &idleCompactPolicy, Source: &proto.MessageSource{Kind: proto.SourceSupervision},
			})
			switch name {
			case "codex":
				p.agent = "codex"
			case "side chat":
				n.state.update(p.id, func(st *sessionState) bool { st.IsMain = false; return true })
			case "older manager":
				ctx = t.Context()
			}
			if err := n.idleCompactBeforeInput(ctx, p); err != nil || sink.String() != "" {
				t.Fatalf("unaffected path attempted compaction: %v %s", err, sink.String())
			}
		})
	}
}

func TestIdleCompactionTaskNoticeIsNotUserActivity(t *testing.T) {
	for _, protected := range []bool{false, true} {
		t.Run(map[bool]string{false: "notice", true: "user pasted notice"}[protected], func(t *testing.T) {
			n, p, sink := idleCompactFixture(t)
			text := prompts.RenderTaskNotice(prompts.TaskNotice{Title: "Example task", State: "done", Text: "Ready for review."})
			if protected {
				text = prompts.ProtectUserMessage(text)
			}
			raw, _ := json.Marshal(map[string]any{
				"session_id": p.id, "text": text, "is_main": true, "idle_compaction": idleCompactPolicy,
			})
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			done := make(chan error, 1)
			go func() { _, err := n.handle(ctx, "assistant.send", raw); done <- err }()
			if protected {
				idleCompactAwait(t, done)
				if strings.Contains(sink.String(), `"/compact"`) {
					t.Fatal("the user's pasted notice was treated as background activity")
				}
				return
			}
			select {
			case <-sink.compact:
			case <-time.After(3 * time.Second):
				t.Fatal("a task notice incorrectly reset the user-idle clock")
			}
			idleCompactStream(n, p,
				`{"type":"system","subtype":"compact_boundary","compact_metadata":{"post_tokens":90000}}`,
				`{"type":"result","subtype":"success"}`)
			idleCompactAwait(t, done)
		})
	}
}

func TestIdleCompactionOlderInputCannotEraseNewerUserActivity(t *testing.T) {
	n, p, _ := idleCompactFixture(t)
	old := idleCompactionInput{
		At: time.Now().Add(-time.Hour), Policy: &idleCompactPolicy,
		Source: &proto.MessageSource{Kind: proto.SourceSupervision},
	}
	current := idleCompactPolicy
	current.IdleMinutes = 60
	now := time.Now()
	n.noteIdleCompactionInput(p.id, idleCompactionInput{At: now, Policy: &current})
	n.noteIdleCompactionInput(p.id, old)
	st, _ := n.state.get(p.id)
	if st.IdleCompaction.Policy != current || !st.IdleCompaction.Since.Equal(now) {
		t.Fatalf("older background preparation overwrote the newer user receipt: %+v", st.IdleCompaction)
	}
}

func TestIdleCompactionContextReductionRestartsClock(t *testing.T) {
	n, p, _ := idleCompactFixture(t)
	n.state.update(p.id, func(st *sessionState) bool {
		a := *st.IdleCompaction
		a.Tokens, a.Attempted = 450000, true
		st.IdleCompaction = &a
		return true
	})
	before := time.Now()
	n.recordIdleCompactionContext(p.id, 400000)
	st, _ := n.state.get(p.id)
	if st.IdleCompaction.Since.Before(before) || !st.IdleCompaction.Attempted {
		t.Fatalf("a reduction should restart the clock but not rearm above the threshold: %+v", st.IdleCompaction)
	}
}

// The managed-assistant route must carry compact_if_full into the pre-input gate and answer an already-running
// compaction with a delivered:"none" rpc refusal so the scheduler can retry (#32367). The decision and wait live in
// compactbeforeinput and are covered there with fakes; this pins the root key wiring and refusal envelope.
func TestExplicitCompactIfFullRouteRefusalDeliveredNone(t *testing.T) {
	n, p, sink := idleCompactFixture(t)
	p.declaredWindow, p.context = 200000, 190000
	p.compacting = true
	const marker = "route refusal marker 3c1e91"
	params := map[string]any{
		"session_id": p.id, "text": marker, "is_main": true,
		"compact_if_full": true, "client_msg_id": "ec-root-refusal-1", "origin_known": true,
	}
	_, err := n.handle(context.Background(), "assistant.send", mustJSON(params))
	if rpcCode(err) != assistantwire.CodeConversationCompacting {
		t.Fatalf("code = %q, want %q (err=%v)", rpcCode(err), assistantwire.CodeConversationCompacting, err)
	}
	var re *rpc.Error
	if !errors.As(err, &re) {
		t.Fatalf("refusal is not *rpc.Error: %T %v", err, err)
	}
	var data map[string]any
	if len(re.Data) > 0 {
		_ = json.Unmarshal(re.Data, &data)
	}
	if data["delivered"] != "none" {
		t.Fatalf("refusal must carry delivered:\"none\", got %v", data)
	}
	if strings.Contains(sink.String(), marker) || strings.Contains(sink.String(), `"/compact"`) {
		t.Fatalf("refused send must write neither the message nor /compact: %s", sink.String())
	}
}

// The explicit compact_if_full ask on a managed assistant (#32367). Unlike idle compaction, this is a caller that
// requires the compaction before its text goes in, so a failure or a still-running compaction must withhold the
// message and answer with a delivered:"none" refusal the scheduler can retry idempotently.
const (
	explicitFullWindow = 200000
	explicitFullTokens = 190000 // 95% of the window: over proto.ContextNearlyFullShare (0.85)
)

func explicitFullFixture(t *testing.T) (*Node, *assistantProc, *idleCompactSink) {
	t.Helper()
	n, p, sink := idleCompactFixture(t)
	p.declaredWindow = explicitFullWindow
	p.context = explicitFullTokens
	return n, p, sink
}

func explicitCompactParams(id, text, msgID string) map[string]any {
	return map[string]any{
		"session_id": id, "text": text, "is_main": true,
		"compact_if_full": true, "client_msg_id": msgID, "origin_known": true,
	}
}

func callExplicitAsync(ctx context.Context, n *Node, method string, params map[string]any) <-chan error {
	done := make(chan error, 1)
	go func() {
		raw, _ := json.Marshal(params)
		_, err := n.handle(ctx, method, raw)
		done <- err
	}()
	return done
}

func awaitExplicit(t *testing.T, done <-chan error) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-time.After(5 * time.Second):
		t.Fatal("explicit compact send did not finish")
		return nil
	}
}

// The gate's decision and wait are covered with fakes in compactbeforeinput; this pins the assistantSend wiring end
// to end: the compaction runs to completion before the user's text reaches the process, exactly once.
func TestExplicitCompactIfFullCompactsBeforeAssistantSend(t *testing.T) {
	n, p, sink := explicitFullFixture(t)
	const marker = "explicit follow-up marker 7f3a91"
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	done := callExplicitAsync(ctx, n, "assistant.send", explicitCompactParams(p.id, marker, "ec-ok-assistant-1"))
	select {
	case <-sink.compact:
	case <-time.After(3 * time.Second):
		t.Fatal("near-full assistant.send did not start /compact")
	}
	if strings.Contains(sink.String(), marker) {
		t.Fatal("user message was written before compaction finished")
	}
	idleCompactStream(n, p,
		`{"type":"system","subtype":"compact_boundary","compact_metadata":{"post_tokens":90000}}`,
		`{"type":"result","subtype":"success"}`)
	if err := awaitExplicit(t, done); err != nil {
		t.Fatalf("assistant.send after compaction: %v", err)
	}
	got := sink.String()
	ci, mi := strings.Index(got, `"/compact"`), strings.Index(got, marker)
	if ci < 0 || mi < 0 || ci > mi {
		t.Fatalf("want exactly one /compact before the user text: %s", got)
	}
	if c := strings.Count(got, `"/compact"`); c != 1 {
		t.Fatalf("/compact count = %d, want 1: %s", c, got)
	}
}

// A mid-turn, nearly full send must keep the base delivery behaviour: the message is written (or queued by the
// runtime) rather than hard-rejected. Starting /compact while a turn is active would interleave with its work, so
// the explicit gate skips itself and leaves compaction to the idle/after-turn pass. Non-scheduler callers
// (agent_send, PR-event route, wait wake) cannot retry a busy refusal, so rejecting here dropped their message.
func TestExplicitCompactIfFullBusyTurnFallsBackToDelivery(t *testing.T) {
	n, p, sink := explicitFullFixture(t)
	p.busy = true
	const marker = "busy marker 5d3b"
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	_, err := n.handle(ctx, "assistant.send", mustJSON(explicitCompactParams(p.id, marker, "ec-busy-turn-1")))
	if err != nil {
		t.Fatalf("a busy turn must still accept the message through the ordinary path, got %v", err)
	}
	got := sink.String()
	if strings.Contains(got, `"/compact"`) {
		t.Fatalf("a busy turn must not start an inline /compact: %s", got)
	}
	if !strings.Contains(got, marker) {
		t.Fatalf("busy-turn user text must be delivered to the process, got %s", got)
	}
}

// VkaZas follow-up (#32652): the session.send compact_if_full probe on a busy, nearly full managed assistant
// used to return conversation_busy with written=false. It must instead confirm delivery or queueing, never reject.
func TestExplicitCompactIfFullSessionSendBusyDeliversOrQueues(t *testing.T) {
	n, p, sink := explicitFullFixture(t)
	p.busy = true // a turn is active; this is the foregroundBusy signal the old refusal keyed on
	const marker = "session busy marker 6e4c"
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	res, err := n.handle(ctx, "session.send", mustJSON(explicitCompactParams(p.id, marker, "ec-session-busy-1")))
	if err != nil {
		t.Fatalf("session.send on a busy turn must not be rejected: %v", err)
	}
	if strings.Contains(sink.String(), marker) {
		return // delivered to the process; the runtime queues it behind the active turn
	}
	raw, _ := json.Marshal(res)
	var reply map[string]any
	_ = json.Unmarshal(raw, &reply)
	if reply["queued"] == true || reply["written"] == true {
		return
	}
	t.Fatalf("busy session.send was neither delivered nor queued: result=%s sink=%s", raw, sink.String())
}
