package convswitch

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

type batchStore interface {
	UpdateSetting(context.Context, string, func(json.RawMessage) (json.RawMessage, error)) (json.RawMessage, error)
}

// update is the only writer of the switch book. The row lock covers just the
// data merge. Publish the resulting snapshot to the caller only after commit.
func (c *Component) update(ctx context.Context, state *ConversationSwitchState, edit func(*ConversationSwitchState) (bool, error)) error {
	store, ok := c.host.Store().(batchStore)
	if !ok {
		return errors.New("conversation switches require atomic settings updates")
	}
	book := &c.conversationSwitches
	start := book.revision()
	var wrote bool
	var current ConversationSwitchState
	saved, err := store.UpdateSetting(ctx, conversationSwitchesKey, func(raw json.RawMessage) (json.RawMessage, error) {
		if len(raw) != 0 {
			if err := json.Unmarshal(raw, &current); err != nil {
				return nil, err
			}
		}
		changed, err := edit(&current)
		if err != nil || !changed {
			return nil, err
		}
		wrote = true
		return json.Marshal(current)
	})
	if err == nil {
		if wrote {
			// Continue from the stored copy. A record the edit added still holds its times as this process made
			// them (a monotonic reading, the local zone), and the next merge compares it with what the store decodes.
			var stored ConversationSwitchState
			if json.Unmarshal(saved, &stored) == nil {
				current = stored
			}
			book.remember(start, current, true)
		}
		*state = current
	}
	return err
}

// A cancellation can share the forward operation ID. The batch and the
// observed step distinguish them, including two visits to the same phase.
type itemStep struct {
	batch, operation string
	ref              assistantwire.SessionRef
	version          uint64
	outcome, phase   string
}

func (item ConversationSwitchItem) step(batch string) itemStep {
	return itemStep{batch, item.OperationID, item.operation().ref, item.Version, item.Outcome, item.Phase}
}

func (s ConversationSwitchState) batch(id string) *ConversationSwitchBatch {
	for i := range s.Batches {
		if s.Batches[i].ID == id {
			return &s.Batches[i]
		}
	}
	return nil
}

// Check only the conversations being admitted and the batch being restored.
// An unrelated batch can be added or make progress during planning.
func admissionCheck(state ConversationSwitchState, batch ConversationSwitchBatch) func(ConversationSwitchState) bool {
	refs := make(map[assistantwire.SessionRef]bool, len(batch.Items))
	ops := make(map[string]bool, len(batch.Items))
	for _, item := range batch.Items {
		if item.Outcome != Refused {
			refs[item.operation().ref] = true
			if item.OperationID != "" {
				ops[item.OperationID] = true
			}
		}
	}
	scope := func(s ConversationSwitchState) []itemStep {
		var steps []itemStep
		for _, b := range s.Batches {
			for _, item := range b.Items {
				if b.ID == batch.RestoreOf || refs[item.operation().ref] || ops[item.OperationID] {
					steps = append(steps, item.step(b.ID))
				}
			}
		}
		return steps
	}
	expected := scope(state)
	return func(current ConversationSwitchState) bool {
		return current.batch(batch.ID) == nil && slices.Equal(expected, scope(current))
	}
}

// Submit commits a plan before its first operation. If a competing
// writer changed its scope, the caller must plan again from a fresh snapshot.
func (c *Component) Submit(ctx context.Context, state *ConversationSwitchState, batch ConversationSwitchBatch) error {
	unchanged := admissionCheck(*state, batch)
	return c.update(ctx, state, func(current *ConversationSwitchState) (bool, error) {
		if !unchanged(*current) {
			return false, db.ErrConversationSwitchBusy
		}
		if batch.MachineFallback != nil {
			limit, window := c.conversationSwitches.machineFallbackRate.limits()
			recent := countRecentMachineFallbacks(*current, batch.CreatedAt, window)
			if recent >= limit {
				if machineFallbackRateObserve() {
					c.host.Logf("machine fallback rate limit (observe/commit): %d/%d in %s; allowing batch %s", recent, limit, window, batch.ID)
				} else {
					c.host.Logf("machine fallback rate limit (enforce/commit): %d/%d in %s; rejecting batch %s", recent, limit, window, batch.ID)
					return false, ErrMachineFallbackRateLimited
				}
			}
		}
		current.Batches = append(current.Batches, batch)
		return true, nil
	})
}

// Session steps and policies mutate a private copy, including
// pruning batches and updating the pointed-to policy records in place.
func (s ConversationSwitchState) workingCopy() ConversationSwitchState {
	s.Batches = slices.Clone(s.Batches)
	for i := range s.Batches {
		b := &s.Batches[i]
		if !ItemsSettled(b.Items) {
			b.Items = slices.Clone(b.Items)
		}
		if b.Fallback != nil {
			f := *b.Fallback
			b.Fallback = &f
		}
		if b.MachineFallback != nil {
			m := *b.MachineFallback
			b.MachineFallback = &m
		}
		if b.AutoFresh != nil {
			a := *b.AutoFresh
			b.AutoFresh = &a
		}
	}
	return s
}

// Refresh loads a fresh snapshot and advances it. Read-only previews do not
// change the wake schedule. A concurrent write publishes its own schedule.
func (c *Component) Refresh(ctx context.Context) (ConversationSwitchState, error) {
	book := &c.conversationSwitches
	start := book.revision()
	state, _, err := c.Load(ctx)
	if err == nil {
		err = c.Advance(ctx, &state)
	}
	if err == nil {
		book.remember(start, state, false)
	}
	return state, err
}

// Advance keeps all session and policy work outside UpdateSetting.
// Failed writes leave the durable queue available for receipt recovery.
func (c *Component) Advance(ctx context.Context, state *ConversationSwitchState) error {
	if len(state.Batches) == 0 {
		return nil
	}
	switches := c.host.ConversationSwitch()
	if switches == nil {
		return nil
	}
	next := state.workingCopy()
	changed := false
	for i := range next.Batches {
		batch := &next.Batches[i]
		for j := range batch.Items {
			if c.runConversationSwitchItem(ctx, switches, &next, batch, &batch.Items[j]) {
				changed = true
			}
		}
	}
	now := time.Now()
	for _, settle := range c.policies {
		if settle(ctx, &next, now) {
			changed = true
		}
	}
	if !changed {
		return nil
	}
	changes := progressEdit(*state, next)
	if len(changes.items) == 0 && len(changes.policies) == 0 {
		return nil
	}
	if err := c.update(ctx, state, changes.merge); err != nil {
		return err
	}
	for _, b := range changes.rotations {
		c.host.AutoFresh().Committed(b)
	}
	return nil
}

func samePolicy(a, b ConversationSwitchBatch) bool {
	return reflect.DeepEqual(a.Fallback, b.Fallback) && reflect.DeepEqual(a.MachineFallback, b.MachineFallback) &&
		reflect.DeepEqual(a.AutoFresh, b.AutoFresh)
}

// Automatic settlement depends on the items seen by the policy. A return
// and the forward batch's link to it must be committed together.
type policyChange struct {
	before, after *ConversationSwitchBatch
	restore       *ConversationSwitchBatch
	admit         func(ConversationSwitchState) bool
}

func (p policyChange) matches(b ConversationSwitchBatch) bool {
	return samePolicy(*p.before, b) && slices.EqualFunc(p.before.Items, b.Items, func(old, current ConversationSwitchItem) bool {
		return old.step(b.ID) == current.step(b.ID)
	})
}

type progress struct {
	rotations []ConversationSwitchBatch
	items     map[itemStep]ConversationSwitchItem
	policies  map[string]policyChange
}

// Advance preserves item order within a batch. Only the private working
// copy uses positions. The merge looks up each change by its original step.
func progressEdit(before, after ConversationSwitchState) progress {
	next := make(map[string]*ConversationSwitchBatch, len(after.Batches))
	for i := range after.Batches {
		b := &after.Batches[i]
		next[b.ID] = b
	}
	p := progress{items: make(map[itemStep]ConversationSwitchItem), policies: make(map[string]policyChange)}
	for i := range before.Batches {
		b := &before.Batches[i]
		n := next[b.ID]
		if n == nil {
			p.policies[b.ID] = policyChange{before: b}
			continue
		}
		if !samePolicy(*b, *n) {
			change := policyChange{before: b, after: n}
			if n.Fallback != nil && n.Fallback.RestoreBatch != "" {
				id := n.Fallback.RestoreBatch
				if restore := next[id]; restore != nil && before.batch(id) == nil {
					change.restore = restore
					change.admit = admissionCheck(before, *restore)
				}
			}
			p.policies[b.ID] = change
		}
		for j, old := range b.Items {
			if updated := n.Items[j]; old != updated && !reflect.DeepEqual(old, updated) {
				p.items[old.step(b.ID)] = updated
			}
		}
	}
	return p
}

func (p *progress) merge(current *ConversationSwitchState) (bool, error) {
	p.rotations = nil
	// Check linked changes before applying any results from this pass.
	var returns []ConversationSwitchBatch
	prune := make(map[string]bool)
	settle := make(map[string]*ConversationSwitchBatch)
	for _, b := range current.Batches {
		change, ok := p.policies[b.ID]
		if !ok || !change.matches(b) {
			continue
		}
		if change.after == nil {
			prune[b.ID] = true
			continue
		}
		if change.restore != nil {
			if !change.admit(*current) {
				continue
			}
			returns = append(returns, *change.restore)
		}
		settle[b.ID] = change.after
		if af := change.after.AutoFresh; af != nil && af.Settled && !b.AutoFresh.Settled {
			p.rotations = append(p.rotations, *change.after)
		}
	}
	// A concurrently submitted return still needs its original batch.
	for _, b := range current.Batches {
		if b.RestoreOf != "" && !prune[b.ID] {
			delete(prune, b.RestoreOf)
		}
	}
	if len(prune) > 0 {
		current.Batches = slices.DeleteFunc(current.Batches, func(b ConversationSwitchBatch) bool { return prune[b.ID] })
	}
	changed := len(prune) > 0 || len(settle) > 0
	for i := range current.Batches {
		b := &current.Batches[i]
		n := settle[b.ID]
		if n != nil {
			b.Fallback, b.MachineFallback, b.AutoFresh = n.Fallback, n.MachineFallback, n.AutoFresh
		}
		for j := range b.Items {
			item := &b.Items[j]
			updated, ok := p.items[item.step(b.ID)]
			if ok {
				*item = updated
				changed = true
			}
			if ok || n != nil {
				item.Version++
			}
		}
	}
	current.Batches = append(current.Batches, returns...)
	return changed, nil
}

// SummaryTarget captures the exact item before handoff generation starts.
func (c *Component) SummaryTarget(ctx context.Context, machine, id, operation string) itemStep {
	state, _, err := c.Load(ctx)
	if err == nil && operation != "" {
		for _, b := range state.Batches {
			for _, item := range b.Items {
				if !item.Cancel && item.Machine == machine && item.ConversationID == id && item.OperationID == operation && item.pending() {
					return item.step(b.ID)
				}
			}
		}
	}
	return itemStep{}
}

// RecordSummary cannot attach a late summary to a newer or settled step.
func (c *Component) RecordSummary(ctx context.Context, target itemStep, source proto.HandoffSummarySource, fallback string) {
	if target.operation == "" || source == "" && fallback == "" {
		return
	}
	var state ConversationSwitchState
	err := c.update(ctx, &state, func(current *ConversationSwitchState) (bool, error) {
		if b := current.batch(target.batch); b != nil {
			for i := range b.Items {
				item := &b.Items[i]
				if item.step(b.ID) == target && (item.SummarySource != source || item.SummaryFallback != fallback) {
					item.SummarySource, item.SummaryFallback = source, fallback
					item.Version++
					return true, nil
				}
			}
		}
		return false, nil
	})
	if err != nil {
		c.host.Logf("conversations_switch %s: record summary metadata: %v", target.operation, err)
	}
}
