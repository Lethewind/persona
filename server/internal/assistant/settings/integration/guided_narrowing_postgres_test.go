package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/autonomy"
	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/assistant/dbpools/pooltest"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/assistant/sharedelegation"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/taskworkspace"
	"github.com/nwverse/persona/server/internal/workspacenaming"
)

type guidedPgStore struct {
	*repositorystore.Store
	mu            sync.Mutex
	compareErr    error
	onSettingRead func(key string)
	compareHook   func(key string, rev int64)
	onPlanRead    func(id string)
	afterClaim    func(changed bool, err error) // a started plan task's launch claim (standing revision checked)
}

func (s *guidedPgStore) TaskPlan(ctx context.Context, id string) (*db.TaskPlanRow, error) {
	s.mu.Lock()
	hook := s.onPlanRead
	s.mu.Unlock()
	if hook != nil {
		hook(id)
	}
	return s.Store.TaskPlan(ctx, id)
}

func (s *guidedPgStore) EditStartedPlanTaskWithSettingRevision(ctx context.Context, id string, index int, key string, rev int64, edit func(json.RawMessage) (json.RawMessage, error)) (*db.TaskPlanRow, bool, error) {
	row, changed, err := s.Store.EditStartedPlanTaskWithSettingRevision(ctx, id, index, key, rev, edit)
	s.mu.Lock()
	hook := s.afterClaim
	s.mu.Unlock()
	if hook != nil {
		hook(changed, err)
	}
	return row, changed, err
}

func (s *guidedPgStore) Setting(ctx context.Context, key string, out any) (bool, error) {
	s.mu.Lock()
	hook := s.onSettingRead
	s.mu.Unlock()
	if hook != nil {
		hook(key)
	}
	return s.Store.Setting(ctx, key, out)
}

func (s *guidedPgStore) CompareSetting(ctx context.Context, key string, rev int64, v any) (bool, error) {
	s.mu.Lock()
	err := s.compareErr
	hook := s.compareHook
	s.mu.Unlock()
	if hook != nil {
		hook(key, rev)
	}
	if err != nil {
		return false, err
	}
	return s.Store.CompareSetting(ctx, key, rev, v)
}

type guidedStartCall struct {
	Machine string
	Cwd     string
	Prompt  string
	Session string
}

type guidedPgHub struct {
	*fleetTestHub
	mu               sync.Mutex
	gitStatus        func(machine, cwd string) (proto.RepositoryIdentity, error)
	itemsFn          func(machine, session string) ([]proto.Item, error)
	itemsRawFn       func(machine, session string) (json.RawMessage, error)
	worktreeCreateFn func(machine string, params json.RawMessage) (proto.WorktreeCreateResult, error)
	worktreeRemoveFn func(machine string, params json.RawMessage) error
	worktreeStatusFn func(machine, cwd string) (proto.WorktreeStatus, error)
	workspaceResFn   func(machine, path string) (proto.Workspace, error)
	onSessionStart   func(machine string, params json.RawMessage) (json.RawMessage, error, bool)
	startPrompt      []string
	startCalls       []guidedStartCall
	startedCh        chan struct{}
	nextStartSeq     int
	broadcasts       []json.RawMessage
}

func newGuidedPgHub() *guidedPgHub {
	base := newFleetTestHub(false,
		assistant.Device{ID: "server", Name: "server", Home: "/home/example", Online: true, Reachable: true, ClaudeVersion: "2.1.0"},
		assistant.Device{ID: "box", Name: "box", Home: "/home/example", Online: true, Reachable: true, ClaudeVersion: "2.1.0"},
		assistant.Device{ID: "box2", Name: "box2", Home: "/home/example", Online: true, Reachable: true, ClaudeVersion: "2.1.0"},
	)
	base.launchers["box2"] = base.launchers["box"]
	base.sessions["server"] = []proto.Session{
		{SessionID: "main-1", MachineID: "server", Assistant: true, Status: proto.StatusIdle, PermissionMode: "bypassPermissions"},
		{SessionID: "chat-1", MachineID: "server", Assistant: true, Status: proto.StatusIdle, PermissionMode: "bypassPermissions"},
	}
	base.sessions["box"] = nil
	base.sessions["box2"] = nil
	return &guidedPgHub{
		fleetTestHub: base,
		startedCh:    make(chan struct{}, 16),
		itemsFn: func(string, string) ([]proto.Item, error) {
			return []proto.Item{{Role: "user", Kind: proto.KindText, Text: "Handle this task"}}, nil
		},
	}
}

func (h *guidedPgHub) DeviceCall(ctx context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
	switch call.Method {
	case "git.status":
		var p struct {
			Cwd string `json:"cwd"`
		}
		_ = json.Unmarshal(call.Params, &p)
		h.mu.Lock()
		fn := h.gitStatus
		h.mu.Unlock()
		if fn == nil {
			return nil, errors.New("git.status unavailable")
		}
		id, err := fn(call.Device, p.Cwd)
		if err != nil {
			return nil, err
		}
		return json.Marshal(id)
	case "session.items":
		var p struct {
			SessionID string `json:"session_id"`
		}
		_ = json.Unmarshal(call.Params, &p)
		h.mu.Lock()
		rawFn := h.itemsRawFn
		fn := h.itemsFn
		h.mu.Unlock()
		if rawFn != nil {
			return rawFn(call.Device, p.SessionID)
		}
		if fn == nil {
			return nil, errors.New("session.items unavailable")
		}
		items, err := fn(call.Device, p.SessionID)
		if err != nil {
			return nil, err
		}
		return json.Marshal(map[string]any{"items": items})
	case "fs.stat":
		var p struct {
			Paths []string `json:"paths"`
		}
		_ = json.Unmarshal(call.Params, &p)
		stats := make([]map[string]string, 0, len(p.Paths))
		for _, dir := range p.Paths {
			stats = append(stats, map[string]string{"path": dir, "kind": "dir"})
		}
		return json.Marshal(map[string]any{"stats": stats})
	case "worktree.prepare":
		return json.Marshal(map[string]any{"path": "/code/app/.worktrees"})
	case "worktree.create":
		h.mu.Lock()
		fn := h.worktreeCreateFn
		h.mu.Unlock()
		if fn != nil {
			res, err := fn(call.Device, call.Params)
			if err != nil {
				return nil, err
			}
			return json.Marshal(res)
		}
		return h.fleetTestHub.DeviceCall(ctx, call)
	case "worktree.status":
		var p struct {
			Cwd string `json:"cwd"`
		}
		_ = json.Unmarshal(call.Params, &p)
		h.mu.Lock()
		fn := h.worktreeStatusFn
		h.mu.Unlock()
		if fn != nil {
			res, err := fn(call.Device, p.Cwd)
			if err != nil {
				return nil, err
			}
			return json.Marshal(res)
		}
		return h.fleetTestHub.DeviceCall(ctx, call)
	case "workspace.resolve":
		var p struct {
			Path string `json:"path"`
		}
		_ = json.Unmarshal(call.Params, &p)
		h.mu.Lock()
		fn := h.workspaceResFn
		h.mu.Unlock()
		if fn != nil {
			res, err := fn(call.Device, p.Path)
			if err != nil {
				return nil, err
			}
			return json.Marshal(res)
		}
		return h.fleetTestHub.DeviceCall(ctx, call)
	case "workspace.naming.resolve":
		var src workspacenaming.Source
		if err := json.Unmarshal(call.Params, &src); err != nil {
			return nil, err
		}
		return json.Marshal(workspacenaming.Resolve(src, workspacenaming.NodeContext{Home: "/home/example"}))
	case "task.workspace.capabilities":
		return json.Marshal(map[string]any{"capability": taskworkspace.Capability, "start": true})
	case "worktree.remove":
		h.mu.Lock()
		fn := h.worktreeRemoveFn
		h.mu.Unlock()
		if fn != nil {
			if err := fn(call.Device, call.Params); err != nil {
				return nil, err
			}
			return json.RawMessage(`{}`), nil
		}
		return json.RawMessage(`{}`), nil
	case "session.start":
		h.mu.Lock()
		hook := h.onSessionStart
		h.mu.Unlock()
		if hook != nil {
			if raw, err, handled := hook(call.Device, call.Params); handled {
				return raw, err
			}
		}
		var p struct {
			Cwd    string `json:"cwd"`
			Prompt string `json:"prompt"`
		}
		_ = json.Unmarshal(call.Params, &p)
		h.mu.Lock()
		h.nextStartSeq++
		sid := fmt.Sprintf("agent_started_%d", h.nextStartSeq)
		h.startPrompt = append(h.startPrompt, p.Prompt)
		h.startCalls = append(h.startCalls, guidedStartCall{Machine: call.Device, Cwd: p.Cwd, Prompt: p.Prompt, Session: sid})
		h.mu.Unlock()
		h.fleetTestHub.mu.Lock()
		h.fleetTestHub.started = append(h.fleetTestHub.started, call.Device+":"+p.Cwd)
		h.fleetTestHub.sessions[call.Device] = append(h.fleetTestHub.sessions[call.Device], proto.Session{
			SessionID: sid, MachineID: call.Device, Cwd: p.Cwd, Status: proto.StatusWorking, PermissionMode: "bypassPermissions",
		})
		h.fleetTestHub.mu.Unlock()
		select {
		case h.startedCh <- struct{}{}:
		default:
		}
		return json.Marshal(map[string]any{"session": proto.Session{
			SessionID: sid, MachineID: call.Device, Cwd: p.Cwd, Status: proto.StatusWorking, PermissionMode: "bypassPermissions",
		}})
	default:
		return h.fleetTestHub.DeviceCall(ctx, call)
	}
}

func (h *guidedPgHub) starts() []guidedStartCall {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]guidedStartCall, len(h.startCalls))
	copy(out, h.startCalls)
	return out
}

func (h *guidedPgHub) prompts() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]string, len(h.startPrompt))
	copy(out, h.startPrompt)
	return out
}

func openGuidedPgStore(t *testing.T) (*guidedPgStore, *db.DB) {
	t.Helper()
	if os.Getenv(dbtest.Env) == "" {
		t.Skip("requires " + dbtest.Env)
	}
	database, _, _ := pooltest.OpenObserved(t, pooltest.Migrated(t, db.ManagerSet, true))
	st := &guidedPgStore{Store: repositorystore.New(database)}
	if err := st.PutSetting(t.Context(), "assistant", map[string]any{
		"main":       "main-1",
		"machine_id": "server",
		"timezone":   "UTC",
	}); err != nil {
		t.Fatal(err)
	}
	seedGuidedOwner(t, st, "chat-1")
	return st, database
}

type guidedPgDevices struct {
	*fleetTestDevices
	pgHub *guidedPgHub
}

func (d *guidedPgDevices) CallNode(ctx context.Context, id, method string, params json.RawMessage) (json.RawMessage, error) {
	return d.pgHub.DeviceCall(ctx, assistant.DeviceCall{Device: id, Method: method, Params: params})
}

func newGuidedPgService(t *testing.T, st *guidedPgStore, hub *guidedPgHub) *assistant.Service {
	t.Helper()
	var ended atomic.Bool
	t.Cleanup(func() { ended.Store(true) })
	s := assistant.New(assistant.Options{
		Hub:     hub,
		Store:   func() assistant.Store { return st },
		Devices: &guidedPgDevices{fleetTestDevices: &fleetTestDevices{hub: hub.fleetTestHub}, pgHub: hub},
		Trust:   &fleetTestTrust{},
		Modules: []modapi.Module{},
		Logf: func(format string, args ...any) {
			if !ended.Load() {
				t.Logf(format, args...)
			}
		},
	})
	return s
}

func seedStandingRow(t *testing.T, st *guidedPgStore, rev int64, grants ...assistant.StandingAuthorization) {
	t.Helper()
	if err := st.PutSetting(t.Context(), "assistant.standing_authorizations", assistant.StandingAuthorizations{
		Revision:       rev,
		Authorizations: grants,
	}); err != nil {
		t.Fatal(err)
	}
}

func deleteStandingHTTP(t *testing.T, s *assistant.Service, id string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodDelete, "/api/v1/assistant/standing-authorizations/"+id, nil)
	w := httptest.NewRecorder()
	s.ServeHTTP(w, req)
	return w
}

func callTaskPlan(t *testing.T, s *assistant.Service, session string, task map[string]any) (proto.ToolResult, string) {
	t.Helper()
	if _, ok := task["role"]; !ok {
		task["role"] = "worker"
	}
	if _, ok := task["done_when"]; !ok {
		task["done_when"] = []string{"checks pass"}
	}
	raw, err := json.Marshal(map[string]any{"tasks": []map[string]any{task}})
	if err != nil {
		t.Fatal(err)
	}
	res := s.Tool(t.Context(), assistant.ToolCall{
		Name:      "task_plan",
		MachineID: "server",
		SessionID: session,
		Arguments: raw,
	})
	return res, toolText(res)
}

func waitForStarts(t *testing.T, hub *guidedPgHub, want int) {
	t.Helper()
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	for len(hub.prompts()) < want {
		select {
		case <-hub.startedCh:
		case <-timer.C:
			t.Fatalf("timed out waiting for %d start(s), got %d", want, len(hub.prompts()))
		}
	}
}

// Item 1: Revoking the last standing authorization (directory or message-only) must not block unrelated directories or machines.
func TestGuidedRevokingLastStandingAuthDoesNotBlockUnrelatedDirsPostgres(t *testing.T) {
	st, _ := openGuidedPgStore(t)
	hub := newGuidedPgHub()
	hub.gitStatus = func(machine, cwd string) (proto.RepositoryIdentity, error) {
		if machine != "box" {
			return proto.RepositoryIdentity{}, errors.New("offline")
		}
		switch cwd {
		case "/code/app":
			return proto.RepositoryIdentity{Version: 1, IsRepo: true, Cwd: "/code/app", Root: "/code/app", CommonDir: "/code/app/.git"}, nil
		case "/code/other":
			return proto.RepositoryIdentity{Version: 1, IsRepo: true, Cwd: "/code/other", Root: "/code/other", CommonDir: "/code/other/.git"}, nil
		}
		return proto.RepositoryIdentity{}, errors.New("unknown path")
	}
	grant := assistant.StandingAuthorization{
		ID: "sa_last", MachineID: "box", Directory: "/code/app",
		Actions: []string{"merge"}, Conditions: []string{}, Quote: "Merge after green CI", Source: "Main", Reversible: true,
	}
	seedStandingRow(t, st, 1, grant)
	s := newGuidedPgService(t, st, hub)

	if w := deleteStandingHTTP(t, s, grant.ID); w.Code != http.StatusOK {
		t.Fatalf("DELETE last grant = %d %s", w.Code, w.Body)
	}
	// Recreate Service on the same Postgres DB to prove persistence across restart.
	s2 := newGuidedPgService(t, st, hub)

	// Revoked scope waits.
	if _, text := callTaskPlan(t, s2, "chat-1", map[string]any{
		"title": "Touch revoked repo", "prompt": "Fix bug", "machine": "box", "cwd": "/code/app",
	}); !strings.Contains(text, "needs the user's Start") {
		t.Fatalf("revoked scope auto-started: %s", text)
	}
	// Disjoint directory on the same machine still auto-starts even though registry is empty with Revision > 0.
	if res, text := callTaskPlan(t, s2, "chat-1", map[string]any{
		"title": "Touch other repo", "prompt": "Fix bug", "machine": "box", "cwd": "/code/other",
	}); res.IsError || !strings.Contains(text, cardpolicy.FleetAutonomyPlanReason) {
		t.Fatalf("disjoint dir on same machine blocked after revoking last grant: err=%v text=%s", res.IsError, text)
	}
	// Unrelated machine still auto-starts even when git.status is unavailable there.
	if res, text := callTaskPlan(t, s2, "chat-1", map[string]any{
		"title": "Touch other machine", "prompt": "Fix bug", "machine": "box2", "cwd": "/code/anywhere",
	}); res.IsError || !strings.Contains(text, cardpolicy.FleetAutonomyPlanReason) {
		t.Fatalf("unrelated machine blocked after revoking last grant: err=%v text=%s", res.IsError, text)
	}

	// Revoking a message-only last grant must also leave all directories auto-startable.
	stMsg, _ := openGuidedPgStore(t)
	hubMsg := newGuidedPgHub()
	msgGrant := assistant.StandingAuthorization{
		ID: "sa_msg", Actions: []string{"send"}, Conditions: []string{}, Quote: "Send status", Source: "Main", Reversible: true,
		Messages: &assistant.MessageAuthorization{Channel: "lark", Target: "oc_123"},
	}
	seedStandingRow(t, stMsg, 1, msgGrant)
	sMsg := newGuidedPgService(t, stMsg, hubMsg)
	if w := deleteStandingHTTP(t, sMsg, msgGrant.ID); w.Code != http.StatusOK {
		t.Fatalf("DELETE message grant = %d %s", w.Code, w.Body)
	}
	if res, text := callTaskPlan(t, sMsg, "chat-1", map[string]any{
		"title": "Work after msg revoke", "prompt": "Run tests", "machine": "box2", "cwd": "/code/anywhere",
	}); res.IsError || !strings.Contains(text, cardpolicy.FleetAutonomyPlanReason) {
		t.Fatalf("message-only revocation blocked directory dispatch: err=%v text=%s", res.IsError, text)
	}
}

// Item 2: An active matching standing authorization (no user_requested, no tasks.trust, non-supervisor)
// must still allow ordinary reversible audited auto-start and inject the active grant into the prompt.
func TestGuidedActiveStandingAuthStillAllowsAuditedAutoStartPostgres(t *testing.T) {
	st, database := openGuidedPgStore(t)
	hub := newGuidedPgHub()
	hub.gitStatus = func(machine, cwd string) (proto.RepositoryIdentity, error) {
		return proto.RepositoryIdentity{Version: 1, PathResolved: true, IsRepo: true, Cwd: cwd, Root: "/code/app", CommonDir: "/code/app/.git"}, nil
	}
	grant := assistant.StandingAuthorization{
		ID: "sa_active", MachineID: "box", Directory: "/code/app",
		Actions: []string{"merge"}, Conditions: []string{"CI green"}, Quote: "Merge after CI", Source: "Main", Reversible: true,
	}
	seedStandingRow(t, st, 1, grant)
	s := newGuidedPgService(t, st, hub)

	res, text := callTaskPlan(t, s, "chat-1", map[string]any{
		"title": "Fix bug with active grant", "prompt": "Fix the bug", "machine": "box", "cwd": "/code/app",
	})
	if res.IsError || !strings.Contains(text, cardpolicy.FleetAutonomyPlanReason) {
		t.Fatalf("active grant blocked ordinary audited auto-start: err=%v text=%s", res.IsError, text)
	}
	waitForStarts(t, hub, 1)
	if !strings.Contains(hub.prompts()[0], grant.ID) {
		t.Fatalf("dispatched prompt omitted active standing authorization %s:\n%s", grant.ID, hub.prompts()[0])
	}
	plans, err := database.TaskPlans(t.Context(), "chat-1")
	if err != nil || len(plans) != 1 {
		t.Fatalf("TaskPlans: err=%v plans=%+v", err, plans)
	}
	var auditRaw json.RawMessage
	if ok, err := st.Store.Setting(t.Context(), autonomy.AuditStorageKey, &auditRaw); err != nil || !ok || !strings.Contains(string(auditRaw), plans[0].ID) {
		t.Fatalf("expected persisted autonomy audit entry naming plan %s, ok=%v err=%v raw=%s", plans[0].ID, ok, err, string(auditRaw))
	}
}

// Item 3: Revoked targets block ALL release paths (user_requested, production main supervisor) while
// non-revoked targets keep supervisor release; terminal cleanup intent waits on Start across all paths.
func TestGuidedRevokedTargetAndTerminalIntentBlockAllReleasePathsPostgres(t *testing.T) {
	st, _ := openGuidedPgStore(t)
	hub := newGuidedPgHub()
	hub.gitStatus = func(machine, cwd string) (proto.RepositoryIdentity, error) {
		switch cwd {
		case "/code/app":
			return proto.RepositoryIdentity{Version: 1, IsRepo: true, Cwd: "/code/app", Root: "/code/app", CommonDir: "/code/app/.git"}, nil
		case "/code/other":
			return proto.RepositoryIdentity{Version: 1, IsRepo: true, Cwd: "/code/other", Root: "/code/other", CommonDir: "/code/other/.git"}, nil
		}
		return proto.RepositoryIdentity{}, errors.New("unknown")
	}
	grant := assistant.StandingAuthorization{
		ID: "sa_rev", MachineID: "box", Directory: "/code/app",
		Actions: []string{"merge"}, Conditions: []string{}, Quote: "Merge", Source: "Main", Reversible: true,
	}
	seedStandingRow(t, st, 1, grant)
	s := newGuidedPgService(t, st, hub)
	if w := deleteStandingHTTP(t, s, grant.ID); w.Code != http.StatusOK {
		t.Fatalf("DELETE = %d %s", w.Code, w.Body)
	}

	// Revoked target with user_requested=true from side chat must wait.
	if _, text := callTaskPlan(t, s, "chat-1", map[string]any{
		"title": "Requested on revoked", "prompt": "Fix", "machine": "box", "cwd": "/code/app", "user_requested": true,
	}); !strings.Contains(text, "needs the user's Start") {
		t.Fatalf("user_requested bypassed revoked scope: %s", text)
	}
	// Revoked target from production main supervisor (mainPlansWait == false) must wait.
	if _, text := callTaskPlan(t, s, "main-1", map[string]any{
		"title": "Supervisor on revoked", "prompt": "Fix", "machine": "box", "cwd": "/code/app",
	}); !strings.Contains(text, "needs the user's Start") {
		t.Fatalf("main supervisor bypassed revoked scope: %s", text)
	}
	// Terminal cleanup intent from production main supervisor on non-revoked target must wait (never silently dropped).
	if _, text := callTaskPlan(t, s, "main-1", map[string]any{
		"title": "Main terminal cleanup", "prompt": "Fix", "machine": "box", "cwd": "/code/other", "close_tab_on_accept": true,
	}); !strings.Contains(text, "needs the user's Start") {
		t.Fatalf("main supervisor silently dropped close_tab_on_accept: %s", text)
	}
	// Terminal cleanup intent with user_requested=true from side chat must wait.
	if _, text := callTaskPlan(t, s, "chat-1", map[string]any{
		"title": "Requested terminal cleanup", "prompt": "Fix", "machine": "box", "cwd": "/code/other", "user_requested": true, "close_tab_on_accept": true,
	}); !strings.Contains(text, "needs the user's Start") {
		t.Fatalf("user_requested silently dropped close_tab_on_accept: %s", text)
	}
	// Non-revoked target without terminal cleanup from production main supervisor still auto-starts.
	if res, text := callTaskPlan(t, s, "main-1", map[string]any{
		"title": "Supervisor on clean repo", "prompt": "Fix", "machine": "box", "cwd": "/code/other",
	}); res.IsError || !strings.Contains(text, "without asking") {
		t.Fatalf("main supervisor lost auto-start on non-revoked repo: err=%v text=%s", res.IsError, text)
	}
}

// Item 4: Revocation commits registry + revoked_scopes atomically in one versioned CAS write,
// propagates write errors (DELETE never returns 200 on failure), and reads one consistent snapshot.
func TestGuidedStandingRevocationAtomicWriteAndConsistentReadPostgres(t *testing.T) {
	st, _ := openGuidedPgStore(t)
	hub := newGuidedPgHub()
	hub.gitStatus = func(machine, cwd string) (proto.RepositoryIdentity, error) {
		return proto.RepositoryIdentity{Version: 1, IsRepo: true, Cwd: cwd, Root: cwd, CommonDir: cwd + "/.git"}, nil
	}
	g1 := assistant.StandingAuthorization{
		ID: "sa_app", MachineID: "box", Directory: "/code/app",
		Actions: []string{"merge"}, Conditions: []string{}, Quote: "Merge app", Source: "Main", Reversible: true,
	}
	g2 := assistant.StandingAuthorization{
		ID: "sa_other", MachineID: "box", Directory: "/code/other",
		Actions: []string{"merge"}, Conditions: []string{}, Quote: "Merge other", Source: "Main", Reversible: true,
	}
	seedStandingRow(t, st, 1, g1, g2)
	s := newGuidedPgService(t, st, hub)

	// Fault the atomic CAS write: DELETE must fail (503, never 200) and leave Postgres untouched.
	st.mu.Lock()
	st.compareErr = errors.New("simulated db write error")
	st.mu.Unlock()
	if w := deleteStandingHTTP(t, s, g1.ID); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("DELETE with failed write returned %d %s, want 503", w.Code, w.Body)
	}
	var saved assistant.StandingAuthorizations
	if _, err := st.Store.Setting(t.Context(), "assistant.standing_authorizations", &saved); err != nil {
		t.Fatal(err)
	}
	if saved.Revision != 1 || len(saved.Authorizations) != 2 || len(saved.RevokedScopes) != 0 {
		t.Fatalf("failed DELETE mutated registry: %+v", saved)
	}

	// Clear fault: DELETE commits both removal and revoked scope in revision 2.
	st.mu.Lock()
	st.compareErr = nil
	st.mu.Unlock()
	if w := deleteStandingHTTP(t, s, g1.ID); w.Code != http.StatusOK {
		t.Fatalf("DELETE after recovery = %d %s", w.Code, w.Body)
	}
	saved = assistant.StandingAuthorizations{}
	if _, err := st.Store.Setting(t.Context(), "assistant.standing_authorizations", &saved); err != nil {
		t.Fatal(err)
	}
	if saved.Revision != 2 || len(saved.Authorizations) != 1 || len(saved.RevokedScopes) != 1 {
		t.Fatalf("atomic DELETE did not commit both registry and revoked scope: %+v", saved)
	}

	// Deterministic race (Item B): DELETE A completes synchronously INSIDE the final identity
	// lookup of A (after the second standing registry read). Conditional DB admission must serialize
	// with the revocation so A never starts and remains an open waiting card.
	st2, db2 := openGuidedPgStore(t)
	hub2 := newGuidedPgHub()
	seedStandingRow(t, st2, 1, g1, g2)
	s2 := newGuidedPgService(t, st2, hub2)
	hub2.gitStatus = func(machine, cwd string) (proto.RepositoryIdentity, error) {
		return proto.RepositoryIdentity{Version: 1, IsRepo: true, Cwd: cwd, Root: cwd, CommonDir: cwd + "/.git"}, nil
	}
	// First DELETE B (rev 2) so machine "box" has a recorded revocation and A must run identity lookup.
	if w := deleteStandingHTTP(t, s2, g2.ID); w.Code != http.StatusOK {
		t.Fatalf("DELETE B = %d %s", w.Code, w.Body)
	}
	var regReads atomic.Int32
	var deletedA atomic.Bool
	st2.mu.Lock()
	st2.onSettingRead = func(key string) {
		if key == "assistant.standing_authorizations" {
			regReads.Add(1)
		}
	}
	st2.mu.Unlock()
	hub2.gitStatus = func(machine, cwd string) (proto.RepositoryIdentity, error) {
		if cwd == "/code/app" && regReads.Load() >= 2 && deletedA.CompareAndSwap(false, true) {
			plans, err := db2.TaskPlans(context.Background(), "chat-1")
			if err != nil || len(plans) != 1 || plans[0].State != "open" {
				t.Errorf("expected single open plan before concurrent DELETE A, err=%v plans=%+v", err, plans)
			}
			if w := deleteStandingHTTP(t, s2, g1.ID); w.Code != http.StatusOK {
				t.Errorf("concurrent DELETE A = %d %s", w.Code, w.Body)
			}
		}
		return proto.RepositoryIdentity{Version: 1, IsRepo: true, Cwd: cwd, Root: cwd, CommonDir: cwd + "/.git"}, nil
	}
	res, text := callTaskPlan(t, s2, "chat-1", map[string]any{
		"title": "Race DELETE during final lookup", "prompt": "Fix", "machine": "box", "cwd": "/code/app",
	})
	if !deletedA.Load() {
		t.Fatalf("race hook did not trigger DELETE A during final identity lookup (reads=%d)", regReads.Load())
	}
	if res.IsError || !strings.Contains(text, "needs the user's Start") {
		t.Fatalf("expected waiting Start card after concurrent DELETE A, got err=%v text=%s", res.IsError, text)
	}
	if len(hub2.starts()) != 0 {
		t.Fatalf("agent started despite DELETE A completing during final identity lookup: %+v", hub2.starts())
	}
	plans, err := db2.TaskPlans(t.Context(), "chat-1")
	if err != nil || len(plans) != 1 || plans[0].State != "open" {
		t.Fatalf("expected plan to remain open in Postgres after DELETE race, err=%v plans=%+v", err, plans)
	}
	saved2 := assistant.StandingAuthorizations{}
	if _, err := st2.Store.Setting(t.Context(), "assistant.standing_authorizations", &saved2); err != nil {
		t.Fatal(err)
	}
	if saved2.Revision != 3 || len(saved2.Authorizations) != 0 || len(saved2.RevokedScopes) != 2 {
		t.Fatalf("expected rev 3 with 0 active and 2 revoked scopes, got %+v", saved2)
	}
}

// Item 5: Three-state revocation matching (Match / NoMatch / Unknown) across linked worktrees,
// git.status failures, and multi-repo containers.
func TestGuidedRevocationThreeStateAndAllRepoPathsPostgres(t *testing.T) {
	st, _ := openGuidedPgStore(t)
	hub := newGuidedPgHub()
	var failStatus bool
	hub.gitStatus = func(machine, cwd string) (proto.RepositoryIdentity, error) {
		if failStatus {
			return proto.RepositoryIdentity{}, errors.New("old node or git.status failed")
		}
		switch {
		case cwd == "/code/app" || strings.HasSuffix(cwd, "/app"):
			return proto.RepositoryIdentity{Version: 1, IsRepo: true, Cwd: cwd, Root: cwd, CommonDir: "/real/app/.git"}, nil
		case cwd == "/wt/app/server":
			return proto.RepositoryIdentity{Version: 1, IsRepo: true, Cwd: "/wt/app/server", Root: "/wt/app", CommonDir: "/real/app/.git"}, nil
		case cwd == "/code/other" || strings.HasSuffix(cwd, "/other"):
			return proto.RepositoryIdentity{Version: 1, IsRepo: true, Cwd: cwd, Root: cwd, CommonDir: "/real/other/.git"}, nil
		default:
			return proto.RepositoryIdentity{Version: 1, PathResolved: true, IsRepo: false, NonRepoVerified: true, Cwd: cwd}, nil
		}
	}
	grant := assistant.StandingAuthorization{
		ID: "sa_app", MachineID: "box", Directory: "/code/app",
		Actions: []string{"merge"}, Conditions: []string{}, Quote: "Merge app", Source: "Main", Reversible: true,
	}
	seedStandingRow(t, st, 1, grant)
	s := newGuidedPgService(t, st, hub)
	if w := deleteStandingHTTP(t, s, grant.ID); w.Code != http.StatusOK {
		t.Fatalf("DELETE = %d %s", w.Code, w.Body)
	}

	// 1. Linked worktree of revoked repo -> ScopeMatch -> waits.
	if _, text := callTaskPlan(t, s, "chat-1", map[string]any{
		"title": "Worktree of revoked repo", "prompt": "Fix", "machine": "box", "cwd": "/wt/app/server",
	}); !strings.Contains(text, "needs the user's Start") {
		t.Fatalf("linked worktree bypassed revocation: %s", text)
	}
	// 2. git.status failure on machine WITH revocation -> ScopeUnknown -> waits.
	failStatus = true
	if _, text := callTaskPlan(t, s, "chat-1", map[string]any{
		"title": "Uncertain path on revoked machine", "prompt": "Fix", "machine": "box", "cwd": "/code/other",
	}); !strings.Contains(text, "needs the user's Start") {
		t.Fatalf("git.status failure on machine with revocation auto-started: %s", text)
	}
	// 3. Same git.status failure on machine WITHOUT revocations (box2) -> ScopeNoMatch -> auto-starts.
	if res, text := callTaskPlan(t, s, "chat-1", map[string]any{
		"title": "Clean machine without git.status", "prompt": "Fix", "machine": "box2", "cwd": "/code/other",
	}); res.IsError || !strings.Contains(text, cardpolicy.FleetAutonomyPlanReason) {
		t.Fatalf("machine without revocations blocked on git.status failure: err=%v text=%s", res.IsError, text)
	}
	// 4. Multi-repo container workspace whose container root is unrelated but includes revoked repo -> waits.
	failStatus = false
	otherRepoID, err := repository.Parse("https://github.com/example/other", "")
	if err != nil {
		t.Fatal(err)
	}
	appRepoID, err := repository.Parse("https://github.com/example/app", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.PutSetting(t.Context(), "assistant.repositories", map[string]any{
		"revision": 1,
		"repositories": []assistant.RepositoryBinding{
			{Identity: otherRepoID, ID: "repo_other", VerifiedAt: time.Now().UTC()},
			{Identity: appRepoID, ID: "repo_app", VerifiedAt: time.Now().UTC()},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if _, text := callTaskPlan(t, s, "chat-1", map[string]any{
		"title":   "Multi-repo container with revoked repo",
		"prompt":  "Check both repos",
		"machine": "box",
		"workspace": map[string]any{
			"container": map[string]any{"selected_repo_ids": []string{"repo_other", "repo_app"}, "host": "herdr"},
		},
	}); !strings.Contains(text, "needs the user's Start") {
		t.Fatalf("multi-repo container bypassed revoked repo check: %s", text)
	}
}

// Item 6: Three-state turn provenance (error / empty / truncated -> TurnUnknown -> writable plan waits;
// patrol -> TurnScheduled -> waits; ordinary interactive owner prompt -> TurnInteractive -> auto-starts).
func TestGuidedTurnProvenanceThreeStatePostgres(t *testing.T) {
	patrolText := prompts.MessageSourceText("Run scheduled dependency check", &proto.MessageSource{Kind: proto.SourcePatrol})
	truncatedCap := make([]proto.Item, sharedelegation.HandoffTurnMost)
	truncatedCap[0] = proto.Item{Role: "user", Kind: proto.KindText, Text: "Huge turn"}
	for i := 1; i < len(truncatedCap); i++ {
		truncatedCap[i] = proto.Item{Role: "assistant", Kind: proto.KindText, Text: fmt.Sprintf("step %d", i)}
	}

	cases := []struct {
		name          string
		itemsFn       func(string, string) ([]proto.Item, error)
		userRequested bool
		wantAutoStart bool
	}{
		{
			name:          "read_error_waits",
			itemsFn:       func(string, string) ([]proto.Item, error) { return nil, errors.New("node offline") },
			userRequested: true,
			wantAutoStart: false,
		},
		{
			name:          "empty_turn_waits",
			itemsFn:       func(string, string) ([]proto.Item, error) { return []proto.Item{}, nil },
			userRequested: true,
			wantAutoStart: false,
		},
		{
			name: "truncated_missing_user_prompt_waits",
			itemsFn: func(string, string) ([]proto.Item, error) {
				return []proto.Item{
					{Role: "assistant", Kind: proto.KindText, Text: "continuing work"},
					{Role: "user", Kind: proto.KindToolResult, Text: "ok"},
				}, nil
			},
			userRequested: true,
			wantAutoStart: false,
		},
		{
			name: "truncated_page_cap_waits",
			itemsFn: func(string, string) ([]proto.Item, error) {
				return truncatedCap, nil
			},
			userRequested: true,
			wantAutoStart: false,
		},
		{
			name: "forgotten_patrol_turn_waits",
			itemsFn: func(string, string) ([]proto.Item, error) {
				return []proto.Item{{Role: "user", Kind: proto.KindText, Text: patrolText}}, nil
			},
			userRequested: true,
			wantAutoStart: false,
		},
		{
			name: "ordinary_owner_turn_after_patrol_auto_starts",
			itemsFn: func(string, string) ([]proto.Item, error) {
				return []proto.Item{
					{Role: "user", Kind: proto.KindText, Text: patrolText},
					{Role: "assistant", Kind: proto.KindText, Text: "Patrol finished."},
					{Role: "user", Kind: proto.KindText, Text: "Please run the unit tests now"},
				}, nil
			},
			userRequested: false,
			wantAutoStart: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			st, _ := openGuidedPgStore(t)
			hub := newGuidedPgHub()
			hub.itemsFn = tc.itemsFn
			s := newGuidedPgService(t, st, hub)

			res, text := callTaskPlan(t, s, "chat-1", map[string]any{
				"title":          "Check turn provenance",
				"prompt":         "Run tests",
				"machine":        "box",
				"cwd":            "/code/other",
				"user_requested": tc.userRequested,
			})
			if res.IsError {
				t.Fatalf("unexpected tool error: %s", text)
			}
			if tc.wantAutoStart {
				if !strings.Contains(text, cardpolicy.FleetAutonomyPlanReason) {
					t.Fatalf("expected audited auto-start, got: %s", text)
				}
			} else {
				if !strings.Contains(text, "needs the user's Start") {
					t.Fatalf("expected waiting Start card, got: %s", text)
				}
			}
		})
	}
}

func runToolWithCardAllow(t *testing.T, s *assistant.Service, hub *fleetTestHub, call assistant.ToolCall) (proto.ToolResult, proto.Interaction, bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	done := make(chan proto.ToolResult, 1)
	go func() {
		done <- s.Tool(ctx, call)
	}()
	select {
	case res := <-done:
		return res, proto.Interaction{}, false
	case card := <-hub.cards:
		yes := true
		raw, _ := json.Marshal(proto.Resolution{Allow: &yes})
		_, _ = s.Action(ctx, assistant.Action{Op: "answer", InteractionID: card.ID, Answer: raw})
		select {
		case res := <-done:
			return res, card, true
		case <-ctx.Done():
			t.Fatalf("tool %s did not return after approving card %s", call.Name, card.ID)
			return proto.ToolResult{}, card, true
		}
	case <-ctx.Done():
		t.Fatalf("tool %s timed out waiting for result or card", call.Name)
		return proto.ToolResult{}, proto.Interaction{}, false
	}
}

// Item A: All automatic start entry points share the same gate:
// (1) leader spawning a worker in a revoked directory is refused;
// (2) deferred machine placement rejects a revoked candidate machine/path;
// (3) terminal_authorized:true alone holds on the owner Start card;
// (4) unverified user_requested is stripped even on read-only tasks.
func TestGuidedAllAutoStartEntriesEnforceRevocationAndTerminalGatePostgres(t *testing.T) {
	t.Run("leader_worker_revoked_target_refused", func(t *testing.T) {
		st, _ := openGuidedPgStore(t)
		hub := newGuidedPgHub()
		hub.gitStatus = func(machine, cwd string) (proto.RepositoryIdentity, error) {
			return proto.RepositoryIdentity{Version: 1, IsRepo: true, Cwd: cwd, Root: cwd, CommonDir: cwd + "/.git"}, nil
		}
		s := newGuidedPgService(t, st, hub)

		res, text := callTaskPlan(t, s, "main-1", map[string]any{
			"title": "Lead refactor", "prompt": "Coordinate workers", "machine": "box", "cwd": "/code/app", "role": "leader",
		})
		if res.IsError || !strings.Contains(text, "without asking") {
			t.Fatalf("expected leader auto-start, err=%v text=%s", res.IsError, text)
		}
		waitForStarts(t, hub, 1)
		leaderSession := hub.starts()[0].Session

		callLeaderMCP := func(args any) proto.ToolResult {
			rawArgs, _ := json.Marshal(args)
			reqRaw, _ := json.Marshal(map[string]any{
				"session_id": leaderSession, "name": "task_plan", "args": json.RawMessage(rawArgs), "assistant": false,
			})
			out, handled, err := s.NodeRequest(t.Context(), "box", "mcp.call", reqRaw)
			if err != nil || !handled {
				t.Fatalf("leader mcp.call: handled=%v err=%v", handled, err)
			}
			b, _ := json.Marshal(out)
			var r proto.ToolResult
			if err := json.Unmarshal(b, &r); err != nil {
				t.Fatalf("unmarshal mcp.call result: %v (%s)", err, string(b))
			}
			return r
		}

		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			reqRaw, _ := json.Marshal(map[string]any{"session_id": leaderSession, "assistant": false})
			if out, handled, err := s.NodeRequest(t.Context(), "box", "mcp.tools", reqRaw); err == nil && handled {
				b, _ := json.Marshal(out)
				if strings.Contains(string(b), `"task_plan"`) {
					break
				}
			}
		}

		gRev := assistant.StandingAuthorization{
			ID: "sa_second", MachineID: "box", Directory: "/code/second",
			Actions: []string{"merge"}, Conditions: []string{}, Quote: "Merge second", Source: "Main", Reversible: true,
		}
		seedStandingRow(t, st, 1, gRev)
		if w := deleteStandingHTTP(t, s, gRev.ID); w.Code != http.StatusOK {
			t.Fatalf("DELETE sa_second = %d %s", w.Code, w.Body)
		}

		wRes := callLeaderMCP(map[string]any{"tasks": []map[string]any{{
			"title": "Worker in revoked repo", "prompt": "Edit second", "role": "worker",
			"machine": "box", "cwd": "/code/second", "done_when": []string{"done"},
		}}})
		if !wRes.IsError {
			t.Fatalf("leader spawned worker in revoked /code/second: %s", toolText(wRes))
		}
		if len(hub.starts()) != 1 {
			t.Fatalf("expected only leader start (1), got %d starts: %+v", len(hub.starts()), hub.starts())
		}

		cRes := callLeaderMCP(map[string]any{"tasks": []map[string]any{{
			"title": "Worker in clean repo", "prompt": "Edit other", "role": "worker",
			"machine": "box", "cwd": "/code/other", "done_when": []string{"done"},
		}}})
		if cRes.IsError {
			t.Fatalf("leader worker in clean /code/other failed: %s", toolText(cRes))
		}
		waitForStarts(t, hub, 2)
	})

	t.Run("deferred_placement_rejects_revoked_candidate", func(t *testing.T) {
		st, database := openGuidedPgStore(t)
		hub := newGuidedPgHub()
		hub.gitStatus = func(machine, cwd string) (proto.RepositoryIdentity, error) {
			return proto.RepositoryIdentity{Version: 1, IsRepo: true, Cwd: cwd, Root: cwd, CommonDir: cwd + "/.git"}, nil
		}
		hub.worktreeStatusFn = func(machine, cwd string) (proto.WorktreeStatus, error) {
			return proto.WorktreeStatus{Path: cwd, Branch: "main"}, nil
		}
		hub.workspaceResFn = func(machine, p string) (proto.Workspace, error) {
			return proto.Workspace{ID: p, Cwd: p, Available: true}, nil
		}
		gRev := assistant.StandingAuthorization{
			ID: "sa_repo", MachineID: "box", Directory: "/home/example/repo",
			Actions: []string{"merge"}, Conditions: []string{}, Quote: "Merge repo", Source: "Main", Reversible: true,
		}
		seedStandingRow(t, st, 1, gRev)
		s := newGuidedPgService(t, st, hub)
		if w := deleteStandingHTTP(t, s, gRev.ID); w.Code != http.StatusOK {
			t.Fatalf("DELETE sa_repo = %d %s", w.Code, w.Body)
		}

		pollReq := httptest.NewRequest(http.MethodGet, "/api/v1/assistant/placement/pending", nil)
		pollReq.Header.Set("X-Persona-Role", "extension")
		pollReq.Header.Set(assistant.ExtensionHeader, "sched-ext")
		pollW := httptest.NewRecorder()
		s.ServeHTTP(pollW, pollReq)
		if pollW.Code != http.StatusOK {
			t.Fatalf("GET placement/pending = %d %s", pollW.Code, pollW.Body)
		}

		res, text := callTaskPlan(t, s, "main-1", map[string]any{
			"title": "Deferred repo edit", "prompt": "Implement feature", "cwd": "~/repo",
			"why": "Any available worker",
		})
		if res.IsError || !strings.Contains(text, "without asking") {
			t.Fatalf("expected deferred placement queue, err=%v text=%s", res.IsError, text)
		}
		plans, err := database.TaskPlans(t.Context(), "main-1")
		if err != nil || len(plans) != 1 {
			t.Fatalf("TaskPlans: err=%v plans=%+v", err, plans)
		}
		var tasks []struct {
			TodoID string `json:"todo_id"`
			Queue  *struct {
				Placement *struct {
					Version int `json:"version"`
				} `json:"placement"`
			} `json:"queue"`
		}
		if err := json.Unmarshal(plans[0].Tasks, &tasks); err != nil || len(tasks) != 1 || tasks[0].TodoID == "" {
			t.Fatalf("unmarshal queued task: err=%v raw=%s", err, string(plans[0].Tasks))
		}
		todoID := tasks[0].TodoID
		ver := 1
		if tasks[0].Queue != nil && tasks[0].Queue.Placement != nil && tasks[0].Queue.Placement.Version > 0 {
			ver = tasks[0].Queue.Placement.Version
		}
		// Wait briefly for any immediate hub-fallback attempt to settle its version before assigning.
		readLiveVersion := func() int {
			if ps, err := database.TaskPlans(t.Context(), "main-1"); err == nil && len(ps) == 1 {
				var ts []struct {
					Queue *struct {
						Placement *struct {
							Version int `json:"version"`
						} `json:"placement"`
					} `json:"queue"`
				}
				if json.Unmarshal(ps[0].Tasks, &ts) == nil && len(ts) == 1 && ts[0].Queue != nil && ts[0].Queue.Placement != nil && ts[0].Queue.Placement.Version > 0 {
					return ts[0].Queue.Placement.Version
				}
			}
			return ver
		}
		assignOnce := func(machine, reason string) *httptest.ResponseRecorder {
			v := readLiveVersion()
			for range 5 {
				req := httptest.NewRequest(http.MethodPost, "/api/v1/assistant/placement/"+todoID+"/assign",
					strings.NewReader(fmt.Sprintf(`{"machine":%q,"reason":%q,"version":%d}`, machine, reason, v)))
				req.Header.Set("X-Persona-Role", "full")
				w := httptest.NewRecorder()
				s.ServeHTTP(w, req)
				if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "placement_version_mismatch") {
					return w
				}
				var conflict struct {
					CurrentVersion int `json:"current_version"`
				}
				if json.Unmarshal(w.Body.Bytes(), &conflict) == nil && conflict.CurrentVersion > 0 {
					v = conflict.CurrentVersion
				} else {
					v++
				}
			}
			t.Fatalf("could not match live placement version for %s", machine)
			return nil
		}

		assignW := assignOnce("box", "lowest load")
		if assignW.Code != http.StatusUnprocessableEntity || !strings.Contains(assignW.Body.String(), "standing_revoked") {
			t.Fatalf("expected 422 standing_revoked on box, got %d %s", assignW.Code, assignW.Body)
		}
		if len(hub.starts()) != 0 {
			t.Fatalf("expected 0 starts after rejected placement on box, got %+v", hub.starts())
		}

		assign2W := assignOnce("box2", "clean fallback")
		if assign2W.Code != http.StatusOK {
			t.Fatalf("placement assign to clean box2 failed: %d %s", assign2W.Code, assign2W.Body)
		}
		waitForStarts(t, hub, 1)
		if hub.starts()[0].Machine != "box2" {
			t.Fatalf("started on %s, want box2", hub.starts()[0].Machine)
		}
	})

	t.Run("terminal_authorized_alone_holds_on_card", func(t *testing.T) {
		st, database := openGuidedPgStore(t)
		hub := newGuidedPgHub()
		s := newGuidedPgService(t, st, hub)

		res, text := callTaskPlan(t, s, "main-1", map[string]any{
			"title": "Terminal authorized spoof", "prompt": "Fix", "machine": "box", "cwd": "/code/other",
			"terminal_authorized": true,
		})
		if res.IsError || !strings.Contains(text, "needs the user's Start") {
			t.Fatalf("terminal_authorized:true bypassed Start card: err=%v text=%s", res.IsError, text)
		}
		if len(hub.starts()) != 0 {
			t.Fatalf("expected 0 starts, got %+v", hub.starts())
		}
		plans, err := database.TaskPlans(t.Context(), "main-1")
		if err != nil || len(plans) != 1 || plans[0].State != "open" {
			t.Fatalf("expected open plan, err=%v plans=%+v", err, plans)
		}
		var tasks []struct {
			TerminalAuthorized bool `json:"terminal_authorized"`
		}
		if err := json.Unmarshal(plans[0].Tasks, &tasks); err != nil || len(tasks) != 1 || tasks[0].TerminalAuthorized {
			t.Fatalf("saved plan retained terminal_authorized=true: err=%v raw=%s", err, string(plans[0].Tasks))
		}
	})

	t.Run("unverified_user_requested_stripped_on_readonly_task", func(t *testing.T) {
		st, database := openGuidedPgStore(t)
		hub := newGuidedPgHub()
		patrolText := prompts.MessageSourceText("Run patrol", &proto.MessageSource{Kind: proto.SourcePatrol})
		cappedPatrol := make([]proto.Item, sharedelegation.HandoffTurnMost)
		cappedPatrol[0] = proto.Item{Role: "user", Kind: proto.KindText, Text: patrolText}
		for i := 1; i < len(cappedPatrol); i++ {
			cappedPatrol[i] = proto.Item{Role: "assistant", Kind: proto.KindText, Text: fmt.Sprintf("step %d", i)}
		}
		hub.itemsFn = func(string, string) ([]proto.Item, error) { return cappedPatrol, nil }
		s := newGuidedPgService(t, st, hub)

		res, text := callTaskPlan(t, s, "chat-1", map[string]any{
			"title": "Inspect logs", "prompt": "Read logs", "machine": "box", "cwd": "/code/other",
			"readonly": true, "permission": "plan", "goal": "Inspect logs", "user_requested": true,
		})
		if res.IsError {
			t.Fatalf("readonly task_plan failed: %s", text)
		}
		plans, err := database.TaskPlans(t.Context(), "chat-1")
		if err != nil || len(plans) != 1 {
			t.Fatalf("TaskPlans: err=%v plans=%+v", err, plans)
		}
		var tasks []struct {
			UserRequested bool `json:"user_requested"`
		}
		if err := json.Unmarshal(plans[0].Tasks, &tasks); err != nil || len(tasks) != 1 {
			t.Fatalf("unmarshal tasks: err=%v raw=%s", err, string(plans[0].Tasks))
		}
		if tasks[0].UserRequested {
			t.Fatalf("capped patrol retained user_requested=true on saved read-only task: %s", string(plans[0].Tasks))
		}
	})
}

// Item C: Actual launch targets (e.g. engine-returned worktree path for workspace:new) must be
// rechecked against standing revocations before any automatic node start; a revoked actual path
// releases the unused worktree and produces a durable open Start card, while a clean twin launches once.
func TestGuidedActualLaunchWorktreePathRecheckedPostgres(t *testing.T) {
	st, database := openGuidedPgStore(t)
	hub := newGuidedPgHub()
	hub.gitStatus = func(machine, cwd string) (proto.RepositoryIdentity, error) {
		if cwd == "/engine/actual-checkout" || cwd == "/engine/clean-checkout" {
			return proto.RepositoryIdentity{Version: 1, PathResolved: true, IsRepo: false, NonRepoVerified: true, Cwd: cwd}, nil
		}
		return proto.RepositoryIdentity{Version: 1, PathResolved: true, IsRepo: true, Cwd: cwd, Root: cwd, CommonDir: cwd + "/.git"}, nil
	}
	hub.worktreeStatusFn = func(machine, cwd string) (proto.WorktreeStatus, error) {
		return proto.WorktreeStatus{Path: cwd, Branch: "main"}, nil
	}
	hub.workspaceResFn = func(machine, p string) (proto.Workspace, error) {
		return proto.Workspace{ID: p, Cwd: p, Available: true}, nil
	}
	wtCreated := make(chan string, 4)
	wtRemoved := make(chan string, 4)
	nextPath := "/engine/actual-checkout"
	hub.worktreeCreateFn = func(machine string, params json.RawMessage) (proto.WorktreeCreateResult, error) {
		p := nextPath
		wtCreated <- p
		return proto.WorktreeCreateResult{Path: p, Branch: "feat/test"}, nil
	}
	hub.worktreeRemoveFn = func(machine string, params json.RawMessage) error {
		var p struct{ Path string }
		_ = json.Unmarshal(params, &p)
		wtRemoved <- p.Path
		return nil
	}

	gRev := assistant.StandingAuthorization{
		ID: "sa_engine", MachineID: "box", Directory: "/engine/actual-checkout",
		Actions: []string{"merge"}, Conditions: []string{}, Quote: "Merge engine checkout", Source: "Main", Reversible: true,
	}
	seedStandingRow(t, st, 1, gRev)
	s := newGuidedPgService(t, st, hub)
	if w := deleteStandingHTTP(t, s, gRev.ID); w.Code != http.StatusOK {
		t.Fatalf("DELETE sa_engine = %d %s", w.Code, w.Body)
	}

	res, text := callTaskPlan(t, s, "chat-1", map[string]any{
		"title": "New worktree into revoked dir", "prompt": "Edit code", "machine": "box", "cwd": "/code/app",
		"workspace": map[string]any{"new": map[string]any{"branch": "feat/test"}},
	})
	if res.IsError {
		t.Fatalf("unexpected task_plan error: %s", text)
	}
	select {
	case got := <-wtCreated:
		if got != "/engine/actual-checkout" {
			t.Fatalf("created worktree = %q, want /engine/actual-checkout", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for worktree.create on revoked actual path")
	}
	select {
	case got := <-wtRemoved:
		if got != "/engine/actual-checkout" {
			t.Fatalf("removed worktree = %q, want /engine/actual-checkout", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for unused worktree.remove on late hold")
	}
	var holdPlan *db.TaskPlanRow
	tick := time.NewTicker(15 * time.Millisecond)
	defer tick.Stop()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		plans, err := database.TaskPlans(t.Context(), "chat-1")
		if err == nil {
			for i := range plans {
				if plans[i].State == "open" {
					cp := plans[i]
					holdPlan = &cp
					break
				}
			}
		}
		if holdPlan != nil {
			break
		}
		<-tick.C
	}
	if len(hub.starts()) != 0 {
		t.Fatalf("engine-returned revoked worktree path launched agent: %+v", hub.starts())
	}
	if holdPlan == nil {
		t.Fatal("expected durable open hold plan after late revocation discovery")
	}

	// Clean positive twin: non-revoked engine checkout launches once.
	nextPath = "/engine/clean-checkout"
	resClean, textClean := callTaskPlan(t, s, "chat-1", map[string]any{
		"title": "New worktree into clean dir", "prompt": "Edit clean code", "machine": "box", "cwd": "/code/app",
		"workspace": map[string]any{"new": map[string]any{"branch": "feat/clean"}},
	})
	if resClean.IsError {
		t.Fatalf("clean worktree task_plan error: %s", textClean)
	}
	waitForStarts(t, hub, 1)
	if got := hub.starts()[0].Cwd; got != "/engine/clean-checkout" {
		t.Fatalf("clean twin started on %q, want /engine/clean-checkout", got)
	}
}

// Item D: Unknown + writable holds BEFORE orchestrates (main) and tasks.trust;
// SourceScheduledTask (heartbeat), SourceAutoContinue, and partial/fallback pages never pass as interactive.
func TestGuidedTurnProvenanceGateAndSourcesPostgres(t *testing.T) {
	t.Run("unknown_writable_blocks_main_supervisor", func(t *testing.T) {
		st, _ := openGuidedPgStore(t)
		hub := newGuidedPgHub()
		hub.itemsFn = func(string, string) ([]proto.Item, error) { return nil, errors.New("node unreachable") }
		s := newGuidedPgService(t, st, hub)

		res, text := callTaskPlan(t, s, "main-1", map[string]any{
			"title": "Main unknown turn", "prompt": "Edit", "machine": "box", "cwd": "/code/other", "user_requested": true,
		})
		if res.IsError || !strings.Contains(text, "needs the user's Start") {
			t.Fatalf("main supervisor auto-started on unknown writable turn: err=%v text=%s", res.IsError, text)
		}
		if len(hub.starts()) != 0 {
			t.Fatalf("expected 0 starts, got %+v", hub.starts())
		}
	})

	t.Run("unknown_writable_blocks_tasks_trust", func(t *testing.T) {
		st, _ := openGuidedPgStore(t)
		if err := st.PutSetting(t.Context(), "tasks.trust", []string{"box|/code/other|edit"}); err != nil {
			t.Fatal(err)
		}
		hub := newGuidedPgHub()
		hub.itemsFn = func(string, string) ([]proto.Item, error) { return nil, errors.New("node unreachable") }
		s := newGuidedPgService(t, st, hub)

		res, text := callTaskPlan(t, s, "chat-1", map[string]any{
			"title": "Trusted dir unknown turn", "prompt": "Edit", "machine": "box", "cwd": "/code/other", "user_requested": true,
		})
		if res.IsError || !strings.Contains(text, "needs the user's Start") {
			t.Fatalf("tasks.trust auto-started on unknown writable turn: err=%v text=%s", res.IsError, text)
		}
		if len(hub.starts()) != 0 {
			t.Fatalf("expected 0 starts, got %+v", hub.starts())
		}
	})

	for _, kind := range []string{proto.SourceScheduledTask, proto.SourceAutoContinue} {
		t.Run("non_owner_source_"+kind+"_waits_and_strips_request", func(t *testing.T) {
			st, database := openGuidedPgStore(t)
			hub := newGuidedPgHub()
			hub.itemsFn = func(string, string) ([]proto.Item, error) {
				return []proto.Item{{
					Role: "user", Kind: proto.KindText, Text: "Heartbeat check",
					Source: &proto.MessageSource{Kind: kind, Title: "Heartbeat"},
				}}, nil
			}
			s := newGuidedPgService(t, st, hub)

			res, text := callTaskPlan(t, s, "chat-1", map[string]any{
				"title": "Heartbeat task", "prompt": "Edit", "machine": "box", "cwd": "/code/other", "user_requested": true,
			})
			if res.IsError || !strings.Contains(text, "needs the user's Start") {
				t.Fatalf("source %q bypassed Start card: err=%v text=%s", kind, res.IsError, text)
			}
			plans, err := database.TaskPlans(t.Context(), "chat-1")
			if err != nil || len(plans) != 1 {
				t.Fatalf("TaskPlans: err=%v plans=%+v", err, plans)
			}
			var tasks []struct {
				UserRequested bool `json:"user_requested"`
			}
			if err := json.Unmarshal(plans[0].Tasks, &tasks); err != nil || len(tasks) != 1 || tasks[0].UserRequested {
				t.Fatalf("source %q retained user_requested=true: err=%v raw=%s", kind, err, string(plans[0].Tasks))
			}
		})
	}

	t.Run("partial_fallback_page_waits", func(t *testing.T) {
		st, _ := openGuidedPgStore(t)
		hub := newGuidedPgHub()
		hub.itemsRawFn = func(string, string) (json.RawMessage, error) {
			return json.Marshal(map[string]any{
				"items":    []proto.Item{{Role: "user", Kind: proto.KindText, Text: "Older owner message"}},
				"partial":  true,
				"fallback": true,
			})
		}
		s := newGuidedPgService(t, st, hub)

		res, text := callTaskPlan(t, s, "chat-1", map[string]any{
			"title": "Partial fallback turn", "prompt": "Edit", "machine": "box", "cwd": "/code/other", "user_requested": true,
		})
		if res.IsError || !strings.Contains(text, "needs the user's Start") {
			t.Fatalf("partial/fallback page passed as interactive: err=%v text=%s", res.IsError, text)
		}
		if len(hub.starts()) != 0 {
			t.Fatalf("expected 0 starts, got %+v", hub.starts())
		}
	})
}

// Item E: A 2,000-item capped patrol (and capped ordinary turn) must NOT save Tier 1 settings cardlessly;
// ordinary interactive turns still save cardlessly.
func TestGuidedCappedPatrolSettingsWaitsPostgres(t *testing.T) {
	patrolText := prompts.MessageSourceText("Run patrol", &proto.MessageSource{Kind: proto.SourcePatrol})
	makeCapped := func(first proto.Item) []proto.Item {
		items := make([]proto.Item, sharedelegation.HandoffTurnMost)
		items[0] = first
		for i := 1; i < len(items); i++ {
			items[i] = proto.Item{Role: "assistant", Kind: proto.KindText, Text: fmt.Sprintf("step %d", i)}
		}
		return items
	}
	cases := []struct {
		name     string
		items    []proto.Item
		wantCard bool
	}{
		{
			name:     "ordinary_interactive_saves_cardlessly",
			items:    []proto.Item{{Role: "user", Kind: proto.KindText, Text: "Remember my note"}},
			wantCard: false,
		},
		{
			name:     "short_patrol_offers_card",
			items:    []proto.Item{{Role: "user", Kind: proto.KindText, Text: patrolText}},
			wantCard: true,
		},
		{
			name:     "capped_2000_patrol_offers_card",
			items:    makeCapped(proto.Item{Role: "user", Kind: proto.KindText, Text: patrolText}),
			wantCard: true,
		},
		{
			name:     "capped_2000_ordinary_unknown_offers_card",
			items:    makeCapped(proto.Item{Role: "user", Kind: proto.KindText, Text: "Huge turn"}),
			wantCard: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			st, _ := openGuidedPgStore(t)
			hub := newGuidedPgHub()
			hub.itemsFn = func(string, string) ([]proto.Item, error) { return tc.items, nil }
			s := newGuidedPgService(t, st, hub)

			args, _ := json.Marshal(map[string]any{
				"action": "set",
				"key":    "assistant.notes",
				"value":  "updated-" + tc.name,
			})
			res, _, sawCard := runToolWithCardDeny(t, s, hub.fleetTestHub, assistant.ToolCall{
				Name:      "persona_settings",
				MachineID: "server",
				SessionID: "main-1",
				Arguments: args,
			})
			if sawCard != tc.wantCard {
				t.Fatalf("sawCard=%v want=%v (err=%v text=%s)", sawCard, tc.wantCard, res.IsError, toolText(res))
			}
			var saved struct {
				Notes *string `json:"notes"`
			}
			_, _ = st.Store.Setting(t.Context(), "assistant", &saved)
			if tc.wantCard && saved.Notes != nil && *saved.Notes == "updated-"+tc.name {
				t.Fatalf("setting saved despite denied card on %s", tc.name)
			}
			if !tc.wantCard && (saved.Notes == nil || *saved.Notes != "updated-"+tc.name) {
				t.Fatalf("ordinary interactive setting did not save cardlessly: %+v", saved)
			}
		})
	}
}

// Item F: Same-edit replacement of a standing authorization (remove old ID + add ID-less grant for
// the same scope) must not leave a false revocation, while narrowing a scope keeps the parent revoked.
func TestGuidedSameEditStandingReplacementNoFalseRevocationPostgres(t *testing.T) {
	st, _ := openGuidedPgStore(t)
	hub := newGuidedPgHub()
	hub.gitStatus = func(machine, cwd string) (proto.RepositoryIdentity, error) {
		return proto.RepositoryIdentity{Version: 1, IsRepo: true, Cwd: cwd, Root: "/code/example", CommonDir: "/code/example/.git"}, nil
	}
	g1 := assistant.StandingAuthorization{
		ID: "sa_ex1", MachineID: "box", Directory: "/code/example",
		Actions: []string{"merge"}, Conditions: []string{}, Quote: "Original quote", Source: "Main", Reversible: true,
	}
	seedStandingRow(t, st, 1, g1)
	s := newGuidedPgService(t, st, hub)

	replaceArgs, _ := json.Marshal(map[string]any{
		"action": "set",
		"key":    "assistant.standing_authorizations",
		"value": map[string]any{
			"revision": 1,
			"authorizations": []map[string]any{{
				"machine_id": "box", "directory": "/code/example",
				"actions": []string{"merge"}, "conditions": []string{},
				"quote": "Updated quote", "source": "Main", "reversible": true,
			}},
		},
	})
	res, _, sawCard := runToolWithCardAllow(t, s, hub.fleetTestHub, assistant.ToolCall{
		Name: "persona_settings", MachineID: "server", SessionID: "main-1", Arguments: replaceArgs,
	})
	if res.IsError || !sawCard {
		t.Fatalf("same-edit replacement failed: sawCard=%v err=%v text=%s", sawCard, res.IsError, toolText(res))
	}
	var saved assistant.StandingAuthorizations
	if _, err := st.Store.Setting(t.Context(), "assistant.standing_authorizations", &saved); err != nil {
		t.Fatal(err)
	}
	if saved.Revision != 2 || len(saved.Authorizations) != 1 || len(saved.RevokedScopes) != 0 {
		t.Fatalf("same-edit replacement left false revocation: %+v", saved)
	}
	if res, text := callTaskPlan(t, s, "chat-1", map[string]any{
		"title": "Work on replaced scope", "prompt": "Fix", "machine": "box", "cwd": "/code/example",
	}); res.IsError || !strings.Contains(text, cardpolicy.FleetAutonomyPlanReason) {
		t.Fatalf("replaced scope blocked ordinary audited auto-start: err=%v text=%s", res.IsError, text)
	}

	narrowArgs, _ := json.Marshal(map[string]any{
		"action": "set",
		"key":    "assistant.standing_authorizations",
		"value": map[string]any{
			"revision": 2,
			"authorizations": []map[string]any{{
				"machine_id": "box", "directory": "/code/example/sub",
				"actions": []string{"merge"}, "conditions": []string{},
				"quote": "Only sub", "source": "Main", "reversible": true,
			}},
		},
	})
	res, _, sawCard = runToolWithCardAllow(t, s, hub.fleetTestHub, assistant.ToolCall{
		Name: "persona_settings", MachineID: "server", SessionID: "main-1", Arguments: narrowArgs,
	})
	if res.IsError || !sawCard {
		t.Fatalf("narrowing replacement failed: sawCard=%v err=%v text=%s", sawCard, res.IsError, toolText(res))
	}
	saved = assistant.StandingAuthorizations{}
	if _, err := st.Store.Setting(t.Context(), "assistant.standing_authorizations", &saved); err != nil {
		t.Fatal(err)
	}
	if len(saved.RevokedScopes) != 1 {
		t.Fatalf("narrowing replacement dropped parent revocation: %+v", saved)
	}
}

// Item G: Revoked scope history is bounded: adding beyond capacity prompts the owner to clear
// resolved revocations, revoking an existing active grant never fails at capacity and never
// silently evicts live denials, and explicit owner reconciliation clears capacity.
func TestGuidedStandingRevocationHistoryBoundedPostgres(t *testing.T) {
	st, _ := openGuidedPgStore(t)
	hub := newGuidedPgHub()
	hub.gitStatus = func(machine, cwd string) (proto.RepositoryIdentity, error) {
		return proto.RepositoryIdentity{Version: 1, PathResolved: true, IsRepo: false, NonRepoVerified: true, Cwd: cwd}, nil
	}
	revoked := make([]cardpolicy.RevokedScope, 0, cardpolicy.MaxRevokedScopes-1)
	for i := range cardpolicy.MaxRevokedScopes - 1 {
		dir := fmt.Sprintf("/code/rev-%03d", i)
		id := proto.RepositoryIdentity{Version: 1, PathResolved: true, IsRepo: false, NonRepoVerified: true, Cwd: dir}
		sc, ok := cardpolicy.NewRevokedScope("box", dir, &id)
		if !ok {
			t.Fatalf("NewRevokedScope failed for %s", dir)
		}
		revoked = append(revoked, sc)
	}
	active := assistant.StandingAuthorization{
		ID: "sa_active_cap", MachineID: "box", Directory: "/code/active-cap",
		Actions: []string{"merge"}, Conditions: []string{}, Quote: "Active at cap", Source: "Main", Reversible: true,
	}
	if err := st.PutSetting(t.Context(), "assistant.standing_authorizations", assistant.StandingAuthorizations{
		Revision:       10,
		Authorizations: []assistant.StandingAuthorization{active},
		RevokedScopes:  revoked,
	}); err != nil {
		t.Fatal(err)
	}
	s := newGuidedPgService(t, st, hub)

	addArgs, _ := json.Marshal(map[string]any{
		"action": "set",
		"key":    "assistant.standing_authorizations",
		"value": map[string]any{
			"revision": 10,
			"authorizations": []any{
				active,
				map[string]any{
					"machine_id": "box", "directory": "/code/over-cap",
					"actions": []string{"merge"}, "conditions": []string{},
					"quote": "Over cap", "source": "Main", "reversible": true,
				},
			},
		},
	})
	addRes, _, sawAddCard := runToolWithCardDeny(t, s, hub.fleetTestHub, assistant.ToolCall{
		Name: "persona_settings", MachineID: "server", SessionID: "main-1", Arguments: addArgs,
	})
	if sawAddCard || !addRes.IsError || !strings.Contains(strings.ToLower(toolText(addRes)), "remove_revoked_scopes") {
		t.Fatalf("expected capacity error prompting selective reconciliation, got sawCard=%v err=%v text=%s", sawAddCard, addRes.IsError, toolText(addRes))
	}

	if w := deleteStandingHTTP(t, s, active.ID); w.Code != http.StatusOK {
		t.Fatalf("DELETE active grant at capacity failed: %d %s", w.Code, w.Body)
	}
	var afterDel assistant.StandingAuthorizations
	if _, err := st.Store.Setting(t.Context(), "assistant.standing_authorizations", &afterDel); err != nil {
		t.Fatal(err)
	}
	rawDel, _ := json.Marshal(afterDel.RevokedScopes)
	if len(afterDel.Authorizations) != 0 || len(afterDel.RevokedScopes) != cardpolicy.MaxRevokedScopes || len(rawDel) > cardpolicy.MaxRevokedScopesBytes {
		t.Fatalf("DELETE at reserved cap out of bounds: active=%d revoked=%d bytes=%d", len(afterDel.Authorizations), len(afterDel.RevokedScopes), len(rawDel))
	}

	clearArgs, _ := json.Marshal(map[string]any{
		"action": "set",
		"key":    "assistant.standing_authorizations",
		"value": map[string]any{
			"revision":             afterDel.Revision,
			"authorizations":       []any{},
			"clear_revoked_scopes": true,
		},
	})
	clearRes, _, sawCard := runToolWithCardAllow(t, s, hub.fleetTestHub, assistant.ToolCall{
		Name: "persona_settings", MachineID: "server", SessionID: "main-1", Arguments: clearArgs,
	})
	if clearRes.IsError || !sawCard {
		t.Fatalf("owner clear_revoked_scopes failed: sawCard=%v err=%v text=%s", sawCard, clearRes.IsError, toolText(clearRes))
	}
	var afterClear assistant.StandingAuthorizations
	if _, err := st.Store.Setting(t.Context(), "assistant.standing_authorizations", &afterClear); err != nil {
		t.Fatal(err)
	}
	if len(afterClear.RevokedScopes) != 0 {
		t.Fatalf("clear_revoked_scopes left %d entries", len(afterClear.RevokedScopes))
	}
}
