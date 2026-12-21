package dispatchcontrol

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistant/todo/visual"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

func StartSnapshot(ctx context.Context, store any, c Config, todo, plan, kind string, locked bool, expected *db.TodoRun, read func(context.Context, string) (*db.TodoRun, error), profile func(context.Context) (*assistantwire.ModelProfile, error)) (Snapshot, error) {
	material, err := visual.ReadDecisionSnapshot(ctx, store, todo)
	if err != nil || material.Todo() == nil || material.Todo().DoneAt != nil || material.Revision() == "" || len(c.Projects) > 0 && !slices.Contains(c.Projects, material.Todo().Project) {
		return Snapshot{}, ErrRejected
	}
	run, err := read(ctx, todo)
	if err != nil || run == nil || expected == nil || *run != *expected {
		return Snapshot{}, ErrRejected
	}
	attempt := runID(*run)
	p, err := profile(ctx)
	return Initial(Snapshot{Todo: todo, Revision: Digest(plan, attempt, material.Revision(), kind), Requirements: material.Revision(), Attempt: attempt, Policy: "v1", Phase: "initial", Kind: kind, Signal: "none", Locked: locked || kind == "unknown" || kind == "research"}, c, p, err), nil
}

func runID(run db.TodoRun) string { return fmt.Sprintf("%d.%d", run.ReopenEpoch, run.RunEpoch) }

// RequestTarget reads only outbound arguments. Never trust a session's reported model.
func RequestTarget(ctx context.Context, store any, params map[string]any) *Receipt {
	st, ok := store.(SettingStore)
	if !ok || ctx.Err() != nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	var cfg struct {
		Enabled bool `json:"usage_task_outcomes"`
	}
	if found, err := st.Setting(ctx, settings.ProfileKey, &cfg); err != nil || !found || !cfg.Enabled || ctx.Err() != nil {
		return nil
	}
	model, _ := params["model"].(string)
	effort, _ := params["effort"].(string)
	return &Receipt{Model: model, Effort: effort}
}

// ResolveStartTarget resolves the dispatch receipt target for a start. A replay
// with a stored op id cannot prove the fresh arguments match the original, so
// it returns an empty (non-nil) receipt; no run/handoff means no target.
func ResolveStartTarget(ctx context.Context, store any, params map[string]any, hasRunOrHandoff bool, startOpID string) *Receipt {
	if !hasRunOrHandoff {
		return nil
	}
	target := RequestTarget(ctx, store, params)
	if target != nil && startOpID != "" {
		return &Receipt{}
	}
	return target
}

type bindingStore interface {
	ReadTodoRun(context.Context, string) (db.TodoRun, error)
	AddDispatchBinding(context.Context, string, db.TodoRun, db.WorkEvent, string, func(db.TodoAgentRow) map[string]any) error
}

func RecordStart(ctx context.Context, store any, todo, mid, sid, op, key string, run *db.TodoRun, want *Receipt) error {
	if run == nil || op == "" || want == nil {
		return nil
	}
	if key == "" {
		key = Digest("start", todo, op)
	}
	return record(ctx, store, todo, mid, sid, key, Digest("attempt", runID(*run), op), "start", *run, want)
}

// ReplacementRun freezes the generation before stopping the predecessor.
func ReplacementRun(ctx context.Context, store any, todo string, enabled bool) *db.TodoRun {
	st, ok := store.(bindingStore)
	if !ok || !enabled || RequestTarget(ctx, store, nil) == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	run, err := st.ReadTodoRun(ctx, todo)
	if err != nil {
		return nil
	}
	return &run
}

// RecordReplacement is reached only by the quality ladder's second next step.
// Owner handoffs, unknown delivery, and stale predecessor sessions supply no evidence.
func RecordReplacement(ctx context.Context, store any, todo, operation string, h *assistantwire.TodoContextHandoff, want *Receipt, run *db.TodoRun) error {
	if run == nil || want == nil || h == nil || h.DeliveryStatus != "accepted" || h.ID == "" || operation == "" || string(h.OperationID) != operation || string(h.TodoID) != todo || h.SourceSession == "" || h.SourceSession == h.TargetSession && h.SourceMachine == h.TargetMachine {
		return nil
	}
	key := Digest("quality_next", todo, operation)
	return record(ctx, store, todo, string(h.TargetMachine), string(h.TargetSession), key, Digest("attempt", todo, string(h.ID)), "quality_next", *run, want)
}

func record(ctx context.Context, store any, todo, mid, sid, key, attempt, kind string, run db.TodoRun, want *Receipt) error {
	st, ok := store.(bindingStore)
	if !ok || ctx.Err() != nil || todo == "" || mid == "" || sid == "" || RequestTarget(ctx, store, nil) == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	// A node start or send acknowledgement cannot attest to an upstream request.
	// Only a trusted host adapter may supply this exact action and attempt's exchange.
	var got Receipt
	var source string
	when := time.Now()
	requested := Receipt{Model: want.Model, Effort: want.Effort}
	if provider, ok := store.(interface {
		DispatchExchange(context.Context, string, string, string, string, string) (string, Receipt, string, time.Time, bool)
	}); ok {
		request, reply, origin, at, found := provider.DispatchExchange(ctx, todo, attempt, key, mid, sid)
		if found && request != "" && (origin == "header" || origin == "usage_event") && !at.IsZero() && !at.After(time.Now()) {
			requested.Request, got, source, when = request, reply, origin, at
		}
	}
	return st.AddDispatchBinding(ctx, todo, run, db.WorkEvent{MachineID: mid, SessionID: sid, Kind: "dispatch_binding"}, key, func(agent db.TodoAgentRow) map[string]any {
		detail, valid := Evidence(agent, todo, attempt, key, when, requested, got, source)
		if !valid {
			// Preserve the binding without attributing an exchange outside its interval.
			detail, _ = Evidence(agent, todo, attempt, key, time.Now(), Receipt{Model: want.Model, Effort: want.Effort}, Receipt{}, "")
		}
		if detail != nil {
			detail["action_kind"] = kind
		}
		return detail
	})
}

type retryIdentity struct{ todo, trigger string }
type retryDelivery struct {
	todo, key string
	run       db.TodoRun
}

// RetryContext only labels a first, identified quality failure for which
// the enabled ladder explicitly chose the ordinary send.
func RetryContext(ctx context.Context, store any, todo, action string, planErr error) context.Context {
	id, ok := ctx.Value(retryIdentity{}).(retryIdentity)
	st, has := store.(bindingStore)
	if !ok || !has || id.todo != todo || action != "retry" || planErr != nil || RequestTarget(ctx, store, nil) == nil {
		return ctx
	}
	read, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	run, err := st.ReadTodoRun(read, todo)
	if err != nil {
		return ctx
	}
	return context.WithValue(ctx, retryDelivery{}, retryDelivery{todo, Digest("quality_retry", todo, runID(run), id.trigger), run})
}

func RetrySent(ctx context.Context, store any, todo, mid, sid string) {
	r, ok := ctx.Value(retryDelivery{}).(retryDelivery)
	if !ok || r.todo != todo {
		return
	}
	// A resend to an existing session specifies no model or effort.
	_ = record(ctx, store, todo, mid, sid, r.key, Digest("attempt", r.key), "quality_retry", r.run, &Receipt{})
}
