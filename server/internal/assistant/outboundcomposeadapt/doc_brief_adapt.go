package outboundcomposeadapt

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/outboundcompose"
	"github.com/nwverse/persona/server/internal/visiblewrite"
)

const docStaleLocalThreshold = 7 * 24 * time.Hour

// docBriefModeHost is an optional narrow capability satisfied by assistant's outboundComposeHost
// without expanding outboundcomposeadapt.Host's locked 4-method surface.
type docBriefModeHost interface {
	DocBriefMode(ctx context.Context) outboundcompose.Mode
}

// DocBriefRequest is an immutable input for Component.RunProposalDecisionBrief with zero exported
// struct fields.
type DocBriefRequest struct {
	machine         string
	session         string
	todoID          string
	actionID        string
	revision        uint64
	channel         string
	target          string
	docKey          string
	docTitle        string
	accountScope    string
	chatTitle       string
	ask             string
	incomingContext string
	rawBody         string
	purpose         visiblewrite.IntentPurpose
	operation       outboundcompose.DocOperation
	privacyScope    visiblewrite.PrivacyScope
	origin          visiblewrite.Origin
	verbatim        bool
	userEdited      bool
}

// DocBriefRequestOption configures optional fields on DocBriefRequest.
type DocBriefRequestOption func(*DocBriefRequest)

func WithDocBriefActionID(id string) DocBriefRequestOption {
	return func(r *DocBriefRequest) { r.actionID = strings.TrimSpace(id) }
}

func WithDocBriefRevision(rev uint64) DocBriefRequestOption {
	return func(r *DocBriefRequest) {
		if rev > 0 {
			r.revision = rev
		}
	}
}

func WithDocBriefTodoID(id string) DocBriefRequestOption {
	return func(r *DocBriefRequest) { r.todoID = strings.TrimSpace(id) }
}

func WithDocBriefAccountScope(scope string) DocBriefRequestOption {
	return func(r *DocBriefRequest) { r.accountScope = strings.TrimSpace(scope) }
}

func WithDocBriefChatTarget(channel, target, chatTitle string) DocBriefRequestOption {
	return func(r *DocBriefRequest) {
		r.channel = strings.TrimSpace(channel)
		r.target = strings.TrimSpace(target)
		r.chatTitle = strings.TrimSpace(chatTitle)
	}
}

func WithDocBriefAsk(ask string) DocBriefRequestOption {
	return func(r *DocBriefRequest) { r.ask = strings.TrimSpace(ask) }
}

func WithDocBriefDocTitle(title string) DocBriefRequestOption {
	return func(r *DocBriefRequest) { r.docTitle = strings.TrimSpace(title) }
}

func WithDocBriefDocKey(key string) DocBriefRequestOption {
	return func(r *DocBriefRequest) { r.docKey = strings.TrimSpace(key) }
}

func WithDocBriefPrivacyScope(scope visiblewrite.PrivacyScope) DocBriefRequestOption {
	return func(r *DocBriefRequest) {
		if scope.Valid() {
			r.privacyScope = scope
		}
	}
}

func WithDocBriefOrigin(origin visiblewrite.Origin) DocBriefRequestOption {
	return func(r *DocBriefRequest) {
		if origin.Valid() {
			r.origin = origin
		}
	}
}

func WithDocBriefIncomingContext(ctx string) DocBriefRequestOption {
	return func(r *DocBriefRequest) { r.incomingContext = strings.TrimSpace(ctx) }
}

func WithDocBriefVerbatim(v bool) DocBriefRequestOption {
	return func(r *DocBriefRequest) { r.verbatim = v }
}

func WithDocBriefUserEdited(v bool) DocBriefRequestOption {
	return func(r *DocBriefRequest) { r.userEdited = v }
}

// NewDocBriefRequest constructs an immutable DocBriefRequest. PrivacyScope defaults fail-closed to
// visiblewrite.PrivacyExternalShared for external documents.
func NewDocBriefRequest(
	machine, session string,
	purpose visiblewrite.IntentPurpose,
	op outboundcompose.DocOperation,
	rawBody string,
	opts ...DocBriefRequestOption,
) DocBriefRequest {
	req := DocBriefRequest{
		machine:      strings.TrimSpace(machine),
		session:      strings.TrimSpace(session),
		revision:     1,
		purpose:      purpose,
		operation:    op,
		rawBody:      rawBody,
		privacyScope: visiblewrite.PrivacyExternalShared,
		origin:       visiblewrite.OriginMain,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(&req)
		}
	}
	return req
}

func (r DocBriefRequest) Machine() string                         { return r.machine }
func (r DocBriefRequest) Session() string                         { return r.session }
func (r DocBriefRequest) ActionID() string                        { return r.actionID }
func (r DocBriefRequest) Revision() uint64                        { return r.revision }
func (r DocBriefRequest) DocKey() string                          { return r.docKey }
func (r DocBriefRequest) DocTitle() string                        { return r.docTitle }
func (r DocBriefRequest) AccountScope() string                    { return r.accountScope }
func (r DocBriefRequest) PrivacyScope() visiblewrite.PrivacyScope { return r.privacyScope }
func (r DocBriefRequest) Purpose() visiblewrite.IntentPurpose     { return r.purpose }
func (r DocBriefRequest) Operation() outboundcompose.DocOperation { return r.operation }
func (r DocBriefRequest) RawBody() string                         { return r.rawBody }

// DocBriefGenerator returns the component's isolated DocBriefGenerator (separate circuit breaker
// from IM/Inbox Composer).
func (c *Component) DocBriefGenerator() *outboundcompose.DocBriefGenerator {
	if c == nil {
		return nil
	}
	return c.docBrief
}

// DocWriteLedger returns the component's local zero-migration document write ledger.
func (c *Component) DocWriteLedger() *DocWriteLedger {
	if c == nil {
		return nil
	}
	return c.docLedger
}

func (c *Component) docBriefMode(ctx context.Context) outboundcompose.Mode {
	if c == nil || c.host == nil {
		return outboundcompose.ModeOff
	}
	if h, ok := c.host.(docBriefModeHost); ok {
		return outboundcompose.NormalizeMode(h.DocBriefMode(ctx))
	}
	return outboundcompose.ModeOff
}

// RecordNodeDocWrite extracts `/open-apis/docx/...` and `/open-apis/doc/...` write operations from
// MethodLarkSent params and records an anonymous `origin=agent` entry into the local DocWriteLedger
// (fail-open, zero network RPCs).
func (c *Component) RecordNodeDocWrite(rawParams json.RawMessage) bool {
	if c == nil || c.docLedger == nil {
		return false
	}
	docKey, tool, acctScope, ok := extractNodeLarkDocWrite(rawParams)
	if !ok {
		return false
	}
	return c.docLedger.Record(
		docKey,
		c.now(),
		"",
		visiblewrite.ProvenanceAgent,
		tool,
		acctScope,
		visiblewrite.PrivacyExternalShared,
	)
}

// RunProposalDecisionBrief orchestrates Persona's Phase 1.5 proposal Decision Brief pipeline:
// reads assistant.outbound_doc_brief_mode (off | shadow | enforce), gates strictly on external
// ChannelDoc + PurposeProposalReview + (DocOpNew | DocOpFullDraft), assembles a fail-closed local
// Context Pack (zero RPCs), queries the local DocWriteLedger, runs PrecheckProposalDoc +
// ComposeDecisionBrief, and records an agent write into DocWriteLedger when enforce inserts a brief.
//
// In off or shadow mode, or on any eligibility miss / error / guard failure, FinalDoc() is always
// 100% byte-for-byte untouched rawBody.
func (c *Component) RunProposalDecisionBrief(ctx context.Context, req DocBriefRequest) outboundcompose.DocBriefResult {
	if c == nil || c.docBrief == nil {
		return outboundcompose.NewDocBriefGenerator(nil).ComposeDecisionBrief(
			ctx, visiblewrite.Envelope{}, req.operation, req.rawBody, outboundcompose.ContextPack{}, outboundcompose.DocPrecheckReport{},
			outboundcompose.WithDocBriefMode(outboundcompose.ModeOff),
		)
	}
	mode := c.docBriefMode(ctx)
	pol := visiblewrite.NewToolPolicy("doc_write", visiblewrite.AudienceHumanExternal, visiblewrite.WithFormat(visiblewrite.FormatMarkdown))
	scope := req.privacyScope
	if !scope.Valid() {
		scope = visiblewrite.PrivacyExternalShared
	}
	targetDest := req.docKey
	if targetDest == "" {
		targetDest = req.target
	}
	envOpts := []visiblewrite.EnvelopeOption{
		visiblewrite.WithActionID(req.actionID),
		visiblewrite.WithRevision(req.revision),
		visiblewrite.WithChannel(visiblewrite.ChannelDoc),
		visiblewrite.WithOrigin(req.origin),
		visiblewrite.WithPrivacyScope(scope),
		visiblewrite.WithAudienceRegister(visiblewrite.RegisterExecutive),
		visiblewrite.WithAsk(req.ask),
		visiblewrite.WithTarget(visiblewrite.NewPayloadTarget(visiblewrite.ChannelDoc, targetDest, visiblewrite.WithTargetAccountScope(req.accountScope))),
	}
	if req.purpose.Valid() {
		envOpts = append(envOpts, visiblewrite.WithIntent(visiblewrite.NewCommunicationIntent(req.purpose)))
	}
	env := visiblewrite.NewEnvelope(pol, req.rawBody, envOpts...)

	if mode == outboundcompose.ModeOff {
		return c.docBrief.ComposeDecisionBrief(
			ctx, env, req.operation, req.rawBody, outboundcompose.ContextPack{}, outboundcompose.DocPrecheckReport{},
			outboundcompose.WithDocBriefMode(outboundcompose.ModeOff),
		)
	}

	// Fail closed on PrivacyOwnerPrivate and any other ineligible request before touching local KB or ledger.
	if scope == visiblewrite.PrivacyOwnerPrivate {
		return c.docBrief.ComposeDecisionBrief(
			ctx, env, req.operation, req.rawBody, outboundcompose.ContextPack{}, outboundcompose.DocPrecheckReport{},
			outboundcompose.WithDocBriefMode(mode),
			outboundcompose.WithDocBriefTitle(req.docTitle),
			outboundcompose.WithDocBriefVerbatim(req.verbatim),
			outboundcompose.WithDocBriefUserEdited(req.userEdited),
		)
	}
	if eligible, _ := outboundcompose.CheckDocBriefEligibility(env, req.operation, req.rawBody, req.verbatim, req.userEdited); !eligible {
		return c.docBrief.ComposeDecisionBrief(
			ctx, env, req.operation, req.rawBody, outboundcompose.ContextPack{}, outboundcompose.DocPrecheckReport{},
			outboundcompose.WithDocBriefMode(mode),
			outboundcompose.WithDocBriefTitle(req.docTitle),
			outboundcompose.WithDocBriefVerbatim(req.verbatim),
			outboundcompose.WithDocBriefUserEdited(req.userEdited),
		)
	}

	ctxReq := NewContextRequest(
		req.machine, req.session, req.channel, req.target, scope, req.rawBody,
		WithTodoID(req.todoID),
		WithAccountScope(req.accountScope),
		WithChatTitle(req.chatTitle),
		WithAskText(req.ask),
		WithIncomingContext(req.incomingContext),
	)
	pack, humanCorpus := c.assembleContextPackWithCorpus(ctx, ctxReq)

	var localRecPtr *outboundcompose.DocWriteRecord
	if req.docKey != "" && c.docLedger != nil {
		if rec, ok := c.docLedger.Lookup(req.docKey, req.accountScope, scope); ok {
			localRecPtr = &rec
		}
	}
	precheck := outboundcompose.PrecheckProposalDoc(req.rawBody, humanCorpus, localRecPtr, c.now())

	// Enforce/shadow main route: when a hook dispatcher is wired (always in
	// production), the proposal-brief provider supplies the candidate and Core
	// re-validates/re-assembles it through the doc airlock. A nil hook keeps the
	// historical direct generator seam for tests/embedding.
	var res outboundcompose.DocBriefResult
	if c.hook != nil {
		res = c.composeDocBriefViaHook(ctx, mode, env, req, pack, precheck)
	} else {
		res = c.docBrief.ComposeDecisionBrief(
			ctx, env, req.operation, req.rawBody, pack, precheck,
			outboundcompose.WithDocBriefMode(mode),
			outboundcompose.WithDocBriefTitle(req.docTitle),
			outboundcompose.WithDocBriefVerbatim(req.verbatim),
			outboundcompose.WithDocBriefUserEdited(req.userEdited),
		)
	}

	if mode == outboundcompose.ModeEnforce && res.Inserted() && req.docKey != "" && c.docLedger != nil {
		c.docLedger.Record(req.docKey, c.now(), "", visiblewrite.ProvenanceAgent, "doc_brief", req.accountScope, scope)
	}
	return res
}

// CheckLocalDocLinks performs a strictly zero-RPC local lookup across document URLs referenced in
// text against the local DocWriteLedger, enforcing accountScope & PrivacyScope isolation (I6):
//   - ModeOff: returns (0, "") with zero disk/ledger access.
//   - ModeShadow: records anonymous telemetry when stale (>7d) agent-authored docs are referenced,
//     and returns (staleCount, "") with zero card changes.
//   - ModeEnforce: returns (staleCount, localized doc_stale_local_hint) when staleCount > 0.
func (c *Component) CheckLocalDocLinks(
	ctx context.Context,
	mode outboundcompose.Mode,
	text string,
	accountScope string,
	scope visiblewrite.PrivacyScope,
	lang i18n.Lang,
) (staleCount int, hint string) {
	if c == nil || c.docLedger == nil {
		return 0, ""
	}
	if !mode.Valid() {
		mode = c.docBriefMode(ctx)
	}
	if mode == outboundcompose.ModeOff || !scope.Valid() {
		return 0, ""
	}
	keys := ExtractDocRefKeys(text)
	if len(keys) == 0 {
		return 0, ""
	}
	now := c.now()
	for _, key := range keys {
		rec, ok := c.docLedger.Lookup(key, accountScope, scope)
		if !ok {
			continue
		}
		if rec.Origin() == visiblewrite.ProvenanceAgent && now.Sub(rec.LastWrittenAt()) > docStaleLocalThreshold {
			staleCount++
		}
	}

	// The document provider maintains its own anonymous reference ledger and can
	// emit brief.referenced_doc_stale. Core's account+scope ledger remains the
	// authoritative count (I6); the provider signal only additionally qualifies
	// the generic localized hint and never carries document identity into the
	// response.
	hookStale := hookReferencesStaleDoc(c.prepareDocStaleAnnotations(ctx, text, scope))

	if staleCount == 0 && !hookStale {
		return 0, ""
	}
	if ls, ok := c.sink.(*LogAndFileSink); ok && staleCount > 0 {
		ls.RecordDocLinkStaleCheck(
			mode,
			hashNormalizedAccountScope(accountScope),
			outboundcompose.HashAnonymous16(scope.String()),
			len(keys),
			staleCount,
			now,
		)
	}
	if mode == outboundcompose.ModeShadow {
		return staleCount, ""
	}
	return staleCount, i18n.T(lang, "assistant-outbound.doc_stale_local_hint")
}
