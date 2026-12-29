package supervisequeue

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp/roundbind"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/prompts"
)

// Keep the existing slot and payload encodings: an earlier manager's
// reservation has to match even when the new one restarts during backoff.
func fingerprint(slot, payload []byte) (string, string) {
	sum := sha256.Sum256(payload)
	return string(slot), hex.EncodeToString(sum[:])
}

func SourceFingerprint(key string, parts ...string) (string, string) {
	slot, _ := json.Marshal(parts)
	return fingerprint(slot, []byte(key))
}

func EpisodeFingerprint(id, key string) (string, string) {
	slot, _ := json.Marshal(id)
	return fingerprint(slot, []byte(key))
}

func EventFingerprint(todo, kind, key string) (string, string) {
	slot, _ := json.Marshal([]string{todo, kind, key})
	return fingerprint(slot, slot)
}

// AgentFingerprint keeps the receiver in the slot for routed reports.
// Transferred reviews have independent slots even after a handoff back.
func AgentFingerprint(e prompts.SuperviseEntry, todo, machine, session, kind, report, to, recipient, detail, key, shell string, includeKey, keyOnly bool) (string, string) {
	if kind == "all_stopped" {
		return StopFingerprint(todo, to, key)
	}
	parts := []string{todo, machine, e.Machine, session, e.AgentID, kind, report}
	if kind == "review" && recipient != "" {
		parts = append(parts, recipient)
	} else if to != "" {
		parts = append(parts, to)
	}
	if kind != "idle" {
		shell = ""
	}
	return EntryFingerprint(parts, e, detail, key, shell, kind == "decide", includeKey, keyOnly)
}

// EntryFingerprint ignores elapsed time. A stopped group or another
// key-only notice remains the same event across rewordings.
func EntryFingerprint(parts []string, e prompts.SuperviseEntry, detail, key, shell string, decision, includeKey, keyOnly bool) (string, string) {
	slot, _ := json.Marshal(parts)
	text := e.Last
	if text == "" {
		text = detail
	}
	fields := []any{strings.Join(strings.Fields(text), " "), strings.Join(strings.Fields(e.Ask), " "), e.Said, e.Evidence, e.Step, e.Steps}
	if decision {
		fields = append(fields, strings.Join(strings.Fields(e.Recommend), " "))
	}
	if len(e.Asks) > 0 {
		fields = append(fields, e.Asks)
	}
	if includeKey {
		fields = append(fields, key)
	}
	if keyOnly {
		fields = []any{key}
	}
	if shell != "" {
		fields = []any{"stalled-shell", shell, e.Round}
	}
	payload, _ := json.Marshal(fields)
	return fingerprint(slot, payload)
}

func JobFingerprint(job, kind, to, key string, incident, reminder int) (string, string) {
	slot, _ := json.Marshal([]string{"bgjob", job, kind, to})
	payload, _ := json.Marshal([]any{key, incident, reminder})
	return fingerprint(slot, payload)
}

// Only explicit handovers add a recipient. Receipts from older managers
// still deduplicate ordinary observations for the same supervisor.
func ReviewFingerprint(todo, kind, key, recipient string) (string, string) {
	parts := []string{todo, kind, "external_pr"}
	if recipient != "" {
		parts = append(parts, recipient)
	}
	return SourceFingerprint(key, parts...)
}

// Earlier daily summaries omitted the task binding. Only the original
// three-part slot provides a safe fallback when pruning closed tasks.
func BoundTask(todo, slot string, permanent bool, summaryKind string) string {
	if todo == "" && permanent {
		var parts []string
		if json.Unmarshal([]byte(slot), &parts) == nil && len(parts) == 3 && parts[1] == summaryKind {
			return parts[0]
		}
	}
	return todo
}

// MatchIdleSlot recognizes the original agent slot and its optional
// recipient suffix, while preserving a reservation for a later stop.
func MatchIdleSlot(key, reserved, stretch, todo, machine, session, kind, report, to string) bool {
	var parts []string
	if json.Unmarshal([]byte(key), &parts) != nil || len(parts) < 7 || len(parts) > 8 || reserved != "" && reserved != stretch {
		return false
	}
	recipient := ""
	if len(parts) == 8 {
		recipient = parts[7]
	}
	return parts[0] == todo && parts[1] == machine && parts[3] == session && parts[5] == kind && parts[6] == report && recipient == to
}

type History[F comparable] struct {
	current  *map[string]F
	previous map[string]F
	store    roundbind.RoundStore
	judge    *roundbind.Judging
	key      string
	rev      int64
}

func LoadHistory[F comparable](ctx context.Context, store roundbind.RoundStore, judge *roundbind.Judging, key string, current *map[string]F) (*History[F], map[string]F, error) {
	h := &History[F]{current: current, store: store, judge: judge, key: key, previous: *current}
	if store != nil {
		var err error
		var persisted map[string]F
		var found bool
		h.rev, found, err = roundbind.ReadWhole(ctx, store, key, &persisted)
		if err != nil {
			return nil, nil, err
		}
		// Until the first write, the book can contain local receipts only.
		if found {
			h.previous = persisted
		}
	}
	if h.previous == nil {
		h.previous = map[string]F{}
	}
	*current = h.previous
	return h, maps.Clone(h.previous), nil
}

func (h *History[F]) Reserve(ctx context.Context, next map[string]F, logf func(string, ...any)) (func(), error) {
	if h.store != nil {
		if err := h.judge.WriteWhole(ctx, h.store, h.key, &h.rev, next); err != nil {
			return nil, err
		}
	}
	*h.current = next
	return func() {
		*h.current = h.previous
		err := h.judge.RollbackWhole(5*time.Second, h.store, h.key, h.rev, h.previous)
		if err != nil && !errors.Is(err, roundbind.ErrStale) && !h.judge.StoppedErr(err) {
			logf("supervise: could not release deduplication reservation: %v", err)
		}
	}, nil
}

func ChangeHistory[F comparable](ctx context.Context, store roundbind.RoundStore, judge *roundbind.Judging, key string, current *map[string]F, cached, confirmed bool, change func(map[string]F)) error {
	if cached && *current != nil {
		// Avoid a database read when the pruning pass finds nothing.
		check := maps.Clone(*current)
		change(check)
		if maps.Equal(check, *current) {
			return nil
		}
	}
	h, next, err := LoadHistory(ctx, store, judge, key, current)
	if err != nil {
		return err
	}
	change(next)
	if maps.Equal(next, h.previous) {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if store != nil {
		err = judge.WriteWhole(ctx, store, key, &h.rev, next)
	}
	if err == nil || confirmed {
		*current = next
	}
	return err
}

func PruneHistory[F any](next map[string]F, now time.Time, window, direction time.Duration, enabled bool, read func(F) (time.Time, bool)) {
	PruneDirectionFingerprints(next, now, direction, func(f F) time.Time { at, _ := read(f); return at })
	for key, seen := range next {
		at, permanent := read(seen)
		if strings.HasPrefix(key, DirectionDenoiseKeyPrefix) || permanent {
			continue
		}
		if enabled && window == 0 || window > 0 && now.Sub(at) >= window {
			delete(next, key)
		}
	}
}

// ToldTarget honors local history while the first write is pending.
func ToldTarget[F any](ctx context.Context, store roundbind.RoundStore, name string, history map[string]F, slot, hash, source, review, reviewHash, epoch string, sent time.Time, read func(F) (string, string, time.Time)) bool {
	if slot == source && review == "" {
		return false
	}
	if store != nil {
		var loaded map[string]F
		if found, err := store.Setting(ctx, name, &loaded); err == nil && found {
			history = loaded
		}
	}
	key, digest, at := read(history[slot])
	if epoch != "" {
		_, _, since := read(history[epoch])
		if at.Before(since) {
			return false
		}
	}
	if slot != source && key == "" && digest == hash && digest != "" {
		return true
	}
	if review == "" {
		return false
	}
	key, digest, at = read(history[review])
	return key == "" && (digest == reviewHash || !sent.IsZero() && at.After(sent))
}

// Duplicate permits retries only when a pending stretch names the
// reservation itself or a predecessor that has not yet been acknowledged.
func Duplicate(key, pending, reserved string, predecessors []string, undelivered, permanent, bound, enabled bool, now, seen time.Time, window time.Duration) bool {
	if permanent && reserved == "" {
		return true
	}
	if !permanent && !bound && (enabled && window == 0 || now.Sub(seen) >= window) {
		return false
	}
	return !undelivered || pending != key || reserved != key && !slices.Contains(predecessors, reserved)
}
