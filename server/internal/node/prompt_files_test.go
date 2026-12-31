package node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
	assistantguest "github.com/nwverse/persona/server/internal/node/assistant/guest"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestPromptFilesBindExecutionAndFailBeforeDelivery(t *testing.T) {
	ctx := context.WithValue(t.Context(), taskInputKey{}, true)
	f := cliTestBash(t)
	f.n.machineID = "box"
	cwd := t.TempDir()
	file := filepath.Join(cwd, "notes.txt")
	if err := os.WriteFile(file, []byte("current content"), 0600); err != nil {
		t.Fatal(err)
	}
	text := fmt.Sprintf(`<persona-context kind="file" path="notes.txt" machine="%s" cwd="%s" launcher="claude" runtime="%s">Notes</persona-context>`+"\n\nRead it", f.n.machineID, cwd, "")
	if _, err := f.n.selectedFiles(t.Context(), text, cwd, "claude", ""); err == nil {
		t.Fatal("unmarked conversation read a task selection")
	}
	outside := filepath.Join(t.TempDir(), "out.txt")
	writeFile(t, outside, "outside")
	if err := os.Symlink(outside, filepath.Join(cwd, "outside-link")); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{outside, "outside-link"} {
		if _, err := f.n.selectedFiles(ctx, strings.Replace(text, "notes.txt", path, 1), cwd, "claude", ""); err == nil {
			t.Fatal("selection crossed task directory")
		}
	}
	entries, err := nodeCall(t, f.n, "fs.task.list", map[string]string{"cwd": cwd, "path": "."})
	if err != nil || !strings.Contains(string(entries), "notes.txt") || strings.Contains(string(entries), "outside-link") {
		t.Fatalf("task picker: %s %v", entries, err)
	}
	if _, err := nodeCall(t, f.n, "fs.task.list", map[string]string{"cwd": cwd, "path": filepath.Dir(outside)}); err == nil {
		t.Fatal("outside directory listed")
	}
	physical, _ := filepath.EvalSymlinks(file)
	selected, err := f.n.selectedFiles(ctx, text, cwd, "claude", "")
	if err != nil || len(selected) != 1 || selected[0].Path != physical {
		t.Fatalf("resolve: %+v %v", selected, err)
	}
	for _, changed := range []string{strings.Replace(text, `launcher="claude"`, `launcher="other"`, 1), strings.Replace(text, `cwd="`+cwd+`"`, `cwd="/another"`, 1), strings.Replace(text, `machine="`+f.n.machineID+`"`, `machine="other"`, 1)} {
		if _, err := f.n.admitAssistant(ctx, assistantMessage{cwd: cwd, launcher: "claude", text: changed, mode: "default"}, modelExecution{}); err == nil {
			t.Fatal("stale selection delivered")
		}
	}
	wire := map[string]any{"text": text, "task_input": true, "cwd": cwd, "launcher": "claude", "permission_mode": "default", "origin": "task", "origin_known": true}
	reply, err := nodeCall(t, f.n, "assistant.send", wire)
	if err != nil {
		t.Fatal(err)
	}
	var started struct {
		ID string `json:"session_id"`
	}
	if err := json.Unmarshal(reply, &started); err != nil || started.ID == "" {
		t.Fatalf("start: %s %v", reply, err)
	}
	id := started.ID
	f.idle(t, id)
	if got := f.file("stdin.jsonl"); !strings.Contains(got, "file-instructions") || !strings.Contains(got, physical) {
		t.Fatalf("file not injected: %s", got)
	}
	// Content may change between runs; the reference stays at the same path, without storing a snapshot.
	if err := os.WriteFile(file, []byte("updated content"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := f.n.selectedFiles(ctx, text, cwd, "claude", ""); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	before := f.file("stdin.jsonl")
	if _, err := f.n.admitAssistant(ctx, assistantMessage{id: id, cwd: cwd, launcher: "claude", text: text, mode: "default"}, modelExecution{}); err == nil {
		t.Fatal("deleted file delivered")
	}
	if f.file("stdin.jsonl") != before {
		t.Fatal("sent after file refusal")
	}
}

func TestAssistantContentMatchesFileAudienceRefusals(t *testing.T) {
	f := cliTestBash(t)
	f.n.machineID = "fixture"
	cwd := resolved(t, t.TempDir())
	writeFile(t, filepath.Join(cwd, "notes.txt"), "Synthetic notes")
	selection := fmt.Sprintf(`<persona-context kind="file" path="notes.txt" machine="%s" cwd="%s" launcher="claude">Notes</persona-context>`, f.n.machineID, cwd)
	for _, tc := range []struct {
		name                         string
		guest                        []string
		rawOrigin, storedOrigin      string
		originKnown, public, refused bool
	}{
		{name: "ordinary"},
		{name: "guest", guest: []string{"lark_agent_reply"}, refused: true},
		{name: "public input", public: true, refused: true},
		{name: "persisted Inbox", storedOrigin: originInbox, refused: true},
		{name: "manager-attested Inbox", rawOrigin: originInbox, originKnown: true, refused: true},
		{name: "persisted Inbox beats an unattested origin", rawOrigin: "task", storedOrigin: originInbox, refused: true},
		{name: "manager reattested ordinary", storedOrigin: originInbox, originKnown: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := newUUID()
			recordtest.Put(f.n.state, id, recordtest.Row{Cwd: cwd, Launcher: "claude", Guest: tc.guest, Origin: tc.storedOrigin, OriginKnown: true})
			params := map[string]any{"session_id": id, "cwd": cwd, "launcher": "claude", "text": selection,
				"origin": tc.rawOrigin, "origin_known": tc.originKnown, "public": tc.public, "task_execution": true, "task_input": true}
			_, checkErr := nodeCall(t, f.n, "assistant.content", params)
			if tc.refused {
				_, sendErr := nodeCall(t, f.n, "assistant.send", params)
				check, send := assertFileRefusalDelivery(t, checkErr), assertFileRefusalDelivery(t, sendErr)
				if check.Message != send.Message {
					t.Errorf("content error %v does not match send error %v", checkErr, sendErr)
				}
			} else if checkErr != nil {
				t.Errorf("ordinary selection refused: %v", checkErr)
			}
			for _, text := range []string{"", "Review ordinary text"} {
				params["text"] = text
				if _, err := nodeCall(t, f.n, "assistant.content", params); err != nil {
					t.Errorf("content check rejected input without file references: %q: %v", text, err)
				}
			}
		})
	}
}

func TestPromptFileRefusalKeepsWarmSpareAndConversationState(t *testing.T) {
	f := cliTestBash(t)
	n := f.n
	n.machineID = "fixture"
	cwd := resolved(t, t.TempDir())
	// Warm in the same effective model-source role ("background") as the origin="task" send below (#30223).
	warm := map[string]any{
		"cwd": cwd, "launcher": "claude", "model_fingerprint": "file-refusal-spare",
		"model_source": map[string]string{"role": "background"},
	}
	if _, err := nodeCall(t, n, "assistant.warm", warm); err != nil {
		t.Fatal(err)
	}
	n.mu.Lock()
	spare := n.processes.Spare()
	n.mu.Unlock()
	if spare == nil {
		t.Fatal("missing warm spare")
	}

	selection := fmt.Sprintf(`<persona-context kind="file" path="notes.txt" machine="%s" cwd="%s" launcher="claude">Notes</persona-context>`, n.machineID, cwd)
	send := map[string]any{
		"cwd": cwd, "launcher": "claude", "model_fingerprint": warm["model_fingerprint"], "permission_mode": "default",
		"task_input": true, "origin": "task", "origin_known": true, "text": selection,
	}
	_, err := nodeCall(t, n, "assistant.send", send)
	assertFileRefusalDelivery(t, err)
	n.mu.Lock()
	stillSpare := n.processes.Spare() == spare
	n.mu.Unlock()
	if !stillSpare || !spare.Alive() || f.proc(spare.ID()) != nil {
		t.Fatal("rejected send moved the warmed process into the conversation registry")
	}
	if _, ok := recordtest.Get(n.state, spare.ID()); ok {
		t.Fatal("rejected send persisted the spare as a conversation")
	}

	coldID := newUUID()
	send["new_session_id"] = coldID
	_, err = nodeCall(t, n, "assistant.send", send)
	assertFileRefusalDelivery(t, err)
	if _, ok := recordtest.Get(n.state, coldID); ok || f.proc(coldID) != nil {
		t.Fatal("rejected cold start left a conversation")
	}
	delete(send, "new_session_id")

	notes := filepath.Join(cwd, "notes.txt")
	writeFile(t, notes, "synthetic notes")
	reply, err := nodeCall(t, n, "assistant.send", send)
	if err != nil {
		t.Fatalf("valid selection after refusal: %v", err)
	}
	var started struct {
		ID string `json:"session_id"`
	}
	if err := json.Unmarshal(reply, &started); err != nil || started.ID != spare.ID() || f.proc(spare.ID()) != spare {
		t.Fatalf("valid selection did not reuse the spare: %s (%v)", reply, err)
	}
	f.idle(t, started.ID)
	sent := f.file("stdin.jsonl")
	if err := os.Remove(notes); err != nil {
		t.Fatal(err)
	}
	send["session_id"], send["origin"] = started.ID, "channel"
	_, err = nodeCall(t, n, "assistant.send", send)
	assertFileRefusalDelivery(t, err)
	st, ok := recordtest.Get(n.state, started.ID)
	if !ok || st.Origin != "task" || f.proc(started.ID) != spare || f.file("stdin.jsonl") != sent {
		t.Fatal("rejected selection changed the existing conversation or delivered another turn")
	}
}

func assertFileRefusalDelivery(t *testing.T, err error) *rpc.Error {
	t.Helper()
	var refusal *rpc.Error
	if !errors.As(err, &refusal) || refusal.Code != "file_unavailable" {
		t.Fatalf("expected a file refusal, got %v", err)
	}
	var data struct {
		Delivered string `json:"delivered"`
		Retryable *bool  `json:"retryable"`
	}
	if err := json.Unmarshal(refusal.Data, &data); err != nil || data.Delivered != deliveredNone || data.Retryable == nil || *data.Retryable {
		t.Errorf("file refusal must report no delivery and explicit non-retryability: %s (%v)", refusal.Data, err)
	}
	return refusal
}

func dialBuiltinAgyForPromptFiles(t *testing.T, n *Node, instance string, capOverrides map[string]any) (*fakeRuntime, *runtimeConn) {
	t.Helper()
	n.runtimeHost.agy().mu.Lock()
	n.runtimeHost.agy().instance = instance
	n.runtimeHost.agy().mu.Unlock()
	fr := dialRuntime(t, n, builtinAgyInboxHello(instance, capOverrides))
	var conn *runtimeConn
	waitFor(t, "built-in agy registered for prompt files", func() bool {
		conn = n.runtimeOf(agyAgent)
		return conn != nil && conn.ready
	})
	return fr, conn
}

func TestPromptFilesLocalBuiltinAgyValidationAndDelivery(t *testing.T) {
	n, hub := runtimeNode(t)
	n.machineID = "agy-fixture"
	n.dir = filepath.Join(n.home, ".persona")
	assistantHub(hub)
	fr, conn := dialBuiltinAgyForPromptFiles(t, n, "builtin-files-1", nil)
	if !n.promptFilesSupported(conn) {
		t.Fatal("verified local built-in agy should satisfy the localPromptFiles capability")
	}

	// Register a Persona-managed agy launcher backed by the same verified built-in companion.
	n.setManaged(append(n.managed.Entries(), proto.ManagedLauncher{Name: "my-agy", Agent: agyAgent}))

	cwd := resolved(t, t.TempDir())
	notesPath := filepath.Join(cwd, "notes.txt")
	writeFile(t, notesPath, "synthetic task notes")
	physical := resolved(t, notesPath)

	nextID := 0
	fr.answer = func(method string, raw json.RawMessage) (any, error) {
		if method == "session.start" {
			nextID++
			var p struct {
				Cwd string `json:"cwd"`
			}
			_ = json.Unmarshal(raw, &p)
			return map[string]any{"session": proto.Session{
				SessionID: fmt.Sprintf("agy-task-%d", nextID),
				Agent:     agyAgent,
				Cwd:       p.Cwd,
				Status:    proto.StatusIdle,
			}}, nil
		}
		return map[string]any{"ok": true}, nil
	}

	selectionFor := func(launcher string) string {
		return fmt.Sprintf(`<persona-context kind="file" path="notes.txt" machine="%s" cwd="%s" launcher="%s">Notes</persona-context>`,
			n.machineID, cwd, launcher)
	}

	// 1. Task picker probe (empty text) and file validation succeed on verified local built-in agy.
	for _, launcher := range []string{"agy", "my-agy"} {
		for _, text := range []string{"", selectionFor(launcher), selectionFor(launcher) + "\n\nRead it"} {
			if _, err := nodeCall(t, n, "assistant.content", map[string]any{
				"cwd": cwd, "launcher": launcher, "text": text, "task_execution": true,
			}); err != nil {
				t.Fatalf("assistant.content(launcher=%s, text=%q): %v", launcher, text, err)
			}
		}
	}

	// 2. Normal prompt with file reference resolves and appends RenderAssistantSelectedFiles on session.send.
	normalPrompt := selectionFor("agy") + "\n\nSummarize the notes."
	reply, err := nodeCall(t, n, "assistant.send", map[string]any{
		"cwd": cwd, "launcher": "agy", "text": normalPrompt,
		"task_input": true, "task_execution": true, "origin": "task", "origin_known": true,
		"prompt_language": "English",
	})
	if err != nil {
		t.Fatalf("assistant.send normal prompt on built-in agy: %v", err)
	}
	var started struct {
		ID string `json:"session_id"`
	}
	if err := json.Unmarshal(reply, &started); err != nil || started.ID == "" {
		t.Fatalf("start reply: %s (%v)", reply, err)
	}
	sends := fr.got("session.send")
	if len(sends) != 1 {
		t.Fatalf("expected 1 session.send, got %d", len(sends))
	}
	var sent struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal(sends[0], &sent); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(sent.Text, normalPrompt+"\n\n<persona-context kind=\"file-instructions\">") || !strings.Contains(sent.Text, physical) {
		t.Fatalf("session.send missing rendered selected files block: %q", sent.Text)
	}

	// 3. File-only prompt (no trailing prose) also delivers cleanly via session.send.
	fileOnlyPrompt := selectionFor("agy")
	if _, err := nodeCall(t, n, "assistant.send", map[string]any{
		"cwd": cwd, "launcher": "agy", "text": fileOnlyPrompt,
		"task_input": true, "task_execution": true, "origin": "task", "origin_known": true,
	}); err != nil {
		t.Fatalf("assistant.send file-only prompt on built-in agy: %v", err)
	}
	sends = fr.got("session.send")
	if len(sends) != 2 {
		t.Fatalf("expected 2 session.send calls, got %d", len(sends))
	}
	sent.Text = ""
	if err := json.Unmarshal(sends[1], &sent); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(sent.Text, fileOnlyPrompt+"\n\n<persona-context kind=\"file-instructions\">") || !strings.Contains(sent.Text, physical) {
		t.Fatalf("file-only session.send missing rendered file instructions: %q", sent.Text)
	}

	// 4. Resuming an existing built-in agy session works both with explicit launcher and omitted launcher.
	if err := fr.peer.Notify("runtime.sessions", map[string]any{"sessions": []map[string]any{
		{"session_id": started.ID, "cwd": cwd, "agent": agyAgent, "started_by_persona": true, "status": "idle"},
	}}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "built-in agy session listed", func() bool {
		_, _, ok := n.runtimes.rowOf(started.ID)
		return ok
	})
	for _, launcher := range []string{"agy", ""} {
		if _, err := nodeCall(t, n, "assistant.content", map[string]any{
			"session_id": started.ID, "cwd": cwd, "launcher": launcher, "text": selectionFor("agy"), "task_execution": true,
		}); err != nil {
			t.Fatalf("resume assistant.content(launcher=%q): %v", launcher, err)
		}
		before := len(fr.got("session.send"))
		if _, err := nodeCall(t, n, "assistant.send", map[string]any{
			"session_id": started.ID, "cwd": cwd, "launcher": launcher, "text": selectionFor("agy") + "\n\nAgain",
			"task_input": true, "task_execution": true, "origin": "task", "origin_known": true,
		}); err != nil {
			t.Fatalf("resume assistant.send(launcher=%q): %v", launcher, err)
		}
		sends = fr.got("session.send")
		if len(sends) != before+1 {
			t.Fatalf("resume(launcher=%q) did not send", launcher)
		}
		sent.Text = ""
		_ = json.Unmarshal(sends[before], &sent)
		if !strings.Contains(sent.Text, "file-instructions") || !strings.Contains(sent.Text, physical) {
			t.Fatalf("resume(launcher=%q) missing file instructions: %q", launcher, sent.Text)
		}
	}

	// 5. Managed agy launcher backed by verified built-in agy also delivers file instructions.
	beforeManaged := len(fr.got("session.send"))
	if _, err := nodeCall(t, n, "assistant.send", map[string]any{
		"cwd": cwd, "launcher": "my-agy", "text": selectionFor("my-agy") + "\n\nManaged read",
		"task_input": true, "task_execution": true, "origin": "task", "origin_known": true,
	}); err != nil {
		t.Fatalf("managed agy assistant.send: %v", err)
	}
	sends = fr.got("session.send")
	if len(sends) != beforeManaged+1 {
		t.Fatalf("managed agy expected 1 new send, got %d", len(sends)-beforeManaged)
	}
	sent.Text = ""
	_ = json.Unmarshal(sends[beforeManaged], &sent)
	if !strings.Contains(sent.Text, "file-instructions") || !strings.Contains(sent.Text, physical) {
		t.Fatalf("managed agy send missing file instructions: %q", sent.Text)
	}

	// 6. Ordinary (non-task_input) sends still refuse <persona-context kind="file"> before delivery.
	beforeOrdinary := len(fr.got("session.send"))
	_, err = nodeCall(t, n, "assistant.send", map[string]any{
		"cwd": cwd, "launcher": "agy", "text": normalPrompt,
	})
	assertFileRefusalDelivery(t, err)
	if len(fr.got("session.send")) != beforeOrdinary {
		t.Fatal("non-task_input file selection delivered to built-in agy")
	}

	// 7. Existing guest, service_tier, and config_dir rejections stay untouched on built-in agy.
	if _, err := nodeCall(t, n, "assistant.send", map[string]any{
		"cwd": cwd, "launcher": "agy", "text": "hello", "guest": map[string]any{"tools": []string{"lark_agent_reply"}},
	}); err == nil || !strings.Contains(err.Error(), assistantguest.ErrAgent.Error()) || refusalCode(err) != "visitor_unsupported" {
		t.Fatalf("guest on built-in agy: got %v, want %v", err, assistantguest.ErrAgent)
	}
	if _, err := nodeCall(t, n, "assistant.send", map[string]any{
		"cwd": cwd, "launcher": "agy", "text": normalPrompt, "task_input": true, "service_tier": "fast",
	}); err == nil || !strings.Contains(err.Error(), "service_tier") && !strings.Contains(err.Error(), i18n.T(i18n.Default, "rpc-errors.assistant_service_tier_unsupported")) {
		t.Fatalf("service_tier on built-in agy: got %v", err)
	}
	if _, err := nodeCall(t, n, "assistant.send", map[string]any{
		"cwd": cwd, "launcher": "agy", "text": normalPrompt, "task_input": true, "config_dir": "private",
	}); err == nil || !strings.Contains(err.Error(), assistantwire.ConfigDirClaudeOnly) {
		t.Fatalf("config_dir on built-in agy: got %v, want %q", err, assistantwire.ConfigDirClaudeOnly)
	}
}

func TestPromptFilesLocalBuiltinAgyAudienceAndPathGuards(t *testing.T) {
	n, hub := runtimeNode(t)
	n.machineID = "agy-guard-box"
	n.dir = filepath.Join(n.home, ".persona")
	assistantHub(hub)
	fr, _ := dialBuiltinAgyForPromptFiles(t, n, "builtin-guard-1", nil)
	fr.answer = func(method string, raw json.RawMessage) (any, error) {
		if method == "session.start" {
			return map[string]any{"session": proto.Session{SessionID: "agy-should-not-start", Agent: agyAgent, Status: proto.StatusIdle}}, nil
		}
		return map[string]any{"ok": true}, nil
	}

	cwd := resolved(t, t.TempDir())
	notes := filepath.Join(cwd, "notes.txt")
	writeFile(t, notes, "synthetic notes")
	outsideDir := resolved(t, t.TempDir())
	outsideFile := filepath.Join(outsideDir, "outside.txt")
	writeFile(t, outsideFile, "outside secret")
	if err := os.Symlink(outsideFile, filepath.Join(cwd, "outside-link.txt")); err != nil {
		t.Fatal(err)
	}
	// An offLimits key file directly inside cwd and a symlink to the node's own secret.key.
	writeFile(t, filepath.Join(cwd, "id_rsa"), "synthetic-key-material")
	secretFile := filepath.Join(n.home, ".persona", "secret.key")
	writeFile(t, secretFile, "synthetic-node-key")
	if err := os.Symlink(secretFile, filepath.Join(cwd, "secret-link.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(cwd, "subdir"), 0o700); err != nil {
		t.Fatal(err)
	}

	wantUnavailable := i18n.T(i18n.Default, "assistant-schedule.selected_file_unavailable")
	fileTag := func(path, machine, dir, launcher, rt string) string {
		return fmt.Sprintf(`<persona-context kind="file" path="%s" machine="%s" cwd="%s" launcher="%s" runtime="%s">Ref</persona-context>`,
			path, machine, dir, launcher, rt)
	}
	validTag := fileTag("notes.txt", n.machineID, cwd, "agy", "")

	// 1. Audience refusals MUST run BEFORE runtime handling (guest, public, originInbox).
	inboxSession := "agy-inbox-existing"
	recordtest.Put(n.state, inboxSession, recordtest.Row{Cwd: cwd, Launcher: "agy", Origin: originInbox, OriginKnown: true})
	guestSession := "agy-guest-existing"
	recordtest.Put(n.state, guestSession, recordtest.Row{Cwd: cwd, Launcher: "agy", Guest: []string{"lark_agent_reply"}})
	if err := fr.peer.Notify("runtime.sessions", map[string]any{"sessions": []map[string]any{
		{"session_id": inboxSession, "cwd": cwd, "agent": agyAgent, "started_by_persona": true, "status": "idle"},
		{"session_id": guestSession, "cwd": cwd, "agent": agyAgent, "started_by_persona": true, "status": "idle"},
	}}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "audience sessions listed", func() bool {
		_, _, ok1 := n.runtimes.rowOf(inboxSession)
		_, _, ok2 := n.runtimes.rowOf(guestSession)
		return ok1 && ok2
	})

	for _, tc := range []struct {
		name      string
		sessionID string
		extra     map[string]any
		sendOnly  bool
	}{
		{name: "new inbox origin", extra: map[string]any{"origin": originInbox, "origin_known": true}},
		{name: "persisted inbox session", sessionID: inboxSession},
		{name: "public input", extra: map[string]any{"public": true}},
		{name: "persisted guest session", sessionID: guestSession},
		{name: "new guest request", extra: map[string]any{"guest": map[string]any{"tools": []string{"lark_agent_reply"}}}, sendOnly: true},
	} {
		t.Run("audience/"+tc.name, func(t *testing.T) {
			params := map[string]any{
				"cwd": cwd, "launcher": "agy", "text": validTag + "\n\nRead it",
				"task_input": true, "task_execution": true, "origin_known": false,
			}
			if tc.sessionID != "" {
				params["session_id"] = tc.sessionID
			}
			for k, v := range tc.extra {
				params[k] = v
			}
			if !tc.sendOnly {
				_, contentErr := nodeCall(t, n, "assistant.content", params)
				if r := assertFileRefusalDelivery(t, contentErr); !strings.Contains(r.Message, wantUnavailable) {
					t.Errorf("assistant.content expected %q, got %v", wantUnavailable, contentErr)
				}
			}
			_, sendErr := nodeCall(t, n, "assistant.send", params)
			if r := assertFileRefusalDelivery(t, sendErr); !strings.Contains(r.Message, wantUnavailable) {
				t.Errorf("assistant.send expected %q, got %v", wantUnavailable, sendErr)
			}
			if len(fr.got("session.start")) != 0 || len(fr.got("session.send")) != 0 {
				t.Fatalf("audience refusal still invoked runtime: starts=%d sends=%d", len(fr.got("session.start")), len(fr.got("session.send")))
			}
		})
	}

	// 2. Path traversal, outside-directory, symlink, offLimits, directory, and scope-mismatch refusals.
	relTraversal, err := filepath.Rel(cwd, outsideFile)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		text string
	}{
		{"absolute outside file", fileTag(outsideFile, n.machineID, cwd, "agy", "")},
		{"relative traversal", fileTag(relTraversal, n.machineID, cwd, "agy", "")},
		{"symlink outside cwd", fileTag("outside-link.txt", n.machineID, cwd, "agy", "")},
		{"offLimits key inside cwd", fileTag("id_rsa", n.machineID, cwd, "agy", "")},
		{"symlink to offLimits secret", fileTag("secret-link.txt", n.machineID, cwd, "agy", "")},
		{"directory not regular file", fileTag("subdir", n.machineID, cwd, "agy", "")},
		{"missing file", fileTag("missing.txt", n.machineID, cwd, "agy", "")},
		{"wrong machine", fileTag("notes.txt", "other-machine", cwd, "agy", "")},
		{"wrong cwd", fileTag("notes.txt", n.machineID, outsideDir, "agy", "")},
		{"wrong launcher", fileTag("notes.txt", n.machineID, cwd, "claude", "")},
		{"wrong runtime", fileTag("notes.txt", n.machineID, cwd, "agy", "cli")},
		{"malformed file context", `<persona-context kind="file" bad="attr" path="notes.txt" machine="x" cwd="/tmp" launcher="agy">Ref</persona-context>`},
	} {
		t.Run("guard/"+tc.name, func(t *testing.T) {
			params := map[string]any{
				"cwd": cwd, "launcher": "agy", "text": tc.text,
				"task_input": true, "task_execution": true, "origin": "task", "origin_known": true,
			}
			_, contentErr := nodeCall(t, n, "assistant.content", params)
			assertFileRefusalDelivery(t, contentErr)
			_, sendErr := nodeCall(t, n, "assistant.send", params)
			assertFileRefusalDelivery(t, sendErr)
			if len(fr.got("session.start")) != 0 || len(fr.got("session.send")) != 0 {
				t.Fatalf("guard %s still invoked runtime: starts=%d sends=%d", tc.name, len(fr.got("session.start")), len(fr.got("session.send")))
			}
		})
	}
}

func TestPromptFilesUnsupportedRuntimesRemainRefused(t *testing.T) {
	wantUnsupported := i18n.T(i18n.Default, "assistant-schedule.file_runtime_unsupported")
	assertUnsupported := func(t *testing.T, label string, err error) {
		t.Helper()
		r := assertFileRefusalDelivery(t, err)
		if !strings.Contains(r.Message, wantUnsupported) {
			t.Fatalf("%s: got %q, want %q", label, r.Message, wantUnsupported)
		}
	}
	makeSelection := func(machine, cwd, launcher string) string {
		return fmt.Sprintf(`<persona-context kind="file" path="notes.txt" machine="%s" cwd="%s" launcher="%s">Notes</persona-context>`,
			machine, cwd, launcher)
	}

	t.Run("external agy runtime refused", func(t *testing.T) {
		n, hub := runtimeNode(t)
		n.machineID = "box"
		assistantHub(hub)
		n.runtimeHost.agy().mu.Lock()
		n.runtimeHost.agy().instance = "real-builtin-instance"
		n.runtimeHost.agy().mu.Unlock()
		hello := builtinAgyInboxHello("external-agy-instance", nil)
		hello["companion_hash"] = builtinAgyPackageHash()
		fr := dialRuntime(t, n, hello)
		cwd := resolved(t, t.TempDir())
		writeFile(t, filepath.Join(cwd, "notes.txt"), "data")
		sel := makeSelection(n.machineID, cwd, "agy")
		_, err := nodeCall(t, n, "assistant.content", map[string]any{"cwd": cwd, "launcher": "agy", "text": ""})
		assertUnsupported(t, "external agy picker probe", err)
		_, err = nodeCall(t, n, "assistant.content", map[string]any{"cwd": cwd, "launcher": "agy", "text": sel})
		assertUnsupported(t, "external agy content", err)
		_, err = nodeCall(t, n, "assistant.send", map[string]any{"cwd": cwd, "launcher": "agy", "text": sel, "task_input": true})
		assertUnsupported(t, "external agy send", err)
		ctx := context.WithValue(t.Context(), taskInputKey{}, true)
		_, err = n.selectedFiles(ctx, sel, cwd, "agy", "")
		assertUnsupported(t, "external agy selectedFiles", err)
		if len(fr.got("session.start")) != 0 {
			t.Fatal("external agy unexpectedly started a session")
		}
	})

	t.Run("stale builtin agy after bridge instance reset refused", func(t *testing.T) {
		n, hub := runtimeNode(t)
		n.machineID = "box"
		assistantHub(hub)
		dialBuiltinAgyForPromptFiles(t, n, "old-builtin-instance", nil)
		// Simulate built-in bridge exit clearing the active instance.
		n.runtimeHost.agy().mu.Lock()
		n.runtimeHost.agy().instance = ""
		n.runtimeHost.agy().mu.Unlock()
		cwd := resolved(t, t.TempDir())
		writeFile(t, filepath.Join(cwd, "notes.txt"), "data")
		sel := makeSelection(n.machineID, cwd, "agy")

		_, err := nodeCall(t, n, "assistant.content", map[string]any{"cwd": cwd, "launcher": "agy", "text": sel})
		assertUnsupported(t, "stale builtin agy content", err)
		_, err = nodeCall(t, n, "assistant.send", map[string]any{"cwd": cwd, "launcher": "agy", "text": sel, "task_input": true})
		assertUnsupported(t, "stale builtin agy send", err)
	})

	t.Run("daemon agy refused", func(t *testing.T) {
		n, hub := runtimeNode(t)
		n.machineID = "box"
		assistantHub(hub)
		_, conn := dialBuiltinAgyForPromptFiles(t, n, "daemon-inst", nil)
		conn.mu.Lock()
		conn.daemon = "remote-daemon"
		conn.mu.Unlock()
		cwd := resolved(t, t.TempDir())
		writeFile(t, filepath.Join(cwd, "notes.txt"), "data")
		sel := makeSelection(n.machineID, cwd, "agy")

		_, err := nodeCall(t, n, "assistant.content", map[string]any{"cwd": cwd, "launcher": "agy", "text": sel})
		assertUnsupported(t, "daemon agy content", err)
		_, err = nodeCall(t, n, "assistant.send", map[string]any{"cwd": cwd, "launcher": "agy", "text": sel, "task_input": true})
		assertUnsupported(t, "daemon agy send", err)
		ctx := context.WithValue(t.Context(), taskInputKey{}, true)
		_, err = n.selectedFiles(ctx, sel, cwd, "agy", "")
		assertUnsupported(t, "daemon agy selectedFiles", err)
	})

	t.Run("remote agy refused even with matching builtin instance", func(t *testing.T) {
		n, hub := runtimeNode(t)
		n.machineID = "box"
		assistantHub(hub)
		dialBuiltinAgyForPromptFiles(t, n, "remote-inst", map[string]any{"remote_agent": true})
		cwd := resolved(t, t.TempDir())
		writeFile(t, filepath.Join(cwd, "notes.txt"), "data")
		sel := makeSelection(n.machineID, cwd, "agy")

		_, err := nodeCall(t, n, "assistant.content", map[string]any{"cwd": cwd, "launcher": "agy", "text": ""})
		assertUnsupported(t, "remote agy picker probe", err)
		_, err = nodeCall(t, n, "assistant.send", map[string]any{"cwd": cwd, "launcher": "agy", "text": sel, "task_input": true})
		assertUnsupported(t, "remote agy send", err)
	})

	t.Run("non-assistant agy and disconnected agy refused", func(t *testing.T) {
		n, hub := runtimeNode(t)
		n.machineID = "box"
		assistantHub(hub)
		cwd := resolved(t, t.TempDir())
		writeFile(t, filepath.Join(cwd, "notes.txt"), "data")
		setManagedEntries(n, map[string]proto.ManagedLauncher{"my-agy": {Name: "my-agy", Agent: agyAgent}})

		for _, launcher := range []string{"agy", "my-agy"} {
			sel := makeSelection(n.machineID, cwd, launcher)
			_, err := nodeCall(t, n, "assistant.content", map[string]any{"cwd": cwd, "launcher": launcher, "text": ""})
			assertUnsupported(t, "disconnected "+launcher+" picker probe", err)
			ctx := context.WithValue(t.Context(), taskInputKey{}, true)
			_, err = n.selectedFiles(ctx, sel, cwd, launcher, "")
			assertUnsupported(t, "disconnected "+launcher+" selectedFiles", err)
		}

		// Connect built-in agy WITHOUT caps.assistant.
		n.runtimeHost.agy().mu.Lock()
		n.runtimeHost.agy().instance = "no-assistant-inst"
		n.runtimeHost.agy().mu.Unlock()
		dialRuntime(t, n, builtinAgyInboxHello("no-assistant-inst", map[string]any{"assistant": false}))
		sel := makeSelection(n.machineID, cwd, "agy")
		_, err := nodeCall(t, n, "assistant.content", map[string]any{"cwd": cwd, "launcher": "agy", "text": sel})
		assertUnsupported(t, "non-assistant agy content", err)
	})

	t.Run("non-agy runtime, cross-runtime mismatch, cross-engine mismatch, and remote-latched session refused", func(t *testing.T) {
		n, hub := runtimeNode(t)
		n.machineID = "box"
		assistantHub(hub)
		agyHost, _ := dialBuiltinAgyForPromptFiles(t, n, "mixed-inst", nil)
		dshHost := dialRuntime(t, n, assistantRuntimeHello())
		cwd := identity.AssistantDir(n.home)
		if err := os.MkdirAll(cwd, 0o700); err != nil {
			t.Fatal(err)
		}
		cwd = resolved(t, cwd)
		writeFile(t, filepath.Join(cwd, "notes.txt"), "data")

		if err := dshHost.peer.Notify("runtime.sessions", map[string]any{"sessions": []map[string]any{
			{"session_id": "session-dsh-1", "cwd": cwd, "started_by_persona": true, "status": "idle"},
		}}); err != nil {
			t.Fatal(err)
		}
		if err := agyHost.peer.Notify("runtime.sessions", map[string]any{"sessions": []map[string]any{
			{"session_id": "agy-remote-latched", "cwd": cwd, "agent": agyAgent, "started_by_persona": true, "status": "idle"},
			{"session_id": "agy-own-1", "cwd": cwd, "agent": agyAgent, "started_by_persona": true, "status": "idle"},
		}}); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "dsh and agy sessions listed", func() bool {
			_, _, ok1 := n.runtimes.rowOf("session-dsh-1")
			_, _, ok2 := n.runtimes.rowOf("agy-remote-latched")
			_, _, ok3 := n.runtimes.rowOf("agy-own-1")
			return ok1 && ok2 && ok3
		})
		recordtest.Put(n.state, "agy-remote-latched", recordtest.Row{Cwd: cwd, Launcher: "agy", RemoteAgent: true})
		claudeID := newUUID()
		recordtest.Put(n.state, claudeID, recordtest.Row{Cwd: cwd, Launcher: "claude"})

		for _, tc := range []struct {
			name            string
			sessionID       string
			launcher        string
			strictCheck     bool // strict task_execution rejects cross-engine mismatch at checkTaskDirectory before prompt files
			sendUnavailable bool // non-strict resume keeps the conversation's own built-in agy launcher, so mismatched ref.Launcher returns selected_file_unavailable
		}{
			{"new dsh runtime", "", "dsh", false, false},
			{"dsh session with agy launcher", "session-dsh-1", "agy", true, false},
			{"agy session with claude launcher", "agy-own-1", "claude", true, true},
			{"claude session with agy launcher", claudeID, "agy", true, false},
			{"previously remote session on agy", "agy-remote-latched", "agy", false, false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				sel := makeSelection(n.machineID, cwd, tc.launcher)
				_, err := nodeCall(t, n, "assistant.content", map[string]any{
					"session_id": tc.sessionID, "cwd": cwd, "launcher": tc.launcher, "text": sel, "task_execution": true,
				})
				assertUnsupported(t, tc.name+" content", err)
				beforeStarts := len(agyHost.got("session.start")) + len(dshHost.got("session.start"))
				beforeSends := len(agyHost.got("session.send")) + len(dshHost.got("session.send"))
				_, err = nodeCall(t, n, "assistant.send", map[string]any{
					"session_id": tc.sessionID, "cwd": cwd, "launcher": tc.launcher, "text": sel,
					"task_input": true, "task_execution": !tc.strictCheck,
				})
				if tc.sendUnavailable {
					r := assertFileRefusalDelivery(t, err)
					wantUnavailable := i18n.T(i18n.Default, "assistant-schedule.selected_file_unavailable")
					if !strings.Contains(r.Message, wantUnavailable) {
						t.Fatalf("%s send: got %q, want %q", tc.name, r.Message, wantUnavailable)
					}
				} else {
					assertUnsupported(t, tc.name+" send", err)
				}
				if tc.strictCheck {
					if _, strictErr := nodeCall(t, n, "assistant.send", map[string]any{
						"session_id": tc.sessionID, "cwd": cwd, "launcher": tc.launcher, "text": sel,
						"task_input": true, "task_execution": true,
					}); strictErr == nil {
						t.Fatalf("%s strict send unexpectedly succeeded", tc.name)
					}
				}
				if gotStarts := len(agyHost.got("session.start")) + len(dshHost.got("session.start")); gotStarts != beforeStarts {
					t.Fatalf("%s unexpectedly started runtime session", tc.name)
				}
				if gotSends := len(agyHost.got("session.send")) + len(dshHost.got("session.send")); gotSends != beforeSends {
					t.Fatalf("%s unexpectedly sent to runtime", tc.name)
				}
			})
		}
	})
}

func TestPromptFilesManagedAgyStrictMultiTurnAndCwdDriftAndSecrets(t *testing.T) {
	wantUnavailable := i18n.T(i18n.Default, "assistant-schedule.selected_file_unavailable")
	assertUnavailable := func(t *testing.T, label string, err error) {
		t.Helper()
		r := assertFileRefusalDelivery(t, err)
		if !strings.Contains(r.Message, wantUnavailable) {
			t.Fatalf("%s: got %q, want %q", label, r.Message, wantUnavailable)
		}
	}

	t.Run("managed agy multi-turn strict task_execution resume succeeds and enforces launcher and cwd", func(t *testing.T) {
		n, hub := runtimeNode(t)
		n.machineID = "box"
		assistantHub(hub)
		setManagedEntries(n, map[string]proto.ManagedLauncher{"my-agy": {Name: "my-agy", Agent: agyAgent}})
		host, _ := dialBuiltinAgyForPromptFiles(t, n, "managed-strict-inst", nil)

		cwdA := resolved(t, t.TempDir())
		cwdB := resolved(t, t.TempDir())
		writeFile(t, filepath.Join(cwdA, "notes.txt"), "managed-a")
		writeFile(t, filepath.Join(cwdB, "other.txt"), "managed-b")

		host.answer = func(method string, raw json.RawMessage) (any, error) {
			if method == "session.start" {
				return map[string]any{"session": proto.Session{
					SessionID: "agy-managed-strict-1",
					Agent:     agyAgent,
					Cwd:       cwdA,
					Status:    proto.StatusIdle,
				}}, nil
			}
			return map[string]any{}, nil
		}

		selA := fmt.Sprintf(`<persona-context kind="file" path="notes.txt" machine="%s" cwd="%s" launcher="my-agy" runtime="">Notes</persona-context>`+"\n\nTurn 1", n.machineID, cwdA)
		res, err := nodeCall(t, n, "assistant.send", map[string]any{
			"cwd": cwdA, "launcher": "my-agy", "text": selA, "task_input": true, "task_execution": true,
		})
		if err != nil {
			t.Fatalf("turn 1 managed agy strict send failed: %v", err)
		}
		var startOut struct {
			SessionID string `json:"session_id"`
		}
		if err := json.Unmarshal(res, &startOut); err != nil || startOut.SessionID != "agy-managed-strict-1" {
			t.Fatalf("unexpected start output: %s %v", res, err)
		}

		// Companion reports row.Launcher == "" (only owner.hello.Launcher == "agy"), while st.Launcher == "my-agy".
		if err := host.peer.Notify("runtime.sessions", map[string]any{"sessions": []map[string]any{
			{"session_id": "agy-managed-strict-1", "cwd": cwdA, "agent": agyAgent, "started_by_persona": true, "status": "idle"},
		}}); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "managed agy session listed", func() bool {
			_, _, ok := n.runtimes.rowOf("agy-managed-strict-1")
			return ok
		})

		// Turn 2 with explicit launcher="my-agy" and task_execution=true must pass both assistant.content and assistant.send.
		for _, launcherArg := range []string{"my-agy", ""} {
			if _, err := nodeCall(t, n, "assistant.content", map[string]any{
				"session_id": "agy-managed-strict-1", "cwd": cwdA, "launcher": launcherArg, "text": selA, "task_execution": true,
			}); err != nil {
				t.Fatalf("turn 2 assistant.content (launcher=%q) failed: %v", launcherArg, err)
			}
			if _, err := nodeCall(t, n, "assistant.send", map[string]any{
				"session_id": "agy-managed-strict-1", "cwd": cwdA, "launcher": launcherArg, "text": selA,
				"task_input": true, "task_execution": true, "resume_only": true,
			}); err != nil {
				t.Fatalf("turn 2 strict assistant.send (launcher=%q) failed: %v", launcherArg, err)
			}
		}
		if got := len(host.got("session.send")); got != 3 {
			t.Fatalf("expected 3 session.send deliveries (turn 1 + 2 strict resumes), got %d", got)
		}

		// Switching from managed "my-agy" to plain "agy" on strict task_execution resume must still be refused.
		selPlain := fmt.Sprintf(`<persona-context kind="file" path="notes.txt" machine="%s" cwd="%s" launcher="agy" runtime="">Notes</persona-context>`, n.machineID, cwdA)
		if _, err := nodeCall(t, n, "assistant.send", map[string]any{
			"session_id": "agy-managed-strict-1", "cwd": cwdA, "launcher": "agy", "text": selPlain,
			"task_input": true, "task_execution": true, "resume_only": true,
		}); err == nil || !strings.Contains(err.Error(), "context differs") {
			t.Fatalf("switching managed my-agy to plain agy on strict resume was not refused: %v", err)
		}

		// Non-strict RPC attempting cwdB != assistantDir drift on a local built-in agy assistant session
		// must be refused with selected_file_unavailable in both assistant.content and assistant.send.
		asstDir := identity.AssistantDir(n.home)
		if err := os.MkdirAll(asstDir, 0o700); err != nil {
			t.Fatal(err)
		}
		asstDir = resolved(t, asstDir)
		if err := host.peer.Notify("runtime.sessions", map[string]any{"sessions": []map[string]any{
			{"session_id": "agy-managed-strict-1", "cwd": cwdA, "agent": agyAgent, "started_by_persona": true, "status": "idle"},
			{"session_id": "agy-asst-drift-1", "cwd": asstDir, "agent": agyAgent, "started_by_persona": true, "status": "idle"},
		}}); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "drift assistant session listed", func() bool {
			_, _, ok := n.runtimes.rowOf("agy-asst-drift-1")
			return ok
		})
		recordtest.Put(n.state, "agy-asst-drift-1", recordtest.Row{Cwd: asstDir, Launcher: "my-agy", RuntimeAssistant: true})

		selDrift := fmt.Sprintf(`<persona-context kind="file" path="other.txt" machine="%s" cwd="%s" launcher="my-agy" runtime="">Other</persona-context>`+"\n\nDrift", n.machineID, cwdB)
		_, err = nodeCall(t, n, "assistant.content", map[string]any{
			"session_id": "agy-asst-drift-1", "cwd": cwdB, "launcher": "my-agy", "text": selDrift,
		})
		assertUnavailable(t, "non-strict cwd drift assistant.content", err)
		_, err = nodeCall(t, n, "assistant.send", map[string]any{
			"session_id": "agy-asst-drift-1", "cwd": cwdB, "launcher": "my-agy", "text": selDrift, "task_input": true,
		})
		assertUnavailable(t, "non-strict cwd drift assistant.send", err)
		if got := len(host.got("session.send")); got != 3 {
			t.Fatalf("cwd drift unexpectedly delivered to runtime: sends=%d", got)
		}
	})

	t.Run("antigravity credentials refused via offLimits and >16 file count cap refused", func(t *testing.T) {
		n, hub := runtimeNode(t)
		n.machineID = "box"
		assistantHub(hub)
		host, _ := dialBuiltinAgyForPromptFiles(t, n, "agy-secrets-inst", nil)

		home := resolved(t, n.home)
		n.home = home
		agyDir := filepath.Join(home, ".gemini", "antigravity-cli")
		writeFile(t, filepath.Join(agyDir, "antigravity-oauth-token"), "secret-oauth-token")
		writeFile(t, filepath.Join(agyDir, "settings.json"), `{"apiKey":"secret"}`)

		customAgyDir := filepath.Join(home, "custom-agy-dir")
		writeFile(t, filepath.Join(customAgyDir, "antigravity-oauth-token"), "custom-secret-token")
		writeFile(t, filepath.Join(customAgyDir, "settings.json"), `{"apiKey":"custom-secret"}`)
		t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", customAgyDir)

		for _, relPath := range []string{
			filepath.ToSlash(filepath.Join(".gemini", "antigravity-cli", "antigravity-oauth-token")),
			filepath.ToSlash(filepath.Join(".gemini", "antigravity-cli", "settings.json")),
			filepath.ToSlash(filepath.Join("custom-agy-dir", "antigravity-oauth-token")),
			filepath.ToSlash(filepath.Join("custom-agy-dir", "settings.json")),
		} {
			sel := fmt.Sprintf(`<persona-context kind="file" path="%s" machine="%s" cwd="%s" launcher="agy" runtime="">Secret</persona-context>`, relPath, n.machineID, home)
			_, err := nodeCall(t, n, "assistant.content", map[string]any{"cwd": home, "launcher": "agy", "text": sel})
			assertUnavailable(t, "agy secret content "+relPath, err)
			_, err = nodeCall(t, n, "assistant.send", map[string]any{"cwd": home, "launcher": "agy", "text": sel, "task_input": true})
			assertUnavailable(t, "agy secret send "+relPath, err)
		}

		// >16 file references exceed promptcontent.Files cap (16) and must be refused before delivery.
		cwd := resolved(t, t.TempDir())
		var tags strings.Builder
		for i := range 17 {
			name := fmt.Sprintf("f%02d.txt", i)
			writeFile(t, filepath.Join(cwd, name), "ok")
			fmt.Fprintf(&tags, `<persona-context kind="file" path="%s" machine="%s" cwd="%s" launcher="agy" runtime="">%s</persona-context>`+"\n", name, n.machineID, cwd, name)
		}
		overCap := tags.String() + "\nRead all 17"
		_, err := nodeCall(t, n, "assistant.content", map[string]any{"cwd": cwd, "launcher": "agy", "text": overCap})
		assertUnavailable(t, ">16 files content", err)
		_, err = nodeCall(t, n, "assistant.send", map[string]any{"cwd": cwd, "launcher": "agy", "text": overCap, "task_input": true})
		assertUnavailable(t, ">16 files send", err)

		if len(host.got("session.start")) != 0 || len(host.got("session.send")) != 0 {
			t.Fatalf("refused secret or over-cap selections reached runtime: starts=%d sends=%d",
				len(host.got("session.start")), len(host.got("session.send")))
		}
	})
}
