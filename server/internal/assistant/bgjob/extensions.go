package bgjob

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"time"

	w "github.com/nwverse/persona/server/internal/bgjobwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/wireids"
)

type ExtensionProbes interface {
	ProbeJob(context.Context, string, w.ProbeSpec) (w.JobSnapshot, error)
	ProbeJobs(context.Context, string) (w.JobsStatusResult, error)
	JobHints() <-chan w.JobHint
	JobHintConsumed(wireids.ExtensionID)
}

// Binding publishes the current provider independently of Service startup.
// The loop reloads it at every tick, including after a late bind.
type Binding struct {
	current atomic.Pointer[ExtensionProbes]
}

func (b *Binding) Bind(provider any) {
	e, _ := provider.(ExtensionProbes)
	b.current.Store(&e)
}
func WithExtensions(h Host, history History, b *Binding) Module {
	return Module{host: h, history: history, extensions: b, rates: &rateTracker{}}
}
func (m Module) probes() ExtensionProbes {
	if m.extensions != nil {
		if p := m.extensions.current.Load(); p != nil {
			return *p
		}
	}
	return nil
}

func Parent(chain []string) string {
	if len(chain) == 0 {
		return ""
	}
	return chain[0]
}

func (m Module) drain(ctx context.Context, first w.JobHint, hints <-chan w.JobHint, e ExtensionProbes) {
	e.JobHintConsumed(first.ExtensionID)
	seen := map[w.JobHint]bool{first: true}
	for range 31 {
		select {
		case h := <-hints:
			e.JobHintConsumed(h.ExtensionID)
			seen[h] = true
		default:
			goto apply
		}
	}
apply:
	for h := range seen {
		m.wake(ctx, h)
	}
}

func (m Module) wake(ctx context.Context, h w.JobHint) {
	if !m.host.JobReady(ctx) {
		return
	}
	if st, ok := m.host.JobStore().(interface {
		WakeSupervisedJobs(context.Context, w.JobHint) error
	}); ok {
		if err := st.WakeSupervisedJobs(ctx, h); err != nil {
			m.host.Logf("background job hint: %v", err)
		}
	}
}
func validPart(v string) bool {
	return v != "" && len(v) <= 128 && strings.TrimSpace(v) == v && !strings.ContainsAny(v, "|\x00\r\n")
}
func (m Module) validateProbe(ctx context.Context, c w.Caller, a registration) error {
	p := a.Spec
	if p.HealthyRate != 0 {
		return errInvalid
	}
	switch a.Kind {
	case "builtin":
		if a.Target != "kb_history" || !validPart(p.Source) || p.Tool != "" || p.JobKey != "" || p.Args != nil {
			return errInvalid
		}
		return nil
	case "extension_rpc":
		if p.Tool != "" || p.Args != nil {
			return errInvalid
		}
	case "extension_read_tool":
		if !c.Main && !(c.MainSpace && (c.Leader || c.Background)) {
			return errDenied
		}
		if !validPart(p.Tool) || !strings.HasSuffix(p.Tool, "_status") || len(p.Args) > 2048 {
			return errInvalid
		}
	default:
		return errors.New("probe_unsupported")
	}
	e := m.probes()
	if e == nil {
		return errors.New("probe_unsupported")
	}
	if !validPart(a.Target) || !validPart(p.JobKey) || p.Source != "" {
		return errInvalid
	}
	if p.Tool != "" {
		ctx = connector.WithToolCallScope(ctx, c.Main || c.MainSpace, c.Guest)
	}
	s, err := e.ProbeJob(ctx, a.Target, p)
	if err != nil {
		return err
	}
	if s.State == w.StateUnavailable {
		return errors.New("unavailable")
	}
	return nil
}

// Cache both successes and failures for one scan. Confirmation reads use
// a second cache so an urgent observation is never its own confirmation.
type roundReads struct {
	provider ExtensionProbes
	counts   map[string]int
	results  map[readKey]batchResult
}
type readKey struct {
	target string
	retry  bool
}
type batchResult struct {
	result w.JobsStatusResult
	err    error
}

func newRoundReads(e ExtensionProbes, jobs []w.Job) *roundReads {
	r := &roundReads{provider: e, counts: map[string]int{}, results: map[readKey]batchResult{}}
	for _, j := range jobs {
		if j.Enabled && j.ProbeKind == "extension_rpc" && j.ObservedState != w.StateCompleted {
			r.counts[j.ProbeTarget]++
		}
	}
	return r
}
func (r *roundReads) read(ctx context.Context, j w.Job, retry bool) (w.JobSnapshot, error) {
	if j.ProbeKind == "extension_read_tool" {
		if j.ProbeSpec.Tool == "" {
			return w.JobSnapshot{}, errInvalid
		}
		return r.provider.ProbeJob(connector.WithToolCallScope(ctx, true, false), j.ProbeTarget, j.ProbeSpec)
	}
	if j.ProbeSpec.Tool != "" {
		return w.JobSnapshot{}, errInvalid
	}
	if r.counts[j.ProbeTarget] < 2 {
		return r.provider.ProbeJob(ctx, j.ProbeTarget, j.ProbeSpec)
	}
	key := readKey{j.ProbeTarget, retry}
	b, ok := r.results[key]
	if !ok {
		b.result, b.err = r.provider.ProbeJobs(ctx, j.ProbeTarget)
		r.results[key] = b
	}
	if b.err != nil {
		return w.JobSnapshot{}, b.err
	}
	s, ok := sample(b.result.Jobs, j.ProbeSpec.JobKey)
	if !ok {
		return w.JobSnapshot{}, errors.New("missing_job_snapshot")
	}
	return s, nil
}

func scheduleRetry(j *w.Job, until time.Time) {
	j.NextPollAt = until
	if j.IncidentOpenedAt == nil || j.EscalatedAt != nil {
		return
	}
	due := j.IncidentOpenedAt.Add(time.Duration(j.EscalateAfterSec) * time.Second)
	if j.AckUntil != nil && j.AckUntil.After(due) {
		due = *j.AckUntil
	}
	if due.After(j.UpdatedAt) && due.Before(until) {
		j.NextPollAt = due
	}
}
