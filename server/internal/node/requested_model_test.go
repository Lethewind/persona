package node

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestRequestedModelSurvivesStateReloadAndGatewayEcho(t *testing.T) {
	for _, model := range []string{"auto/large", ""} {
		t.Run(model, func(t *testing.T) {
			// The hub persists this state, not the gateway's reply name.
			saved, err := json.Marshal(map[string]recordtest.Row{"chat": {Launcher: "gw", Model: model}})
			if err != nil {
				t.Fatal(err)
			}
			var restored map[string]recordtest.Row
			if err = json.Unmarshal(saved, &restored); err != nil {
				t.Fatal(err)
			}
			n := &Node{state: newRecords()}
			recordtest.Load(n.state, restored)
			row := proto.Session{SessionID: "chat", Model: "group/auto-large"}
			n.decorateState(&row, true)
			wire, err := json.Marshal(row)
			if err != nil {
				t.Fatal(err)
			}
			var got proto.Session
			if err = json.Unmarshal(wire, &got); err != nil {
				t.Fatal(err)
			}
			if got.RequestedModel == nil || *got.RequestedModel != model || got.Model != "group/auto-large" {
				t.Fatalf("model identities lost: %+v", got)
			}
			recordtest.Put(n.state, "chat", recordtest.Row{Launcher: "gw", Model: "new/model"})
			if *row.RequestedModel != model {
				t.Fatal("earlier snapshot changed with session state")
			}
		})
	}
	n := &Node{state: newRecords()}
	row := proto.Session{SessionID: "observed", Model: "reported/model"}
	n.decorateState(&row, true)
	if row.RequestedModel != nil {
		t.Fatal("an observed session has no requested model evidence")
	}
}

// A model picked in the app after the start (a switch typed into its Claude Code, a launcher switch's model) is the one
// the session was last asked to run: the apps' model pill names it, not the start's and not a gateway's echo (#26534).
func TestRequestedModelIsTheLatestPickInTheApp(t *testing.T) {
	n := &Node{state: newRecords()}
	recordtest.Put(n.state, "agent", recordtest.Row{Launcher: "gw", Model: "seed-ultrafast"})
	row := proto.Session{SessionID: "agent", Model: "model_api/seed-serving-dev-test-20261128"}
	n.decorateState(&row, true)
	if row.RequestedModel == nil || *row.RequestedModel != "seed-ultrafast" {
		t.Fatalf("before a pick: %v, want the start's model", row.RequestedModel)
	}
	n.noteModel("agent", "seed-lite", row.Model)
	row = proto.Session{SessionID: "agent", Model: "model_api/seed-serving-dev-test-20261128"}
	n.decorateState(&row, true)
	if row.RequestedModel == nil || *row.RequestedModel != "seed-lite" || row.Model != "model_api/seed-serving-dev-test-20261128" {
		t.Fatalf("after a pick: requested %v, model %q", row.RequestedModel, row.Model)
	}
	// a launcher switch to its default drops the pick: the start record (the new launcher's) says it again
	switchConnection{n}.NoteSwitchedModel("agent", proto.PendingSwitch{Launcher: "other"})
	recordtest.Put(n.state, "agent", recordtest.Row{Launcher: "other"})
	row = proto.Session{SessionID: "agent"}
	n.decorateState(&row, true)
	if row.RequestedModel == nil || *row.RequestedModel != "" {
		t.Fatalf("after a switch to a launcher's default: %v, want \"\"", row.RequestedModel)
	}
}

func TestAssistantStartReportsRequestedModelAndKeepsProcessOnFollowUp(t *testing.T) {
	f := cliTestBash(t)
	f.fakeLaunch(t)
	gw := proto.ManagedLauncher{
		Name:    "gw",
		Kind:    "api",
		API:     "messages",
		BaseURL: "https://gw.example.com",
		APIKey:  "sk-example",
		Model:   "default-200k",
		ProcRev: "r1",
		Rev:     "1",
		Models: []proto.ProviderModel{
			{ID: "default-200k", ContextWindow: 200000},
			{ID: "large-1m", ContextWindow: 1000000},
		},
	}
	f.n.setManaged([]proto.ManagedLauncher{gw})
	modelProbeCache.Lock()
	for _, m := range []string{"default-200k", "large-1m"} {
		modelProbeCache.results[f.n.home+"\x00gw\x00"+m] = modelProbeResult{at: time.Now(), agent: "claude"}
	}
	modelProbeCache.Unlock()

	// Verify the default model and explicit model have distinct process keys (different context windows),
	// so reverting Turn 2 to launcher default would force a procKey window mismatch and restart.
	defaultKey := f.n.processKey("gw", modelExecution{Model: "", Fingerprint: "fp-def", ProcFingerprint: "proc-gw"})
	largeKey := f.n.processKey("gw", modelExecution{Model: "large-1m", Fingerprint: "fp-large", ProcFingerprint: "proc-gw"})
	if defaultKey == largeKey {
		t.Fatalf("test setup requires distinct process keys for default-200k vs large-1m")
	}

	cwd := t.TempDir()
	execLarge := modelExecution{
		Model:           "large-1m",
		Effort:          "high",
		UseEffort:       true,
		Fingerprint:     "fp-large",
		ProcFingerprint: "proc-gw",
		Origin:          "lark_agent",
	}
	id, err := f.n.admitAssistant(context.Background(), assistantMessage{cwd: cwd, launcher: "gw", text: "turn 1", mode: proto.ModeBypass}, execLarge)
	if err != nil {
		t.Fatal(err)
	}
	// Immediately after start (before the first reply completes), state and session listing report requested_model.
	st, ok := recordtest.Get(f.n.state, id)
	if !ok || st.Model != "large-1m" {
		t.Fatalf("pre-reply session state lost requested model: ok=%v st=%+v", ok, st)
	}
	var listed *proto.Session
	for _, s := range f.n.assistantSessionsIn(nil) {
		if s.SessionID == id {
			cp := s
			listed = &cp
			break
		}
	}
	if listed == nil || listed.RequestedModel == nil || *listed.RequestedModel != "large-1m" {
		t.Fatalf("assistantSessionsIn pre-reply requested_model = %+v", listed)
	}
	f.idle(t, id)
	firstProc := f.proc(id)

	// Follow-up message carrying the persisted model/fingerprint stays in the running process with zero restarts.
	if _, err := f.n.admitAssistant(context.Background(), assistantMessage{id: id, cwd: cwd, launcher: "gw", text: "turn 2"}, modelExecution{
		Model:           "large-1m",
		Effort:          "high",
		UseEffort:       true,
		Fingerprint:     "fp-large",
		ProcFingerprint: "proc-gw",
		OriginKnown:     true,
	}); err != nil {
		t.Fatal(err)
	}
	f.idle(t, id)
	if f.proc(id) != firstProc || f.starts() != 1 {
		t.Fatalf("follow-up restarted process: starts=%d sameProc=%v log=%s", f.starts(), f.proc(id) == firstProc, f.log.String())
	}
	st, _ = recordtest.Get(f.n.state, id)
	if st.Model != "large-1m" || st.ModelEffort != "high" {
		t.Fatalf("post-follow-up state overwritten: %+v", st)
	}
}

// A /model <id> Claude Code confirmed in the running process of a Persona-started terminal is the session's pick: the
// session list's requested_model and the next resume use it, and /model default puts it back on the launcher's default
// (#34074). The rules are claudemodelpick's.
func TestRequestedModelFollowsAConfirmedTerminalSwitch(t *testing.T) {
	n, f, home := herdrNode(t)
	cwd := mkdir(t, filepath.Join(home, "project"))
	path := writeTranscript(t, home, cwd, sidA, time.Now(), `{"type":"assistant","timestamp":"2026-01-01T00:00:00Z","message":{"model":"launch-model","content":[{"type":"text","text":"Done"}]}}`)
	n.localTranscripts.Paths().SetNow(sidA, path)
	recordtest.Put(n.state, sidA, recordtest.Row{Launcher: "claude", Model: "launch-model", ModelFingerprint: "fp-config", Cwd: cwd})
	n.hooks = newHookTurns()
	n.hooks.Agent(sidA, os.Getpid(), procStartMark(os.Getpid()), time.Now()) // this test process is the running claude
	seedAgents(t, n, f, claudeAgent(sidA, proto.StatusDone, cxPane, "w1:t1", "w1", cwd, ""))
	for _, want := range []string{"launch-model", "picked-model", ""} {
		if want != "launch-model" {
			at, model := time.Now().UTC(), want
			if model == "" {
				model = "default"
			}
			for i, c := range []string{"<command-name>/model</command-name><command-args>" + model + "</command-args>", "<local-command-stdout>Set model to `X`</local-command-stdout>"} {
				appendLine(t, path, fmt.Sprintf(`{"type":"system","subtype":"local_command","timestamp":%q,"content":%q}`, at.Add(time.Duration(i)*time.Millisecond).Format(time.RFC3339Nano), c))
			}
			n.forgetMeta(path) // the list rereads a transcript written since after a few seconds
		}
		row, r := paneRow(t, n, sidA), n.resumeWith(sidA, sendOpts{})
		if row.RequestedModel == nil || *row.RequestedModel != want || r.execution.Model != want {
			t.Fatalf("want %q: requested_model %v, resume on %q", want, row.RequestedModel, r.execution.Model)
		}
	}
}

// A read-only session switched to Codex shows plan mode in the list, as Claude's does: the binding outlives the switch.
// A CLI that says its own mode keeps it.
func TestDispatchReadonlyCodexRowProjectsPlanMode(t *testing.T) {
	for agent, want := range map[string]string{"": proto.ModePlan, "claude": proto.ModePlan, "codex": proto.ModePlan,
		"agy": proto.ModeDefault, "cursor": proto.ModeDefault, traexAgent: proto.ModeDefault} {
		n := &Node{state: newRecords()}
		recordtest.Put(n.state, "ro", recordtest.Row{DispatchReadonly: true})
		row := proto.Session{SessionID: "ro", Agent: agent, Status: proto.StatusIdle, PermissionMode: proto.ModeDefault}
		if n.decorateState(&row, true); row.PermissionMode != want {
			t.Errorf("agent %q: PermissionMode = %q, want %q", agent, row.PermissionMode, want)
		}
	}
}
