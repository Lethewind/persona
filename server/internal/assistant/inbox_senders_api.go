package assistant

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/approvaldurable"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistant/outboundtext"
	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

const (
	inboxSurfaceSuggestion = "inbox_suggestion"
	inboxSurfaceReply      = "inbox_reply"
	inboxSurfaceHandoff    = "handoff_card"
	inboxSurfaceTaskDraft  = "task_draft"

	inboxOutboundSendWait = 45 * time.Second
)

var (
	errInboxInvalidSender = i18n.Err("assistant-outbound.invalid_sender_selection")
)

// ownFullDevice: r was relayed from one of the user's own registered full devices (requestrole.OwnFullDevice).
func ownFullDevice(r *http.Request) bool { return requestrole.OwnFullDevice(r) }

// inboxOutboundSpec is the server-trusted outbound destination extracted from
// an IM inbox item. Clients never supply target, reply_to, reply_in_thread, or
// source_account on inbox routes.
type inboxOutboundSpec struct {
	channel       string
	target        string
	replyTo       string
	replyInThread bool
	sourceAccount string
	thread        string
}

type inboxSelectedSender struct {
	key      proto.SenderKey
	surface  string
	resolved *assistantwire.InboxOutboundOption
	spec     inboxOutboundSpec
}

type inboxSelectedSenderKey struct{}

func withInboxSelectedSender(ctx context.Context, key proto.SenderKey, surface string) context.Context {
	return context.WithValue(ctx, inboxSelectedSenderKey{}, &inboxSelectedSender{
		key:     key,
		surface: surface,
	})
}

func withResolvedInboxSender(ctx context.Context, key proto.SenderKey, surface string, spec inboxOutboundSpec, chosen assistantwire.InboxOutboundOption) context.Context {
	copyOpt := chosen
	return context.WithValue(ctx, inboxSelectedSenderKey{}, &inboxSelectedSender{
		key:      key,
		surface:  surface,
		resolved: &copyOpt,
		spec:     spec,
	})
}

func inboxSelectedSenderFromCtx(ctx context.Context) *inboxSelectedSender {
	sel, _ := ctx.Value(inboxSelectedSenderKey{}).(*inboxSelectedSender)
	return sel
}

func validSelectedSenderKey(raw proto.SenderKey) bool {
	return outboundvoice.ValidSelectedSenderKey(raw)
}

// extractInboxOutboundSpec extracts the server-trusted IM outbound target and
// reply/thread context from an inbox item. Non-IM and structured items (mail,
// documents, moments, non-Lark connectors, read-only items) return ok=false so
// no external connector prepare calls happen for them.
func extractInboxOutboundSpec(it *InboxItem) (inboxOutboundSpec, bool) {
	if it == nil {
		return inboxOutboundSpec{}, false
	}
	var larkFeed, larkReplyTo, larkThreadKind, connThread string
	var larkAcc int
	var larkTopic, connCanReply bool
	if it.Lark != nil {
		larkFeed, larkAcc, larkReplyTo, larkTopic, larkThreadKind = it.Lark.FeedID, it.Lark.AccountID, it.Lark.ReplyTo, it.Lark.IsTopic, it.Lark.ThreadKind
	}
	if it.Connector != nil {
		connCanReply, connThread = it.Connector.CanReply, it.Connector.Thread
	}
	ch, tgt, rto, inThread, acct, thr, ok := inboxreconcile.ExtractInboxOutboundSpec(
		it.Mail != nil || it.Doc != nil || it.Moment != nil, it.Source,
		it.Lark != nil, larkFeed, larkAcc, larkReplyTo, larkTopic, larkThreadKind, migratedThread(it),
		it.Connector != nil, connCanReply, connThread, it.Last, messageTarget,
	)
	if !ok {
		return inboxOutboundSpec{}, false
	}
	return inboxOutboundSpec{channel: ch, target: tgt, replyTo: rto, replyInThread: inThread, sourceAccount: acct, thread: thr}, true
}

func enforceCrossChannelThreadGuard(opts []assistantwire.InboxOutboundOption, sourceChannel string, replyInThread bool, lang i18n.Lang) {
	outboundvoice.EnforceCrossChannelThreadGuard(opts, sourceChannel, replyInThread, lang)
}

func chooseInboxDefaultSender(options []assistantwire.InboxOutboundOption, spec inboxOutboundSpec, ownerIdentity string) proto.SenderKey {
	return outboundvoice.ChooseInboxDefaultSender(options, spec.channel, spec.sourceAccount, ownerIdentity)
}

func (s *Service) inboxSendersRoutes() {
	s.handle("GET /api/v1/inbox/{id}/senders", func(w http.ResponseWriter, r *http.Request) {
		if !s.inboxUp(w, r) {
			return
		}
		if !ownFullDevice(r) {
			apierr.Write(w, http.StatusForbidden, errAnswerOnly)
			return
		}
		version := 0
		hasVersion := false
		if raw := strings.TrimSpace(r.URL.Query().Get("version")); raw != "" {
			v, err := strconv.Atoi(raw)
			if err != nil || v < 0 {
				apierr.Write(w, http.StatusBadRequest, errors.New("version must be a non-negative integer"))
				return
			}
			version, hasVersion = v, true
		}
		ctx := r.Context()
		inboxCfg, cfgErr := s.inboxConfigFresh(ctx)
		if cfgErr != nil {
			// Fail closed when fresh visibility configuration cannot be read.
			apierr.WriteJSON(w, assistantwire.InboxSendersResponse{Options: []proto.SenderOption{}})
			return
		}
		id := r.PathValue("id")
		b := &s.inbox
		b.mu.Lock()
		it, ok := b.items[id]
		var (
			spec         inboxOutboundSpec
			eligible     bool
			excluded     bool
			textHint     string
			mentionsHint []InboxMention
		)
		if ok {
			if it.MergedInto != "" {
				sv := b.items[it.MergedInto]
				if sv == nil {
					excluded = true
				} else {
					it = sv
				}
			}
			if !excluded && !it.open() {
				excluded = true
			}
			if !excluded {
				excluded = inboxVisibilityWithMembersExcludedLocked(b, it, inboxCfg.Visibility)
			}
			if !excluded {
				skipForVersion := false
				if hasVersion {
					g := currentSuggestion(it)
					if g == nil || g.Version != version || g.Kind != SuggestReply || g.Handback || len(g.Changes) > 0 {
						skipForVersion = true
					} else {
						textHint = g.Text
						mentionsHint = slices.Clone(g.Mentions)
					}
				}
				if !skipForVersion {
					spec, eligible = extractInboxOutboundSpec(it)
				}
			}
		}
		b.mu.Unlock()
		if !ok {
			_, storedOK, err := s.storedInboxItem(ctx, id)
			if err != nil {
				s.logf("inbox: senders: read a done item: %v", err)
				apierr.WriteCode(w, http.StatusServiceUnavailable, assistantwire.CodeInboxUnavailable, errInboxUnavailable)
				return
			}
			if !storedOK {
				apierr.Write(w, http.StatusNotFound, errNoInboxItem)
				return
			}
			apierr.WriteJSON(w, assistantwire.InboxSendersResponse{Options: []proto.SenderOption{}})
			return
		}
		if excluded || !eligible {
			apierr.WriteJSON(w, assistantwire.InboxSendersResponse{Options: []proto.SenderOption{}})
			return
		}
		ownerIdentity := ""
		if spec.channel == "larkcli" {
			if identity, err := s.outboundIdentity(ctx); err == nil {
				ownerIdentity = identity
			}
		}
		lang := i18n.OfWriter(w).Or(s.lang(ctx))
		wireMentions, unmatchedPlain := inboxMentionsForPrepareDetail(textHint, mentionsHint)
		opts, err := s.prepareInboxOutboundOptions(i18n.With(ctx, lang), spec, textHint, wireMentions, ownerIdentity)
		if err != nil || len(opts) == 0 {
			apierr.WriteJSON(w, assistantwire.InboxSendersResponse{Options: []proto.SenderOption{}})
			return
		}
		enforceCrossChannelThreadGuard(opts, spec.channel, spec.replyInThread, lang)
		outboundtext.AnnotateMentionHints(lang, opts, unmatchedPlain)
		defaultSender := chooseInboxDefaultSender(opts, spec, ownerIdentity)
		protoOpts := outboundvoice.ToProtoSenderOptions(opts, outboundtext.SanitizeDisplay)
		if protoOpts == nil {
			protoOpts = []proto.SenderOption{}
		}
		apierr.WriteJSON(w, assistantwire.InboxSendersResponse{
			Options:       protoOpts,
			DefaultSender: defaultSender,
		})
	})
}

func (s *Service) prepareInboxOutboundOptions(ctx context.Context, spec inboxOutboundSpec, text string, mentions []connectorwire.OutboundMention, ownerIdentity string) ([]assistantwire.InboxOutboundOption, error) {
	lang := i18n.From(ctx).Or(s.lang(ctx))
	prepCtx, cancel := context.WithTimeout(i18n.With(ctx, lang), outboundPrepareWait)
	defer cancel()
	var res assistantwire.InboxOutboundPrepareResult
	err := s.appCall(prepCtx, AppInbox, assistantwire.InboxOutboundPrepare, assistantwire.InboxOutboundPrepareParams{
		Channel:         spec.channel,
		Target:          spec.target,
		Text:            text,
		Mentions:        mentions,
		DefaultIdentity: connectorwire.OutboundIdentity(ownerIdentity),
		ReplyTo:         spec.replyTo,
		ReplyInThread:   spec.replyInThread,
		SourceAccount:   spec.sourceAccount,
	}, &res)
	if err != nil {
		return nil, err
	}
	return res.Options, nil
}

// resolveSelectedInboxSender performs a live server-side prepare for spec and
// requires selected to match an enabled prepared option exactly. Any missing,
// disabled, malformed, cross-channel-thread, or mismatched selection fails
// closed with errInboxInvalidSender before any send attempt or transport call.
func (s *Service) resolveSelectedInboxSender(ctx context.Context, spec inboxOutboundSpec, text string, mentions []InboxMention, selected proto.SenderKey) (assistantwire.InboxOutboundOption, error) {
	if !validSelectedSenderKey(selected) {
		return assistantwire.InboxOutboundOption{}, errInboxInvalidSender
	}
	ownerIdentity := ""
	if spec.channel == "larkcli" {
		if identity, err := s.outboundIdentity(ctx); err == nil {
			ownerIdentity = identity
		}
	}
	opts, err := s.prepareInboxOutboundOptions(ctx, spec, text, inboxMentionsForPrepare(text, mentions), ownerIdentity)
	if err != nil || len(opts) == 0 {
		return assistantwire.InboxOutboundOption{}, errInboxInvalidSender
	}
	enforceCrossChannelThreadGuard(opts, spec.channel, spec.replyInThread, "")
	expected, _ := ctx.Value(inboxExpectedSenderKey{}).(string)
	return inboxreconcile.SelectInboxOutboundOption(opts, selected, expected, errInboxInvalidSender, errInboxSenderChanged)
}

func inboxMentionsForPrepareDetail(text string, mentions []InboxMention) ([]connectorwire.OutboundMention, []string) {
	return outboundtext.InboxMentionsForPrepareDetail(text, mentions)
}

func inboxMentionsForPrepare(text string, mentions []InboxMention) []connectorwire.OutboundMention {
	surviving, _ := outboundtext.InboxMentionsForPrepareDetail(text, mentions)
	return surviving
}

func prepareInboxOutboundPayload(rawText string, mentions []InboxMention, targetConnector string) (string, string, []connectorwire.OutboundMention, error) {
	return outboundtext.PrepareInboxOutboundPayload(rawText, mentions, targetConnector)
}

// replyInboxSelectedSender dispatches an inbox reply or confirmed suggestion
// strictly through InboxOutboundSend to the owner-chosen sender option, with
// live whitelist verification, zero cross-connector fallback, and SentAsUser +
// Recaller settlement parity. Called under r.once.mu from replyInboxDoFull.
func (s *Service) replyInboxSelectedSender(ctx context.Context, r inboxReplyReq, sel *inboxSelectedSender) (bool, error) {
	if len(r.changes) > 0 {
		return false, errInboxInvalidSender
	}
	inboxCfg, cfgErr := s.inboxConfigFresh(ctx)
	if cfgErr != nil {
		return false, &rpc.Error{Code: assistantwire.CodeInboxSendFailed, Message: "inbox configuration unavailable"}
	}
	b := &s.inbox
	b.mu.Lock()
	live := b.items[r.id]
	if live == nil {
		b.mu.Unlock()
		return false, errNoInboxItem
	}
	if live.MergedInto != "" {
		b.mu.Unlock()
		return false, errInboxItemDone
	}
	excluded := inboxVisibilityWithMembersExcludedLocked(b, live, inboxCfg.Visibility)
	liveCopy := live.sourceCopy()
	var machine, session, draft, handed string // draft: the model's text the owner saw, against which the sent text tells an edit; handed: a draft the reply box was handed (#28305)
	var lintReport *proto.VoiceLintReport
	var card proto.ToneCardRef // the tone card the model's text was written with (#28985)
	if live.Agent != nil {
		machine, session = live.Agent.MachineID, live.Agent.SessionID
	}
	confirmed, _ := ctx.Value(suggestionReplyOnly{}).(*InboxSuggestionAttempt) // a confirmation sends its suggestion as its attempt froze it:
	confirmedOrEmpty := cmp.Or(confirmed, &InboxSuggestionAttempt{})
	frozen := confirmedOrEmpty.Proposal // a later one of the same text may carry another card
	approvedPayloadHash, approvedTransportHash := confirmedOrEmpty.approvedPayloadHash, confirmedOrEmpty.approvedTransportHash
	draftPayloadHash, unresolvedEntityCount := confirmedOrEmpty.draftPayloadHash, confirmedOrEmpty.unresolvedEntityCount
	frozenSendText, frozenAuditText, frozenWireMentions := confirmedOrEmpty.frozenSendText, confirmedOrEmpty.frozenAuditText, slices.Clone(confirmedOrEmpty.frozenWireMentions)
	frozenRendererVersion, hasFrozenTransport := confirmedOrEmpty.frozenRendererVersion, confirmedOrEmpty.hasFrozenTransport
	switch sent, _ := ctx.Value(sentDraftKey{}).(*outboundvoice.SentDraft); sel.surface {
	case inboxSurfaceSuggestion, inboxSurfaceHandoff: // a handoff card's is its conversation's suggestion
		if g := cmp.Or(frozen, currentSuggestion(live)); g != nil {
			lintReport, draft, card = outboundvoice.TelemetryLintReportForCard(g.TelemetryLintReport, g.LintReport, g.ComposeAnnotated), g.Text, g.ToneCard
		}
	case inboxSurfaceTaskDraft:
		draft, card = sent.Text(), sent.Card() // the message card's (sentDraft)
	case inboxSurfaceReply: // a confirmed suggestion names its draft; else only enough shared text says one was used
		if frozen != nil {
			handed, card = frozen.Text, frozen.ToneCard
		} else {
			handed, card = outboundvoice.MadeFrom(replyModelDrafts(live), r.text).TextCard()
		}
		draft = handed
	}
	repeated := !suggestionSendOnly(ctx) && r.once.Repeated(r.sendID, live.DoneBy == "replied", live.open())
	b.mu.Unlock()

	if excluded {
		return false, errCannotReply
	}
	spec, ok := extractInboxOutboundSpec(&liveCopy)
	if !ok {
		return false, errInboxInvalidSender
	}
	if sel.resolved != nil && spec != sel.spec {
		return false, errSuggestionStale
	}
	if repeated {
		return true, nil
	}

	// Check existing persistent send receipt BEFORE running live prepare so a
	// previously delivered or uncertain intent is never misreported as
	// delivered: "none" if the selected sender later became unavailable.
	prevState, stateErr := s.userDirectSendState(ctx, r.sendID)
	if stateErr != nil {
		return false, unrecordedSuggestionReply()
	}
	switch prevState {
	case db.SendStateDelivered:
		// Return already=false so replyInboxDoFull still converges archival
		// (noteSent / it.done / saveReplied) after a crash between send
		// settlement and item archival; subsequent retries hit r.once.repeated.
		r.once.SetClientID(r.sendID)
		return false, nil
	case "":
	default:
		return false, unknownSuggestionReply()
	}

	var chosen assistantwire.InboxOutboundOption
	if sel.resolved != nil {
		chosen = *sel.resolved
		if spec.replyInThread && chosen.Connector != spec.channel {
			return false, errInboxInvalidSender
		}
		if expected, _ := ctx.Value(inboxExpectedSenderKey{}).(string); expected != "" && string(chosen.Identity) != expected {
			return false, errInboxSenderChanged
		}
	} else {
		var err error
		chosen, err = s.resolveSelectedInboxSender(ctx, spec, r.text, r.mentions, sel.key)
		if err != nil {
			return false, err
		}
	}

	var (
		sendText        string
		auditText       string
		wireMentions    []connectorwire.OutboundMention
		rendererVersion string
	)
	if hasFrozenTransport {
		// Send the exact bytes frozen at confirmation time verbatim — NEVER re-render at send time.
		sendText, auditText, wireMentions, rendererVersion = frozenSendText, frozenAuditText, frozenWireMentions, frozenRendererVersion
	} else {
		var err error
		sendText, auditText, wireMentions, err = prepareInboxOutboundPayload(r.text, r.mentions, chosen.Connector)
		if err != nil {
			return false, errInboxInvalidSender
		}
	}

	dispatchTarget := chosen.DispatchTarget
	if dispatchTarget == "" {
		dispatchTarget = spec.target
	}
	surface := sel.surface
	if surface == "" {
		surface = inboxSurfaceReply
	}
	sendReplyTo := spec.replyTo
	if chosen.Connector != spec.channel {
		// Never forward a connector-private reply_to reference across
		// connectors. Plain quote-replies send as a new chat message;
		// reply_in_thread=true fails closed in extmgr if ever reached.
		sendReplyTo = ""
	}
	accountScope := approvaldurable.ResolveOptionAccountScope(spec.sourceAccount, chosen.OptionKey)
	targetKind, _ := connectorwire.TargetKindFromChatScope(chosen.ChatScope)
	approval := outboundApproval{
		EventID:               outboundvoice.NewOutboundEventID(),
		Kind:                  "user_direct",
		Surface:               surface,
		Scenario:              "inbox_reply",
		Identity:              string(chosen.Identity),
		Machine:               machine,
		Session:               session,
		Thread:                spec.thread,
		SelectedSender:        string(chosen.Key),
		AccountScope:          accountScope,
		TargetKind:            targetKind,
		ResolvedTarget:        chosen.ResolvedTarget,
		InboxItemID:           r.id,
		SuggestionVersion:     confirmedOrEmpty.Version,
		ReplyTo:               sendReplyTo,
		ReplyInThread:         spec.replyInThread,
		LintReport:            lintReport,
		EditedFrom:            outboundvoice.EditedDraft(draft, r.text),
		Draft:                 outboundvoice.HandedDraftSent(handed, r.text, auditText),
		ToneCard:              s.ownerstyle().ToneCardFor(r.text, card), // a tone adaptation's text names its card
		DraftPayloadHash:      draftPayloadHash,
		ApprovedPayloadHash:   approvedPayloadHash,
		UnresolvedEntityCount: unresolvedEntityCount,
	}
	if confirmed != nil {
		sentHash := inboxDispatchPayloadHash(&liveCopy, sel.key, r.text, r.mentions, r.changes)
		if err := outboundvoice.VerifyApprovedPayloadHash(approvedPayloadHash, sentHash); err != nil {
			return false, err
		}
		if sel.resolved != nil || hasFrozenTransport || approvedTransportHash != "" {
			sentTransportHash := outboundvoice.ComputeInboxTransportPayloadHash(chosen.Connector, chosen.OptionKey, spec.channel, dispatchTarget, chosen.ResolvedTarget, sendReplyTo, spec.replyInThread, sendText, wireMentions, rendererVersion)
			if err := outboundvoice.VerifyApprovedPayloadHash(approvedTransportHash, sentTransportHash); err != nil {
				return false, err
			}
			approval.RendererVersion = rendererVersion
			approval.ApprovedPayloadHash = approvedTransportHash
			approval.SentPayloadHash = sentTransportHash
		} else {
			approval.SentPayloadHash = sentHash
		}
	}
	if err := s.deliverInboxReply(ctx, r, func(dctx context.Context) error {
		already, sendErr := s.auditedOutboundMessage(dctx, chosen.Connector, dispatchTarget, auditText, r.sendID, approval, func() (outboundSendSettlement, error) {
			// Detach from request cancellation once transport starts so audit
			// and idempotency state stay consistent with external delivery.
			sendCtx, sendCancel := context.WithTimeout(context.WithoutCancel(dctx), inboxOutboundSendWait)
			defer sendCancel()
			var out assistantwire.InboxOutboundSendResult
			if callErr := s.appCall(sendCtx, AppInbox, assistantwire.InboxOutboundSend, assistantwire.InboxOutboundSendParams{
				Connector:      chosen.Connector,
				OptionKey:      chosen.OptionKey,
				RequestKey:     r.sendID,
				Channel:        spec.channel,
				Target:         dispatchTarget,
				ResolvedTarget: chosen.ResolvedTarget,
				Text:           sendText,
				Mentions:       wireMentions,
				ReplyTo:        sendReplyTo,
				ReplyInThread:  spec.replyInThread,
				AccountScope:   approval.AccountScope,
				ChatScope:      chosen.ChatScope,
			}, &out); callErr != nil {
				return outboundSendSettlement{}, unknownSuggestionReply()
			}
			settled, failedMsg, uncertain := approvaldurable.MapInboxOutboundSendResult(out)
			res := outboundSendSettlement{already: settled.Already(), messageRef: settled.MessageRef(), recallAction: settled.RecallAction(), target: settled.Target(), auditOutcome: settled.AuditOutcome(), releaseSendClaim: settled.ReleaseSendClaim()}
			if failedMsg != "" {
				return res, &rpc.Error{Code: assistantwire.CodeInboxSendFailed, Message: failedMsg}
			}
			if uncertain {
				return outboundSendSettlement{}, unknownSuggestionReply()
			}
			return res, nil
		})
		if errors.Is(sendErr, errOutboundAuditUnrecorded) {
			return unrecordedSuggestionReply()
		}
		noteOutboundReadback(dctx, already)
		return sendErr
	}); err != nil {
		return false, err
	}
	r.once.SetClientID(r.sendID)
	return false, nil
}
