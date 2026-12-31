//go:build !node_shard || node_assistant

package node

import (
	"github.com/nwverse/persona/server/internal/node/agentexec/claude"

	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/modelhttp"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	sessionassistant "github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestAssistantResumesTranscriptInItsUndiscoveredProfile(t *testing.T) {
	f := cliTestBash(t)
	n := f.n
	f.fakeLaunch(t)
	testSetScan(n, func() map[int]claude.ProcEnv { return nil })
	n.setManaged([]proto.ManagedLauncher{{Name: "gateway", Kind: "api", API: "messages", Model: "gateway-model"}})
	cwd := t.TempDir()
	id := prepareClearSegment(t, n, "gateway", cwd, "gateway-model")
	if _, err := sendPreparedClear(t, n, id, true); err != nil {
		t.Fatal(err)
	}
	f.idle(t, id)
	n.stopAllAssistants()
	profile := filepath.Join(n.dir, "profiles", "gateway")
	if st, _ := recordtest.Get(n.state, id); st.ConfigDir != profile {
		t.Fatalf("saved profile = %q, want %q", st.ConfigDir, profile)
	}
	blockDirProbeFor(t, n, profile)
	writeProfileTranscript(t, profile, cwd, id)
	if path := n.transcriptPath(id); path != "" {
		t.Fatalf("discovery unexpectedly found %q", path)
	}
	starts := f.file("cli-argv")
	if _, err := nodeCall(t, n, "assistant.send", map[string]any{
		"session_id": id, "segment_epoch": 2, "text": "Second real input.",
	}); err != nil {
		t.Fatal(err)
	}
	if args := strings.TrimPrefix(f.file("cli-argv"), starts); !strings.Contains(args, "--resume "+id) || strings.Contains(args, "--session-id") {
		t.Fatalf("cold start args: %s", args)
	}
	if got := strings.TrimSpace(f.file("cli-profile")); got != profile {
		t.Fatalf("CLI started in %q, want %q", got, profile)
	}
}

func TestAssistantSessionIDRefusal(t *testing.T) {
	const id = "a5500000-0000-4000-8000-000000000501"
	const collision = "Error: Session ID " + id + " is already in use."
	const resumeError = "Error: Could not resume this session."
	for _, tc := range []struct {
		name      string
		idParam   string
		profile   string
		resumeErr string
		wantErr   string
		starts    int
	}{
		{name: "existing conversation", idParam: "session_id", starts: 2},
		{name: "new conversation with chosen id", idParam: "new_session_id", wantErr: collision, starts: 1},
		{name: "resume also refused", idParam: "session_id", resumeErr: resumeError, wantErr: resumeError, starts: 2},
		{name: "blocked profile", idParam: "session_id", profile: "blocked", wantErr: collision, starts: 1},
		{name: "another Persona's profile", idParam: "session_id", profile: "foreign", wantErr: collision, starts: 1},
		{name: "out-of-scope transcript", idParam: "session_id", profile: "scoped", wantErr: collision, starts: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := cliTestBash(t)
			cwd := t.TempDir()
			profile, recordedCwd := "default", cwd
			switch tc.profile {
			case "blocked":
				profile = filepath.Join(f.n.dir, "profiles", "claude")
				testSetScan(f.n, func() map[int]claude.ProcEnv { return nil })
				testSetBlocked(f.n, []string{profile})
			case "foreign":
				profile = filepath.Join(t.TempDir(), ".persona", "profiles", "claude")
			case "scoped":
				profile, recordedCwd = filepath.Join(f.dir, "profile"), t.TempDir()
				f.n.sessionScope = &nodeSessionScope{dir: cwd, claude: profile}
			}
			if tc.idParam == "session_id" {
				recordtest.Put(f.n.state, id, recordtest.Row{Launcher: "claude", Cwd: cwd, ConfigDir: profile})
			}
			if tc.profile != "" {
				writeProfileTranscript(t, profile, recordedCwd, id)
				if path := f.n.transcriptPath(id); path != "" {
					t.Fatalf("discovery unexpectedly found %q", path)
				}
			}
			writeFile(t, filepath.Join(f.dir, "refuse-session-id"), "  "+collision+"  \r\n")
			if tc.resumeErr != "" {
				writeFile(t, filepath.Join(f.dir, "refuse-resume"), tc.resumeErr+"\n")
			}
			_, err := nodeCall(t, f.n, "assistant.send", map[string]any{
				tc.idParam: id, "launcher": "claude", "cwd": cwd, "text": "deliver once", "permission_mode": "acceptEdits", "effort": "high",
			})
			if tc.wantErr == "" {
				if err != nil {
					t.Fatal(err)
				}
				f.idle(t, id)
				if p := f.proc(id); p == nil || p.RunnerProc() == nil {
					t.Fatal("replacement is not runner-hosted")
				}
				if in := f.file("stdin.jsonl"); strings.Count(in, `"type":"user"`) != 1 || !strings.Contains(in, "deliver once") ||
					!strings.Contains(in, `"mode":"acceptEdits"`) || !strings.Contains(in, `"effortLevel":"high"`) {
					t.Fatalf("replacement input: %s", in)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.wantErr) || strings.Contains(f.file("stdin.jsonl"), `"type":"user"`) {
				t.Fatalf("send error = %v, want %q and no user input", err, tc.wantErr)
			}
			starts := strings.Split(strings.TrimSpace(f.file("cli-argv")), "\n")
			if len(starts) != tc.starts || !strings.Contains(starts[0], "--session-id "+id) ||
				(tc.starts == 2 && !strings.Contains(starts[1], "--resume "+id)) {
				t.Fatalf("starts: %q", starts)
			}
		})
	}
}

// An older hub still names a runtime (assistant.warm, assistant.send, session.send, a guest's start and a meeting's
// room): the node ignores it. Every conversation starts on the CLI command (claude -p through the launcher), a message
// on one already running goes to the same process, and nothing of another runtime is unpacked.
func TestAssistantIgnoresARuntimeFromAnOlderHub(t *testing.T) {
	for _, runtime := range []any{"agentsdk", "cli", "another", nil} {
		name, _ := json.Marshal(runtime)
		t.Run("runtime="+string(name), func(t *testing.T) {
			f := cliTest(t)
			cwd := t.TempDir()
			call := func(method string, params map[string]any) string {
				t.Helper()
				params["runtime"] = runtime
				raw, err := nodeCall(t, f.n, method, params)
				if err != nil {
					t.Fatalf("%s: %v", method, err)
				}
				var out struct {
					SessionID string `json:"session_id"`
				}
				_ = json.Unmarshal(raw, &out)
				return out.SessionID
			}
			onCLI := func(what string, p *nodeassistant.Process) {
				t.Helper()
				if p == nil || !slices.Contains(nowOf(p).Cmd.Args, shellFlag(nowOf(p).Cmd.Args[0])) || !slices.Contains(nowOf(p).Cmd.Args, "--input-format") {
					t.Fatalf("%s does not run claude -p through the launcher: %+v", what, p)
				}
			}

			call("assistant.warm", map[string]any{"launcher": "claude", "cwd": cwd, "model_fingerprint": "fp"})
			f.n.mu.Lock()
			spare := f.n.processes.Spare()
			f.n.mu.Unlock()
			onCLI("the warm spare", spare)

			id := call("assistant.send", map[string]any{"launcher": "claude", "cwd": cwd, "text": "hello", "model_fingerprint": "fp"})
			f.idle(t, id)
			first := f.proc(id)
			onCLI("a new conversation", first)
			if !strings.Contains(f.file("cli-argv"), "--session-id "+id) {
				t.Fatalf("claude args: %s", f.file("cli-argv"))
			}

			call("session.send", map[string]any{"session_id": id, "text": "again", "model_fingerprint": "fp"})
			f.idle(t, id)
			if f.proc(id) != first {
				t.Fatal("a runtime on session.send restarted the conversation")
			}
			if strings.Count(f.file("stdin.jsonl"), `"type":"user"`) != 2 {
				t.Fatalf("messages written: %s", f.file("stdin.jsonl"))
			}

			guest := call("assistant.send", map[string]any{"launcher": "claude", "cwd": t.TempDir(), "text": "hi",
				"guest": map[string]any{"tools": []string{"lark_agent_reply"}}})
			onCLI("a guest", f.proc(guest))
			if args := nowOf(f.proc(guest)).Cmd.Args; !slices.Contains(args, "--strict-mcp-config") {
				t.Fatalf("the guest's args: %q", args)
			}

			rec := "0f8fad5b-d9cb-469f-a165-70867728950e"
			out, err := f.n.guestPaths(nil).Prepare(json.RawMessage(`{"dir":".persona/guest-meeting/` + rec + `","claude_md":"# room","kind":"meeting"}`))
			if err != nil {
				t.Fatal(err)
			}
			roomDir, _ := out.(map[string]any)["cwd"].(string)
			room := "7d4a3c1e-1111-4222-8333-444455556666"
			if got := call("assistant.send", map[string]any{"launcher": "claude", "cwd": roomDir, "text": "the header",
				"new_session_id": room, "guest": map[string]any{"tools": []string{"meeting_lines"}, "kind": sessionassistant.GuestMeeting}}); got != room {
				t.Fatalf("the room started as %q, want %q", got, room)
			}
			onCLI("a meeting's room", f.proc(room))

			if _, err := os.Stat(filepath.Join(f.n.dir, "runtime-packages")); !os.IsNotExist(err) {
				t.Fatalf("a runtime package was unpacked: %v", err)
			}
			for _, sid := range []string{id, guest, room} {
				st, _ := recordtest.Get(f.n.state, sid)
				if raw, _ := json.Marshal(st); strings.Contains(string(raw), `"runtime"`) {
					t.Fatalf("the state records a runtime: %s", raw)
				}
			}
		})
	}
}

// A conversation an older node ran on the Agent SDK: the hub's state for it has the launcher and the profile that node
// chose (never a runtime), and its transcript was started by the SDK. It continues on the CLI: claude itself resumes
// the same conversation id in the profile its state recorded, whether an older hub still names the SDK runtime or a
// current one names none; the state the node writes back has no runtime.
func TestAssistantResumesAConversationAnOlderNodeRanOnAnotherRuntime(t *testing.T) {
	for _, hub := range []string{"older hub", "current hub"} {
		t.Run(hub, func(t *testing.T) {
			f, _ := resumeTest(t)
			n := f.n
			id := "a5500000-0000-4000-8000-000000000901"
			cwd := filepath.Join(n.dir, "assistant")
			profile := filepath.Join(n.dir, "profiles", "claude")
			writeRunTranscript(t, profile, cwd, id, "sdk-ts")
			// state.load's answer for the conversation, as the hub keeps it.
			load := []byte(`{"sessions":{"` + id + `":{"launcher":"claude","cwd":` + jsonString(t, cwd) + `,` +
				`"model_fingerprint":"fp-main","config_dir":` + jsonString(t, profile) + `,` +
				`"is_main":true,"started_at":"2026-11-01T00:00:00Z"}}}`)
			var res struct {
				Sessions map[string]recordtest.Row `json:"sessions"`
			}
			if err := json.Unmarshal(load, &res); err != nil {
				t.Fatal(err)
			}
			recordtest.Load(n.state, res.Sessions)

			params := map[string]any{"session_id": id, "launcher": "claude", "cwd": cwd, "text": "hello", "model_fingerprint": "fp-main", "is_main": true}
			if hub == "older hub" {
				params["runtime"] = "agentsdk"
			}
			raw, err := nodeCall(t, n, "assistant.send", params)
			if err != nil {
				t.Fatalf("resume failed: %v (claude saw %q)", err, f.file("cli-profile"))
			}
			var out struct {
				SessionID string `json:"session_id"`
			}
			if json.Unmarshal(raw, &out) != nil || out.SessionID != id {
				t.Fatalf("answered %s, want the same conversation %s", raw, id)
			}
			p := f.proc(id)
			if p == nil {
				t.Fatal("no process")
			}
			if i := slices.Index(nowOf(p).Cmd.Args, "--resume"); i < 0 || i+1 >= len(nowOf(p).Cmd.Args) || nowOf(p).Cmd.Args[i+1] != id ||
				!slices.Contains(nowOf(p).Cmd.Args, shellFlag(nowOf(p).Cmd.Args[0])) || slices.Contains(nowOf(p).Cmd.Args, "--session-id") ||
				!strings.Contains(strings.Join(nowOf(p).Cmd.Args, " "), "command claude") {
				t.Fatalf("not claude -p itself resuming %s: %q", id, nowOf(p).Cmd.Args)
			}
			if got := envValue(nowOf(p).Cmd.Environ(), "CLAUDE_CONFIG_DIR"); !nodeassistant.SameScopePath(got, profile) {
				t.Fatalf("process profile %q, want %q", got, profile)
			}
			cliWait(t, "claude's profile", func() bool { return f.file("cli-profile") != "" })
			if got := strings.TrimSuffix(f.file("cli-profile"), "\n"); !nodeassistant.SameScopePath(strings.TrimPrefix(got, "set:"), profile) {
				t.Fatalf("claude ran in profile %q, want %q", got, profile)
			}
			st, _ := recordtest.Get(n.state, id)
			if !nodeassistant.SameScopePath(st.ConfigDir, profile) || st.Launcher != "claude" {
				t.Fatalf("state %+v", st)
			}
			if b, _ := json.Marshal(st); strings.Contains(string(b), `"runtime"`) {
				t.Fatalf("the state written back records a runtime: %s", b)
			}
		})
	}
}

// writeRunTranscript writes assistant conversation id's transcript in profile: a user line and an answer that a
// Claude Code started through entrypoint wrote.
func writeRunTranscript(t *testing.T, profile, cwd, id, entrypoint string) {
	t.Helper()
	ep := jsonString(t, entrypoint)
	writeFile(t, filepath.Join(profile, "projects", "-assistant", id+".jsonl"),
		`{"type":"user","cwd":`+jsonString(t, cwd)+`,"entrypoint":`+ep+`,"message":{"role":"user","content":"earlier"}}`+"\n"+
			`{"type":"assistant","entrypoint":`+ep+`,"message":{"role":"assistant","content":[{"type":"text","text":"ok"}]}}`+"\n")
}

// A conversation the Agent SDK started with the plain claude launcher keeps running claude as the SDK did, the
// executable itself (`command claude`, past an alias or shell function named claude) in the profile its state
// recorded, resuming it there: also where `claude` sets a profile of its own, and after the CLI's lines followed the
// SDK's. A conversation the CLI started goes through the launcher as before, and is refused where the launcher's own
// profile is another (#4310).
func TestAssistantResumesAnAgentSDKConversationPastAClaudeWrapper(t *testing.T) {
	for _, c := range []struct{ wrapper, started string }{
		{"none", "sdk-ts"}, {"alias", "sdk-ts"}, {"function", "sdk-ts"}, {"none", "sdk-cli"}, {"alias", "sdk-cli"},
	} {
		t.Run(c.wrapper+"/"+c.started, func(t *testing.T) {
			f, _ := resumeTest(t)
			n := f.n
			own := filepath.Join(n.home, ".claude-work")
			switch c.wrapper {
			case "alias":
				writeFile(t, filepath.Join(n.home, ".zshrc"), `alias claude='CLAUDE_CONFIG_DIR=`+shellQuote(own)+` claude'`+"\n")
				if got, err := n.profiles().Launcher(context.Background(), "claude"); err != nil || !nodeassistant.SameScopePath(got, own) {
					t.Fatalf("the claude alias's own profile %q, want %q", got, own)
				}
			case "function": // the probe's own claude stands in for it: no profile of its own is seen
				writeFile(t, filepath.Join(n.home, ".zshrc"), `function claude { CLAUDE_CONFIG_DIR=`+shellQuote(own)+` command claude "$@"; }`+"\n")
			}
			id := "a5500000-0000-4000-8000-000000000902"
			cwd := filepath.Join(n.dir, "assistant")
			profile := filepath.Join(n.dir, "profiles", "claude")
			transcript := filepath.Join(profile, "projects", "-assistant", id+".jsonl")
			writeRunTranscript(t, profile, cwd, id, c.started)
			putSessionState(t, n, id, map[string]any{"launcher": "claude", "cwd": cwd, "config_dir": profile})
			params := map[string]any{"session_id": id, "launcher": "claude", "cwd": cwd, "text": "hello", "model_fingerprint": "fp-main"}
			_, err := nodeCall(t, n, "assistant.send", params)
			if c.wrapper == "alias" && c.started == "sdk-cli" {
				if err == nil || !strings.Contains(err.Error(), "conflicts with the launcher's own profile") {
					t.Fatalf("a conversation the CLI started: %v, want the profile conflict", err)
				}
				return
			}
			for round := 1; round <= 2; round++ {
				if err != nil {
					t.Fatalf("round %d: resume failed: %v (claude saw %q)", round, err, f.file("cli-profile"))
				}
				p := f.proc(id)
				if p == nil {
					t.Fatalf("round %d: no process", round)
				}
				if i := slices.Index(nowOf(p).Cmd.Args, "--resume"); i < 0 || i+1 >= len(nowOf(p).Cmd.Args) || nowOf(p).Cmd.Args[i+1] != id {
					t.Fatalf("round %d: not resuming %s: %q", round, id, nowOf(p).Cmd.Args)
				}
				if itself := strings.Contains(strings.Join(nowOf(p).Cmd.Args, " "), "command claude"); itself != (c.started == "sdk-ts") {
					t.Fatalf("round %d: claude itself %v: %q", round, itself, nowOf(p).Cmd.Args)
				}
				cliWait(t, "claude's profile", func() bool { return f.file("cli-profile") != "" })
				if got := strings.TrimSuffix(f.file("cli-profile"), "\n"); !nodeassistant.SameScopePath(strings.TrimPrefix(got, "set:"), profile) {
					t.Fatalf("round %d: claude ran in profile %q, want %q", round, got, profile)
				}
				if st, _ := recordtest.Get(n.state, id); !nodeassistant.SameScopePath(st.ConfigDir, profile) {
					t.Fatalf("round %d: recorded profile %q", round, st.ConfigDir)
				}
				// The CLI's lines after the SDK's: the conversation is still the one the SDK started.
				n.stopAssistant(id)
				_ = os.Remove(filepath.Join(f.dir, "cli-profile"))
				appendFile(t, transcript, `{"type":"user","entrypoint":"sdk-cli","message":{"role":"user","content":"later"}}`+"\n")
				_, err = nodeCall(t, n, "assistant.send", params)
			}
		})
	}
}

// The first entrypoint on a transcript is the start's, wherever the reads that take it in cut it.

// A CLI conversation's execution fingerprint stays stable across node updates for the same effective model source
// (#9799, #30223): an omitted model_source and an explicit default role ("main", with or without a session ID) hash to
// the same golden bytes, and a runtime of "cli" counts as none.
func TestCLIExecutionFingerprintIsUnchanged(t *testing.T) {
	n, _ := testNode(t)
	for _, c := range []struct {
		m    modelExecution
		want string
	}{
		{modelExecution{}, "13d25c78122512014fa137bee37bdb12945a3a753cb125e1974518a657c15507"},
		{modelExecution{Model: "claude-opus-4-1", Effort: "high", UseEffort: true, Fingerprint: "binding-1", IsMain: true,
			FollowsSetting: true, MainCompactWindow: 400000, SupervisionInstructions: "role"},
			"4862f577c042236eb813ddd2905d6cf0470d872c4893c9e531267570145faee2"},
		// what a node with the canonical effective model source computes for {Model, Fingerprint, Runtime: "cli"}
		{modelExecution{Model: "claude-opus-4-1", Fingerprint: "binding-1"}, "93f6f5d8bd9de955ef371033e7af54c3e28431d98abc2f015a43cff88e969e80"},
	} {
		for _, src := range []modelhttp.Source{{}, {Role: "main"}, {Role: "main", Session: "session-1"}} {
			m := c.m
			m.Source = src
			if got := n.executionFingerprint("claude", m); got != c.want {
				raw, _ := json.Marshal(m)
				t.Errorf("%s: fingerprint %s, want %s", raw, got, c.want)
			}
		}
	}
}

func prepareClearSegment(t *testing.T, n *Node, launcher, cwd, model string) string {
	t.Helper()
	raw, err := nodeCall(t, n, "assistant.segment.prepare", map[string]any{
		"operation_id": "clear-operation", "session_id": "older-physical-segment", "launcher": launcher,
		"cwd": cwd, "model": model, "permission_mode": "plan", "permission_mode_explicit": true,
		"supervision_instructions": "Follow this direction's policy.", "text": "This is old context.",
	})
	var res struct {
		SessionID string `json:"session_id"`
		Prepared  bool
	}
	if err != nil || json.Unmarshal(raw, &res) != nil || !res.Prepared || res.SessionID == "" || res.SessionID == "older-physical-segment" {
		t.Fatalf("prepare %s: %s, %v", launcher, raw, err)
	}
	return res.SessionID
}

func sendPreparedClear(t *testing.T, n *Node, id string, resumeOnly bool) (json.RawMessage, error) {
	t.Helper()
	return nodeCall(t, n, "assistant.send", map[string]any{
		"session_id": id, "resume_only": resumeOnly, "text": "First real input.",
		"supervision_instructions": "Follow this direction's policy.", "segment_epoch": 2,
	})
}
