package checkpointfork

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type testHost struct {
	*platformtest.FakeBase
	mu          sync.Mutex
	rewind      bool
	roles       bool
	allowed     bool
	launch      RoleLaunch
	roleErr     error
	linkErr     error
	linked      []string
	roleQueries []string
	linkEntered chan struct{}
	linkGate    chan struct{}
	visitors    map[string]bool // sessions in a private-chat visitor's tree, or whose cannot be told
}

func newTestHost(t *testing.T) *testHost {
	t.Helper()
	return &testHost{FakeBase: platformtest.NewBase(t), rewind: true, allowed: true}
}

func (h *testHost) LabsOn(context.Context) (bool, bool)    { return h.rewind, h.roles }
func (h *testHost) CanonicalMachine(machine string) string { return machine }
func (h *testHost) Forks(_ context.Context, _, session string) (bool, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.allowed, !h.visitors[session]
}
func (h *testHost) ResolveRoleLaunch(_ context.Context, machine, role string) (RoleLaunch, error) {
	h.mu.Lock()
	h.roleQueries = append(h.roleQueries, machine+"|"+role)
	h.mu.Unlock()
	return h.launch, h.roleErr
}
func (h *testHost) LinkTodoAgent(_ context.Context, todoID, machine, session, title, cwd, agent string) error {
	h.mu.Lock()
	err := h.linkErr
	entered, gate := h.linkEntered, h.linkGate
	h.linkEntered, h.linkGate = nil, nil
	h.mu.Unlock()
	if entered != nil {
		close(entered)
	}
	if gate != nil {
		<-gate
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if err != nil {
		return err
	}
	h.linked = append(h.linked, strings.Join([]string{todoID, machine, session, title, cwd, agent}, "|"))
	return nil
}

type nodeCall struct {
	Target string
	Method string
	Raw    string
}

type fakeNode struct {
	mu             sync.Mutex
	calls          []nodeCall
	checkpoints    map[string][]assistantwire.CheckpointTurn
	fail           map[string]error
	seq            int
	sessionSeq     int
	sourceCwd      string
	discardEntered chan struct{}
	discardGate    chan struct{}
}

func newFakeNode() *fakeNode {
	return &fakeNode{checkpoints: map[string][]assistantwire.CheckpointTurn{}, fail: map[string]error{}}
}

func (n *fakeNode) handle(ctx context.Context, target, method string, params any) (any, error) {
	raw, _ := json.Marshal(params)
	n.mu.Lock()
	n.calls = append(n.calls, nodeCall{Target: target, Method: method, Raw: string(raw)})
	fail := n.fail[method]
	n.mu.Unlock()
	if fail != nil {
		return nil, fail
	}
	switch method {
	case assistantwire.DeviceCheckpointList:
		var p assistantwire.CheckpointListRequest
		_ = json.Unmarshal(raw, &p)
		n.mu.Lock()
		list := append([]assistantwire.CheckpointTurn{}, n.checkpoints[string(p.SessionID)]...)
		n.mu.Unlock()
		return map[string]any{"checkpoints": list}, nil
	case assistantwire.DeviceCheckpointFork:
		var p assistantwire.CheckpointForkNodeRequest
		_ = json.Unmarshal(raw, &p)
		n.mu.Lock()
		n.seq++
		seq := n.seq
		n.mu.Unlock()
		branch := p.Branch
		if branch == "" {
			branch = fmt.Sprintf("persona/fork/dev-%d", seq)
		}
		return assistantwire.CheckpointForkNodeResult{
			Turn: p.Turn, Ref: fmt.Sprintf("refs/persona/checkpoints/%s/%d", p.SessionID, p.Turn),
			Hash: fmt.Sprintf("hash%d", p.Turn), Path: fmt.Sprintf("/wt/fork-%d", seq), Branch: branch, Root: "/repo",
		}, nil
	case assistantwire.DeviceSessionStart:
		var p checkpointStartParams
		_ = json.Unmarshal(raw, &p)
		n.mu.Lock()
		n.sessionSeq++
		seq := n.sessionSeq
		n.mu.Unlock()
		return map[string]any{"session": proto.Session{
			SessionID: fmt.Sprintf("cand-%d", seq), MachineID: target, Cwd: p.Cwd, Title: p.Title,
		}}, nil
	case assistantwire.DeviceSessionStop:
		return map[string]any{"stopped": true}, nil
	case assistantwire.DeviceCheckpointDiscard:
		n.mu.Lock()
		entered, gate := n.discardEntered, n.discardGate
		n.discardEntered, n.discardGate = nil, nil
		n.mu.Unlock()
		if entered != nil {
			close(entered)
		}
		if gate != nil {
			<-gate
		}
		return assistantwire.CheckpointDiscardNodeResult{Removed: true, BranchDeleted: true}, nil
	default:
		return nil, fmt.Errorf("fake node: unknown method %s", method)
	}
}

func (n *fakeNode) methods() []string {
	n.mu.Lock()
	defer n.mu.Unlock()
	out := make([]string, len(n.calls))
	for i, c := range n.calls {
		out[i] = c.Method
	}
	return out
}

func (n *fakeNode) callsOf(method string) []nodeCall {
	n.mu.Lock()
	defer n.mu.Unlock()
	var out []nodeCall
	for _, c := range n.calls {
		if c.Method == method {
			out = append(out, c)
		}
	}
	return out
}

func fixture(t *testing.T, turns ...int64) (*testHost, *fakeNode) {
	t.Helper()
	h := newTestHost(t)
	n := newFakeNode()
	h.HandleCalls(n.handle)
	h.SetSessions("mac", proto.Session{
		SessionID: "s1", MachineID: "mac", Title: "Fix login", Cwd: "/repo", Agent: "claude", Launcher: "claude", Model: "opus", Effort: "high",
	})
	var points []assistantwire.CheckpointTurn
	for _, turn := range turns {
		points = append(points, assistantwire.CheckpointTurn{Turn: turn, Ref: fmt.Sprintf("refs/persona/checkpoints/s1/%d", turn), Hash: fmt.Sprintf("hash%d", turn), Changed: int(turn)})
	}
	if len(points) == 0 {
		points = []assistantwire.CheckpointTurn{{Turn: 1, Ref: "refs/persona/checkpoints/s1/1", Hash: "hash1", Changed: 1}}
	}
	n.checkpoints["s1"] = points
	return h, n
}

func register(t *testing.T, h *testHost) {
	t.Helper()
	Routes(func(pattern string, fn http.HandlerFunc) { h.Handle(pattern, fn) }, h)
}

func do(t *testing.T, h *testHost, pattern, method, path string, pathValues map[string]string, body string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	fn := h.Route(pattern)
	if fn == nil {
		t.Fatalf("no route handler for %s", pattern)
	}
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	for k, v := range pathValues {
		r.SetPathValue(k, v)
	}
	for k, v := range headers {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	fn(w, r)
	return w
}

func TestRoutesRequireFullDeviceAndSwitch(t *testing.T) {
	h, n := fixture(t)
	register(t, h)
	if got := h.Patterns(); len(got) != 4 {
		t.Fatalf("registered patterns = %v, want 4", got)
	}
	// Full device, then the switch is off: conflict before any node call.
	h.rewind = false
	w := do(t, h, assistantwire.RouteSessionCheckpointFork, http.MethodPost, "/api/v1/sessions/mac/s1/checkpoints/fork", map[string]string{"mid": "mac", "sid": "s1"}, `{}`, nil)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), `"code":"workspace_checkpoint_rewind_off"`) {
		t.Fatalf("fork off = %d %s", w.Code, w.Body)
	}
	w = do(t, h, assistantwire.RouteSessionCheckpointForkResolve, http.MethodPost, "/api/v1/sessions/mac/cand-1/checkpoints/fork/resolve", map[string]string{"mid": "mac", "sid": "cand-1"}, `{"action":"adopt"}`, nil)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), `"workspace_checkpoint_rewind_off"`) {
		t.Fatalf("resolve off = %d %s", w.Code, w.Body)
	}
	w = do(t, h, assistantwire.RouteSessionCheckpointForkRead, http.MethodGet, "/api/v1/sessions/mac/cand-1/checkpoints/fork", map[string]string{"mid": "mac", "sid": "cand-1"}, "", nil)
	if w.Code != http.StatusConflict {
		t.Fatalf("read off = %d %s", w.Code, w.Body)
	}
	if len(n.methods()) != 0 {
		t.Fatalf("switch off made node calls: %v", n.methods())
	}
	// Read-only device is refused on every checkpoint route.
	h.rewind = true
	for _, tc := range []struct{ pattern, method, path string }{
		{assistantwire.RouteSessionCheckpoints, http.MethodGet, "/api/v1/sessions/mac/s1/checkpoints"},
		{assistantwire.RouteSessionCheckpointFork, http.MethodPost, "/api/v1/sessions/mac/s1/checkpoints/fork"},
		{assistantwire.RouteSessionCheckpointForkResolve, http.MethodPost, "/api/v1/sessions/mac/cand-1/checkpoints/fork/resolve"},
		{assistantwire.RouteSessionCheckpointForkRead, http.MethodGet, "/api/v1/sessions/mac/cand-1/checkpoints/fork"},
	} {
		w := do(t, h, tc.pattern, tc.method, tc.path, map[string]string{"mid": "mac", "sid": "s1"}, "{}", map[string]string{assistantwire.RoleHeader: "readonly"})
		if w.Code != http.StatusForbidden {
			t.Errorf("%s readonly = %d %s, want 403", tc.pattern, w.Code, w.Body)
		}
	}
	if len(n.methods()) != 0 {
		t.Fatalf("read-only requests made node calls: %v", n.methods())
	}
}

// A session whose folder is outside Git has no checkpoints: the list is empty, not a 502; any other failure still
// fails (#35821).
func TestListOfASessionOutsideGitIsEmpty(t *testing.T) {
	h, n := fixture(t)
	register(t, h)
	h.rewind = true
	list := func() *httptest.ResponseRecorder {
		return do(t, h, assistantwire.RouteSessionCheckpoints, http.MethodGet, "/api/v1/sessions/mac/s1/checkpoints", map[string]string{"mid": "mac", "sid": "s1"}, "", nil)
	}
	n.fail[assistantwire.DeviceCheckpointList] = &rpc.Error{Code: proto.CodeNotGit, Message: "not a Git repository"}
	if w := list(); w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) != `{"checkpoints":[]}` {
		t.Fatalf("outside Git = %d %s, want 200 and an empty list", w.Code, w.Body)
	}
	n.fail[assistantwire.DeviceCheckpointList] = &rpc.Error{Code: proto.CodeNoFolder, Message: "folder is not there"}
	if w := list(); w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) != `{"checkpoints":[]}` {
		t.Fatalf("folder gone = %d %s, want 200 and an empty list (#36558)", w.Code, w.Body)
	}
	n.fail[assistantwire.DeviceCheckpointList] = &rpc.Error{Code: proto.CodeCheckpointsUnreadable, Message: "could not read the checkpoints: for-each-ref failed"}
	if w := list(); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), `"code":"checkpoints_unreadable"`) {
		t.Fatalf("Git could not read them = %d %s, want 409 checkpoints_unreadable (#36558)", w.Code, w.Body)
	}
	n.fail[assistantwire.DeviceCheckpointList] = errors.New("checkpoint.list timed out")
	if w := list(); w.Code == http.StatusOK {
		t.Fatalf("another failure answered 200: %s", w.Body)
	}
}

func TestForkMaterializesAndStartsCandidate(t *testing.T) {
	h, n := fixture(t, 1, 2)
	register(t, h)
	h.SetSessions("mac", proto.Session{SessionID: "s1", MachineID: "mac", Title: "Fix login", Cwd: "/repo", Agent: "claude", Launcher: "claude", Model: "opus", Effort: "high"})
	w := do(t, h, assistantwire.RouteSessionCheckpointFork, http.MethodPost, "/api/v1/sessions/mac/s1/checkpoints/fork",
		map[string]string{"mid": "mac", "sid": "s1"}, `{"turn":2,"prompt":"Try the alternate fix","title":"Alt fix","branch":"feature/alt"}`, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("fork = %d %s", w.Code, w.Body)
	}
	var resp assistantwire.CheckpointForkResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	fork := resp.Fork
	if fork.State != assistantwire.CheckpointForkActive || fork.SourceTurn != 2 || string(fork.SourceSessionID) != "s1" ||
		string(fork.MachineID) != "mac" || string(fork.CandidateSessionID) != "cand-1" || fork.Title != "Alt fix" ||
		fork.WorktreePath != "/wt/fork-1" || fork.Branch != "feature/alt" || fork.Root != "/repo" ||
		fork.Launcher != "claude" || fork.Model != "opus" || fork.Effort != "high" || fork.ReadOnly {
		t.Fatalf("fork record = %+v", fork)
	}
	if resp.Session.SessionID != "cand-1" || resp.Session.Cwd != "/wt/fork-1" {
		t.Fatalf("candidate session = %+v", resp.Session)
	}
	if got := strings.Join(n.methods(), ","); got != "checkpoint.list,checkpoint.fork,session.start" {
		t.Fatalf("node calls = %s", got)
	}
	forkCalls := n.callsOf(assistantwire.DeviceCheckpointFork)
	if len(forkCalls) != 1 || !strings.Contains(forkCalls[0].Raw, `"turn":2`) || !strings.Contains(forkCalls[0].Raw, `"branch":"feature/alt"`) {
		t.Fatalf("checkpoint.fork params = %+v", forkCalls)
	}
	startCalls := n.callsOf(assistantwire.DeviceSessionStart)
	if len(startCalls) != 1 {
		t.Fatalf("session.start calls = %d", len(startCalls))
	}
	var started checkpointStartParams
	_ = json.Unmarshal([]byte(startCalls[0].Raw), &started)
	if started.Cwd != "/wt/fork-1" || started.Launcher != "claude" || started.Model != "opus" || started.Effort != "high" ||
		started.PermissionMode != "bypassPermissions" || started.Title != "Alt fix" {
		t.Fatalf("session.start params = %+v", started)
	}
	for _, want := range []string{"Fix login", "checkpoint turn 2", "feature/alt", "/wt/fork-1", "Try the alternate fix"} {
		if !strings.Contains(started.Prompt, want) {
			t.Errorf("handoff prompt missing %q:\n%s", want, started.Prompt)
		}
	}
	// GET fork state finds the candidate by its session id.
	w = do(t, h, assistantwire.RouteSessionCheckpointForkRead, http.MethodGet, "/api/v1/sessions/mac/cand-1/checkpoints/fork",
		map[string]string{"mid": "mac", "sid": "cand-1"}, "", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("read fork = %d %s", w.Code, w.Body)
	}
	var state assistantwire.CheckpointForkStateResponse
	if err := json.Unmarshal(w.Body.Bytes(), &state); err != nil || state.Fork == nil || string(state.Fork.ID) != string(fork.ID) {
		t.Fatalf("read fork state = %+v (%v)", state, err)
	}
	// A session that is not a candidate returns no fork.
	w = do(t, h, assistantwire.RouteSessionCheckpointForkRead, http.MethodGet, "/api/v1/sessions/mac/other/checkpoints/fork",
		map[string]string{"mid": "mac", "sid": "other"}, "", nil)
	state = assistantwire.CheckpointForkStateResponse{}
	if err := json.Unmarshal(w.Body.Bytes(), &state); err != nil || state.Fork != nil {
		t.Fatalf("read non-candidate = %+v (%v)", state, err)
	}
}

func TestForkDefaultsToLatestTurnAndIsIdempotent(t *testing.T) {
	h, n := fixture(t, 1, 3, 2)
	register(t, h)
	body := `{"idempotency_key":"key-1","role":""}`
	w := do(t, h, assistantwire.RouteSessionCheckpointFork, http.MethodPost, "/api/v1/sessions/mac/s1/checkpoints/fork",
		map[string]string{"mid": "mac", "sid": "s1"}, body, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("first fork = %d %s", w.Code, w.Body)
	}
	var first assistantwire.CheckpointForkResponse
	_ = json.Unmarshal(w.Body.Bytes(), &first)
	if first.Fork.SourceTurn != 3 {
		t.Fatalf("default turn = %d, want latest 3", first.Fork.SourceTurn)
	}
	before := len(n.methods())
	w = do(t, h, assistantwire.RouteSessionCheckpointFork, http.MethodPost, "/api/v1/sessions/mac/s1/checkpoints/fork",
		map[string]string{"mid": "mac", "sid": "s1"}, body, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("second fork = %d %s", w.Code, w.Body)
	}
	var second assistantwire.CheckpointForkResponse
	_ = json.Unmarshal(w.Body.Bytes(), &second)
	if string(second.Fork.ID) != string(first.Fork.ID) || string(second.Fork.CandidateSessionID) != string(first.Fork.CandidateSessionID) {
		t.Fatalf("idempotent fork returned %+v, want %+v", second.Fork, first.Fork)
	}
	if len(n.methods()) != before {
		t.Fatalf("idempotent retry made node calls: %v", n.methods()[before:])
	}
	w = do(t, h, assistantwire.RouteSessionCheckpointFork, http.MethodPost, "/api/v1/sessions/mac/s1/checkpoints/fork",
		map[string]string{"mid": "mac", "sid": "s1"}, `{"turn":9}`, nil)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), `"code":"checkpoint_not_found"`) {
		t.Fatalf("missing turn = %d %s", w.Code, w.Body)
	}
}

func TestForkUsesUnifiedRoleResolutionAndReadonlyBoundary(t *testing.T) {
	h, n := fixture(t)
	register(t, h)
	h.roles = true
	h.launch = RoleLaunch{Launcher: "codex", Runtime: "codex", Channel: "acct", Model: "gpt-x", Effort: "high"}
	w := do(t, h, assistantwire.RouteSessionCheckpointFork, http.MethodPost, "/api/v1/sessions/mac/s1/checkpoints/fork",
		map[string]string{"mid": "mac", "sid": "s1"}, `{"role":"dev","turn":1}`, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("fork role = %d %s", w.Code, w.Body)
	}
	var resp assistantwire.CheckpointForkResponse
	_ = json.Unmarshal(w.Body.Bytes(), &resp)
	if string(resp.Fork.Role) != "@dev" || resp.Fork.Launcher != "codex" || resp.Fork.Runtime != "codex" || resp.Fork.Channel != "acct" ||
		resp.Fork.Model != "gpt-x" || resp.Fork.Effort != "high" || resp.Fork.ReadOnly {
		t.Fatalf("role record = %+v", resp.Fork)
	}
	if len(h.roleQueries) != 1 || h.roleQueries[0] != "mac|@dev" {
		t.Fatalf("role resolution queries = %v", h.roleQueries)
	}
	var started checkpointStartParams
	_ = json.Unmarshal([]byte(n.callsOf(assistantwire.DeviceSessionStart)[0].Raw), &started)
	if started.Launcher != "codex" || started.Runtime != "codex" || started.Channel != "acct" || started.Model != "gpt-x" || started.Effort != "high" {
		t.Fatalf("role launch params = %+v", started)
	}
	// A read-only role starts in plan mode and marks the readonly boundary.
	h.launch = RoleLaunch{Launcher: "claude", Runtime: "claude", Model: "opus", ReadOnly: true}
	w = do(t, h, assistantwire.RouteSessionCheckpointFork, http.MethodPost, "/api/v1/sessions/mac/s1/checkpoints/fork",
		map[string]string{"mid": "mac", "sid": "s1"}, `{"role":"review","turn":1}`, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("fork readonly role = %d %s", w.Code, w.Body)
	}
	resp = assistantwire.CheckpointForkResponse{}
	_ = json.Unmarshal(w.Body.Bytes(), &resp)
	if !resp.Fork.ReadOnly {
		t.Fatalf("readonly role record = %+v", resp.Fork)
	}
	_ = json.Unmarshal([]byte(n.callsOf(assistantwire.DeviceSessionStart)[1].Raw), &started)
	if started.PermissionMode != "plan" || !started.ReadOnly || !started.EnforceReadonly {
		t.Fatalf("readonly role params = %+v", started)
	}
	// Role requested while collaboration roles are off is refused before any node call.
	h.roles = false
	before := len(n.methods())
	w = do(t, h, assistantwire.RouteSessionCheckpointFork, http.MethodPost, "/api/v1/sessions/mac/s1/checkpoints/fork",
		map[string]string{"mid": "mac", "sid": "s1"}, `{"role":"dev"}`, nil)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), `"collaboration_roles_off"`) {
		t.Fatalf("role off = %d %s", w.Code, w.Body)
	}
	if len(n.methods()) != before {
		t.Fatalf("role off made node calls")
	}
}

func TestAdoptLinksTodoAndDiscardsSiblings(t *testing.T) {
	h, n := fixture(t)
	register(t, h)
	mk := func(title string) assistantwire.CheckpointFork {
		w := do(t, h, assistantwire.RouteSessionCheckpointFork, http.MethodPost, "/api/v1/sessions/mac/s1/checkpoints/fork",
			map[string]string{"mid": "mac", "sid": "s1"}, fmt.Sprintf(`{"turn":1,"prompt":%q,"title":%q}`, title, title), nil)
		if w.Code != http.StatusOK {
			t.Fatalf("fork %s = %d %s", title, w.Code, w.Body)
		}
		var resp assistantwire.CheckpointForkResponse
		_ = json.Unmarshal(w.Body.Bytes(), &resp)
		return resp.Fork
	}
	first := mk("candidate one")
	second := mk("candidate two")
	if first.CandidateSessionID == second.CandidateSessionID {
		t.Fatalf("candidates share session id %s", first.CandidateSessionID)
	}
	w := do(t, h, assistantwire.RouteSessionCheckpointForkResolve, http.MethodPost,
		fmt.Sprintf("/api/v1/sessions/mac/%s/checkpoints/fork/resolve", first.CandidateSessionID),
		map[string]string{"mid": "mac", "sid": string(first.CandidateSessionID)},
		`{"action":"adopt","parent_todo_id":"todo1","discard_siblings":true}`, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("adopt = %d %s", w.Code, w.Body)
	}
	var resolved assistantwire.CheckpointForkResolveResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resolved); err != nil {
		t.Fatal(err)
	}
	if resolved.Fork.State != assistantwire.CheckpointForkAdopted || string(resolved.Fork.ParentTodoID) != "todo1" || string(resolved.LinkedTodoID) != "todo1" {
		t.Fatalf("adopt response = %+v", resolved)
	}
	if len(h.linked) != 1 || !strings.HasPrefix(h.linked[0], "todo1|mac|cand-1|candidate one|/wt/fork-1|") {
		t.Fatalf("linked todo agents = %v", h.linked)
	}
	if len(resolved.Discarded) != 1 || string(resolved.Discarded[0].ID) != string(second.ID) || resolved.Discarded[0].State != assistantwire.CheckpointForkDiscarded {
		t.Fatalf("discarded siblings = %+v", resolved.Discarded)
	}
	stops := n.callsOf(assistantwire.DeviceSessionStop)
	if len(stops) != 1 || !strings.Contains(stops[0].Raw, string(second.CandidateSessionID)) {
		t.Fatalf("sibling stops = %+v", stops)
	}
	discards := n.callsOf(assistantwire.DeviceCheckpointDiscard)
	if len(discards) != 1 || !strings.Contains(discards[0].Raw, second.WorktreePath) || !strings.Contains(discards[0].Raw, second.Branch) {
		t.Fatalf("sibling discards = %+v", discards)
	}
	for _, c := range discards {
		if strings.Contains(c.Raw, first.WorktreePath) {
			t.Fatalf("adopted candidate's worktree was discarded: %s", c.Raw)
		}
	}
	// Repeating adopt is idempotent and does not link twice or discard again.
	before := len(n.methods())
	w = do(t, h, assistantwire.RouteSessionCheckpointForkResolve, http.MethodPost,
		fmt.Sprintf("/api/v1/sessions/mac/%s/checkpoints/fork/resolve", first.CandidateSessionID),
		map[string]string{"mid": "mac", "sid": string(first.CandidateSessionID)}, `{"action":"adopt","discard_siblings":true}`, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("repeat adopt = %d %s", w.Code, w.Body)
	}
	if len(n.methods()) != before || len(h.linked) != 1 {
		t.Fatalf("repeat adopt had side effects: calls=%v linked=%v", n.methods()[before:], h.linked)
	}
}

func TestDiscardStopsSessionAndCleansWorktree(t *testing.T) {
	h, n := fixture(t)
	register(t, h)
	w := do(t, h, assistantwire.RouteSessionCheckpointFork, http.MethodPost, "/api/v1/sessions/mac/s1/checkpoints/fork",
		map[string]string{"mid": "mac", "sid": "s1"}, `{"turn":1,"title":"candidate"}`, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("fork = %d %s", w.Code, w.Body)
	}
	var created assistantwire.CheckpointForkResponse
	_ = json.Unmarshal(w.Body.Bytes(), &created)
	candidate := string(created.Fork.CandidateSessionID)
	w = do(t, h, assistantwire.RouteSessionCheckpointForkResolve, http.MethodPost,
		fmt.Sprintf("/api/v1/sessions/mac/%s/checkpoints/fork/resolve", candidate),
		map[string]string{"mid": "mac", "sid": candidate}, `{"action":"discard"}`, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("discard = %d %s", w.Code, w.Body)
	}
	var resolved assistantwire.CheckpointForkResolveResponse
	_ = json.Unmarshal(w.Body.Bytes(), &resolved)
	if resolved.Fork.State != assistantwire.CheckpointForkDiscarded {
		t.Fatalf("discard state = %+v", resolved.Fork)
	}
	stops := n.callsOf(assistantwire.DeviceSessionStop)
	if len(stops) != 1 || !strings.Contains(stops[0].Raw, candidate) {
		t.Fatalf("stops = %+v", stops)
	}
	discards := n.callsOf(assistantwire.DeviceCheckpointDiscard)
	if len(discards) != 1 || !strings.Contains(discards[0].Raw, created.Fork.WorktreePath) || !strings.Contains(discards[0].Raw, created.Fork.Branch) || !strings.Contains(discards[0].Raw, created.Fork.Root) {
		t.Fatalf("discards = %+v", discards)
	}
	before := len(n.methods())
	w = do(t, h, assistantwire.RouteSessionCheckpointForkResolve, http.MethodPost,
		fmt.Sprintf("/api/v1/sessions/mac/%s/checkpoints/fork/resolve", candidate),
		map[string]string{"mid": "mac", "sid": candidate}, `{"action":"discard"}`, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("repeat discard = %d %s", w.Code, w.Body)
	}
	if len(n.methods()) != before {
		t.Fatalf("repeat discard made node calls: %v", n.methods()[before:])
	}
	// A discarded candidate cannot be adopted.
	w = do(t, h, assistantwire.RouteSessionCheckpointForkResolve, http.MethodPost,
		fmt.Sprintf("/api/v1/sessions/mac/%s/checkpoints/fork/resolve", candidate),
		map[string]string{"mid": "mac", "sid": candidate}, `{"action":"adopt"}`, nil)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "fork_already_discarded") {
		t.Fatalf("adopt discarded = %d %s", w.Code, w.Body)
	}
}

func TestForkStartFailureCleansWorktree(t *testing.T) {
	h, n := fixture(t)
	register(t, h)
	n.fail[assistantwire.DeviceSessionStart] = errors.New("launcher unavailable")
	w := do(t, h, assistantwire.RouteSessionCheckpointFork, http.MethodPost, "/api/v1/sessions/mac/s1/checkpoints/fork",
		map[string]string{"mid": "mac", "sid": "s1"}, `{"turn":1}`, nil)
	if w.Code != http.StatusBadGateway || !strings.Contains(w.Body.String(), "session_start_failed") {
		t.Fatalf("fork start failure = %d %s", w.Code, w.Body)
	}
	discards := n.callsOf(assistantwire.DeviceCheckpointDiscard)
	if len(discards) != 1 || !strings.Contains(discards[0].Raw, "/wt/fork-1") {
		t.Fatalf("cleanup discards = %+v", discards)
	}
	delete(n.fail, assistantwire.DeviceSessionStart)
	w = do(t, h, assistantwire.RouteSessionCheckpointForkRead, http.MethodGet, "/api/v1/sessions/mac/cand-1/checkpoints/fork",
		map[string]string{"mid": "mac", "sid": "cand-1"}, "", nil)
	var state assistantwire.CheckpointForkStateResponse
	_ = json.Unmarshal(w.Body.Bytes(), &state)
	if state.Fork != nil {
		t.Fatalf("failed start left a record: %+v", state.Fork)
	}
}

// A session in a private-chat visitor's tree, or one whose tree cannot be told, is not forked: nothing is asked of its
// node, by the app's route or the workspace_fork tool; the owner's own session forks.
func TestForkRefusesAVisitorsSession(t *testing.T) {
	h, n := fixture(t, 1)
	register(t, h)
	h.mu.Lock()
	h.visitors = map[string]bool{"s1": true}
	h.mu.Unlock()
	w := do(t, h, assistantwire.RouteSessionCheckpointFork, http.MethodPost, "/api/v1/sessions/mac/s1/checkpoints/fork",
		map[string]string{"mid": "mac", "sid": "s1"}, `{"turn":1}`, nil)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), `"code":"visitor_session"`) {
		t.Fatalf("fork of a visitor's session = %d %s", w.Code, w.Body)
	}
	if _, err := Shared(h).Tool(t.Context(), "mac", "s1", json.RawMessage(`{"action":"fork","turn":1}`)); err == nil ||
		!strings.Contains(err.Error(), "visitor") {
		t.Fatalf("workspace_fork of a visitor's session = %v", err)
	}
	if got := n.methods(); len(got) != 0 {
		t.Fatalf("node calls for a visitor's session = %v", got)
	}
	h.mu.Lock()
	h.visitors = nil
	h.mu.Unlock()
	w = do(t, h, assistantwire.RouteSessionCheckpointFork, http.MethodPost, "/api/v1/sessions/mac/s1/checkpoints/fork",
		map[string]string{"mid": "mac", "sid": "s1"}, `{"turn":1}`, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("the owner's own fork = %d %s", w.Code, w.Body)
	}
}

func TestToolForkAdoptDiscard(t *testing.T) {
	h, n := fixture(t)
	register(t, h)
	component := New(h)
	// Reverse direction: fork from the calling session and adopt/discard by tool.
	out, err := component.Tool(context.Background(), "mac", "s1", json.RawMessage(`{"action":"fork","turn":1,"title":"tool candidate","prompt":"do it"}`))
	if err != nil {
		t.Fatal(err)
	}
	var result struct {
		Fork    assistantwire.CheckpointFork `json:"fork"`
		Session *proto.Session               `json:"session"`
	}
	if err := json.Unmarshal([]byte(out), &result); err != nil {
		t.Fatal(err)
	}
	if result.Fork.State != assistantwire.CheckpointForkActive || result.Fork.SourceTurn != 1 || result.Session == nil || result.Session.SessionID != "cand-1" {
		t.Fatalf("tool fork = %+v", result)
	}
	out, err = component.Tool(context.Background(), "mac", "cand-1", json.RawMessage(fmt.Sprintf(`{"action":"adopt","fork_id":%q}`, result.Fork.ID)))
	if err != nil {
		t.Fatal(err)
	}
	var adopted struct {
		Fork assistantwire.CheckpointFork `json:"fork"`
	}
	if err := json.Unmarshal([]byte(out), &adopted); err != nil {
		t.Fatal(err)
	}
	if adopted.Fork.State != assistantwire.CheckpointForkAdopted {
		t.Fatalf("tool adopt = %+v", adopted.Fork)
	}
	if _, err := component.Tool(context.Background(), "mac", "s1", json.RawMessage(`{"action":"discard","session_id":"cand-1"}`)); err == nil ||
		!strings.Contains(err.Error(), "already adopted") {
		t.Fatalf("discard adopted tool error = %v", err)
	}
	// A second fork can be discarded through the tool.
	out, err = component.Tool(context.Background(), "mac", "s1", json.RawMessage(`{"action":"fork","turn":1,"title":"second"}`))
	if err != nil {
		t.Fatal(err)
	}
	result = struct {
		Fork    assistantwire.CheckpointFork `json:"fork"`
		Session *proto.Session               `json:"session"`
	}{}
	_ = json.Unmarshal([]byte(out), &result)
	if _, err := component.Tool(context.Background(), "mac", "s1", json.RawMessage(fmt.Sprintf(`{"action":"discard","session_id":%q}`, result.Fork.CandidateSessionID))); err != nil {
		t.Fatal(err)
	}
	if len(n.callsOf(assistantwire.DeviceCheckpointDiscard)) != 1 {
		t.Fatalf("discard calls = %+v", n.callsOf(assistantwire.DeviceCheckpointDiscard))
	}
	// Switch off, unauthorized caller and invalid arguments are refused.
	h.rewind = false
	if _, err := component.Tool(context.Background(), "mac", "s1", json.RawMessage(`{"action":"fork"}`)); err == nil || !strings.Contains(err.Error(), "workspace checkpoint rewind is off") {
		t.Fatalf("tool off error = %v", err)
	}
	h.rewind = true
	h.allowed = false
	if _, err := component.Tool(context.Background(), "mac", "s1", json.RawMessage(`{"action":"fork"}`)); err == nil || !strings.Contains(err.Error(), "Main and Direction") {
		t.Fatalf("tool unauthorized error = %v", err)
	}
	h.allowed = true
	for _, raw := range []string{`{"action":"nope"}`, `{"action":"adopt"}`, `{"action":"fork","unknown":true}`, `not json`} {
		if _, err := component.Tool(context.Background(), "mac", "s1", json.RawMessage(raw)); err == nil {
			t.Errorf("tool args %s succeeded", raw)
		}
	}
}

// durableStore is a Store over memory so a test can build a second component over the same data.
type durableStore struct {
	*platformtest.MemStore
	mu            sync.Mutex
	byID          map[string]assistantwire.CheckpointFork
	claims        map[string]storeClaim
	insertBarrier *sync.WaitGroup
}

type storeClaim struct {
	token string
	at    time.Time
}

func (s *durableStore) CheckpointFork(_ context.Context, id string) (*assistantwire.CheckpointFork, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.byID[id]
	if !ok {
		return nil, db.ErrCheckpointForkNotFound
	}
	return &rec, nil
}

func (s *durableStore) CheckpointForkByIdempotencyKey(_ context.Context, machineID, key string) (*assistantwire.CheckpointFork, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if key != "" {
		for _, rec := range s.byID {
			if string(rec.MachineID) == machineID && rec.IdempotencyKey == key {
				copyRec := rec
				return &copyRec, nil
			}
		}
	}
	return nil, db.ErrCheckpointForkNotFound
}

func (s *durableStore) CheckpointForkByCandidate(_ context.Context, machineID, candidateSessionID string) (*assistantwire.CheckpointFork, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, rec := range s.byID {
		if string(rec.MachineID) == machineID && string(rec.CandidateSessionID) == candidateSessionID {
			copyRec := rec
			return &copyRec, nil
		}
	}
	return nil, db.ErrCheckpointForkNotFound
}

func (s *durableStore) CheckpointForksBySource(_ context.Context, machineID, sourceSessionID string, turn int64) ([]assistantwire.CheckpointFork, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []assistantwire.CheckpointFork
	for _, rec := range s.byID {
		if string(rec.MachineID) == machineID && string(rec.SourceSessionID) == sourceSessionID && rec.SourceTurn == turn {
			out = append(out, rec)
		}
	}
	return out, nil
}

func (s *durableStore) ClaimCheckpointFork(_ context.Context, id, token string, expectedRevision int64, now, staleBefore time.Time) (*assistantwire.CheckpointFork, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.byID[id]
	if !ok || rec.Revision != expectedRevision || rec.State != assistantwire.CheckpointForkActive {
		return nil, db.ErrCheckpointForkConflict
	}
	if held, ok := s.claims[id]; ok && held.token != "" && held.at.After(staleBefore) {
		return nil, db.ErrCheckpointForkConflict
	}
	if s.claims == nil {
		s.claims = map[string]storeClaim{}
	}
	s.claims[id] = storeClaim{token: token, at: now}
	rec.UpdatedAt = now
	s.byID[id] = rec
	copyRec := rec
	return &copyRec, nil
}

func (s *durableStore) ReleaseCheckpointForkClaim(_ context.Context, id, token string, expectedRevision int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.byID[id]
	if !ok || rec.Revision != expectedRevision || rec.State != assistantwire.CheckpointForkActive || s.claims[id].token != token {
		return db.ErrCheckpointForkConflict
	}
	delete(s.claims, id)
	return nil
}

func (s *durableStore) PutCheckpointFork(_ context.Context, rec assistantwire.CheckpointFork, expectedRevision int64) (*assistantwire.CheckpointFork, error) {
	if expectedRevision == 0 {
		s.mu.Lock()
		barrier := s.insertBarrier
		s.mu.Unlock()
		if barrier != nil {
			barrier.Done()
			barrier.Wait()
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.byID == nil {
		s.byID = map[string]assistantwire.CheckpointFork{}
	}
	if expectedRevision == 0 {
		if _, exists := s.byID[string(rec.ID)]; exists {
			return nil, db.ErrCheckpointForkConflict
		}
		for _, existing := range s.byID {
			if string(existing.MachineID) == string(rec.MachineID) && string(existing.CandidateSessionID) == string(rec.CandidateSessionID) {
				return nil, db.ErrCheckpointForkConflict
			}
			if rec.IdempotencyKey != "" && string(existing.MachineID) == string(rec.MachineID) && existing.IdempotencyKey == rec.IdempotencyKey {
				return nil, db.ErrCheckpointForkConflict
			}
		}
		rec.Revision = 1
		s.byID[string(rec.ID)] = rec
		copyRec := rec
		return &copyRec, nil
	}
	current, ok := s.byID[string(rec.ID)]
	if !ok || current.Revision != expectedRevision {
		return nil, db.ErrCheckpointForkConflict
	}
	rec.Revision = current.Revision + 1
	s.byID[string(rec.ID)] = rec
	delete(s.claims, string(rec.ID))
	copyRec := rec
	return &copyRec, nil
}

func TestForkRecordsSurviveRestart(t *testing.T) {
	store := &durableStore{MemStore: &platformtest.MemStore{}}
	h1, n := fixture(t)
	h1.SetStore(store)
	register(t, h1)
	w := do(t, h1, assistantwire.RouteSessionCheckpointFork, http.MethodPost, "/api/v1/sessions/mac/s1/checkpoints/fork",
		map[string]string{"mid": "mac", "sid": "s1"}, `{"turn":1,"parent_todo_id":"todo9"}`, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("fork = %d %s", w.Code, w.Body)
	}
	var created assistantwire.CheckpointForkResponse
	_ = json.Unmarshal(w.Body.Bytes(), &created)
	if created.Fork.Revision != 1 {
		t.Fatalf("stored revision = %d, want 1", created.Fork.Revision)
	}
	// A fresh host/component reads the same durable store as after a restart.
	h2 := newTestHost(t)
	h2.SetStore(store)
	h2.HandleCalls(n.handle)
	register(t, h2)
	w = do(t, h2, assistantwire.RouteSessionCheckpointForkRead, http.MethodGet,
		fmt.Sprintf("/api/v1/sessions/mac/%s/checkpoints/fork", created.Fork.CandidateSessionID),
		map[string]string{"mid": "mac", "sid": string(created.Fork.CandidateSessionID)}, "", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("read after restart = %d %s", w.Code, w.Body)
	}
	var state assistantwire.CheckpointForkStateResponse
	_ = json.Unmarshal(w.Body.Bytes(), &state)
	if state.Fork == nil || string(state.Fork.ID) != string(created.Fork.ID) || state.Fork.State != assistantwire.CheckpointForkActive {
		t.Fatalf("record after restart = %+v", state.Fork)
	}
	w = do(t, h2, assistantwire.RouteSessionCheckpointForkResolve, http.MethodPost,
		fmt.Sprintf("/api/v1/sessions/mac/%s/checkpoints/fork/resolve", created.Fork.CandidateSessionID),
		map[string]string{"mid": "mac", "sid": string(created.Fork.CandidateSessionID)}, `{"action":"adopt"}`, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("adopt after restart = %d %s", w.Code, w.Body)
	}
	var resolved assistantwire.CheckpointForkResolveResponse
	_ = json.Unmarshal(w.Body.Bytes(), &resolved)
	if resolved.Fork.State != assistantwire.CheckpointForkAdopted || resolved.Fork.Revision != 2 || string(resolved.LinkedTodoID) != "todo9" {
		t.Fatalf("resolved after restart = %+v", resolved)
	}
}

func TestConcurrentAdoptAndDiscardDoNotDestroyAdoptedWork(t *testing.T) {
	h, n := fixture(t)
	register(t, h)
	entered := make(chan struct{})
	gate := make(chan struct{})
	h.mu.Lock()
	h.linkEntered, h.linkGate = entered, gate
	h.mu.Unlock()
	w := do(t, h, assistantwire.RouteSessionCheckpointFork, http.MethodPost, "/api/v1/sessions/mac/s1/checkpoints/fork",
		map[string]string{"mid": "mac", "sid": "s1"}, `{"turn":1,"title":"keep me"}`, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("fork = %d %s", w.Code, w.Body)
	}
	var created assistantwire.CheckpointForkResponse
	_ = json.Unmarshal(w.Body.Bytes(), &created)
	candidate := string(created.Fork.CandidateSessionID)
	handler := h.Route(assistantwire.RouteSessionCheckpointForkResolve)
	adoptResult := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		r := httptest.NewRequest(http.MethodPost, "/api/v1/sessions/mac/"+candidate+"/checkpoints/fork/resolve",
			strings.NewReader(`{"action":"adopt","parent_todo_id":"todo1"}`))
		r.SetPathValue("mid", "mac")
		r.SetPathValue("sid", candidate)
		rec := httptest.NewRecorder()
		handler(rec, r)
		adoptResult <- rec
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("adopt never reached the to-do link")
	}
	// While adopt holds the resolution claim, discard must not stop or remove the candidate's work.
	w = do(t, h, assistantwire.RouteSessionCheckpointForkResolve, http.MethodPost,
		"/api/v1/sessions/mac/"+candidate+"/checkpoints/fork/resolve",
		map[string]string{"mid": "mac", "sid": candidate}, `{"action":"discard"}`, nil)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "checkpoint_fork_conflict") {
		t.Fatalf("concurrent discard = %d %s, want conflict", w.Code, w.Body)
	}
	if stops := n.callsOf(assistantwire.DeviceSessionStop); len(stops) != 0 {
		t.Fatalf("concurrent discard stopped the candidate: %+v", stops)
	}
	if discards := n.callsOf(assistantwire.DeviceCheckpointDiscard); len(discards) != 0 {
		t.Fatalf("concurrent discard removed the adopted worktree: %+v", discards)
	}
	close(gate)
	w = <-adoptResult
	if w.Code != http.StatusOK {
		t.Fatalf("adopt = %d %s", w.Code, w.Body)
	}
	var resolved assistantwire.CheckpointForkResolveResponse
	_ = json.Unmarshal(w.Body.Bytes(), &resolved)
	if resolved.Fork.State != assistantwire.CheckpointForkAdopted || string(resolved.Fork.ParentTodoID) != "todo1" {
		t.Fatalf("adopt result = %+v", resolved)
	}
	if stops := n.callsOf(assistantwire.DeviceSessionStop); len(stops) != 0 {
		t.Fatalf("candidate was stopped: %+v", stops)
	}
	if discards := n.callsOf(assistantwire.DeviceCheckpointDiscard); len(discards) != 0 {
		t.Fatalf("candidate worktree was discarded: %+v", discards)
	}
}

func TestConcurrentDiscardAndAdoptDoNotAdoptDiscardedWork(t *testing.T) {
	h, n := fixture(t)
	register(t, h)
	w := do(t, h, assistantwire.RouteSessionCheckpointFork, http.MethodPost, "/api/v1/sessions/mac/s1/checkpoints/fork",
		map[string]string{"mid": "mac", "sid": "s1"}, `{"turn":1,"title":"drop me"}`, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("fork = %d %s", w.Code, w.Body)
	}
	var created assistantwire.CheckpointForkResponse
	_ = json.Unmarshal(w.Body.Bytes(), &created)
	candidate := string(created.Fork.CandidateSessionID)
	entered := make(chan struct{})
	gate := make(chan struct{})
	n.mu.Lock()
	n.discardEntered, n.discardGate = entered, gate
	n.mu.Unlock()
	handler := h.Route(assistantwire.RouteSessionCheckpointForkResolve)
	discardResult := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		r := httptest.NewRequest(http.MethodPost, "/api/v1/sessions/mac/"+candidate+"/checkpoints/fork/resolve",
			strings.NewReader(`{"action":"discard"}`))
		r.SetPathValue("mid", "mac")
		r.SetPathValue("sid", candidate)
		rec := httptest.NewRecorder()
		handler(rec, r)
		discardResult <- rec
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("discard never reached the node worktree cleanup")
	}
	// While discard holds the resolution claim, adopt must fail without linking a to-do.
	w = do(t, h, assistantwire.RouteSessionCheckpointForkResolve, http.MethodPost,
		"/api/v1/sessions/mac/"+candidate+"/checkpoints/fork/resolve",
		map[string]string{"mid": "mac", "sid": candidate}, `{"action":"adopt","parent_todo_id":"todo1"}`, nil)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "checkpoint_fork_conflict") {
		t.Fatalf("concurrent adopt = %d %s, want conflict", w.Code, w.Body)
	}
	if len(h.linked) != 0 {
		t.Fatalf("concurrent adopt linked a to-do: %v", h.linked)
	}
	close(gate)
	w = <-discardResult
	if w.Code != http.StatusOK {
		t.Fatalf("discard = %d %s", w.Code, w.Body)
	}
	var resolved assistantwire.CheckpointForkResolveResponse
	_ = json.Unmarshal(w.Body.Bytes(), &resolved)
	if resolved.Fork.State != assistantwire.CheckpointForkDiscarded {
		t.Fatalf("discard result = %+v", resolved)
	}
	if len(n.callsOf(assistantwire.DeviceSessionStop)) != 1 || len(n.callsOf(assistantwire.DeviceCheckpointDiscard)) != 1 {
		t.Fatalf("discard side effects stops=%+v discards=%+v", n.callsOf(assistantwire.DeviceSessionStop), n.callsOf(assistantwire.DeviceCheckpointDiscard))
	}
}

func TestConcurrentForkIdempotencyReturnsWinnerSession(t *testing.T) {
	h, n := fixture(t)
	var barrier sync.WaitGroup
	barrier.Add(2)
	store := &durableStore{MemStore: &platformtest.MemStore{}, insertBarrier: &barrier}
	h.SetStore(store)
	register(t, h)
	handler := h.Route(assistantwire.RouteSessionCheckpointFork)
	results := make(chan *httptest.ResponseRecorder, 2)
	for i := 0; i < 2; i++ {
		go func() {
			r := httptest.NewRequest(http.MethodPost, "/api/v1/sessions/mac/s1/checkpoints/fork",
				strings.NewReader(`{"turn":1,"idempotency_key":"same-key"}`))
			r.SetPathValue("mid", "mac")
			r.SetPathValue("sid", "s1")
			rec := httptest.NewRecorder()
			handler(rec, r)
			results <- rec
		}()
	}
	var responses []assistantwire.CheckpointForkResponse
	for i := 0; i < 2; i++ {
		w := <-results
		if w.Code != http.StatusOK {
			t.Fatalf("concurrent fork = %d %s", w.Code, w.Body)
		}
		var resp assistantwire.CheckpointForkResponse
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		responses = append(responses, resp)
	}
	first, second := responses[0], responses[1]
	if first.Fork.ID != second.Fork.ID || first.Fork.CandidateSessionID != second.Fork.CandidateSessionID {
		t.Fatalf("concurrent idempotent forks returned different records: %+v vs %+v", first.Fork, second.Fork)
	}
	for _, resp := range responses {
		if resp.Session.SessionID != "" && resp.Session.SessionID != string(resp.Fork.CandidateSessionID) {
			t.Fatalf("response session %q does not match returned candidate %q", resp.Session.SessionID, resp.Fork.CandidateSessionID)
		}
	}
	winner := string(first.Fork.CandidateSessionID)
	stops := n.callsOf(assistantwire.DeviceSessionStop)
	if len(stops) != 1 || !strings.Contains(stops[0].Raw, "cand-") || strings.Contains(stops[0].Raw, `"`+winner+`"`) {
		t.Fatalf("lost candidate stops = %+v, winner = %s", stops, winner)
	}
	discards := n.callsOf(assistantwire.DeviceCheckpointDiscard)
	if len(discards) != 1 || strings.Contains(discards[0].Raw, first.Fork.WorktreePath) {
		t.Fatalf("lost candidate discards = %+v, winner worktree = %s", discards, first.Fork.WorktreePath)
	}
}
