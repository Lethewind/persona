//go:build !node_shard || node_assistant

package node

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/proto"
)

func clearOfflineCodexSources(n *Node) {
	n.codices.mu.Lock()
	clear(n.codices.threads)
	n.codices.mu.Unlock()
	n.mu.Lock()
	clear(n.paths)
	clear(n.pathsAt)
	clear(n.oldCache)
	n.mu.Unlock()
}

func clearOfflineCodexTrace(t *testing.T, trace string) {
	t.Helper()
	entries, err := os.ReadDir(trace)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if err := os.Remove(filepath.Join(trace, entry.Name())); err != nil {
			t.Fatal(err)
		}
	}
}

func TestOfflineCodexAssistantColdOpaqueSend(t *testing.T) {
	const raw = "019a0000-2000-7000-8000-333333333301"
	n, trace := offlineCodexProcessTest(t, raw)
	profile := t.TempDir()
	home := sessionScopePath(filepath.Join(profile, ".codex"))
	t.Setenv("CODEX_HOME", filepath.Join(t.TempDir(), ".codex"))
	n.configureCodex(proto.CodexConfig{Homes: []string{home}})
	id := codexSourceID(home, raw, n.codexInventory().LegacyHome)
	cwd := identity.HealthDir(n.home)
	if err := os.MkdirAll(cwd, 0o700); err != nil {
		t.Fatal(err)
	}
	writeOfflineAssistantHeader(t, profile, raw, cwd, map[string]any{"source": "vscode"})
	var persisted []byte
	n.state.persist = func(_ string, row sessionState) {
		var err error
		persisted, err = json.Marshal(row)
		if err != nil {
			t.Fatal(err)
		}
	}
	n.state.merge(map[string]sessionState{id: {Launcher: "codex", OriginKnown: true}})
	if rows := n.codexAssistantsAtRestIn(nil, newCodexListPass()); len(rows) != 1 || rows[0].SessionID != id || rows[0].Cwd != cwd {
		t.Fatalf("initial list = %+v", rows)
	}
	var saved sessionState
	if err := json.Unmarshal(persisted, &saved); err != nil || saved.Cwd != cwd {
		t.Fatalf("expected a persisted Cwd after listing, got %+v (%v)", saved, err)
	}
	n.state = newState()
	n.state.merge(map[string]sessionState{id: saved})
	clearOfflineCodexSources(n)
	if rows := n.codexAssistantsAtRestIn(nil, newCodexListPass()); len(rows) != 1 || rows[0].SessionID != id || rows[0].Cwd != cwd {
		t.Fatalf("list with persisted Cwd and cold registry = %+v", rows)
	}
	clearOfflineCodexSources(n)

	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	if _, err := requestCtx(t, ctx, n, "session.send", map[string]any{"session_id": id, "text": "Please continue", "origin_known": true}); err != nil {
		t.Fatal(err)
	}
	requireOfflineCodexFrame(t, trace, "thread-resume", map[string]string{"threadId": raw, "cwd": sessionScopePath(cwd)})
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
	homeA := sessionScopePath(filepath.Join(profileA, ".codex"))
	homeB := sessionScopePath(filepath.Join(profileB, ".codex"))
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
	n.state.put(raw, sessionState{Launcher: "codex", Cwd: cwd, OriginKnown: true})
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
	path := n.paths[raw]
	n.mu.Unlock()
	if path != sessionScopePath(pathA) {
		t.Fatalf("resumed path = %q, want %q", path, pathA)
	}
}

func TestOfflineCodexAssistantRejectsUnattestedHome(t *testing.T) {
	for _, name := range []string{"wrong home", "missing home"} {
		t.Run(name, func(t *testing.T) {
			n := codexTestNode(t)
			_, c, server := newFakeCodex(t, n, t.TempDir())
			c.resumeSource = codexSource{home: t.TempDir(), thread: testThread}
			init := map[string]string{}
			if name == "wrong home" {
				init["codexHome"] = t.TempDir()
			}
			server.mu.Lock()
			server.results["initialize"] = init
			server.results["thread/resume"] = map[string]any{"thread": map[string]string{"id": testThread}}
			server.mu.Unlock()
			if err := c.start(t.Context(), testThread, c.p.cwd, true); err == nil || len(server.sent("thread/resume")) != 0 {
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
			homeA := sessionScopePath(filepath.Join(profileA, ".codex"))
			homeB := sessionScopePath(filepath.Join(profileB, ".codex"))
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
			n.state.put(testThread, sessionState{Launcher: "codex", Cwd: cwd, OriginKnown: true})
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
	home := sessionScopePath(filepath.Join(profile, ".codex"))
	n.configureCodex(proto.CodexConfig{Homes: []string{home}})
	cwd := identity.HealthDir(n.home)
	path := writeOfflineAssistantHeader(t, profile, testThread, cwd, nil)
	id := n.registerCodex(home, testThread, path)
	if id == "" || id == testThread || n.transcriptPath(id) != path {
		t.Fatalf("failed to install readable opaque conversation %q", id)
	}
	n.state.put(id, sessionState{Launcher: "codex", Cwd: cwd, OriginKnown: true})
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
	home := sessionScopePath(filepath.Join(t.TempDir(), "profile"))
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
	requireOfflineCodexFrame(t, trace, "thread-start", map[string]string{"cwd": sessionScopePath(cwd)})
	requireOfflineCodexFrame(t, trace, "turn-start", map[string]string{"threadId": testThread})
	source, ok := n.codexSource(wantID)
	if !ok || source.home != home || source.thread != testThread || !fileExists(source.path) {
		t.Fatalf("new source = %+v, present=%t", source, ok)
	}
	p := n.takeAssistant(wantID)
	if p == nil {
		t.Fatal("the public ID did not own the new process")
	}
	stopAndWait([]*assistantProc{p})
	clearOfflineCodexSources(n)
	clearOfflineCodexTrace(t, trace)
	t.Setenv("CODEX_HOME", n.legacyCodexHome())
	if _, err := requestCtx(t, ctx, n, "session.send", map[string]any{"session_id": wantID, "text": "continue in alternate home"}); err != nil {
		t.Fatal(err)
	}
	requireOfflineCodexFrame(t, trace, "thread-resume", map[string]string{"threadId": testThread, "cwd": sessionScopePath(cwd)})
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
			n.state.put(testThread, sessionState{Launcher: "codex", Cwd: cwd, OriginKnown: true})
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
			n.mu.Lock()
			p := n.processes.Session(testThread)
			n.mu.Unlock()
			if p == nil || !p.alive() || p.cwd != cwd {
				t.Fatal("fixture did not establish a live process in the original manager's directory")
			}
			waitFor(t, "the original turn to finish", func() bool {
				_, state := n.segmentTurn(testThread)
				p.mu.Lock()
				observed := p.tasksObserved
				p.mu.Unlock()
				return state.Status == proto.StatusIdle && observed
			})
			clearOfflineCodexTrace(t, trace)
			if _, err := request(t, n, "node.configure", map[string]any{"machine_id": "box", "manager_id": next.id}); err != nil {
				t.Fatal(err)
			}
			if _, err := requestCtx(t, ctx, n, "session.send", send); !errors.Is(err, errAssistantDirectoryUnverified) {
				t.Fatalf("send returned %v", err)
			}
			if _, err := requestCtx(t, ctx, n, "assistant.compact", map[string]any{"session_id": testThread}); !errors.Is(err, errAssistantDirectoryUnverified) {
				t.Fatalf("compact returned %v", err)
			}
			p.mu.Lock()
			p.busy = true
			p.cx.mu.Lock()
			p.cx.turnID = "confirmed-turn"
			p.cx.mu.Unlock()
			p.mu.Unlock()
			if conn, state := n.segmentTurn(testThread); conn != p.cx || state.Status != proto.StatusWorking || state.Reason.refused() {
				t.Fatalf("segment interrupt precondition = %+v", state)
			}
			if _, err := requestCtx(t, ctx, n, "assistant.segment.interrupt", map[string]any{
				"session_id": testThread, "expected_turn_id": "confirmed-turn", "expires_at": time.Now().Add(3 * time.Second),
			}); !errors.Is(err, errAssistantDirectoryUnverified) {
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
	n.state.put(testThread, sessionState{Launcher: "codex", OriginKnown: true})
	if err := os.MkdirAll(n.assistantFallbackDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, method := range []string{"assistant.send", "session.send", "assistant.compact"} {
		t.Run(method, func(t *testing.T) {
			if _, err := request(t, n, method, map[string]any{
				"session_id": testThread, "text": "continue", "origin_known": true,
			}); !errors.Is(err, errAssistantDirectoryUnverified) {
				t.Fatalf("%s returned %v", method, err)
			}
			if st, _ := n.state.get(testThread); st.Cwd != "" {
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
	n.state.put(id, sessionState{Launcher: "codex", Cwd: cwd, OriginKnown: true})
	if _, err := n.assistantSend(t.Context(), id, "", "", "Do not send", nil, "", ""); !errors.Is(err, errCodexAssistantThreadUnresolved) {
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
	n.state.put(testThread, sessionState{OriginKnown: true})
	if rows := n.codexAssistantsAtRestIn(nil, newCodexListPass()); len(rows) != 1 || rows[0].SessionID != testThread {
		t.Fatalf("list = %+v", rows)
	}
	if st, _ := n.state.get(testThread); st.Cwd != cwd || st.Launcher != "" {
		t.Fatalf("state after listing = %+v", st)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	if err := n.assistantCompact(ctx, testThread, false); err != nil {
		t.Fatal(err)
	}
	requireOfflineCodexFrame(t, trace, "thread-resume", map[string]string{"threadId": testThread, "cwd": sessionScopePath(cwd)})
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
	id, err := n.assistantSend(t.Context(), "", cwd, "codex", "", nil, "", "", task)
	if err != nil {
		t.Fatal(err)
	}
	if fileExists(filepath.Join(trace, "turn-start")) {
		t.Fatal("empty start sent a turn")
	}
	// For an existing task the manager explicitly attests an ordinary origin.
	task.Origin = ""
	hub.setCatalog("changed", nil)
	got, err := n.assistantSend(t.Context(), id, cwd, "codex", "First scheduled input.", nil, "", "", task)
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
				// The fake server rejects a request whose trace cannot be written.
				if err := os.Mkdir(filepath.Join(trace, "thread-read"), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			id, err := n.assistantSend(t.Context(), "", cwd, "codex", "", nil, "", "", ex)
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
