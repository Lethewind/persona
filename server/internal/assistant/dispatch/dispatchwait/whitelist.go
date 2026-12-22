package dispatchwait

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// ReferencePolicy decides whether one trusted condition reference may be registered. The hub assembly builds it
// from its validated external-task registry (PR/CI/deploy/batch/background task objects the task is allowed to
// wait on). "Only register when the object is known and permission allows" is enforced here, not by the plugin.
type ReferencePolicy func(ctx context.Context, cond Condition) error

// Whitelist is an Authorizer backed by an explicit allowed-reference set plus an optional dynamic policy. A nil
// set with a nil policy denies everything, so a misconfigured hub fails closed.
type Whitelist struct {
	allowed map[string]struct{}
	policy  ReferencePolicy
}

// NewWhitelist builds an authorizer from exact "kind:reference" entries and an optional dynamic checker.
func NewWhitelist(entries []string, policy ReferencePolicy) *Whitelist {
	w := &Whitelist{allowed: make(map[string]struct{}, len(entries)), policy: policy}
	for _, e := range entries {
		e = strings.TrimSpace(e)
		if e != "" {
			w.allowed[e] = struct{}{}
		}
	}
	return w
}

// Authorize implements Authorizer.
func (w *Whitelist) Authorize(ctx context.Context, cond Condition) error {
	if w == nil {
		return fmt.Errorf("%w: no condition whitelist configured", ErrRejected)
	}
	key := cond.Kind + ":" + cond.Reference
	if _, ok := w.allowed[key]; ok {
		return nil
	}
	if w.policy != nil {
		if err := w.policy(ctx, cond); err == nil {
			return nil
		} else {
			return err
		}
	}
	return fmt.Errorf("%w: %s is not a known or permitted wait object", ErrRejected, key)
}

// AllowBackgroundTask is the whitelist key helper for the background-task completion adapter.
func AllowBackgroundTask(taskID string) string { return KindBackground + ":" + taskID }

// BackgroundEvent maps one registered background-task completion fact to the wait event. The hub calls this only
// for tasks it registered through Register with KindBackground. A terminal state (done/failed/cancelled) is the
// match target; the caller supplies the same stable state string as the registration target.
func BackgroundEvent(c BackgroundCompletion, now time.Time) Event {
	return Event{
		TodoID:        c.TodoID,
		Generation:    c.Generation,
		SourceEventID: c.SourceEventID,
		Now:           now,
		Observation: Observation{
			Condition: Condition{Kind: KindBackground, Reference: string(c.TaskID), Trigger: TriggerMatch, Target: c.State},
			Cursor:    c.Cursor,
			Value:     c.State,
			ReadAt:    now,
		},
	}
}
