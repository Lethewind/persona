package taint

import (
	"cmp"
	"context"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/breakerreg"
	"github.com/nwverse/persona/server/internal/causaltrace"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type contentTaintContextKey struct{}

const (
	untrustedExternalContentTag    = "<untrusted_external_content"
	reasonUntrustedExternalContent = "untrusted_external_content"
	daemonAlertPromptHeader        = "This is an alert reported by a local daemon on this computer, not a message from the user."
	TaintPivotBreakerTTL           = 30 * time.Minute
)

type sessionTaintEntry struct {
	taint     *proto.ContentTaint
	updatedAt time.Time
}

type taintPivotRecord struct {
	mode       proto.TaintExecPolicyMode
	pivot      proto.TaintPivotClass
	reason     string
	enforced   bool
	observedAt time.Time
}

type taintPivotCache struct {
	active []breakerreg.Snapshot
}

// WithContentTaintContext attaches ct to ctx for in-process delegation chains.
func WithContentTaintContext(ctx context.Context, ct *proto.ContentTaint) context.Context {
	if !ct.Active() {
		return ctx
	}
	merged := proto.MergeContentTaint(ContentTaintFromContext(ctx), ct)
	return context.WithValue(ctx, contentTaintContextKey{}, merged)
}

// ContentTaintFromContext returns a clone of any ContentTaint attached to ctx.
func ContentTaintFromContext(ctx context.Context) *proto.ContentTaint {
	if ctx == nil {
		return nil
	}
	ct, _ := ctx.Value(contentTaintContextKey{}).(*proto.ContentTaint)
	return ct.Clone()
}

// containsFoldASCII reports whether s contains needle (an all-ASCII lowercase literal) case-insensitively without allocating.
func containsFoldASCII(s, needle string) bool {
	if len(needle) == 0 {
		return true
	}
	if len(s) < len(needle) {
		return false
	}
	first := needle[0]
	firstUpper := first
	if first >= 'a' && first <= 'z' {
		firstUpper = first - ('a' - 'A')
	}
	limit := len(s) - len(needle)
	for i := 0; i <= limit; i++ {
		if s[i] != first && s[i] != firstUpper {
			continue
		}
		if strings.EqualFold(s[i:i+len(needle)], needle) {
			return true
		}
	}
	return false
}

// contentTaintFromParam extracts an active *proto.ContentTaint from an RPC parameter map entry.
func contentTaintFromParam(v any) *proto.ContentTaint {
	switch x := v.(type) {
	case *proto.ContentTaint:
		return x.Clone()
	case proto.ContentTaint:
		return x.Clone()
	default:
		return nil
	}
}

// StripContentTaintParams removes all content_taint and clear_content_taint keys case-insensitively
// from an untrusted or caller-supplied RPC parameter map so #9607 case-folding cannot smuggle them.
func StripContentTaintParams(params map[string]any) {
	if params == nil {
		return
	}
	for k := range params {
		if strings.EqualFold(k, proto.ParamContentTaint) || strings.EqualFold(k, proto.ParamClearContentTaint) {
			delete(params, k)
		}
	}
}

func deleteFoldKey(params map[string]any, key string) {
	for k := range params {
		if strings.EqualFold(k, key) {
			delete(params, k)
		}
	}
}

// PutContentTaint merges ct into params[proto.ParamContentTaint] when active and strips any clear flag
// (case-insensitively) so non-canonical case variants cannot coexist.
func PutContentTaint(params map[string]any, ct *proto.ContentTaint) {
	if params == nil || !ct.Active() {
		return
	}
	existing := contentTaintFromParam(params[proto.ParamContentTaint])
	merged := proto.MergeContentTaint(existing, ct)
	if merged.Active() {
		deleteFoldKey(params, proto.ParamContentTaint)
		deleteFoldKey(params, proto.ParamClearContentTaint)
		params[proto.ParamContentTaint] = merged
	}
}

// ForwardContentTaintParam copies any active content_taint from src onto dst.
func ForwardContentTaintParam(dst, src map[string]any) {
	if dst == nil || src == nil {
		return
	}
	if ct := contentTaintFromParam(src[proto.ParamContentTaint]); ct.Active() {
		PutContentTaint(dst, ct)
	}
}

// AttachOwnerClearParam marks params with clear_content_taint=true when the owner's message text is clean
// and params carries no active content_taint (for instance from carried tainted quiet relays).
func AttachOwnerClearParam(params map[string]any, text string) {
	if params == nil {
		return
	}
	if strings.TrimSpace(text) == "" || contentTaintFromParam(params[proto.ParamContentTaint]).Active() || DetectExternalDataTurn(text, nil, false) != "" {
		deleteFoldKey(params, proto.ParamClearContentTaint)
		return
	}
	StripContentTaintParams(params)
	params[proto.ParamClearContentTaint] = true
}

// RecordSessionTaintFromParams records any active content_taint carried in params onto (machine, session).
func (e *Tracker) RecordSessionTaintFromParams(machine, session string, params map[string]any, now time.Time) {
	if e == nil || params == nil {
		return
	}
	if ct := contentTaintFromParam(params[proto.ParamContentTaint]); ct.Active() {
		e.SetSessionContentTaint(machine, session, ct, now)
	}
}

// ClearSessionPivotBreaker clears any active "taint.execpolicy" pivot breaker entry when a session/task ends.
func (e *Tracker) ClearSessionPivotBreaker(machine, session string) {
	session = strings.TrimSpace(session)
	if e == nil || session == "" {
		return
	}
	machine = strings.TrimSpace(machine)
	e.mu.Lock()
	changed := false
	for k := range e.pivotBreakers {
		if k.session == session && (machine == "" || k.machine == "" || k.machine == machine) {
			delete(e.pivotBreakers, k)
			changed = true
		}
	}
	if changed {
		e.publishPivotBreakersLocked()
	}
	e.mu.Unlock()
}

// SetSessionContentTaint monotonically records ct on (machine, session).
func (e *Tracker) SetSessionContentTaint(machine, session string, ct *proto.ContentTaint, now time.Time) {
	session = strings.TrimSpace(session)
	if e == nil || session == "" || !ct.Active() {
		return
	}
	now = e.at(now)
	key := externalDataKey{machine: strings.TrimSpace(machine), session: session}
	e.mu.Lock()
	e.mergeSessionTaintLocked(key, ct, now)
	e.mu.Unlock()
}

func (e *Tracker) mergeSessionTaintLocked(key externalDataKey, ct *proto.ContentTaint, now time.Time) {
	if key.session == "" || !ct.Active() {
		return
	}
	if e.sessionTaints == nil {
		e.sessionTaints = map[externalDataKey]sessionTaintEntry{}
	}
	if e.clearedAt != nil {
		delete(e.clearedAt, key)
		if key.machine != "" {
			delete(e.clearedAt, externalDataKey{session: key.session})
		}
	}
	prev := e.sessionTaints[key].taint
	if prev == nil && len(e.sessionTaints) >= maxExternalDataMarks {
		e.pruneSessionTaintsLocked(now)
	}
	merged := proto.MergeContentTaint(prev, ct)
	if merged.MarkedAt.IsZero() {
		merged.MarkedAt = now
	}
	e.sessionTaints[key] = sessionTaintEntry{taint: merged, updatedAt: now}
}

func (e *Tracker) clearSessionContentTaintLocked(machine, session string, now time.Time) {
	machine, session = strings.TrimSpace(machine), strings.TrimSpace(session)
	if session == "" {
		return
	}
	for k := range e.sessionTaints {
		if k.session == session && (machine == "" || k.machine == "" || k.machine == machine) {
			delete(e.sessionTaints, k)
		}
	}
	if e.clearedAt == nil {
		e.clearedAt = map[externalDataKey]time.Time{}
	}
	key := externalDataKey{machine: machine, session: session}
	if _, exists := e.clearedAt[key]; !exists && len(e.clearedAt) >= maxExternalDataMarks {
		e.pruneClearedAtLocked(now)
	}
	e.clearedAt[key] = now
	pivotRemoved := false
	for k := range e.pivotBreakers {
		if k.session == session && (machine == "" || k.machine == "" || k.machine == machine) {
			delete(e.pivotBreakers, k)
			pivotRemoved = true
		}
	}
	if pivotRemoved {
		e.publishPivotBreakersLocked()
	}
}

// ClearSessionContentTaint removes active content taint and pivot breaker state for (machine, session).
func (e *Tracker) ClearSessionContentTaint(machine, session string, now time.Time) {
	session = strings.TrimSpace(session)
	if e == nil || session == "" {
		return
	}
	now = e.at(now)
	e.mu.Lock()
	e.clearSessionContentTaintLocked(machine, session, now)
	e.mu.Unlock()
}

func (e *Tracker) sessionClearedAtLocked(machine, session string) time.Time {
	var best time.Time
	for k, at := range e.clearedAt {
		if k.session == session && (machine == "" || k.machine == "" || k.machine == machine) && at.After(best) {
			best = at
		}
	}
	return best
}

// ContentTaintFor returns the active ContentTaint for (machine, session), or nil when clean.
func (e *Tracker) ContentTaintFor(machine, session string, now time.Time) *proto.ContentTaint {
	session = strings.TrimSpace(session)
	if e == nil || session == "" {
		return nil
	}
	now = e.at(now)
	machine = strings.TrimSpace(machine)
	e.mu.Lock()
	defer e.mu.Unlock()
	var merged *proto.ContentTaint
	for k, entry := range e.sessionTaints {
		if k.session != session || (machine != "" && k.machine != "" && k.machine != machine) {
			continue
		}
		if !entry.taint.Active() {
			delete(e.sessionTaints, k)
			continue
		}
		if !entry.taint.SessionScoped && now.Sub(entry.updatedAt) > ExternalDataTurnTTL {
			delete(e.sessionTaints, k)
			continue
		}
		merged = proto.MergeContentTaint(merged, entry.taint)
	}
	if merged.Active() {
		return merged
	}
	// Fallback to active turn/line external-data marks when newer than the last interactive owner clear. A mark the
	// running turn holds counts from that turn's start too (a message queued before the clear runs after it), as one a
	// turn the node reported runs counts from that turn's start (node_turns.go); a queued input's place marks nothing.
	cleared := e.sessionClearedAtLocked(machine, session)
	add := func(m externalDataMark, since time.Time) {
		if m.reason != "" && (cleared.IsZero() || m.at.After(cleared) || since.After(cleared)) {
			merged = proto.MergeContentTaint(merged, proto.NewContentTaint(proto.TaintSourceClassFromReason(m.reason), m.reason, "", 1, false, m.at))
		}
	}
	for _, marks := range []map[externalDataKey]externalDataMark{e.extDataTurns, e.extDataShares, e.extDataTaken} {
		forTurnKeys(marks, machine, session, func(k externalDataKey, m externalDataMark) {
			if m.expired(now) {
				delete(marks, k)
				return
			}
			add(m, e.extDataRunning[session])
		})
	}
	for k, m := range e.extDataNode {
		if k.session == session && (machine == "" || k.machine == machine) && !m.expired(now) {
			add(m, time.Time{})
		}
	}
	for _, m := range e.extDataLines[session] {
		if !m.expired(now) && m.on(machine) {
			add(m, time.Time{})
		}
	}
	return merged
}

// ContextLineage returns the active causal lineage ID from ctx (RPC caller lineage first,
// then active causaltrace span lineage).
func ContextLineage(ctx context.Context) rpc.LineageID {
	if ctx == nil {
		return ""
	}
	if lin := rpc.CallerLineage(ctx); lin != "" {
		return lin
	}
	if lin := causaltrace.LineageOf(ctx); lin != "" {
		return rpc.LineageID(lin)
	}
	return ""
}

// PropagateTaint computes the transitive ContentTaint for a downstream hop from a parent session,
// context, extra provenance (e.g. queued relay/A2A/inbox item), and direct message text/source.
// Clean inputs with no tainted parent return nil.
func (e *Tracker) PropagateTaint(ctx context.Context, srcMachine, srcSession string, extra *proto.ContentTaint, text string, source *proto.MessageSource, lineage rpc.LineageID, sessionScoped bool, now time.Time) *proto.ContentTaint {
	now = e.at(now)
	effLineage := lineage
	if effLineage == "" {
		effLineage = ContextLineage(ctx)
	}
	var parent *proto.ContentTaint
	if srcSession != "" && e != nil {
		parent = proto.MergeContentTaint(parent, e.ContentTaintFor(srcMachine, srcSession, now))
	}
	if ctxTaint := ContentTaintFromContext(ctx); ctxTaint.Active() {
		parent = proto.MergeContentTaint(parent, ctxTaint)
	} else if IsExternalDataTurnContext(ctx) {
		parent = proto.MergeContentTaint(parent, proto.NewContentTaint(proto.TaintSourceUntrustedData, "external_data_turn", effLineage, 1, false, now))
	}
	if extra.Active() {
		parent = proto.MergeContentTaint(parent, extra)
	}
	var out *proto.ContentTaint
	if parent.Active() {
		out = parent.NextHop(effLineage, sessionScoped, now)
	}
	if reason := DetectExternalDataTurn(text, source, false); reason != "" {
		origin := reason
		if source != nil && strings.TrimSpace(source.Title) != "" {
			origin = strings.TrimSpace(source.Title)
		}
		direct := proto.NewContentTaint(proto.TaintSourceClassFromReason(reason), origin, effLineage, 1, sessionScoped, now)
		out = proto.MergeContentTaint(out, direct)
	}
	if out.Active() && sessionScoped {
		out.SessionScoped = true
	}
	return out
}

// ObserveTaintPivot records a node-reported execpolicy taint pivot event (or session clear)
// and republishes the lock-free "taint.execpolicy" breaker snapshot cache.
func (e *Tracker) ObserveTaintPivot(machine string, ev proto.TaintPivotEvent) {
	if e == nil || strings.TrimSpace(ev.Session) == "" {
		return
	}
	key := externalDataKey{machine: strings.TrimSpace(machine), session: strings.TrimSpace(ev.Session)}
	now := e.at(ev.ObservedAt)
	e.mu.Lock()
	if ev.Cleared || ev.Mode == proto.TaintExecPolicyOff || ev.PivotClass == "" {
		if e.pivotBreakers != nil {
			delete(e.pivotBreakers, key)
		}
		e.publishPivotBreakersLocked()
		e.mu.Unlock()
		return
	}
	if e.pivotBreakers == nil {
		e.pivotBreakers = map[externalDataKey]taintPivotRecord{}
	}
	for k, rec := range e.pivotBreakers {
		if now.Sub(rec.observedAt) > TaintPivotBreakerTTL {
			delete(e.pivotBreakers, k)
		}
	}
	if _, exists := e.pivotBreakers[key]; !exists && len(e.pivotBreakers) >= maxExternalDataMarks {
		e.prunePivotBreakersLocked(now)
	}
	e.pivotBreakers[key] = taintPivotRecord{
		mode:       ev.Mode,
		pivot:      ev.PivotClass,
		reason:     cmp.Or(strings.TrimSpace(ev.Reason), string(ev.PivotClass)),
		enforced:   ev.Enforced,
		observedAt: now,
	}
	e.publishPivotBreakersLocked()
	e.mu.Unlock()
}

// TaintExecPolicyBreakerSnapshots returns lock-free, zero-DB-I/O breakerreg snapshots for "taint.execpolicy",
// automatically decaying observations older than TaintPivotBreakerTTL.
func (e *Tracker) TaintExecPolicyBreakerSnapshots(now time.Time) []breakerreg.Snapshot {
	if e == nil {
		return breakerreg.SummarizeClosed(proto.BreakerTaintExecPolicy, nil, breakerreg.DefaultMaxActive)
	}
	now = e.at(now)
	if cache := e.pivotSnap.Load(); cache != nil && len(cache.active) > 0 {
		live := make([]breakerreg.Snapshot, 0, len(cache.active))
		for _, snap := range cache.active {
			if snap.Since().IsZero() || now.Sub(snap.Since()) <= TaintPivotBreakerTTL {
				live = append(live, snap)
			}
		}
		if len(live) > 0 {
			return breakerreg.SummarizeClosed(proto.BreakerTaintExecPolicy, live, breakerreg.DefaultMaxActive)
		}
	}
	return breakerreg.SummarizeClosed(proto.BreakerTaintExecPolicy, nil, breakerreg.DefaultMaxActive)
}

func (e *Tracker) publishPivotBreakersLocked() {
	if len(e.pivotBreakers) == 0 {
		e.pivotSnap.Store(&taintPivotCache{})
		return
	}
	active := make([]breakerreg.Snapshot, 0, len(e.pivotBreakers))
	for k, rec := range e.pivotBreakers {
		scope := k.session
		if k.machine != "" {
			scope = k.machine + "/" + k.session
		}
		st := breakerreg.StateDegraded
		if rec.enforced || rec.mode == proto.TaintExecPolicyEnforce {
			st = breakerreg.StatePaused
		}
		active = append(active, breakerreg.NewSnapshot(proto.BreakerTaintExecPolicy, scope, st, rec.observedAt, cmp.Or(rec.reason, string(rec.pivot))))
	}
	e.pivotSnap.Store(&taintPivotCache{active: active})
}

func (e *Tracker) pruneSessionTaintsLocked(now time.Time) {
	for k, entry := range e.sessionTaints {
		if !entry.taint.Active() || (!entry.taint.SessionScoped && now.Sub(entry.updatedAt) > ExternalDataTurnTTL) {
			delete(e.sessionTaints, k)
		}
	}
	for len(e.sessionTaints) >= maxExternalDataMarks {
		var oldestKey externalDataKey
		var oldestAt time.Time
		hasOldest := false
		for k, entry := range e.sessionTaints {
			if !hasOldest || entry.updatedAt.Before(oldestAt) || (entry.updatedAt.Equal(oldestAt) && k.before(oldestKey)) {
				oldestKey, oldestAt, hasOldest = k, entry.updatedAt, true
			}
		}
		if !hasOldest {
			break
		}
		delete(e.sessionTaints, oldestKey)
	}
}

func (e *Tracker) pruneClearedAtLocked(now time.Time) {
	for k, at := range e.clearedAt {
		if now.Sub(at) > ExternalDataTurnTTL {
			delete(e.clearedAt, k)
		}
	}
	for len(e.clearedAt) >= maxExternalDataMarks {
		var oldestKey externalDataKey
		var oldestAt time.Time
		hasOldest := false
		for k, at := range e.clearedAt {
			if !hasOldest || at.Before(oldestAt) || (at.Equal(oldestAt) && k.before(oldestKey)) {
				oldestKey, oldestAt, hasOldest = k, at, true
			}
		}
		if !hasOldest {
			break
		}
		delete(e.clearedAt, oldestKey)
	}
}

func (e *Tracker) prunePivotBreakersLocked(now time.Time) {
	for k, rec := range e.pivotBreakers {
		if now.Sub(rec.observedAt) > TaintPivotBreakerTTL {
			delete(e.pivotBreakers, k)
		}
	}
	for len(e.pivotBreakers) >= maxExternalDataMarks {
		var oldestKey externalDataKey
		var oldestAt time.Time
		hasOldest := false
		for k, rec := range e.pivotBreakers {
			if !hasOldest || rec.observedAt.Before(oldestAt) || (rec.observedAt.Equal(oldestAt) && k.before(oldestKey)) {
				oldestKey, oldestAt, hasOldest = k, rec.observedAt, true
			}
		}
		if !hasOldest {
			break
		}
		delete(e.pivotBreakers, oldestKey)
	}
}
