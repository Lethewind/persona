package autonomy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/externalsourcestore"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// CheckTrustAfter verifies that the live tasks.trust set still equals expectedAfter.
func CheckTrustAfter(have map[string]bool, expectedAfter []string) error {
	if !stringSlicesEqual(sortedStringSlice(have), expectedAfter) {
		return fmt.Errorf("%w: tasks.trust changed since audited write", ErrRollbackConflict)
	}
	return nil
}

// RestoreTrustSet verifies have matches expectedAfter and replaces its contents with restoreBefore.
func RestoreTrustSet(have map[string]bool, expectedAfter, restoreBefore []string) error {
	if err := CheckTrustAfter(have, expectedAfter); err != nil {
		return err
	}
	clear(have)
	for _, k := range restoreBefore {
		have[k] = true
	}
	return nil
}

// WatchRollbackStore is the narrow store surface needed to digest and revert watch_source writes.
type WatchRollbackStore interface {
	ExternalWatch(context.Context, w.ExternalWatchID) (w.ExternalWatch, bool, error)
	DeleteExternalWatch(context.Context, w.ExternalWatchID) error
	SetExternalWatchStatus(context.Context, w.ExternalWatchID, w.ExternalWatchStatus, time.Time) (w.ExternalWatch, error)
}

// DigestWatch computes a stable digest of a watch's user-configurable definition and status.
func DigestWatch(watch w.ExternalWatch) (string, error) {
	raw, err := json.Marshal(struct {
		ID              w.ExternalWatchID     `json:"id"`
		Title           string                `json:"title"`
		ExternalRef     w.ExternalRef         `json:"external_ref"`
		PreFilter       w.ExternalPreFilter   `json:"pre_filter"`
		OnMatch         w.ExternalWatchAction `json:"on_match"`
		OneShot         bool                  `json:"one_shot"`
		Instruction     string                `json:"instruction"`
		Status          w.ExternalWatchStatus `json:"status"`
		NewConversation bool                  `json:"new_conversation"`
		Space           string                `json:"space"`
	}{
		ID:              watch.ID,
		Title:           watch.Title,
		ExternalRef:     watch.ExternalRef,
		PreFilter:       watch.PreFilter,
		OnMatch:         watch.OnMatch,
		OneShot:         watch.OneShot,
		Instruction:     watch.Instruction,
		Status:          watch.Status,
		NewConversation: watch.NewConversation,
		Space:           watch.Space,
	})
	if err != nil {
		return "", err
	}
	return CanonicalDigest(raw)
}

// RollbackWatch reverts an autonomous watch_source create or resume after verifying expectedAfterDigest.
func RollbackWatch(ctx context.Context, st WatchRollbackStore, action, watchID, expectedAfterDigest string) error {
	if st == nil {
		return ErrRollbackUnavailable
	}
	id := w.ExternalWatchID(watchID)
	cur, found, err := st.ExternalWatch(ctx, id)
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("%w: watch %s no longer exists", ErrRollbackConflict, watchID)
	}
	curDigest, err := DigestWatch(cur)
	if err != nil {
		return err
	}
	if curDigest != expectedAfterDigest {
		return fmt.Errorf("%w: watch %s changed since audited action", ErrRollbackConflict, watchID)
	}
	switch action {
	case "create":
		return st.DeleteExternalWatch(ctx, id)
	case "resume":
		_, err := st.SetExternalWatchStatus(ctx, id, w.ExternalWatchPaused, time.Now().UTC())
		return err
	default:
		return ErrNotReversible
	}
}

// ExternalSourceRollbackStore is the narrow store surface needed to revert external_sources_write mutations.
type ExternalSourceRollbackStore interface {
	ExternalSourcePolicies(context.Context, []w.ExternalRef, w.ExternalBindingID) ([]w.ExternalScopedPolicy, *w.ExternalBinding, error)
	CreateExternalBinding(context.Context, w.ExternalBindingInput) (w.ExternalBinding, error)
	ChangeExternalBinding(context.Context, w.ExternalBinding, *w.ExternalBindingInput) error
	ChangeExternalSourcePolicy(context.Context, w.ExternalScopedPolicy, w.ExternalPolicy) error
}

// RollbackExternalSources reverts an autonomous external_sources_write mutation using CAS dirty-write checks.
func RollbackExternalSources(ctx context.Context, st ExternalSourceRollbackStore, action string, beforeRaw, afterRaw json.RawMessage, expectedAfterDigest string) error {
	if st == nil {
		return ErrRollbackUnavailable
	}
	if got, err := CanonicalDigest(afterRaw); err != nil || got != expectedAfterDigest {
		return fmt.Errorf("%w: external source rollback snapshot mismatch", ErrRollbackConflict)
	}
	switch action {
	case "set_policy":
		var before, after w.ExternalScopedPolicy
		if json.Unmarshal(beforeRaw, &before) != nil || json.Unmarshal(afterRaw, &after) != nil {
			return ErrNotReversible
		}
		err := st.ChangeExternalSourcePolicy(ctx, before, after.Policy)
		if errors.Is(err, externalsourcestore.ErrChangeStale) {
			return fmt.Errorf("%w: external source policy changed since audited action", ErrRollbackConflict)
		}
		return err
	case "create_binding":
		var after w.ExternalBinding
		if json.Unmarshal(afterRaw, &after) != nil || after.ID == "" {
			return ErrNotReversible
		}
		err := st.ChangeExternalBinding(ctx, after, nil)
		if errors.Is(err, externalsourcestore.ErrChangeStale) {
			return fmt.Errorf("%w: external source binding %s changed since audited action", ErrRollbackConflict, after.ID)
		}
		return err
	case "update_binding":
		var before, after w.ExternalBinding
		if json.Unmarshal(beforeRaw, &before) != nil || json.Unmarshal(afterRaw, &after) != nil || after.ID == "" {
			return ErrNotReversible
		}
		restore := before.ExternalBindingInput
		err := st.ChangeExternalBinding(ctx, after, &restore)
		if errors.Is(err, externalsourcestore.ErrChangeStale) {
			return fmt.Errorf("%w: external source binding %s changed since audited action", ErrRollbackConflict, after.ID)
		}
		return err
	case "delete_binding":
		var before w.ExternalBinding
		if json.Unmarshal(beforeRaw, &before) != nil {
			return ErrNotReversible
		}
		_, existing, err := st.ExternalSourcePolicies(ctx, []w.ExternalRef{}, before.ID)
		if err != nil {
			return err
		}
		if existing != nil {
			return fmt.Errorf("%w: external source binding %s already exists", ErrRollbackConflict, before.ID)
		}
		_, err = st.CreateExternalBinding(ctx, before.ExternalBindingInput)
		if errors.Is(err, externalsourcestore.ErrBindingExists) {
			return fmt.Errorf("%w: external source binding conflict during restore", ErrRollbackConflict)
		}
		return err
	default:
		return ErrNotReversible
	}
}

// RollbackSliceEntry removes the matching element from items after verifying its canonical digest matches expectedAfterDigest.
func RollbackSliceEntry[T any](items *[]T, match func(T) bool, kind, id, expectedAfterDigest string) error {
	idx := slices.IndexFunc(*items, match)
	if idx < 0 {
		return fmt.Errorf("%w: %s %s no longer exists", ErrRollbackConflict, kind, id)
	}
	got, err := MarshalCanonicalDigest((*items)[idx])
	if err != nil || got != expectedAfterDigest {
		return fmt.Errorf("%w: %s %s changed since audited action", ErrRollbackConflict, kind, id)
	}
	*items = slices.Delete(*items, idx, idx+1)
	return nil
}

// ParseMaxReworkRounds parses and validates a max_rework_rounds JSON payload against hardMax.
func ParseMaxReworkRounds(raw json.RawMessage, hardMax int) (int, error) {
	var n *int
	if err := json.Unmarshal(raw, &n); err != nil || n == nil || *n < 1 || *n > hardMax {
		return 0, i18n.Err("assistant-profile.bad_max_rework_rounds", i18n.Args{"max": hardMax})
	}
	return *n, nil
}

// EffectiveMaxReworkRounds clamps n to [1, hardMax] using defaultRounds when n <= 0.
func EffectiveMaxReworkRounds(n, defaultRounds, hardMax int) int {
	if n <= 0 {
		return defaultRounds
	}
	return min(n, hardMax)
}

// MaxReworkRoundsChange prepares validated metadata for changing assistant.max_rework_rounds.
func MaxReworkRoundsChange(raw json.RawMessage, before, hardMax int, key string, hasStore bool) (next int, unchanged bool, savedMsg string, cardFn func(i18n.Lang) string, err error) {
	next, err = ParseMaxReworkRounds(raw, hardMax)
	if err != nil {
		return 0, false, "", nil, err
	}
	if next == before {
		return next, true, key + " is unchanged", nil, nil
	}
	if !hasStore {
		return 0, false, "", nil, errors.New("no database on this manager")
	}
	savedMsg = fmt.Sprintf("%s is %d (hard safety cap %d) for subsequent task reviews", key, next, hardMax)
	cardFn = func(l i18n.Lang) string {
		return i18n.T(l, "assistant-settings_tool.change_max_rework_rounds", i18n.Args{"before": before, "after": next, "max": hardMax})
	}
	return next, false, savedMsg, cardFn, nil
}

// OrchestrationPolicyCard builds the confirmation card text for an assistant.orchestration_policy change.
func OrchestrationPolicyCard(before, policy string, retired bool) func(i18n.Lang) string {
	return func(l i18n.Lang) string {
		text := settings.OrchestrationPolicyCardText(l, before, policy)
		if retired {
			text += i18n.T(l, "assistant-settings_tool.model_led_retired_note")
		}
		return text
	}
}

// OrchestrationPolicyChange validates an assistant.orchestration_policy write and returns its normalized target,
// note, unchanged flag, and card renderer.
func OrchestrationPolicyChange(raw json.RawMessage, before, key string, hasStore bool) (policy, note string, unchanged bool, cardFn func(i18n.Lang) string, err error) {
	policy, err = settings.ValidateOrchestrationPolicyToolWrite(raw)
	if err != nil {
		return "", "", false, nil, err
	}
	retired := settings.OrchestrationPolicyNotice(raw) != ""
	if retired {
		note = settings.ModelLedRetiredToolNote
	}
	if policy == before {
		return policy, key + " is unchanged" + note, true, nil, nil
	}
	if !hasStore {
		return "", "", false, nil, errors.New("no database on this manager")
	}
	return policy, note, false, OrchestrationPolicyCard(before, policy, retired), nil
}

// AllowWaitBacklogHint checks and updates per-task and per-direction wait-state backlog hint cooldown maps.
func AllowWaitBacklogHint[T any](
	byTask, byDir *map[string]T,
	self, taskKey, verdict, digest string, active int, now time.Time,
	taskCooldown, dirCooldown time.Duration, maxEntries int,
	get func(T) (verdict, digest string, active int, at time.Time),
	makeStamp func() T,
) bool {
	if prev, ok := (*byTask)[taskKey]; ok {
		pv, pd, _, pat := get(prev)
		if (pv == verdict && now.Sub(pat) < taskCooldown) || (pd == digest && now.Sub(pat) < dirCooldown) {
			return false
		}
	}
	if prev, ok := (*byDir)[self]; ok {
		_, pd, pa, pat := get(prev)
		if pd == digest && pa == active && now.Sub(pat) < dirCooldown {
			return false
		}
	}
	if *byTask == nil {
		*byTask = map[string]T{}
	}
	if *byDir == nil {
		*byDir = map[string]T{}
	}
	stampAt := func(v T) time.Time { _, _, _, at := get(v); return at }
	PruneTimestampMap(*byTask, maxEntries, taskKey, now, taskCooldown, stampAt)
	PruneTimestampMap(*byDir, maxEntries, self, now, dirCooldown, stampAt)
	stamp := makeStamp()
	(*byTask)[taskKey], (*byDir)[self] = stamp, stamp
	return true
}
