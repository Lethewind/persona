//go:build !node_shard || node_session

package node

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
)

type wireSessionRoute struct {
	Kind       string    `json:"kind"`
	ID         string    `json:"id"`
	Live       bool      `json:"live"`
	Loaded     bool      `json:"loaded"`
	Joined     bool      `json:"joined"`
	LastActive time.Time `json:"last_active"`
}

func rawSessionFields(t *testing.T, s proto.Session) map[string]json.RawMessage {
	t.Helper()
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(b, &fields); err != nil {
		t.Fatal(err)
	}
	return fields
}

func wireRoutesOf(t *testing.T, s proto.Session) ([]wireSessionRoute, bool) {
	t.Helper()
	fields := rawSessionFields(t, s)
	raw, ok := fields["routes"]
	if !ok {
		return nil, false
	}
	var routes []wireSessionRoute
	if err := json.Unmarshal(raw, &routes); err != nil {
		t.Fatalf("unmarshal routes %s: %v", raw, err)
	}
	return routes, true
}

func TestSessionRoutesCapabilityAnnounced(t *testing.T) {
	n, _ := testNode(t)
	if !slices.Contains(n.capabilities(), "session_routes_v1") {
		t.Fatalf("node capabilities %v missing session_routes_v1", n.capabilities())
	}
}

func TestSessionRoutesRuntimeAndAppServer(t *testing.T) {
	const thread = "0e000000-0000-4000-8000-0000000000b1"
	const singleThread = "0e000000-0000-4000-8000-0000000000b2"
	n, _ := runtimeNode(t)
	home := codexRollouts(t, n, map[string]map[string]any{
		thread:       {"source": "vscode", "session_id": thread},
		singleThread: {"originator": "codex-tui", "cwd": "/w/else"},
	})
	rt := dialRuntime(t, n, paseoHello())

	rtAt := time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC)
	asAt := time.Date(2026, 11, 28, 10, 5, 0, 0, time.UTC)
	_ = rt.peer.Notify("runtime.sessions", map[string]any{"sessions": []map[string]any{
		{
			"session_id": "paseo-only", "agent": "claude", "title": "Single route",
			"cwd": "/w/app", "status": "idle", "updated_at": rtAt,
		},
		{
			"session_id": "paseo-c1", "agent": "codex", "title": "Shared thread",
			"cwd": "/w/app", "status": "working", "codex_thread": thread, "updated_at": rtAt,
		},
	}})
	waitFor(t, "runtime rows listed", func() bool {
		all := listed(t, n)
		_, ok1 := all["paseo-only"]
		_, ok2 := all["paseo-c1"]
		return ok1 && ok2
	})

	// Single-route runtime session carries no routes field.
	if routes, present := wireRoutesOf(t, listed(t, n)["paseo-c1"]); present {
		t.Fatalf("single-route runtime session unexpectedly carried routes: %+v", routes)
	}
	if routes, present := wireRoutesOf(t, listed(t, n)["paseo-only"]); present {
		t.Fatalf("single-route session unexpectedly carried routes: %+v", routes)
	}

	// Add a connected app-server that also has the thread loaded and joined.
	shared := &codexRemote{
		n:     n,
		spec:  proto.CodexServer{ID: "shared-as", Home: home},
		ready: true,
		threads: map[string]remoteThread{
			thread:       {id: thread, status: proto.StatusIdle, joined: true, lastDelta: asAt},
			singleThread: {id: singleThread, status: proto.StatusIdle, joined: false, lastDelta: asAt},
		},
	}
	n.codices.mu.Lock()
	n.codices.remotes["shared-as"] = shared
	n.codices.mu.Unlock()

	all := listed(t, n)
	routes, present := wireRoutesOf(t, all["paseo-c1"])
	if !present {
		t.Fatalf("multi-route runtime+app-server session missing routes field")
	}
	want := []wireSessionRoute{
		{Kind: "app_server", ID: "shared-as", Live: true, Loaded: true, Joined: true, LastActive: asAt},
		{Kind: "runtime", ID: "paseo/paseo-c1", Live: true, LastActive: rtAt},
	}
	if !slices.Equal(routes, want) {
		t.Fatalf("routes = %+v, want %+v", routes, want)
	}

	// Single-route runtime session and single-route app-server thread still omit routes.
	if routes, present := wireRoutesOf(t, all["paseo-only"]); present {
		t.Fatalf("single-route runtime session carried routes: %+v", routes)
	}
	singleID := n.codexPublicID(home, singleThread)
	if routes, present := wireRoutesOf(t, all[singleID]); present {
		t.Fatalf("single-route app-server session carried routes: %+v", routes)
	}

	// Removing the app-server drops routes back to omitted.
	n.codices.mu.Lock()
	delete(n.codices.remotes, "shared-as")
	n.codices.mu.Unlock()
	if routes, present := wireRoutesOf(t, listed(t, n)["paseo-c1"]); present {
		t.Fatalf("after removing second route, session still carried routes: %+v", routes)
	}
}

func TestSessionRoutesMultipleAppServersSameHomeOnly(t *testing.T) {
	const thread = "0e000000-0000-4000-8000-0000000000b3"
	n, _ := runtimeNode(t)
	home1 := codexRollouts(t, n, map[string]map[string]any{
		thread: {"originator": "codex_cli_rs", "cwd": "/w/app"},
	})
	home2 := canonicalCodexHome(t.TempDir(), n.home)

	t1 := time.Date(2026, 11, 28, 11, 0, 0, 0, time.UTC)
	t2 := time.Date(2026, 11, 28, 11, 2, 0, 0, time.UTC)
	n.codices.mu.Lock()
	n.codices.remotes["as-1"] = &codexRemote{
		n: n, spec: proto.CodexServer{ID: "as-1", Home: home1}, ready: true,
		threads: map[string]remoteThread{thread: {id: thread, status: proto.StatusWorking, joined: true, lastDelta: t1}},
	}
	n.codices.remotes["as-2"] = &codexRemote{
		n: n, spec: proto.CodexServer{ID: "as-2", Home: home1}, ready: true,
		threads: map[string]remoteThread{thread: {id: thread, status: proto.StatusIdle, joined: false, created: t2}},
	}
	// Another Codex home holding the same raw thread UUID must not leak into home1's row.
	n.codices.remotes["as-other-home"] = &codexRemote{
		n: n, spec: proto.CodexServer{ID: "as-other-home", Home: home2}, ready: true,
		threads: map[string]remoteThread{thread: {id: thread, status: proto.StatusIdle, joined: true, lastDelta: t2}},
	}
	n.codices.mu.Unlock()

	pubID := n.codexPublicID(home1, thread)
	// Doctor reports multi-app-server sessions even before sessions.list populates n.codices.threads.
	if docList := n.doctorSessionRoutesList(); len(docList) != 1 || docList[0].SessionID != pubID || len(docList[0].Routes) != 2 {
		t.Fatalf("doctorSessionRoutesList before list = %+v, want 1 entry for %s with 2 routes", docList, pubID)
	}
	all := listed(t, n)
	routes, present := wireRoutesOf(t, all[pubID])
	if !present {
		t.Fatalf("multi-app-server thread %s missing routes", pubID)
	}
	want := []wireSessionRoute{
		{Kind: "app_server", ID: "as-1", Live: true, Loaded: true, Joined: true, LastActive: t1},
		{Kind: "app_server", ID: "as-2", Live: true, Loaded: true, Joined: false, LastActive: t2},
	}
	if !slices.Equal(routes, want) {
		t.Fatalf("routes = %+v, want %+v", routes, want)
	}
}

func TestSessionRoutesMultipleTerminalHosts(t *testing.T) {
	n, _, _, _ := setNode(t)
	if err := n.refreshHosts(context.Background()); err != nil {
		t.Fatal(err)
	}
	all := listed(t, n)
	routes, present := wireRoutesOf(t, all[sidShared])
	if !present {
		t.Fatalf("session live in two terminal hosts missing routes")
	}
	if len(routes) != 2 || routes[0].Kind != "terminal" || routes[1].Kind != "terminal" || !routes[0].Live || !routes[1].Live {
		t.Fatalf("routes = %+v, want two live terminal routes", routes)
	}
	ids := []string{routes[0].ID, routes[1].ID}
	if !slices.Contains(ids, "herdr:"+herdrPane) || !slices.Contains(ids, orcaPane) {
		t.Fatalf("terminal route ids = %v, want %q and %q", ids, "herdr:"+herdrPane, orcaPane)
	}
	if r, ok := wireRoutesOf(t, all[sidOnly]); ok {
		t.Fatalf("single-host session unexpectedly carried routes: %+v", r)
	}
}

func TestSessionRoutesMultipleRuntimesSameSession(t *testing.T) {
	n, _ := runtimeNode(t)
	rtA := dialRuntime(t, n, map[string]any{"runtime": "pi-term", "name": "Pi Term", "agent": "pi", "version": "1.0"})
	rtB := dialRuntime(t, n, map[string]any{"runtime": "pi-web", "name": "Pi Web", "agent": "pi", "version": "1.0"})
	tA := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	tB := time.Date(2026, 11, 28, 11, 0, 0, 0, time.UTC)

	_ = rtA.peer.Notify("runtime.sessions", map[string]any{"sessions": []map[string]any{
		{"session_id": "pi-shared", "agent": "pi", "title": "Shared", "cwd": "/w/app", "status": "working", "updated_at": tA},
	}})
	_ = rtB.peer.Notify("runtime.sessions", map[string]any{"sessions": []map[string]any{
		{"session_id": "pi-shared", "agent": "pi", "title": "Shared", "cwd": "/w/app", "status": "offline", "updated_at": tB},
	}})
	waitFor(t, "both runtimes registered", func() bool {
		n.runtimes.mu.Lock()
		nconns := len(n.runtimes.conns)
		listedCount := 0
		for _, h := range n.runtimes.conns {
			h.mu.Lock()
			if len(h.sessions) > 0 {
				listedCount++
			}
			h.mu.Unlock()
		}
		n.runtimes.mu.Unlock()
		return nconns == 2 && listedCount == 2
	})
	routes, present := wireRoutesOf(t, listed(t, n)["pi-shared"])
	if !present {
		t.Fatalf("multi-runtime session missing routes field")
	}
	want := []wireSessionRoute{
		{Kind: "runtime", ID: "pi-term/pi-shared", Live: true, LastActive: tA},
		{Kind: "runtime", ID: "pi-web/pi-shared", Live: false, LastActive: tB},
	}
	if !slices.Equal(routes, want) {
		t.Fatalf("routes = %+v, want %+v", routes, want)
	}
}

func TestDoctorListsMultiRouteSessions(t *testing.T) {
	const thread = "0e000000-0000-4000-8000-0000000000b4"
	n, _ := runtimeNode(t)
	home := codexRollouts(t, n, map[string]map[string]any{
		thread: {"source": "vscode", "session_id": thread},
	})
	rt := dialRuntime(t, n, paseoHello())
	_ = rt.peer.Notify("runtime.sessions", map[string]any{"sessions": []map[string]any{
		{"session_id": "paseo-c1", "agent": "codex", "title": "Shared", "cwd": "/w/app", "status": "working", "codex_thread": thread},
	}})
	waitFor(t, "runtime session listed", func() bool { _, ok := listed(t, n)["paseo-c1"]; return ok })

	if n.doctorOptions().SessionRoutes == nil {
		t.Fatal("n.doctorOptions() did not wire SessionRoutes")
	}
	fastOpts := DoctorOptions{
		Dir:             n.dir,
		Bin:             n.bin,
		NodeSock:        filepath.Join(n.dir, "n.sock"),
		RuntimeSock:     filepath.Join(n.dir, "r.sock"),
		ClaudeConfigDir: filepath.Join(n.home, ".claude"),
		ClaudeProbe:     func(context.Context) (string, bool) { return "2.1.5", false },
		SessionRoutes:   n.sessionRoutesCheckIn,
	}
	n.doctorAt = func() DoctorOptions { return fastOpts }

	// With only one route, node.doctor does not emit session-routes.
	out, err := n.handle(context.Background(), "node.doctor", json.RawMessage(`{"preflight":false,"locale":"en"}`))
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(out)
	var rep DoctorReport
	if err := json.Unmarshal(b, &rep); err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(rep.Checks, func(c DoctorCheck) bool { return c.Name == "session-routes" }) {
		t.Fatalf("single-route node emitted session-routes check: %+v", rep.Checks)
	}

	// Adding a second route (app-server) causes Doctor to list the session and its routes.
	n.codices.mu.Lock()
	n.codices.remotes["shared-as"] = &codexRemote{
		n: n, spec: proto.CodexServer{ID: "shared-as", Home: home}, ready: true,
		threads: map[string]remoteThread{thread: {id: thread, status: proto.StatusIdle, joined: true}},
	}
	n.codices.mu.Unlock()

	for _, tc := range []struct {
		locale string
		substr string
	}{
		{"en", "Sessions with multiple routes: 1"},
		{"zh-Hans", "多路由会话：1"},
		{"ja", "複数ルートのセッション: 1"},
	} {
		out, err = n.handle(context.Background(), "node.doctor", json.RawMessage(`{"preflight":false,"locale":"`+tc.locale+`"}`))
		if err != nil {
			t.Fatal(err)
		}
		b, _ = json.Marshal(out)
		var locRep DoctorReport
		if err := json.Unmarshal(b, &locRep); err != nil {
			t.Fatal(err)
		}
		c := doctorCheckNamed(t, locRep, "session-routes")
		if c.Status != DoctorOK || c.State != "" {
			t.Errorf("locale %s: status=%q state=%q, want ok and empty state", tc.locale, c.Status, c.State)
		}
		if !strings.Contains(c.Detail, tc.substr) {
			t.Errorf("locale %s: detail=%q, want substring %q", tc.locale, c.Detail, tc.substr)
		}
		if len(c.Items) != 1 || !strings.Contains(c.Items[0], "paseo-c1") ||
			!strings.Contains(c.Items[0], "app_server:shared-as") || !strings.Contains(c.Items[0], "runtime:paseo/paseo-c1") {
			t.Errorf("locale %s: items=%v", tc.locale, c.Items)
		}
	}

	// CLI `personad node doctor` queries the resident node over node.sock ("session_routes").
	sockDir, err := os.MkdirTemp("", "sr") // short: macOS unix socket paths are limited to ~104 bytes
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(sockDir) })
	sockPath := filepath.Join(sockDir, "n.sock")
	if _, err := sessionRoutesFromNode(sockPath)(context.Background()); err == nil {
		t.Fatal("missing node.sock unexpectedly succeeded")
	}
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go n.serveSock(context.Background(), c)
		}
	}()
	got, err := sessionRoutesFromNode(sockPath)(context.Background())
	if err != nil {
		t.Fatalf("sessionRoutesFromNode: %v", err)
	}
	if len(got) != 1 || got[0].SessionID != "paseo-c1" || len(got[0].Routes) != 2 {
		t.Fatalf("socket session_routes = %+v", got)
	}
}

// A runtime row a terminal pane also reaches keeps both routes when its runtime is the only one and names no Codex
// thread, the case whose runtime rows the index leaves out (#18617); a row only its runtime reaches has none.
func TestSessionRoutesLoneRuntimeAndTerminal(t *testing.T) {
	n := runtimeListNode(t, 3)
	at := listT0.Add(time.Hour)
	idx := n.collectSessionRoutes(map[string]host.Agent{
		listID(1): {PaneID: "herdr:w1:p1", AgentStatus: proto.StatusWorking, LastTextAt: at},
		listID(2): {PaneID: "herdr:w1:p2", AgentStatus: proto.StatusOffline},
	})
	want := []proto.SessionRoute{
		{Kind: proto.SessionRouteRuntime, ID: proto.SessionRouteID(listID(1)), Live: true, LastActive: listT0.Add(time.Minute)},
		{Kind: proto.SessionRouteTerminal, ID: terminalRouteID("herdr:w1:p1"), Live: true, LastActive: at},
	}
	if got := idx.routesFor(listID(1), ""); !slices.Equal(got, want) {
		t.Errorf("routes = %+v, want %+v", got, want)
	}
	for _, id := range []string{listID(0), listID(2)} {
		if got := idx.routesFor(id, ""); got != nil {
			t.Errorf("%s: routes = %+v, want none", id, got)
		}
	}
}
