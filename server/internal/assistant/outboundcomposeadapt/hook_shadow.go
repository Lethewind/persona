// hook_shadow.go wires the domain-neutral outboundhook.Dispatcher into the
// runtime Component. It is the shadow-only dual-run path for the transitional
// builtin outbound extensions: Core keeps its existing compose pipeline as the
// authoritative path, while registered outbound providers receive a bounded,
// strictly fail-open prepare shadow and anonymous delivery observations.
//
// Every mapping here is a conversion into the neutral outboundhookwire
// vocabulary. Slots carry structural metadata only: a mention's user id and
// display name are target values and are deliberately dropped. Observe events
// carry only hashed account/document references and the neutral surface,
// channel and kind. This file never logs request text; the dispatcher logs only
// provider identity and a fixed fault classification.

package outboundcomposeadapt

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/outboundcompose"
	"github.com/nwverse/persona/server/internal/outboundhook"
	"github.com/nwverse/persona/server/internal/outboundhookwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/visiblewrite"
)

// hookPrepareBudget is the total synchronous budget for one shadow prepare
// snapshot. The dispatcher additionally isolates each provider with its own
// shadow timeout; this parent deadline keeps the whole fan-out bounded so a
// chain of slow providers cannot accumulate beyond the send path's budget.
const hookPrepareBudget = 2 * time.Second

// OutboundProvider is the neutral hook provider. It is an alias so the
// assistant root can name the live-source port without importing the contract
// package itself.
type OutboundProvider = outboundhookwire.Provider

// OutboundProviderSource is the live provider port the assistant host
// implements. The extension manager re-resolves its running providers on every
// call, so a process restarted by reconcile is never pinned by a cached slice.
type OutboundProviderSource interface {
	OutboundProviders() []OutboundProvider
}

// hookCounters are lightweight, anonymous parity counters for the shadow
// dual-run. They count calls and candidate shape only; they never retain text.
type hookCounters struct {
	prepareCalls      atomic.Int64
	prepareCandidates atomic.Int64
	prepareRewrites   atomic.Int64
	sentObserves      atomic.Int64
	docWriteObserves  atomic.Int64
}

// hookCounterSnapshot is a point-in-time, value-only view of hookCounters.
type hookCounterSnapshot struct {
	PrepareCalls      int64
	PrepareCandidates int64
	PrepareRewrites   int64
	SentObserves      int64
	DocWriteObserves  int64
}

func (c *hookCounters) snapshot() hookCounterSnapshot {
	if c == nil {
		return hookCounterSnapshot{}
	}
	return hookCounterSnapshot{
		PrepareCalls:      c.prepareCalls.Load(),
		PrepareCandidates: c.prepareCandidates.Load(),
		PrepareRewrites:   c.prepareRewrites.Load(),
		SentObserves:      c.sentObserves.Load(),
		DocWriteObserves:  c.docWriteObserves.Load(),
	}
}

// HookShadow owns the production outboundhook dispatcher and its parity
// counters. It is safe for concurrent use. A nil *HookShadow is a no-op so
// components built without a provider source (tests, core-only) need no guard
// at every call site beyond the receiver check.
type HookShadow struct {
	disp  *outboundhook.Dispatcher
	stats hookCounters
}

// newHookShadow builds the dispatcher with the live source and the default
// shadow (2s) / observe (5s) budgets. A nil source yields a dispatcher with no
// providers, whose calls are cheap no-ops.
func newHookShadow(source func() []OutboundProvider, logf outboundhook.Logf) *HookShadow {
	opts := []outboundhook.Option{
		outboundhook.WithProviderSource(source),
		outboundhook.WithShadowTimeout(outboundhook.DefaultShadowTimeout),
		outboundhook.WithObserveTimeout(outboundhook.DefaultObserveTimeout),
	}
	if logf != nil {
		opts = append(opts, outboundhook.WithLogf(logf))
	}
	return &HookShadow{disp: outboundhook.NewDispatcher(opts...)}
}

// WithHookProviders wires the live outbound-provider source (the extension
// manager) into the Component's shadow dispatcher. v is asserted on every
// snapshot, so a manager that starts or restarts after the Component is built
// is still observed and no provider slice is pinned. A value that does not
// implement OutboundProviderSource yields an empty source; the hook stays a
// cheap no-op for core-only builds and tests.
func WithHookProviders(v any) ComponentOption {
	return func(c *Component) {
		if c == nil {
			return
		}
		var logf outboundhook.Logf
		if c.host != nil {
			logf = c.host.Logf
		}
		c.hook = newHookShadow(func() []OutboundProvider {
			src, _ := v.(OutboundProviderSource)
			if src == nil {
				return nil
			}
			return src.OutboundProviders()
		}, logf)
	}
}

// RecordNodeDocWriteWithHook is the single root delegate for a gated node
// document write: it always emits the anonymous document observation, then
// runs the legacy doc-brief ledger only outside ModeOff.
func (c *Component) RecordNodeDocWriteWithHook(ctx context.Context, params json.RawMessage, mode outboundcompose.Mode) {
	c.HookObserveDocWrite(ctx, params)
	if mode == outboundcompose.ModeOff {
		return
	}
	c.RecordNodeDocWrite(params)
}

// ShadowInboxReplyWithHook runs the neutral provider prepare shadow for every
// compose mode, then the legacy compose shadow only in ModeShadow, preserving
// the pre-existing mode gate.
func (c *Component) ShadowInboxReplyWithHook(ctx context.Context, mode outboundcompose.Mode, snap InboxShadowSnapshot) {
	c.HookPrepareInbox(ctx, snap)
	if mode == outboundcompose.ModeShadow {
		c.RunShadowInboxReply(ctx, mode, snap)
	}
}

// ShadowMessageSendWithHook runs the neutral provider prepare shadow unless the
// draft needs privacy review, then the legacy message-send shadow only in
// ModeShadow. privacyBlocked already combines owner review and the rules/model
// privacy gate, matching the legacy call's eligibility input.
func (c *Component) ShadowMessageSendWithHook(
	ctx context.Context, mode outboundcompose.Mode,
	machine, session, actionID, channel, target, accountScope, chatTitle, draft, ask, purpose string,
	identity string, protoOpts []proto.SenderOption, prepOptions []assistantwire.InboxOutboundOption,
	defaultSender proto.SenderKey, privacyBlocked bool,
	mentions []connectorwire.OutboundMention, replyTo string, replyInThread bool,
	ownerName ...string,
) bool {
	if !privacyBlocked {
		c.HookPrepareMessageSend(ctx, channel, accountScope, draft, ask, purpose, mentions,
			c.hookMessageSendCoreScope(channel, target, chatTitle, ownerName, prepOptions, defaultSender))
	}
	if mode != outboundcompose.ModeShadow {
		return false
	}
	return c.RunShadowMessageSend(ctx, mode, machine, session, actionID, channel, target, accountScope, chatTitle, draft, ask, identity, protoOpts, prepOptions, defaultSender, privacyBlocked, mentions, replyTo, replyInThread, ownerName...)
}

// PrepareMessageShadow runs the message-surface prepare shadow for one composed
// draft. It is synchronous and bounded, discards every candidate and never
// returns an error: the caller's send path is unaffected by providers.
func (h *HookShadow) PrepareMessageShadow(ctx context.Context, req outboundhookwire.PrepareRequest) {
	if h == nil || h.disp == nil {
		return
	}
	if strings.TrimSpace(req.Text) == "" {
		return
	}
	h.stats.prepareCalls.Add(1)
	results := h.runPrepare(ctx, req)
	h.stats.prepareCandidates.Add(int64(len(results)))
	for _, res := range results {
		if strings.TrimSpace(res.Text) != "" {
			h.stats.prepareRewrites.Add(1)
		}
	}
}

// runPrepare applies the whole-snapshot budget and delegates to the
// dispatcher's fail-open shadow call.
func (h *HookShadow) runPrepare(ctx context.Context, req outboundhookwire.PrepareRequest) []outboundhookwire.PrepareResult {
	if ctx == nil {
		ctx = context.Background()
	}
	prepareCtx, cancel := context.WithTimeout(ctx, hookPrepareBudget)
	defer cancel()
	return h.disp.PrepareShadow(prepareCtx, req)
}

// hookEnforceBudget is the whole-fan-out parent budget for an enforced prepare.
// The dispatcher additionally isolates each provider with its own
// DefaultEnforceTimeout (4s); this parent bound keeps a chain of providers from
// accumulating beyond the send path's deadline.
const hookEnforceBudget = outboundhook.DefaultEnforceTimeout

// EnforcePrepare runs the authoritative enforced prepare fan-out (4s per
// provider) and returns successful candidates in registration order. It never
// returns an error: timeout/error/panic providers are skipped by the dispatcher.
func (h *HookShadow) EnforcePrepare(ctx context.Context, req outboundhookwire.PrepareRequest) []outboundhookwire.PrepareResult {
	if h == nil || h.disp == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	prepareCtx, cancel := context.WithTimeout(ctx, hookEnforceBudget)
	defer cancel()
	h.stats.prepareCalls.Add(1)
	results := h.disp.Prepare(prepareCtx, req)
	h.stats.prepareCandidates.Add(int64(len(results)))
	for _, res := range results {
		if strings.TrimSpace(res.Text) != "" {
			h.stats.prepareRewrites.Add(1)
		}
	}
	return results
}

// ProviderCount returns the current live provider count (including sourced
// providers). It is used only to choose an anonymous no-provider classification;
// it never inspects provider text or identity values beyond the count.
func (h *HookShadow) ProviderCount() int {
	if h == nil || h.disp == nil {
		return 0
	}
	return len(h.disp.Providers())
}

// ObserveSentShadow records one successful message send. The dispatcher makes
// the observation asynchronously with its own 5s budget; this method returns
// immediately and carries only anonymous metadata.
func (h *HookShadow) ObserveSentShadow(ctx context.Context, channel, accountScope string) {
	if h == nil || h.disp == nil {
		return
	}
	h.stats.sentObserves.Add(1)
	h.disp.Observe(ctx, outboundhookwire.ObserveEvent{
		Surface:     outboundhookwire.SurfaceMessage,
		Kind:        outboundhookwire.ObserveSent,
		Channel:     HookChannel(channel),
		AccountHash: hashNormalizedAccountScope(accountScope),
		Timestamp:   time.Now().UTC(),
	})
}

// ObserveDocWriteShadow records one node document write. The raw node params
// are parsed solely to extract the opaque document key and account scope; the
// event carries their hashes and never the document body or raw identifiers.
func (h *HookShadow) ObserveDocWriteShadow(ctx context.Context, rawParams json.RawMessage) {
	if h == nil || h.disp == nil {
		return
	}
	docKey, _, acctScope, ok := extractNodeLarkDocWrite(rawParams)
	if !ok {
		return
	}
	docRef := HashDocKey32(docKey)
	if docRef == "" {
		return
	}
	h.stats.docWriteObserves.Add(1)
	h.disp.Observe(ctx, outboundhookwire.ObserveEvent{
		Surface:     outboundhookwire.SurfaceDocument,
		Kind:        outboundhookwire.ObserveDocWrite,
		Channel:     outboundhookwire.ChannelDocument,
		AccountHash: hashNormalizedAccountScope(acctScope),
		DocRef:      docRef,
		Timestamp:   time.Now().UTC(),
	})
}

// HookPrepareInbox builds the neutral message request for an inbox reply
// snapshot and runs its shadow. The caller applies the privacy/send-block
// gates before invoking this so protected text never reaches a provider.
func (c *Component) HookPrepareInbox(ctx context.Context, snap InboxShadowSnapshot) {
	if c == nil || c.hook == nil || !snap.Valid() {
		return
	}
	c.runModeBridge(ctx)
	// Classify with the same canonical table as ComposeInboxReply so the hook
	// carries the real Core PrivacyScope instead of an empty string.
	_, internalWS := ResolveInboxShadowTarget(snap.source, snap.larkFeedID, snap.larkIsGroup, snap.connThread, snap.mailThread, snap.mailFrom)
	_, coreScope := resolveShadowChannelAndScope(snap.source, internalWS)
	c.hook.PrepareMessageShadow(ctx, outboundhookwire.PrepareRequest{
		Surface:      outboundhookwire.SurfaceMessage,
		Purpose:      outboundhookwire.PurposeInform,
		Channel:      HookChannel(snap.source),
		Origin:       outboundhookwire.OriginInboxAgent,
		PrivacyScope: hookPrivacyScope(coreScope),
		Text:         snap.draft,
		Ask:          snap.ask,
		IsGroup:      snap.larkIsGroup,
		Slots:        hookMentionSlots(snap.mentions),
	})
}

// HookPrepareMessageSend builds the neutral message request for a message_send
// draft and runs its shadow. The caller applies privacy review before calling.
// coreScope is the Core visible-write classification for the same draft
// (self-chat owner-private, channel-derived external/public/internal); it is
// mapped onto the neutral vocabulary so external providers reach model
// eligibility instead of skipping on an empty scope. purpose is the validated
// Core intent (inform/ask/review/signoff, or "" when the caller supplied none);
// it is normalized onto the neutral vocabulary and defaults to inform. mentions
// are structural slots only: their count is not the number of recipients, so
// RecipientCount stays zero unless a real audience count is known and supplied
// by a future caller.
func (c *Component) HookPrepareMessageSend(ctx context.Context, channel, accountScope, text, ask, purpose string, mentions []connectorwire.OutboundMention, coreScope visiblewrite.PrivacyScope) {
	if c == nil || c.hook == nil {
		return
	}
	c.runModeBridge(ctx)
	c.hook.PrepareMessageShadow(ctx, outboundhookwire.PrepareRequest{
		Surface:      outboundhookwire.SurfaceMessage,
		Purpose:      HookPurpose(purpose),
		Channel:      HookChannel(channel),
		Origin:       outboundhookwire.OriginMain,
		PrivacyScope: hookPrivacyScope(coreScope),
		Text:         text,
		Ask:          ask,
		Slots:        hookOutboundMentionSlots(mentions),
	})
}

// hookMessageSendCoreScope classifies a message-send draft with the same rules
// as the authoritative Core shadow envelope: a self-chat target is
// owner-private; every other target goes through the channel/scope table.
// Message-send targets currently fail closed with internalWorkspace=false
// (cross-tenant groups do not attest same-tenant membership).
func (c *Component) hookMessageSendCoreScope(channel, target, chatTitle string, ownerName []string, prepOptions []assistantwire.InboxOutboundOption, defaultSender proto.SenderKey) visiblewrite.PrivacyScope {
	owner := ""
	if len(ownerName) > 0 {
		owner = ownerName[0]
	}
	if c != nil && c.isSelfChatTarget(channel, target, chatTitle, owner, prepOptions, defaultSender) {
		return visiblewrite.PrivacyOwnerPrivate
	}
	_, scope := resolveShadowChannelAndScope(channel, false)
	return scope
}

// hookPrivacyScope maps the Core visible-write travel boundary onto the
// neutral outbound hook vocabulary. The canonical strings are identical by
// contract; the explicit switch keeps the adapter typed and fails an unknown
// scope closed to external_shared, the same conservative default used by
// resolveShadowChannelAndScope.
func hookPrivacyScope(scope visiblewrite.PrivacyScope) outboundhookwire.PrivacyScope {
	switch scope {
	case visiblewrite.PrivacyOwnerPrivate:
		return outboundhookwire.PrivacyOwnerPrivate
	case visiblewrite.PrivacyInternalWorkspace:
		return outboundhookwire.PrivacyInternalWorkspace
	case visiblewrite.PrivacyPublic:
		return outboundhookwire.PrivacyPublic
	case visiblewrite.PrivacyExternalShared:
		return outboundhookwire.PrivacyExternalShared
	default:
		return outboundhookwire.PrivacyExternalShared
	}
}

// HookPurpose maps a validated Core communication purpose string onto the
// neutral outbound purpose vocabulary. An empty or unrecognized value falls
// back to inform, the contract's default intent.
func HookPurpose(purpose string) outboundhookwire.Purpose {
	switch p := outboundhookwire.Purpose(strings.ToLower(strings.TrimSpace(purpose))); p {
	case outboundhookwire.PurposeAsk, outboundhookwire.PurposeReview, outboundhookwire.PurposeSignoff:
		return p
	default:
		return outboundhookwire.PurposeInform
	}
}

// HookObserveSent records a successful message send with anonymous metadata.
func (c *Component) HookObserveSent(ctx context.Context, channel, accountScope string) {
	if c == nil || c.hook == nil {
		return
	}
	c.hook.ObserveSentShadow(ctx, channel, accountScope)
}

// HookObserveDocWrite records a document write with hashed references.
func (c *Component) HookObserveDocWrite(ctx context.Context, rawParams json.RawMessage) {
	if c == nil || c.hook == nil {
		return
	}
	c.hook.ObserveDocWriteShadow(ctx, rawParams)
}

// HookShadowCounters returns a point-in-time copy of the parity counters.
func (c *Component) HookShadowCounters() hookCounterSnapshot {
	if c == nil || c.hook == nil {
		return hookCounterSnapshot{}
	}
	return c.hook.stats.snapshot()
}

// hookMentionSlots converts inbox mentions to structural slot metadata. The
// user id and display name are target values and are never placed on the wire;
// only a positional identity and the structural kind survive.
func hookMentionSlots(mentions []connectorwire.InboxMention) []outboundhookwire.SlotMeta {
	if len(mentions) == 0 {
		return nil
	}
	slots := make([]outboundhookwire.SlotMeta, 0, len(mentions))
	for i := range mentions {
		slots = append(slots, outboundhookwire.SlotMeta{
			ID:   outboundhookwire.SlotID(fmt.Sprintf("mention-%d", i+1)),
			Kind: outboundhookwire.SlotKindMention,
		})
	}
	return slots
}

// hookOutboundMentionSlots converts connector outbound mentions the same way.
func hookOutboundMentionSlots(mentions []connectorwire.OutboundMention) []outboundhookwire.SlotMeta {
	if len(mentions) == 0 {
		return nil
	}
	slots := make([]outboundhookwire.SlotMeta, 0, len(mentions))
	for i := range mentions {
		slots = append(slots, outboundhookwire.SlotMeta{
			ID:   outboundhookwire.SlotID(fmt.Sprintf("mention-%d", i+1)),
			Kind: outboundhookwire.SlotKindMention,
		})
	}
	return slots
}

// HookChannel maps a Core channel/source token onto the neutral channel
// vocabulary. Unknown tokens collapse to generic rather than leaking a vendor
// name into provider-visible metadata.
func HookChannel(channel string) outboundhookwire.Channel {
	c := strings.ToLower(strings.TrimSpace(channel))
	switch {
	case c == "":
		return outboundhookwire.ChannelGeneric
	case strings.Contains(c, "mail") || strings.Contains(c, "email"):
		return outboundhookwire.ChannelEmail
	case strings.Contains(c, "doc") || strings.Contains(c, "wiki") || strings.Contains(c, "drive"):
		return outboundhookwire.ChannelDocument
	case strings.Contains(c, "github") || strings.Contains(c, "gitlab") || strings.Contains(c, "code") || c == "pr" || c == "mr":
		return outboundhookwire.ChannelCodeReview
	case strings.Contains(c, "reply") || c == "thread":
		return outboundhookwire.ChannelReply
	case strings.Contains(c, "web") || strings.Contains(c, "publish") || strings.Contains(c, "site"):
		return outboundhookwire.ChannelWebPublish
	case strings.Contains(c, "lark") || strings.Contains(c, "feishu") || strings.Contains(c, "im") ||
		strings.Contains(c, "chat") || strings.Contains(c, "slack") || strings.Contains(c, "telegram") ||
		strings.Contains(c, "whatsapp") || strings.Contains(c, "wechat") || strings.Contains(c, "sms") ||
		strings.Contains(c, "signal") || strings.Contains(c, "discord") || strings.Contains(c, "teams"):
		return outboundhookwire.ChannelIM
	default:
		return outboundhookwire.ChannelGeneric
	}
}
