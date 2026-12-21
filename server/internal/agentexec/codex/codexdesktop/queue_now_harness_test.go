package codexdesktop

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// queueNowHarness is the node-free twin of the node root's remoteFixture +
// remoteTestNode wiring for the Send-now / queue-edit decision suites moved
// from codex_queue_review_test.go and codex_queue_edit_test.go (#33387,
// W10-1a3). It scripts thread/queue wire responses directly through the core
// Remote port, so the same Driver state machine is exercised without Node.

type queueWireCall struct {
	method string
	params map[string]any
}

type queueFakeRemote struct {
	mu         sync.Mutex
	calls      []queueWireCall
	responses  map[string]func(params map[string]any) (any, error)
	turnState  func(ctx context.Context, id string) (string, bool, bool)
	threadView *ThreadInfo
	applyStart []string
}

func (r *queueFakeRemote) WireCall(_ context.Context, method string, params any, out any) error {
	r.mu.Lock()
	p, _ := params.(map[string]any)
	if p == nil && params != nil {
		// The driver sends typed params structs; normalize to the wire map the
		// scripted handlers assert on.
		b, _ := json.Marshal(params)
		_ = json.Unmarshal(b, &p)
	}
	r.calls = append(r.calls, queueWireCall{method: method, params: p})
	h := r.responses[method]
	r.mu.Unlock()
	if h == nil {
		// Unknown methods answer an empty success like the node fixture's
		// default fallback; tests that care install a handler.
		if out != nil {
			return json.Unmarshal([]byte(`{}`), out)
		}
		return nil
	}
	resp, err := h(p)
	if err != nil {
		return err
	}
	if out != nil && resp != nil {
		b, _ := json.Marshal(resp)
		return json.Unmarshal(b, out)
	}
	return nil
}

func (r *queueFakeRemote) HasWire() bool            { return true }
func (r *queueFakeRemote) Context() context.Context { return context.Background() }
func (r *queueFakeRemote) SpecHome() string         { return "home" }
func (r *queueFakeRemote) ThreadView(string) (ThreadInfo, bool) {
	if r.threadView != nil {
		return *r.threadView, true
	}
	return ThreadInfo{}, false
}
func (r *queueFakeRemote) TurnState(ctx context.Context, id string) (string, bool, bool) {
	if r.turnState != nil {
		return r.turnState(ctx, id)
	}
	return "", false, false
}
func (r *queueFakeRemote) ApplyQueueStart(threadID, turnID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.applyStart = append(r.applyStart, threadID+":"+turnID)
}

func (r *queueFakeRemote) count(method string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, c := range r.calls {
		if c.method == method {
			n++
		}
	}
	return n
}

type queueFakeHost struct {
	Host
	remote Remote
	thread ThreadInfo
	row    proto.Session
	rowOK  bool
}

func (h *queueFakeHost) Owner(string) (Remote, ThreadInfo, error) {
	return h.remote, h.thread, nil
}
func (h *queueFakeHost) OwnerCtx(context.Context, string) (Remote, ThreadInfo, error) {
	return h.remote, h.thread, nil
}
func (h *queueFakeHost) InputTurn(context.Context, string) (func(), error) {
	return func() {}, nil
}
func (h *queueFakeHost) LastCodexRow(string) (proto.Session, bool) { return h.row, h.rowOK }
func (h *queueFakeHost) NotifyCodex()                              {}
func (h *queueFakeHost) NotifySessionsSoon()                       {}
func (h *queueFakeHost) Logf(string, ...any)                       {}

type queueFakeCache struct {
	mu    sync.Mutex
	texts map[string][]string
	calls int
}

func newQueueFakeCache() *queueFakeCache { return &queueFakeCache{texts: map[string][]string{}} }
func (c *queueFakeCache) Remember(threadID string, texts []string, _ time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.texts[threadID] = append([]string(nil), texts...)
}
func (c *queueFakeCache) Append(string, string, time.Time, time.Duration) {}
func (c *queueFakeCache) Cached(threadID string, _ time.Time, _ time.Duration) ([]string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	t, ok := c.texts[threadID]
	return t, ok
}
func (c *queueFakeCache) Refresh(string, Remote, QueueSnapshotFunc, QueueAfterFunc) {
	c.mu.Lock()
	c.calls++
	c.mu.Unlock()
}

type queueFakeWithdrawals struct{}

func (queueFakeWithdrawals) NoteQueued(string, string, string, string, int, time.Time) {}
func (queueFakeWithdrawals) MarkConsumed(string, string, time.Time)                    {}
func (queueFakeWithdrawals) MarkWithdrawn(string, string, time.Time) bool              { return false }
func (queueFakeWithdrawals) DropTracking(string, string)                               {}
func (queueFakeWithdrawals) ObserveSnapshot(string, string, string, []string, int, bool, time.Time, time.Duration, func(string, string) bool) []Candidate {
	return nil
}
func (queueFakeWithdrawals) VerifyDeparture(Candidate, []time.Duration, func(string, string) (bool, bool, bool), func(Candidate) (bool, bool), func(string, string) bool, func(string, string)) {
}
func (queueFakeWithdrawals) MergeWithdrawn(string, map[string]time.Time, func(string, string) bool, time.Time) []wireids.ClientMsgID {
	return nil
}

func newQueueNowDriver(remote *queueFakeRemote, thread ThreadInfo) *Driver {
	h := &queueFakeHost{remote: remote, thread: thread}
	d := NewDriver(NewDeps(h, &sync.Mutex{}, "home", newQueueFakeCache(), queueFakeWithdrawals{}, nil, nil, nil, nil))
	return d
}

// queuedEntryFixture is the core twin of the node white-box fixture: one app-server queue entry.
func queuedEntryFixture(id, text string) map[string]any {
	return map[string]any{"id": id, "input": []map[string]any{{"type": "text", "text": text}}}
}
