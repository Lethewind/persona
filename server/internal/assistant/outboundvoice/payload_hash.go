package outboundvoice

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistant/outboundtext"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/visiblewrite"
)

// PrepareMessageSendEnvelope builds the deterministic Phase 1 airlock envelope for a message_send
// outbound write and evaluates it through visiblewrite.PrepareEnvelope with zero LLM calls.
func PrepareMessageSendEnvelope(
	channel, target, replyTo string,
	replyInThread bool,
	sender, accountScope, text string,
	mentions []connectorwire.OutboundMention,
	links []string,
	attachments []visiblewrite.AttachmentRef,
) visiblewrite.PreparedWrite {
	env := buildMessageSendEnvelope(channel, target, replyTo, replyInThread, sender, accountScope, text, mentions, links, attachments, visiblewrite.RendererVersionV1)
	return visiblewrite.PrepareEnvelope(env)
}

// ComputeMessageSendPayloadHash computes the canonical SHA-256 payload hash for an assistant
// message_send write using the current default renderer version (RendererVersionV1).
func ComputeMessageSendPayloadHash(
	channel, target, replyTo string,
	replyInThread bool,
	sender, accountScope, text string,
	mentions []connectorwire.OutboundMention,
	links []string,
	attachments []visiblewrite.AttachmentRef,
) string {
	return ComputeMessageSendPayloadHashWithVersion(channel, target, replyTo, replyInThread, sender, accountScope, text, mentions, links, attachments, visiblewrite.RendererVersionV1)
}

// ComputeMessageSendPayloadHashWithVersion computes the canonical SHA-256 payload hash for an
// assistant message_send write bound to an explicit rendererVersion.
func ComputeMessageSendPayloadHashWithVersion(
	channel, target, replyTo string,
	replyInThread bool,
	sender, accountScope, text string,
	mentions []connectorwire.OutboundMention,
	links []string,
	attachments []visiblewrite.AttachmentRef,
	rendererVersion string,
) string {
	env := buildMessageSendEnvelope(channel, target, replyTo, replyInThread, sender, accountScope, text, mentions, links, attachments, rendererVersion)
	return visiblewrite.CanonicalPayloadHash(env)
}

// VerifyMessageSendDurableSnapshot verifies a frozen message_send durable approval snapshot
// against its explicit draftRendererVersion, frozenEditableText, and frozenDraftMentions
// (fail-closed on missing version/text or any route/payload tamper) without re-rendering from raw args.
func VerifyMessageSendDurableSnapshot(
	channel, target, replyTo string,
	replyInThread bool,
	defaultSender, accountScope string,
	draftSHA256, preparedEditableText string,
	draftRendererVersion, frozenEditableText string,
	frozenDraftMentions []connectorwire.OutboundMention,
	approvedPayloadHash string,
) error {
	ver := strings.TrimSpace(draftRendererVersion)
	if ver == "" {
		return fmt.Errorf("%w: %w", ErrApprovedTextMismatch, visiblewrite.ErrPayloadHashMismatch)
	}
	if frozenEditableText == "" && (draftSHA256 != "" || preparedEditableText != "") {
		return fmt.Errorf("%w: %w", ErrApprovedTextMismatch, visiblewrite.ErrPayloadHashMismatch)
	}
	rebuiltHash := ComputeMessageSendPayloadHashWithVersion(
		channel, target, replyTo, replyInThread,
		defaultSender, accountScope,
		frozenEditableText, frozenDraftMentions, nil, nil, ver,
	)
	return VerifyApprovedPayloadHash(approvedPayloadHash, rebuiltHash)
}

func buildMessageSendEnvelope(
	channel, target, replyTo string,
	replyInThread bool,
	sender, accountScope, text string,
	mentions []connectorwire.OutboundMention,
	links []string,
	attachments []visiblewrite.AttachmentRef,
	rendererVersion string,
) visiblewrite.Envelope {
	policy, ok := visiblewrite.LookupBuiltin("message_send")
	if !ok {
		policy = visiblewrite.NewToolPolicy("message_send", visiblewrite.AudienceHumanExternal)
	}
	ch := visiblewrite.ChannelIM
	dest := strings.TrimSpace(target)
	if trimmedCh := strings.TrimSpace(channel); trimmedCh != "" {
		dest = trimmedCh + ":" + dest
	}
	pt := visiblewrite.NewPayloadTarget(
		ch,
		dest,
		visiblewrite.WithTargetReplyTo(replyTo),
		visiblewrite.WithTargetReplyInThread(replyInThread),
		visiblewrite.WithTargetSender(sender),
		visiblewrite.WithTargetAccountScope(accountScope),
	)
	opts := []visiblewrite.EnvelopeOption{
		visiblewrite.WithChannel(ch),
		visiblewrite.WithTarget(pt),
		visiblewrite.WithRendererVersion(rendererVersion),
	}
	if mentionRefs := toVisibleMentionRefs(mentions); len(mentionRefs) > 0 {
		opts = append(opts, visiblewrite.WithMentions(mentionRefs))
	}
	if len(links) > 0 {
		opts = append(opts, visiblewrite.WithLinks(links))
	}
	if len(attachments) > 0 {
		opts = append(opts, visiblewrite.WithAttachments(attachments))
	}
	return visiblewrite.NewEnvelope(policy, text, opts...)
}

type optionRouteWire struct {
	Channel        string `json:"channel"`
	Connector      string `json:"connector"`
	OptionKey      string `json:"option_key"`
	DispatchTarget string `json:"dispatch_target"`
	ResolvedTarget string `json:"resolved_target"`
}

type optionSenderWire struct {
	Key      string `json:"key"`
	Identity string `json:"identity"`
}

// ComputeMessageSendOptionPayloadHash computes the canonical transport-bound SHA-256 hash for one
// prepared message_send InboxOutboundOption, covering channel, connector, option_key, dispatch
// target, resolved target, reply threading, sender key, sender identity, account scope, wire/send
// text, wire mentions, and renderer version without delimiter-collision ambiguity.
func ComputeMessageSendOptionPayloadHash(
	channel, connectorName, optionKey, dispatchTarget, resolvedTarget, replyTo string,
	replyInThread bool,
	senderKey, identity, accountScope, sendText string,
	mentions []connectorwire.OutboundMention,
	rendererVersion string,
) string {
	policy, ok := visiblewrite.LookupBuiltin("message_send")
	if !ok {
		policy = visiblewrite.NewToolPolicy("message_send", visiblewrite.AudienceHumanExternal)
	}
	routeRaw, _ := json.Marshal(optionRouteWire{
		Channel:        strings.TrimSpace(channel),
		Connector:      strings.TrimSpace(connectorName),
		OptionKey:      strings.TrimSpace(optionKey),
		DispatchTarget: strings.TrimSpace(dispatchTarget),
		ResolvedTarget: strings.TrimSpace(resolvedTarget),
	})
	senderRaw, _ := json.Marshal(optionSenderWire{
		Key:      strings.TrimSpace(senderKey),
		Identity: strings.TrimSpace(identity),
	})
	pt := visiblewrite.NewPayloadTarget(
		visiblewrite.ChannelIM,
		string(routeRaw),
		visiblewrite.WithTargetReplyTo(replyTo),
		visiblewrite.WithTargetReplyInThread(replyInThread),
		visiblewrite.WithTargetSender(string(senderRaw)),
		visiblewrite.WithTargetAccountScope(accountScope),
	)
	opts := []visiblewrite.EnvelopeOption{
		visiblewrite.WithChannel(visiblewrite.ChannelIM),
		visiblewrite.WithTarget(pt),
		visiblewrite.WithRendererVersion(rendererVersion),
	}
	if mentionRefs := toVisibleMentionRefs(mentions); len(mentionRefs) > 0 {
		opts = append(opts, visiblewrite.WithMentions(mentionRefs))
	}
	return visiblewrite.CanonicalPayloadHash(visiblewrite.NewEnvelope(policy, sendText, opts...))
}

// ComputeConnectorReplyPayloadHash computes the canonical transport-bound SHA-256 hash for a
// legacy connectorReply send over source, thread, sender identity, wire text, and renderer version.
func ComputeConnectorReplyPayloadHash(source, thread, identity, text, rendererVersion string) string {
	policy, ok := visiblewrite.LookupBuiltin("message_send")
	if !ok {
		policy = visiblewrite.NewToolPolicy("message_send", visiblewrite.AudienceHumanExternal)
	}
	routeRaw, _ := json.Marshal(optionRouteWire{
		Channel:        strings.TrimSpace(source),
		Connector:      strings.TrimSpace(source),
		DispatchTarget: strings.TrimSpace(thread),
	})
	senderRaw, _ := json.Marshal(optionSenderWire{
		Identity: strings.TrimSpace(identity),
	})
	pt := visiblewrite.NewPayloadTarget(
		visiblewrite.ChannelIM,
		string(routeRaw),
		visiblewrite.WithTargetSender(string(senderRaw)),
	)
	return visiblewrite.CanonicalPayloadHash(visiblewrite.NewEnvelope(
		policy,
		text,
		visiblewrite.WithChannel(visiblewrite.ChannelIM),
		visiblewrite.WithTarget(pt),
		visiblewrite.WithRendererVersion(rendererVersion),
	))
}

// FrozenOptionPayload freezes the exact rendered outbound bytes, wire mentions, renderer version,
// and canonical SHA-256 payload hash for one selectable message_send option at approval time.
// Serializing as an array of objects with allowlisted keys ("option_key", "send_text", "mentions",
// "renderer_version", "hash") keeps third-party connector keys out of JSON object keys (avoiding
// approval.ContainsCredential false positives) and ensures send-time dispatch sends frozen bytes
// verbatim without re-rendering.
type FrozenOptionPayload struct {
	optionKey       string
	sendText        string
	mentions        []connectorwire.OutboundMention
	rendererVersion string
	hash            string
}

type frozenOptionPayloadWire struct {
	OptionKey       string                          `json:"option_key"`
	SendText        string                          `json:"send_text"`
	Mentions        []connectorwire.OutboundMention `json:"mentions,omitempty"`
	RendererVersion string                          `json:"renderer_version"`
	Hash            string                          `json:"hash"`
}

func (o FrozenOptionPayload) OptionKey() string { return o.optionKey }
func (o FrozenOptionPayload) SendText() string  { return o.sendText }
func (o FrozenOptionPayload) Mentions() []connectorwire.OutboundMention {
	return slices.Clone(o.mentions)
}
func (o FrozenOptionPayload) RendererVersion() string { return o.rendererVersion }
func (o FrozenOptionPayload) Hash() string            { return o.hash }

func (o FrozenOptionPayload) MarshalJSON() ([]byte, error) {
	return json.Marshal(frozenOptionPayloadWire{
		OptionKey:       o.optionKey,
		SendText:        o.sendText,
		Mentions:        o.mentions,
		RendererVersion: o.rendererVersion,
		Hash:            o.hash,
	})
}

func (o *FrozenOptionPayload) UnmarshalJSON(data []byte) error {
	var w frozenOptionPayloadWire
	if err := json.Unmarshal(data, &w); err != nil {
		return err
	}
	o.optionKey = w.OptionKey
	o.sendText = w.SendText
	o.mentions = slices.Clone(w.Mentions)
	o.rendererVersion = w.RendererVersion
	o.hash = w.Hash
	return nil
}

func lookupFrozenOptionPayload(list []FrozenOptionPayload, key string) (FrozenOptionPayload, bool) {
	if len(list) == 0 {
		return FrozenOptionPayload{}, false
	}
	seen := make(map[string]struct{}, len(list))
	var found FrozenOptionPayload
	ok := false
	for _, item := range list {
		if _, dup := seen[item.optionKey]; dup {
			return FrozenOptionPayload{}, false // fail closed on ambiguous duplicate option_key
		}
		seen[item.optionKey] = struct{}{}
		if item.optionKey == key {
			found = item
			ok = true
		}
	}
	return found, ok
}

// FreezeMessageSendOptionPayloads pre-renders and freezes the exact transport-bound payload bytes,
// wire mentions, renderer version, and canonical payload hash for every selectable sender option
// (or the legacy connectorReply path keyed by "" when options is empty) at approval card creation.
func FreezeMessageSendOptionPayloads(
	channel, target, replyTo string,
	replyInThread bool,
	identity, accountScope string,
	options []assistantwire.InboxOutboundOption,
	prepared outboundtext.Message,
) []FrozenOptionPayload {
	const rendererVer = visiblewrite.RendererVersionV1
	if len(options) == 0 {
		return []FrozenOptionPayload{{
			optionKey:       "",
			sendText:        prepared.WireText,
			rendererVersion: rendererVer,
			hash:            ComputeConnectorReplyPayloadHash(channel, "larkcli:chat:"+target, identity, prepared.WireText, rendererVer),
		}}
	}
	mentions := outboundtext.PreparedMentions(prepared.Bindings)
	byKey := make(map[string]FrozenOptionPayload, len(options))
	for _, opt := range options {
		if opt.Disabled {
			continue
		}
		sendReplyTo, sendReplyInThread := "", false
		if replyTo != "" {
			if OptionSupportsNativeReply(opt, target, replyTo) {
				sendReplyTo = replyTo
				sendReplyInThread = replyInThread
			} else if replyInThread {
				continue
			}
		}
		dispatchTarget := opt.DispatchTarget
		if dispatchTarget == "" {
			dispatchTarget = target
		}
		sendText := prepared.EditableText
		if opt.Connector == "larkcli" {
			sendText = prepared.WireText
		}
		byKey[string(opt.Key)] = FrozenOptionPayload{
			optionKey:       string(opt.Key),
			sendText:        sendText,
			mentions:        slices.Clone(mentions),
			rendererVersion: rendererVer,
			hash: ComputeMessageSendOptionPayloadHash(
				channel, opt.Connector, opt.OptionKey, dispatchTarget, opt.ResolvedTarget,
				sendReplyTo, sendReplyInThread,
				string(opt.Key), string(opt.Identity), accountScope,
				sendText, mentions, rendererVer,
			),
		}
	}
	out := make([]FrozenOptionPayload, 0, len(byKey))
	for _, k := range slices.Sorted(maps.Keys(byKey)) {
		out = append(out, byKey[k])
	}
	return out
}

// ResolveMessageSendApproval verifies the chosen option's routing and frozen rendered bytes against
// the FrozenOptionPayload frozen at approval card creation (fail-closed against PrepOptions or
// payload tampering). When !edited, it returns the exact frozen SendText, Mentions, RendererVersion,
// and Hash verbatim so send-time dispatch NEVER re-renders. When edited (I2 user edit supremacy),
// it verifies the pre-edit frozen route first and then binds the new revision's rendered text,
// surviving mentions, current RendererVersionV1, hash, and recomputed unresolved entity count.
func ResolveMessageSendApproval(
	channel, target, replyTo string,
	replyInThread bool,
	identity, accountScope string,
	chosen *assistantwire.InboxOutboundOption,
	finalEditableText, finalWireText string,
	survivingMentions []connectorwire.OutboundMention,
	edited bool,
	frozenOptions []FrozenOptionPayload,
) (sendText string, sendMentions []connectorwire.OutboundMention, rendererVersion string, approvedHash string, editedUnresolved int, err error) {
	if chosen == nil {
		frozen, ok := lookupFrozenOptionPayload(frozenOptions, "")
		if !ok {
			return "", nil, "", "", 0, fmt.Errorf("%w: %w", ErrApprovedTextMismatch, visiblewrite.ErrPayloadHashMismatch)
		}
		frozenVer := strings.TrimSpace(frozen.rendererVersion)
		if frozenVer == "" {
			return "", nil, "", "", 0, fmt.Errorf("%w: %w", ErrApprovedTextMismatch, visiblewrite.ErrPayloadHashMismatch)
		}
		preHash := ComputeConnectorReplyPayloadHash(channel, "larkcli:chat:"+target, identity, frozen.sendText, frozenVer)
		if err := VerifyApprovedPayloadHash(frozen.hash, preHash); err != nil {
			return "", nil, "", "", 0, err
		}
		if !edited {
			return frozen.sendText, nil, frozenVer, frozen.hash, 0, nil
		}
		editedVer := visiblewrite.RendererVersionV1
		editedHash := ComputeConnectorReplyPayloadHash(channel, "larkcli:chat:"+target, identity, finalWireText, editedVer)
		editedPrep := PrepareMessageSendEnvelope(channel, target, "", false, "", accountScope, finalEditableText, survivingMentions, nil, nil)
		return finalWireText, nil, editedVer, editedHash, editedPrep.UnresolvedEntityCount(), nil
	}

	dispatchTarget := chosen.DispatchTarget
	if dispatchTarget == "" {
		dispatchTarget = target
	}
	frozen, ok := lookupFrozenOptionPayload(frozenOptions, string(chosen.Key))
	if !ok {
		return "", nil, "", "", 0, fmt.Errorf("%w: %w", ErrApprovedTextMismatch, visiblewrite.ErrPayloadHashMismatch)
	}
	frozenVer := strings.TrimSpace(frozen.rendererVersion)
	if frozenVer == "" {
		return "", nil, "", "", 0, fmt.Errorf("%w: %w", ErrApprovedTextMismatch, visiblewrite.ErrPayloadHashMismatch)
	}
	preHash := ComputeMessageSendOptionPayloadHash(
		channel, chosen.Connector, chosen.OptionKey, dispatchTarget, chosen.ResolvedTarget,
		replyTo, replyInThread,
		string(chosen.Key), string(chosen.Identity), accountScope,
		frozen.sendText, frozen.mentions, frozenVer,
	)
	if err := VerifyApprovedPayloadHash(frozen.hash, preHash); err != nil {
		return "", nil, "", "", 0, err
	}
	if !edited {
		return frozen.sendText, slices.Clone(frozen.mentions), frozenVer, frozen.hash, 0, nil
	}
	editedText := finalEditableText
	if chosen.Connector == "larkcli" {
		editedText = finalWireText
	}
	editedVer := visiblewrite.RendererVersionV1
	editedHash := ComputeMessageSendOptionPayloadHash(
		channel, chosen.Connector, chosen.OptionKey, dispatchTarget, chosen.ResolvedTarget,
		replyTo, replyInThread,
		string(chosen.Key), string(chosen.Identity), accountScope,
		editedText, survivingMentions, editedVer,
	)
	editedPrep := PrepareMessageSendEnvelope(channel, target, replyTo, replyInThread, string(chosen.Key), accountScope, finalEditableText, survivingMentions, nil, nil)
	return editedText, slices.Clone(survivingMentions), editedVer, editedHash, editedPrep.UnresolvedEntityCount(), nil
}

// ComputeInboxTransportPayloadHash binds the exact InboxOutboundSendParams fields and renderer
// version for a confirmed selected-sender inbox reply so transport-level mutations fail closed.
func ComputeInboxTransportPayloadHash(
	connectorName, optionKey, channel, dispatchTarget, resolvedTarget, replyTo string,
	replyInThread bool,
	sendText string,
	mentions []connectorwire.OutboundMention,
	rendererVersion string,
) string {
	policy, ok := visiblewrite.LookupBuiltin("inbox_suggest")
	if !ok {
		policy = visiblewrite.NewToolPolicy("inbox_suggest", visiblewrite.AudienceHumanExternal)
	}
	routeRaw, _ := json.Marshal(optionRouteWire{
		Channel:        strings.TrimSpace(channel),
		Connector:      strings.TrimSpace(connectorName),
		OptionKey:      strings.TrimSpace(optionKey),
		DispatchTarget: strings.TrimSpace(dispatchTarget),
		ResolvedTarget: strings.TrimSpace(resolvedTarget),
	})
	pt := visiblewrite.NewPayloadTarget(
		visiblewrite.ChannelIM,
		string(routeRaw),
		visiblewrite.WithTargetReplyTo(replyTo),
		visiblewrite.WithTargetReplyInThread(replyInThread),
	)
	opts := []visiblewrite.EnvelopeOption{
		visiblewrite.WithChannel(visiblewrite.ChannelIM),
		visiblewrite.WithTarget(pt),
		visiblewrite.WithRendererVersion(rendererVersion),
	}
	if mentionRefs := toVisibleMentionRefs(mentions); len(mentionRefs) > 0 {
		opts = append(opts, visiblewrite.WithMentions(mentionRefs))
	}
	return visiblewrite.CanonicalPayloadHash(visiblewrite.NewEnvelope(policy, sendText, opts...))
}

// FormatMailTargetKey builds a canonical key identifying a mail reply target's UID and version.
func FormatMailTargetKey(uid uint32, version string) string {
	v := strings.TrimSpace(version)
	if uid == 0 && v == "" {
		return ""
	}
	return fmt.Sprintf("%d:%s", uid, v)
}

// PrepareInboxReplyEnvelope builds and evaluates the deterministic Phase 1 airlock envelope for a
// confirmed inbox reply, producing DraftPayloadHash (identical to ComputeInboxReplyPayloadHash)
// and anonymous UnresolvedEntityCount with zero LLM calls.
func PrepareInboxReplyEnvelope(
	targetHash, mailTargetKey, selectedSender, text string,
	mentions []connectorwire.OutboundMention,
	changes []assistantwire.DocChange,
) visiblewrite.PreparedWrite {
	return visiblewrite.PrepareEnvelope(buildInboxReplyEnvelope(targetHash, mailTargetKey, selectedSender, text, mentions, changes))
}

// ComputeInboxReplyPayloadHash computes the canonical SHA-256 payload hash for a confirmed inbox
// reply covering target snapshot, optional mail target binding, selected sender, text, mentions,
// and exact-order JSON-encoded structured document changes.
func ComputeInboxReplyPayloadHash(
	targetHash, mailTargetKey, selectedSender, text string,
	mentions []connectorwire.OutboundMention,
	changes []assistantwire.DocChange,
) string {
	return visiblewrite.CanonicalPayloadHash(buildInboxReplyEnvelope(targetHash, mailTargetKey, selectedSender, text, mentions, changes))
}

func buildInboxReplyEnvelope(
	targetHash, mailTargetKey, selectedSender, text string,
	mentions []connectorwire.OutboundMention,
	changes []assistantwire.DocChange,
) visiblewrite.Envelope {
	policy, ok := visiblewrite.LookupBuiltin("inbox_suggest")
	if !ok {
		policy = visiblewrite.NewToolPolicy("inbox_suggest", visiblewrite.AudienceHumanExternal)
	}
	ch := visiblewrite.ChannelIM
	if strings.TrimSpace(mailTargetKey) != "" {
		ch = visiblewrite.ChannelEmail
	}
	pt := visiblewrite.NewPayloadTarget(
		ch,
		targetHash,
		visiblewrite.WithTargetSubject(mailTargetKey),
		visiblewrite.WithTargetSender(selectedSender),
	)
	var changeLines []string
	if len(changes) > 0 {
		changeLines = make([]string, 0, len(changes))
		for _, chg := range changes {
			raw, _ := json.Marshal(chg)
			changeLines = append(changeLines, string(raw))
		}
	}
	opts := []visiblewrite.EnvelopeOption{
		visiblewrite.WithChannel(ch),
		visiblewrite.WithTarget(pt),
	}
	if mentionRefs := toVisibleMentionRefs(mentions); len(mentionRefs) > 0 {
		opts = append(opts, visiblewrite.WithMentions(mentionRefs))
	}
	if len(changeLines) > 0 {
		opts = append(opts, visiblewrite.WithChanges(changeLines))
	}
	return visiblewrite.NewEnvelope(policy, text, opts...)
}

func toVisibleMentionRefs(mentions []connectorwire.OutboundMention) []visiblewrite.MentionRef {
	if len(mentions) == 0 {
		return nil
	}
	refs := make([]visiblewrite.MentionRef, 0, len(mentions))
	for _, m := range mentions {
		refs = append(refs, visiblewrite.NewMentionRef(m.Ref, m.Name, ""))
	}
	return refs
}

// VerifyApprovedPayloadHash enforces Hard Invariant I1 (approved_payload_hash == sent_payload_hash)
// fail-closed. Empty or mismatched hashes return an error wrapping both ErrApprovedTextMismatch and
// visiblewrite.ErrPayloadHashMismatch.
func VerifyApprovedPayloadHash(approvedHash, sentHash string) error {
	if err := visiblewrite.VerifyPayloadHash(approvedHash, sentHash); err != nil {
		return fmt.Errorf("%w: %w", ErrApprovedTextMismatch, err)
	}
	return nil
}

// StampThroughTelemetry attaches optional, strictly anonymous airlock payload hashes and unresolved
// entity counts onto a sent_as_user let_through map while enforcing im_bot isolation. It returns
// true iff at least one key was written.
func StampThroughTelemetry(
	through map[string]string,
	identity string,
	row *connectorwire.SentAsUser,
	draftHash, approvedHash, sentHash string,
	unresolvedEntities int,
) bool {
	if through == nil || IsBotIdentity(identity, row) {
		return false
	}
	wrote := false
	if h := strings.TrimSpace(draftHash); h != "" {
		through["draft_payload_hash"] = h
		wrote = true
	}
	if h := strings.TrimSpace(approvedHash); h != "" {
		through["approved_payload_hash"] = h
		wrote = true
	}
	if h := strings.TrimSpace(sentHash); h != "" {
		through["sent_payload_hash"] = h
		wrote = true
	}
	if unresolvedEntities > 0 {
		through["unresolved_entity_count"] = strconv.Itoa(unresolvedEntities)
		wrote = true
	}
	return wrote
}

// FormatOutboundSendSummary renders the localized owner approval card summary for message_send.
func FormatOutboundSendSummary(
	l i18n.Lang,
	channel, targetDisplay, scopeDisplay, senderDisplay, replyTo string,
	replyInThread bool,
	replyPreview string,
	boundMentions, plainMentions []string,
	msg outboundtext.Message,
) string {
	var b strings.Builder
	b.WriteString(i18n.T(l, "assistant-outbound.send_confirm", i18n.Args{
		"channel":  channel,
		"target":   targetDisplay,
		"identity": senderDisplay,
	}))
	if scopeDisplay != "" {
		b.WriteByte('\n')
		b.WriteString(i18n.T(l, "assistant-outbound.send_scope", i18n.Args{
			"scope": scopeDisplay,
		}))
	}
	if replyTo != "" {
		preview := outboundtext.SanitizeDisplay(replyPreview, outboundtext.MaxReplyPreviewRunes)
		b.WriteByte('\n')
		switch {
		case replyInThread && preview != "":
			b.WriteString(i18n.T(l, "assistant-outbound.send_reply_thread_preview", i18n.Args{
				"id": replyTo, "preview": preview,
			}))
		case replyInThread:
			b.WriteString(i18n.T(l, "assistant-outbound.send_reply_thread", i18n.Args{
				"id": replyTo,
			}))
		case preview != "":
			b.WriteString(i18n.T(l, "assistant-outbound.send_reply_preview", i18n.Args{
				"id": replyTo, "preview": preview,
			}))
		default:
			b.WriteString(i18n.T(l, "assistant-outbound.send_reply", i18n.Args{
				"id": replyTo,
			}))
		}
	}
	if boundMentions == nil && plainMentions == nil && len(msg.Bindings) > 0 {
		boundMentions, plainMentions = outboundtext.PreviewLabels(msg.Bindings, channel == "larkcli")
	} else if boundMentions == nil && plainMentions == nil && len(msg.MentionLabels) > 0 {
		boundMentions = msg.MentionLabels
	}
	if len(boundMentions) > 0 {
		b.WriteByte('\n')
		b.WriteString(i18n.T(l, "assistant-outbound.send_mentions", i18n.Args{
			"mentions": strings.Join(boundMentions, ", "),
		}))
	}
	if len(plainMentions) > 0 {
		b.WriteByte('\n')
		b.WriteString(i18n.T(l, "assistant-outbound.send_mentions_plain_text", i18n.Args{
			"mentions": strings.Join(plainMentions, ", "),
		}))
	}
	b.WriteString("\n\n")
	b.WriteString(i18n.T(l, "assistant-outbound.send_body", i18n.Args{
		"text": msg.EditableText,
	}))
	return b.String()
}

// CloneReplyPolicyConfig returns a defensive deep copy of cfg preserving nil vs empty Sources.
func CloneReplyPolicyConfig(cfg *assistantwire.InboxReplyPolicyConfig) *assistantwire.InboxReplyPolicyConfig {
	if cfg == nil {
		return nil
	}
	out := *cfg
	out.Sources = slices.Clone(cfg.Sources)
	if cfg.Categories != nil {
		out.Categories = make(map[string]string, len(cfg.Categories))
		for category, route := range cfg.Categories {
			out.Categories[category] = route
		}
	}
	if cfg.Routes != nil {
		out.Routes = make(map[string]string, len(cfg.Routes))
		for category, route := range cfg.Routes {
			out.Routes[category] = route
		}
	}
	return &out
}

// ValidateMessageSendBasics checks the required channel, target, text, idempotency key, and
// optional reply/account token invariants for message_send.
func ValidateMessageSendBasics(channel, target, text, key, replyTo string, replyInThread bool, sourceAccount string) error {
	if !ValidOutboundChannel(channel) || !ValidOutboundTarget(target) ||
		!utf8.ValidString(text) || strings.TrimSpace(text) == "" ||
		len(text) > outboundtext.MaxMessageBytes || strings.TrimSpace(key) == "" || len(key) > 200 {
		return errors.New("a valid channel, target, text (1–16000 bytes), and stable idempotency_key are required")
	}
	if replyInThread && replyTo == "" {
		return errors.New("reply_in_thread requires reply_to")
	}
	if replyTo != "" && !ValidOutboundToken(replyTo, 200) {
		return errors.New("reply_to must be a valid message ID without spaces or control characters")
	}
	if sourceAccount != "" && !ValidOutboundToken(sourceAccount, 128) {
		return errors.New("source_account must be a valid account identifier without spaces or control characters")
	}
	return nil
}

// AuditText cleans NUL/invalid UTF-8 bytes and formats text for sent_as_user audit storage.
func AuditText(s string, maxBytes int) string {
	if s == "" {
		return ""
	}
	clean := strings.ToValidUTF8(strings.ReplaceAll(s, "\x00", ""), "")
	raw, _ := json.Marshal(map[string]string{"text": clean})
	return proto.WrittenText(raw, maxBytes)
}

// MessageSendReplacementScope builds the prepared-card replacement key for message_send.
func MessageSendReplacementScope(machine, session, channel, target, key, replyTo string, replyInThread bool, sourceAccount string) string {
	replacement := machine + "\x00" + session + "\x00message_send\x00" + channel + "\x00" + target + "\x00" + key
	if replyTo != "" || replyInThread || sourceAccount != "" {
		replacement += "\x00" + replyTo + "\x00" + strconv.FormatBool(replyInThread) + "\x00" + sourceAccount
	}
	return replacement
}

// FilterMessageSendOptions applies visibility, unresolved-target, and native reply/thread guards
// to prepOptions in place. It returns (suppressReplyPreview, err).
func FilterMessageSendOptions(
	visCfg *assistantwire.InboxVisibilityConfig,
	channel, target, replyTo string,
	replyInThread bool,
	lang i18n.Lang,
	prepOptions []assistantwire.InboxOutboundOption,
) (bool, error) {
	suppressReplyPreview := false
	if len(prepOptions) > 0 {
		if AnyOptionReportsDM(visCfg, channel, prepOptions) {
			return false, i18n.Err("assistant-outbound.larkcli_chat_excluded")
		}
		hasVerifiedGroup := false
		for _, opt := range prepOptions {
			if !opt.Disabled && opt.ChatScope == connectorwire.OutboundChatScopeGroup {
				hasVerifiedGroup = true
				break
			}
		}
		excludedReason := i18n.T(lang, "assistant-outbound.larkcli_chat_excluded")
		excludedCount := 0
		for i := range prepOptions {
			if !VisibilityApplies(visCfg, channel, prepOptions[i].Connector) {
				continue
			}
			// Preserve an already-disabled unknown-scope option's honest reason
			// (e.g. larkcli requiring an oc_ chat ID for a numeric feedId) when
			// another enabled option has positively verified the chat as a group.
			if visCfg != nil && visCfg.DirectChats &&
				prepOptions[i].Disabled &&
				prepOptions[i].ChatScope == connectorwire.OutboundChatScopeUnknown &&
				hasVerifiedGroup {
				continue
			}
			if TargetExcludedByVisibility(visCfg, channel, prepOptions[i].Connector, target, prepOptions[i].DispatchTarget, prepOptions[i].ResolvedTarget, prepOptions[i].ChatScope) {
				prepOptions[i].Disabled = true
				prepOptions[i].UnavailableReason = excludedReason
				prepOptions[i].ResolvedName = ""
				prepOptions[i].Detail = ""
				prepOptions[i].Hint = ""
				excludedCount++
			}
		}
		if excludedCount > 0 {
			suppressReplyPreview = true
		}
		if excludedCount == len(prepOptions) {
			return false, i18n.Err("assistant-outbound.larkcli_chat_excluded")
		}
	}

	if !ValidMessageChat(target) {
		unresolvedReason := i18n.T(lang, "assistant-outbound.target_unresolved")
		for i := range prepOptions {
			if !prepOptions[i].Disabled && !HasVerifiedName(prepOptions[i], target, outboundtext.SanitizeDisplay) {
				prepOptions[i].Disabled = true
				prepOptions[i].UnavailableReason = unresolvedReason
				prepOptions[i].Hint = ""
			}
		}
	}

	if replyTo != "" {
		if replyInThread {
			threadReason := i18n.T(lang, "assistant-outbound.larkcli_cross_channel_thread_unsupported")
			for i := range prepOptions {
				if !prepOptions[i].Disabled && !OptionSupportsNativeReply(prepOptions[i], target, replyTo) {
					prepOptions[i].Disabled = true
					prepOptions[i].UnavailableReason = threadReason
					prepOptions[i].Hint = ""
				}
			}
		}
		hasNativeReply := false
		for _, opt := range prepOptions {
			if OptionSupportsNativeReply(opt, target, replyTo) {
				hasNativeReply = true
				break
			}
		}
		if !hasNativeReply {
			if reason := FirstDisabledReason(prepOptions, channel, outboundtext.SanitizeDisplay); reason != "" {
				return false, errors.New(reason)
			}
			return false, i18n.Err("assistant-outbound.reply_target_unverified")
		}
	}
	return suppressReplyPreview, nil
}

// IsBotGroupRuleDefault reports whether a prepared message_send card defaults to a verified
// larkcli bot group send eligible for standing-rule suggestion.
func IsBotGroupRuleDefault(prepHasCapOutbound bool, prepOptions []assistantwire.InboxOutboundOption, defaultSender proto.SenderKey, target string) bool {
	if !prepHasCapOutbound && len(prepOptions) == 0 {
		return true
	}
	for _, opt := range prepOptions {
		if opt.Key == defaultSender && !opt.Disabled &&
			!IsBotInviteOption(opt) &&
			(opt.OptionKey == "bot" || IsGroupBotKey(opt.Key) && opt.ResolvedTarget == target && opt.DispatchTarget == target) &&
			opt.Connector == "larkcli" &&
			opt.Identity == connectorwire.OutboundIdentityBot &&
			opt.ChatScope == connectorwire.OutboundChatScopeGroup &&
			(opt.DispatchTarget == "" || opt.DispatchTarget == target) {
			return true
		}
	}
	return false
}

// MapOutboundSendOutcome translates an InboxOutboundSendResult into settlement fields and errors.
func MapOutboundSendOutcome(out assistantwire.InboxOutboundSendResult, errRefused, errUnavailable error) (already bool, messageRef, recallAction string, target map[string]string, err error) {
	switch out.Outcome {
	case connectorwire.OutboundOutcomeSent:
		return false, out.MessageRef, out.RecallAction, out.Target, nil
	case connectorwire.OutboundOutcomeAlreadyDelivered:
		return true, out.MessageRef, out.RecallAction, out.Target, nil
	case connectorwire.OutboundOutcomeRefused:
		reason := outboundtext.SanitizeDisplay(out.Reason, 240)
		if reason == "" {
			return false, "", "", nil, errRefused
		}
		return false, "", "", nil, fmt.Errorf("%w: %s", errRefused, reason)
	case connectorwire.OutboundOutcomeUnavailable:
		reason := outboundtext.SanitizeDisplay(out.Reason, 240)
		if reason == "" {
			return false, "", "", nil, errUnavailable
		}
		return false, "", "", nil, fmt.Errorf("%w: %s", errUnavailable, reason)
	default:
		reason := outboundtext.SanitizeDisplay(out.Reason, 240)
		if reason == "" {
			return false, "", "", nil, errors.New("outbound delivery outcome is unknown")
		}
		return false, "", "", nil, errors.New(reason)
	}
}
