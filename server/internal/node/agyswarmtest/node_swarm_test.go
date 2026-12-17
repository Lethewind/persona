package agyswarmtest_test

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

const (
	coordUUID   = "11111111-2222-3333-4444-555555555555"
	worker1UUID = "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
	worker2UUID = "99999999-8888-7777-6666-555555555555"
	plainUUID   = "22222222-3333-4444-5555-666666666666"
)

func writeSwarmFixture(t *testing.T, dataRoot, convID, title string, active bool) {
	t.Helper()
	swarmDir := filepath.Join(dataRoot, "brain", convID, ".system_generated", "swarm")
	if err := os.MkdirAll(swarmDir, 0o755); err != nil {
		t.Fatal(err)
	}
	w1Phase, w1Killed := "KILLED", true
	if active {
		w1Phase, w1Killed = "RUNNING", false
	}
	write := func(name, content string) {
		if err := os.WriteFile(filepath.Join(swarmDir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("swarm.json", `{"version":1,"backend":"local","swarm_id":"`+convID+`","created_at":"2026-12-17T06:52:08Z"}`)
	write("plan.json", `{"goal":{"title":"`+title+`","line":"Audit code paths"},"tasks":{"worker-a":"Task A","worker-b":"Task B"},"threads":[{"id":"t-1","title":"Main","goal":"Core","tasks":["worker-a","worker-b"]}]}`)
	members, _ := json.Marshal(map[string]any{
		"title": title,
		"members": map[string]any{
			"coordinator": map[string]any{"role": "coordinator", "phase": "RUNNING", "wake_mode": "mentions", "killed": false, "model": "gemini-4", "conversation_id": convID, "last_read_seq": 3},
			"worker-a":    map[string]any{"role": "worker", "phase": w1Phase, "wake_mode": "working", "killed": w1Killed, "model": "gemini-4", "conversation_id": worker1UUID, "last_read_seq": 3},
			"worker-b":    map[string]any{"role": "worker", "phase": "KILLED", "wake_mode": "mentions", "killed": true, "model": "gemini-4", "conversation_id": worker2UUID, "last_read_seq": 2},
		},
	})
	write("members.json", string(members))
	write("board.jsonl",
		`{"seq":1,"agent":"coordinator","text":"brief worker-a","time":"2026-12-17 01:53:16","kind":"brief"}`+"\n"+
			`{"seq":2,"agent":"worker-a","text":"found hotspot","time":"2026-12-17 01:55:00"}`+"\n"+
			`{"seq":3,"agent":"worker-b","text":"done","time":"2026-12-17 01:56:00"}`+"\n")
}

func startStandaloneNode(t *testing.T) (hub *rpc.Peer, runtimeSock string, cleanup func()) {
	t.Helper()
	// Use short temp dir under /tmp so Unix socket paths stay well under 104 bytes.
	sockDir, err := os.MkdirTemp("", "pswarm-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })

	home := t.TempDir()
	dataDir := filepath.Join(home, ".persona")
	defaultAgy := filepath.Join(home, ".gemini", "antigravity-cli")
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("PERSONA_HOME", dataDir)
	t.Setenv("HERDR_SOCKET_PATH", filepath.Join(sockDir, "h.sock"))
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", defaultAgy)
	// Prevent auto-companions from launching host binaries during tests.
	t.Setenv("PATH", filepath.Join(home, "empty-bin"))

	n, err := node.New("test")
	if err != nil {
		t.Fatal(err)
	}
	cfg := node.LocalConfig{
		DataDir:     dataDir,
		AttachPath:  filepath.Join(sockDir, "attach.sock"),
		HookPath:    filepath.Join(sockDir, "node.sock"),
		RuntimePath: filepath.Join(sockDir, "runtime.sock"),
	}
	c1, c2 := net.Pipe()
	ctx, cancel := context.WithCancel(t.Context())
	doneNode := make(chan struct{})
	go func() {
		defer close(doneNode)
		_ = node.ServeStandalone(ctx, n, cfg, c1, c1)
	}()
	hubPeer := rpc.New("hub", c2)
	doneHub := make(chan struct{})
	go func() {
		defer close(doneHub)
		_ = hubPeer.Serve(ctx, c2)
	}()

	// Wait until runtime.sock accepts connections.
	deadline := time.Now().Add(5 * time.Second)
	sockTicker := time.NewTicker(20 * time.Millisecond)
	defer sockTicker.Stop()
	for {
		if _, err := os.Stat(cfg.RuntimePath); err == nil {
			break
		}
		if time.Now().After(deadline) {
			cancel()
			t.Fatalf("runtime.sock did not appear at %s", cfg.RuntimePath)
		}
		<-sockTicker.C
	}

	cleanup = func() {
		cancel()
		_ = c1.Close()
		_ = c2.Close()
		<-doneNode
		<-doneHub
	}
	return hubPeer, cfg.RuntimePath, cleanup
}

type fakeRuntime struct {
	peer   *rpc.Peer
	conn   net.Conn
	cancel context.CancelFunc
	done   chan struct{}
}

func connectFakeRuntime(t *testing.T, sock, runtimeID, agent, dataDir string, sessions []proto.Session) *fakeRuntime {
	t.Helper()
	conn, err := net.DialTimeout("unix", sock, 3*time.Second)
	if err != nil {
		t.Fatalf("dial %s: %v", sock, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	peer := rpc.New("rt-"+runtimeID, conn)
	known := make(map[string]bool, len(sessions))
	for _, s := range sessions {
		known[s.SessionID] = true
	}
	peer.OnRequest = func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		var p struct {
			SessionID string `json:"session_id"`
		}
		_ = json.Unmarshal(raw, &p)
		switch method {
		case "session.info":
			if !known[p.SessionID] {
				return nil, &rpc.Error{Code: proto.CodeNotFound, Message: "session not found"}
			}
			return map[string]any{"session_id": p.SessionID, "agent": agent}, nil
		case "session.items":
			if !known[p.SessionID] {
				return nil, &rpc.Error{Code: proto.CodeNotFound, Message: "session not found"}
			}
			return map[string]any{"items": []any{}}, nil
		default:
			return map[string]any{"ok": true}, nil
		}
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = peer.Serve(ctx, conn)
	}()
	var helloRes map[string]any
	if err := peer.Call(ctx, "runtime.hello", map[string]any{
		"runtime":  runtimeID,
		"name":     runtimeID,
		"agent":    agent,
		"instance": "inst-" + runtimeID,
		"data_dir": dataDir,
		"caps":     map[string]any{},
	}, &helloRes); err != nil {
		cancel()
		_ = conn.Close()
		t.Fatalf("runtime.hello(%s): %v", runtimeID, err)
	}
	if err := peer.Notify("runtime.sessions", map[string]any{"sessions": sessions}); err != nil {
		cancel()
		_ = conn.Close()
		t.Fatalf("runtime.sessions(%s): %v", runtimeID, err)
	}
	return &fakeRuntime{peer: peer, conn: conn, cancel: cancel, done: done}
}

func (f *fakeRuntime) Close() {
	f.cancel()
	_ = f.conn.Close()
	<-f.done
}

func waitUntilSessionKnown(t *testing.T, hub *rpc.Peer, sid string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	for {
		var out map[string]any
		if err := hub.Call(t.Context(), "session.info", map[string]any{"session_id": sid}, &out); err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("session %s never became routable on node", sid)
		}
		<-ticker.C
	}
}

func TestMultiAccountAgy2RuntimeSessionInfoAndSwarm(t *testing.T) {
	hub, sock, cleanup := startStandaloneNode(t)
	defer cleanup()

	// Separate account directory completely distinct from node's default ANTIGRAVITY_CLI_CONFIG_DIR.
	agy2Dir := filepath.Join(t.TempDir(), "agy-accounts", "agy2", ".gemini", "antigravity-cli")
	writeSwarmFixture(t, agy2Dir, coordUUID, "Agy2 Multi-Account Swarm", true)
	if err := os.MkdirAll(filepath.Join(agy2Dir, "brain", plainUUID), 0o755); err != nil {
		t.Fatal(err)
	}

	coordSID := "agy2-" + coordUUID
	worker1SID := "agy2-" + worker1UUID
	plainSID := "agy2-" + plainUUID

	rt := connectFakeRuntime(t, sock, "agy2", "agy", agy2Dir, []proto.Session{
		{SessionID: coordSID, Agent: "agy", Title: "Coord"},
		{SessionID: worker1SID, Agent: "agy", Title: "Worker A"},
		{SessionID: plainSID, Agent: "agy", Title: "Plain"},
	})
	defer rt.Close()
	waitUntilSessionKnown(t, hub, coordSID)

	// 1. session.info MUST include both backward-compatible swarm_workers and new swarm summary for agy2-<uuid>.
	var info struct {
		SessionID    string              `json:"session_id"`
		SwarmWorkers []proto.SwarmWorker `json:"swarm_workers"`
		Swarm        *proto.SwarmSummary `json:"swarm"`
	}
	if err := hub.Call(t.Context(), "session.info", map[string]any{"session_id": coordSID}, &info); err != nil {
		t.Fatalf("session.info(agy2): %v", err)
	}
	if len(info.SwarmWorkers) != 2 || info.SwarmWorkers[0] != (proto.SwarmWorker{Name: "worker-a", State: "working"}) ||
		info.SwarmWorkers[1] != (proto.SwarmWorker{Name: "worker-b", State: "stopped"}) {
		t.Fatalf("unexpected swarm_workers for agy2: %+v", info.SwarmWorkers)
	}
	if info.Swarm == nil || !info.Swarm.Present || !info.Swarm.Active || info.Swarm.Title != "Agy2 Multi-Account Swarm" ||
		info.Swarm.WorkerCount != 2 || info.Swarm.WorkingCount != 1 || info.Swarm.StoppedCount != 1 {
		t.Fatalf("unexpected swarm summary for agy2: %+v", info.Swarm)
	}

	// 2. Plain non-Swarm agy2 session has neither swarm_workers nor swarm summary.
	var plainInfo struct {
		SwarmWorkers []proto.SwarmWorker `json:"swarm_workers"`
		Swarm        *proto.SwarmSummary `json:"swarm"`
	}
	if err := hub.Call(t.Context(), "session.info", map[string]any{"session_id": plainSID}, &plainInfo); err != nil {
		t.Fatalf("session.info(plain): %v", err)
	}
	if len(plainInfo.SwarmWorkers) != 0 || plainInfo.Swarm != nil {
		t.Fatalf("plain session should have no swarm fields: %+v", plainInfo)
	}

	// 3. session.swarm returns full board with worker1's session_id resolved as agy2-<worker1UUID>.
	var board proto.SwarmBoard
	if err := hub.Call(t.Context(), proto.MethodSessionSwarm, map[string]any{"session_id": coordSID}, &board); err != nil {
		t.Fatalf("session.swarm(agy2): %v", err)
	}
	if !board.Present || !board.Active || board.LatestSeq != 3 || len(board.Messages) != 3 || len(board.Members) != 3 {
		t.Fatalf("unexpected agy2 board: %+v", board)
	}
	if board.Members[0].Name != "coordinator" || board.Members[0].SessionID != "agy2-"+coordUUID {
		t.Fatalf("coordinator member mismatch: %+v", board.Members[0])
	}
	if board.Members[1].Name != "worker-a" || board.Members[1].SessionID != "agy2-"+worker1UUID {
		t.Fatalf("worker-a session_id not resolved: %+v", board.Members[1])
	}
	if board.Members[2].Name != "worker-b" || board.Members[2].SessionID != "" {
		t.Fatalf("worker-b without live row/brain dir should have empty session_id: %+v", board.Members[2])
	}

	// 4. Incremental since_seq=1 returns seq 2..3.
	var inc proto.SwarmBoard
	if err := hub.Call(t.Context(), proto.MethodSessionSwarm, map[string]any{"session_id": coordSID, "since_seq": 1}, &inc); err != nil {
		t.Fatalf("session.swarm(since_seq=1): %v", err)
	}
	if len(inc.Messages) != 2 || inc.Messages[0].Seq != 2 || inc.Messages[1].Seq != 3 {
		t.Fatalf("incremental messages = %+v", inc.Messages)
	}

	// 5. Plain existing session returns present=false with zero error.
	var plainBoard proto.SwarmBoard
	if err := hub.Call(t.Context(), proto.MethodSessionSwarm, map[string]any{"session_id": plainSID}, &plainBoard); err != nil {
		t.Fatalf("session.swarm(plain): %v", err)
	}
	if plainBoard.Present || len(plainBoard.Members) != 0 || len(plainBoard.Messages) != 0 {
		t.Fatalf("plain board = %+v, want present=false", plainBoard)
	}

	// 6. Unknown session returns rpc not_found.
	var missing proto.SwarmBoard
	err := hub.Call(t.Context(), proto.MethodSessionSwarm, map[string]any{"session_id": "does-not-exist"}, &missing)
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != proto.CodeNotFound {
		t.Fatalf("unknown session err = %v, want rpc not_found", err)
	}
}

func TestCustomPrefixAgedOutAndNonAgyRuntime(t *testing.T) {
	hub, sock, cleanup := startStandaloneNode(t)
	defer cleanup()

	workDir := filepath.Join(t.TempDir(), "custom-work-agy")
	writeSwarmFixture(t, workDir, coordUUID, "Work Prefix Swarm", false)
	if err := os.MkdirAll(filepath.Join(workDir, "brain", worker1UUID), 0o755); err != nil {
		t.Fatal(err)
	}

	workSID := "work-" + coordUUID
	rt := connectFakeRuntime(t, sock, "agy-work", "agy", workDir, []proto.Session{
		{SessionID: workSID, Agent: "agy", Title: "Work Coord"},
	})
	waitUntilSessionKnown(t, hub, workSID)

	var board proto.SwarmBoard
	if err := hub.Call(t.Context(), proto.MethodSessionSwarm, map[string]any{"session_id": workSID}, &board); err != nil {
		t.Fatalf("session.swarm(work prefix): %v", err)
	}
	if !board.Present || board.Active || board.Members[1].SessionID != "work-"+worker1UUID {
		t.Fatalf("custom prefix board = %+v", board)
	}

	// Disconnect runtime: node remembered workDir from runtime.hello, so offline/aged-out lookup still works!
	rt.Close()
	deadline := time.Now().Add(2 * time.Second)
	offlineTicker := time.NewTicker(25 * time.Millisecond)
	defer offlineTicker.Stop()
	for {
		var offlineBoard proto.SwarmBoard
		if err := hub.Call(t.Context(), proto.MethodSessionSwarm, map[string]any{"session_id": workSID}, &offlineBoard); err == nil && offlineBoard.Present {
			if offlineBoard.Swarm == nil || offlineBoard.Swarm.Title != "Work Prefix Swarm" {
				t.Fatalf("aged-out board = %+v", offlineBoard)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("aged-out multi-account session.swarm failed after runtime disconnect")
		}
		<-offlineTicker.C
	}

	// Non-agy runtime (codex) returns present=false without errors.
	codexRT := connectFakeRuntime(t, sock, "codex-ext", "codex", "", []proto.Session{
		{SessionID: "codex-123", Agent: "codex", Title: "Codex Session"},
	})
	defer codexRT.Close()
	waitUntilSessionKnown(t, hub, "codex-123")
	var codexBoard proto.SwarmBoard
	if err := hub.Call(t.Context(), proto.MethodSessionSwarm, map[string]any{"session_id": "codex-123"}, &codexBoard); err != nil {
		t.Fatalf("codex session.swarm err: %v", err)
	}
	if codexBoard.Present {
		t.Fatalf("codex session unexpectedly present: %+v", codexBoard)
	}
}

func TestRealReadOnlySampleEndToEndThroughNode(t *testing.T) {
	sampleRoot := strings.TrimSpace(os.Getenv("PERSONA_SWARM_SAMPLE_ROOT"))
	sampleConv := strings.TrimSpace(os.Getenv("PERSONA_SWARM_SAMPLE_CONV"))
	if sampleRoot == "" || sampleConv == "" {
		t.Skip("set PERSONA_SWARM_SAMPLE_ROOT and PERSONA_SWARM_SAMPLE_CONV to run real read-only sample regression")
	}
	swarmDir := filepath.Join(sampleRoot, "brain", sampleConv, ".system_generated", "swarm")
	if st, err := os.Stat(swarmDir); err != nil || !st.IsDir() {
		t.Skipf("real read-only sample not present at %s: %v", swarmDir, err)
	}
	files := []string{"swarm.json", "plan.json", "members.json", "board.jsonl"}
	before := make(map[string]os.FileInfo, len(files))
	for _, name := range files {
		info, err := os.Lstat(filepath.Join(swarmDir, name))
		if err != nil {
			t.Fatal(err)
		}
		before[name] = info
	}
	t.Cleanup(func() {
		for _, name := range files {
			after, err := os.Lstat(filepath.Join(swarmDir, name))
			if err != nil || !after.ModTime().Equal(before[name].ModTime()) || after.Size() != before[name].Size() {
				t.Errorf("read-only sample file %s modified or missing", name)
			}
		}
	})

	hub, sock, cleanup := startStandaloneNode(t)
	defer cleanup()

	sid := "agy2-" + sampleConv
	rt := connectFakeRuntime(t, sock, "agy2", "agy", sampleRoot, []proto.Session{
		{SessionID: sid, Agent: "agy", Title: "Real Sample"},
	})
	defer rt.Close()
	waitUntilSessionKnown(t, hub, sid)

	var info struct {
		SwarmWorkers []proto.SwarmWorker `json:"swarm_workers"`
		Swarm        *proto.SwarmSummary `json:"swarm"`
	}
	if err := hub.Call(t.Context(), "session.info", map[string]any{"session_id": sid}, &info); err != nil {
		t.Fatalf("session.info(real sample): %v", err)
	}
	if len(info.SwarmWorkers) == 0 || info.Swarm == nil || !info.Swarm.Present || info.Swarm.SwarmID != proto.SwarmID(sampleConv) {
		t.Fatalf("real sample session.info = %+v", info)
	}

	var board proto.SwarmBoard
	if err := hub.Call(t.Context(), proto.MethodSessionSwarm, map[string]any{"session_id": sid}, &board); err != nil {
		t.Fatalf("session.swarm(real sample): %v", err)
	}
	if !board.Present || len(board.Members) == 0 || len(board.Messages) == 0 || board.LatestSeq <= 0 {
		t.Fatalf("real sample board = present:%v active:%v members:%d msgs:%d latest:%d",
			board.Present, board.Active, len(board.Members), len(board.Messages), board.LatestSeq)
	}
	if board.Plan == nil || board.Plan.Goal == nil {
		t.Fatalf("real sample plan = %+v", board.Plan)
	}
}
