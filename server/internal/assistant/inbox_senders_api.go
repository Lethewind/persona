package assistant

import (
	"cmp"
	"context"
	"errors"
	"github.com/nwverse/persona/server/internal/assistant/settings/standing"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/approvaldurable"
	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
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

var ()

// ownFullDevice: r was relayed from one of the user's own registered full devices (requestrole.OwnFullDevice).
func ownFullDevice(r *http.Request) bool { return requestrole.OwnFullDevice(r) }

type inboxSelectedSender struct {
	key      proto.SenderKey
	surface  string
	resolved *assistantwire.InboxOutboundOption
	spec     record.ReplyDestination
}

type inboxSelectedSenderKey struct{}

func withInboxSelectedSender(ctx context.Context, key proto.SenderKey, surface string) context.Context {
	return context.WithValue(ctx, inboxSelectedSenderKey{}, &inboxSelectedSender{
		key:     key,
		surface: surface,
	})
}

func withResolvedInboxSender(ctx context.Context, key proto.SenderKey, surface string, spec record.ReplyDestination, chosen assistantwire.InboxOutboundOption) context.Context {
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
		var asked *int
		if hasVersion {
			asked = &version
		}
		choice, ok := s.inbox.ReplyChoice(id, asked, inboxCfg.Visibility)
		if !ok {
			_, storedOK, err := s.storedInboxItem(ctx, id)
			if err != nil {
				s.logf("inbox: senders: read a done item: %v", err)
				apierr.WriteCode(w, http.StatusServiceUnavailable, assistantwire.CodeInboxUnavailable, errInboxUnavailable)
				return
			}
			if !storedOK {
				apierr.Write(w, http.StatusNotFound, ledger.ErrNoItem)
				return
			}
			apierr.WriteJSON(w, assistantwire.InboxSendersResponse{Options: []proto.SenderOption{}})
			return
		}
		spec, eligible := choice.Destination()
		textHint, mentionsHint := choice.Text()
		if !eligible {
			apierr.WriteJSON(w, assistantwire.InboxSendersResponse{Options: []proto.SenderOption{}})
			return
		}
		ownerIdentity, _ := standing.Identity(ctx, s)
		lang := i18n.OfWriter(w).Or(s.lang(ctx))
		wireMentions, unmatchedPlain := outboundtext.InboxMentionsForPrepareDetail(textHint, mentionsHint)
		opts, err := s.prepareInboxOutboundOptions(i18n.With(ctx, lang), spec, textHint, wireMentions, ownerIdentity)
		if err != nil || len(opts) == 0 {
			apierr.WriteJSON(w, assistantwire.InboxSendersResponse{Options: []proto.SenderOption{}})
			return
		}
		outboundvoice.EnforceCrossChannelThreadGuard(opts, spec.Channel(), spec.InThread(), lang)
		outboundtext.AnnotateMentionHints(lang, opts, unmatchedPlain)
		defaultSender := outboundvoice.ChooseInboxDefaultSender(opts, spec.Channel(), spec.SourceAccount(), ownerIdentity)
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

func (s *Service) prepareInboxOutboundOptions(ctx context.Context, spec record.ReplyDestination, text string, mentions []connectorwire.OutboundMention, ownerIdentity string) ([]assistantwire.InboxOutboundOption, error) {
	res, err := s.prepareOutboundRequest(ctx, assistantwire.InboxOutboundPrepareParams{
		Channel:         spec.Channel(),
		Target:          spec.Target(),
		Text:            text,
		Mentions:        mentions,
		DefaultIdentity: connectorwire.OutboundIdentity(ownerIdentity),
		ReplyTo:         spec.ReplyTo(),
		ReplyInThread:   spec.InThread(),
		SourceAccount:   spec.SourceAccount(),
	})
	if err != nil {
		return nil, err
	}
	return res.Options, nil
}

// resolveSelectedInboxSender performs a live server-side prepare for spec and
// requires selected to match an enabled prepared option exactly. Any missing,
// disabled, malformed, cross-channel-thread, or mismatched selection fails
// closed with record.ErrInvalidSender before any send attempt or transport call.
func (s *Service) resolveSelectedInboxSender(ctx context.Context, spec record.ReplyDestination, text string, mentions []connectorwire.OutboundMention, selected proto.SenderKey) (assistantwire.InboxOutboundOption, error) {
	if !validSelectedSenderKey(selected) {
		return assistantwire.InboxOutboundOption{}, record.ErrInvalidSender
	}
	ownerIdentity, _ := standing.Identity(ctx, s)
	opts, err := s.prepareInboxOutboundOptions(ctx, spec, text, mentions, ownerIdentity)
	if err != nil || len(opts) == 0 {
		return assistantwire.InboxOutboundOption{}, record.ErrInvalidSender
	}
	outboundvoice.EnforceCrossChannelThreadGuard(opts, spec.Channel(), spec.InThread(), "")
	expected, _ := ctx.Value(inboxExpectedSenderKey{}).(string)
	return inboxreconcile.SelectInboxOutboundOption(opts, selected, expected, record.ErrInvalidSender, errInboxSenderChanged)
}

// replyInboxSelectedSender dispatches an inbox reply or confirmed suggestion
// strictly through InboxOutboundSend to the owner-chosen sender option, with
// live whitelist verification, zero cross-connector fallback, and SentAsUser +
// Recaller settlement parity. Called under r.once.mu from replyInboxDoFull.
func (s *Service) replyInboxSelectedSender(ctx context.Context, r inboxReplyReq, sel *inboxSelectedSender) (bool, error) {
	if len(r.changes) > 0 {
		return false, record.ErrInvalidSender
	}
	inboxCfg, cfgErr := s.inboxConfigFresh(ctx)
	if cfgErr != nil {
		return false, &rpc.Error{Code: assistantwire.CodeInboxSendFailed, Message: "inbox configuration unavailable"}
	}
	was, err := s.inbox.ReplyEvidence(r.id, inboxCfg.Visibility)
	if err != nil {
		return false, err
	}
	liveCopy := was.Source()
	machine, session := was.Conversation()
	var draft, handed string // draft: the model's text the owner saw, against which the sent text tells an edit; handed: a draft the reply box was handed (#28305)
	var lintReport *proto.VoiceLintReport
	var card proto.ToneCardRef                                                 // the tone card the model's text was written with (#28985)
	confirmation, _ := ctx.Value(suggestionReplyOnly{}).(*ledger.Confirmation) // a confirmation sends its suggestion as its attempt froze it:
	var confirmed *record.InboxSuggestionAttempt
	if confirmation != nil {
		confirmed = confirmation.Attempt()
	}
	confirmedOrEmpty := cmp.Or(confirmed, &record.InboxSuggestionAttempt{})
	frozen := confirmedOrEmpty.Proposal // a later one of the same text may carry another card
	approvedPayloadHash, approvedTransportHash := confirmedOrEmpty.Approved()
	draftPayloadHash, unresolvedEntityCount := confirmedOrEmpty.DraftSummary()
	sendText, auditText, wireMentions, rendererVersion, hasFrozenTransport := confirmedOrEmpty.FrozenTransport()
	switch sent, _ := ctx.Value(sentDraftKey{}).(*outboundvoice.SentDraft); sel.surface {
	case inboxSurfaceSuggestion, inboxSurfaceHandoff: // a handoff card's is its conversation's suggestion
		if g := cmp.Or(frozen, was.Suggestion()); g != nil {
			lintReport, draft, card = outboundvoice.TelemetryLintReportForCard(g.TelemetryLintReport, g.LintReport, g.ComposeAnnotated), g.Text, g.ToneCard
		}
	case inboxSurfaceTaskDraft:
		draft, card = sent.Text(), sent.Card() // the message card's (sentDraft)
	case inboxSurfaceReply: // a confirmed suggestion names its draft; else only enough shared text says one was used
		if frozen != nil {
			handed, card = frozen.Text, frozen.ToneCard
		} else {
			handed, card = outboundvoice.MadeFrom(was.Drafts(), r.text).TextCard()
		}
		draft = handed
	}
	replied, open := was.State()
	repeated := !suggestionSendOnly(ctx) && r.once.Repeated(r.sendID, replied, open)

	if was.Hidden() {
		return false, record.ErrCannotReply
	}
	spec, ok := s.inbox.ReplyDestination(&liveCopy)
	if !ok {
		return false, record.ErrInvalidSender
	}
	if sel.resolved != nil && spec != sel.spec {
		return false, record.ErrSuggestionStale
	}
	if repeated {
		return true, nil
	}

	// Check existing persistent send receipt BEFORE running live prepare so a
	// previously delivered or uncertain intent is never misreported as
	// delivered: "none" if the selected sender later became unavailable.
	prevState, stateErr := s.userDirectSendState(ctx, r.sendID)
	if stateErr != nil {
		return false, record.ErrReplyUnrecorded()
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
		return false, record.ErrReplyInDoubt()
	}

	var msg outboundtext.Message
	if !hasFrozenTransport {
		var err error
		msg, wireMentions, err = outboundtext.PrepareInboxOutboundPayload(r.text, r.mentions)
		if err != nil {
			return false, record.ErrInvalidSender
		}
	}
	var chosen assistantwire.InboxOutboundOption
	if sel.resolved != nil {
		chosen = *sel.resolved
		if spec.InThread() && chosen.Connector != spec.Channel() {
			return false, record.ErrInvalidSender
		}
		if expected, _ := ctx.Value(inboxExpectedSenderKey{}).(string); expected != "" && string(chosen.Identity) != expected {
			return false, errInboxSenderChanged
		}
	} else {
		var err error
		chosen, err = s.resolveSelectedInboxSender(ctx, spec, r.text, wireMentions, sel.key)
		if err != nil {
			return false, err
		}
	}

	if !hasFrozenTransport {
		var err error
		sendText, err = outboundtext.InboxSendText(msg, chosen)
		if err != nil {
			return false, record.ErrInvalidSender
		}
		auditText = sendText
	}
	dispatchTarget := cmp.Or(chosen.DispatchTarget, spec.Target())
	surface := sel.surface
	if surface == "" {
		surface = inboxSurfaceReply
	}
	sendReplyTo := spec.ReplyTo()
	if chosen.Connector != spec.Channel() {
		// Never forward a connector-private reply_to reference across
		// connectors. Plain quote-replies send as a new chat message;
		// reply_in_thread=true fails closed in extmgr if ever reached.
		sendReplyTo = ""
	}
	accountScope := approvaldurable.ResolveOptionAccountScope(spec.SourceAccount(), chosen.OptionKey)
	targetKind, _ := connectorwire.TargetKindFromChatScope(chosen.ChatScope)
	approval := approvaldurable.OutboundApproval{
		EventID:               outboundvoice.NewOutboundEventID(),
		Kind:                  "user_direct",
		Surface:               surface,
		Scenario:              "inbox_reply",
		Identity:              string(chosen.Identity),
		Machine:               machine,
		Session:               session,
		Thread:                spec.Thread(),
		SelectedSender:        string(chosen.Key),
		AccountScope:          accountScope,
		TargetKind:            targetKind,
		ResolvedTarget:        chosen.ResolvedTarget,
		InboxItemID:           r.id,
		SuggestionVersion:     confirmedOrEmpty.Version,
		ReplyTo:               sendReplyTo,
		ReplyInThread:         spec.InThread(),
		LintReport:            lintReport,
		EditedFrom:            outboundvoice.EditedDraft(draft, r.text),
		Draft:                 outboundvoice.HandedDraftSent(handed, r.text, auditText),
		ToneCard:              s.ownerstyle().ToneCardFor(r.text, card), // a tone adaptation's text names its card
		DraftPayloadHash:      draftPayloadHash,
		ApprovedPayloadHash:   approvedPayloadHash,
		UnresolvedEntityCount: unresolvedEntityCount,
	}
	if confirmed != nil {
		sentHash := record.DispatchPayloadHash(&liveCopy, sel.key, r.text, r.mentions, r.changes)
		if err := outboundvoice.VerifyApprovedPayloadHash(approvedPayloadHash, sentHash); err != nil {
			return false, err
		}
		if sel.resolved != nil || hasFrozenTransport || approvedTransportHash != "" {
			sentTransportHash := outboundvoice.ComputeInboxTransportPayloadHash(chosen.Connector, chosen.OptionKey, spec.Channel(), dispatchTarget, chosen.ResolvedTarget, sendReplyTo, spec.InThread(), sendText, wireMentions, rendererVersion)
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
				Channel:        spec.Channel(),
				Target:         dispatchTarget,
				ResolvedTarget: chosen.ResolvedTarget,
				Text:           sendText,
				Mentions:       wireMentions,
				ReplyTo:        sendReplyTo,
				ReplyInThread:  spec.InThread(),
				AccountScope:   approval.AccountScope,
				ChatScope:      chosen.ChatScope,
			}, &out); callErr != nil {
				return outboundSendSettlement{}, record.ErrReplyInDoubt()
			}
			settled, failedMsg, uncertain := approvaldurable.MapInboxOutboundSendResult(out)
			res := outboundSendSettlement{already: settled.Already(), messageRef: settled.MessageRef(), recallAction: settled.RecallAction(), target: settled.Target(), auditOutcome: settled.AuditOutcome(), releaseSendClaim: settled.ReleaseSendClaim()}
			if failedMsg != "" {
				return res, &rpc.Error{Code: assistantwire.CodeInboxSendFailed, Message: failedMsg}
			}
			if uncertain {
				return outboundSendSettlement{}, record.ErrReplyInDoubt()
			}
			return res, nil
		})
		if errors.Is(sendErr, errOutboundAuditUnrecorded) {
			return record.ErrReplyUnrecorded()
		}
		noteOutboundReadback(dctx, already)
		return sendErr
	}); err != nil {
		return false, err
	}
	r.once.SetClientID(r.sendID)
	return false, nil
}
