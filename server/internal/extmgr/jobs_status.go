package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	w "github.com/nwverse/persona/server/internal/bgjobwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/extension/host"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

var (
	errJobUnsupported = errors.New("probe_unsupported")
	errJobRead        = errors.New("probe_error")
	errJobArgs        = errors.New("invalid_probe_args")
)

type jobProbes struct {
	gates   sync.Map
	once    sync.Once
	hints   chan w.JobHint
	mu      sync.Mutex
	buckets map[string]*hintBucket
}

type hintBucket struct {
	pending int
	next    time.Time
	keys    map[string]time.Time
}

func (p *jobProbes) channel() chan w.JobHint {
	p.once.Do(func() { p.hints = make(chan w.JobHint, 128) })
	return p.hints
}
func (h *Manager) JobHints() <-chan w.JobHint { return h.jobProbes.channel() }

// Return a queue slot when a hint leaves the channel, even if the job
// was removed or the manager cannot write. Cooldowns remain in force.
func (h *Manager) JobHintConsumed(id wireids.ExtensionID) {
	p := &h.jobProbes
	p.mu.Lock()
	defer p.mu.Unlock()
	if b := p.buckets[string(id)]; b != nil && b.pending > 0 {
		b.pending--
	}
}

// JobProviders lists extensions known to use job status: either they emitted
// jobs.changed or the manager has probed a registered line. Discovery thus
// avoids probing every installed extension.
func (h *Manager) JobProviders() []string {
	p := &h.jobProbes
	seen := map[string]bool{}
	p.mu.Lock()
	for id := range p.buckets {
		if id != "" {
			seen[id] = true
		}
	}
	p.mu.Unlock()
	p.gates.Range(func(key, _ any) bool {
		if id, ok := key.(string); ok && id != "" {
			seen[id] = true
		}
		return true
	})
	ids := make([]string, 0, len(seen))
	for id := range seen {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

func (p *jobProbes) changed(id string, data json.RawMessage) {
	var a w.JobsStatusParams
	if len(data) > 4096 || json.Unmarshal(data, &a) != nil || a.JobKey == "" || len(a.JobKey) > 128 || strings.TrimSpace(a.JobKey) != a.JobKey || strings.ContainsAny(a.JobKey, "|\r\n\x00") {
		return
	}
	hint := w.JobHint{ExtensionID: wireids.ExtensionID(id), JobKey: a.JobKey}
	ch := p.channel()
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.buckets == nil {
		p.buckets = make(map[string]*hintBucket)
	}
	now := time.Now()
	b := p.buckets[id]
	if b == nil {
		b = &hintBucket{keys: make(map[string]time.Time)}
		p.buckets[id] = b
	}
	if b.pending >= 16 || now.Before(b.next) || now.Before(b.keys[a.JobKey]) {
		return
	}
	for key, until := range b.keys {
		if !now.Before(until) {
			delete(b.keys, key)
		}
	}

	select {
	case ch <- hint:
		b.pending++
		b.next = now.Add(time.Second)
		b.keys[a.JobKey] = now.Add(5 * time.Second)
	default:
	}
}

// A backoff is evidence of a failed read, never of a disabled provider.
type jobBackoff struct{ until time.Time }

func (b jobBackoff) Error() string         { return "probe_backoff" }
func (b jobBackoff) RetryAfter() time.Time { return b.until }

type jobGate struct {
	busy     chan struct{}
	schemas  statusSchemas
	timeouts int
	until    time.Time
}

func (g *jobGate) run(parent context.Context, read func(context.Context) (w.JobSnapshot, error)) (w.JobSnapshot, error) {
	ctx, cancel := context.WithTimeout(parent, 8*time.Second)
	defer cancel()
	select {
	case g.busy <- struct{}{}:
		defer func() { <-g.busy }()
	case <-ctx.Done():
		return w.JobSnapshot{}, errJobRead
	}
	if ctx.Err() != nil {
		return w.JobSnapshot{}, errJobRead
	}
	if time.Now().Before(g.until) {
		return w.JobSnapshot{}, jobBackoff{g.until}
	}
	// Proc strikes only when its own timer fires before the caller's deadline.
	s, err := read(host.WithCallTimeout(ctx, 15*time.Second))
	if parent.Err() != nil {
		return w.JobSnapshot{}, parent.Err()
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) {
		g.timeouts++
		if g.timeouts >= 3 {
			g.until = time.Now().Add(10 * time.Minute)
			g.timeouts = 0
			return w.JobSnapshot{}, jobBackoff{g.until}
		}
		return w.JobSnapshot{}, errJobRead
	}
	g.timeouts = 0
	if errors.Is(err, host.ErrNotRunning) {
		return w.UnavailableSnapshot("extension_unavailable"), nil
	}
	var re *rpc.Error
	if errors.As(err, &re) && re.Code == wire.ErrorCodeUnknownMethod {
		return w.JobSnapshot{}, errJobUnsupported
	}
	if err != nil && !errors.Is(err, errJobUnsupported) && !errors.Is(err, errJobArgs) {
		return w.JobSnapshot{}, errJobRead
	}
	return s, err
}

func (h *Manager) ProbeJob(ctx context.Context, id string, spec w.ProbeSpec) (w.JobSnapshot, error) {
	if spec.Tool != "" {
		if _, _, marked := connector.ToolCallScopeOf(ctx); !marked || !h.extensionCallAllowed(ctx, true) {
			return w.JobSnapshot{}, errJobUnsupported
		}
	}
	var result w.JobsStatusResult
	return h.probe(ctx, id, spec, &result)
}

// ProbeJobs reads the whole extension once for a group of due RPC jobs.
func (h *Manager) ProbeJobs(ctx context.Context, id string) (w.JobsStatusResult, error) {
	var result w.JobsStatusResult
	s, err := h.probe(ctx, id, w.ProbeSpec{}, &result)
	if err == nil && s.State == w.StateUnavailable {
		result.Jobs = []w.JobSnapshot{s}
	}
	return result, err
}

func (h *Manager) probe(ctx context.Context, id string, spec w.ProbeSpec, result *w.JobsStatusResult) (w.JobSnapshot, error) {
	if h.extensions == nil || h.extensions.reg == nil {
		return w.UnavailableSnapshot("extension_unavailable"), nil
	}
	p := h.extensions.reg.SnapshotExact(id)
	if p == nil {
		return w.UnavailableSnapshot("extension_missing"), nil
	}
	if !p.Record.Enabled {
		return w.UnavailableSnapshot("intentional_stop"), nil
	}
	if p.Problem != "" {
		return w.UnavailableSnapshot("extension_problem"), nil
	}
	if p.Manifest == nil {
		return w.UnavailableSnapshot("extension_unavailable"), nil
	}
	v, _ := h.jobProbes.gates.LoadOrStore(id, &jobGate{busy: make(chan struct{}, 1)})
	g := v.(*jobGate)
	return g.run(ctx, func(ctx context.Context) (w.JobSnapshot, error) {
		hp := h.extensions.runtimeAt(id)
		if hp == nil || hp.proc == nil || !hp.recordUpdatedAt.Equal(p.Record.UpdatedAt) || !hp.proc.Ready() && !hp.proc.Spec().OnCall || !sameExtensionRevision(h.extensions.reg.SnapshotExact(id), p) {
			return w.UnavailableSnapshot("extension_unavailable"), nil
		}
		if spec.Tool != "" {
			t, ok := h.offered(ctx, spec.Tool, true)
			if !ok || !sameExtensionRevision(t.ext, p) {
				return w.JobSnapshot{}, errJobUnsupported
			}
			return g.schemas.statusTool(ctx, t, spec, hp.proc.Call)
		}
		return jobStatus(ctx, spec.JobKey, hp.proc.Call, result)
	})
}

type statusCall func(context.Context, string, any, any) error

func jobStatus(ctx context.Context, key string, call statusCall, result *w.JobsStatusResult) (w.JobSnapshot, error) {
	var raw json.RawMessage
	if err := call(ctx, "jobs.status", w.JobsStatusParams{JobKey: key}, &raw); err != nil {
		return w.JobSnapshot{}, err
	}
	var envelope map[string]json.RawMessage
	if json.Unmarshal(raw, &envelope) != nil {
		return w.JobSnapshot{}, errJobRead
	}
	items := []json.RawMessage{raw}
	jobs, batch := envelope["jobs"]
	if batch && json.Unmarshal(jobs, &items) != nil {
		return w.JobSnapshot{}, errJobRead
	}
	// Decode each entry independently: an invalid timestamp in one job
	// must not invalidate the other observations in a batch.
	for _, item := range items {
		var s w.JobSnapshot
		if json.Unmarshal(item, &s) != nil {
			continue
		}
		if !batch && s.JobKey == "" {
			s.JobKey = key
		}
		if s.JobKey == "" || key != "" && s.JobKey != key {
			continue
		}
		s, err := w.CheckedSnapshot(s, errJobRead)
		if err != nil {
			continue
		}
		if key != "" {
			return s, nil
		}
		result.Jobs = append(result.Jobs, s)
	}
	if len(result.Jobs) == 0 {
		return w.JobSnapshot{}, errJobRead
	}
	return w.JobSnapshot{}, nil
}

// Call the read protocol directly. Never issue a review ticket or route
// through general tool dispatch, even if a contribution changes access.
func (cache *statusSchemas) statusTool(ctx context.Context, t offeredTool, spec w.ProbeSpec, call statusCall) (w.JobSnapshot, error) {
	if t.item.Access != wire.MCPToolAccessRead || string(t.item.ID) != spec.Tool || !strings.HasSuffix(spec.Tool, "_status") {
		return w.JobSnapshot{}, errJobUnsupported
	}
	args := spec.Args
	if args == nil {
		args = wire.MCPToolArguments("{}")
	}
	if !cache.validStatusArgs(t, args) {
		return w.JobSnapshot{}, errJobArgs
	}
	params := wire.MCPToolCallParams{Contribution: t.item.ID, Args: args}
	var out wire.MCPToolCallResult
	if err := call(ctx, extwire.MCPToolsCallMethod, params, &out); err != nil {
		return w.JobSnapshot{}, err
	}
	var s w.JobSnapshot
	if len(out.Text) > 64<<10 || json.Unmarshal([]byte(out.Text), &s) != nil || s.JobKey != "" && s.JobKey != spec.JobKey {
		return w.JobSnapshot{}, errJobRead
	}
	s.JobKey = spec.JobKey
	return w.CheckedSnapshot(s, errJobRead)
}
