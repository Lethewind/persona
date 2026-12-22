// Package softfail observes deterministic progress soft-failures on worker turns
// (canonical tool-call loops, zero-progress streaks, and protocol/desync/parse error streaks)
// without online LLM-as-judge calls, defaulting to non-blocking observe mode.
//
//persona:layer application
package softfail

import (
	"bytes"
	"cmp"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/breakerreg"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	EnvMode                      = "PERSONA_SOFTFAIL_MODE"
	BreakerName                  = "softfail.progress"
	DefaultMaxSessions           = 512
	ToolLoopConsecutiveThreshold = 4
	ToolLoopWindowSize           = 16
	ToolLoopWindowThreshold      = 5
	ZeroProgressThreshold        = 4
	ProtocolErrorThreshold       = 3
	maxCanonicalJSONBytes        = 64 << 10
)

type (
	Mode        struct{ code string }
	Signal      struct{ code string }
	SessionRole struct{ code string }
)

var (
	ModeOff, ModeObserve, ModeEnforce                                   = Mode{"off"}, Mode{"observe"}, Mode{"enforce"}
	SignalNone, SignalToolLoop, SignalZeroProgress, SignalProtocolError = Signal{""}, Signal{"tool_loop"}, Signal{"zero_progress"}, Signal{"protocol_error"}
	RoleWorker, RoleMain, RoleLeader                                    = SessionRole{"worker"}, SessionRole{"main"}, SessionRole{"leader"}
	modesMap                                                            = map[string]Mode{"off": ModeOff, "observe": ModeObserve, "enforce": ModeEnforce}

	mutatingTools = map[string]bool{
		"edit": true, "write": true, "multiedit": true, "notebookedit": true, "apply_patch": true,
		"write_file": true, "edit_file": true, "create_file": true, "delete_file": true, "patch_file": true,
		"replace_file_content": true, "multi_replace_file_content": true, "write_to_file": true, "str_replace_editor": true,
	}

	protocolErrMarkers = []string{
		"desync", "protocol error", "parse error", "invalid json", "malformed json",
		"unexpected eof", "unterminated", "corrupt stream", "invalid frame", "decode response",
		"decode stream", "cortex_step_status_canceled", "expected pending tool step",
		"invalid tool call", "schema violation",
	}
)

// ParseMode parses PERSONA_SOFTFAIL_MODE, defaulting safely to ModeObserve on empty or invalid input.
func ParseMode(raw string) Mode {
	return cmp.Or(modesMap[strings.ToLower(strings.TrimSpace(raw))], ModeObserve)
}
func ModeFromEnv() Mode              { return ParseMode(os.Getenv(EnvMode)) }
func (m Mode) String() string        { return cmp.Or(m.code, ModeObserve.code) }
func (m Mode) IsOff() bool           { return m == ModeOff }
func (m Mode) IsObserve() bool       { return m == ModeObserve || m.code == "" }
func (m Mode) IsEnforce() bool       { return m == ModeEnforce }
func (s Signal) String() string      { return s.code }
func (s Signal) IsZero() bool        { return s.code == "" }
func (r SessionRole) String() string { return cmp.Or(r.code, RoleWorker.code) }
func (r SessionRole) IsWorker() bool { return r == RoleWorker || r.code == "" }

// TurnObservation carries the deterministic turn facts inspected by Tracker.Observe.
type TurnObservation struct {
	machine          string
	session          string
	actor            SessionRole
	readOnly         bool
	skipZeroProgress bool
	items            []proto.Item
	errCode          string
	errClass         string
	errText          string
	hasDiff          bool
	turnAt           time.Time
	reopenedAt       time.Time
}

func NewTurnObservation(machine, session string, actor SessionRole, readOnly bool, items []proto.Item, errCode, errClass, errText string) TurnObservation {
	return TurnObservation{
		machine: strings.TrimSpace(machine), session: strings.TrimSpace(session),
		actor: actor, readOnly: readOnly, items: items,
		errCode: strings.TrimSpace(errCode), errClass: strings.TrimSpace(errClass), errText: strings.TrimSpace(errText),
	}
}

func (o TurnObservation) WithDiffProgress(hasDiff bool) TurnObservation {
	o.hasDiff = hasDiff
	return o
}
func (o TurnObservation) WithTurnAt(at time.Time) TurnObservation { o.turnAt = at.UTC(); return o }
func (o TurnObservation) WithSkipZeroProgress(skip bool) TurnObservation {
	o.skipZeroProgress = skip
	return o
}
func (o TurnObservation) WithReopenedAt(at time.Time) TurnObservation {
	o.reopenedAt = at.UTC()
	return o
}

// Result describes the deterministic outcome of observing a turn.
type Result struct {
	mode       Mode
	signal     Signal
	reason     string
	streak     int
	episode    int
	suppress   bool
	emitNotice bool
	session    string
	instanceID string
}

func (r Result) Mode() Mode             { return r.mode }
func (r Result) Signal() Signal         { return r.signal }
func (r Result) Triggered() bool        { return !r.signal.IsZero() }
func (r Result) Reason() string         { return r.reason }
func (r Result) Streak() int            { return r.streak }
func (r Result) Episode() int           { return r.episode }
func (r Result) SuppressAutoLoop() bool { return r.suppress }
func (r Result) EmitNotice() bool       { return r.emitNotice }

// NoticeFeedID returns a deduplication ID for appendFeedOnce that is stable within one stall episode
// and unique across manager restarts.
func (r Result) NoticeFeedID(todoID string) string {
	base := "softfail:" + strings.TrimSpace(todoID) + ":" + r.session + ":" + r.signal.String() + ":" + strconv.Itoa(r.episode)
	if r.instanceID != "" {
		return base + ":" + r.instanceID
	}
	return base
}

// SignalLabel returns the localized display text for a soft-failure signal.
func SignalLabel(lang i18n.Lang, sig Signal) string {
	switch sig {
	case SignalToolLoop:
		return i18n.T(lang, "softfail.signal_tool_loop")
	case SignalZeroProgress:
		return i18n.T(lang, "softfail.signal_zero_progress")
	case SignalProtocolError:
		return i18n.T(lang, "softfail.signal_protocol_error")
	default:
		return i18n.T(lang, "softfail.signal_generic")
	}
}

// NoticeText renders a single concise localized non-blocking notice line when enforce mode suppresses auto-loops.
func (r Result) NoticeText(lang i18n.Lang, title string) string {
	who := strings.TrimSpace(title)
	if who == "" {
		who = i18n.T(lang, "softfail.default_title")
	}
	return i18n.T(lang, "softfail.paused_notice", i18n.Args{
		"title":  who,
		"signal": SignalLabel(lang, r.signal),
	})
}

// Option configures a Tracker created by New.
type Option func(*Tracker)

func WithMode(m Mode) Option { return func(t *Tracker) { t.mode, t.modeSet = m, true } }
func WithClock(fn func() time.Time) Option {
	return func(t *Tracker) {
		if fn != nil {
			t.nowFn = fn
		}
	}
}
func WithMaxSessions(n int) Option {
	return func(t *Tracker) {
		if n > 0 {
			t.maxSessions = n
		}
	}
}
func WithLogger(l *slog.Logger) Option {
	return func(t *Tracker) {
		if l != nil {
			t.logger = l
		}
	}
}

type sessionKey struct {
	machine string
	session string
}

type sessionEntry struct {
	lastToolHash       string
	consecToolCalls    int
	toolWindow         []string
	zeroProgress       int
	protocolErrs       int
	activeSignal       Signal
	activeReason       string
	triggeredAt        time.Time
	lastSeen           time.Time
	lastTurnAt         time.Time
	lastErrCode        string
	lastErrClass       string
	lastErrText        string
	lastProtoErrTurnAt time.Time
	lastReopenedAt     time.Time
	episode            int
	noticeEmitted      bool
}

type breakerCache struct {
	off    bool
	active []breakerreg.Snapshot
}

// Tracker maintains bounded per-session deterministic progress state and publishes lock-free breakerreg snapshots.
type Tracker struct {
	mu          sync.Mutex
	mode        Mode
	modeSet     bool
	maxSessions int
	episodeSeq  int
	instanceID  string
	nowFn       func() time.Time
	logger      *slog.Logger
	sessions    map[sessionKey]*sessionEntry
	snap        atomic.Pointer[breakerCache]
}

func newInstanceID() string {
	var b [6]byte
	if _, err := rand.Read(b[:]); err == nil {
		return hex.EncodeToString(b[:])
	}
	return strconv.FormatInt(time.Now().UnixNano(), 36)
}

// New constructs a Tracker with bounded capacity and lock-free breaker visibility.
func New(opts ...Option) *Tracker {
	t := &Tracker{
		maxSessions: DefaultMaxSessions,
		instanceID:  newInstanceID(),
		nowFn:       time.Now,
		logger:      slog.Default(),
		sessions:    map[sessionKey]*sessionEntry{},
	}
	for _, opt := range opts {
		if opt != nil {
			opt(t)
		}
	}
	if !t.modeSet {
		t.mode = ModeFromEnv()
	}
	t.publishBreakerLocked()
	return t
}

func (t *Tracker) Mode() Mode {
	if t == nil {
		return ModeOff
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.mode
}

// CanonicalToolHash returns hex(sha256(toolName + "\x00" + canonicalJSON(rawInput))).
// Object keys are sorted recursively up to 64 KiB so semantically equal JSON objects hash identically.
func CanonicalToolHash(toolName string, rawInput []byte) string {
	h := sha256.New()
	_, _ = io.WriteString(h, strings.TrimSpace(toolName))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write(canonicalJSON(rawInput))
	return hex.EncodeToString(h.Sum(nil))
}

func canonicalJSON(raw []byte) []byte {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || len(trimmed) > maxCanonicalJSONBytes {
		return trimmed
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	var val, extra any
	if err := dec.Decode(&val); err != nil || dec.Decode(&extra) != io.EOF {
		return trimmed
	}
	out, err := json.Marshal(val)
	if err != nil {
		return trimmed
	}
	return out
}

// IsProtocolError reports whether a turn error represents a protocol, desync, or parse failure.
func IsProtocolError(code, errClass, text string) bool {
	if errClass == proto.TurnErrorUsageLimit || errClass == proto.TurnErrorStopped {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(code)) {
	case proto.TurnErrorRuntimeStepDesync, proto.TurnErrorUpstreamInvalidArgument,
		"protocol_error", "parse_error", "malformed_response", "stream_desync":
		return true
	}
	lower := strings.ToLower(strings.TrimSpace(text))
	return lower != "" && slices.ContainsFunc(protocolErrMarkers, func(m string) bool { return strings.Contains(lower, m) })
}

func isReadOnlyPermissionMode(mode string) bool {
	m := strings.TrimSpace(mode)
	return strings.EqualFold(m, proto.ModePlan) || strings.EqualFold(m, "readonly") || strings.EqualFold(m, "read-only")
}

// ObserveSession projects a proto.Session and its turn items into a TurnObservation and observes it.
// Main, Direction Leader, and plan/read-only sessions stay strictly exempt from SignalZeroProgress.
func (t *Tracker) ObserveSession(sess proto.Session, isMain, isLeader, taskReadOnly bool, items []proto.Item, isErr bool) Result {
	return t.Observe(SessionObservation(sess, isMain, isLeader, taskReadOnly, items, isErr))
}

// SessionObservation builds a TurnObservation from a proto.Session so callers may attach additional metadata
// (such as skipZeroProgress or reopenedAt) before calling Observe.
func SessionObservation(sess proto.Session, isMain, isLeader, taskReadOnly bool, items []proto.Item, isErr bool) TurnObservation {
	role := RoleWorker
	if sess.Assistant || isMain {
		role = RoleMain
	} else if isLeader {
		role = RoleLeader
	}
	readOnly := taskReadOnly || sess.ReadOnlyReason != "" || isReadOnlyPermissionMode(sess.PermissionMode)
	waitingUser := sess.State == proto.StateNeedsYou || sess.Status == proto.StatusBlocked || sess.PendingInteractions > 0
	var errCode, errClass, errText string
	if isErr {
		errCode, errClass, errText = sess.TurnErrorCode, sess.TurnErrorKind, sess.TurnError
	}
	return NewTurnObservation(sess.MachineID, sess.SessionID, role, readOnly, items, errCode, errClass, errText).
		WithTurnAt(sess.UpdatedAt).
		WithSkipZeroProgress(waitingUser)
}

// Observe updates deterministic progress counters for one session turn.
func (t *Tracker) Observe(obs TurnObservation) Result {
	if t == nil || obs.session == "" {
		return Result{}
	}
	t.mu.Lock()
	mode := t.mode
	if mode.IsOff() {
		t.mu.Unlock()
		return Result{mode: mode}
	}
	now := t.nowLocked()
	e := t.entryLocked(sessionKey{machine: obs.machine, session: obs.session}, now)

	// Reopening a task starts a fresh human-driven episode and clears any prior suppression or streaks.
	reopened := !obs.reopenedAt.IsZero() && obs.reopenedAt.After(e.lastReopenedAt)
	if reopened {
		resetEntryEpisode(e)
		e.lastReopenedAt = obs.reopenedAt
	}

	// Deduplicate repeated observation of the exact same turn timestamp when no new transcript items were added.
	if !reopened && !obs.turnAt.IsZero() && obs.turnAt.Equal(e.lastTurnAt) && len(obs.items) == 0 &&
		obs.errCode == e.lastErrCode && obs.errClass == e.lastErrClass && obs.errText == e.lastErrText {
		res := resultForEntry(mode, obs.session, t.instanceID, e, false)
		t.mu.Unlock()
		return res
	}
	if !obs.turnAt.IsZero() {
		e.lastTurnAt, e.lastErrCode, e.lastErrClass, e.lastErrText = obs.turnAt, obs.errCode, obs.errClass, obs.errText
	}

	protoErr := IsProtocolError(obs.errCode, obs.errClass, obs.errText)
	hasError := protoErr || obs.errCode != "" || obs.errClass != "" || obs.errText != ""
	toolLoop, toolReason, toolStreak, hasDiff, hasMutating := inspectItems(e, obs.items, obs.hasDiff)
	if obs.hasDiff {
		resetToolLoop(e)
		toolLoop, toolReason, toolStreak = false, "", 0
	}

	var sig Signal
	var reason string
	var streak int
	freshSignal := false
	if protoErr {
		if obs.turnAt.IsZero() || !obs.turnAt.Equal(e.lastProtoErrTurnAt) {
			e.protocolErrs++
			e.lastProtoErrTurnAt = obs.turnAt
			freshSignal = true
		}
		if e.protocolErrs >= ProtocolErrorThreshold {
			sig, streak, reason = SignalProtocolError, e.protocolErrs, fmt.Sprintf("protocol_error:%d_turns", e.protocolErrs)
		}
	} else {
		e.protocolErrs = 0
		e.lastProtoErrTurnAt = time.Time{}
	}
	if toolLoop && sig.IsZero() {
		sig, reason, streak, freshSignal = SignalToolLoop, toolReason, toolStreak, true
	}
	if !hasError {
		switch {
		case !obs.actor.IsWorker() || obs.readOnly || hasDiff || hasMutating:
			e.zeroProgress = 0
		case obs.skipZeroProgress:
		default:
			e.zeroProgress++
			if e.zeroProgress >= ZeroProgressThreshold && sig.IsZero() {
				sig, streak, reason, freshSignal = SignalZeroProgress, e.zeroProgress, fmt.Sprintf("zero_progress:%d_turns", e.zeroProgress), true
			}
		}
	}

	emitNotice, shouldLog := false, false
	if !sig.IsZero() {
		if e.activeSignal.IsZero() {
			t.episodeSeq++
			e.episode, e.triggeredAt, e.noticeEmitted = t.episodeSeq, now, false
		}
		e.activeSignal, e.activeReason, shouldLog = sig, reason, freshSignal
		if mode.IsEnforce() && !e.noticeEmitted {
			e.noticeEmitted, emitNotice = true, true
		}
	} else if !e.activeSignal.IsZero() && (hasDiff || hasMutating ||
		(!protoErr && e.activeSignal == SignalProtocolError) ||
		(!hasError && !toolLoop && e.activeSignal == SignalToolLoop) ||
		(!hasError && (!obs.actor.IsWorker() || obs.readOnly) && e.activeSignal == SignalZeroProgress)) {
		e.activeSignal, e.activeReason, e.triggeredAt, e.noticeEmitted = SignalNone, "", time.Time{}, false
	}

	t.publishBreakerLocked()
	res := resultForEntry(mode, obs.session, t.instanceID, e, emitNotice)
	if !sig.IsZero() {
		res.streak = streak
	}
	logger := t.logger
	t.mu.Unlock()

	if shouldLog && logger != nil {
		logger.Warn("softfail progress anomaly",
			"mode", mode.String(), "signal", sig.String(), "reason", reason,
			"machine", obs.machine, "session", obs.session, "streak", streak)
	}
	return res
}

func resetEntryEpisode(e *sessionEntry) {
	resetToolLoop(e)
	e.zeroProgress, e.protocolErrs = 0, 0
	e.lastProtoErrTurnAt = time.Time{}
	e.activeSignal, e.activeReason, e.triggeredAt, e.noticeEmitted = SignalNone, "", time.Time{}, false
}

func resultForEntry(mode Mode, session, instanceID string, e *sessionEntry, emitNotice bool) Result {
	if e.activeSignal.IsZero() {
		return Result{mode: mode, session: session, instanceID: instanceID}
	}
	return Result{
		mode: mode, signal: e.activeSignal, reason: e.activeReason, episode: e.episode,
		suppress: mode.IsEnforce(), emitNotice: emitNotice && mode.IsEnforce(), session: session, instanceID: instanceID,
	}
}

func resetToolLoop(e *sessionEntry) {
	e.lastToolHash, e.consecToolCalls, e.toolWindow = "", 0, e.toolWindow[:0]
}

func inspectItems(e *sessionEntry, items []proto.Item, callerDiff bool) (looped bool, reason string, streak int, hasDiff, hasMutating bool) {
	hasDiff, hasMutating = callerDiff, callerDiff
	erroredTool := map[string]bool{}
	for _, it := range items {
		if it.Kind == proto.KindToolResult && it.ToolUseID != "" &&
			(it.IsError || (it.Outcome != nil && it.Outcome.Status != "" && it.Outcome.Status != proto.OutcomeOK)) {
			erroredTool[it.ToolUseID] = true
		}
	}
	for _, it := range items {
		switch {
		case it.Kind == proto.KindFold && it.Fold != nil:
			if len(it.Fold.Changes) > 0 {
				hasDiff, hasMutating = true, true
				resetToolLoop(e)
				looped, reason, streak = false, "", 0
			} else if it.Fold.Errors == 0 && slices.ContainsFunc(it.Fold.ToolNames, isMutatingTool) {
				hasMutating = true
				resetToolLoop(e)
				looped, reason, streak = false, "", 0
			}
		case it.Kind == proto.KindToolResult && !it.IsError && outcomeHasDiff(it.Outcome):
			hasDiff, hasMutating = true, true
			resetToolLoop(e)
			looped, reason, streak = false, "", 0
		case it.Kind == proto.KindToolUse:
			hash := CanonicalToolHash(it.ToolName, it.ToolInput)
			if isMutatingTool(it.ToolName) && !erroredTool[it.ToolUseID] {
				hasMutating = true
				// A distinct successful mutating edit breaks prior read/test polling loops while identical repeated edits still trip SignalToolLoop.
				if hash != e.lastToolHash && countInSlice(e.toolWindow, hash) == 0 {
					resetToolLoop(e)
					looped, reason, streak = false, "", 0
				}
			}
			if hash == e.lastToolHash {
				e.consecToolCalls++
			} else {
				e.lastToolHash, e.consecToolCalls = hash, 1
			}
			e.toolWindow = append(e.toolWindow, hash)
			if len(e.toolWindow) > ToolLoopWindowSize {
				e.toolWindow = e.toolWindow[len(e.toolWindow)-ToolLoopWindowSize:]
			}
			if e.consecToolCalls >= ToolLoopConsecutiveThreshold {
				looped = true
				if e.consecToolCalls > streak {
					streak, reason = e.consecToolCalls, fmt.Sprintf("tool_loop:%d_consecutive", e.consecToolCalls)
				}
			} else if winCount := countInSlice(e.toolWindow, hash); winCount >= ToolLoopWindowThreshold {
				looped = true
				if winCount > streak {
					streak, reason = winCount, fmt.Sprintf("tool_loop:%d_in_%d", winCount, len(e.toolWindow))
				}
			}
		}
	}
	return looped, reason, streak, hasDiff, hasMutating
}

func outcomeHasDiff(o *proto.ToolOutcome) bool {
	return o != nil && (o.Status == "" || o.Status == proto.OutcomeOK) && (o.Patch != "" || len(o.Files) > 0)
}

func isMutatingTool(name string) bool { return mutatingTools[strings.ToLower(strings.TrimSpace(name))] }

func countInSlice(items []string, target string) int {
	n := 0
	for _, s := range items {
		if s == target {
			n++
		}
	}
	return n
}

// IsSuppressed reports whether automatic rework/retry loops are currently suppressed for (machine, session).
func (t *Tracker) IsSuppressed(machine, session string) bool {
	if t == nil || session == "" {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.mode.IsEnforce() {
		return false
	}
	e := t.sessions[sessionKey{machine: strings.TrimSpace(machine), session: strings.TrimSpace(session)}]
	return e != nil && !e.activeSignal.IsZero()
}

// Reset removes tracked soft-failure state for a closed, reset, or human-continued session.
func (t *Tracker) Reset(machine, session string) {
	if t == nil || session == "" {
		return
	}
	t.mu.Lock()
	key := sessionKey{machine: strings.TrimSpace(machine), session: strings.TrimSpace(session)}
	if _, ok := t.sessions[key]; ok {
		delete(t.sessions, key)
		t.publishBreakerLocked()
	}
	t.mu.Unlock()
}

// SessionCount returns the current number of tracked sessions (bounded by maxSessions).
func (t *Tracker) SessionCount() int {
	if t == nil {
		return 0
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.sessions)
}

// BreakerSnapshots returns lock-free, zero-DB-I/O breaker snapshots under "softfail.progress".
func (t *Tracker) BreakerSnapshots(_ time.Time) []breakerreg.Snapshot {
	if t == nil {
		return breakerreg.SummarizeClosed(BreakerName, nil, breakerreg.DefaultMaxActive)
	}
	if cache := t.snap.Load(); cache != nil && !cache.off && len(cache.active) > 0 {
		return breakerreg.SummarizeClosed(BreakerName, cache.active, breakerreg.DefaultMaxActive)
	}
	return breakerreg.SummarizeClosed(BreakerName, nil, breakerreg.DefaultMaxActive)
}

func (t *Tracker) nowLocked() time.Time {
	if t.nowFn != nil {
		return t.nowFn().UTC()
	}
	return time.Now().UTC()
}

func (t *Tracker) entryLocked(key sessionKey, now time.Time) *sessionEntry {
	if t.sessions == nil {
		t.sessions = map[sessionKey]*sessionEntry{}
	}
	if e := t.sessions[key]; e != nil {
		e.lastSeen = now
		return e
	}
	limit := cmp.Or(max(0, t.maxSessions), DefaultMaxSessions)
	for len(t.sessions) >= limit {
		t.evictOldestLocked()
	}
	e := &sessionEntry{lastSeen: now}
	t.sessions[key] = e
	return e
}

func (t *Tracker) evictOldestLocked() {
	var inactKey, anyKey sessionKey
	var inactAt, anyAt time.Time
	hasInact, hasAny := false, false
	earlier := func(k sessionKey, at time.Time, bestKey sessionKey, bestAt time.Time, has bool) bool {
		return !has || at.Before(bestAt) || (at.Equal(bestAt) && (k.machine < bestKey.machine || (k.machine == bestKey.machine && k.session < bestKey.session)))
	}
	for k, e := range t.sessions {
		if e.activeSignal.IsZero() && earlier(k, e.lastSeen, inactKey, inactAt, hasInact) {
			inactKey, inactAt, hasInact = k, e.lastSeen, true
		}
		if earlier(k, e.lastSeen, anyKey, anyAt, hasAny) {
			anyKey, anyAt, hasAny = k, e.lastSeen, true
		}
	}
	if hasInact {
		delete(t.sessions, inactKey)
	} else if hasAny {
		delete(t.sessions, anyKey)
	}
}

func (t *Tracker) publishBreakerLocked() {
	if t.mode.IsOff() {
		t.snap.Store(&breakerCache{off: true})
		return
	}
	st := breakerreg.StateDegraded
	if t.mode.IsEnforce() {
		st = breakerreg.StatePaused
	}
	var active []breakerreg.Snapshot
	for k, e := range t.sessions {
		if e.activeSignal.IsZero() {
			continue
		}
		scope := k.session
		if k.machine != "" {
			scope = k.machine + "/" + k.session
		}
		active = append(active, breakerreg.NewSnapshot(BreakerName, scope, st, e.triggeredAt, cmp.Or(e.activeReason, e.activeSignal.String())))
	}
	t.snap.Store(&breakerCache{active: active})
}
