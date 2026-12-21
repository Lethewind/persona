package bus

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// EnvEpochMode selects how bus.Client handles a structured CloseReplaced (4001):
	// "observe" (default) logs and counts only; "enforce" enters standby or stops.
	EnvEpochMode = "PERSONA_BUS_EPOCH_MODE"
	// HeaderBusInstance carries a client's per-process instance tag on WS upgrade.
	HeaderBusInstance = "X-Persona-Bus-Instance"

	maxReplacedReasonBytes = 123 // RFC 6455 control frame payload ceiling (125 - 2 byte status code)
	maxInstanceTagBytes    = 32
)

// ErrSuperseded is returned by Client.Run when StopWhenSuperseded is enabled, enforce mode is
// active, and the hub closed the connection with a strictly newer bus_epoch from another instance.
var ErrSuperseded = errors.New("bus: superseded by a newer connection")

// EpochMode controls whether structured bus_epoch supersession observes or enforces standby.
type EpochMode struct{ name string }

var (
	EpochModeObserve = EpochMode{name: "observe"}
	EpochModeEnforce = EpochMode{name: "enforce"}
)

func (m EpochMode) String() string {
	if m.name == "" {
		return EpochModeObserve.name
	}
	return m.name
}
func (m EpochMode) IsEnforce() bool { return m.name == EpochModeEnforce.name }
func (m EpochMode) IsObserve() bool { return !m.IsEnforce() }

// ParseEpochMode enables enforce only on explicit case-insensitive "enforce"; all else observes.
func ParseEpochMode(raw string) EpochMode {
	if strings.EqualFold(strings.TrimSpace(raw), EpochModeEnforce.name) {
		return EpochModeEnforce
	}
	return EpochModeObserve
}

// EpochModeFromEnv reads PERSONA_BUS_EPOCH_MODE, defaulting to EpochModeObserve.
func EpochModeFromEnv() EpochMode { return ParseEpochMode(os.Getenv(EnvEpochMode)) }

// SanitizeInstanceTag filters raw to at most 32 ASCII bytes in [A-Za-z0-9_-].
func SanitizeInstanceTag(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(min(len(raw), maxInstanceTagBytes))
	for i := 0; i < len(raw) && b.Len() < maxInstanceTagBytes; i++ {
		if ch := raw[i]; (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') ||
			(ch >= '0' && ch <= '9') || ch == '_' || ch == '-' {
			b.WriteByte(ch)
		}
	}
	return b.String()
}

func newInstanceTag() string {
	var raw [8]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return fmt.Sprintf("i%x", time.Now().UnixNano())
	}
	return hex.EncodeToString(raw[:])
}

// ReplacedInfo holds structured metadata parsed from a hub CloseReplaced (4001) reason.
type ReplacedInfo struct {
	epoch, prev int64
	by          string
	self        bool
	hasEpoch    bool
}

func (r ReplacedInfo) Epoch() int64   { return r.epoch }
func (r ReplacedInfo) Prev() int64    { return r.prev }
func (r ReplacedInfo) By() string     { return r.by }
func (r ReplacedInfo) Self() bool     { return r.self }
func (r ReplacedInfo) HasEpoch() bool { return r.hasEpoch }

// FormatReplacedReason encodes a CloseReplaced (4001) reason within RFC 6455's 123-byte limit:
// replaced:epoch=<N>[;prev=<P>][;by=<inst>][;self=1] (max 102 bytes for int64 + 32B tag).
func FormatReplacedReason(epoch, prev int64, by string, self bool) string {
	if epoch <= 0 {
		return "replaced by a newer connection"
	}
	var b strings.Builder
	b.WriteString("replaced:epoch=")
	b.WriteString(strconv.FormatInt(epoch, 10))
	if prev > 0 {
		b.WriteString(";prev=")
		b.WriteString(strconv.FormatInt(prev, 10))
	}
	if tag := SanitizeInstanceTag(by); tag != "" {
		b.WriteString(";by=")
		b.WriteString(tag)
	}
	if self {
		b.WriteString(";self=1")
	}
	return b.String()
}

// ParseReplacedReason parses a structured CloseReplaced (4001) reason.
// Unstructured N-1 or malformed reasons return HasEpoch() == false.
func ParseReplacedReason(reason string) ReplacedInfo {
	rest, ok := strings.CutPrefix(strings.TrimSpace(reason), "replaced:")
	if !ok {
		return ReplacedInfo{}
	}
	var info ReplacedInfo
	for part := range strings.SplitSeq(rest, ";") {
		k, v, ok := strings.Cut(part, "=")
		if !ok {
			continue
		}
		switch k {
		case "epoch":
			if n, err := strconv.ParseInt(v, 10, 64); err == nil && n > 0 {
				info.epoch, info.hasEpoch = n, true
			}
		case "prev":
			if n, err := strconv.ParseInt(v, 10, 64); err == nil && n > 0 {
				info.prev = n
			}
		case "by":
			info.by = SanitizeInstanceTag(v)
		case "self":
			info.self = v == "1" || strings.EqualFold(v, "true")
		}
	}
	if !info.hasEpoch {
		return ReplacedInfo{}
	}
	return info
}

// ShouldSupersede reports whether a CloseReplaced (4001) proves a different client instance won
// a strictly newer bus_epoch than this session.
func ShouldSupersede(info ReplacedInfo, myInst string, myEpoch int64, helloed bool) bool {
	if !info.HasEpoch() || info.Epoch() <= 0 {
		return false
	}
	if info.Self() || (info.By() != "" && myInst != "" && info.By() == myInst) {
		return false
	}
	if myEpoch > 0 {
		return info.Epoch() > myEpoch
	}
	return !helloed && (info.Prev() == 0 || info.Epoch() > info.Prev())
}

type replacedError struct {
	reason string
	parsed ReplacedInfo
	cause  error
}

func (e *replacedError) Error() string {
	return fmt.Sprintf("replaced by a newer connection: %s", e.reason)
}
func (e *replacedError) Unwrap() error { return e.cause }

// EpochStats is a point-in-time snapshot of a bus.Client's bus_epoch fencing state.
type EpochStats struct {
	mode               EpochMode
	instanceTag        string
	currentEpoch       int64
	observedSuperseded int64
	enforcedStandby    int64
	inStandby          bool
	lastReplaced       ReplacedInfo
}

func (s EpochStats) Mode() EpochMode            { return s.mode }
func (s EpochStats) InstanceTag() string        { return s.instanceTag }
func (s EpochStats) CurrentEpoch() int64        { return s.currentEpoch }
func (s EpochStats) ObservedSuperseded() int64  { return s.observedSuperseded }
func (s EpochStats) EnforcedStandby() int64     { return s.enforcedStandby }
func (s EpochStats) InStandby() bool            { return s.inStandby }
func (s EpochStats) LastReplaced() ReplacedInfo { return s.lastReplaced }

type epochEntry struct {
	allocated, accepted int64
	inFlight            int
	holder              string
	pending             bool
}

// HubEpochStats summarizes hub-side bus_epoch fallback, stale rejection, and sync backlog.
type HubEpochStats struct {
	localFallbacks, staleRejected int64
	pendingSyncs                  int
}

func (s HubEpochStats) LocalFallbacks() int64 { return s.localFallbacks }
func (s HubEpochStats) StaleRejected() int64  { return s.staleRejected }
func (s HubEpochStats) PendingSyncs() int     { return s.pendingSyncs }

// EpochTracker keeps per-identity monotonic bus_epoch high-water marks in memory on the hub,
// supplies local fallback epochs during quiesce/DB errors, and rejects out-of-order commits.
type EpochTracker struct {
	mu                            sync.Mutex
	entries                       map[string]*epochEntry
	localFallbacks, staleRejected int64
}

func (t *EpochTracker) entryLocked(id string) *epochEntry {
	if t.entries == nil {
		t.entries = make(map[string]*epochEntry)
	}
	e := t.entries[id]
	if e == nil {
		e = &epochEntry{}
		t.entries[id] = e
	}
	return e
}

func (t *EpochTracker) Floor(id string) int64 {
	t.mu.Lock()
	defer t.mu.Unlock()
	if e := t.entries[id]; e != nil {
		return max(e.allocated, e.accepted)
	}
	return 0
}

func (t *EpochTracker) NextLocal(id string) int64 {
	t.mu.Lock()
	defer t.mu.Unlock()
	e := t.entryLocked(id)
	e.allocated = max(e.allocated, e.accepted) + int64(e.inFlight) + 1
	e.pending = true
	t.localFallbacks++
	return e.allocated
}

func (t *EpochTracker) CheckOrRecord(id string, epoch int64, instanceTag string) (accepted bool, curHigh int64, curHolder string) {
	tag := SanitizeInstanceTag(instanceTag)
	t.mu.Lock()
	defer t.mu.Unlock()
	e := t.entryLocked(id)
	if epoch <= e.accepted {
		t.staleRejected++
		return false, e.accepted, e.holder
	}
	e.accepted = epoch
	e.allocated = max(e.allocated, epoch)
	e.holder = tag
	return true, e.accepted, e.holder
}

func (t *EpochTracker) MarkSynced(id string, syncedFloor int64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	e := t.entryLocked(id)
	e.allocated = max(e.allocated, syncedFloor)
	if e.allocated <= syncedFloor {
		e.pending = false
	}
}

func (t *EpochTracker) MarkPending(id string, floor int64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	e := t.entryLocked(id)
	e.allocated = max(e.allocated, floor)
	if e.allocated > 0 {
		e.pending = true
	}
}

func (t *EpochTracker) PendingSync() map[string]int64 {
	t.mu.Lock()
	defer t.mu.Unlock()
	var out map[string]int64
	for id, e := range t.entries {
		if e.pending && e.allocated > 0 {
			if out == nil {
				out = make(map[string]int64)
			}
			out[id] = e.allocated
		}
	}
	return out
}

func (t *EpochTracker) Stats() HubEpochStats {
	t.mu.Lock()
	defer t.mu.Unlock()
	pending := 0
	for _, e := range t.entries {
		if e.pending && e.allocated > 0 {
			pending++
		}
	}
	return HubEpochStats{localFallbacks: t.localFallbacks, staleRejected: t.staleRejected, pendingSyncs: pending}
}

// Allocate obtains a strictly monotonic bus_epoch via advance when available, guarded by quiesce.
// Returns ok=false only when advance confirms id does not exist (revoked/deleted), never falling back.
func (t *EpochTracker) Allocate(ctx context.Context, id string, timeout time.Duration, beginOrDefer func(func()) bool, end func(), advance func(context.Context, string, int64) (int64, bool, error), logf func(string, ...any)) (int64, bool) {
	if advance == nil {
		return t.NextLocal(id), true
	}
	var local int64
	if beginOrDefer != nil && !beginOrDefer(func() { local = t.NextLocal(id) }) {
		return local, true
	}
	if end != nil {
		defer end()
	}
	t.mu.Lock()
	e := t.entryLocked(id)
	floor := max(e.allocated, e.accepted)
	e.inFlight++
	t.mu.Unlock()
	lookup, cancel := context.WithTimeout(context.WithoutCancel(ctx), timeout)
	epoch, exists, err := advance(lookup, id, floor)
	cancel()
	t.mu.Lock()
	e = t.entryLocked(id)
	if e.inFlight > 0 {
		e.inFlight--
	}
	t.mu.Unlock()
	if err != nil {
		if logf != nil {
			logf("bus: [%s] advance bus_epoch (%v); using local floor", id, err)
		}
		return t.NextLocal(id), true
	}
	if !exists {
		return 0, false
	}
	t.MarkSynced(id, epoch)
	return epoch, true
}

// FlushPending pushes all locally advanced epoch floors back to the backing store via syncFloor.
func (t *EpochTracker) FlushPending(timeout time.Duration, beginOrDefer func(func()) bool, end func(), syncFloor func(context.Context, string, int64) error, logf func(string, ...any)) {
	if syncFloor == nil {
		return
	}
	for id, floor := range t.PendingSync() {
		if beginOrDefer != nil && !beginOrDefer(func() { t.MarkPending(id, floor) }) {
			return
		}
		sctx, cancel := context.WithTimeout(context.Background(), timeout)
		err := syncFloor(sctx, id, floor)
		cancel()
		if end != nil {
			end()
		}
		if err != nil {
			if logf != nil {
				logf("bus: [%s] sync bus_epoch floor %d: %v", id, floor, err)
			}
			continue
		}
		t.MarkSynced(id, floor)
	}
}
