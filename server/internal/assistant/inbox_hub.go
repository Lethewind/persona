package assistant

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistant/approvaldurable"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/i18n"
)

const ( // The model configuration's purposes the inbox uses; Sorting's operations are assistantwire.TriageOperations.
	purposeTriage = "inbox.triage" // model 1: Sorting's other uses (reply policy, folders…), and its operations' default
	purposeJudge  = "inbox.judge"  // model 2: which "Needs you" items the AI twin takes
	purposeDraft  = "inbox.draft"  // "AI draft reply"
)
const purposeTriageRecheck, purposeTriageTitle = assistantwire.PurposeInboxTriageRecheck, assistantwire.PurposeInboxTriageTitle

// inboxModelJSON asks purpose's model (the assistant's model configuration, models.go) for a JSON object into out;
// maxTokens is the room the answer needs (0: the model's default). ctx's deadline bounds the call.
func (s *Service) inboxModelJSON(ctx context.Context, purpose, system, input string, maxTokens int, out any) error {
	ctx = models.WithInboxTriageCall(ctx)
	if maxTokens > 0 {
		return s.models().PurposeModel(purpose).JSONMax(ctx, system, input, maxTokens, out)
	}
	return s.models().PurposeModel(purpose).JSON(ctx, system, input, out)
}

// inboxModelComplete asks purpose's model for text (ctx with a deadline, like inboxModelJSON).
func (s *Service) inboxModelComplete(ctx context.Context, purpose, system, input string, maxTokens int) (string, error) {
	ctx = models.WithInboxTriageCall(ctx)
	return s.models().PurposeModel(purpose).Complete(ctx, system, input, maxTokens)
}

func modelUnconfigured(err error) bool { return ai.IsNotConfigured(err) }

// modelPaused: the model's connection is held; quota: its quota is used up (rather than busy).
func modelPaused(err error) (paused, quota bool) {
	var p *ai.PausedError
	if !errors.As(err, &p) {
		return false, false
	}
	return true, p.Reason == ai.ReasonQuota
}

// The hub's inbox methods (the sources'), by their wire names.
const (
	inboxKick          = assistantwire.InboxKick
	inboxReplyMail     = assistantwire.InboxReplyMail
	inboxReplyMethod   = assistantwire.InboxReply
	inboxSettle        = assistantwire.InboxSettle
	inboxGroupTool     = assistantwire.InboxGroupTool
	inboxGroupFallback = assistantwire.InboxGroupFallback
	inboxGroupAppend   = assistantwire.InboxGroupAppend
)

const inboxConfigFor = 30 * time.Second

func (s *Service) queryInboxConfig(ctx context.Context) (assistantwire.InboxConfig, error) {
	return s.fetchInboxConfig(ctx, false)
}

// Authorization requires an actual object, even when empty.
func (s *Service) fetchInboxConfig(ctx context.Context, cached bool) (assistantwire.InboxConfig, error) {
	if err := ctx.Err(); err != nil {
		return assistantwire.InboxConfig{}, err
	}
	params, _ := json.Marshal(map[string]bool{"cached": cached})
	p := AppCall{AppID: AppInbox, Method: assistantwire.InboxConfigMethod, Params: params}
	res, ok, err := s.localFleetAppCall(ctx, p)
	if !ok {
		res, err = s.hub.AppCall(ctx, p)
	}
	if err != nil {
		return assistantwire.InboxConfig{}, err
	}
	res = bytes.TrimSpace(res)
	if len(res) == 0 || bytes.Equal(res, []byte("null")) {
		return assistantwire.InboxConfig{}, errors.New("empty inbox configuration response")
	}
	var cfg assistantwire.InboxConfig
	if err := json.Unmarshal(res, &cfg); err != nil {
		return assistantwire.InboxConfig{}, err
	}
	return cfg, nil
}

func (s *Service) inboxConfig(ctx context.Context) assistantwire.InboxConfig {
	cfg, _ := s.readInboxConfig(ctx, true)
	return cfg
}

// Outbound authorization never substitutes cached policy on failure.
func (s *Service) inboxConfigFresh(ctx context.Context) (assistantwire.InboxConfig, error) {
	return s.readInboxConfig(ctx, false)
}

func (s *Service) readInboxConfig(ctx context.Context, cached bool) (assistantwire.InboxConfig, error) {
	b := &s.inbox
	b.cfgMu.Lock()
	epoch, at, last := b.cfgEpoch, b.cfgAt, b.cfg
	b.cfgMu.Unlock()
	if cached && (ctx.Err() != nil || time.Since(at) < inboxConfigFor) {
		return last, nil
	}
	cfg, err := s.fetchInboxConfig(ctx, cached)
	if err != nil && (!cached || !errors.Is(ctx.Err(), context.Canceled)) {
		s.logf("inbox: configuration read failed (fresh=%t): %v", !cached, err)
	}
	b.cfgMu.Lock()
	defer b.cfgMu.Unlock()
	if err == nil && b.cfgEpoch == epoch && (!cached || b.cfgAt == at) {
		b.cfg, b.cfgAt = cfg, time.Now()
	}
	if cached {
		return b.cfg, err
	}
	return cfg, err
}

// inboxMailBody is one mail read in full by the hub.
func (s *Service) inboxMailBody(ctx context.Context, ref assistantwire.InboxMailRef) (assistantwire.InboxMailMessage, error) {
	var m assistantwire.InboxMailMessage
	err := s.appCall(ctx, AppInbox, assistantwire.InboxMailBody, ref, &m)
	return m, err
}

type inboxExpectedSenderKey struct{}

var (
	errInboxSenderChanged       = i18n.Err("assistant-outbound.scope_changed")
	errOutboundUpgradeTransport = errors.New("message not sent: upgrade the extension manager before using outward-message settings")
)

// connectorReply sends a reply (or a document's status moves) through connector source at the hub, once per sendID
// ("": no such guard; inboxSent).
func (s *Service) connectorReply(ctx context.Context, source string, r connector.InboxReply, sendID string) (bool, error) {
	var sent assistantwire.InboxSent
	params := map[string]any{"source": source, "reply": r, "send_id": sendID, "draft": inboxDraftSent(ctx)}
	if source == "larkcli" {
		identity, err := s.outboundIdentity(ctx)
		if err != nil {
			return false, err
		}
		params["sender_identity"] = identity
	}
	if expected, _ := ctx.Value(inboxExpectedSenderKey{}).(string); expected != "" && params["sender_identity"] != expected {
		return false, errInboxSenderChanged
	}
	approval, automatic := ctx.Value(outboundApprovalKey{}).(outboundApproval)
	if automatic && params["sender_identity"] != approval.Identity {
		return false, i18n.Err("assistant-outbound.scope_changed")
	}
	if automatic && approval.Kind == "standing_authorization" {
		// Collection may have updated the item after its suggestion was checked.
		// Authorize the actual recipient at the transport boundary, not the snapshot.
		grant, err := s.messageGrant(ctx, source, messageTarget(r.Thread), approval.Scenario, approval.Identity)
		if err != nil {
			return false, err
		}
		if grant == nil || grant.ID != approval.ID {
			return false, i18n.Err("assistant-outbound.scope_changed")
		}
	}
	if automatic && approval.Kind == outboundApprovalCompositeOneShot {
		// Composite one-shot approvals require verified group ChatScope through
		// InboxOutboundSend and must never travel over legacy connectorReply.
		return false, i18n.Err("assistant-outbound.scope_changed")
	}
	if automatic && (((approval.Kind == "card" || approval.Kind == "autonomous") && !approval.LegacyNoPayloadHash) || approval.ApprovedPayloadHash != "") {
		sentHash := outboundvoice.ComputeConnectorReplyPayloadHash(source, r.Thread, approval.Identity, r.Text, approval.RendererVersion)
		if err := outboundvoice.VerifyApprovedPayloadHash(approval.ApprovedPayloadHash, sentHash); err != nil {
			return false, err
		}
		approval.SentPayloadHash = sentHash
	}
	if automatic || params["sender_identity"] == "user" {
		var policy struct {
			SenderIdentity bool `json:"sender_identity"`
		}
		if err := s.appCall(ctx, AppInbox, assistantwire.InboxMessagePolicy, map[string]any{}, &policy); err != nil || !policy.SenderIdentity {
			return false, errOutboundUpgradeTransport
		}
	}
	send := func() (bool, string, error) {
		err := s.appCall(ctx, AppInbox, inboxReplyMethod, params, &sent)
		return sent.Already, sent.MessageRef, err
	}
	var err error
	var already bool
	approvaldurable.ApplyInboxReplyScope(ctx, params, automatic, r.ItemID, &approval.EventID, &approval.InboxItemID, &approval.AccountScope, &approval.ReplyTo, &approval.TargetKind, &approval.ReplyInThread)
	if automatic {
		approval.Thread = r.Thread
		params["sender_identity"] = approval.Identity
		if approval.Kind == "standing_authorization" && approval.Scenario == "inbox_reply" {
			// Rewording a failed/uncertain draft must not turn it into a new
			// automatic attempt against the same incoming message.
			sendID = "auto-reply:" + namedClientID(source+"\n"+r.Thread+"\n"+r.Last+"\n"+approval.Identity)
			params["send_id"] = sendID
		}
		already, err = s.auditedMessage(ctx, source, messageTarget(r.Thread), r.Text, sendID, approval, send)
		if errors.Is(err, errOutboundAuditUnrecorded) {
			return false, unrecordedSuggestionReply()
		}
	} else {
		already, _, err = send()
	}
	noteOutboundReadback(ctx, already)
	s.inboxSent(sent, sendID)
	return already, err
}

// inboxSent notes a reply the hub had sent before under the same send id (a retry after the answer was lost): it is
// taken as sent.
func (s *Service) inboxSent(sent assistantwire.InboxSent, sendID string) {
	if sent.Already {
		s.logf("inbox: reply %s had gone out before: not sent again", sendID)
	}
}
