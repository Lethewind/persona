package node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/engineport"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/transcript"
)

// This file pins the node-root side of the BotMux extraction (W8-2b-2, #33387). The host implementation and its
// deep protocol/cache/parse tests live in internal/modules/engines-extra/botmuxhost; the node package never imports
// that module (the core may not import a module), so the wiring tests drive a small in-package fake of the strong
// engineport.BotmuxHost port through the host registry and the package seams.

const (
	bmxCwd = "/tmp/bmxproj"
	bmxApp = "cli_test_app"
)

// sidD..sidG are shared with the herdr/hostorca/retire/panes fixtures; they used to live in the moved botmux test file.
const (
	sidD = "0d000000-0000-4000-8000-00000000000d"
	sidE = "0d000000-0000-4000-8000-00000000000e"
	sidF = "0d000000-0000-4000-8000-00000000000f"
	sidG = "0d000000-0000-4000-8000-000000000010"
)

const bmxOwner proto.BotmuxOwnerUnionID = "on_testowner0000000000000000000000"

// bmxPrompt is one Prompt call the fake recorded.
type bmxPrompt struct {
	pane host.PaneRef
	text string
}

// bmxStubHost is the node-side stand-in for the module's *botmuxhost.Host. It implements the full strong port and
// records the node wiring: owner hand-down, caps refresh, structured-turn reads and prompts.
type bmxStubHost struct {
	mu sync.Mutex

	agents    []host.Agent
	agentsErr error
	block     chan struct{} // Agents/Snapshot waits on it while non-nil (refresh-gating test)
	entered   chan struct{} // closed once the first blocked Snapshot/Agents enters
	enterOnce sync.Once
	observes  int

	promptErr error
	prompts   []bmxPrompt

	owner  proto.BotmuxOwnerUnionID
	notice proto.BotmuxExternalTriggerReason

	capsFor  []string
	turns    map[string][]transcript.BotmuxTurn
	cached   map[string][]transcript.BotmuxTurn
	async    int
	asyncSeq []string
}

var (
	_ engineport.BotmuxHost = (*bmxStubHost)(nil)
	_ host.ScreenDriver     = (*bmxStubHost)(nil)
	_ host.TextTyper        = (*bmxStubHost)(nil)
)

func (h *bmxStubHost) Kind() string { return host.Botmux }
func (h *bmxStubHost) Version(context.Context) string {
	return ""
}
func (h *bmxStubHost) PaneEnv() string { return botmuxPaneEnv }
func (h *bmxStubHost) PlainScreen() bool {
	return true
}
func (h *bmxStubHost) CanDriveScreen() bool { return false }
func (h *bmxStubHost) CanTypeText() bool    { return false }

func (h *bmxStubHost) Snapshot(ctx context.Context) (*host.Layout, error) {
	h.mu.Lock()
	agents := slices.Clone(h.agents)
	block := h.block
	entered := h.entered
	h.mu.Unlock()
	if entered != nil {
		h.enterOnce.Do(func() { close(entered) })
	}
	if block != nil {
		select {
		case <-block:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return &host.Layout{Agents: agents, Panes: slices.Clone(agents)}, nil
}

func (h *bmxStubHost) Agents(ctx context.Context) ([]host.Agent, error) {
	h.mu.Lock()
	h.observes++
	block := h.block
	err := h.agentsErr
	agents := slices.Clone(h.agents)
	entered := h.entered
	h.mu.Unlock()
	if entered != nil {
		h.enterOnce.Do(func() { close(entered) })
	}
	if block != nil {
		select {
		case <-block:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if err != nil {
		return nil, err
	}
	return agents, nil
}

func (h *bmxStubHost) Agent(_ context.Context, pane host.PaneRef) (*host.Agent, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for i := range h.agents {
		if host.ParsePane(h.agents[i].PaneID).ID == pane.ID {
			a := h.agents[i]
			return &a, nil
		}
	}
	return nil, fmt.Errorf("bmx stub: no session %s", pane.ID)
}

func (h *bmxStubHost) Read(context.Context, host.PaneRef, host.ReadOpts) (string, error) {
	return "", host.ErrUnsupported
}
func (h *bmxStubHost) SendText(context.Context, host.PaneRef, string) error {
	return host.ErrUnsupported
}
func (h *bmxStubHost) SendKeys(context.Context, host.PaneRef, ...string) error {
	return host.ErrUnsupported
}
func (h *bmxStubHost) PaneProcesses(context.Context, host.PaneRef) ([]int, error) {
	return nil, nil
}

func (h *bmxStubHost) Prompt(_ context.Context, pane host.PaneRef, text string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.prompts = append(h.prompts, bmxPrompt{pane: pane, text: text})
	return h.promptErr
}

func (h *bmxStubHost) SetOwner(id proto.BotmuxOwnerUnionID) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.owner = id
}
func (h *bmxStubHost) ownerValue() proto.BotmuxOwnerUnionID {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.owner
}
func (h *bmxStubHost) ExternalTriggerNotice() proto.BotmuxExternalTriggerReason {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.notice
}
func (h *bmxStubHost) RefreshCapsAsync(id string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.capsFor = append(h.capsFor, id)
}
func (h *bmxStubHost) CachedSessionTurns(id string) []transcript.BotmuxTurn {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.cached[id]
}
func (h *bmxStubHost) SessionTurns(_ context.Context, id string) ([]transcript.BotmuxTurn, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.turns[id], true
}
func (h *bmxStubHost) RefreshSessionTurnsAsync(_ context.Context, id string, onChange func([]transcript.BotmuxTurn)) {
	h.mu.Lock()
	h.async++
	h.asyncSeq = append(h.asyncSeq, id)
	prev := h.cached[id]
	h.mu.Unlock()
	if onChange != nil {
		onChange(prev)
	}
}

func (h *bmxStubHost) promptTexts() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]string, 0, len(h.prompts))
	for _, p := range h.prompts {
		out = append(out, p.text)
	}
	return out
}
func (h *bmxStubHost) caps() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.capsFor)
}

// bmxAgent builds the host.Agent the real botmuxhost's row.agent() would produce for one session, enough for node
// listing/send wiring. The raw JSON parsing itself is covered in botmuxhost's own tests.
func bmxAgent(id, agent string, status string) host.Agent {
	return host.Agent{
		Agent:        agent,
		Name:         "t-" + id[:8],
		Title:        "t-" + id[:8],
		Cwd:          bmxCwd,
		WorkspaceID:  workspacePrefixNode + bmxCwd,
		PaneID:       "botmux:" + id,
		AgentSession: &host.AgentSession{Kind: "id", Value: id},
		AgentStatus:  status,
	}
}

const workspacePrefixNode = "dir:"

// bmxBridgeNode is herdrNode plus a registered botmux stub and the submit grace the botmux send path expects.
func bmxBridgeNode(t *testing.T) (*Node, *bmxStubHost, *fakeHerdr, string) {
	t.Helper()
	n, fh, home := herdrNode(t)
	stub := &bmxStubHost{}
	n.hosts = host.NewRegistry(stub)
	withSubmitGrace(t, time.Millisecond)
	return n, stub, fh, home
}

// configureNode runs node.configure as the hub would (the generic helper the botmux cluster tests used to define).
func configureNode(t *testing.T, n *Node, params map[string]any) {
	t.Helper()
	if _, err := request(t, n, "node.configure", params); err != nil {
		t.Fatal(err)
	}
}

func bmxMustJSON(v any) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}

// bmxService is the node-side stand-in for the module's engineport.Botmux service. It implements the strong port as an
// interface (the production adapter in modules/all/node does the same), so the node tests never import the module.
type bmxService struct {
	findBin     string
	openHost    func(bin string, logf func(string, ...any)) engineport.BotmuxHost
	candidates  proto.BotmuxOwnerCandidates
	refusalKind func(error) (string, bool)
	daemonDown  func(error) (string, string, bool)
}

var _ engineport.Botmux = (*bmxService)(nil)

func (s *bmxService) FindBin() string { return s.findBin }

func (s *bmxService) OpenHost(bin string, logf func(string, ...any)) engineport.BotmuxHost {
	if s.openHost != nil {
		return s.openHost(bin, logf)
	}
	return nil
}

func (s *bmxService) OwnerCandidates() proto.BotmuxOwnerCandidates { return s.candidates }

func (s *bmxService) OwnerRefusalKind(err error) (string, bool) {
	if s.refusalKind != nil {
		return s.refusalKind(err)
	}
	return "", false
}

func (s *bmxService) DaemonDown(err error) (string, string, bool) {
	if s.daemonDown != nil {
		return s.daemonDown(err)
	}
	return "", "", false
}

func swapBotmuxSeams(t *testing.T, svc engineport.Botmux, ok bool) {
	t.Helper()
	oldSvc := botmuxServiceFor
	oldBin := botmuxBin
	oldNew := newBotmux
	botmuxServiceFor = func() (engineport.Botmux, bool) { return svc, ok }
	botmuxBin = func() string {
		if !ok || svc == nil {
			return ""
		}
		return svc.FindBin()
	}
	newBotmux = func(bin string, logf func(string, ...any)) host.Host {
		if !ok || svc == nil {
			return nil
		}
		return svc.OpenHost(bin, logf)
	}
	t.Cleanup(func() { botmuxServiceFor, botmuxBin, newBotmux = oldSvc, oldBin, oldNew })
}

// nodeHostsFor mounts botmux only when the switch wants it and the port supplies a binary and host.
func TestBotmuxNodeHostsForMounting(t *testing.T) {
	swapBotmuxSeams(t, &bmxService{
		findBin:  "/opt/botmux/bin/botmux",
		openHost: func(string, func(string, ...any)) engineport.BotmuxHost { return &bmxStubHost{} },
	}, true)

	hs := nodeHosts(proto.EngineHerdr, true, nil)
	if len(hs) != 3 || hs[0].Kind() != host.Herdr || hs[1].Kind() != host.Tmux || hs[2].Kind() != host.Botmux {
		t.Fatalf("with botmux: %d hosts, kinds %v", len(hs), hostKindsOf(hs))
	}
	if hs := nodeHosts(proto.EngineHerdr, false, nil); slices.ContainsFunc(hs, func(h host.Host) bool { return h.Kind() == host.Botmux }) {
		t.Fatalf("botmux not wanted: %v", hostKindsOf(hs))
	}

	// No module port (trimmed build / switch off): no botmux host, no error.
	swapBotmuxSeams(t, nil, false)
	hs = nodeHosts(proto.EngineHerdr, true, nil)
	if slices.ContainsFunc(hs, func(h host.Host) bool { return h.Kind() == host.Botmux }) {
		t.Fatalf("without the port botmux must not mount: %v", hostKindsOf(hs))
	}
}

func hostKindsOf(hs []host.Host) []string {
	out := make([]string, 0, len(hs))
	for _, h := range hs {
		out = append(out, h.Kind())
	}
	return out
}

// The owner-candidates RPC answers an empty list without the module/binary and delegates to the port when present.
func TestBotmuxOwnerCandidatesRPC(t *testing.T) {
	n, _ := testNode(t)

	// No port: empty candidate list, no error.
	swapBotmuxSeams(t, nil, false)
	got, err := request(t, n, proto.MethodBotmuxOwnerCandidates, map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	if list, ok := got["candidates"].([]any); !ok || len(list) != 0 {
		t.Fatalf("without module: %v", got)
	}

	// With the port: its scan is the answer.
	want := proto.BotmuxOwnerCandidates{Candidates: []proto.BotmuxOwnerCandidate{{UnionID: "on_solo", Bots: 1, Sole: 1}}}
	swapBotmuxSeams(t, &bmxService{
		findBin:    "/usr/local/bin/botmux",
		candidates: want,
	}, true)
	got, err = request(t, n, proto.MethodBotmuxOwnerCandidates, nil)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(got)
	if string(raw) != `{"candidates":[{"bots":1,"sole":1,"union_id":"on_solo"}]}` {
		t.Fatalf("with module: %s", raw)
	}
}

// node.configure hands the owner id to the registered host and to one registered later; an invalid id clears it.
func TestBotmuxOwnerConfigureSyncsHost(t *testing.T) {
	n, stub, _, _ := bmxBridgeNode(t)
	configureNode(t, n, map[string]any{"botmux_owner_union_id": " " + string(bmxOwner) + " "})
	if got := stub.ownerValue(); got != bmxOwner {
		t.Fatalf("owner = %q, want %q", got, bmxOwner)
	}
	// A configure without the key leaves the owner.
	configureNode(t, n, map[string]any{"botmux": true})
	if got := stub.ownerValue(); got != bmxOwner {
		t.Fatalf("a call without the key changed the owner to %q", got)
	}
	// A host made later receives the kept id.
	later := &bmxStubHost{}
	n.eng.mu.Lock()
	n.hosts.Set(later)
	n.syncBotmuxOwner()
	n.eng.mu.Unlock()
	if got := later.ownerValue(); got != bmxOwner {
		t.Fatalf("a new host got owner %q, want %q", got, bmxOwner)
	}
	// An invalid union id clears it.
	configureNode(t, n, map[string]any{"botmux_owner_union_id": "ou_not_a_union_id"})
	if got := later.ownerValue(); got != "" {
		t.Fatalf("an invalid id must clear the owner, got %q", got)
	}
}

// useBotmux registers and removes the host per the hub's word; botmuxPending holds lists until the word.
func TestBotmuxUseOffOnAndPending(t *testing.T) {
	n, _, _, _ := bmxBridgeNode(t)
	// Start with no botmux host and a seam factory that builds a stub.
	n.hosts = host.NewRegistry()
	swapBotmuxSeams(t, &bmxService{
		findBin:  "/opt/botmux/bin/botmux",
		openHost: func(string, func(string, ...any)) engineport.BotmuxHost { return &bmxStubHost{} },
	}, true)
	if !n.botmuxPending() {
		t.Fatal("botmux installed and the hub has not spoken: pending")
	}
	n.useBotmux(true, false)
	if n.botmuxHost() == nil {
		t.Fatal("on: no botmux host registered")
	}
	n.useBotmux(false, false)
	if n.botmuxHost() != nil {
		t.Fatal("off: botmux host still registered")
	}
	// After the hub spoke, a repeat with the same word is a no-op.
	n.useBotmux(true, false)
	if n.botmuxHost() == nil {
		t.Fatal("re-on: host missing")
	}
}

// Turning botmux off while a refresh is blocked inside its snapshot drops that refresh's answer: the session does not
// come back. The block channel makes the race deterministic (no polling sleep).
func TestBotmuxOffDuringARefreshDropsLateAnswer(t *testing.T) {
	n, stub, _, _ := bmxBridgeNode(t)
	stub.mu.Lock()
	stub.agents = []host.Agent{bmxAgent(sidA, "claude", proto.StatusIdle)}
	block := make(chan struct{})
	entered := make(chan struct{})
	stub.block = block
	stub.entered = entered
	stub.mu.Unlock()

	done := make(chan struct{})
	go func() {
		_ = n.refreshHosts(context.Background())
		close(done)
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the refresh never entered the botmux snapshot")
	}

	n.useBotmux(false, false)
	close(block)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the blocked refresh did not finish after release")
	}
	if _, ok := byID(listSessions(t, n))[sidA]; ok {
		t.Fatal("a refresh from before off brought botmux's session back")
	}
}

// A session list asks the host for its external-trigger notice and refreshes capabilities.
func TestBotmuxSessionNoticeAndCaps(t *testing.T) {
	n, stub, _, _ := bmxBridgeNode(t)
	stub.mu.Lock()
	stub.agents = []host.Agent{bmxAgent(sidA, "claude", proto.StatusIdle)}
	stub.notice = proto.BotmuxTriggerOwnerUnset
	stub.mu.Unlock()

	s := byID(listSessions(t, n))[sidA]
	if s.PaneID != "botmux:"+sidA || s.SpaceKind != host.Botmux || s.SpaceID != workspacePrefixNode+bmxCwd {
		t.Fatalf("botmux session not shaped: %+v", s)
	}
	if !s.BotmuxExternalTrigger() || s.BotmuxExternalTriggerReason() != proto.BotmuxTriggerOwnerUnset {
		t.Fatalf("external trigger not carried: %+v", s)
	}
	if caps := stub.caps(); !slices.Contains(caps, sidA) {
		t.Fatalf("caps refresh for %s not requested: %v", sidA, caps)
	}
}

// sendsafe maps the module's typed classifier codes to the localized not_delivered reasons.
func TestBotmuxDeliveryRefusalSeams(t *testing.T) {
	base := fmt.Errorf("%w: botmux refused", host.ErrNotDelivered)

	oldKind := botmuxOwnerRefusalKind
	botmuxOwnerRefusalKind = func(error) (string, bool) { return engineport.BotmuxCodeOwnerMismatch, true }
	t.Cleanup(func() { botmuxOwnerRefusalKind = oldKind })
	r := deliveryRefusal(base)
	var re *rpc.Error
	if !errors.As(r, &re) || re.Code != notDelivered {
		t.Fatalf("refusal = %v", r)
	}
	var data map[string]any
	_ = json.Unmarshal(re.Data, &data)
	if data["reason"] != botmuxOwnerMismatchReason {
		t.Fatalf("reason data = %v", data)
	}

	botmuxOwnerRefusalKind = func(error) (string, bool) { return "", false }
	oldDown := botmuxDaemonDown
	botmuxDaemonDown = func(error) (string, string, bool) { return "cli_test_app", "daemon offline", true }
	t.Cleanup(func() { botmuxDaemonDown = oldDown })
	if r := deliveryRefusal(base); r == nil {
		t.Fatal("daemon-down error must become a refusal")
	}
}

// botmuxIDsIn reads only the head of a rollout once and finds the botmux session ids, including escaped JSON.
func TestBotmuxIDsInReadsTheHeadOnce(t *testing.T) {
	root := filepath.Join(t.TempDir(), ".codex")
	p := bmxRollout(t, root, bmxThreadA, bmxCwd, sidA, time.Now())
	if got := botmuxIDsIn(p); !slices.Equal(got, []string{sidA}) {
		t.Fatalf("ids %v", got)
	}
	tail := `{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"UserMessage","content":[{"type":"text","text":"<session_id>` + sidB + `</session_id>"}]}}}` + "\n"
	fh, err := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fh.WriteString(tail); err != nil {
		t.Fatal(err)
	}
	if fh.Close(); err != nil {
		t.Fatal(err)
	}
	if got := botmuxIDsIn(p); !slices.Equal(got, []string{sidA}) {
		t.Fatalf("after a later prompt: %v", got)
	}
	big := bmxRollout(t, filepath.Join(t.TempDir(), ".codex"), bmxThreadB, bmxCwd, "", time.Now(),
		`{"type":"event_msg","payload":{"text":"`+strings.Repeat("y", botmuxHeadMax)+`"}}`, strings.TrimSpace(tail))
	if got := botmuxIDsIn(big); len(got) != 0 {
		t.Fatalf("an id past the head: %v", got)
	}
	escaped := bmxRollout(t, filepath.Join(t.TempDir(), ".codex"), bmxThreadE, bmxCwd, "", time.Now(),
		`{"type":"event_msg","payload":{"text":"<session_id>`+sidE+`</session_id>"}}`)
	if got := botmuxIDsIn(escaped); !slices.Equal(got, []string{sidE}) {
		t.Fatalf("escaped: %v", got)
	}
}

const (
	bmxThreadA = "0c000000-0000-4000-8000-00000000000a"
	bmxThreadB = "0c000000-0000-4000-8000-00000000000b"
	bmxThreadE = "0c000000-0000-4000-8000-00000000000e"
)

// bmxRollout writes a Codex/Traex rollout whose first prompt opens with botmux's session id.
func bmxRollout(t *testing.T, root, thread, cwd, botmuxID string, written time.Time, events ...string) string {
	t.Helper()
	day := time.Now()
	dir := filepath.Join(root, "sessions", day.Format("2006"), day.Format("01"), day.Format("02"))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	prompt := "hello"
	if botmuxID != "" {
		prompt = "<session_id>" + botmuxID + "</session_id>\n<user_message>do it</user_message>"
	}
	p, _ := json.Marshal(prompt)
	lines := []string{
		`{"timestamp":"2026-01-01T00:00:00Z","type":"session_meta","payload":{"id":"` + thread + `","cwd":"` + cwd + `","instructions":"` + strings.Repeat("x", 30<<10) + `"}}`,
		`{"timestamp":"2026-01-01T00:00:01Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"UserMessage","id":"u1","content":[{"type":"text","text":` + string(p) + `}]}}}`,
	}
	lines = append(lines, events...)
	path := filepath.Join(dir, "rollout-"+day.Format("2006-01-02T15-04-05")+"-"+thread+".jsonl")
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, written, written); err != nil {
		t.Fatal(err)
	}
	return path
}

// decorateBotmuxTurns is the node bridge to the shared transcript decorator; the wiring keeps its output.
func TestBotmuxBridgeDecorateAndChanged(t *testing.T) {
	items := []proto.Item{{Seq: 1, Kind: proto.KindText, Botmux: &proto.Botmux{Text: "old"}}}
	turns := []transcript.BotmuxTurn{{Seq: 1, Replies: []transcript.BotmuxTurnReply{{Text: "new"}}}}
	out := decorateBotmuxTurns(items, turns, "tid")
	if len(out) != 1 {
		t.Fatalf("decorate returned %d items", len(out))
	}

	before := []proto.Item{{Seq: 1, Botmux: &proto.Botmux{Text: "a"}}}
	after := []proto.Item{{Seq: 1, Botmux: &proto.Botmux{Text: "b"}}}
	if changed := botmuxChangedItems(before, after); len(changed) != 1 {
		t.Fatalf("changed = %d, want 1", len(changed))
	}
	if changed := botmuxChangedItems(before, before); changed != nil {
		t.Fatalf("unchanged must be nil, got %v", changed)
	}
}

// A non-BotMux session's items are never decorated even when a botmux host is registered (the bridge early-returns).
func TestBotmuxNonBotmuxSessionNotDecorated(t *testing.T) {
	ctx := context.Background()
	n, _, home := herdrNode(t)
	plainSID := "11111111-1111-4111-8111-111111111111"
	p := filepath.Join(home, ".claude", "projects", "proj", plainSID+".jsonl")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	lines := []string{
		`{"type":"user","uuid":"u1","timestamp":"2026-11-19T01:00:00Z","message":{"role":"user","content":"<user_message>\nhello from normal chat\n</user_message>"}}`,
		`{"type":"assistant","uuid":"a1","timestamp":"2026-11-19T01:00:01Z","message":{"role":"assistant","id":"m1","content":[{"type":"tool_use","id":"tu1","name":"Bash","input":{"command":"botmux send 'manual test'"}}]}}`,
		`{"type":"user","uuid":"r1","timestamp":"2026-11-19T01:00:02Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"tu1","content":"{\"ok\":true}"}]}}`,
	}
	if err := os.WriteFile(p, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	rawResp, err := n.handle(ctx, "session.items", bmxMustJSON(map[string]any{"session_id": plainSID, "limit": 50}))
	if err != nil {
		t.Fatalf("session.items: %v", err)
	}
	var page struct {
		Items []proto.Item `json:"items"`
	}
	b, _ := json.Marshal(rawResp)
	_ = json.Unmarshal(b, &page)
	if len(page.Items) != 3 {
		t.Fatalf("items = %d, want 3", len(page.Items))
	}
	for i, it := range page.Items {
		if it.Botmux != nil {
			t.Fatalf("non-BotMux session item[%d] must not be decorated: %+v", i, it.Botmux)
		}
	}
}

// A send to a botmux session routes through the registered port host's Prompt (no concrete type assertion). So does a
// steer (the assistant's agent_send), idle or working: botmux has no screen to read for it, nor Escape (#36072).
func TestBotmuxSendRoutesThroughPort(t *testing.T) {
	for _, c := range []struct {
		status string
		opts   sendOpts
	}{{proto.StatusIdle, sendOpts{}}, {proto.StatusIdle, sendOpts{Steer: true}}, {proto.StatusWorking, sendOpts{Steer: true}}} {
		n, stub, _, home := bmxBridgeNode(t)
		stub.mu.Lock()
		stub.agents = []host.Agent{bmxAgent(sidA, "claude", c.status)}
		stub.mu.Unlock()
		writeTranscript(t, home, bmxCwd, sidA, time.Now().Add(-time.Minute), `{"type":"user","message":{"role":"user","content":"hi"}}`)
		listSessions(t, n)
		if err := n.send(context.Background(), sidA, "继续", nil, c.opts); err != nil {
			t.Fatalf("%s steer=%v: %v", c.status, c.opts.Steer, err)
		}
		if got := stub.promptTexts(); !slices.Equal(got, []string{"继续"}) {
			t.Fatalf("%s steer=%v: prompts %v", c.status, c.opts.Steer, got)
		}
		// A send that must read the box still cannot: refused, its read's class said (#36072).
		if _, data := refusalOf(t, n.checkPaneFor(t.Context(), "botmux:"+sidA, "claude", sendOpts{readBox: true})); data["read_error"] != "unsupported" {
			t.Errorf("botmux read refusal %v, want read_error unsupported", data)
		}
	}
}
