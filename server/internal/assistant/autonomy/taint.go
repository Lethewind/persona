package autonomy

import (
	"context"
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/autonomy/taint"
	"github.com/nwverse/persona/server/internal/breakerreg"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// The external-data taint engine lives in package taint. An Engine keeps a Tracker, whose methods it forwards below,
// and these forward the package's functions for callers outside autonomy.

// WithExternalDataTurnContext marks ctx as executing inside an untrusted external-data turn.
func WithExternalDataTurnContext(ctx context.Context) context.Context {
	return taint.WithExternalDataTurnContext(ctx)
}

// IsExternalDataTurnContext reports whether ctx was tagged as an untrusted external-data turn.
func IsExternalDataTurnContext(ctx context.Context) bool { return taint.IsExternalDataTurnContext(ctx) }

// MarkIndirectCtx returns ctx tagged as an indirect external-data turn when indirect is true.
func MarkIndirectCtx(ctx context.Context, indirect bool) context.Context {
	return taint.MarkIndirectCtx(ctx, indirect)
}

// DetectExternalDataTurn is the reason a dispatched turn's text, MessageSource and meeting flag show untrusted
// third-party content, or "" (taint.DetectExternalDataTurn).
func DetectExternalDataTurn(text string, source *proto.MessageSource, isMeeting bool) string {
	return taint.DetectExternalDataTurn(text, source, isMeeting)
}

// tracker is e's taint tracking: nil for a nil Engine, whose taint methods do nothing and report no taint, as a nil
// Tracker's.
func (e *Engine) tracker() *taint.Tracker {
	if e == nil {
		return nil
	}
	return &e.extData
}

// TrackTurnSource is taint.Tracker.TrackTurnSource.
func (e *Engine) TrackTurnSource(machine string, p map[string]any, source *proto.MessageSource, isMeeting bool, now time.Time) {
	e.tracker().TrackTurnSource(machine, p, source, isMeeting, now)
}

// TrackSendAnswer is taint.Tracker.TrackSendAnswer.
func (e *Engine) TrackSendAnswer(machine string, p map[string]any, res json.RawMessage, answered, refused bool, now time.Time) {
	e.tracker().TrackSendAnswer(machine, p, res, answered, refused, now)
}

// RestoreRelayMark is taint.Tracker.RestoreRelayMark.
func (e *Engine) RestoreRelayMark(session, id, text string, source *proto.MessageSource, queued bool, tried ...time.Time) {
	e.tracker().RestoreRelayMark(session, id, text, source, queued, tried...)
}

// MarkExternalDataTurn is taint.Tracker.MarkExternalDataTurn.
func (e *Engine) MarkExternalDataTurn(machine, session, reason string, now time.Time) {
	e.tracker().MarkExternalDataTurn(machine, session, reason, now)
}

// MarkExternalDataTurnForMessage is taint.Tracker.MarkExternalDataTurnForMessage.
func (e *Engine) MarkExternalDataTurnForMessage(machine, session, clientMsgID, reason string, now time.Time) {
	e.tracker().MarkExternalDataTurnForMessage(machine, session, clientMsgID, reason, now)
}

// NoteExternalDataEchoJSON is taint.Tracker.NoteExternalDataEchoJSON.
func (e *Engine) NoteExternalDataEchoJSON(machine, method string, params json.RawMessage) {
	e.tracker().NoteExternalDataEchoJSON(machine, method, params)
}

// NoteNodeTurnJSON is taint.Tracker.NoteNodeTurnJSON.
func (e *Engine) NoteNodeTurnJSON(machine string, p json.RawMessage) {
	e.tracker().NoteNodeTurnJSON(machine, p)
}

// TrackInputQueued is taint.Tracker.TrackInputQueued.
func (e *Engine) TrackInputQueued(machine string, p map[string]any, res json.RawMessage, now time.Time) {
	e.tracker().TrackInputQueued(machine, p, res, now)
}

// NoteExternalDataQueue is taint.Tracker.NoteExternalDataQueue.
func (e *Engine) NoteExternalDataQueue(machine, session, status string, queued int) {
	e.tracker().NoteExternalDataQueue(machine, session, status, queued)
}

// NoteExternalDataTurnStarted is taint.Tracker.NoteExternalDataTurnStarted.
func (e *Engine) NoteExternalDataTurnStarted(machine, session string) {
	e.tracker().NoteExternalDataTurnStarted(machine, session)
}

// NoteExternalDataTurnListed is taint.Tracker.NoteExternalDataTurnListed.
func (e *Engine) NoteExternalDataTurnListed(machine, session string, newTurn bool) {
	e.tracker().NoteExternalDataTurnListed(machine, session, newTurn)
}

// ClearExternalDataTurnOnTurnEnded is taint.Tracker.ClearExternalDataTurnOnTurnEnded.
func (e *Engine) ClearExternalDataTurnOnTurnEnded(machine, session string) {
	e.tracker().ClearExternalDataTurnOnTurnEnded(machine, session)
}

// ClearExternalDataTurn is taint.Tracker.ClearExternalDataTurn.
func (e *Engine) ClearExternalDataTurn(machine, session string) {
	e.tracker().ClearExternalDataTurn(machine, session)
}

// ClearExternalDataTurnForHumanSend is taint.Tracker.ClearExternalDataTurnForHumanSend.
func (e *Engine) ClearExternalDataTurnForHumanSend(machine, session, clientMsgID, text string, now time.Time) {
	e.tracker().ClearExternalDataTurnForHumanSend(machine, session, clientMsgID, text, now)
}

// PrepareOwnerSend applies the same owner boundary to the tracker and the
// outgoing message. Forward any retained content instead of clearing it on the node.
func (e *Engine) PrepareOwnerSend(machine, session, id, text string, params map[string]any, now time.Time) {
	e.ClearExternalDataTurnForHumanSend(machine, session, id, text, now)
	taint.PutContentTaint(params, e.ContentTaintFor(machine, session, now))
	taint.AttachOwnerClearParam(params, text)
}

// ClearExternalDataTurnForMessage is taint.Tracker.ClearExternalDataTurnForMessage.
func (e *Engine) ClearExternalDataTurnForMessage(ctx context.Context, machine, session, clientMsgID string) {
	e.tracker().ClearExternalDataTurnForMessage(ctx, machine, session, clientMsgID)
}

// ClearExternalDataTurnForUserSpoke is taint.Tracker.ClearExternalDataTurnForUserSpoke.
func (e *Engine) ClearExternalDataTurnForUserSpoke(ctx context.Context, machine, session, clientMsgID, text string) {
	e.tracker().ClearExternalDataTurnForUserSpoke(ctx, machine, session, clientMsgID, text)
}

// HasExternalDataTurn is taint.Tracker.HasExternalDataTurn.
func (e *Engine) HasExternalDataTurn(machine, session string, now time.Time) bool {
	return e.tracker().HasExternalDataTurn(machine, session, now)
}

// NoteSendTurn is taint.Tracker.NoteSendTurn.
func (e *Engine) NoteSendTurn(machine, session, clientMsgID, text string, viaMarked bool, now time.Time) {
	e.tracker().NoteSendTurn(machine, session, clientMsgID, text, viaMarked, now)
}

// NoteFirstTurn is taint.Tracker.NoteFirstTurn.
func (e *Engine) NoteFirstTurn(machine, session, clientMsgID, text string, viaMarked bool, now time.Time) {
	e.tracker().NoteFirstTurn(machine, session, clientMsgID, text, viaMarked, now)
}

// WithContentTaintContext attaches ct to ctx for in-process delegation chains.
func WithContentTaintContext(ctx context.Context, ct *proto.ContentTaint) context.Context {
	return taint.WithContentTaintContext(ctx, ct)
}

// ContentTaintFromContext returns any active ContentTaint attached to ctx.
func ContentTaintFromContext(ctx context.Context) *proto.ContentTaint {
	return taint.ContentTaintFromContext(ctx)
}

// PutContentTaint merges ct into params[proto.ParamContentTaint] when active.
func PutContentTaint(params map[string]any, ct *proto.ContentTaint) {
	taint.PutContentTaint(params, ct)
}

// StripContentTaintParams removes all content_taint and clear_content_taint keys case-insensitively.
func (*Engine) StripContentTaintParams(params map[string]any) {
	taint.StripContentTaintParams(params)
}

// PutContentTaint merges ct into params[proto.ParamContentTaint] when active.
func (*Engine) PutContentTaint(params map[string]any, ct *proto.ContentTaint) {
	taint.PutContentTaint(params, ct)
}

// ForwardContentTaintParam copies any active content_taint from src onto dst.
func (*Engine) ForwardContentTaintParam(dst, src map[string]any) {
	taint.ForwardContentTaintParam(dst, src)
}

// AttachRelayCarryTaint attaches active ct onto params and records it on (machine, session) in Manager memory.
func (e *Engine) AttachRelayCarryTaint(machine, session string, params map[string]any, ct *proto.ContentTaint, now time.Time) {
	if !ct.Active() {
		return
	}
	taint.PutContentTaint(params, ct)
	e.tracker().SetSessionContentTaint(machine, session, ct, now)
}

// AttachOwnerClearParam marks params with clear_content_taint=true when the owner message is clean.
func AttachOwnerClearParam(params map[string]any, text string) {
	taint.AttachOwnerClearParam(params, text)
}

// AttachOwnerClearParam marks params with clear_content_taint=true when the owner message is clean.
func (*Engine) AttachOwnerClearParam(params map[string]any, text string) {
	taint.AttachOwnerClearParam(params, text)
}

// DetectExternalDataTurn forwards taint.DetectExternalDataTurn for callers holding an Engine.
func (*Engine) DetectExternalDataTurn(text string, source *proto.MessageSource, isMeeting bool) string {
	return taint.DetectExternalDataTurn(text, source, isMeeting)
}

// PropagateTaskTaint computes session-scoped worker taint from a parent session, optional inbox item/origin,
// context provenance, and prompt/message text.
func (e *Engine) PropagateTaskTaint(ctx context.Context, srcMachine, srcSession, inboxItem, origin, text string, now time.Time) *proto.ContentTaint {
	return e.PropagateTaskTaintMulti(ctx, srcMachine, []string{srcSession}, inboxItem, origin, text, now)
}

// PropagateTaskTaintMulti merges taint from all candidate parent sessions (e.g. supervisor and todo.Origin),
// optional inbox item/origin, context provenance, and prompt/message text.
func (e *Engine) PropagateTaskTaintMulti(ctx context.Context, srcMachine string, srcSessions []string, inboxItem, origin, text string, now time.Time) *proto.ContentTaint {
	var extra *proto.ContentTaint
	if inboxItem != "" || origin == "inbox" {
		src := inboxItem
		if src == "" {
			src = "inbox"
		}
		extra = proto.NewContentTaint(proto.TaintSourceInbox, src, taint.ContextLineage(ctx), 1, true, now)
	}
	var merged *proto.ContentTaint
	seen := map[string]bool{}
	for _, s := range srcSessions {
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		if ct := e.tracker().ContentTaintFor(srcMachine, s, now); ct.Active() {
			merged = proto.MergeContentTaint(merged, ct)
		}
	}
	extra = proto.MergeContentTaint(merged, extra)
	return e.tracker().PropagateTaint(ctx, "", "", extra, text, nil, "", true, now)
}

// PropagateAndAttachTaskTaint computes task worker taint and attaches it onto params when active.
func (e *Engine) PropagateAndAttachTaskTaint(ctx context.Context, srcMachine string, srcSessions []string, inboxItem, origin, text string, params map[string]any, now time.Time) *proto.ContentTaint {
	ct := e.PropagateTaskTaintMulti(ctx, srcMachine, srcSessions, inboxItem, origin, text, now)
	if ct.Active() {
		taint.PutContentTaint(params, ct)
	}
	return ct
}

// RecordSessionTaintFromParams records any active content_taint from params onto (machine, session).
func (e *Engine) RecordSessionTaintFromParams(machine, session string, params map[string]any, now time.Time) {
	e.tracker().RecordSessionTaintFromParams(machine, session, params, now)
}

// ClearSessionPivotBreaker clears any active "taint.execpolicy" breaker entry when a session/task ends.
func (e *Engine) ClearSessionPivotBreaker(machine, session string) {
	e.tracker().ClearSessionPivotBreaker(machine, session)
}

// ContentTaintFor returns the active ContentTaint for (machine, session), or nil when clean.
func (e *Engine) ContentTaintFor(machine, session string, now time.Time) *proto.ContentTaint {
	return e.tracker().ContentTaintFor(machine, session, now)
}

// SetSessionContentTaint monotonically records ct on (machine, session).
func (e *Engine) SetSessionContentTaint(machine, session string, ct *proto.ContentTaint, now time.Time) {
	e.tracker().SetSessionContentTaint(machine, session, ct, now)
}

// ClearSessionContentTaint removes active content taint and pivot breaker state for (machine, session).
func (e *Engine) ClearSessionContentTaint(machine, session string, now time.Time) {
	e.tracker().ClearSessionContentTaint(machine, session, now)
}

// PropagateTaint computes the transitive ContentTaint for a downstream hop.
func (e *Engine) PropagateTaint(ctx context.Context, srcMachine, srcSession string, extra *proto.ContentTaint, text string, source *proto.MessageSource, lineage rpc.LineageID, sessionScoped bool, now time.Time) *proto.ContentTaint {
	return e.tracker().PropagateTaint(ctx, srcMachine, srcSession, extra, text, source, lineage, sessionScoped, now)
}

// ObserveTaintPivot records a node-reported execpolicy taint pivot event into the Manager breaker cache.
func (e *Engine) ObserveTaintPivot(machine string, ev proto.TaintPivotEvent) {
	e.tracker().ObserveTaintPivot(machine, ev)
}

// TaintExecPolicyBreakerSnapshots returns lock-free breakerreg snapshots for "taint.execpolicy".
func (e *Engine) TaintExecPolicyBreakerSnapshots(now time.Time) []breakerreg.Snapshot {
	return e.tracker().TaintExecPolicyBreakerSnapshots(now)
}
