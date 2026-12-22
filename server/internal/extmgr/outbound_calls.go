package extmgr

import (
	"cmp"
	"context"
	"errors"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

type outboundTargetAliasStore interface {
	UpsertOutboundTargetAlias(ctx context.Context, edge db.OutboundTargetAlias) (connectorwire.AliasStatus, bool, error)
}

var _ outboundTargetAliasStore = (*db.DB)(nil)

// Bounds for outbound prepare fan-out and single-channel dispatch. Variables
// so tests can tighten timeouts deterministically without sleeping.
var (
	outboundPrepareTimeout = 8 * time.Second
	outboundSendTimeout    = 30 * time.Second
)

const (
	maxOutboundOptionsPerConnector = 16
	maxOutboundChannelBytes        = 64
	maxOutboundRequestKeyBytes     = 200
	maxOutboundOptionKeyBytes      = 128
	maxOutboundTargetBytes         = 256
	maxOutboundResolvedTargetBytes = 256
	maxOutboundReplyToBytes        = 256
	maxOutboundSourceAccountBytes  = 128
	maxOutboundLabelRunes          = 80
	maxOutboundDetailRunes         = 160
	maxOutboundResolvedNameRunes   = 120
	maxOutboundReplyPreviewRunes   = 160
	maxOutboundReasonRunes         = 200
	maxOutboundHintRunes           = 200
	maxOutboundActionBytes         = 200
	maxOutboundTargetEntries       = 16
	maxOutboundTargetKeyBytes      = 64
	maxOutboundTargetValueBytes    = 200

	// outboundCrossChannelReplyMarker replaces a connector-private reply_to
	// reference when re-probing peer connectors in phase 2 via a plugin-supplied
	// canonical_target, so a crafted or foreign reply_to (such as an om_ ID) is
	// never misinterpreted as native to canonical_target.
	outboundCrossChannelReplyMarker = "cross-channel-reply"
)

type outboundCandidate struct {
	conn   connector.Connector
	sender connector.OutboundSender
}

type preparedOutboundConnector struct {
	connectorID     string
	supported       bool
	canonicalTarget string
	replyPreview    string
	options         []assistantwire.InboxOutboundOption
}

func outboundChannelFamily(channel string) string {
	switch strings.TrimSpace(channel) {
	case "larkcli", "lark":
		return "lark"
	default:
		return strings.TrimSpace(channel)
	}
}

// outboundPrepare fans out read-only PrepareOutbound calls concurrently across
// every enabled connector declaring CapOutboundSend. A single connector failing
// or timing out degrades only that connector's option to disabled and never
// blocks other connectors.
//
// When phase 1 yields a single unambiguous canonical_target differing from the
// requested target, a second phase runs within the same shared 8-second budget
// only for supported connectors that did not already produce an enabled or
// resolved option (or emit a canonical_target) in phase 1. Each returned option
// carries its server-bound DispatchTarget (original target for phase 1,
// canonical_target for phase 2).
func (h *Manager) outboundPrepare(ctx context.Context, p assistantwire.InboxOutboundPrepareParams) (assistantwire.InboxOutboundPrepareResult, error) {
	filterConn := strings.TrimSpace(p.Connector)
	if filterConn != "" {
		filterConn = sanitizeOutboundNoSpaceToken(filterConn, maxOutboundChannelBytes)
		if filterConn == "" {
			return assistantwire.InboxOutboundPrepareResult{}, errors.New("outbound prepare received invalid connector")
		}
	}
	channel := sanitizeOutboundNoSpaceToken(outboundChannelFamily(p.Channel), maxOutboundChannelBytes)
	target := sanitizeOutboundCanonicalTarget(p.Target)
	if channel == "" || target == "" {
		return assistantwire.InboxOutboundPrepareResult{}, errors.New("outbound prepare requires a valid channel and target")
	}
	replyTo := strings.TrimSpace(p.ReplyTo)
	if replyTo != "" {
		replyTo = sanitizeOutboundReplyTo(replyTo)
		if replyTo == "" {
			return assistantwire.InboxOutboundPrepareResult{}, errors.New("outbound prepare received invalid reply_to")
		}
	}
	if p.ReplyInThread && replyTo == "" {
		return assistantwire.InboxOutboundPrepareResult{}, errors.New("outbound prepare requires reply_to when reply_in_thread is set")
	}
	sourceAccount := strings.TrimSpace(p.SourceAccount)
	if sourceAccount != "" {
		sourceAccount = sanitizeOutboundSourceAccount(sourceAccount)
		if sourceAccount == "" {
			return assistantwire.InboxOutboundPrepareResult{}, errors.New("outbound prepare received invalid source_account")
		}
	}
	groupBot := p.IncludeGroupBot && (filterConn == "" || filterConn == "larkcli") &&
		outboundvoice.GroupBotRequest(p.Channel, p.Target, p.SourceAccount, p.ReplyTo, p.ReplyInThread)
	var candidates []outboundCandidate
	for _, c := range h.connectors.All() {
		if c == nil || !h.connectors.Enabled(c.ID()) {
			continue
		}
		if filterConn != "" && c.ID() != filterConn {
			continue
		}
		if c.ID() == "larkcli" {
			groupBot = false // an enabled CLI owns its choices, including refusals and legacy replies
		}
		if s, ok := connector.OutboundSenderOf(c); ok {
			candidates = append(candidates, outboundCandidate{conn: c, sender: s})
		}
	}
	if len(candidates) == 0 && !groupBot {
		return assistantwire.InboxOutboundPrepareResult{}, nil
	}

	prepCtx, cancel := context.WithTimeout(ctx, outboundPrepareTimeout)
	defer cancel()
	if p.DefaultIdentity.Valid() {
		prepCtx = connectorwire.WithPreferredOutboundIdentity(prepCtx, p.DefaultIdentity)
	}

	req := connectorwire.OutboundPrepare{
		Channel:       channel,
		Target:        target,
		Text:          p.Text,
		Mentions:      p.Mentions,
		ReplyTo:       replyTo,
		ReplyInThread: p.ReplyInThread,
		SourceAccount: sourceAccount,
	}

	results := make([]preparedOutboundConnector, len(candidates))
	var wg sync.WaitGroup
	var all []assistantwire.InboxOutboundOption
	if groupBot {
		// An empty result still reports a prepared sender path. Falling
		// through to an unverified legacy connector reply is unsafe.
		wg.Add(1)
		go func() {
			defer wg.Done()
			all = h.prepareGroupBot(prepCtx, p)
		}()
	}
	for i, cand := range candidates {
		wg.Add(1)
		go func(idx int, cand outboundCandidate) {
			defer wg.Done()
			results[idx] = invokeOutboundPrepare(prepCtx, cand, req, target, replyTo != "")
		}(i, cand)
	}
	wg.Wait()

	canonicalTargets := collectCanonicalTargets(results)
	canonicalTarget, conflict := resolveCanonicalTarget(results)
	if conflict && h != nil && h.opts.Logf != nil {
		h.logf("extmgr: outbound prepare received conflicting canonical targets; skipping phase 2")
	}
	var phase2Idx []int
	if filterConn == "" && !conflict && canonicalTarget != "" && canonicalTarget != target && prepCtx.Err() == nil {
		for i, r := range results {
			if r.supported && r.canonicalTarget == "" && !hasEnabledOrResolvedOption(r.options) {
				phase2Idx = append(phase2Idx, i)
			}
		}
		if len(phase2Idx) > 0 {
			phase2Req := req
			phase2Req.Target = canonicalTarget
			if phase2Req.ReplyTo != "" {
				phase2Req.ReplyTo = outboundCrossChannelReplyMarker
			}
			var wg2 sync.WaitGroup
			for _, idx := range phase2Idx {
				wg2.Add(1)
				go func(i int) {
					defer wg2.Done()
					res2 := invokeOutboundPrepare(prepCtx, candidates[i], phase2Req, canonicalTarget, false)
					res2.canonicalTarget = ""
					res2.replyPreview = ""
					if req.ReplyInThread {
						for j := range res2.options {
							if !res2.options[j].Disabled {
								res2.options[j].Disabled = true
								res2.options[j].UnavailableReason = "cannot reply inside the original thread across channels"
								res2.options[j].Hint = ""
							}
						}
					}
					results[i] = res2
				}(idx)
			}
			wg2.Wait()
		}
	}
	h.capturePrepareTargetAliases(ctx, target, sourceAccount, canonicalTarget, conflict, results, phase2Idx)

	previewsByConn := map[string]string{}
	for _, r := range results {
		all = append(all, r.options...)
		if r.supported && r.replyPreview != "" {
			previewsByConn[r.connectorID] = r.replyPreview
		}
	}
	sortOutboundOptions(all)
	replyPreview := ""
	if replyTo != "" && len(previewsByConn) > 0 {
		for _, opt := range all {
			if opt.Disabled || (opt.DispatchTarget != "" && opt.DispatchTarget != target) {
				continue
			}
			if preview := previewsByConn[opt.Connector]; preview != "" {
				replyPreview = preview
				break
			}
		}
	}
	return assistantwire.InboxOutboundPrepareResult{
		Options:            all,
		ReplyPreview:       replyPreview,
		CanonicalTargets:   canonicalTargets,
		HasCapOutboundSend: true,
	}, nil
}

func collectCanonicalTargets(results []preparedOutboundConnector) []string {
	seen := map[string]bool{}
	var out []string
	for _, r := range results {
		if !r.supported || r.canonicalTarget == "" || seen[r.canonicalTarget] {
			continue
		}
		seen[r.canonicalTarget] = true
		out = append(out, r.canonicalTarget)
	}
	sort.Strings(out)
	return out
}

func invokeOutboundPrepare(ctx context.Context, cand outboundCandidate, req connectorwire.OutboundPrepare, dispatchTarget string, allowPreview bool) preparedOutboundConnector {
	out, err := cand.sender.PrepareOutbound(ctx, req)
	if err != nil {
		return preparedOutboundConnector{
			connectorID: cand.conn.ID(),
			options:     []assistantwire.InboxOutboundOption{degradedOutboundOption(cand.conn, err, dispatchTarget)},
		}
	}
	if !out.Supported {
		return preparedOutboundConnector{connectorID: cand.conn.ID()}
	}
	preview := ""
	if allowPreview {
		preview = sanitizeOutboundDisplay(out.ReplyPreview, maxOutboundReplyPreviewRunes)
	}
	return preparedOutboundConnector{
		connectorID:     cand.conn.ID(),
		supported:       true,
		canonicalTarget: sanitizeOutboundCanonicalTarget(out.CanonicalTarget),
		replyPreview:    preview,
		options:         sanitizePreparedOptions(cand.conn, out.Options, dispatchTarget),
	}
}

func hasEnabledOrResolvedOption(opts []assistantwire.InboxOutboundOption) bool {
	for _, opt := range opts {
		if !opt.Disabled || opt.ResolvedTarget != "" {
			return true
		}
	}
	return false
}

func resolveCanonicalTarget(results []preparedOutboundConnector) (string, bool) {
	canonical := ""
	for _, r := range results {
		if !r.supported || r.canonicalTarget == "" || !hasEnabledOrResolvedOption(r.options) {
			continue
		}
		if canonical == "" {
			canonical = r.canonicalTarget
		} else if canonical != r.canonicalTarget {
			return "", true
		}
	}
	return canonical, false
}

// outboundMessageChat performs a bounded, strictly fail-closed read-only lookup
// of the owning chat for a replied-to message through a built-in connector
// implementing MessageChatReader.
func (h *Manager) outboundMessageChat(ctx context.Context, p assistantwire.InboxMessageChatParams) (assistantwire.InboxMessageChatResult, error) {
	source := sanitizeOutboundNoSpaceToken(p.Source, maxOutboundChannelBytes)
	if source == "" || !p.Identity.Valid() {
		return assistantwire.InboxMessageChatResult{}, errors.New("outbound message chat lookup requires a valid source and identity")
	}
	replyTo := sanitizeOutboundReplyTo(p.ReplyTo)
	if replyTo == "" {
		return assistantwire.InboxMessageChatResult{}, errors.New("outbound message chat lookup received invalid reply_to")
	}
	if h.connectors == nil || !h.connectors.Enabled(source) {
		return assistantwire.InboxMessageChatResult{}, nil
	}
	reader, ok := connector.MessageChatReaderOf(h.connectorOf(source))
	if !ok {
		return assistantwire.InboxMessageChatResult{}, nil
	}
	lookupCtx, cancel := context.WithTimeout(ctx, outboundPrepareTimeout)
	defer cancel()
	chatTarget, found, err := reader.MessageChat(lookupCtx, string(p.Identity), replyTo)
	if err != nil {
		return assistantwire.InboxMessageChatResult{}, err
	}
	if !found {
		return assistantwire.InboxMessageChatResult{}, nil
	}
	cleanTarget := sanitizeOutboundCanonicalTarget(chatTarget)
	if cleanTarget == "" {
		return assistantwire.InboxMessageChatResult{}, nil
	}
	return assistantwire.InboxMessageChatResult{
		Target: cleanTarget,
		Found:  true,
	}, nil
}

// outboundSend dispatches one owner-approved message strictly to the single
// chosen (connector, option_key). It never falls back to another connector or
// identity on failure.
func (h *Manager) outboundSend(ctx context.Context, p assistantwire.InboxOutboundSendParams) (assistantwire.InboxOutboundSendResult, error) {
	if h.drQuarantined() {
		return assistantwire.InboxOutboundSendResult{
			Outcome: connectorwire.OutboundOutcomeRefused,
			Reason:  assistantwire.CodeDRQuarantined,
		}, nil
	}
	connID := strings.TrimSpace(p.Connector)
	optKey := sanitizeOutboundOptionKey(p.OptionKey)
	reqKey := sanitizeOutboundNoSpaceToken(p.RequestKey, maxOutboundRequestKeyBytes)
	channel := sanitizeOutboundNoSpaceToken(outboundChannelFamily(p.Channel), maxOutboundChannelBytes)
	target := sanitizeOutboundCanonicalTarget(p.Target)
	if connID == "" || optKey == "" || reqKey == "" || channel == "" || target == "" || strings.TrimSpace(p.Text) == "" {
		return assistantwire.InboxOutboundSendResult{
			Outcome: connectorwire.OutboundOutcomeRefused,
			Reason:  "outbound send requires valid connector, option_key, request_key, channel, target and text",
		}, nil
	}
	replyTo := strings.TrimSpace(p.ReplyTo)
	if replyTo != "" {
		replyTo = sanitizeOutboundReplyTo(replyTo)
		if replyTo == "" {
			return assistantwire.InboxOutboundSendResult{
				Outcome: connectorwire.OutboundOutcomeRefused,
				Reason:  "outbound send received invalid reply_to",
			}, nil
		}
	}
	if p.ReplyInThread && replyTo == "" {
		return assistantwire.InboxOutboundSendResult{
			Outcome: connectorwire.OutboundOutcomeRefused,
			Reason:  "outbound send requires reply_to when reply_in_thread is set",
		}, nil
	}
	resolvedTarget := strings.TrimSpace(p.ResolvedTarget)
	if resolvedTarget != "" {
		resolvedTarget = sanitizeOutboundToken(resolvedTarget, maxOutboundResolvedTargetBytes)
		if resolvedTarget == "" {
			return assistantwire.InboxOutboundSendResult{
				Outcome: connectorwire.OutboundOutcomeRefused,
				Reason:  "outbound send received invalid resolved_target",
			}, nil
		}
	}
	if connID == "larkcli" && strings.HasPrefix(optKey, outboundvoice.GroupBotPrefix) {
		return h.sendGroupBot(ctx, p), nil
	}
	if h.connectors == nil || !h.connectors.Enabled(connID) {
		return assistantwire.InboxOutboundSendResult{
			Outcome: connectorwire.OutboundOutcomeUnavailable,
			Reason:  "the selected sender connector is unavailable",
		}, nil
	}
	c := h.connectorOf(connID)
	sender, ok := connector.OutboundSenderOf(c)
	if !ok {
		return assistantwire.InboxOutboundSendResult{
			Outcome: connectorwire.OutboundOutcomeUnavailable,
			Reason:  "the selected sender connector does not support outbound sending",
		}, nil
	}

	sendCtx, cancel := context.WithTimeout(ctx, outboundSendTimeout)
	defer cancel()

	res, err := sender.SendOutbound(sendCtx, connectorwire.OutboundSend{
		RequestKey:     reqKey,
		OptionKey:      optKey,
		Channel:        channel,
		Target:         target,
		ResolvedTarget: resolvedTarget,
		Text:           p.Text,
		Mentions:       p.Mentions,
		ReplyTo:        replyTo,
		ReplyInThread:  p.ReplyInThread,
	})
	if err != nil {
		return assistantwire.InboxOutboundSendResult{
			Outcome: connectorwire.OutboundOutcomeUnknown,
			Reason:  sanitizeOutboundDisplay(err.Error(), maxOutboundReasonRunes),
		}, nil
	}
	outcome := res.Outcome
	if !outcome.Valid() {
		outcome = connectorwire.OutboundOutcomeUnknown
	}
	out := assistantwire.InboxOutboundSendResult{
		Outcome: outcome,
		Reason:  sanitizeOutboundDisplay(res.Reason, maxOutboundReasonRunes),
	}
	if outcome == connectorwire.OutboundOutcomeSent || outcome == connectorwire.OutboundOutcomeAlreadyDelivered {
		out.MessageRef = proto.CleanMessageRef(res.MessageRef)
		out.RecallAction = sanitizeOutboundRecallAction(res.RecallAction)
		out.Target = sanitizeOutboundTargetMap(res.Target)
		h.captureSendReceiptTargetAlias(ctx, connID, optKey, target, p.AccountScope, p.ChatScope, res.Target, out.Target)
	}
	return out, nil
}

func connectorExplicitAccounts(opts []assistantwire.InboxOutboundOption) []string {
	seen := map[string]bool{}
	var out []string
	for _, opt := range opts {
		if acct := outboundvoice.ExtractOptionAccount(opt.OptionKey); acct != "" && !seen[acct] {
			seen[acct] = true
			out = append(out, acct)
		}
	}
	sort.Strings(out)
	return out
}

func hasMultipleUserIdentityOptions(opts []assistantwire.InboxOutboundOption) bool {
	seen := map[string]bool{}
	for _, opt := range opts {
		if opt.Disabled && opt.ResolvedTarget == "" {
			continue
		}
		if opt.Identity != connectorwire.OutboundIdentityUser {
			continue
		}
		key := strings.TrimSpace(opt.OptionKey)
		if key != "" {
			seen[key] = true
			if len(seen) > 1 {
				return true
			}
		}
	}
	return false
}

func derivePrepareAliasAccountScope(sourceAccount string, optsA, optsB []assistantwire.InboxOutboundOption) (string, bool) {
	explicitA := connectorExplicitAccounts(optsA)
	explicitB := connectorExplicitAccounts(optsB)
	if acct := strings.TrimSpace(sourceAccount); acct != "" {
		if (len(explicitA) > 0 || hasMultipleUserIdentityOptions(optsA)) && !hasMatchingAccountOption(optsA, acct) {
			return "", false
		}
		if (len(explicitB) > 0 || hasMultipleUserIdentityOptions(optsB)) && !hasMatchingAccountOption(optsB, acct) {
			return "", false
		}
		return acct, true
	}
	// If either connector returns multiple distinct user-identity options without an
	// explicit source_account (even without an "acct:" prefix), fail closed instead of
	// collapsing distinct accounts into "default".
	if hasMultipleUserIdentityOptions(optsA) || hasMultipleUserIdentityOptions(optsB) {
		return "", false
	}
	seen := map[string]bool{}
	var merged []string
	for _, a := range explicitA {
		if !seen[a] {
			seen[a] = true
			merged = append(merged, a)
		}
	}
	for _, b := range explicitB {
		if !seen[b] {
			seen[b] = true
			merged = append(merged, b)
		}
	}
	switch len(merged) {
	case 0:
		return "default", true
	case 1:
		return merged[0], true
	default:
		// Ambiguous multi-account response without explicit source_account: fail closed.
		return "", false
	}
}

func hasMatchingAccountOption(opts []assistantwire.InboxOutboundOption, accountScope string) bool {
	for _, opt := range opts {
		if messagingOptionMatchesAccount(opt.OptionKey, accountScope) {
			return true
		}
	}
	return false
}

func filterConnectorOptionsForAccount(opts []assistantwire.InboxOutboundOption, accountScope string) []assistantwire.InboxOutboundOption {
	if len(connectorExplicitAccounts(opts)) == 0 && !hasMultipleUserIdentityOptions(opts) {
		return opts
	}
	var out []assistantwire.InboxOutboundOption
	for _, opt := range opts {
		if messagingOptionMatchesAccount(opt.OptionKey, accountScope) {
			out = append(out, opt)
		}
	}
	return out
}

func resolveConnectorTargetKind(opts []assistantwire.InboxOutboundOption, accountScope string) (connectorwire.TargetKind, bool) {
	matched := filterConnectorOptionsForAccount(opts, accountScope)
	var kind connectorwire.TargetKind
	for _, opt := range matched {
		if opt.Disabled && opt.ResolvedTarget == "" {
			continue
		}
		k, ok := connectorwire.TargetKindFromChatScope(opt.ChatScope)
		if !ok {
			return "", false
		}
		if kind == "" {
			kind = k
		} else if kind != k {
			return "", false
		}
	}
	return kind, kind != ""
}

func isNativePhase1Target(opts []assistantwire.InboxOutboundOption, accountScope, target string) bool {
	matched := filterConnectorOptionsForAccount(opts, accountScope)
	found := false
	for _, opt := range matched {
		if opt.Disabled && opt.ResolvedTarget == "" {
			continue
		}
		found = true
		if opt.DispatchTarget != "" && opt.DispatchTarget != target {
			return false
		}
		if opt.ResolvedTarget != "" && opt.ResolvedTarget != target {
			return false
		}
	}
	return found
}

func resolveConnectorResolvedTarget(opts []assistantwire.InboxOutboundOption, accountScope, target string) (string, bool) {
	matched := filterConnectorOptionsForAccount(opts, accountScope)
	resolved := ""
	for _, opt := range matched {
		if opt.Disabled && opt.ResolvedTarget == "" {
			continue
		}
		rt := sanitizeOutboundCanonicalTarget(opt.ResolvedTarget)
		if rt == "" || rt == target {
			continue
		}
		if resolved == "" {
			resolved = rt
		} else if resolved != rt {
			return "", false
		}
	}
	return resolved, resolved != ""
}

func (h *Manager) capturePrepareTargetAliases(ctx context.Context, target, sourceAccount, canonicalTarget string, conflict bool, results []preparedOutboundConnector, phase2Idx []int) {
	if h == nil || h.store == nil {
		return
	}
	if _, ok := h.store.(outboundTargetAliasStore); !ok {
		return
	}
	phase2Set := map[int]bool{}
	for _, idx := range phase2Idx {
		phase2Set[idx] = true
	}

	// Capture point 1: Phase 1 -> Phase 2 canonical_target resolution.
	if !conflict && canonicalTarget != "" && canonicalTarget != target && len(phase2Idx) > 0 {
		for i, src := range results {
			if phase2Set[i] || !src.supported || src.canonicalTarget != canonicalTarget || !hasEnabledOrResolvedOption(src.options) {
				continue
			}
			for _, j := range phase2Idx {
				dst := results[j]
				if !dst.supported || dst.connectorID == src.connectorID || !hasEnabledOrResolvedOption(dst.options) {
					continue
				}
				acct, ok := derivePrepareAliasAccountScope(sourceAccount, src.options, dst.options)
				if !ok {
					continue
				}
				srcKind, ok1 := resolveConnectorTargetKind(src.options, acct)
				dstKind, ok2 := resolveConnectorTargetKind(dst.options, acct)
				if !ok1 || !ok2 || srcKind != dstKind {
					continue
				}
				// Verify src's own concrete chat target: if src resolved a non-chat input
				// target (for example, a recipient user ID -> feed_999), alias the resolved
				// chat target rather than the recipient input.
				srcTarget := ""
				if isNativePhase1Target(src.options, acct, target) {
					srcTarget = target
				} else if rt, ok := resolveConnectorResolvedTarget(src.options, acct, target); ok {
					srcTarget = rt
				} else {
					continue
				}
				if srcTarget == "" || srcTarget == canonicalTarget {
					continue
				}
				h.recordOutboundTargetAlias(ctx, db.OutboundTargetAlias{
					AccountScope: acct,
					Kind:         srcKind,
					Left: db.OutboundTargetAliasEndpoint{
						Connector: src.connectorID,
						Target:    srcTarget,
					},
					Right: db.OutboundTargetAliasEndpoint{
						Connector: dst.connectorID,
						Target:    canonicalTarget,
					},
					EvidenceSource: connectorwire.AliasEvidencePrepareCanonical,
				})
			}
		}
	}

	// Capture point 2: Phase 1 cross-connector resolved_target matching a native connector's target.
	for i, native := range results {
		if phase2Set[i] || !native.supported || !hasEnabledOrResolvedOption(native.options) {
			continue
		}
		for j, peer := range results {
			if i == j || phase2Set[j] || !peer.supported || peer.connectorID == native.connectorID || !hasEnabledOrResolvedOption(peer.options) {
				continue
			}
			acct, ok := derivePrepareAliasAccountScope(sourceAccount, native.options, peer.options)
			if !ok {
				continue
			}
			if !isNativePhase1Target(native.options, acct, target) {
				continue
			}
			resolvedTarget, ok := resolveConnectorResolvedTarget(peer.options, acct, target)
			if !ok {
				continue
			}
			nativeKind, ok1 := resolveConnectorTargetKind(native.options, acct)
			peerKind, ok2 := resolveConnectorTargetKind(peer.options, acct)
			if !ok1 || !ok2 || nativeKind != peerKind {
				continue
			}
			h.recordOutboundTargetAlias(ctx, db.OutboundTargetAlias{
				AccountScope: acct,
				Kind:         nativeKind,
				Left: db.OutboundTargetAliasEndpoint{
					Connector: native.connectorID,
					Target:    target,
				},
				Right: db.OutboundTargetAliasEndpoint{
					Connector: peer.connectorID,
					Target:    resolvedTarget,
				},
				EvidenceSource: connectorwire.AliasEvidencePrepareResolved,
			})
		}
	}
}

func (h *Manager) captureSendReceiptTargetAlias(ctx context.Context, connID, optKey, target, reqAccountScope string, chatScope connectorwire.OutboundChatScope, rawTarget, receiptTarget map[string]string) {
	if h == nil || h.store == nil || len(receiptTarget) == 0 {
		return
	}
	if _, ok := h.store.(outboundTargetAliasStore); !ok {
		return
	}
	// Reject any plugin attempting to forge cross-connector aliasing via receipt metadata;
	// send_receipt aliasing is strictly same-connector only.
	if forgedPeer := strings.TrimSpace(rawTarget["peer_connector"]); forgedPeer != "" && forgedPeer != connID {
		return
	}
	conv := sanitizeOutboundCanonicalTarget(receiptTarget["conversation"])
	if conv == "" || conv == target {
		return
	}
	// Server-verified chatScope is the sole authority for target_kind; fail closed on unknown
	// or any disagreement from receipt metadata.
	kind, ok := connectorwire.TargetKindFromChatScope(chatScope)
	if !ok {
		return
	}
	if rawKind := strings.TrimSpace(rawTarget["target_kind"]); rawKind != "" && connectorwire.TargetKind(rawKind) != kind {
		return
	}
	if rawScope := strings.TrimSpace(rawTarget["chat_scope"]); rawScope != "" {
		rk, ok := connectorwire.TargetKindFromChatScope(connectorwire.OutboundChatScope(rawScope))
		if !ok || rk != kind {
			return
		}
	}
	// Server-derived account scope is authoritative: never let an untrusted receipt spoof a
	// different account namespace or inject an explicit account when server scope is default.
	srvReq := sanitizeOutboundSourceAccount(reqAccountScope)
	srvOpt := outboundvoice.ExtractOptionAccount(optKey)
	if srvReq != "" && srvOpt != "" && srvReq != srvOpt {
		return
	}
	serverScope := cmp.Or(srvReq, srvOpt)
	effectiveScope := cmp.Or(serverScope, "default")
	for _, key := range []string{"account_scope", "account_id", "account"} {
		rawVal := strings.TrimSpace(rawTarget[key])
		if rawVal == "" {
			continue
		}
		cleanVal := sanitizeOutboundSourceAccount(rawVal)
		if cleanVal == "" || cleanVal != effectiveScope {
			return
		}
	}
	h.recordOutboundTargetAlias(ctx, db.OutboundTargetAlias{
		AccountScope: effectiveScope,
		Kind:         kind,
		Left: db.OutboundTargetAliasEndpoint{
			Connector: connID,
			Target:    target,
		},
		Right: db.OutboundTargetAliasEndpoint{
			Connector: connID,
			Target:    conv,
		},
		EvidenceSource: connectorwire.AliasEvidenceSendReceipt,
	})
}

func (h *Manager) recordOutboundTargetAlias(ctx context.Context, edge db.OutboundTargetAlias) {
	st, ok := h.store.(outboundTargetAliasStore)
	if !ok {
		return
	}
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	if _, _, err := st.UpsertOutboundTargetAlias(writeCtx, edge); err != nil && !errors.Is(err, db.ErrInvalidTargetAlias) {
		h.logf("extmgr: record outbound target alias (%s/%s): %v", edge.AccountScope, edge.Kind, err)
	}
}

func degradedOutboundOption(c connector.Connector, err error, dispatchTarget string) assistantwire.InboxOutboundOption {
	connID := c.ID()
	label := sanitizeOutboundDisplay(c.Name(), maxOutboundLabelRunes)
	if label == "" {
		label = connID
	}
	optKey := "unavailable"
	identity := connectorwire.OutboundIdentityUser
	if connID == "larkcli" {
		optKey = "bot"
		identity = connectorwire.OutboundIdentityBot
	}
	reason := "sender is unavailable right now"
	if errors.Is(err, context.DeadlineExceeded) {
		reason = "timed out checking sender availability"
	} else if msg := sanitizeOutboundDisplay(err.Error(), maxOutboundReasonRunes); msg != "" {
		reason = msg
	}
	return assistantwire.InboxOutboundOption{
		Key:               proto.SenderKey(connID + ":" + optKey),
		Connector:         connID,
		OptionKey:         optKey,
		Label:             label,
		Identity:          identity,
		ChatScope:         connectorwire.OutboundChatScopeUnknown,
		DispatchTarget:    sanitizeOutboundCanonicalTarget(dispatchTarget),
		Disabled:          true,
		UnavailableReason: reason,
	}
}

func sanitizePreparedOptions(c connector.Connector, raw []connectorwire.OutboundOption, dispatchTarget string) []assistantwire.InboxOutboundOption {
	connID := c.ID()
	fallbackLabel := sanitizeOutboundDisplay(c.Name(), maxOutboundLabelRunes)
	if fallbackLabel == "" {
		fallbackLabel = connID
	}
	cleanDispatch := sanitizeOutboundCanonicalTarget(dispatchTarget)
	limit := min(len(raw), maxOutboundOptionsPerConnector)
	seen := make(map[string]struct{}, limit)
	out := make([]assistantwire.InboxOutboundOption, 0, limit)
	for _, opt := range raw[:limit] {
		optKey := sanitizeOutboundOptionKey(opt.OptionKey)
		if optKey == "" || !opt.Identity.Valid() {
			continue
		}
		if _, dup := seen[optKey]; dup {
			continue
		}
		seen[optKey] = struct{}{}
		label := sanitizeOutboundDisplay(opt.Label, maxOutboundLabelRunes)
		if label == "" {
			label = fallbackLabel
		}
		scope := opt.ChatScope
		if !scope.Valid() {
			scope = connectorwire.OutboundChatScopeUnknown
		}
		out = append(out, assistantwire.InboxOutboundOption{
			Key:               proto.SenderKey(connID + ":" + optKey),
			Connector:         connID,
			OptionKey:         optKey,
			Label:             label,
			Detail:            sanitizeOutboundDisplay(opt.Detail, maxOutboundDetailRunes),
			Identity:          opt.Identity,
			ChatScope:         scope,
			DispatchTarget:    cleanDispatch,
			ResolvedTarget:    sanitizeOutboundToken(opt.ResolvedTarget, maxOutboundResolvedTargetBytes),
			ResolvedName:      sanitizeOutboundDisplay(opt.ResolvedName, maxOutboundResolvedNameRunes),
			Disabled:          opt.Disabled,
			UnavailableReason: sanitizeOutboundDisplay(opt.UnavailableReason, maxOutboundReasonRunes),
			Hint:              sanitizeOutboundDisplay(opt.Hint, maxOutboundHintRunes),
		})
	}
	return out
}

func sortOutboundOptions(opts []assistantwire.InboxOutboundOption) {
	rank := func(o assistantwire.InboxOutboundOption) int {
		if o.Connector == "larkcli" {
			if o.OptionKey == "bot" {
				return 0
			}
			return 1
		}
		return 2
	}
	sort.SliceStable(opts, func(i, j int) bool {
		ri, rj := rank(opts[i]), rank(opts[j])
		if ri != rj {
			return ri < rj
		}
		if opts[i].Connector != opts[j].Connector {
			return opts[i].Connector < opts[j].Connector
		}
		if opts[i].Connector == "larkcli" && opts[i].OptionKey != opts[j].OptionKey {
			return opts[i].OptionKey < opts[j].OptionKey
		}
		return false
	})
}

// stripUnsafeOutboundDisplay removes ANSI/CSI/OSC escape sequences, C0/C1
// control characters, Unicode Cf format/BiDi/zero-width controls, line/paragraph
// separators, and invalid UTF-8 bytes from untrusted plugin-supplied display strings.
func stripUnsafeOutboundDisplay(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		if s[i] == 0x1b {
			i++
			if i >= len(s) {
				break
			}
			switch s[i] {
			case '[': // CSI
				i++
				for i < len(s) && s[i] >= 0x30 && s[i] <= 0x3f {
					i++
				}
				for i < len(s) && s[i] >= 0x20 && s[i] <= 0x2f {
					i++
				}
				if i < len(s) && s[i] >= 0x40 && s[i] <= 0x7e {
					i++
				}
			case ']': // OSC
				i++
				for i < len(s) {
					if s[i] == 0x07 {
						i++
						break
					}
					if s[i] == 0x1b && i+1 < len(s) && s[i+1] == '\\' {
						i += 2
						break
					}
					i++
				}
			default:
				if s[i] >= 0x40 && s[i] <= 0x5f {
					i++
				}
			}
			continue
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		i += size
		if r == utf8.RuneError && size == 1 {
			continue
		}
		if r == '\r' || r == '\n' || r == '\t' || r == 0x2028 || r == 0x2029 {
			b.WriteByte(' ')
			continue
		}
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) || unicode.Is(unicode.Cf, r) {
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

func sanitizeOutboundDisplay(s string, maxRunes int) string {
	clean := strings.Join(strings.Fields(stripUnsafeOutboundDisplay(s)), " ")
	if maxRunes <= 0 {
		return clean
	}
	runes := []rune(clean)
	if len(runes) > maxRunes {
		return string(runes[:maxRunes]) + "…"
	}
	return clean
}

func sanitizeOutboundNoSpaceToken(raw string, maxBytes int) string {
	val := strings.TrimSpace(raw)
	if val == "" || len(val) > maxBytes || !utf8.ValidString(val) {
		return ""
	}
	for _, r := range val {
		if r <= 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) || unicode.IsSpace(r) || r == 0x2028 || r == 0x2029 || unicode.Is(unicode.Cf, r) {
			return ""
		}
	}
	return val
}

func sanitizeOutboundOptionKey(raw string) string {
	return sanitizeOutboundNoSpaceToken(raw, maxOutboundOptionKeyBytes)
}

func sanitizeOutboundReplyTo(raw string) string {
	return sanitizeOutboundPathSafeToken(raw, maxOutboundReplyToBytes)
}

func sanitizeOutboundSourceAccount(raw string) string {
	return sanitizeOutboundPathSafeToken(raw, maxOutboundSourceAccountBytes)
}

// sanitizeOutboundPathSafeToken strictly validates identifier tokens that may
// enter URL paths, query strings, CLI flags, or connector dispatch targets,
// rejecting leading '-', control/whitespace/BiDi/Cf characters, path separators,
// dot/dot-dot traversal, and URL query/fragment/percent delimiters.
func sanitizeOutboundPathSafeToken(raw string, maxBytes int) string {
	val := sanitizeOutboundNoSpaceToken(raw, maxBytes)
	if val == "" || val == "." || strings.Contains(val, "..") || strings.HasPrefix(val, "-") {
		return ""
	}
	for i := 0; i < len(val); i++ {
		switch val[i] {
		case '/', '\\', '?', '#', '%':
			return ""
		}
	}
	return val
}

// sanitizeOutboundCanonicalTarget strictly validates conversation targets and
// plugin-supplied canonical_target values, rejecting control/whitespace/BiDi
// characters, path separators, dot-dot traversal, and URL query/fragment/
// percent delimiters.
func sanitizeOutboundCanonicalTarget(raw string) string {
	return sanitizeOutboundPathSafeToken(raw, maxOutboundTargetBytes)
}

// sanitizeOutboundRecallAction enforces a strict non-gate action token
// matching ^[A-Za-z0-9._:-]+$ (no whitespace, no '/') so no plugin can ever
// emit "METHOD /path" and collide with sent_recall_gate.go:isGateCall.
func sanitizeOutboundRecallAction(raw string) string {
	val := strings.TrimSpace(raw)
	if val == "" || len(val) > maxOutboundActionBytes {
		return ""
	}
	for i := 0; i < len(val); i++ {
		ch := val[i]
		ok := (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') ||
			ch == '.' || ch == '_' || ch == ':' || ch == '-'
		if !ok {
			return ""
		}
	}
	return val
}

func isReservedOutboundTargetKey(key string) bool {
	switch strings.ToLower(key) {
	case "command", "chat", "identity", "connector", "chat_scope",
		"account_scope", "target_kind", "reply_to", "reply_in_thread", "thread_id":
		return true
	default:
		return false
	}
}

func sanitizeOutboundToken(raw string, maxBytes int) string {
	val := strings.TrimSpace(raw)
	if val == "" || len(val) > maxBytes || !utf8.ValidString(val) {
		return ""
	}
	for _, r := range val {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) || r == 0x2028 || r == 0x2029 || unicode.Is(unicode.Cf, r) {
			return ""
		}
	}
	return val
}

func sanitizeOutboundTargetMap(in map[string]string) map[string]string {
	if len(in) == 0 {
		return nil
	}
	keys := make([]string, 0, len(in))
	for k := range in {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make(map[string]string, min(len(keys), maxOutboundTargetEntries))
	for _, k := range keys {
		if len(out) >= maxOutboundTargetEntries {
			break
		}
		ck := sanitizeOutboundToken(k, maxOutboundTargetKeyBytes)
		if ck == "" || isReservedOutboundTargetKey(ck) {
			continue
		}
		cv := sanitizeOutboundToken(in[k], maxOutboundTargetValueBytes)
		if cv == "" {
			continue
		}
		out[ck] = cv
	}
	if len(out) == 0 {
		return nil
	}
	return out
}
