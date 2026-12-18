package outboundcomposeadapt

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/larkfamily"
	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/outboundcompose"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/visiblewrite"
)

const (
	defaultMaxConcurrentShadow = 4
	defaultMaxConcurrentAsync  = 16
)

// ShadowRequest is an immutable request to run the full outbound compose pipeline asynchronously
// in shadow mode (zero visible card/draft changes).
type ShadowRequest struct {
	envelope   visiblewrite.Envelope
	contextReq ContextRequest
	deadline   time.Duration
	verbatim   bool
	userEdited bool
}

// ShadowOption configures optional fields on ShadowRequest.
type ShadowOption func(*ShadowRequest)

func WithShadowDeadline(d time.Duration) ShadowOption {
	return func(r *ShadowRequest) {
		if d > 0 {
			r.deadline = d
		}
	}
}

func WithShadowVerbatim(v bool) ShadowOption {
	return func(r *ShadowRequest) { r.verbatim = v }
}

func WithShadowUserEdited(v bool) ShadowOption {
	return func(r *ShadowRequest) { r.userEdited = v }
}

// NewShadowRequest constructs an immutable ShadowRequest.
func NewShadowRequest(env visiblewrite.Envelope, ctxReq ContextRequest, opts ...ShadowOption) ShadowRequest {
	req := ShadowRequest{
		envelope:   env,
		contextReq: ctxReq,
		deadline:   outboundcompose.DefaultIMDeadline,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(&req)
		}
	}
	return req
}

func (r ShadowRequest) Envelope() visiblewrite.Envelope { return r.envelope }
func (r ShadowRequest) ContextReq() ContextRequest      { return r.contextReq }
func (r ShadowRequest) Deadline() time.Duration         { return r.deadline }
func (r ShadowRequest) Verbatim() bool                  { return r.verbatim }
func (r ShadowRequest) UserEdited() bool                { return r.userEdited }

// AsyncPublishRequest is an immutable input for RunAsyncDetached: the decoupled async pipeline
// that returns a pendingActionID immediately, runs compose/fallback within deadline in the
// background, freezes the immutable payload hash, and publishes the card ONCE.
type AsyncPublishRequest struct {
	actionID   string
	cardID     string
	dedupScope string
	envelope   visiblewrite.Envelope
	contextReq ContextRequest
	deadline   time.Duration
	verbatim   bool
	userEdited bool
	mode       outboundcompose.Mode
	onAbort    func(context.Context)
}

// AsyncPublishOption configures optional fields on AsyncPublishRequest.
type AsyncPublishOption func(*AsyncPublishRequest)

func WithAsyncCardID(cardID string) AsyncPublishOption {
	return func(r *AsyncPublishRequest) {
		if s := strings.TrimSpace(cardID); s != "" {
			r.cardID = s
		}
	}
}

func WithAsyncDedupScope(scope string) AsyncPublishOption {
	return func(r *AsyncPublishRequest) {
		if s := strings.TrimSpace(scope); s != "" {
			r.dedupScope = s
		}
	}
}

func WithAsyncDeadline(d time.Duration) AsyncPublishOption {
	return func(r *AsyncPublishRequest) {
		if d > 0 {
			r.deadline = d
		}
	}
}

func WithAsyncMode(mode outboundcompose.Mode) AsyncPublishOption {
	return func(r *AsyncPublishRequest) {
		if mode.Valid() {
			r.mode = mode
		}
	}
}

func WithAsyncVerbatim(v bool) AsyncPublishOption {
	return func(r *AsyncPublishRequest) { r.verbatim = v }
}

func WithAsyncUserEdited(v bool) AsyncPublishOption {
	return func(r *AsyncPublishRequest) { r.userEdited = v }
}

// WithAsyncOnAbort registers a cleanup callback invoked if background publishFn panics before
// settling, allowing callers to finalize pre-written journal entries without adding extra recover
// sites outside outboundcomposeadapt.
func WithAsyncOnAbort(fn func(context.Context)) AsyncPublishOption {
	return func(r *AsyncPublishRequest) { r.onAbort = fn }
}

// NewAsyncPublishRequest constructs an immutable AsyncPublishRequest.
func NewAsyncPublishRequest(actionID string, env visiblewrite.Envelope, ctxReq ContextRequest, opts ...AsyncPublishOption) AsyncPublishRequest {
	id := strings.TrimSpace(actionID)
	if id == "" {
		id = env.ActionID()
	}
	if id == "" {
		id = newPendingActionID()
	}
	req := AsyncPublishRequest{
		actionID:   id,
		envelope:   env,
		contextReq: ctxReq,
		deadline:   outboundcompose.DefaultIMDeadline,
		mode:       outboundcompose.ModeEnforce,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(&req)
		}
	}
	return req
}

func (r AsyncPublishRequest) ActionID() string                { return r.actionID }
func (r AsyncPublishRequest) CardID() string                  { return r.cardID }
func (r AsyncPublishRequest) DedupScope() string              { return r.dedupScope }
func (r AsyncPublishRequest) Envelope() visiblewrite.Envelope { return r.envelope }
func (r AsyncPublishRequest) ContextReq() ContextRequest      { return r.contextReq }
func (r AsyncPublishRequest) Deadline() time.Duration         { return r.deadline }
func (r AsyncPublishRequest) Verbatim() bool                  { return r.verbatim }
func (r AsyncPublishRequest) UserEdited() bool                { return r.userEdited }
func (r AsyncPublishRequest) Mode() outboundcompose.Mode      { return r.mode }

// WithOnAbort returns a copy of r with the given abort callback set.
func (r AsyncPublishRequest) WithOnAbort(fn func(context.Context)) AsyncPublishRequest {
	r.onAbort = fn
	return r
}

// FrozenPublishResult is the immutable, hash-bound payload handed once to the card publisher after
// background compose or baseline fallback completes (Invariant I1: never mutated after publication).
type FrozenPublishResult struct {
	pendingActionID         string
	finalText               string
	baselineText            string
	composed                bool
	usedBaseline            bool
	dialectResidual         bool
	dialectResidualCount    int
	baselineDialectResidual bool
	groupReview             outboundcompose.GroupReviewReport
	baselineGroupReview     outboundcompose.GroupReviewReport
	rendererVersion         string
	canonicalPayloadHash    string
	outcome                 outboundcompose.ComposeOutcome
	// hookAnnotations/hookGuardCodes carry the legal, classified signals from the
	// outboundhook provider whose candidate was screened. They are advisory
	// hints only; Core's own Group Review / airlock evaluation stays authoritative.
	hookAnnotations []HookAnnotation
	hookGuardCodes  []string
}

// HookAnnotation is the adapter-local, body-free view of a provider annotation.
// Only the closed code and severity survive; provider prose is dropped so a
// provider-controlled message can never reach logs or card text unchanged.
type HookAnnotation struct {
	code     string
	severity string
}

func newHookAnnotation(code, severity string) HookAnnotation {
	return HookAnnotation{code: code, severity: severity}
}

// Code returns the allowlisted annotation classification code.
func (a HookAnnotation) Code() string { return a.code }

// Severity returns the closed severity token (for example "soft").
func (a HookAnnotation) Severity() string { return a.severity }

func (f FrozenPublishResult) PendingActionID() string   { return f.pendingActionID }
func (f FrozenPublishResult) FinalText() string         { return f.finalText }
func (f FrozenPublishResult) BaselineText() string      { return f.baselineText }
func (f FrozenPublishResult) Composed() bool            { return f.composed }
func (f FrozenPublishResult) UsedBaseline() bool        { return f.usedBaseline }
func (f FrozenPublishResult) DialectResidual() bool     { return f.dialectResidual }
func (f FrozenPublishResult) DialectResidualCount() int { return f.dialectResidualCount }
func (f FrozenPublishResult) HasDialectResidual() bool {
	return f.dialectResidual || f.dialectResidualCount > 0
}
func (f FrozenPublishResult) GroupReview() outboundcompose.GroupReviewReport { return f.groupReview }
func (f FrozenPublishResult) BaselineGroupReview() outboundcompose.GroupReviewReport {
	return f.baselineGroupReview
}

// EffectiveAnnotations returns (missingDecisionAsk, dialectResidual) matching the actual card text
// that survived caller post-validation. When composed text was rejected by post-validation
// (f.composed && !applied), it returns the baseline's own evaluation rather than leaking warnings
// computed for the rejected composed draft.
func (f FrozenPublishResult) EffectiveAnnotations(applied bool) (missingDecisionAsk, dialectResidual bool) {
	if f.composed && !applied {
		return f.baselineGroupReview.MissingDecisionAsk(), f.baselineDialectResidual
	}
	return f.groupReview.MissingDecisionAsk(), f.HasDialectResidual()
}

func (f FrozenPublishResult) RendererVersion() string                 { return f.rendererVersion }
func (f FrozenPublishResult) CanonicalPayloadHash() string            { return f.canonicalPayloadHash }
func (f FrozenPublishResult) Outcome() outboundcompose.ComposeOutcome { return f.outcome }

// HookAnnotations returns a defensive copy of the classified provider annotations.
func (f FrozenPublishResult) HookAnnotations() []HookAnnotation {
	return slices.Clone(f.hookAnnotations)
}

// HookGuardCodes returns a defensive copy of the provider guard codes.
func (f FrozenPublishResult) HookGuardCodes() []string {
	return slices.Clone(f.hookGuardCodes)
}

// ComponentOption configures a Component instance.
type ComponentOption func(*Component)

func WithClock(now func() time.Time) ComponentOption {
	return func(c *Component) {
		if now != nil {
			c.now = now
		}
	}
}

func WithTelemetrySink(sink outboundcompose.TelemetrySink) ComponentOption {
	return func(c *Component) {
		if sink != nil {
			c.sink = sink
		}
	}
}

func WithMaxConcurrentShadow(n int) ComponentOption {
	return func(c *Component) {
		if n > 0 {
			c.shadowCap = n
		}
	}
}

// ShadowDraftInput is an immutable builder input for RunShadowDraft with zero exported fields.
type ShadowDraftInput struct {
	machine           string
	session           string
	todoID            string
	actionID          string
	revision          uint64
	toolName          string
	channel           string
	target            string
	accountScope      string
	chatTitle         string
	draft             string
	ask               string
	incomingCtx       string
	origin            visiblewrite.Origin
	deadline          time.Duration
	mentions          []connectorwire.OutboundMention
	replyTo           string
	replyInThread     bool
	sender            string
	internalWorkspace bool
}

// ShadowDraftOption configures optional fields on ShadowDraftInput.
type ShadowDraftOption func(*ShadowDraftInput)

func WithShadowDraftRevision(rev uint64) ShadowDraftOption {
	return func(in *ShadowDraftInput) {
		if rev > 0 {
			in.revision = rev
		}
	}
}

func WithShadowDraftTodoID(id string) ShadowDraftOption {
	return func(in *ShadowDraftInput) { in.todoID = strings.TrimSpace(id) }
}

func WithShadowDraftAccountScope(scope string) ShadowDraftOption {
	return func(in *ShadowDraftInput) { in.accountScope = strings.TrimSpace(scope) }
}

func WithShadowDraftChatTitle(title string) ShadowDraftOption {
	return func(in *ShadowDraftInput) { in.chatTitle = strings.TrimSpace(title) }
}

func WithShadowDraftAsk(ask string) ShadowDraftOption {
	return func(in *ShadowDraftInput) { in.ask = strings.TrimSpace(ask) }
}

func WithShadowDraftIncomingContext(ctx string) ShadowDraftOption {
	return func(in *ShadowDraftInput) { in.incomingCtx = strings.TrimSpace(ctx) }
}

func WithShadowDraftMentions(mentions []connectorwire.OutboundMention) ShadowDraftOption {
	return func(in *ShadowDraftInput) { in.mentions = slices.Clone(mentions) }
}

func WithShadowDraftReply(replyTo string, replyInThread bool) ShadowDraftOption {
	return func(in *ShadowDraftInput) {
		in.replyTo = strings.TrimSpace(replyTo)
		in.replyInThread = replyInThread
	}
}

func WithShadowDraftSender(sender string) ShadowDraftOption {
	return func(in *ShadowDraftInput) { in.sender = strings.TrimSpace(sender) }
}

func WithShadowDraftInternalWorkspace(internal bool) ShadowDraftOption {
	return func(in *ShadowDraftInput) { in.internalWorkspace = internal }
}

func WithShadowDraftDeadline(d time.Duration) ShadowDraftOption {
	return func(in *ShadowDraftInput) {
		if d > 0 {
			in.deadline = d
		}
	}
}

// NewShadowDraftInput constructs an immutable ShadowDraftInput.
func NewShadowDraftInput(
	machine, session, actionID, toolName, channel, target, draft string,
	origin visiblewrite.Origin,
	opts ...ShadowDraftOption,
) ShadowDraftInput {
	in := ShadowDraftInput{
		machine:  strings.TrimSpace(machine),
		session:  strings.TrimSpace(session),
		actionID: strings.TrimSpace(actionID),
		revision: 1,
		toolName: strings.TrimSpace(toolName),
		channel:  strings.TrimSpace(channel),
		target:   strings.TrimSpace(target),
		draft:    draft,
		origin:   origin,
		deadline: outboundcompose.DefaultIMDeadline,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(&in)
		}
	}
	return in
}

// MessageSendShadowEligible enforces full shadow-vs-enforce privacy and identity parity for
// message_send drafts: skips owner privacy-review drafts, bot identity sends, and bot DMs.
// Because Lark supports cross-tenant/external groups and OutboundChatScopeGroup does not verify
// same-tenant membership, all targets fail closed with internalWorkspace=false
// (PrivacyExternalShared) until verified same-tenant metadata exists.
func MessageSendShadowEligible(
	identity string,
	protoOpts []proto.SenderOption,
	prepOptions []assistantwire.InboxOutboundOption,
	defaultSender proto.SenderKey,
	needsPrivacyReview bool,
) (eligible bool, internalWorkspace bool) {
	if needsPrivacyReview {
		return false, false
	}
	if !outboundvoice.ShouldApplyStyleAndAutoFix(identity, protoOpts, false) {
		return false, false
	}
	for _, opt := range prepOptions {
		if opt.ChatScope == connectorwire.OutboundChatScopeBotDM || isSelfChatOption(opt) {
			return false, false
		}
	}
	var chosen *assistantwire.InboxOutboundOption
	for i := range prepOptions {
		opt := &prepOptions[i]
		if defaultSender != "" && opt.Key == defaultSender {
			chosen = opt
			break
		}
	}
	if chosen != nil && !chosen.Disabled {
		if chosen.Identity == connectorwire.OutboundIdentityBot {
			return false, false
		}
		// Fail closed: Lark groups can be cross-tenant/external and OutboundChatScopeGroup
		// does not attest same-tenant membership.
		return true, false
	}
	if chosen == nil && outboundvoice.IsBotSenderKey(string(defaultSender)) {
		return false, false
	}
	hasEnabledUser := false
	for _, opt := range prepOptions {
		if !opt.Disabled && opt.Identity == connectorwire.OutboundIdentityUser {
			hasEnabledUser = true
			break
		}
	}
	if len(prepOptions) > 0 && !hasEnabledUser {
		return false, false
	}
	return true, false
}

// MessageSendComposeEligible enforces full shadow-vs-enforce privacy, identity, and self-chat
// parity for message_send drafts, including local KB self-chat and bot-chat exclusion.
// All eligible Lark targets fail closed to PrivacyExternalShared (internalWorkspace=false).
func (c *Component) MessageSendComposeEligible(
	identity string,
	protoOpts []proto.SenderOption,
	prepOptions []assistantwire.InboxOutboundOption,
	defaultSender proto.SenderKey,
	needsPrivacyReview bool,
	channel, target, chatTitle, ownerName string,
) (eligible bool, internalWorkspace bool) {
	ok, _ := MessageSendShadowEligible(identity, protoOpts, prepOptions, defaultSender, needsPrivacyReview)
	if !ok {
		return false, false
	}
	if c.isSelfChatTarget(channel, target, chatTitle, ownerName, prepOptions, defaultSender) {
		return false, false
	}
	return true, false
}

func isSelfChatOption(opt assistantwire.InboxOutboundOption) bool {
	if strings.EqualFold(strings.TrimSpace(opt.ResolvedTarget), "self") ||
		strings.EqualFold(strings.TrimSpace(opt.DispatchTarget), "self") {
		return true
	}
	if isSelfChatLabel(opt.ResolvedName) || isSelfChatLabel(opt.Detail) {
		return true
	}
	if opt.ChatScope == connectorwire.OutboundChatScopeOwnerDM {
		if ownerFromLabel := extractMeLabelName(opt.Label); ownerFromLabel != "" &&
			strings.EqualFold(ownerFromLabel, strings.TrimSpace(opt.ResolvedName)) {
			return true
		}
	}
	return false
}

func (c *Component) isSelfChatTarget(
	channel, target, chatTitle, ownerName string,
	prepOptions []assistantwire.InboxOutboundOption,
	defaultSender proto.SenderKey,
) bool {
	if strings.EqualFold(strings.TrimSpace(target), "self") || isSelfChatLabel(chatTitle) {
		return true
	}
	isGroup := false
	if primary := outboundvoice.PrimaryOption(prepOptions, defaultSender); primary != nil {
		if isSelfChatOption(*primary) {
			return true
		}
		isGroup = primary.ChatScope == connectorwire.OutboundChatScopeGroup
	}
	if !isGroup && strings.TrimSpace(ownerName) != "" && strings.TrimSpace(chatTitle) != "" &&
		strings.EqualFold(strings.TrimSpace(ownerName), strings.TrimSpace(chatTitle)) {
		return true
	}
	if c != nil && c.host != nil {
		if eng, _ := c.host.Knowledge(); eng != nil && eng.Store != nil {
			if chat := lookupSameChatLocal(eng.Store, channel, target); chat != nil {
				if chat.Kind == "bot" {
					return true
				}
				if chat.Kind == "dm" && len(chat.People) > 0 {
					allSelf := true
					for _, pid := range chat.People {
						p, ok := eng.Store.Person(pid)
						if !ok || p == nil || p.Status != "self" {
							allSelf = false
							break
						}
					}
					if allSelf {
						return true
					}
				}
			}
		}
	}
	return false
}

func isSelfChatLabel(raw string) bool {
	low := strings.ToLower(strings.TrimSpace(raw))
	if low == "" {
		return false
	}
	switch low {
	case "self", "myself", "self chat", "self-chat", "note to self", "saved messages", "file helper",
		"文件传输助手", "发给自己", "自己", "我（自己）", "我(自己)": // i18n-ignore: matches real Lark/WeChat self-chat display titles
		return true
	}
	return false
}

func extractMeLabelName(label string) string {
	s := strings.TrimSpace(label)
	for _, pair := range [][2]string{
		{"Me (", ")"},
		{"本人（", "）"}, // i18n-ignore: matches localized zh-Hans sender_user_label_named format
		{"本人(", ")"}, // i18n-ignore: matches localized zh-Hans sender_user_label_named variant
	} {
		if strings.HasPrefix(s, pair[0]) && strings.HasSuffix(s, pair[1]) {
			inner := strings.TrimSpace(s[len(pair[0]) : len(s)-len(pair[1])])
			if inner != "" && !strings.EqualFold(inner, "lark-cli") && !strings.EqualFold(inner, "plugin") {
				return inner
			}
		}
	}
	return ""
}

// ResolveInboxShadowTarget resolves a canonical chat/thread target and conservative workspace
// classification for an Inbox reply without falling back to raw item IDs.
// Because Lark groups can be cross-tenant/external and InboxLark.IsGroup does not attest
// same-tenant membership, all resolved Inbox targets fail closed with internalWorkspace=false
// (PrivacyExternalShared).
func ResolveInboxShadowTarget(source, larkFeedID string, larkIsGroup bool, connThread, mailThread, mailFrom string) (target string, internalWorkspace bool) {
	_ = larkIsGroup
	if feed := strings.TrimSpace(larkFeedID); feed != "" {
		return feed, false
	}
	if thread := strings.TrimSpace(connThread); thread != "" {
		if larkfamily.IsSource(source) {
			if chat := larkfamily.Chat(thread); chat != "" {
				return chat, false
			}
		}
		return thread, false
	}
	if mt := strings.TrimSpace(mailThread); mt != "" {
		return mt, false
	}
	return strings.TrimSpace(mailFrom), false
}

type inFlightPublishEntry struct {
	cardID string
	ready  chan struct{}
	err    error
}

// Component owns Persona's runtime outbound compose orchestration: shared Composer (circuit breaker +
// scoped ActionID+Revision dedup), local zero-RPC Context Pack assembly, bounded background shadow
// execution, and the decoupled async card-publish primitive.
type Component struct {
	host            Host
	composer        *outboundcompose.Composer
	docBrief        *outboundcompose.DocBriefGenerator
	docLedger       *DocWriteLedger
	sink            outboundcompose.TelemetrySink
	now             func() time.Time
	shadowCap       int
	asyncCap        int
	sem             chan struct{}
	asyncSem        chan struct{}
	inFlightMu      sync.Mutex
	inFlightPublish map[string]*inFlightPublishEntry
	hook            *HookShadow
	bridge          modeBridgeState
}

// New constructs a Component wired to Host's model_config.outbound.compose slot and anonymous
// log+file telemetry sink.
func New(host Host, opts ...ComponentOption) *Component {
	var completer outboundcompose.Completer
	if host != nil {
		completer = newAICompleter(host.ComposeModel)
	}
	return NewWithCompleter(host, completer, opts...)
}

// NewWithCompleter constructs a Component with an explicit Completer (useful for deterministic tests).
func NewWithCompleter(host Host, completer outboundcompose.Completer, opts ...ComponentOption) *Component {
	c := &Component{
		host:            host,
		now:             time.Now,
		shadowCap:       defaultMaxConcurrentShadow,
		asyncCap:        defaultMaxConcurrentAsync,
		inFlightPublish: make(map[string]*inFlightPublishEntry),
	}
	kbDir := ""
	if host != nil {
		_, kbDir = host.Knowledge()
		c.sink = NewLogAndFileSink(kbDir, host.Logf)
	}
	for _, opt := range opts {
		if opt != nil {
			opt(c)
		}
	}
	c.sem = make(chan struct{}, c.shadowCap)
	c.asyncSem = make(chan struct{}, c.asyncCap)
	c.composer = outboundcompose.NewComposer(
		completer,
		outboundcompose.WithTelemetrySink(c.sink),
		outboundcompose.WithClock(c.now),
	)
	var docSink outboundcompose.DocBriefTelemetrySink
	if ds, ok := c.sink.(outboundcompose.DocBriefTelemetrySink); ok {
		docSink = ds
	}
	c.docBrief = outboundcompose.NewDocBriefGenerator(
		completer,
		outboundcompose.WithDocBriefTelemetrySink(docSink),
		outboundcompose.WithDocBriefClock(c.now),
	)
	c.docLedger = NewDocWriteLedger(kbDir, c.now)
	return c
}

// Composer returns the underlying stateless outboundcompose.Composer.
func (c *Component) Composer() *outboundcompose.Composer { return c.composer }

// RunShadow executes the full Prepare + ContextPack + Dialect + Compose + Guard + Telemetry
// pipeline in a bounded background goroutine anchored to Host.RunCtx(), changing zero visible
// cards or drafts. Returns false without spawning a goroutine when mode is off or shadow capacity
// is saturated. Because RunShadow always discards composed output, telemetry is strictly recorded
// with ModeShadow so shadow discard runs are never misreported as enforce.
func (c *Component) RunShadow(ctx context.Context, req ShadowRequest) bool {
	if c == nil || c.host == nil {
		return false
	}
	return c.runShadowWithMode(c.host.ComposeMode(ctx), req)
}

func (c *Component) runShadowWithMode(mode outboundcompose.Mode, req ShadowRequest) bool {
	if c == nil || c.host == nil {
		return false
	}
	if !mode.Valid() || mode == outboundcompose.ModeOff {
		return false
	}
	select {
	case c.sem <- struct{}{}:
	default:
		return false
	}
	baseCtx := c.baseRunCtx()
	deadline := boundDeadline(req.envelope.Channel(), req.envelope.Origin(), req.deadline)
	go func() {
		defer func() {
			if r := recover(); r != nil {
				c.logPanic("shadow", r)
			}
			<-c.sem
		}()
		runCtx, cancel := context.WithTimeout(baseCtx, deadline)
		defer cancel()
		pack := c.AssembleContextPack(runCtx, req.contextReq)
		_ = c.composer.Compose(
			runCtx,
			req.envelope,
			pack,
			outboundcompose.WithComposeMode(outboundcompose.ModeShadow),
			outboundcompose.WithVerbatimRequest(req.verbatim),
			outboundcompose.WithUserEdited(req.userEdited),
		)
	}()
	return true
}

// RunShadowDraft builds the canonical Envelope and ContextRequest for a draft with fail-closed
// PrivacyScope classification and dispatches RunShadow asynchronously without blocking or touching
// visible cards.
func (c *Component) RunShadowDraft(ctx context.Context, mode outboundcompose.Mode, in ShadowDraftInput) bool {
	if c == nil || c.host == nil || strings.TrimSpace(in.draft) == "" {
		return false
	}
	if !mode.Valid() {
		mode = c.host.ComposeMode(ctx)
	}
	if !mode.Valid() || mode == outboundcompose.ModeOff {
		return false
	}
	ch, scope := resolveShadowChannelAndScope(in.channel, in.internalWorkspace)
	targetOpts := []visiblewrite.PayloadTargetOption{
		visiblewrite.WithTargetAccountScope(in.accountScope),
	}
	if in.replyTo != "" {
		targetOpts = append(targetOpts, visiblewrite.WithTargetReplyTo(in.replyTo))
	}
	if in.replyInThread {
		targetOpts = append(targetOpts, visiblewrite.WithTargetReplyInThread(true))
	}
	if in.sender != "" {
		targetOpts = append(targetOpts, visiblewrite.WithTargetSender(in.sender))
	}
	policy, ok := visiblewrite.LookupBuiltin(in.toolName)
	if !ok {
		policy = visiblewrite.NewToolPolicy(in.toolName, visiblewrite.AudienceHumanExternal)
	}
	envOpts := []visiblewrite.EnvelopeOption{
		visiblewrite.WithActionID(in.actionID),
		visiblewrite.WithRevision(in.revision),
		visiblewrite.WithChannel(ch),
		visiblewrite.WithOrigin(in.origin),
		visiblewrite.WithPrivacyScope(scope),
		visiblewrite.WithAsk(in.ask),
		visiblewrite.WithTarget(visiblewrite.NewPayloadTarget(ch, in.target, targetOpts...)),
	}
	if len(in.mentions) > 0 {
		refs := make([]visiblewrite.MentionRef, 0, len(in.mentions))
		for _, m := range in.mentions {
			refs = append(refs, visiblewrite.NewMentionRef(m.Ref, m.Name, ""))
		}
		envOpts = append(envOpts, visiblewrite.WithMentions(refs))
	}
	env := visiblewrite.NewEnvelope(policy, in.draft, envOpts...)
	ctxReq := NewContextRequest(
		in.machine, in.session, in.channel, in.target, scope, in.draft,
		WithTodoID(in.todoID),
		WithAccountScope(in.accountScope),
		WithChatTitle(in.chatTitle),
		WithAskText(in.ask),
		WithIncomingContext(in.incomingCtx),
	)
	return c.runShadowWithMode(mode, NewShadowRequest(env, ctxReq, WithShadowDeadline(in.deadline)))
}

// RunShadowMessageSend checks full shadow-vs-enforce privacy/identity parity for a message_send
// draft and dispatches RunShadowDraft asynchronously when eligible. Optional ownerName aligns
// self-chat filtering with enforce mode.
func (c *Component) RunShadowMessageSend(
	ctx context.Context, mode outboundcompose.Mode,
	machine, session, actionID, channel, target, accountScope, chatTitle, draft, ask string,
	identity string, protoOpts []proto.SenderOption, prepOptions []assistantwire.InboxOutboundOption,
	defaultSender proto.SenderKey, needsPrivacyReview bool,
	mentions []connectorwire.OutboundMention, replyTo string, replyInThread bool,
	ownerName ...string,
) bool {
	if mode == outboundcompose.ModeOff || strings.TrimSpace(draft) == "" {
		return false
	}
	owner := ""
	if len(ownerName) > 0 {
		owner = ownerName[0]
	}
	ok, internalWS := c.MessageSendComposeEligible(identity, protoOpts, prepOptions, defaultSender, needsPrivacyReview, channel, target, chatTitle, owner)
	if !ok {
		return false
	}
	return c.RunShadowDraft(ctx, mode, NewShadowDraftInput(
		machine, session, actionID, "message_send", channel, target, draft, visiblewrite.OriginMain,
		WithShadowDraftAccountScope(accountScope),
		WithShadowDraftChatTitle(chatTitle),
		WithShadowDraftAsk(ask),
		WithShadowDraftMentions(mentions),
		WithShadowDraftReply(replyTo, replyInThread),
		WithShadowDraftSender(string(defaultSender)),
		WithShadowDraftInternalWorkspace(internalWS),
		WithShadowDraftDeadline(outboundcompose.DefaultIMDeadline),
	))
}

// InboxShadowSnapshot is a strictly scalar, immutable value snapshot of an InboxItem captured
// while the caller holds its inbox mutex so background shadow dispatch never reads mutable
// InboxItem pointer fields after unlock (eliminating data races). All fields are unexported.
type InboxShadowSnapshot struct {
	itemID      string
	source      string
	account     string
	title       string
	incomingCtx string
	machine     string
	session     string
	todoID      string
	larkFeedID  string
	larkIsGroup bool
	connThread  string
	mailThread  string
	mailFrom    string
	fromMachine string
	fromSession string
	version     int
	draft       string
	ask         string
	mentions    []connectorwire.InboxMention
	valid       bool
}

// NewInboxShadowSnapshot constructs an immutable InboxShadowSnapshot from scalar values read
// under the inbox lock.
func NewInboxShadowSnapshot(
	itemID, source, account, title, incomingCtx string,
	machine, session, todoID string,
	larkFeedID string, larkIsGroup bool,
	connThread, mailThread, mailFrom string,
	fromMachine, fromSession string,
	version int, draft, ask string,
) InboxShadowSnapshot {
	if strings.TrimSpace(itemID) == "" || strings.TrimSpace(draft) == "" {
		return InboxShadowSnapshot{}
	}
	return InboxShadowSnapshot{
		itemID:      itemID,
		source:      source,
		account:     account,
		title:       title,
		incomingCtx: incomingCtx,
		machine:     machine,
		session:     session,
		todoID:      todoID,
		larkFeedID:  larkFeedID,
		larkIsGroup: larkIsGroup,
		connThread:  connThread,
		mailThread:  mailThread,
		mailFrom:    mailFrom,
		fromMachine: fromMachine,
		fromSession: fromSession,
		version:     version,
		draft:       draft,
		ask:         ask,
		valid:       true,
	}
}

func (s InboxShadowSnapshot) Valid() bool         { return s.valid }
func (s InboxShadowSnapshot) Machine() string     { return s.machine }
func (s InboxShadowSnapshot) Session() string     { return s.session }
func (s InboxShadowSnapshot) FromMachine() string { return s.fromMachine }
func (s InboxShadowSnapshot) FromSession() string { return s.fromSession }
func (s InboxShadowSnapshot) Draft() string       { return s.draft }

// WithDraft returns a copy of s with an updated draft text while keeping all other snapshot fields immutable.
func (s InboxShadowSnapshot) WithDraft(draft string) InboxShadowSnapshot {
	cp := s
	cp.draft = draft
	cp.valid = strings.TrimSpace(cp.itemID) != "" && strings.TrimSpace(draft) != ""
	return cp
}

// WithMentions returns a copy of s carrying structured reply mentions so Inbox composition protects
// every authorized @mention token.
func (s InboxShadowSnapshot) WithMentions(mentions []connectorwire.InboxMention) InboxShadowSnapshot {
	cp := s
	cp.mentions = slices.Clone(mentions)
	return cp
}

// ComposeInboxReply runs synchronous, deadline-bounded (30s) outbound composition for an Inbox
// reply suggestion or on-demand draft with fail-closed PrivacyExternalShared scope, ActionID
// "inbox:"+itemID, and Revision=expectedVersion, reusing the Component's shared Composer, dedup
// cache, circuit breaker, and anonymous telemetry sink.
func (c *Component) ComposeInboxReply(ctx context.Context, snap InboxShadowSnapshot) FrozenPublishResult {
	if c == nil || !snap.valid || strings.TrimSpace(snap.draft) == "" {
		return FrozenPublishResult{
			finalText:    snap.draft,
			baselineText: snap.draft,
			usedBaseline: true,
		}
	}
	target, internalWS := ResolveInboxShadowTarget(snap.source, snap.larkFeedID, snap.larkIsGroup, snap.connThread, snap.mailThread, snap.mailFrom)
	if target == "" {
		return FrozenPublishResult{
			finalText:    snap.draft,
			baselineText: snap.draft,
			usedBaseline: true,
		}
	}
	ch, scope := resolveShadowChannelAndScope(snap.source, internalWS)
	policy, ok := visiblewrite.LookupBuiltin("inbox_suggest")
	if !ok {
		policy = visiblewrite.NewToolPolicy("inbox_suggest", visiblewrite.AudienceHumanExternal)
	}
	actionID := "inbox:" + strings.TrimSpace(snap.itemID)
	envOpts := []visiblewrite.EnvelopeOption{
		visiblewrite.WithActionID(actionID),
		visiblewrite.WithRevision(uint64(max(1, snap.version))),
		visiblewrite.WithChannel(ch),
		visiblewrite.WithOrigin(visiblewrite.OriginInboxAgent),
		visiblewrite.WithPrivacyScope(scope),
		visiblewrite.WithAsk(snap.ask),
		visiblewrite.WithTarget(visiblewrite.NewPayloadTarget(ch, target, visiblewrite.WithTargetAccountScope(snap.account))),
	}
	if len(snap.mentions) > 0 {
		refs := make([]visiblewrite.MentionRef, 0, len(snap.mentions))
		for _, m := range snap.mentions {
			refs = append(refs, visiblewrite.NewMentionRef(string(m.ID), m.Name, ""))
		}
		envOpts = append(envOpts, visiblewrite.WithMentions(refs))
	}
	env := visiblewrite.NewEnvelope(policy, snap.draft, envOpts...)
	ctxReq := NewContextRequest(
		snap.machine, snap.session, snap.source, target, scope, snap.draft,
		WithTodoID(snap.todoID),
		WithAccountScope(snap.account),
		WithChatTitle(snap.title),
		WithAskText(snap.ask),
		WithIncomingContext(snap.incomingCtx),
		WithConversationShape(0, snap.larkIsGroup),
	)
	return c.ComposeSync(ctx, NewAsyncPublishRequest(
		actionID, env, ctxReq,
		WithAsyncMode(outboundcompose.ModeEnforce),
		WithAsyncDeadline(outboundcompose.DefaultInboxDeadline),
	))
}

// BuildMessageSendAsyncRequest builds a fail-closed PrivacyExternalShared AsyncPublishRequest for
// message_send with stable ActionID=sendID, Revision=1, optional purpose/verbatim/contextRefs,
// cardID, and in-flight dedup scope.
func BuildMessageSendAsyncRequest(
	machine, session, sendID, cardID, dedupScope string,
	channel, target, accountScope, chatTitle, draft, ask string,
	purpose visiblewrite.IntentPurpose,
	verbatim bool,
	priorThreadRef string,
	mentions []connectorwire.OutboundMention,
	replyTo string,
	replyInThread bool,
	defaultSender string,
	mode outboundcompose.Mode,
) AsyncPublishRequest {
	ch, scope := resolveShadowChannelAndScope(channel, false)
	targetOpts := []visiblewrite.PayloadTargetOption{
		visiblewrite.WithTargetAccountScope(accountScope),
	}
	if replyTo != "" {
		targetOpts = append(targetOpts, visiblewrite.WithTargetReplyTo(replyTo))
	}
	if replyInThread {
		targetOpts = append(targetOpts, visiblewrite.WithTargetReplyInThread(true))
	}
	if defaultSender != "" {
		targetOpts = append(targetOpts, visiblewrite.WithTargetSender(defaultSender))
	}
	policy, ok := visiblewrite.LookupBuiltin("message_send")
	if !ok {
		policy = visiblewrite.NewToolPolicy("message_send", visiblewrite.AudienceHumanExternal)
	}
	envOpts := []visiblewrite.EnvelopeOption{
		visiblewrite.WithActionID(sendID),
		visiblewrite.WithRevision(1),
		visiblewrite.WithChannel(ch),
		visiblewrite.WithOrigin(visiblewrite.OriginMain),
		visiblewrite.WithPrivacyScope(scope),
		visiblewrite.WithAsk(ask),
		visiblewrite.WithTarget(visiblewrite.NewPayloadTarget(ch, target, targetOpts...)),
	}
	if purpose.Valid() {
		envOpts = append(envOpts, visiblewrite.WithIntent(visiblewrite.NewCommunicationIntent(purpose)))
	}
	if ref := strings.TrimSpace(priorThreadRef); ref != "" {
		envOpts = append(envOpts, visiblewrite.WithContextRefs([]string{ref}))
	}
	if len(mentions) > 0 {
		refs := make([]visiblewrite.MentionRef, 0, len(mentions))
		for _, m := range mentions {
			refs = append(refs, visiblewrite.NewMentionRef(m.Ref, m.Name, ""))
		}
		envOpts = append(envOpts, visiblewrite.WithMentions(refs))
	}
	env := visiblewrite.NewEnvelope(policy, draft, envOpts...)
	ctxReq := NewContextRequest(
		machine, session, channel, target, scope, draft,
		WithAccountScope(accountScope),
		WithChatTitle(chatTitle),
		WithAskText(ask),
	)
	scopeKey := strings.TrimSpace(dedupScope)
	if scopeKey == "" {
		scopeKey = strings.TrimSpace(sendID)
	}
	return NewAsyncPublishRequest(
		sendID, env, ctxReq,
		WithAsyncCardID(cardID),
		WithAsyncDedupScope(scopeKey),
		WithAsyncMode(mode),
		WithAsyncVerbatim(verbatim),
		WithAsyncDeadline(outboundcompose.DefaultIMDeadline),
	)
}

// ComposeSync runs bounded synchronous outbound composition (used for one-shot non-live IM cards
// and Inbox replies) using the Component's shared Composer, dedup cache, and circuit breaker.
func (c *Component) ComposeSync(ctx context.Context, req AsyncPublishRequest) FrozenPublishResult {
	pendingID := req.cardID
	if pendingID == "" {
		pendingID = req.actionID
	}
	if pendingID == "" {
		pendingID = newPendingActionID()
	}
	env := req.envelope
	if env.ActionID() != req.actionID && req.actionID != "" {
		env = cloneEnvelopeWithActionID(env, req.actionID)
	}
	if c == nil || !req.mode.Valid() || req.mode == outboundcompose.ModeOff {
		return freezeDirectBaseline(pendingID, env)
	}
	if ctx == nil {
		ctx = c.baseRunCtx()
	}
	deadline := boundDeadline(env.Channel(), env.Origin(), req.deadline)
	runCtx, cancel := context.WithTimeout(ctx, deadline)
	defer cancel()
	pack := c.AssembleContextPack(runCtx, req.contextReq)
	// Enforce main route: when an outboundhook dispatcher is wired (always in
	// production via WithHookProviders, including core-only with zero providers),
	// candidates come from providers and are re-screened by the visiblewrite
	// airlock. Any failure fails open to the deterministic baseline; the legacy
	// Core LLM engine is never invoked on this route. A nil hook is the
	// test/embedding seam that keeps the historical direct-composer path.
	if req.mode == outboundcompose.ModeEnforce && c.hook != nil {
		return c.composeEnforceViaHook(runCtx, pendingID, env, pack, req)
	}
	res := c.composer.Compose(
		runCtx,
		env,
		pack,
		outboundcompose.WithComposeMode(req.mode),
		outboundcompose.WithVerbatimRequest(req.verbatim),
		outboundcompose.WithUserEdited(req.userEdited),
	)
	if req.mode == outboundcompose.ModeShadow {
		return freezeShadowBaselineResult(pendingID, env, pack, res)
	}
	return freezePublishResult(pendingID, env, pack, res)
}

// RunShadowInboxReply resolves the canonical Inbox target from an immutable InboxShadowSnapshot
// and dispatches RunShadowDraft for an accepted Inbox reply suggestion without blocking or
// modifying the visible card.
func (c *Component) RunShadowInboxReply(ctx context.Context, mode outboundcompose.Mode, snap InboxShadowSnapshot) bool {
	if !snap.valid || mode == outboundcompose.ModeOff || strings.TrimSpace(snap.draft) == "" {
		return false
	}
	target, internalWS := ResolveInboxShadowTarget(snap.source, snap.larkFeedID, snap.larkIsGroup, snap.connThread, snap.mailThread, snap.mailFrom)
	if target == "" {
		return false
	}
	return c.RunShadowDraft(ctx, mode, NewShadowDraftInput(
		snap.machine, snap.session, "inbox:"+snap.itemID, "inbox_suggest", snap.source, target, snap.draft, visiblewrite.OriginInboxAgent,
		WithShadowDraftRevision(uint64(max(1, snap.version))),
		WithShadowDraftTodoID(snap.todoID),
		WithShadowDraftAccountScope(snap.account),
		WithShadowDraftChatTitle(snap.title),
		WithShadowDraftAsk(snap.ask),
		WithShadowDraftIncomingContext(snap.incomingCtx),
		WithShadowDraftInternalWorkspace(internalWS),
		WithShadowDraftDeadline(outboundcompose.DefaultInboxDeadline),
	))
}

func resolveShadowChannelAndScope(channel string, internalWorkspace bool) (visiblewrite.Channel, visiblewrite.PrivacyScope) {
	switch strings.ToLower(strings.TrimSpace(channel)) {
	case "github", "web", "web_publish", "blog", "public":
		return visiblewrite.ChannelWebPublish, visiblewrite.PrivacyPublic
	case "mail", "email":
		return visiblewrite.ChannelEmail, visiblewrite.PrivacyExternalShared
	case "doc", "docs", "feishu_doc", "lark_doc":
		if internalWorkspace {
			return visiblewrite.ChannelDoc, visiblewrite.PrivacyInternalWorkspace
		}
		return visiblewrite.ChannelDoc, visiblewrite.PrivacyExternalShared
	default:
		if internalWorkspace {
			return visiblewrite.ChannelIM, visiblewrite.PrivacyInternalWorkspace
		}
		// Fail-closed default for external, DM, or unknown connectors.
		return visiblewrite.ChannelIM, visiblewrite.PrivacyExternalShared
	}
}

// RunAsyncDetached immediately returns pendingActionID without blocking the caller, runs
// Prepare + ContextPack + Dialect + Compose + Guard in a bounded background goroutine within the
// deadline (IM 8s / cap 10s; Inbox 30s), freezes the immutable payload with its canonical SHA-256
// hash, and invokes publishFn strictly ONCE.
// Mode semantics:
//   - ModeOff (or invalid): bypasses KB & LLM and publishes deterministic baseline directly.
//   - ModeShadow: runs compose for telemetry, but ALWAYS freezes and publishes baseline text.
//   - ModeEnforce: freezes and publishes composed output (or deterministic baseline on fallback).
func (c *Component) RunAsyncDetached(req AsyncPublishRequest, publishFn func(context.Context, FrozenPublishResult)) string {
	if strings.TrimSpace(req.dedupScope) != "" {
		id, _, _ := c.RunAsyncDetachedDeduplicated(req, nil, publishFn)
		return id
	}
	id, _, _ := c.runAsyncDetachedInternal(req, false, nil, publishFn)
	return id
}

// RunAsyncDetachedDeduplicated is RunAsyncDetached with in-process inFlightPublish deduplication
// keyed by req.DedupScope() (falling back to req.Envelope().ActionID(), then req.ActionID()).
// Concurrent or retried calls sharing an active dedup key return the same pendingCardID with
// deduplicated=true without invoking onOwned, spawning a second goroutine, or publishing a
// duplicate card (Invariant I3). If onOwned returns an error or panics, the reservation is cleaned
// up and waiting callers unblock cleanly without deadlocking.
func (c *Component) RunAsyncDetachedDeduplicated(
	req AsyncPublishRequest,
	onOwned func(pendingCardID string) error,
	publishFn func(context.Context, FrozenPublishResult),
) (pendingCardID string, deduplicated bool, err error) {
	return c.runAsyncDetachedInternal(req, true, onOwned, publishFn)
}

func (c *Component) runAsyncDetachedInternal(
	req AsyncPublishRequest,
	dedupEnabled bool,
	onOwned func(pendingCardID string) error,
	publishFn func(context.Context, FrozenPublishResult),
) (pendingCardID string, deduplicated bool, err error) {
	pendingID := req.cardID
	if pendingID == "" {
		pendingID = req.actionID
	}
	if pendingID == "" {
		pendingID = newPendingActionID()
	}
	if c == nil || publishFn == nil {
		return pendingID, false, nil
	}
	dedupKey := ""
	if dedupEnabled {
		dedupKey = strings.TrimSpace(req.dedupScope)
		if dedupKey == "" {
			dedupKey = strings.TrimSpace(req.envelope.ActionID())
		}
		if dedupKey == "" {
			dedupKey = strings.TrimSpace(req.actionID)
		}
	}
	var entry *inFlightPublishEntry
	if dedupKey != "" {
		for {
			c.inFlightMu.Lock()
			if existing, active := c.inFlightPublish[dedupKey]; active {
				c.inFlightMu.Unlock()
				<-existing.ready
				if existing.err == nil {
					return existing.cardID, true, nil
				}
				continue
			}
			entry = &inFlightPublishEntry{cardID: pendingID, ready: make(chan struct{})}
			c.inFlightPublish[dedupKey] = entry
			c.inFlightMu.Unlock()
			break
		}
	}
	var readyOnce sync.Once
	finishReady := func(readyErr error) {
		readyOnce.Do(func() {
			if entry == nil {
				return
			}
			if readyErr != nil {
				c.inFlightMu.Lock()
				if c.inFlightPublish[dedupKey] == entry {
					delete(c.inFlightPublish, dedupKey)
				}
				entry.err = readyErr
				c.inFlightMu.Unlock()
			}
			close(entry.ready)
		})
	}
	launched := false
	defer func() {
		if !launched {
			finishReady(errors.New("async publish aborted before launch"))
		}
	}()
	releaseInFlight := func() {
		if dedupKey == "" {
			return
		}
		c.inFlightMu.Lock()
		if c.inFlightPublish[dedupKey] == entry {
			delete(c.inFlightPublish, dedupKey)
		}
		c.inFlightMu.Unlock()
	}

	// Prepare execution context and envelope BEFORE running onOwned so a panic in setup never
	// leaves an orphaned journal entry or deadlocked dedup waiter.
	baseCtx := c.baseRunCtx()
	env := req.envelope
	if req.actionID != "" && env.ActionID() != req.actionID {
		env = cloneEnvelopeWithActionID(env, req.actionID)
	} else if env.ActionID() == "" {
		env = cloneEnvelopeWithActionID(env, pendingID)
	}
	deadline := boundDeadline(env.Channel(), env.Origin(), req.deadline)
	if onOwned != nil {
		if ownErr := onOwned(pendingID); ownErr != nil {
			finishReady(ownErr)
			return "", false, ownErr
		}
	}
	publishBaseline := func() {
		publishFn(baseCtx, freezeDirectBaseline(pendingID, env))
	}
	safeAbort := func() {
		if req.onAbort == nil {
			return
		}
		defer func() {
			if r := recover(); r != nil {
				c.logPanic("abort", r)
			}
		}()
		req.onAbort(baseCtx)
	}
	safePublishBaseline := func() {
		defer func() {
			if r := recover(); r != nil {
				c.logPanic("baseline publish", r)
				safeAbort()
			}
		}()
		publishBaseline()
	}

	// ModeOff bypasses KB, LLM, and background concurrency queue completely.
	if !req.mode.Valid() || req.mode == outboundcompose.ModeOff {
		launched = true
		finishReady(nil)
		go func() {
			defer releaseInFlight()
			safePublishBaseline()
		}()
		return pendingID, false, nil
	}

	// Bound concurrent async compose goroutines; if saturated, fail open immediately to baseline.
	select {
	case c.asyncSem <- struct{}{}:
	default:
		launched = true
		finishReady(nil)
		go func() {
			defer releaseInFlight()
			safePublishBaseline()
		}()
		return pendingID, false, nil
	}

	launched = true
	finishReady(nil)
	go func() {
		// Register releaseInFlight as the outermost defer so even a panic inside logPanic or
		// safePublishBaseline cannot leak the inFlightPublish reservation.
		defer releaseInFlight()
		published := false
		defer func() {
			<-c.asyncSem
			if r := recover(); r != nil {
				c.logPanic("async", r)
				if !published {
					published = true
					safePublishBaseline()
				} else {
					safeAbort()
				}
			}
		}()
		runCtx, cancel := context.WithTimeout(baseCtx, deadline)
		defer cancel()
		pack := c.AssembleContextPack(runCtx, req.contextReq)
		var frozen FrozenPublishResult
		if req.mode == outboundcompose.ModeEnforce && c.hook != nil {
			// Authoritative provider route with Core airlock re-screening and
			// strict fail-open baseline (never the legacy LLM engine).
			frozen = c.composeEnforceViaHook(runCtx, pendingID, env, pack, req)
		} else {
			res := c.composer.Compose(
				runCtx,
				env,
				pack,
				outboundcompose.WithComposeMode(req.mode),
				outboundcompose.WithVerbatimRequest(req.verbatim),
				outboundcompose.WithUserEdited(req.userEdited),
			)
			if req.mode == outboundcompose.ModeShadow {
				// Shadow mode NEVER exposes composed text to the publisher; freeze baseline while preserving telemetry.
				frozen = freezeShadowBaselineResult(pendingID, env, pack, res)
			} else {
				frozen = freezePublishResult(pendingID, env, pack, res)
			}
		}
		published = true
		publishFn(baseCtx, frozen)
	}()
	return pendingID, false, nil
}

func (c *Component) logPanic(scope string, r any) {
	if c != nil && c.host != nil {
		c.host.Logf("outbound compose %s panic: %v\n%s", scope, r, debug.Stack())
	}
}

func (c *Component) baseRunCtx() context.Context {
	if c.host != nil {
		if ctx := c.host.RunCtx(); ctx != nil {
			return ctx
		}
	}
	return context.Background()
}

func boundDeadline(ch visiblewrite.Channel, origin visiblewrite.Origin, requested time.Duration) time.Duration {
	if origin == visiblewrite.OriginInboxAgent || ch == visiblewrite.ChannelEmail || ch == visiblewrite.ChannelDoc {
		if requested <= 0 || requested > outboundcompose.DefaultInboxDeadline {
			return outboundcompose.DefaultInboxDeadline
		}
		return requested
	}
	// Interactive IM & default channels: 8s default, hard cap 10s (Invariant I5).
	if requested <= 0 {
		return outboundcompose.DefaultIMDeadline
	}
	if requested > outboundcompose.MaxIMDeadline {
		return outboundcompose.MaxIMDeadline
	}
	return requested
}

func freezeDirectBaseline(pendingID string, env visiblewrite.Envelope) FrozenPublishResult {
	prep := visiblewrite.PrepareEnvelope(env)
	rendererVer := env.RendererVersion()
	if rendererVer == "" {
		rendererVer = visiblewrite.RendererVersionV1
	}
	baseline := prep.BaselineBody()
	frozenEnv := cloneEnvelope(env, pendingID, baseline)
	gr := outboundcompose.EvaluateGroupReview(baseline, env, outboundcompose.ContextPack{})
	return FrozenPublishResult{
		pendingActionID:         pendingID,
		finalText:               baseline,
		baselineText:            baseline,
		composed:                false,
		usedBaseline:            true,
		dialectResidual:         false,
		dialectResidualCount:    0,
		baselineDialectResidual: false,
		groupReview:             gr,
		baselineGroupReview:     gr,
		rendererVersion:         rendererVer,
		canonicalPayloadHash:    visiblewrite.CanonicalPayloadHash(frozenEnv),
	}
}

func freezeShadowBaselineResult(pendingID string, env visiblewrite.Envelope, pack outboundcompose.ContextPack, res outboundcompose.ComposeResult) FrozenPublishResult {
	rendererVer := env.RendererVersion()
	if rendererVer == "" {
		rendererVer = visiblewrite.RendererVersionV1
	}
	baseline := res.BaselineBody()
	frozenEnv := cloneEnvelope(env, pendingID, baseline)
	baselineGR := outboundcompose.EvaluateGroupReview(baseline, env, pack)
	return FrozenPublishResult{
		pendingActionID:         pendingID,
		finalText:               baseline,
		baselineText:            baseline,
		composed:                false,
		usedBaseline:            true,
		dialectResidual:         res.DialectResidual(),
		dialectResidualCount:    res.OutputDialectCount(),
		baselineDialectResidual: res.Outcome().InputDialectCount() > 0,
		groupReview:             res.GroupReview(),
		baselineGroupReview:     baselineGR,
		rendererVersion:         rendererVer,
		canonicalPayloadHash:    visiblewrite.CanonicalPayloadHash(frozenEnv),
		outcome:                 res.Outcome(),
	}
}

func freezePublishResult(pendingID string, env visiblewrite.Envelope, pack outboundcompose.ContextPack, res outboundcompose.ComposeResult) FrozenPublishResult {
	rendererVer := env.RendererVersion()
	if rendererVer == "" {
		rendererVer = visiblewrite.RendererVersionV1
	}
	frozenEnv := cloneEnvelope(env, pendingID, res.FinalText())
	hash := visiblewrite.CanonicalPayloadHash(frozenEnv)
	baselineGR := res.GroupReview()
	if res.Composed() && res.FinalText() != res.BaselineBody() {
		baselineGR = outboundcompose.EvaluateGroupReview(res.BaselineBody(), env, pack)
	}
	return FrozenPublishResult{
		pendingActionID:         pendingID,
		finalText:               res.FinalText(),
		baselineText:            res.BaselineBody(),
		composed:                res.Composed(),
		usedBaseline:            res.UsedBaseline(),
		dialectResidual:         res.DialectResidual(),
		dialectResidualCount:    res.OutputDialectCount(),
		baselineDialectResidual: res.Outcome().InputDialectCount() > 0,
		groupReview:             res.GroupReview(),
		baselineGroupReview:     baselineGR,
		rendererVersion:         rendererVer,
		canonicalPayloadHash:    hash,
		outcome:                 res.Outcome(),
	}
}

func cloneEnvelopeWithActionID(env visiblewrite.Envelope, actionID string) visiblewrite.Envelope {
	return cloneEnvelope(env, actionID, env.Draft())
}

func cloneEnvelope(env visiblewrite.Envelope, actionID, draft string) visiblewrite.Envelope {
	opts := []visiblewrite.EnvelopeOption{
		visiblewrite.WithActionID(actionID),
		visiblewrite.WithRevision(env.Revision()),
		visiblewrite.WithRendererVersion(env.RendererVersion()),
		visiblewrite.WithChannel(env.Channel()),
		visiblewrite.WithOrigin(env.Origin()),
		visiblewrite.WithPrivacyScope(env.Scope()),
		visiblewrite.WithAudienceRegister(env.AudienceRegister()),
		visiblewrite.WithTarget(env.Target()),
		visiblewrite.WithAsk(env.Ask()),
		visiblewrite.WithContextRefs(env.ContextRefs()),
		visiblewrite.WithAllowedContextSnippets(env.AllowedContextSnippets()),
		visiblewrite.WithEnvelopeEntityRefs(env.Refs()),
		visiblewrite.WithMentions(env.Mentions()),
		visiblewrite.WithLinks(env.Links()),
		visiblewrite.WithAttachments(env.Attachments()),
		visiblewrite.WithChanges(env.Changes()),
		visiblewrite.WithEnvelopeHandlePrefixes(env.HandlePrefixes()),
		visiblewrite.WithEnvelopeAutolinks(env.Autolinks()),
		visiblewrite.WithEnvelopeHumanRefs(env.HumanRefs()),
	}
	if intent, ok := env.Intent(); ok {
		opts = append(opts, visiblewrite.WithIntent(intent))
	}
	if handoff, ok := env.Handoff(); ok {
		opts = append(opts, visiblewrite.WithEnvelopeHandoff(handoff))
	}
	if facts := env.Facts(); len(facts) > 0 {
		opts = append(opts, visiblewrite.WithFacts(slices.Clone(facts)))
	}
	return visiblewrite.NewEnvelope(env.Policy(), draft, opts...)
}

func newPendingActionID() string {
	var buf [8]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "act_pending"
	}
	return "act_" + hex.EncodeToString(buf[:])
}
