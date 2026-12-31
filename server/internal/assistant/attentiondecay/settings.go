package attentiondecay

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

type settingUpdater interface {
	UpdateSetting(context.Context, string, func(json.RawMessage) (json.RawMessage, error)) (json.RawMessage, error)
}

// settingsStore keeps the outcome recorder's content-free facts in the
// assistant Postgres settings. Atomic updates are required for appends and pruning. Stats only reads.
type settingsStore struct{ store platform.Store }

// NewSettingsStore shares the manager's outcome window between recording and policy reads.
func NewSettingsStore(store platform.Store) Store {
	return settingsStore{store}
}

func (s settingsStore) Append(ctx context.Context, event assistantwire.AttentionDecayEvent) error {
	if !valid(event) {
		return errors.New("invalid attention decay fact")
	}
	updater, ok := s.store.(settingUpdater)
	if s.store == nil || !ok {
		return errors.New("attention decay event store does not support atomic updates")
	}
	_, err := updater.UpdateSetting(ctx, EventsSetting, func(raw json.RawMessage) (json.RawMessage, error) {
		events, err := DecodeEvents(raw)
		if err != nil {
			return nil, err
		}
		// Prune in the same atomic update so a concurrent append cannot resurrect expired facts.
		cutoff := event.At.Add(-Retention)
		events = slices.DeleteFunc(events, func(old assistantwire.AttentionDecayEvent) bool {
			return !valid(old) || old.At.Before(cutoff)
		})
		events = append(events, event)
		return json.Marshal(events)
	})
	return err
}

func (s settingsStore) Events(ctx context.Context, since, until time.Time) ([]assistantwire.AttentionDecayEvent, error) {
	if s.store == nil {
		return nil, errors.New("attention decay event store is unavailable")
	}
	var events []assistantwire.AttentionDecayEvent
	found, err := s.store.Setting(ctx, EventsSetting, &events)
	if err != nil || !found {
		return []assistantwire.AttentionDecayEvent{}, err
	}
	out := make([]assistantwire.AttentionDecayEvent, 0, len(events))
	for _, event := range events {
		if !event.At.Before(since) && !event.At.After(until) {
			out = append(out, event)
		}
	}
	return out, nil
}

func (s settingsStore) DeleteBefore(ctx context.Context, cutoff time.Time) (int64, error) {
	updater, ok := s.store.(settingUpdater)
	if s.store == nil || !ok {
		return 0, errors.New("attention decay event store does not support atomic updates")
	}
	var removed int64
	_, err := updater.UpdateSetting(ctx, EventsSetting, func(raw json.RawMessage) (json.RawMessage, error) {
		removed = 0
		events, err := DecodeEvents(raw)
		if err != nil {
			return nil, err
		}
		kept := events[:0]
		for _, event := range events {
			if event.At.Before(cutoff) {
				removed++
			} else {
				kept = append(kept, event)
			}
		}
		if removed == 0 {
			return nil, nil
		}
		return json.Marshal(kept)
	})
	if err != nil {
		return 0, err
	}
	return removed, nil
}

// DecodeEvents reads a settings row. An absent row starts an empty window.
func DecodeEvents(raw json.RawMessage) ([]assistantwire.AttentionDecayEvent, error) {
	if len(raw) == 0 {
		return []assistantwire.AttentionDecayEvent{}, nil
	}
	var events []assistantwire.AttentionDecayEvent
	if err := json.Unmarshal(raw, &events); err != nil {
		return nil, err
	}
	return events, nil
}
