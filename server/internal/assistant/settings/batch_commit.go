package settings

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/platform"
)

type batchRevisionStore interface {
	SettingsWithRevisions(context.Context, map[string]any) (map[string]int64, error)
	CompareSettingsRevisions(context.Context, map[string]int64, map[string]any) (map[string]int64, bool, error)
}

// BatchRows holds one dry run's private snapshot and replacements. Only rows
// read before validation can be written by the final compare-and-set.
type BatchRows struct {
	store        batchRevisionStore
	rows, values map[string]any
	expected     map[string]int64
	after        []func(context.Context)
	err          error
}

func (b *BatchRows) Writing(key string) bool {
	_, ok := b.values[key]
	return ok
}

func (b *BatchRows) Snapshot(key string) any { return b.rows[key] }

func (b *BatchRows) Put(key string, value any) {
	if _, guarded := b.expected[key]; !guarded {
		b.err = approval.ErrStale
		return
	}
	b.values[key] = value
}

// Replace binds a layout replacement to the row revision captured before validation.
func (b *BatchRows) Replace(key string, _ json.RawMessage, next json.RawMessage) error {
	b.Put(key, next)
	return b.err
}

func (b *BatchRows) AfterCommit(notify func(context.Context)) {
	if notify != nil {
		b.after = append(b.after, notify)
	}
}

// BatchWrites combines typed profile assignments with the independent rows.
// P is the editable profile and S its storage representation with unknown fields.
type BatchWrites[P, S any] struct {
	batch         BatchRows
	receipts      map[string]string
	profile       []func(*P) error
	notifyProfile bool
	fold          bool
	guard         func(map[string]any, func() error) error
}

type batchWritesKey struct{}

func BeginBatch[P, S any](ctx context.Context, req BatchRequest, st platform.Store, rows map[string]any, layoutKey func(context.Context) string, directions any, guard func(map[string]any, func() error) error) (context.Context, error) {
	if len(req.changes) == 1 && req.changes[0].key != UIPlacementsKey {
		return ctx, nil
	}
	for _, change := range req.changes {
		switch key := change.key; key {
		case trustSettingKey, "web.fonts.sans", "web.fonts.mono":
			rows[key] = new(json.RawMessage)
		case UIPlacementsKey:
			rows[layoutKey(ctx)] = new(json.RawMessage)
			rows[ProfileKey] = new(json.RawMessage)
		default:
			if strings.HasPrefix(key, "direction.") {
				rows[DirectionsKey] = directions
			}
			rows[ProfileKey] = new(json.RawMessage)
		}
	}
	b := &BatchWrites[P, S]{receipts: map[string]string{}, guard: guard}
	b.batch.rows, b.batch.values = rows, map[string]any{}
	if store, ok := st.(batchRevisionStore); ok {
		b.batch.store = store
		expected, err := store.SettingsWithRevisions(ctx, rows)
		if err != nil {
			return nil, err
		}
		b.batch.expected = expected
	}
	return context.WithValue(ctx, batchWritesKey{}, b), nil
}

func BatchFrom[P, S any](ctx context.Context) *BatchWrites[P, S] {
	b, _ := ctx.Value(batchWritesKey{}).(*BatchWrites[P, S])
	return b
}

// Stage defers unsupported-combination errors until the effective item count
// is known. A single effective edit can still use its original writer.
func (b *BatchWrites[P, S]) Stage(key string, stage func(*BatchRows) error, assign func(*P) error, applied string, after func(context.Context), menu bool) {
	if b == nil || b.batch.err != nil || b.batch.store == nil {
		return
	}
	if applied == "" {
		applied = "Saved " + key + "."
	}
	b.receipts[key] = applied
	switch {
	case stage != nil:
		if err := stage(&b.batch); err != nil {
			b.batch.err = err
		}
	case assign != nil:
		if key == "assistant.main_background_folded" && b.fold {
			b.batch.err = errors.New("conflicting background visibility changes")
			return
		}
		b.profile = append(b.profile, assign)
		b.notifyProfile = b.notifyProfile || !menu
		b.batch.AfterCommit(after)
	default:
		b.batch.err = fmt.Errorf("%s requires a separate settings call", key)
	}
}

func (b *BatchWrites[P, S]) Fold(assign func(*P) error) {
	if _, ok := b.receipts["assistant.main_background_folded"]; ok {
		b.batch.err = errors.New("conflicting background visibility changes")
		return
	}
	b.profile = append(b.profile, assign)
	b.notifyProfile, b.fold = true, true
}

func (b *BatchWrites[P, S]) Assign(p *P) error {
	for _, edit := range b.profile {
		if err := edit(p); err != nil {
			return err
		}
	}
	return nil
}

// Save participates in the normal profile writer, including its migration guards.
func (b *BatchWrites[P, S]) Save(ctx context.Context, w ProfileEdit, profile S) error {
	b.batch.Put(ProfileKey, profile)
	if b.batch.err != nil {
		return b.batch.err
	}
	if !Conditional(w.Store()) {
		return b.commit(ctx)
	}
	if w.Revision() != b.batch.expected[ProfileKey] {
		return approval.ErrStale
	}
	for k, rev := range b.batch.expected {
		if err := w.ExpectRevision(k, rev); err != nil {
			return err
		}
	}
	return b.guard(b.batch.values, func() error { return w.Put(ctx, b.batch.values) })
}

func (b *BatchWrites[P, S]) commit(ctx context.Context) error {
	return b.guard(b.batch.values, func() error {
		_, saved, err := b.batch.store.CompareSettingsRevisions(ctx, b.batch.expected, b.batch.values)
		if err == nil && !saved {
			return approval.ErrStale
		}
		return err
	})
}

func (b *BatchWrites[P, S]) Prepare(trust map[string]bool, saveProfile func(context.Context) error, changed func(context.Context)) (BatchCommit, error) {
	if b == nil || b.batch.store == nil {
		return nil, errors.New("batch changes require atomic settings storage")
	}
	if trust != nil {
		keys := slices.AppendSeq(make([]string, 0, len(trust)), maps.Keys(trust))
		slices.Sort(keys)
		b.batch.Put(trustSettingKey, keys)
	}
	if b.batch.err != nil {
		return nil, b.batch.err
	}
	// The approval only needs the guarded revisions and staged replacements.
	b.batch.rows = nil
	write := b.commit
	if len(b.profile) > 0 {
		write = saveProfile
	}
	return func(ctx context.Context) (map[string]string, error) {
		err := write(ctx)
		if errors.Is(err, ErrProfileConflict) {
			return nil, approval.ErrStale
		}
		if err != nil {
			return nil, err
		}
		for _, notify := range b.batch.after {
			notify(ctx)
		}
		if b.notifyProfile {
			changed(ctx)
		}
		return b.receipts, nil
	}, nil
}
