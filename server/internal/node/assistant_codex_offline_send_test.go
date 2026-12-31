//go:build !node_shard || node_assistant

package node

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/codexapptest"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/proto"
)

func clearOfflineCodexSources(n *Node) {
	n.codices.mu.Lock()
	clear(n.codices.threads)
	n.codices.mu.Unlock()
	n.mu.Lock()
	n.localTranscripts.Paths().Clear()
	n.opaqueLookup = nil // the next lookup starts a fresh private ledger
	n.mu.Unlock()
}

func TestCodexAssistantStartTiming(t *testing.T) {
	codexapptest.CheckStartTiming(t, func(t *testing.T) (*log.Logger, string, func(context.Context) error) {
		n, trace := offlineCodexProcessTest(t, testThread)
		n.configureCodex(proto.CodexConfig{})
		t.Setenv("CODEX_HOME", n.legacyCodexHome())
		cwd := prepareCategoriesDir(t, n, ".persona/assistant", []string{})
		return n.logger, trace, func(ctx context.Context) error {
			_, err := n.admitAssistant(sessionexec.WithSendTrace(ctx, "timing-test"), assistantMessage{cwd: cwd, launcher: "codex", text: "First test input."})
			return err
		}
	})
}

func TestOfflineCodexAssistantColdOpaqueSend(t *testing.T) {
	const raw = "019a0000-2000-7000-8000-333333333301"
	n, trace := offlineCodexProcessTest(t, raw)
	profile := t.TempDir()
	home := nodeassistant.ScopePath(filepath.Join(profile, ".codex"))
	t.Setenv("CODEX_HOME", filepath.Join(t.TempDir(), ".codex"))
	n.configureCodex(proto.CodexConfig{Homes: []string{home}})
	id := codexSourceID(home, raw, n.codexInventory().LegacyHome)
	cwd := identity.HealthDir(n.home)
	if err := os.MkdirAll(cwd, 0o700); err != nil {
		t.Fatal(err)
	}
	writeOfflineAssistantHeader(t, profile, raw, cwd, map[string]any{"source": "vscode"})
	var persisted []byte
	recordtest.OnSave(n.state, func(_ string, row recordtest.Row) {
		var err error
		persisted, err = json.Marshal(row)
		if err != nil {
			t.Fatal(err)
		}
	})
	recordtest.Load(n.state, map[string]recordtest.Row{id: {Launcher: "codex", OriginKnown: true}})
	if rows := n.codexAssistantsAtRestIn(nil, newListRound()); len(rows) != 1 || rows[0].SessionID != id || rows[0].Cwd != cwd {
		t.Fatalf("initial list = %+v", rows)
	}
	var saved recordtest.Row
	if err := json.Unmarshal(persisted, &saved); err != nil || saved.Cwd != cwd {
		t.Fatalf("expected a persisted Cwd after listing, got %+v (%v)", saved, err)
	}
	n.state = newRecords()
	recordtest.Load(n.state, map[string]recordtest.Row{id: saved})
	clearOfflineCodexSources(n)
	if rows := n.codexAssistantsAtRestIn(nil, newListRound()); len(rows) != 1 || rows[0].SessionID != id || rows[0].Cwd != cwd {
		t.Fatalf("list with persisted Cwd and cold registry = %+v", rows)
	}
	clearOfflineCodexSources(n)

	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	if _, err := requestCtx(t, ctx, n, "session.send", map[string]any{"session_id": id, "text": "Please continue", "origin_known": true}); err != nil {
		t.Fatal(err)
	}
	requireOfflineCodexFrame(t, trace, "thread-resume", map[string]string{"threadId": raw, "cwd": nodeassistant.ScopePath(cwd)})
	requireOfflineCodexFrame(t, trace, "turn-start", map[string]string{"threadId": raw})
	n.mu.Lock()
	proc := n.processes.Session(id)
	other := n.processes.Session(raw)
	n.mu.Unlock()
	if proc == nil || other != nil {
		t.Fatalf("the resumed process lost its public session ID")
	}
}

func TestOfflineCodexAssistantSameThreadInTwoHomes(t *testing.T) {
	const raw = "019a0000-2000-7000-8000-333333333311"
	n, trace := offlineCodexProcessTest(t, raw)
	profileA, profileB := t.TempDir(), t.TempDir()
	homeA := nodeassistant.ScopePath(filepath.Join(profileA, ".codex"))
	homeB := nodeassistant.ScopePath(filepath.Join(profileB, ".codex"))
	t.Setenv("CODEX_HOME", homeB)
	n.configureCodex(proto.CodexConfig{LegacyHome: homeA, Homes: []string{homeB}})
	cwd := identity.HealthDir(n.home)
	if err := os.MkdirAll(cwd, 0o700); err != nil {
		t.Fatal(err)
	}
	pathA := writeOfflineAssistantHeader(t, profileA, raw, cwd, nil)
	pathB := writeOfflineAssistantHeader(t, profileB, raw, t.TempDir(), nil)
	if got := n.registerCodex(homeA, raw, pathA); got != raw {
		t.Fatalf("legacy home registry ID = %q, want %q", got, raw)
	}
	if got := n.registerCodex(homeB, raw, pathB); got == "" || got == raw {
		t.Fatalf("alternate home registry ID = %q, want an opaque ID", got)
	}
	recordtest.Put(n.state, raw, recordtest.Row{Launcher: "codex", Cwd: cwd, OriginKnown: true})
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	if _, err := requestCtx(t, ctx, n, "session.send", map[string]any{"session_id": raw, "text": "Continue in A"}); err != nil {
		t.Fatal(err)
	}
	actual, err := os.ReadFile(filepath.Join(trace, "codex-home"))
	if err != nil || string(actual) != homeA {
		t.Fatalf("the child opened %q (%v), want %q", actual, err, homeA)
	}
	requireOfflineCodexFrame(t, trace, "thread-resume", map[string]string{"threadId": raw})
	requireOfflineCodexFrame(t, trace, "turn-start", map[string]string{"threadId": raw})
	n.mu.Lock()
	path := n.localTranscripts.Paths().Path(raw)
	n.mu.Unlock()
	if path != nodeassistant.ScopePath(pathA) {
		t.Fatalf("resumed path = %q, want %q", path, pathA)
	}
}

func TestOfflineCodexAssistantRejectsUnattestedHome(t *testing.T) {
	for _, name := range []string{"wrong home", "missing home"} {
		t.Run(name, func(t *testing.T) {
			n := codexTestNode(t)
			p, c, server := newFakeCodexOn(t, n, t.TempDir(), agentexec.CodexLink{ResumeHome: t.TempDir(), ResumeThread: testThread})
			init := map[string]string{}
			if name == "wrong home" {
				init["codexHome"] = t.TempDir()
			}
			server.mu.Lock()
			server.results["initialize"] = init
			server.results["thread/resume"] = map[string]any{"thread": map[string]string{"id": testThread}}
			server.mu.Unlock()
			if err := n.openAssistantCodex(t.Context(), c, testThread, p.StartedWith().Cwd, true); err == nil || len(server.sent("thread/resume")) != 0 {
				t.Fatalf("home %q should be refused before thread/resume, got %v", init["codexHome"], err)
			}
		})
	}
}

func TestOfflineCodexAssistantColdArchivedLegacyHome(t *testing.T) {
	for _, hasArchive := range []bool{true, false} {
		name := "archived"
		if !hasArchive {
			name = "missing in legacy home"
		}
		t.Run(name, func(t *testing.T) {
			n, trace := offlineCodexProcessTest(t, testThread)
			profileA, profileB := t.TempDir(), t.TempDir()
			homeA := nodeassistant.ScopePath(filepath.Join(profileA, ".codex"))
			homeB := nodeassistant.ScopePath(filepath.Join(profileB, ".codex"))
			t.Setenv("CODEX_HOME", homeB)
			n.configureCodex(proto.CodexConfig{LegacyHome: homeA, Homes: []string{homeB}})
			cwd := identity.HealthDir(n.home)
			active := writeOfflineAssistantHeader(t, profileA, testThread, cwd, nil)
			if n.registerCodex(homeA, testThread, active) != testThread {
				t.Fatal("legacy thread was not registered as a raw ID")
			}
			archive := filepath.Join(homeA, "archived_sessions", filepath.Base(active))
			if err := os.MkdirAll(filepath.Dir(archive), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(active, archive); err != nil {
				t.Fatal(err)
			}
			if !hasArchive {
				if err := os.Remove(archive); err != nil {
					t.Fatal(err)
				}
			}
			if path := writeOfflineAssistantHeader(t, profileB, testThread, t.TempDir(), nil); rolloutThreadID(homeB, path) != testThread {
				t.Fatal("alternate home fixture has no colliding raw ID")
			}
			recordtest.Put(n.state, testThread, recordtest.Row{Launcher: "codex", Cwd: cwd, OriginKnown: true})
			clearOfflineCodexSources(n)
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			_, err := requestCtx(t, ctx, n, "session.send", map[string]any{"session_id": testThread, "text": "continue in the legacy home"})
			if !hasArchive {
				if !errors.Is(err, errCodexAssistantThreadUnresolved) {
					t.Fatalf("absent legacy thread returned %v", err)
				}
				requireNoOfflineCodexFrames(t, trace)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			requireOfflineCodexFrame(t, trace, "thread-resume", map[string]string{"threadId": testThread})
			requireOfflineCodexFrame(t, trace, "turn-start", map[string]string{"threadId": testThread})
			actual, err := os.ReadFile(filepath.Join(trace, "codex-home"))
			if err != nil || string(actual) != homeA {
				t.Fatalf("opened %q (%v), want legacy home %q", actual, err, homeA)
			}
			if path := n.transcriptPath(testThread); path != archive {
				t.Fatalf("returned rollout %q, want %q", path, archive)
			}
		})
	}
}

func TestOfflineCodexAssistantKnownOpaqueRolloutRemoved(t *testing.T) {
	n, trace := offlineCodexProcessTest(t, testThread)
	profile := t.TempDir()
	home := nodeassistant.ScopePath(filepath.Join(profile, ".codex"))
	n.configureCodex(proto.CodexConfig{Homes: []string{home}})
	cwd := identity.HealthDir(n.home)
	path := writeOfflineAssistantHeader(t, profile, testThread, cwd, nil)
	id := n.registerCodex(home, testThread, path)
	if id == "" || id == testThread || n.transcriptPath(id) != path {
		t.Fatalf("failed to install readable opaque conversation %q", id)
	}
	recordtest.Put(n.state, id, recordtest.Row{Launcher: "codex", Cwd: cwd, OriginKnown: true})
	if err := os.Rename(path, filepath.Join(t.TempDir(), "moved.jsonl")); err != nil {
		t.Fatal(err)
	}
	if _, ok := n.codexSource(id); !ok {
		t.Fatal("the registry mapping must survive moving the rollout")
	}
	for _, launcher := range []string{"", "claude"} {
		if _, err := request(t, n, "session.send", map[string]any{
			"session_id": id, "launcher": launcher, "text": "must not start a new conversation",
		}); !errors.Is(err, errCodexAssistantThreadUnresolved) {
			t.Fatalf("missing rollout with launcher %q returned %v", launcher, err)
		}
	}
	requireNoOfflineCodexFrames(t, trace)
}

func TestOfflineCodexAssistantNewAlternateHomeColdResume(t *testing.T) {
	n, trace := offlineCodexProcessTest(t, testThread)
	home := nodeassistant.ScopePath(filepath.Join(t.TempDir(), "profile"))
	n.configureCodex(proto.CodexConfig{})
	t.Setenv("CODEX_HOME", home)
	wantID := codexSourceID(home, testThread, n.legacyCodexHome())
	cwd := identity.HealthDir(n.home)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	reply, err := requestCtx(t, ctx, n, "assistant.send", map[string]any{"cwd": cwd, "launcher": "codex", "text": "start in alternate home"})
	if err != nil || reply["session_id"] != wantID || wantID == testThread {
		t.Fatalf("new session = %v (%v), want %q", reply, err, wantID)
	}
	requireOfflineCodexFrame(t, trace, "thread-start", map[string]string{"cwd": nodeassistant.ScopePath(cwd)})
	requireOfflineCodexFrame(t, trace, "turn-start", map[string]string{"threadId": testThread})
	source, ok := n.codexSource(wantID)
	if !ok || source.home != home || source.thread != testThread || !fileExists(source.path) {
		t.Fatalf("new source = %+v, present=%t", source, ok)
	}
	p := n.takeAssistant(wantID)
	if p == nil {
		t.Fatal("the public ID did not own the new process")
	}
	stopAndWait([]*nodeassistant.Process{p})
	clearOfflineCodexSources(n)
	codexapptest.ClearTrace(t, trace)
	t.Setenv("CODEX_HOME", n.legacyCodexHome())
	if _, err := requestCtx(t, ctx, n, "session.send", map[string]any{"session_id": wantID, "text": "continue in alternate home"}); err != nil {
		t.Fatal(err)
	}
	requireOfflineCodexFrame(t, trace, "thread-resume", map[string]string{"threadId": testThread, "cwd": nodeassistant.ScopePath(cwd)})
	requireOfflineCodexFrame(t, trace, "turn-start", map[string]string{"threadId": testThread})
	if _, err := os.Stat(filepath.Join(trace, "thread-start")); !os.IsNotExist(err) {
		t.Fatalf("cold resume reached thread/start: %v", err)
	}
}

func TestOfflineCodexAssistantLiveProcessChecksManager(t *testing.T) {
	const manager = "m-abcdef"
	for _, next := range []struct {
		name string
		id   any
	}{{"revoked", nil}, {"transferred", "m-123abc"}} {
		t.Run(next.name, func(t *testing.T) {
			n, trace := offlineCodexProcessTest(t, testThread)
			n.configureCodex(proto.CodexConfig{})
			cwd := filepath.Join(n.dir, identity.HealthDirName(manager))
			writeOfflineAssistantHeader(t, n.home, testThread, cwd, nil)
			recordtest.Put(n.state, testThread, recordtest.Row{Launcher: "codex", Cwd: cwd, OriginKnown: true})
			if _, err := request(t, n, "node.configure", map[string]any{"machine_id": "box", "manager_id": manager}); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			send := map[string]any{"session_id": testThread, "text": "continue"}
			if _, err := requestCtx(t, ctx, n, "session.send", send); err != nil {
				t.Fatal(err)
			}
			requireOfflineCodexFrame(t, trace, "thread-resume", map[string]string{"threadId": testThread})
			requireOfflineCodexFrame(t, trace, "turn-start", map[string]string{"threadId": testThread})
			p := n.localSessionProc(testThread)
			if p == nil || !p.Alive() || p.StartedWith().Cwd != cwd {
				t.Fatal("fixture did not establish a live process in the original manager's directory")
			}
			waitFor(t, "the original turn to finish", func() bool {
				_, state := nodeassistant.W122SegmentTurn(w122InterruptDeps{n.state, w122SegmentDeps{n}}, testThread)
				observed := nowOf(p).TasksObserved
				return state.Status() == proto.StatusIdle && observed
			})
			codexapptest.ClearTrace(t, trace)
			if _, err := request(t, n, "node.configure", map[string]any{"machine_id": "box", "manager_id": next.id}); err != nil {
				t.Fatal(err)
			}
			if _, err := requestCtx(t, ctx, n, "session.send", send); !errors.Is(err, codexhome.ErrAssistantDirectoryUnverified) {
				t.Fatalf("send returned %v", err)
			}
			if _, err := requestCtx(t, ctx, n, "assistant.compact", map[string]any{"session_id": testThread}); !errors.Is(err, codexhome.ErrAssistantDirectoryUnverified) {
				t.Fatalf("compact returned %v", err)
			}
			n.codexNotified(p.Codex(), "turn/started", json.RawMessage(`{"turn":{"id":"confirmed-turn"}}`))
			if conn, state := nodeassistant.W122SegmentTurn(w122InterruptDeps{n.state, w122SegmentDeps{n}}, testThread); conn != p.Codex() || state.Status() != proto.StatusWorking || state.Reason().Refused() {
				t.Fatalf("segment interrupt precondition = %+v", state)
			}
			if _, err := requestCtx(t, ctx, n, "assistant.segment.interrupt", map[string]any{
				"session_id": testThread, "expected_turn_id": "confirmed-turn", "expires_at": time.Now().Add(3 * time.Second),
			}); !errors.Is(err, codexhome.ErrAssistantDirectoryUnverified) {
				t.Fatalf("segment interrupt returned %v", err)
			}
			requireNoOfflineCodexFrames(t, trace)
		})
	}
}

func TestOfflineCodexAssistantColdOperationsRejectUnownedCwd(t *testing.T) {
	n, trace := offlineCodexProcessTest(t, testThread)
	n.configureCodex(proto.CodexConfig{})
	cwd := filepath.Join(n.dir, identity.HealthDirName("m-abcdef"))
	path := writeOfflineAssistantHeader(t, n.home, testThread, cwd, nil)
	if n.registerCodex(n.legacyCodexHome(), testThread, path) != testThread {
		t.Fatal("failed to register the inaccessible rollout")
	}
	recordtest.Put(n.state, testThread, recordtest.Row{Launcher: "codex", OriginKnown: true})
	if err := os.MkdirAll(n.assistantFallbackDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, method := range []string{"assistant.send", "session.send", "assistant.compact"} {
		t.Run(method, func(t *testing.T) {
			if _, err := request(t, n, method, map[string]any{
				"session_id": testThread, "text": "continue", "origin_known": true,
			}); !errors.Is(err, codexhome.ErrAssistantDirectoryUnverified) {
				t.Fatalf("%s returned %v", method, err)
			}
			if st, _ := recordtest.Get(n.state, testThread); st.Cwd != "" {
				t.Fatalf("refused operation persisted cwd %q", st.Cwd)
			}
			requireNoOfflineCodexFrames(t, trace)
		})
	}
}

func TestOfflineCodexAssistantRejectsUnmappedOpaqueID(t *testing.T) {
	n, trace := offlineCodexProcessTest(t, testThread)
	id := codexSourceID(filepath.Join(t.TempDir(), ".codex"), testThread, n.codexHome())
	cwd := identity.HealthDir(n.home)
	recordtest.Put(n.state, id, recordtest.Row{Launcher: "codex", Cwd: cwd, OriginKnown: true})
	if _, err := n.admitAssistant(t.Context(), assistantMessage{id: id, text: "Do not send"}); !errors.Is(err, errCodexAssistantThreadUnresolved) {
		t.Fatalf("unmapped public ID returned %v", err)
	}
	for _, method := range []string{"thread-resume", "thread-start", "turn-start"} {
		if _, err := os.Stat(filepath.Join(trace, method)); !os.IsNotExist(err) {
			t.Fatalf("unmapped public ID reached %s: %v", method, err)
		}
	}
}

func TestOfflineCodexAssistantColdCompactAfterList(t *testing.T) {
	n, trace := offlineCodexProcessTest(t, testThread)
	n.configureCodex(proto.CodexConfig{})
	cwd := identity.HealthDir(n.home)
	writeOfflineAssistantHeader(t, n.home, testThread, cwd, nil)
	recordtest.Put(n.state, testThread, recordtest.Row{OriginKnown: true})
	if rows := n.codexAssistantsAtRestIn(nil, newListRound()); len(rows) != 1 || rows[0].SessionID != testThread {
		t.Fatalf("list = %+v", rows)
	}
	if st, _ := recordtest.Get(n.state, testThread); st.Cwd != cwd || st.Launcher != "" {
		t.Fatalf("state after listing = %+v", st)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	if err := n.assistantCompact(ctx, testThread, false); err != nil {
		t.Fatal(err)
	}
	requireOfflineCodexFrame(t, trace, "thread-resume", map[string]string{"threadId": testThread, "cwd": nodeassistant.ScopePath(cwd)})
	requireOfflineCodexFrame(t, trace, "thread-compact-start", map[string]string{"threadId": testThread})
}

func TestScheduledCodexFirstTurnAfterCatalogChange(t *testing.T) {
	n, trace, hub := offlineCodexWithHub(t, testThread)
	n.configureCodex(proto.CodexConfig{})
	t.Setenv("CODEX_HOME", n.legacyCodexHome())
	t.Setenv("PERSONA_FAKE_CODEX_LAZY", "1")
	hub.setCatalog("initial", nil)
	cwd := prepareCategoriesDir(t, n, ".persona/assistant", []string{})
	task := modelExecution{Strict: true, Origin: "task", OriginKnown: true}
	id, err := n.admitAssistant(t.Context(), assistantMessage{cwd: cwd, launcher: "codex"}, task)
	if err != nil {
		t.Fatal(err)
	}
	if fileExists(filepath.Join(trace, "turn-start")) {
		t.Fatal("empty start sent a turn")
	}
	// For an existing task the manager explicitly attests an ordinary origin.
	task.Origin = ""
	hub.setCatalog("changed", nil)
	got, err := n.admitAssistant(t.Context(), assistantMessage{id: id, cwd: cwd, launcher: "codex", text: "First scheduled input."}, task)
	if err != nil || got != id {
		t.Fatalf("first send returned %q, want %q: %v", got, id, err)
	}
	methods, err := os.ReadFile(filepath.Join(trace, "methods"))
	if err != nil || strings.Contains(string(methods), "thread/name/set") || strings.Count(string(methods), "thread/start\n") != 1 ||
		strings.Count(string(methods), "thread/resume\n") != 1 || strings.Count(string(methods), "turn/start\n") != 1 {
		t.Fatalf("expected one start, resume and turn: %s, %v", methods, err)
	}
	if turn, err := os.ReadFile(filepath.Join(trace, "turn-start")); err != nil || !strings.Contains(string(turn), "First scheduled input.") {
		t.Fatalf("missing first input: %s, %v", turn, err)
	}
}

func TestEmptyCodexStartPersistence(t *testing.T) {
	for _, tc := range []struct {
		name         string
		task, refuse bool
	}{
		{name: "ordinary start stays lazy"},
		{name: "scheduled start is resumable before receipt", task: true},
		{name: "failed preparation returns no session", task: true, refuse: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, trace := offlineCodexProcessTest(t, testThread)
			n.configureCodex(proto.CodexConfig{})
			t.Setenv("CODEX_HOME", n.legacyCodexHome())
			t.Setenv("PERSONA_FAKE_CODEX_LAZY", "1")
			cwd := prepareCategoriesDir(t, n, ".persona/assistant", []string{})
			ex := modelExecution{OriginKnown: true}
			if tc.task {
				ex.Strict, ex.Origin = true, "task"
			}
			if tc.refuse {
				codexapptest.RejectMethod(t, trace, "thread-read")
			}
			id, err := n.admitAssistant(t.Context(), assistantMessage{cwd: cwd, launcher: "codex"}, ex)
			if (err != nil) != tc.refuse || (id == "") != tc.refuse || fileExists(filepath.Join(trace, "turn-start")) {
				t.Fatalf("empty start: id=%q err=%v", id, err)
			}
			if !tc.refuse {
				if _, ok := n.codexAssistantResumeSource(id, nil); ok != tc.task {
					t.Fatalf("resumable=%t, want %t", ok, tc.task)
				}
			}
		})
	}
}
