package writerlease

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	// HandoverSettingKey is the manager settings key storing the versioned Class-C handover snapshot envelope.
	HandoverSettingKey = "assistant.handover"
	// HandoverFormatVersion is the current envelope format version for assistant.handover.
	HandoverFormatVersion = 1
	// EnvHotHandover gates full hot handover orchestration (defaults to off).
	EnvHotHandover = "PERSONA_MANAGER_HOT_HANDOVER"
	// HandoverMaxAge bounds the maximum age of a snapshot generation eligible for restore.
	HandoverMaxAge = 24 * time.Hour
	// HandoverMaxEnvelopeBytes bounds the serialized JSON envelope size stored in assistant.handover.
	HandoverMaxEnvelopeBytes = 4 << 20
)

// ErrHandoverCorrupt reports that no verified generation in assistant.handover passed SHA-256 validation.
var ErrHandoverCorrupt = errors.New("assistant handover snapshot corrupt or checksum mismatch")

// ErrHandoverOversized reports that the captured handover envelope exceeds HandoverMaxEnvelopeBytes.
var ErrHandoverOversized = errors.New("assistant handover snapshot exceeds maximum envelope size")

// HotHandoverEnabled reports whether PERSONA_MANAGER_HOT_HANDOVER is explicitly enabled (default false/off).
func HotHandoverEnabled() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(EnvHotHandover))) {
	case "1", "true", "on":
		return true
	default:
		return false
	}
}

// HandoverStore is the minimal settings store surface used to persist and load assistant.handover.
type HandoverStore interface {
	Setting(ctx context.Context, key string, out any) (bool, error)
	PutSetting(ctx context.Context, key string, v any) error
}

// HandoverParticipant captures and restores one subsystem's bounded Class-C in-memory state.
type HandoverParticipant interface {
	Name() string
	Snapshot(ctx context.Context) (version int, payload []byte, err error)
	Restore(ctx context.Context, version int, payload []byte) error
}

type funcParticipant struct {
	name    string
	snap    func(context.Context) (int, []byte, error)
	restore func(context.Context, int, []byte) error
}

func (f funcParticipant) Name() string { return f.name }
func (f funcParticipant) Snapshot(ctx context.Context) (int, []byte, error) {
	if f.snap == nil {
		return 1, nil, nil
	}
	return f.snap(ctx)
}
func (f funcParticipant) Restore(ctx context.Context, version int, payload []byte) error {
	if f.restore == nil {
		return nil
	}
	return f.restore(ctx, version, payload)
}

// NewParticipant wraps snapshot and restore callbacks as a named HandoverParticipant.
func NewParticipant(name string, snap func(context.Context) (int, []byte, error), restore func(context.Context, int, []byte) error) HandoverParticipant {
	return funcParticipant{name: name, snap: snap, restore: restore}
}

type handoverPart struct {
	Version int    `json:"version"`
	Payload []byte `json:"payload"`
}

type handoverGen struct {
	Format         int                     `json:"format"`
	Generation     int64                   `json:"generation"`
	FromEpoch      int64                   `json:"from_epoch,omitempty"`
	FromBuild      string                  `json:"from_build,omitempty"`
	CreatedAt      time.Time               `json:"created_at"`
	Confirmed      bool                    `json:"confirmed,omitempty"`
	RolledBack     bool                    `json:"rolled_back,omitempty"`
	SuccessorToken string                  `json:"successor_token,omitempty"`
	TakeBackToken  string                  `json:"takeback_token,omitempty"`
	Digest         string                  `json:"digest"`
	Participants   map[string]handoverPart `json:"participants,omitempty"`
}

type handoverEnvelope struct {
	Current  *handoverGen `json:"current,omitempty"`
	Previous *handoverGen `json:"previous,omitempty"`
}

type deferredCardReminder struct {
	reminded bool
	remindAt time.Time
	savedAt  time.Time
}

type deferredSuperviseMeta struct {
	batchTo    string
	batchUntil time.Time
	urgency    string
	savedAt    time.Time
}

const maxDeferredCardReminders = 1024

// HandoverRegistry coordinates registered Class-C HandoverParticipants, SHA-256 verification,
// previous-generation retention, and deferred card reminder/supervise metadata handoff across restarts.
type HandoverRegistry struct {
	initOnce      sync.Once
	mu            sync.RWMutex
	participants  map[string]HandoverParticipant
	reminders     map[string]deferredCardReminder
	superviseMeta map[string]deferredSuperviseMeta
}

// InitOnce runs fn at most once for r to lazily register participants on zero-value Services.
func (r *HandoverRegistry) InitOnce(fn func()) {
	if r == nil || fn == nil {
		return
	}
	r.initOnce.Do(fn)
}

// Register adds or replaces p in r by p.Name().
func (r *HandoverRegistry) Register(p HandoverParticipant) {
	if r == nil || p == nil || p.Name() == "" {
		return
	}
	r.mu.Lock()
	if r.participants == nil {
		r.participants = map[string]HandoverParticipant{}
	}
	r.participants[p.Name()] = p
	r.mu.Unlock()
}

// Names returns all registered participant names in deterministic sorted order.
func (r *HandoverRegistry) Names() []string {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	return slices.Sorted(maps.Keys(r.participants))
}

func (r *HandoverRegistry) snapshotParticipants() []HandoverParticipant {
	r.mu.RLock()
	defer r.mu.RUnlock()
	names := slices.Sorted(maps.Keys(r.participants))
	out := make([]HandoverParticipant, 0, len(names))
	for _, n := range names {
		out = append(out, r.participants[n])
	}
	return out
}

func computeHandoverDigest(g *handoverGen) string {
	h := sha256.New()
	fmt.Fprintf(h, "v=%d\ngen=%d\n", g.Format, g.Generation)
	for _, name := range slices.Sorted(maps.Keys(g.Participants)) {
		p := g.Participants[name]
		fmt.Fprintf(h, "p=%s\nv=%d\nl=%d\n", name, p.Version, len(p.Payload))
		h.Write(p.Payload)
		h.Write([]byte{'\n'})
	}
	return hex.EncodeToString(h.Sum(nil))
}

func verifyHandoverGen(g *handoverGen) bool {
	if g == nil || g.Format != HandoverFormatVersion || g.Generation <= 0 || g.Digest == "" {
		return false
	}
	return g.Digest == computeHandoverDigest(g)
}

func isJSONCorruptErr(err error) bool {
	var syn *json.SyntaxError
	var typ *json.UnmarshalTypeError
	return errors.As(err, &syn) || errors.As(err, &typ)
}

// CaptureAndSave captures all registered participants, computes a canonical SHA-256 digest, retains the
// latest verified previous generation in assistant.handover, enforces HandoverMaxEnvelopeBytes, and writes
// the updated envelope to store (self-healing corrupt JSON while returning store transport errors).
func (r *HandoverRegistry) CaptureAndSave(ctx context.Context, store HandoverStore, fromEpoch int64, fromBuild string, logf func(string, ...any)) (int64, error) {
	return r.CaptureAndSaveWithTokens(ctx, store, fromEpoch, fromBuild, "", "", logf)
}

// CaptureAndSaveWithTokens captures all registered participants together with optional one-time
// handover successor and takeback tokens for hot-handover adoption and automatic rollback.
func (r *HandoverRegistry) CaptureAndSaveWithTokens(ctx context.Context, store HandoverStore, fromEpoch int64, fromBuild, successorToken, takebackToken string, logf func(string, ...any)) (int64, error) {
	if r == nil || store == nil {
		return 0, nil
	}
	if logf == nil {
		logf = func(string, ...any) {}
	}
	var prevRaw json.RawMessage
	found, err := store.Setting(ctx, HandoverSettingKey, &prevRaw)
	if err != nil {
		if isJSONCorruptErr(err) {
			logf("handover snapshot previous envelope corrupt (%v); overwriting with fresh generation", err)
			found = false
		} else {
			return 0, fmt.Errorf("read previous handover snapshot: %w", err)
		}
	}
	var nextGen int64 = 1
	var prevGen *handoverGen
	if found && len(bytes.TrimSpace(prevRaw)) > 0 {
		var prevEnv handoverEnvelope
		if uerr := json.Unmarshal(prevRaw, &prevEnv); uerr != nil {
			logf("handover snapshot previous envelope corrupt (%v); overwriting with fresh generation", uerr)
		} else {
			var maxGen int64
			if prevEnv.Current != nil && prevEnv.Current.Generation > maxGen {
				maxGen = prevEnv.Current.Generation
			}
			if prevEnv.Previous != nil && prevEnv.Previous.Generation > maxGen {
				maxGen = prevEnv.Previous.Generation
			}
			if maxGen > 0 {
				nextGen = maxGen + 1
			}
			switch {
			case verifyHandoverGen(prevEnv.Current):
				cp := *prevEnv.Current
				cp.SuccessorToken = ""
				cp.TakeBackToken = ""
				prevGen = &cp
			case verifyHandoverGen(prevEnv.Previous):
				cp := *prevEnv.Previous
				cp.SuccessorToken = ""
				cp.TakeBackToken = ""
				prevGen = &cp
			}
		}
	}
	list := r.snapshotParticipants()
	parts := make(map[string]handoverPart, len(list))
	var errs []error
	for _, p := range list {
		ver, payload, perr := p.Snapshot(ctx)
		if perr != nil {
			logf("handover snapshot participant %s failed: %v", p.Name(), perr)
			errs = append(errs, fmt.Errorf("%s: %w", p.Name(), perr))
			continue
		}
		if ver <= 0 {
			ver = 1
		}
		parts[p.Name()] = handoverPart{Version: ver, Payload: bytes.Clone(payload)}
	}
	succTok := strings.TrimSpace(successorToken)
	tbTok := strings.TrimSpace(takebackToken)
	if len(errs) > 0 && (succTok != "" || tbTok != "") {
		return 0, errors.Join(errs...)
	}
	cur := &handoverGen{
		Format:         HandoverFormatVersion,
		Generation:     nextGen,
		FromEpoch:      fromEpoch,
		FromBuild:      fromBuild,
		CreatedAt:      time.Now().UTC(),
		SuccessorToken: succTok,
		TakeBackToken:  tbTok,
		Participants:   parts,
	}
	cur.Digest = computeHandoverDigest(cur)
	nextEnv := handoverEnvelope{Current: cur, Previous: prevGen}
	encoded, merr := json.Marshal(nextEnv)
	if merr != nil {
		return 0, merr
	}
	if len(encoded) > HandoverMaxEnvelopeBytes && nextEnv.Previous != nil {
		logf("handover snapshot envelope (%d bytes) exceeds %d bytes; dropping previous generation", len(encoded), HandoverMaxEnvelopeBytes)
		nextEnv.Previous = nil
		encoded, merr = json.Marshal(nextEnv)
		if merr != nil {
			return 0, merr
		}
	}
	if len(encoded) > HandoverMaxEnvelopeBytes {
		return 0, fmt.Errorf("%w (%d > %d bytes)", ErrHandoverOversized, len(encoded), HandoverMaxEnvelopeBytes)
	}
	if err := store.PutSetting(ctx, HandoverSettingKey, nextEnv); err != nil {
		return 0, err
	}
	return nextGen, errors.Join(errs...)
}

// RestoreLatest reads assistant.handover from store, verifies SHA-256 (falling back to Previous if Current
// fails verification), skips already-confirmed or expired (> HandoverMaxAge) generations, and restores every
// registered participant present while ignoring unknown entries. If any registered participant's Restore returns
// an error, RestoreLatest returns (0, err) so callers never treat a partial restore as a completed generation.
func (r *HandoverRegistry) RestoreLatest(ctx context.Context, store HandoverStore, logf func(string, ...any)) (int64, error) {
	if r == nil || store == nil {
		return 0, nil
	}
	if logf == nil {
		logf = func(string, ...any) {}
	}
	var raw json.RawMessage
	found, err := store.Setting(ctx, HandoverSettingKey, &raw)
	if err != nil {
		if isJSONCorruptErr(err) {
			return 0, fmt.Errorf("%w: %v", ErrHandoverCorrupt, err)
		}
		return 0, fmt.Errorf("read handover snapshot: %w", err)
	}
	if !found || len(bytes.TrimSpace(raw)) == 0 {
		return 0, nil
	}
	if len(raw) > HandoverMaxEnvelopeBytes {
		return 0, ErrHandoverCorrupt
	}
	var env handoverEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return 0, ErrHandoverCorrupt
	}
	if env.Current == nil && env.Previous == nil {
		return 0, nil
	}
	var chosen *handoverGen
	switch {
	case verifyHandoverGen(env.Current):
		chosen = env.Current
	case verifyHandoverGen(env.Previous):
		logf("handover snapshot current generation failed checksum verification; falling back to previous generation %d", env.Previous.Generation)
		chosen = env.Previous
	default:
		return 0, ErrHandoverCorrupt
	}
	if chosen.Confirmed || chosen.RolledBack {
		logf("handover snapshot generation %d already settled (confirmed=%v rolled_back=%v); skipping replay", chosen.Generation, chosen.Confirmed, chosen.RolledBack)
		return 0, nil
	}
	if chosen.CreatedAt.IsZero() || time.Since(chosen.CreatedAt) > HandoverMaxAge {
		logf("handover snapshot generation %d expired (created_at=%s); skipping", chosen.Generation, chosen.CreatedAt.UTC().Format(time.RFC3339))
		return 0, nil
	}
	r.mu.RLock()
	reg := maps.Clone(r.participants)
	r.mu.RUnlock()
	var errs []error
	for _, name := range slices.Sorted(maps.Keys(chosen.Participants)) {
		p, ok := reg[name]
		if !ok {
			continue // unknown participant from a newer/older build: skip cleanly
		}
		part := chosen.Participants[name]
		if perr := p.Restore(ctx, part.Version, bytes.Clone(part.Payload)); perr != nil {
			logf("handover restore participant %s (v%d) failed: %v", name, part.Version, perr)
			errs = append(errs, fmt.Errorf("%s: %w", name, perr))
		}
	}
	if len(errs) > 0 {
		return 0, errors.Join(errs...)
	}
	return chosen.Generation, nil
}

// ConfirmGeneration marks generation gen confirmed, clears one-time handover tokens, and drops the retained previous generation.
func (r *HandoverRegistry) ConfirmGeneration(ctx context.Context, store HandoverStore, gen int64) error {
	if r == nil || store == nil || gen <= 0 {
		return nil
	}
	var env handoverEnvelope
	found, err := store.Setting(ctx, HandoverSettingKey, &env)
	if err != nil || !found {
		return err
	}
	switch {
	case env.Current != nil && env.Current.Generation == gen:
		env.Current.Confirmed = true
		env.Current.SuccessorToken = ""
		env.Current.TakeBackToken = ""
		env.Previous = nil
	case env.Previous != nil && env.Previous.Generation == gen:
		env.Previous.Confirmed = true
		env.Previous.SuccessorToken = ""
		env.Previous.TakeBackToken = ""
		env.Current = env.Previous
		env.Previous = nil
	default:
		return nil
	}
	return store.PutSetting(ctx, HandoverSettingKey, env)
}

// ReadHandoverTokens reads the one-time successor and takeback tokens from a verified generation
// (or Current when gen <= 0).
func (r *HandoverRegistry) ReadHandoverTokens(ctx context.Context, store HandoverStore, gen int64) (successorToken, takebackToken string, fromEpoch int64, rolledBack, confirmed, found bool, err error) {
	if store == nil {
		return "", "", 0, false, false, false, nil
	}
	var raw json.RawMessage
	ok, err := store.Setting(ctx, HandoverSettingKey, &raw)
	if err != nil {
		if isJSONCorruptErr(err) {
			return "", "", 0, false, false, false, fmt.Errorf("%w: %v", ErrHandoverCorrupt, err)
		}
		return "", "", 0, false, false, false, err
	}
	if !ok || len(bytes.TrimSpace(raw)) == 0 {
		return "", "", 0, false, false, false, nil
	}
	var env handoverEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return "", "", 0, false, false, false, ErrHandoverCorrupt
	}
	var target *handoverGen
	switch {
	case gen <= 0:
		if verifyHandoverGen(env.Current) {
			target = env.Current
		}
	case env.Current != nil && env.Current.Generation == gen && verifyHandoverGen(env.Current):
		target = env.Current
	case env.Previous != nil && env.Previous.Generation == gen && verifyHandoverGen(env.Previous):
		target = env.Previous
	}
	if target == nil {
		return "", "", 0, false, false, false, nil
	}
	return target.SuccessorToken, target.TakeBackToken, target.FromEpoch, target.RolledBack, target.Confirmed, true, nil
}

// MarkRolledBack marks generation gen rolled back and wipes one-time handover/takeback tokens so
// neither a stale child nor a future crash restart can replay or re-adopt it.
func (r *HandoverRegistry) MarkRolledBack(ctx context.Context, store HandoverStore, gen int64) error {
	if store == nil || gen <= 0 {
		return nil
	}
	var env handoverEnvelope
	found, err := store.Setting(ctx, HandoverSettingKey, &env)
	if err != nil || !found {
		return err
	}
	updated := false
	if env.Current != nil && env.Current.Generation == gen {
		env.Current.RolledBack = true
		env.Current.SuccessorToken = ""
		env.Current.TakeBackToken = ""
		updated = true
	}
	if env.Previous != nil && env.Previous.Generation == gen {
		env.Previous.RolledBack = true
		env.Previous.SuccessorToken = ""
		env.Previous.TakeBackToken = ""
		updated = true
	}
	if !updated {
		return nil
	}
	return store.PutSetting(ctx, HandoverSettingKey, env)
}

// StoreCardReminder saves a restored card reminder whose pending interaction has not been rehydrated yet.
func (r *HandoverRegistry) StoreCardReminder(card string, reminded bool, remindAt, now time.Time) {
	if r == nil || card == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.reminders == nil {
		r.reminders = map[string]deferredCardReminder{}
	}
	cutoff := now.Add(-24 * time.Hour)
	for k, v := range r.reminders {
		if v.savedAt.Before(cutoff) {
			delete(r.reminders, k)
		}
	}
	if len(r.reminders) >= maxDeferredCardReminders {
		if _, exists := r.reminders[card]; !exists {
			return
		}
	}
	r.reminders[card] = deferredCardReminder{reminded: reminded, remindAt: remindAt, savedAt: now}
}

// ConsumeCardReminder removes and returns a deferred restored reminder for card, if present and unexpired.
func (r *HandoverRegistry) ConsumeCardReminder(card string, now time.Time) (reminded bool, remindAt time.Time, ok bool) {
	if r == nil || card == "" {
		return false, time.Time{}, false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	v, exists := r.reminders[card]
	if !exists {
		return false, time.Time{}, false
	}
	delete(r.reminders, card)
	if v.savedAt.Before(now.Add(-24 * time.Hour)) {
		return false, time.Time{}, false
	}
	return v.reminded, v.remindAt, true
}

// ForEachDeferredCardReminder invokes fn for each unexpired deferred card reminder held in r.
func (r *HandoverRegistry) ForEachDeferredCardReminder(now time.Time, fn func(card string, reminded bool, remindAt time.Time)) {
	if r == nil || fn == nil {
		return
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	cutoff := now.Add(-24 * time.Hour)
	for _, k := range slices.Sorted(maps.Keys(r.reminders)) {
		v := r.reminders[k]
		if !v.savedAt.Before(cutoff) {
			fn(k, v.reminded, v.remindAt)
		}
	}
}

// StoreSuperviseMeta saves restored batching/urgency metadata for a pending signal until restoreSupervisePending runs.
func (r *HandoverRegistry) StoreSuperviseMeta(key, batchTo string, batchUntil time.Time, urgency string, now time.Time) {
	if r == nil || key == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.superviseMeta == nil {
		r.superviseMeta = map[string]deferredSuperviseMeta{}
	}
	cutoff := now.Add(-24 * time.Hour)
	for k, v := range r.superviseMeta {
		if v.savedAt.Before(cutoff) {
			delete(r.superviseMeta, k)
		}
	}
	if len(r.superviseMeta) >= maxDeferredCardReminders {
		if _, exists := r.superviseMeta[key]; !exists {
			return
		}
	}
	r.superviseMeta[key] = deferredSuperviseMeta{batchTo: batchTo, batchUntil: batchUntil, urgency: urgency, savedAt: now}
}

// ConsumeSuperviseMeta removes and returns restored batching/urgency metadata for a pending signal.
func (r *HandoverRegistry) ConsumeSuperviseMeta(key string, now time.Time) (batchTo string, batchUntil time.Time, urgency string, ok bool) {
	if r == nil || key == "" {
		return "", time.Time{}, "", false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	v, exists := r.superviseMeta[key]
	if !exists {
		return "", time.Time{}, "", false
	}
	delete(r.superviseMeta, key)
	if v.savedAt.Before(now.Add(-24 * time.Hour)) {
		return "", time.Time{}, "", false
	}
	return v.batchTo, v.batchUntil, v.urgency, true
}

// ForEachDeferredSuperviseMeta invokes fn for each unexpired deferred pending-signal metadata entry.
func (r *HandoverRegistry) ForEachDeferredSuperviseMeta(now time.Time, fn func(key, batchTo string, batchUntil time.Time, urgency string)) {
	if r == nil || fn == nil {
		return
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	cutoff := now.Add(-24 * time.Hour)
	for _, k := range slices.Sorted(maps.Keys(r.superviseMeta)) {
		v := r.superviseMeta[k]
		if !v.savedAt.Before(cutoff) {
			fn(k, v.batchTo, v.batchUntil, v.urgency)
		}
	}
}

// MarshalHandoverJSON encodes v as compact JSON bytes for a participant payload.
func MarshalHandoverJSON(v any) ([]byte, error) {
	return json.Marshal(v)
}

// UnmarshalHandoverJSON decodes a participant payload when version matches wantVersion.
func UnmarshalHandoverJSON(version, wantVersion int, payload []byte, out any) error {
	if version != wantVersion {
		return fmt.Errorf("unsupported participant version %d (want %d)", version, wantVersion)
	}
	if len(bytes.TrimSpace(payload)) == 0 {
		return nil
	}
	return json.Unmarshal(payload, out)
}

// DrainOrdered runs stage1 fns concurrently, then stage2 fns concurrently within the remaining timeout budget.
func DrainOrdered(timeout time.Duration, stage1, stage2 []func()) bool {
	deadline := time.Now().Add(timeout)
	if !DrainWithTimeout(timeout, stage1...) {
		return false
	}
	if len(stage2) == 0 {
		return true
	}
	rem := time.Until(deadline)
	if rem <= 0 {
		rem = time.Millisecond
	}
	return DrainWithTimeout(rem, stage2...)
}

// DrainWithTimeout runs all fns concurrently and reports whether all finished within timeout.
func DrainWithTimeout(timeout time.Duration, fns ...func()) bool {
	done := make(chan struct{})
	go func() {
		var wg sync.WaitGroup
		for _, fn := range fns {
			wg.Go(fn)
		}
		wg.Wait()
		close(done)
	}()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-done:
		return true
	case <-timer.C:
		return false
	}
}

// PruneTimeMap copies up to limit non-expired entries (>= cutoff) from src normalized to UTC.
func PruneTimeMap(src map[string]time.Time, cutoff time.Time, limit int) map[string]time.Time {
	if len(src) == 0 {
		return nil
	}
	out := make(map[string]time.Time)
	for _, k := range slices.Sorted(maps.Keys(src)) {
		if len(out) >= limit {
			break
		}
		if at := src[k]; !at.Before(cutoff) {
			out[k] = at.UTC()
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// CapMap copies up to limit deterministic sorted entries from src.
func CapMap[K cmp.Ordered, V any](src map[K]V, limit int) map[K]V {
	if len(src) == 0 {
		return nil
	}
	out := make(map[K]V, min(len(src), limit))
	for _, k := range slices.Sorted(maps.Keys(src)) {
		if len(out) >= limit {
			break
		}
		out[k] = src[k]
	}
	return out
}

// EnsureMap lazily initializes *dst if nil without overwriting existing entries.
func EnsureMap[K comparable, V any](dst *map[K]V) {
	if *dst == nil {
		*dst = map[K]V{}
	}
}

// SetMapEntry inserts k -> v into *dst, lazily initializing *dst without temporary map allocation.
func SetMapEntry[K comparable, V any](dst *map[K]V, k K, v V) {
	if *dst == nil {
		*dst = map[K]V{}
	}
	(*dst)[k] = v
}

// CopyMapInto merges non-empty src into *dst, allocating *dst lazily.
func CopyMapInto[K comparable, V any](dst *map[K]V, src map[K]V) {
	if len(src) == 0 {
		return
	}
	if *dst == nil {
		*dst = make(map[K]V, len(src))
	}
	maps.Copy(*dst, src)
}

// PackTuple encodes string parts into a lossless, collision-free JSON array map key.
func PackTuple(parts ...string) string {
	b, _ := json.Marshal(parts)
	return string(b)
}

// UnpackTuple decodes a PackTuple map key into exactly n parts.
func UnpackTuple(key string, n int) ([]string, bool) {
	var parts []string
	if err := json.Unmarshal([]byte(key), &parts); err != nil || len(parts) != n {
		return nil, false
	}
	return parts, true
}

// PackMap2 encodes up to limit [2]string-keyed map entries filtered by keep into a JSON-safe string map.
func PackMap2[V any](src map[[2]string]V, keep func(V) bool, limit int) map[string]V {
	if len(src) == 0 {
		return nil
	}
	out := make(map[string]V)
	for k, v := range src {
		if keep == nil || keep(v) {
			out[PackTuple(k[0], k[1])] = v
		}
	}
	return CapMap(out, limit)
}

// UnpackMap2 decodes PackMap2 output back into *dst, optionally filtering values via keep.
func UnpackMap2[V any](dst *map[[2]string]V, src map[string]V, keep func(V) bool) {
	for k, v := range src {
		if keep != nil && !keep(v) {
			continue
		}
		if p, ok := UnpackTuple(k, 2); ok {
			SetMapEntry(dst, [2]string{p[0], p[1]}, v)
		}
	}
}

// PackMap3 encodes up to limit [3]string-keyed map entries filtered by keep into a JSON-safe string map.
func PackMap3[V any](src map[[3]string]V, keep func(V) bool, limit int) map[string]V {
	if len(src) == 0 {
		return nil
	}
	out := make(map[string]V)
	for k, v := range src {
		if keep == nil || keep(v) {
			out[PackTuple(k[0], k[1], k[2])] = v
		}
	}
	return CapMap(out, limit)
}

// UnpackMap3 decodes PackMap3 output back into *dst, optionally filtering values via keep.
func UnpackMap3[V any](dst *map[[3]string]V, src map[string]V, keep func(V) bool) {
	for k, v := range src {
		if keep != nil && !keep(v) {
			continue
		}
		if p, ok := UnpackTuple(k, 3); ok {
			SetMapEntry(dst, [3]string{p[0], p[1], p[2]}, v)
		}
	}
}

// UnpackPairTimes restores PackPairTimes output into *dst while pruning timestamps older than cut.
func UnpackPairTimes(dst *map[[2]string][]time.Time, src map[string][]time.Time, cut time.Time) {
	for k, list := range src {
		p, ok := UnpackTuple(k, 2)
		if !ok {
			continue
		}
		var live []time.Time
		for _, at := range list {
			if !at.Before(cut) {
				live = append(live, at)
			}
		}
		if len(live) > 0 {
			SetMapEntry(dst, [2]string{p[0], p[1]}, live)
		}
	}
}

// PackPairTimes prunes and encodes a [2]string -> []time.Time rate-limit map.
func PackPairTimes(src map[[2]string][]time.Time, cut time.Time, limit, maxPer int) map[string][]time.Time {
	if len(src) == 0 {
		return nil
	}
	out := map[string][]time.Time{}
	for p, list := range src {
		var live []time.Time
		for _, at := range list {
			if !at.Before(cut) {
				live = append(live, at.UTC())
			}
		}
		if len(live) > maxPer {
			live = live[len(live)-maxPer:]
		}
		if len(live) > 0 {
			out[PackTuple(p[0], p[1])] = live
		}
	}
	return CapMap(out, limit)
}

// PruneNestedTimeMap prunes inner time maps to >= cut (capped at innerLimit) and caps outer keys to outerLimit.
func PruneNestedTimeMap(src map[string]map[string]time.Time, cut time.Time, innerLimit, outerLimit int) map[string]map[string]time.Time {
	if len(src) == 0 {
		return nil
	}
	out := map[string]map[string]time.Time{}
	for k, m := range src {
		if p := PruneTimeMap(m, cut, innerLimit); len(p) > 0 {
			out[k] = p
		}
	}
	return CapMap(out, outerLimit)
}

// CapNestedMap copies and caps nested maps to innerLimit entries per inner map and outerLimit outer keys.
func CapNestedMap[V any](src map[string]map[string]V, innerLimit, outerLimit int) map[string]map[string]V {
	if len(src) == 0 {
		return nil
	}
	out := map[string]map[string]V{}
	for k, m := range src {
		if p := CapMap(m, innerLimit); len(p) > 0 {
			out[k] = p
		}
	}
	return CapMap(out, outerLimit)
}

// UnpackNestedTimeMap restores PruneNestedTimeMap output into *dst while pruning timestamps older than cut.
func UnpackNestedTimeMap(dst *map[string]map[string]time.Time, src map[string]map[string]time.Time, cut time.Time, innerLimit int) {
	for k, m := range src {
		if p := PruneTimeMap(m, cut, innerLimit); len(p) > 0 {
			SetMapEntry(dst, k, p)
		}
	}
}

// CloneNestedMap copies nested maps from src into *dst.
func CloneNestedMap[V any](dst *map[string]map[string]V, src map[string]map[string]V) {
	for k, m := range src {
		SetMapEntry(dst, k, maps.Clone(m))
	}
}

// DeleteOlderThan removes entries from m whose elapsed age since now is >= ttl.
func DeleteOlderThan[K comparable](m map[K]time.Time, now time.Time, ttl time.Duration) {
	for k, at := range m {
		if now.Sub(at) >= ttl {
			delete(m, k)
		}
	}
}
