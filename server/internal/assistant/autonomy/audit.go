package autonomy

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/autonomy/taint"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistant/uiplacements/uiplacementshttp"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/wireids"
)

const (
	rollbackTargetLayout = "ui_placements"
	// Older managers must reject a combined undo instead of applying half of it.
	rollbackTargetLayoutBatch     = "settings_with_ui_placements"
	rollbackTargetSettings        = "settings_fields"
	rollbackTargetRepositoryAdd   = "repository_add"
	rollbackTargetWatchSource     = "watch_source"
	rollbackTargetExternalSources = "external_sources_write"
	rollbackTargetScheduleTask    = "schedule_task"
)

type auditDocument struct {
	Grants  []grantRecord `json:"scoped_grants,omitempty"`
	Version int           `json:"version"`
	Entries []auditRecord `json:"entries"`
}

type auditRecord struct {
	Entry    assistantwire.AutonomousAuditEntry `json:"entry"`
	Rollback *rollbackPayload                   `json:"rollback,omitempty"`
}

type rollbackPayload struct {
	BaseRevision string               `json:"base_revision,omitempty"`
	TargetKind   string               `json:"target_kind"`
	Action       string               `json:"action,omitempty"`
	TargetID     string               `json:"target_id,omitempty"`
	Fields       []settingsFieldDelta `json:"fields,omitempty"`
	TrustChange  bool                 `json:"trust_change,omitempty"`
	TrustBefore  []string             `json:"trust_before,omitempty"`
	TrustAfter   []string             `json:"trust_after,omitempty"`
	BeforeRaw    json.RawMessage      `json:"before_raw,omitempty"`
	AfterRaw     json.RawMessage      `json:"after_raw,omitempty"`
	AfterDigest  string               `json:"after_digest,omitempty"`
}

// RollbackSpec holds validated, opaque rollback metadata attached to an audited action.
type RollbackSpec struct {
	payload rollbackPayload
}

// NewSettingsRollbackSpec computes exact field-level deltas for assistant Settings and/or tasks.trust.
// If rolling back would re-escalate assistant.orchestration_policy to "autonomous", spec is nil so the
// action stays audited as non-reversible (owner Settings REST opt-in remains mandatory).
func NewSettingsRollbackSpec(beforeJSON, afterJSON []byte, trustBefore, trustAfter map[string]bool) (spec *RollbackSpec, beforeSummary, afterSummary string, err error) {
	deltas, escalationBlocked, err := diffSettingsJSON(beforeJSON, afterJSON)
	if err != nil {
		return nil, "", "", err
	}
	bTrust := sortedStringSlice(trustBefore)
	aTrust := sortedStringSlice(trustAfter)
	trustChanged := !stringSlicesEqual(bTrust, aTrust)

	beforeSummary, afterSummary = summarizeSettingsDeltas(deltas)
	if trustChanged {
		tb := fmt.Sprintf("tasks.trust(%d)", len(bTrust))
		ta := fmt.Sprintf("tasks.trust(%d)", len(aTrust))
		if beforeSummary != "" {
			beforeSummary += "; " + tb
			afterSummary += "; " + ta
		} else {
			beforeSummary, afterSummary = tb, ta
		}
	}
	if escalationBlocked || (len(deltas) == 0 && !trustChanged) {
		return nil, beforeSummary, afterSummary, nil
	}
	return &RollbackSpec{
		payload: rollbackPayload{
			TargetKind:  rollbackTargetSettings,
			Fields:      deltas,
			TrustChange: trustChanged,
			TrustBefore: bTrust,
			TrustAfter:  aTrust,
		},
	}, beforeSummary, afterSummary, nil
}

// NewRepositoryAddRollbackSpec builds rollback metadata for an autonomous repository_add action.
func NewRepositoryAddRollbackSpec(repoID, afterDigest string) *RollbackSpec {
	repoID = strings.TrimSpace(repoID)
	afterDigest = strings.TrimSpace(afterDigest)
	if repoID == "" || afterDigest == "" {
		return nil
	}
	return &RollbackSpec{
		payload: rollbackPayload{
			TargetKind:  rollbackTargetRepositoryAdd,
			TargetID:    repoID,
			AfterDigest: afterDigest,
		},
	}
}

// NewWatchSourceRollbackSpec builds rollback metadata for an autonomous watch_source create/resume action.
func NewWatchSourceRollbackSpec(action, watchID, afterDigest string) *RollbackSpec {
	action = strings.TrimSpace(action)
	watchID = strings.TrimSpace(watchID)
	afterDigest = strings.TrimSpace(afterDigest)
	if (action != "create" && action != "resume") || watchID == "" || afterDigest == "" {
		return nil
	}
	return &RollbackSpec{
		payload: rollbackPayload{
			TargetKind:  rollbackTargetWatchSource,
			Action:      action,
			TargetID:    watchID,
			AfterDigest: afterDigest,
		},
	}
}

// NewExternalSourcesRollbackSpec builds rollback metadata for an autonomous external_sources_write action.
func NewExternalSourcesRollbackSpec(action string, beforeRaw, afterRaw json.RawMessage, afterDigest string) *RollbackSpec {
	action = strings.TrimSpace(action)
	afterDigest = strings.TrimSpace(afterDigest)
	if action == "" || afterDigest == "" {
		return nil
	}
	return &RollbackSpec{
		payload: rollbackPayload{
			TargetKind:  rollbackTargetExternalSources,
			Action:      action,
			BeforeRaw:   slices.Clone(beforeRaw),
			AfterRaw:    slices.Clone(afterRaw),
			AfterDigest: afterDigest,
		},
	}
}

// NewScheduleTaskRollbackSpec builds rollback metadata for an autonomous schedule_followup / schedule_routine write.
func NewScheduleTaskRollbackSpec(action, taskID string, beforeRaw json.RawMessage, afterDigest string) *RollbackSpec {
	action = strings.TrimSpace(action)
	taskID = strings.TrimSpace(taskID)
	afterDigest = strings.TrimSpace(afterDigest)
	if (action != "create" && action != "edit" && action != "promote") || taskID == "" || afterDigest == "" {
		return nil
	}
	return &RollbackSpec{
		payload: rollbackPayload{
			TargetKind:  rollbackTargetScheduleTask,
			Action:      action,
			TargetID:    taskID,
			BeforeRaw:   slices.Clone(beforeRaw),
			AfterDigest: afterDigest,
		},
	}
}

// AuditInput describes one autonomous cardless action to append to durable audit history.
type AuditInput struct {
	caller        TrustDecision
	actionKind    assistantwire.AutonomousActionKind
	toolName      string
	target        string
	summary       string
	beforeSummary string
	afterSummary  string
	rollback      *RollbackSpec
}

// NewAuditInput constructs a structured audit input for a trusted autonomous decision.
func NewAuditInput(caller TrustDecision, actionKind assistantwire.AutonomousActionKind, toolName, target, summary string) AuditInput {
	return AuditInput{
		caller:     caller,
		actionKind: actionKind,
		toolName:   strings.TrimSpace(toolName),
		target:     strings.TrimSpace(target),
		summary:    strings.TrimSpace(summary),
	}
}

// WithBeforeAfter attaches concise before/after summaries to the audit record.
func (a AuditInput) WithBeforeAfter(before, after string) AuditInput {
	a.beforeSummary = strings.TrimSpace(before)
	a.afterSummary = strings.TrimSpace(after)
	return a
}

// WithRollback attaches exact reversible rollback metadata when available.
func (a AuditInput) WithRollback(spec *RollbackSpec) AuditInput {
	a.rollback = spec
	return a
}

// ListFilter narrows GET /api/v1/assistant/autonomy/audit queries.
type ListFilter struct {
	limit          int
	actionKind     assistantwire.AutonomousActionKind
	callerRole     assistantwire.AutonomousCallerRole
	hasReversible  bool
	reversibleOnly bool
}

// NewListFilter creates a bounded audit query filter.
func NewListFilter(limit int) ListFilter {
	if limit <= 0 {
		limit = DefaultAuditLimit
	}
	if limit > MaxAuditLimit {
		limit = MaxAuditLimit
	}
	return ListFilter{limit: limit}
}

// WithActionKind filters results by action kind.
func (f ListFilter) WithActionKind(k assistantwire.AutonomousActionKind) ListFilter {
	f.actionKind = k
	return f
}

// WithCallerRole filters results by caller role.
func (f ListFilter) WithCallerRole(r assistantwire.AutonomousCallerRole) ListFilter {
	f.callerRole = r
	return f
}

// WithReversible filters results by reversibility flag.
func (f ListFilter) WithReversible(v bool) ListFilter {
	f.hasReversible = true
	f.reversibleOnly = v
	return f
}

// RollbackHooks binds target-specific dirty-write-checked rollback callbacks from the manager.
type RollbackHooks struct {
	layout        *uiplacementshttp.Setting
	trustMu       *sync.Mutex
	restoreSwitch interface {
		RestoreScopedSwitch(context.Context, string, string, bool) error
	}
	restoreExtensionConfig extensionRestorer
	restoreSettings        func(ctx context.Context, edit ProfileRollback) error
	checkTrust             func(ctx context.Context, expectedAfter []string) error
	restoreTrust           func(ctx context.Context, expectedAfter, restoreBefore []string) error
	restoreRepoAdd         func(ctx context.Context, repoID, expectedAfterDigest string) error
	restoreWatch           func(ctx context.Context, action, watchID, expectedAfterDigest string) error
	restoreExternal        func(ctx context.Context, action string, beforeRaw, afterRaw json.RawMessage, expectedAfterDigest string) error
	restoreSchedule        func(ctx context.Context, action, taskID string, beforeRaw json.RawMessage, expectedAfterDigest string) error
}

// WithLayout binds the public layout's revision-checked rollback.
func (h RollbackHooks) WithLayout(layout uiplacementshttp.Setting, trustMu *sync.Mutex) RollbackHooks {
	h.layout, h.trustMu = &layout, trustMu
	return h
}

// NewRollbackHooks creates a RollbackHooks set. Nil handlers return ErrRollbackUnavailable for their target kind.
func NewRollbackHooks(
	restoreSettings func(ctx context.Context, edit ProfileRollback) error,
	checkTrust func(ctx context.Context, expectedAfter []string) error,
	restoreTrust func(ctx context.Context, expectedAfter, restoreBefore []string) error,
	restoreRepoAdd func(ctx context.Context, repoID, expectedAfterDigest string) error,
	restoreWatch func(ctx context.Context, action, watchID, expectedAfterDigest string) error,
	restoreExternal func(ctx context.Context, action string, beforeRaw, afterRaw json.RawMessage, expectedAfterDigest string) error,
	restoreSchedule func(ctx context.Context, action, taskID string, beforeRaw json.RawMessage, expectedAfterDigest string) error,
) RollbackHooks {
	return RollbackHooks{
		restoreSettings: restoreSettings,
		checkTrust:      checkTrust,
		restoreTrust:    restoreTrust,
		restoreRepoAdd:  restoreRepoAdd,
		restoreWatch:    restoreWatch,
		restoreExternal: restoreExternal,
		restoreSchedule: restoreSchedule,
	}
}

// Engine serializes durable autonomous audit writes, concurrent rollback guards, and per-session
// external-data-turn taint tracking (a taint.Tracker; taint.go).
type Engine struct {
	mu       sync.Mutex
	inFlight map[assistantwire.AutonomousAuditID]bool
	extData  taint.Tracker
	nowFn    func() time.Time
	idFn     func() assistantwire.AutonomousAuditID
}

// NewEngine constructs an Engine with wall-clock UTC time and crypto-random IDs.
func NewEngine() *Engine {
	return &Engine{inFlight: map[assistantwire.AutonomousAuditID]bool{}}
}

// WithClock overrides the clock used for RecordedAt and RolledBackAt and by the taint tracking (tests).
func (e *Engine) WithClock(fn func() time.Time) *Engine {
	e.mu.Lock()
	e.nowFn = fn
	e.extData.SetClock(fn)
	e.mu.Unlock()
	return e
}

// WithIDGenerator overrides audit ID generation (tests).
func (e *Engine) WithIDGenerator(fn func() assistantwire.AutonomousAuditID) *Engine {
	e.mu.Lock()
	e.idFn = fn
	e.mu.Unlock()
	return e
}

func (e *Engine) nowUTC() time.Time {
	if e != nil && e.nowFn != nil {
		return e.nowFn().UTC()
	}
	return time.Now().UTC()
}

func (e *Engine) nextID() assistantwire.AutonomousAuditID {
	if e != nil && e.idFn != nil {
		return e.idFn()
	}
	var b [6]byte
	_, _ = rand.Read(b[:])
	return assistantwire.AutonomousAuditID("aut_" + hex.EncodeToString(b[:]))
}

func loadAuditDoc(ctx context.Context, st SettingStore) (auditDocument, error) {
	if st == nil {
		return auditDocument{}, ErrRollbackUnavailable
	}
	var doc auditDocument
	found, err := st.Setting(ctx, AuditStorageKey, &doc)
	if err != nil {
		return auditDocument{}, err
	}
	if !found || doc.Version == 0 {
		doc.Version = 1
	}
	if doc.Entries == nil {
		doc.Entries = []auditRecord{}
	}
	return doc, nil
}

func saveAuditDoc(ctx context.Context, st SettingStore, doc auditDocument) error {
	if st == nil {
		return ErrRollbackUnavailable
	}
	doc.Version = 1
	if len(doc.Entries) > MaxAuditEntries {
		doc.Entries = doc.Entries[:MaxAuditEntries]
	}
	return st.PutSetting(ctx, AuditStorageKey, doc)
}

// Record persists one structured autonomous cardless audit entry (newest-first, bounded to MaxAuditEntries).
func (e *Engine) Record(ctx context.Context, st SettingStore, in AuditInput) (assistantwire.AutonomousAuditEntry, error) {
	if st == nil {
		return assistantwire.AutonomousAuditEntry{}, ErrRollbackUnavailable
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	doc, err := loadAuditDoc(ctx, st)
	if err != nil {
		return assistantwire.AutonomousAuditEntry{}, err
	}
	return e.recordLocked(ctx, st, doc, in, "")
}

// recordLocked persists the quota change and the audit in one settings write.
func (e *Engine) recordLocked(ctx context.Context, st SettingStore, doc auditDocument, in AuditInput, grantID string) (assistantwire.AutonomousAuditEntry, error) {
	entry := assistantwire.AutonomousAuditEntry{
		GrantID:         assistantwire.ScopedGrantID(grantID),
		ID:              e.nextID(),
		RecordedAt:      e.nowUTC(),
		Tier:            settings.NormalizeOrchestrationPolicy(in.caller.Policy()),
		CallerRole:      in.caller.Role(),
		OriginTaint:     in.caller.OriginTaint(),
		CallerMachineID: wireids.MachineID(in.caller.MachineID()),
		CallerSessionID: wireids.SessionID(in.caller.SessionID()),
		ActionKind:      in.actionKind,
		ToolName:        clipRunes(oneLine(in.toolName), 80),
		Target:          clipRunes(oneLine(in.target), 160),
		Summary:         clipRunes(oneLine(in.summary), 300),
		BeforeSummary:   clipRunes(oneLine(in.beforeSummary), 240),
		AfterSummary:    clipRunes(oneLine(in.afterSummary), 240),
		Reversible:      false,
		RollbackState:   assistantwire.AutonomousRollbackUnsupported,
	}
	var payload *rollbackPayload
	if in.rollback != nil {
		cp := in.rollback.payload
		payload = &cp
		if cp.TargetKind != switchRollback || cp.AfterDigest != "" {
			entry.Reversible = true
			entry.RollbackState = assistantwire.AutonomousRollbackAvailable
		}
	}

	rec := auditRecord{Entry: entry, Rollback: payload}
	doc.Entries = append([]auditRecord{rec}, doc.Entries...)
	if len(doc.Entries) > MaxAuditEntries {
		doc.Entries = doc.Entries[:MaxAuditEntries]
	}
	if err := saveAuditDoc(ctx, st, doc); err != nil {
		return assistantwire.AutonomousAuditEntry{}, err
	}
	return entry, nil
}

// List returns persisted structured autonomous audit entries matching filter (newest-first).
func (e *Engine) List(ctx context.Context, st SettingStore, filter ListFilter) (assistantwire.AutonomousAuditList, error) {
	if filter.limit <= 0 {
		filter.limit = DefaultAuditLimit
	}
	if filter.limit > MaxAuditLimit {
		filter.limit = MaxAuditLimit
	}
	e.mu.Lock()
	doc, err := loadAuditDoc(ctx, st)
	e.mu.Unlock()
	if err != nil {
		return assistantwire.AutonomousAuditList{}, err
	}
	matched := make([]assistantwire.AutonomousAuditEntry, 0, min(len(doc.Entries), filter.limit))
	total := 0
	for _, rec := range doc.Entries {
		if filter.actionKind != "" && rec.Entry.ActionKind != filter.actionKind {
			continue
		}
		if filter.callerRole != "" && rec.Entry.CallerRole != filter.callerRole {
			continue
		}
		if filter.hasReversible && rec.Entry.Reversible != filter.reversibleOnly {
			continue
		}
		total++
		if len(matched) < filter.limit {
			matched = append(matched, rec.Entry)
		}
	}
	return assistantwire.AutonomousAuditList{
		Entries: matched,
		Total:   total,
	}, nil
}

// Get fetches one autonomous audit entry by ID.
func (e *Engine) Get(ctx context.Context, st SettingStore, id assistantwire.AutonomousAuditID) (assistantwire.AutonomousAuditEntry, bool, error) {
	e.mu.Lock()
	doc, err := loadAuditDoc(ctx, st)
	e.mu.Unlock()
	if err != nil {
		return assistantwire.AutonomousAuditEntry{}, false, err
	}
	for _, rec := range doc.Entries {
		if rec.Entry.ID == id {
			return rec.Entry, true, nil
		}
	}
	return assistantwire.AutonomousAuditEntry{}, false, nil
}

// Rollback reverts one reversible audited autonomous action with strict dirty-write checking
// and idempotent duplicate-rollback protection.
func (e *Engine) Rollback(ctx context.Context, st SettingStore, id assistantwire.AutonomousAuditID, hooks RollbackHooks) (assistantwire.AutonomousRollbackResponse, error) {
	if st == nil {
		return assistantwire.AutonomousRollbackResponse{}, ErrRollbackUnavailable
	}
	e.mu.Lock()
	if e.inFlight == nil {
		e.inFlight = map[assistantwire.AutonomousAuditID]bool{}
	}
	if e.inFlight[id] {
		e.mu.Unlock()
		return assistantwire.AutonomousRollbackResponse{}, fmt.Errorf("%w: rollback already in progress for %s", ErrRollbackConflict, id)
	}
	doc, err := loadAuditDoc(ctx, st)
	if err != nil {
		e.mu.Unlock()
		return assistantwire.AutonomousRollbackResponse{}, err
	}
	idx := -1
	for i := range doc.Entries {
		if doc.Entries[i].Entry.ID == id {
			idx = i
			break
		}
	}
	if idx < 0 {
		e.mu.Unlock()
		return assistantwire.AutonomousRollbackResponse{}, ErrAuditNotFound
	}
	rec := doc.Entries[idx]
	if rec.Entry.RollbackState == assistantwire.AutonomousRollbackRolledBack {
		e.mu.Unlock()
		return assistantwire.AutonomousRollbackResponse{}, ErrAlreadyRolledBack
	}
	if !rec.Entry.Reversible || rec.Rollback == nil || rec.Entry.RollbackState != assistantwire.AutonomousRollbackAvailable {
		e.mu.Unlock()
		return assistantwire.AutonomousRollbackResponse{}, ErrNotReversible
	}
	payload := *rec.Rollback
	e.inFlight[id] = true
	e.mu.Unlock()

	defer func() {
		e.mu.Lock()
		delete(e.inFlight, id)
		e.mu.Unlock()
	}()

	summary, err := executeRollback(ctx, payload, hooks)
	if err != nil {
		return assistantwire.AutonomousRollbackResponse{}, err
	}

	now := e.nowUTC()
	e.mu.Lock()
	defer e.mu.Unlock()
	fresh, err := loadAuditDoc(ctx, st)
	if err != nil {
		return assistantwire.AutonomousRollbackResponse{}, err
	}
	updated := rec.Entry
	updated.RollbackState = assistantwire.AutonomousRollbackRolledBack
	updated.RolledBackAt = now
	updated.RollbackNote = clipRunes(oneLine(summary), 200)
	for i := range fresh.Entries {
		if fresh.Entries[i].Entry.ID == id {
			fresh.Entries[i].Entry = updated
			break
		}
	}
	if err := saveAuditDoc(ctx, st, fresh); err != nil {
		return assistantwire.AutonomousRollbackResponse{}, err
	}
	return assistantwire.AutonomousRollbackResponse{
		Entry:   updated,
		Summary: summary,
	}, nil
}

func executeRollback(ctx context.Context, p rollbackPayload, h RollbackHooks) (string, error) {
	switch p.TargetKind {
	case switchRollback:
		if h.restoreSwitch == nil || p.AfterDigest == "" || p.Action != "true" && p.Action != "false" {
			return "", ErrRollbackUnavailable
		}
		return "Restored extension switch", h.restoreSwitch.RestoreScopedSwitch(ctx, p.TargetID, p.AfterDigest, p.Action == "true")
	case rollbackTargetExtensionConfig:
		if h.restoreExtensionConfig == nil {
			return "", ErrRollbackUnavailable
		}
		if err := h.restoreExtensionConfig.RestoreExtensionConfig(ctx, p.TargetID, p.AfterDigest, p.BeforeRaw, p.AfterRaw); err != nil {
			return "", err
		}
		return "Restored extension configuration", nil
	case rollbackTargetLayout, rollbackTargetLayoutBatch:
		if h.layout == nil {
			return "", ErrRollbackUnavailable
		}
		edit, err := h.layout.PrepareRestore(ctx, p.BeforeRaw)
		if err != nil {
			return "", err
		}
		if p.TargetKind == rollbackTargetLayout {
			return edit.Apply(ctx)
		}
		if h.restoreSettings == nil || p.TrustChange && h.trustMu == nil {
			return "", ErrRollbackUnavailable
		}
		restore := ProfileRollback{payload: p, stage: edit.Stage, trustMu: h.trustMu}
		if err := h.restoreSettings(ctx, restore); err != nil {
			if errors.Is(err, settings.ErrProfileConflict) {
				return "", ErrRollbackConflict
			}
			return "", err
		}
		edit.Publish(ctx)
		return settingsRollbackSummary(p), nil
	case rollbackTargetSettings:
		return executeSettingsRollback(ctx, p, h)
	case rollbackTargetRepositoryAdd:
		if h.restoreRepoAdd == nil {
			return "", ErrRollbackUnavailable
		}
		if err := h.restoreRepoAdd(ctx, p.TargetID, p.AfterDigest); err != nil {
			return "", err
		}
		return fmt.Sprintf("Removed autonomously added repository %s", p.TargetID), nil
	case rollbackTargetWatchSource:
		if h.restoreWatch == nil {
			return "", ErrRollbackUnavailable
		}
		if err := h.restoreWatch(ctx, p.Action, p.TargetID, p.AfterDigest); err != nil {
			return "", err
		}
		return fmt.Sprintf("Reverted autonomous watch_source %s for %s", p.Action, p.TargetID), nil
	case rollbackTargetExternalSources:
		if h.restoreExternal == nil {
			return "", ErrRollbackUnavailable
		}
		if err := h.restoreExternal(ctx, p.Action, p.BeforeRaw, p.AfterRaw, p.AfterDigest); err != nil {
			return "", err
		}
		return fmt.Sprintf("Reverted autonomous external_sources_write %s", p.Action), nil
	case rollbackTargetScheduleTask:
		if h.restoreSchedule == nil {
			return "", ErrRollbackUnavailable
		}
		if err := h.restoreSchedule(ctx, p.Action, p.TargetID, p.BeforeRaw, p.AfterDigest); err != nil {
			return "", err
		}
		return fmt.Sprintf("Reverted autonomous schedule %s for %s", p.Action, p.TargetID), nil
	default:
		return "", ErrNotReversible
	}
}

// ProfileRollback checks field deltas under the profile lock. A mixed layout
// batch also guards the side rows in the same database transaction.
type ProfileRollback struct {
	payload rollbackPayload
	stage   func(context.Context, func(string, json.RawMessage, json.RawMessage) error) error
	trustMu *sync.Mutex
}

// Mutate verifies that the fields being restored still match the audited values.
func (r ProfileRollback) Mutate(current []byte) ([]byte, error) {
	if len(r.payload.Fields) == 0 && r.payload.TrustChange {
		return current, nil
	}
	return applySettingsDeltasRollback(current, r.payload.Fields)
}

// SaveProfileRollback keeps the manager's typed profile, including unknown fields.
func SaveProfileRollback[T any](r ProfileRollback) func(context.Context, settings.ProfileEdit, T) error {
	return func(ctx context.Context, write settings.ProfileEdit, profile T) error {
		rows := map[string]any{settings.ProfileKey: profile}
		if r.stage == nil {
			return write.Put(ctx, rows)
		}
		if !settings.Conditional(write.Store()) {
			return ErrRollbackUnavailable
		}
		err := r.stage(ctx, func(key string, expected, next json.RawMessage) error {
			var current json.RawMessage
			if err := write.ReadGuarded(ctx, key, &current); err != nil {
				return err
			}
			if !slices.Equal(current, expected) {
				return ErrRollbackConflict
			}
			rows[key] = next
			return nil
		})
		if err != nil {
			return err
		}
		if r.payload.TrustChange {
			r.trustMu.Lock()
			defer r.trustMu.Unlock()
			var current []string
			if err := write.ReadGuarded(ctx, "tasks.trust", &current); err != nil {
				return err
			}
			slices.Sort(current)
			if !slices.Equal(slices.Compact(current), r.payload.TrustAfter) {
				return ErrRollbackConflict
			}
			rows["tasks.trust"] = append([]string{}, r.payload.TrustBefore...)
		}
		return write.Put(ctx, rows)
	}
}

func executeSettingsRollback(ctx context.Context, p rollbackPayload, h RollbackHooks) (string, error) {
	hasFields := len(p.Fields) > 0
	if !hasFields && !p.TrustChange {
		return "", ErrNotReversible
	}
	if hasFields && h.restoreSettings == nil {
		return "", ErrRollbackUnavailable
	}
	if p.TrustChange && h.restoreTrust == nil {
		return "", ErrRollbackUnavailable
	}
	// Pre-validate trust before mutating Settings when both are present so a trust dirty-write
	// conflict aborts before touching Settings.
	if hasFields && p.TrustChange && h.checkTrust != nil {
		if err := h.checkTrust(ctx, p.TrustAfter); err != nil {
			return "", err
		}
	}
	if hasFields {
		if err := h.restoreSettings(ctx, ProfileRollback{payload: rollbackPayload{Fields: p.Fields}}); err != nil {
			return "", err
		}
	}
	if p.TrustChange {
		if err := h.restoreTrust(ctx, p.TrustAfter, p.TrustBefore); err != nil {
			if hasFields {
				// Best-effort undo of Settings fields if trust rollback failed concurrently.
				inverse := invertSettingsDeltas(p.Fields)
				_ = h.restoreSettings(ctx, ProfileRollback{payload: rollbackPayload{Fields: inverse}})
			}
			return "", err
		}
	}
	return settingsRollbackSummary(p), nil
}

func settingsRollbackSummary(p rollbackPayload) string {
	var parts []string
	if p.TargetKind == rollbackTargetLayoutBatch {
		parts = append(parts, settings.UIPlacementsKey)
	}
	for _, d := range p.Fields {
		parts = append(parts, d.Key)
	}
	if p.TrustChange {
		parts = append(parts, "tasks.trust")
	}
	return "Reverted settings: " + strings.Join(parts, ", ")
}

func invertSettingsDeltas(deltas []settingsFieldDelta) []settingsFieldDelta {
	out := make([]settingsFieldDelta, len(deltas))
	for i, d := range deltas {
		out[i] = settingsFieldDelta{
			Key:       d.Key,
			HadBefore: d.HadAfter,
			Before:    d.After,
			HadAfter:  d.HadBefore,
			After:     d.Before,
		}
	}
	return out
}

const rollbackTargetExtensionConfig = "extension_config"

type extensionRestorer interface {
	RestoreExtensionConfig(context.Context, string, string, json.RawMessage, json.RawMessage) error
}

func (h RollbackHooks) WithExtensionConfig(provider any) RollbackHooks {
	h.restoreSwitch, _ = provider.(interface {
		RestoreScopedSwitch(context.Context, string, string, bool) error
	})
	h.restoreExtensionConfig, _ = provider.(extensionRestorer)
	return h
}

func NewExtensionConfigRollbackSpec(id, base, revision string, before, after json.RawMessage) *RollbackSpec {
	if id == "" || base == "" || revision == "" || revision == base || !json.Valid(before) || !json.Valid(after) {
		return nil
	}
	return &RollbackSpec{payload: rollbackPayload{TargetKind: rollbackTargetExtensionConfig, TargetID: id, BaseRevision: base, AfterDigest: revision, BeforeRaw: before, AfterRaw: after}}
}

// complete attaches the result to the original authorization without creating another decision.
func (e *Engine) complete(ctx context.Context, st SettingStore, id assistantwire.AutonomousAuditID, in AuditInput) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	doc, err := loadAuditDoc(ctx, st)
	if err != nil {
		return err
	}
	for i := range doc.Entries {
		rec := &doc.Entries[i]
		if rec.Entry.ID != id {
			continue
		}
		rec.Entry.BeforeSummary = clipRunes(oneLine(in.beforeSummary), 240)
		rec.Entry.AfterSummary = clipRunes(oneLine(in.afterSummary), 240)
		if in.rollback != nil {
			rec.Rollback = &in.rollback.payload
			rec.Entry.Reversible = true
			rec.Entry.RollbackState = assistantwire.AutonomousRollbackAvailable
		}
		return saveAuditDoc(ctx, st, doc)
	}
	return ErrRollbackUnavailable
}
