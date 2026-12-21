//go:build !node_shard || node_assistant

package node

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/compaction"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

func TestClaudeCompactionResult(t *testing.T) {
	const canceled = `{"type":"assistant","message":{"model":"<synthetic>","content":[{"type":"text","text":"Compaction canceled."}]},"parent_tool_use_id":null,"local_command_source":"<local-command-stdout>Compaction canceled.</local-command-stdout>"}`
	const emptyResult = `{"type":"result","subtype":"success","is_error":false,"result":""}`
	const providerError = `{"type":"result","subtype":"error_during_execution","is_error":true,"errors":["model unavailable"]}`
	const fallback = "没有压缩：对话太短，或者 Claude Code 没有执行 /compact"
	for _, tc := range []struct {
		name   string
		locale string
		lines  []string
		state  string
		text   string
	}{
		{"canceled", "", []string{canceled, emptyResult}, proto.CompactionFailed, "压缩已取消。请稍后再试。"},
		{"canceled in English", "en", []string{canceled, emptyResult}, proto.CompactionFailed, "Compaction was canceled. Try again in a moment."},
		{"canceled in Japanese", "ja", []string{canceled, emptyResult}, proto.CompactionFailed, "圧縮がキャンセルされました。しばらくしてからもう一度お試しください。"},
		{"unknown outcome", "", []string{emptyResult}, proto.CompactionFailed, fallback},
		{"real error", "", []string{providerError}, proto.CompactionFailed, "model unavailable"},
		{"real error after cancellation notice", "", []string{canceled, providerError}, proto.CompactionFailed, "model unavailable"},
		{"nonempty result after cancellation notice", "", []string{canceled, `{"type":"result","subtype":"success","is_error":false,"result":"Not enough messages to compact"}`}, proto.CompactionFailed, "Not enough messages to compact"},
		{"model text", "", []string{`{"type":"assistant","message":{"model":"example-model","content":[{"type":"text","text":"Compaction canceled."}]}}`, emptyResult}, proto.CompactionFailed, fallback},
		{"success", "", []string{`{"type":"system","subtype":"compact_boundary","compact_metadata":{"post_tokens":1234}}`, emptyResult}, proto.CompactionDone, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n := codexTestNode(t)
			in := &stdinBuf{}
			p := viewErrorsClaude(t, n, in)
			start := func() {
				t.Helper()
				if _, err := nodeCall(t, n, "assistant.compact", map[string]any{"session_id": p.id, "lang": tc.locale}); err != nil {
					t.Fatal(err)
				}
				if st, _ := n.state.get(p.id); st.Compaction == nil || st.Compaction.State != proto.CompactionRunning {
					t.Fatalf("after starting: %+v", st.Compaction)
				}
			}
			start()
			if !strings.Contains(in.String(), `"/compact"`) {
				t.Fatalf("no /compact written: %s", in.String())
			}
			idleCompactStream(n, p, tc.lines...)
			if st, _ := n.state.get(p.id); st.Compaction == nil || st.Compaction.State != tc.state || st.Compaction.Error != tc.text || st.Compaction.FinishedAt == nil {
				t.Fatalf("after result: %+v, want %s with %q", st.Compaction, tc.state, tc.text)
			}
			start()
			idleCompactStream(n, p, emptyResult)
			if st, _ := n.state.get(p.id); st.Compaction == nil || st.Compaction.State != proto.CompactionFailed || st.Compaction.Error != fallback {
				t.Fatalf("next compaction inherited the previous result: %+v", st.Compaction)
			}
		})
	}
}

func TestColdAssistantCompactionUsesCurrentManagedWindow(t *testing.T) {
	f := cliTestBash(t)
	f.fakeLaunch(t)
	f.fh.setCatalog("compact", nil)
	const launcher = "compact-gateway"
	f.n.setManaged([]proto.ManagedLauncher{{Name: launcher, Model: "example-model"}})
	for _, tc := range []struct {
		name  string
		reply map[string]any
		want  int
	}{
		{"current window", map[string]any{"launcher": launcher, "main_compact_window": 400_000, "origin_known": true}, 400_000},
		{"older hub omits window", map[string]any{"launcher": launcher, "origin_known": true}, 200_000},
		{"hub decision unavailable", nil, 200_000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f.fh.mu.Lock()
			f.fh.model = tc.reply
			f.fh.mu.Unlock()
			id, cwd := newUUID(), t.TempDir()
			path := filepath.Join(cwd, id+".jsonl")
			writeFile(t, path, `{"type":"user","message":{"role":"user","content":"previous turn"}}`+"\n")
			f.n.setPath(id, path)
			f.n.state.put(id, sessionState{Launcher: launcher, Cwd: cwd, ConfigDir: "default", IsMain: true, MainCompactWindow: 200_000, OriginKnown: true})

			if err := f.n.assistantCompact(t.Context(), id, false); err != nil {
				t.Fatal(err)
			}
			p := f.proc(id)
			if p == nil || p.startupCatalog() != "compact" {
				t.Fatal("cold compaction did not start Claude with the catalog")
			}
			if got := envValue(p.cmd.Env, "CLAUDE_CODE_AUTO_COMPACT_WINDOW"); got != strconv.Itoa(tc.want) {
				t.Fatalf("cold compaction window = %q, want %d", got, tc.want)
			}
			if p.declaredWindow != tc.want {
				t.Fatalf("declared window = %d, want %d", p.declaredWindow, tc.want)
			}
		})
	}
}

func TestAssistantManualCompactionRejectsCanceledExternalRequest(t *testing.T) {
	n := assistantNode(t)
	const id = "11111111-2222-3333-4444-555555555555"
	launcher := proto.ExternalLauncherName("example-adapter", "example-target")
	in := &stdinBuf{}
	p := &assistantProc{id: id, agent: "claude", launcher: launcher, stdin: in}
	n.processes.Register(id, "", p)
	n.state.put(id, sessionState{Launcher: launcher})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	if code := refusalCode(n.assistantCompact(ctx, id, false)); code != "adapter_unavailable" {
		t.Fatalf("canceled external compaction: %q", code)
	}
	if in.Len() != 0 || p.compacting || p.compacted || p.manual {
		t.Fatal("a canceled external compaction wrote input or changed the process")
	}
	if st, _ := n.state.get(id); st.Compaction != nil || n.externalStarts.has(id) {
		t.Fatal("a canceled external compaction recorded a start or retained its startup token")
	}
}

// The user's compaction: refused while the conversation answers or compacts, /compact sent otherwise; it is running
// until the boundary comes (done), the turn ends without one (failed, with claude's words), or the process is gone.
func TestAssistantManualCompaction(t *testing.T) {
	n := assistantNode(t)
	const id = "11111111-2222-3333-4444-555555555555"
	in := &stdinBuf{}
	p := &assistantProc{id: id, agent: "claude", stdin: in, busy: true}
	n.processes.Register(id, "", p)
	stream := func(lines ...string) { n.readAssistant(p, strings.NewReader(strings.Join(lines, "\n")+"\n")) }
	state := func() proto.Compaction {
		t.Helper()
		st, _ := n.state.get(id)
		if st.Compaction == nil {
			t.Fatal("no compaction recorded")
		}
		return *st.Compaction
	}

	if code := refusalCode(n.assistantCompact(t.Context(), id, false)); code != "busy" {
		t.Fatalf("while it answers: %q", code)
	}
	p.busy = false
	if err := n.assistantCompact(t.Context(), id, true); err != nil { // only_running (the hub's, #8253): it runs
		t.Fatal(err)
	}
	if got := strings.TrimSpace(in.String()); got != `{"message":{"content":"/compact","role":"user"},"type":"user"}` {
		t.Fatalf("sent %s", got)
	}
	if c := state(); c.State != proto.CompactionRunning || c.StartedAt.IsZero() || c.FinishedAt != nil {
		t.Fatalf("started: %+v", c)
	}
	if code := refusalCode(n.assistantCompact(t.Context(), id, false)); code != "compacting" {
		t.Fatalf("twice: %q", code)
	}
	stream(`{"type":"system","subtype":"compact_boundary","compact_metadata":{"trigger":"manual","pre_tokens":180902,"post_tokens":9500}}`,
		`{"type":"result","subtype":"success"}`)
	if c := state(); c.State != proto.CompactionDone || c.FinishedAt == nil || c.Error != "" {
		t.Fatalf("after the boundary: %+v", c)
	}
	// An automatic compaction in a turn of its own is not the user's: what they see stays.
	stream(`{"type":"system","subtype":"compact_boundary","compact_metadata":{"trigger":"auto"}}`)
	if c := state(); c.State != proto.CompactionDone {
		t.Fatalf("an automatic one: %+v", c)
	}

	if err := n.assistantCompact(t.Context(), id, false); err != nil {
		t.Fatal(err)
	}
	stream(`{"type":"result","subtype":"success","is_error":false,"result":"Error: Not enough messages to compact."}`)
	if c := state(); c.State != proto.CompactionFailed || c.Error != "Error: Not enough messages to compact." {
		t.Fatalf("without a boundary: %+v", c)
	}
	p.mu.Lock()
	compacting := p.compacting
	p.mu.Unlock()
	if compacting {
		t.Fatal("still compacting after the turn ended")
	}

	if err := n.assistantCompact(t.Context(), id, false); err != nil {
		t.Fatal(err)
	}
	n.sweepCompactions()
	if c := state(); c.State != proto.CompactionRunning {
		t.Fatalf("its process is still there: %+v", c)
	}
	n.processes.Forget(id, "", n.processes.Session(id)) // it exited, or the node restarted under it
	n.sweepCompactions()
	if c := state(); c.State != proto.CompactionFailed || !strings.Contains(c.Error, "进程退出") {
		t.Fatalf("its process is gone: %+v", c)
	}
	s := proto.Session{SessionID: id}
	n.decorate(&s)
	if s.Compaction == nil || s.Compaction.State != proto.CompactionFailed {
		t.Fatalf("on the session list: %+v", s.Compaction)
	}
}

// The node's manual path is independent of the main-only automatic policy: every Assistant process can compact.
func TestAssistantManualCompactionDoesNotRequireMain(t *testing.T) {
	for _, main := range []bool{true, false} {
		name := "non-main"
		if main {
			name = "main"
		}
		t.Run(name, func(t *testing.T) {
			n := assistantNode(t)
			const id = "11111111-2222-3333-4444-555555555555"
			n.state.put(id, sessionState{IsMain: main})
			in := &stdinBuf{}
			p := &assistantProc{id: id, agent: "claude", stdin: in, busy: true}
			n.processes.Register(id, "", p)
			if code := refusalCode(n.assistantCompact(t.Context(), id, false)); code != "busy" {
				t.Fatalf("answering: %q", code)
			}
			p.busy = false
			if err := n.assistantCompact(t.Context(), id, false); err != nil {
				t.Fatal(err)
			}
			if got := strings.TrimSpace(in.String()); got != `{"message":{"content":"/compact","role":"user"},"type":"user"}` {
				t.Fatalf("not compacting the selected conversation: %s", got)
			}
			if code := refusalCode(n.assistantCompact(t.Context(), id, false)); code != "compacting" {
				t.Fatalf("already compacting: %q", code)
			}
			n.readAssistant(p, strings.NewReader(
				"{\"type\":\"system\",\"subtype\":\"compact_boundary\",\"compact_metadata\":{\"trigger\":\"manual\",\"pre_tokens\":380000,\"post_tokens\":9500}}\n"+
					"{\"type\":\"result\",\"subtype\":\"success\"}\n"))
			st, _ := n.state.get(id)
			if st.IsMain != main || st.Compaction == nil || st.Compaction.State != proto.CompactionDone || st.Compaction.FinishedAt == nil {
				t.Fatalf("compaction did not finish or changed the main flag: %+v", st)
			}
		})
	}
}

func TestCompactDiscussionReload(t *testing.T) {
	n := assistantNode(t)
	n.dir = t.TempDir()
	const id = reportSession
	st := sessionState{Launcher: "claude", CompactProfile: compaction.Discussion()}
	n.state.put(id, st)
	n.setPath(id, writeRefusalTranscript(t, n, id, `{"type":"user","sessionId":"`+id+`","message":{"content":"Tail?"}}`))
	n.state.beginLoad()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	if n.captureCompactEvidence(ctx, id, st) || ctx.Err() == nil || compaction.Load(n.dir, id) != "" {
		t.Fatal("published before state load")
	}
	n.state.update(id, func(v *sessionState) bool {
		v.DiscussionLedger = `{"version":1,"revision":3,"session":"` + id + `","Question":["Tail"],"Evidence":["local.md:1"]}`
		return true
	})
	st.DiscussionLedger = `{"version":1,"revision":3,"session":"` + id + `","Question":["Original"]}`
	n.state.merge(map[string]sessionState{id: st})
	n.state.endLoad()
	loaded, _ := n.state.get(id)
	if !strings.Contains(loaded.DiscussionLedger, "local.md:1") || !n.captureCompactEvidence(t.Context(), id, st) || !strings.Contains(compaction.Load(n.dir, id), "Original") {
		t.Fatal("lost loaded question")
	}
}

func TestCompactIdleRequiresDiscussionCheckpoint(t *testing.T) {
	n := assistantNode(t)
	const id = "11111111-2222-3333-4444-555555555555"
	n.state.put(id, sessionState{Launcher: "claude", CompactProfile: compaction.Discussion(), CompactInstructions: "discussion"})
	proc, in := reapTestProc(id, 2*assistantIdleTimeout)
	n.processes.Register(id, "", proc)
	n.compactIdle(proc)
	if closes, writes := in.counts(); closes != 1 || writes != 0 || n.processes.Session(id) != nil || !proc.compacted {
		t.Fatal("did not release the idle process without compacting")
	}
	proc, _ = reapTestProc(id, 2*assistantIdleTimeout)
	buf := &stdinBuf{}
	proc.stdin = buf
	n.processes.Register(id, "", proc)
	n.dir = t.TempDir()
	n.setPath(id, writeRefusalTranscript(t, n, id, `{"type":"user","sessionId":"`+id+`","message":{"content":"Check guide.md:42?"}}`))
	req := sockRequest{Input: json.RawMessage(`{"hook_event_name":"PreCompact","session_id":"` + id + `"}`)}
	owns := func(session string) bool { return session == id }
	if leaked, _ := n.handleHookWithResult(t.Context(), req, func(string) bool { return false }, nil); leaked != nil || compaction.Load(n.dir, id) != "" {
		t.Fatal("foreign hook accessed discussion")
	}
	out, err := n.handleHookWithResult(t.Context(), req, owns, nil)
	if block, ok := out.(string); err != nil || !ok || !strings.Contains(block, "guide.md:42") || !strings.Contains(compaction.Load(n.dir, id), "guide.md:42") {
		t.Fatal("missing hook output", out, err)
	}
	n.compactIdle(proc)
	if !strings.Contains(buf.String(), "/compact discussion") {
		t.Fatal(buf.String())
	}
	n.contextCompacted(id)
	st, _ := n.state.get(id)
	evidence := compaction.Restore(compaction.Load(n.dir, id), st.CompactProfile)
	recovery := prompts.RenderCompactRecovery(prompts.CompactRecovery{Language: "en", ID: st.RecoveryPending, Evidence: evidence})
	block, _ := n.turnContext(id, contextAnswer{RecoveryID: st.RecoveryPending, Recovery: recovery})
	const user = "<tag> Correction: check next.md:10"
	msg := block + "\n" + user
	if !strings.Contains(block, "guide.md:42") || transcript.DisplayUserPrompt(proto.Item{Text: msg}) != user || strings.TrimSpace(compat.StripContextBlocks(msg, "", true)) != user {
		t.Fatal(msg)
	}
	line, _ := json.Marshal(map[string]any{"type": "user", "sessionId": id, "message": map[string]string{"content": msg}})
	file := writeRefusalTranscript(t, n, id, string(line))
	if !compaction.Capture(t.Context(), n.dir, id, file, st.CompactProfile) {
		t.Fatal("second capture failed")
	}
	if got := compaction.Load(n.dir, id); strings.Contains(got, "guide.md:42") || !strings.Contains(got, "next.md:10") {
		t.Fatal(got)
	}
	n.setPath(id, file)
	out, err = n.handleHookWithResult(t.Context(), req, owns, nil)
	merged, ok := out.(string)
	if !ok || err != nil || strings.Count(merged, "guide.md:42") != 2 || !strings.Contains(merged, "next.md:10") {
		t.Fatal("missing merged discussion", out, err)
	}
	n.state.update(id, func(v *sessionState) bool { v.CompactInstructions = ""; return true })
	if out, err = n.handleHookWithResult(t.Context(), req, owns, nil); err != nil || out != nil {
		t.Fatal("disabled instructions emitted text")
	}
	n.state.update(id, func(v *sessionState) bool {
		v.CompactProfile = compaction.Delivery()
		v.CompactInstructions = "delivery"
		return true
	})
	if out, err = n.handleHookWithResult(t.Context(), req, owns, nil); err != nil || out != nil {
		t.Fatal("delivery emitted discussion data", out, err)
	}
}

// Compacting a meeting's room whose process is not running (#8253: the hub compacts long meetings' rooms) starts it as
// any resume of the room does: the strict MCP config with only its meeting tools, exactly the built-ins the room is
// granted (#29908: web lookups, never a shell or file tool), the project's setting sources and its own settings, never
// the assistant's flags. The hub asks only_running, which refuses not_running instead: its process exited since the
// hub saw it running, and it is not started only to be compacted.
func TestCompactingAStoppedRoomKeepsItsRestrictions(t *testing.T) {
	fakeClaudeHomeBash(t, fakeClaudeSignedIn+"for a in \"$@\"; do printf ' [%s]' \"$a\"; done > \"$HOME/args-$$\"\nread line\necho '{\"type\":\"system\",\"subtype\":\"init\"}'\nsleep 30\n")
	n := codexTestNode(t)
	n.dir = filepath.Join(os.Getenv("HOME"), ".persona")
	if err := os.MkdirAll(n.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	withFakeHub(t, n)
	rec, room := "0f8fad5b-d9cb-469f-a165-70867728950e", "7d4a3c1e-1111-4222-8333-444455556666"
	out, err := n.assistantGuestPrepare(json.RawMessage(`{"dir":".persona/guest-meeting/` + rec + `","claude_md":"# room","kind":"meeting"}`))
	if err != nil {
		t.Fatal(err)
	}
	cwd, _ := out.(map[string]any)["cwd"].(string)
	tools := []string{"meeting_lines", "meeting_earlier", "meeting_topics_set"}
	if _, err := n.assistantSend(withNewID(withGuestKind(context.Background(), tools, guestMeeting), room), "", cwd, "claude", "the meeting's header", nil, "", ""); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { n.stopAssistant(room) })
	started := startedArgs(t, "[--session-id] ["+room+"]") // the room's own start, before anything else runs
	st, _ := n.state.get(room)
	transcript := filepath.Join(n.assistantConfigPath(st.ConfigDir), "projects", claudeProjectName(cwd), room+".jsonl")
	if err := os.MkdirAll(filepath.Dir(transcript), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(transcript, []byte(`{"type":"user","message":{"role":"user","content":"the meeting's header"}}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	n.setPath(room, transcript)
	n.stopAssistant(room) // idle long enough: let go

	// The hub compacting it asks only_running: refused, nothing starts, no compaction is recorded.
	if code := refusalCode(n.assistantCompact(context.Background(), room, true)); code != "not_running" {
		t.Fatalf("only_running on a room that is not running: %q", code)
	}
	n.mu.Lock()
	p := n.processes.Session(room)
	n.mu.Unlock()
	if st, _ := n.state.get(room); p != nil || st.Compaction != nil {
		t.Fatalf("only_running started it: process %v, compaction %+v", p != nil, st.Compaction)
	}
	if err := n.assistantCompact(context.Background(), room, false); err != nil {
		t.Fatal(err)
	}
	line := startedArgs(t, "[--resume] ["+room+"]")
	for _, want := range []string{"[--strict-mcp-config]", "[--setting-sources] [project]"} {
		if !strings.Contains(line, want) {
			t.Fatalf("the room's process for its compaction has no %s: %s", want, line)
		}
	}
	// The same --tools and --allowedTools as every process of the room: what its own state grants it, read the way any
	// resume of it reads it, and what it got when it started.
	st, _ = n.state.get(room)
	_, _, kind, granted, _ := n.guestSessionInfo(room, cwd)
	roomFlags := n.guestMCPAndTools(room, kind, granted, meetingWebReadAllowed(kind, st.GuestWebRead), !n.hubSupportsPersonaContracts())
	for _, flag := range []string{"--tools", "--allowedTools"} {
		want := flagAfter(t, roomFlags, flag)
		if got := argsLineFlag(t, line, flag); got != want {
			t.Fatalf("the room's process for its compaction has %s %q, the room's own %q: %s", flag, got, want, line)
		}
		if got := argsLineFlag(t, started, flag); got != want {
			t.Fatalf("the room started with %s %q, its state grants %q: %s", flag, got, want, started)
		}
	}
	// Every meeting tool the room was given, and nothing beyond them but the built-ins --tools grants: no shell or file
	// tool, and none of the assistant's own.
	builtins := strings.Split(argsLineFlag(t, line, "--tools"), ",")
	allowed := strings.Split(argsLineFlag(t, line, "--allowedTools"), ",")
	for _, mcp := range compat.MCPAllowedToolNames(canonicalGuestTools(tools), !n.hubSupportsPersonaContracts()) {
		if !slices.Contains(allowed, mcp) {
			t.Fatalf("the room's process for its compaction is not allowed %s: %s", mcp, line)
		}
	}
	for _, name := range allowed {
		if !strings.HasPrefix(name, "mcp__") && !slices.Contains(builtins, name) {
			t.Fatalf("the room's process for its compaction is allowed %s, a built-in it is not given: %s", name, line)
		}
	}
	for _, name := range append(builtins, allowed...) {
		if slices.Contains([]string{"Bash", "PowerShell", "Read", "Write", "Edit", "MultiEdit", "NotebookEdit", "Glob", "Grep", "LS", "Monitor", "Skill", "Agent"}, name) {
			t.Fatalf("the room's process for its compaction has the shell or file tool %s: %s", name, line)
		}
	}
	if strings.Contains(line, claudeShellBuiltins(runtime.GOOS, assistantBuiltinTools)) {
		t.Fatalf("the room's process got the assistant's tools: %s", line)
	}
	assertGuestSettings(t, line, "assistant-room-"+room+".json", cwd)
	if st, _ := n.state.get(room); st.Compaction == nil || st.Compaction.State != proto.CompactionRunning {
		t.Fatalf("compaction %+v", st.Compaction)
	}
}

// flagAfter is the value following flag in a process's flags, which hold it once.
func flagAfter(t *testing.T, flags []string, flag string) string {
	t.Helper()
	i := slices.Index(flags, flag)
	if i < 0 || i+1 >= len(flags) || slices.Contains(flags[i+1:], flag) {
		t.Fatalf("%s is not given exactly once with a value: %q", flag, flags)
	}
	return flags[i+1]
}

// argsLineFlag is the value following flag in an arguments line ("[a] [b]…") a fake claude of fakeClaudeHome wrote,
// which holds it once: a second one would override the first.
func argsLineFlag(t *testing.T, line, flag string) string {
	t.Helper()
	marker := "[" + flag + "] ["
	if strings.Count(line, marker) != 1 {
		t.Fatalf("%s is not given exactly once with a value: %s", flag, line)
	}
	_, after, _ := strings.Cut(line, marker)
	value, _, _ := strings.Cut(after, "]")
	return value
}

// A guest whose process is not running and whose launcher runs another agent by now (a meeting's room, an
// extension's guest) is never compacted: its process would start on that agent, with its own tools and the owner's
// setup. Refused before anything starts, and no compaction is recorded as running; spawnAssistant refuses it to any
// other caller too.
func TestCompactingAGuestOnAnotherAgentIsRefused(t *testing.T) {
	n := codexTestNode(t)
	n.dir = filepath.Join(n.home, ".persona")
	withFakeHub(t, n)
	probedLaunchers(t, map[string]string{"work": "codex"})
	room, guest := "7d4a3c1e-1111-4222-8333-444455556666", "8e5b4d2f-2222-4333-8444-555566667777"
	dir := n.assistantDirOf(".persona/guest-meeting/0f8fad5b-d9cb-469f-a165-70867728950e")
	n.state.put(room, sessionState{Launcher: "work", Cwd: dir, Guest: []string{"meeting_lines"}, GuestKind: guestMeeting})
	n.state.put(guest, sessionState{Launcher: "work", Cwd: filepath.Join(n.dir, "guest"), Guest: []string{"lark_send"}})
	for _, id := range []string{room, guest} {
		transcript := filepath.Join(n.home, ".claude", "projects", "x", id+".jsonl")
		if err := os.MkdirAll(filepath.Dir(transcript), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(transcript, []byte(`{"type":"user","message":{"role":"user","content":"x"}}`+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		n.setPath(id, transcript)
		if err := n.assistantCompact(context.Background(), id, false); !errors.Is(err, errGuestAgent) {
			t.Fatalf("%s on a Codex launcher compacted: %v", id, err)
		}
		if _, err := n.spawnAssistant(id, dir, "work", true, false); !errors.Is(err, errGuestAgent) {
			t.Fatalf("%s started on a Codex launcher: %v", id, err)
		}
		n.mu.Lock()
		p := n.processes.Session(id)
		n.mu.Unlock()
		if st, _ := n.state.get(id); p != nil || st.Compaction != nil {
			t.Fatalf("%s: process %v, compaction %+v", id, p != nil, st.Compaction)
		}
	}
}

// The hub compacting a meeting's room (#8253) asks only_running: the room's process exited since the hub saw it running
// (let go in a quiet spell), so it is refused not_running, a refusal the hub tries again after, and nothing starts:
// neither its process nor a compaction. Without only_running (the owner's compaction, an older hub) it starts as before.
func TestCompactingOnlyRunningLeavesAStoppedOneAlone(t *testing.T) {
	n := codexTestNode(t)
	n.dir = filepath.Join(n.home, ".persona")
	withFakeHub(t, n)
	probedLaunchers(t, map[string]string{"room-cc": "claude"})
	room := "7d4a3c1e-1111-4222-8333-444455556666"
	dir := n.assistantDirOf(".persona/guest-meeting/0f8fad5b-d9cb-469f-a165-70867728950e")
	n.state.put(room, sessionState{Launcher: "room-cc", Cwd: dir, Guest: []string{"meeting_lines"}, GuestKind: guestMeeting})
	transcript := filepath.Join(n.home, ".claude", "projects", "x", room+".jsonl")
	if err := os.MkdirAll(filepath.Dir(transcript), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(transcript, []byte(`{"type":"user","message":{"role":"user","content":"x"}}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	n.setPath(room, transcript)
	err := n.assistantCompact(context.Background(), room, true)
	if code := refusalCode(err); code != "not_running" {
		t.Fatalf("only_running on a room that is not running: %v", err)
	}
	n.mu.Lock()
	p := n.processes.Session(room)
	n.mu.Unlock()
	if st, _ := n.state.get(room); p != nil || st.Compaction != nil {
		t.Fatalf("only_running: process %v, compaction %+v", p != nil, st.Compaction)
	}
}

func TestColdAssistantCompactionPullsWithheldManagedSecretsAndSanitizes(t *testing.T) {
	t.Run("pulls_withheld_managed_secrets_and_preserves_persisted_flags", func(t *testing.T) {
		f := cliTestBash(t)
		f.fakeLaunch(t)
		const launcher = "compact-withheld"
		h := &pullHub{answer: func(name string) (any, error) {
			return map[string]any{"launcher": proto.ManagedLauncher{
				Name:    name,
				BaseURL: "https://gw.example.com",
				Model:   "example-model",
				APIKey:  "sk-compact-pulled-secret",
			}}, nil
		}}
		withPullHub(t, f.n, h)
		entry := proto.ManagedLauncher{
			Name:     launcher,
			BaseURL:  "https://gw.example.com",
			Model:    "example-model",
			Delivery: proto.DeliveryOnDemand,
			Rev:      "r1",
		}
		f.n.setCatalog([]proto.ManagedLauncher{entry.Public()})

		id, cwd := newUUID(), t.TempDir()
		path := filepath.Join(cwd, id+".jsonl")
		writeFile(t, path, `{"type":"user","message":{"role":"user","content":"previous turn"}}`+"\n")
		f.n.setPath(id, path)
		f.n.state.put(id, sessionState{
			Launcher:         launcher,
			Cwd:              cwd,
			ConfigDir:        "default",
			Model:            "example-model",
			ModelEffort:      "high",
			ModelFingerprint: "fp-compact",
			FollowsSetting:   true,
			Origin:           "user",
			OriginKnown:      true,
		})

		if err := f.n.assistantCompact(t.Context(), id, false); err != nil {
			t.Fatalf("cold assistantCompact with withheld managed launcher failed: %v", err)
		}
		if h.count() != 1 {
			t.Fatalf("launchers.pull count = %d, want 1", h.count())
		}
		if got, ok := f.n.managedLauncher(launcher); !ok || got.Withheld || got.APIKey != "sk-compact-pulled-secret" {
			t.Fatalf("managedLauncher(%q) = %+v (ok=%v), want pulled secret", launcher, got, ok)
		}
		p := f.proc(id)
		if p == nil {
			t.Fatal("cold compaction did not start Claude")
		}
		if !p.model.FollowsSetting || !p.model.PersistedModel {
			t.Fatalf("expected FollowsSetting and PersistedModel to be preserved, got %+v", p.model)
		}
	})

	t.Run("sanitizes_invalid_persisted_model_and_effort", func(t *testing.T) {
		f := cliTestBash(t)
		f.fakeLaunch(t)
		const launcher = "compact-sanitize"
		f.n.setManaged([]proto.ManagedLauncher{{Name: launcher, Model: "example-model"}})

		id, cwd := newUUID(), t.TempDir()
		path := filepath.Join(cwd, id+".jsonl")
		writeFile(t, path, `{"type":"user","message":{"role":"user","content":"previous turn"}}`+"\n")
		f.n.setPath(id, path)
		f.n.state.put(id, sessionState{
			Launcher:         launcher,
			Cwd:              cwd,
			ConfigDir:        "default",
			Model:            "not a valid model",
			ModelEffort:      "ultra", // Codex-only effort, invalid for Claude
			ModelFingerprint: "fp-legacy-bad",
			Origin:           "user",
			OriginKnown:      true,
		})

		if err := f.n.assistantCompact(t.Context(), id, false); err != nil {
			t.Fatalf("cold assistantCompact with malformed model/effort failed: %v", err)
		}
		p := f.proc(id)
		if p == nil {
			t.Fatal("cold compaction did not start Claude")
		}
		if p.model.Model != "" || p.model.Effort != "" || p.model.PersistedModel {
			t.Fatalf("expected sanitized execution on cold-compacted process, got %+v", p.model)
		}
	})

	t.Run("sanitizes_incompatible_effort_with_valid_persisted_model", func(t *testing.T) {
		f := cliTestBash(t)
		f.fakeLaunch(t)
		const launcher = "compact-effort-sanitize"
		f.n.setManaged([]proto.ManagedLauncher{{Name: launcher, Model: "example-model"}})

		id, cwd := newUUID(), t.TempDir()
		path := filepath.Join(cwd, id+".jsonl")
		writeFile(t, path, `{"type":"user","message":{"role":"user","content":"previous turn"}}`+"\n")
		f.n.setPath(id, path)
		f.n.state.put(id, sessionState{
			Launcher:         launcher,
			Cwd:              cwd,
			ConfigDir:        "default",
			Model:            "example-model",
			ModelEffort:      "ultra", // Codex-only effort, invalid for Claude
			ModelFingerprint: "fp-effort-bad",
			Origin:           "user",
			OriginKnown:      true,
		})

		if err := f.n.assistantCompact(t.Context(), id, false); err != nil {
			t.Fatalf("cold assistantCompact with incompatible persisted effort failed: %v", err)
		}
		p := f.proc(id)
		if p == nil {
			t.Fatal("cold compaction did not start Claude")
		}
		if p.model.Model != "example-model" || p.model.Effort != "" {
			t.Fatalf("expected valid model preserved and incompatible effort cleared, got %+v", p.model)
		}
	})

	t.Run("refuses_when_withheld_managed_pull_fails", func(t *testing.T) {
		f := cliTestBash(t)
		f.fakeLaunch(t)
		const launcher = "compact-refused"
		h := &pullHub{answer: func(name string) (any, error) {
			return nil, errors.New("hub refused managed pull")
		}}
		withPullHub(t, f.n, h)
		entry := proto.ManagedLauncher{
			Name:     launcher,
			BaseURL:  "https://gw.example.com",
			Model:    "example-model",
			Delivery: proto.DeliveryOnDemand,
			Rev:      "r1",
		}
		f.n.setCatalog([]proto.ManagedLauncher{entry.Public()})

		id, cwd := newUUID(), t.TempDir()
		path := filepath.Join(cwd, id+".jsonl")
		writeFile(t, path, `{"type":"user","message":{"role":"user","content":"previous turn"}}`+"\n")
		f.n.setPath(id, path)
		f.n.state.put(id, sessionState{
			Launcher:    launcher,
			Cwd:         cwd,
			ConfigDir:   "default",
			Origin:      "user",
			OriginKnown: true,
		})

		if err := f.n.assistantCompact(t.Context(), id, false); err == nil {
			t.Fatal("expected cold assistantCompact to fail when launchers.pull fails")
		}
		if h.count() != 1 {
			t.Fatalf("launchers.pull count = %d, want 1", h.count())
		}
		if p := f.proc(id); p != nil {
			t.Fatalf("process should not start when managed pull fails: %+v", p)
		}
		if st, _ := f.n.state.get(id); st.Compaction != nil {
			t.Fatalf("compaction should not be marked running when managed pull fails: %+v", st.Compaction)
		}
	})
}
