package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/inboxsend"
	"github.com/nwverse/persona/server/internal/assistant/outboundtext"
	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/visiblewrite"
)

const (
	suggestionFailed = record.SuggestionFailed

	suggestionSent = record.SuggestionSent
)

// suggestionReplyOnly marks a confirmed reply's shared send path: the attempt-fenced completion below, rather
// than the direct /reply helper, commits its local effects. This marker is internal, never supplied by a client.
type suggestionReplyOnly struct{}

// suggestionReplyPolicyBeforeSend carries the exact authorization under which this durable attempt was reserved.
// It is internal context only: the per-item send mutex may wait while the live manager configuration changes.
type suggestionReplyPolicyBeforeSend struct{}

func cloneReplyPolicyForSend(cfg *assistantwire.InboxReplyPolicyConfig) *assistantwire.InboxReplyPolicyConfig {
	return outboundvoice.CloneReplyPolicyConfig(cfg)
}

func suggestionSendOnly(ctx context.Context) bool {
	_, only := ctx.Value(suggestionReplyOnly{}).(*ledger.Confirmation)
	return only
}

// confirmSuggestionReply sends the reply the user confirmed. false when the item's current suggestion is no reply to
// send. The ledger checks and stores; what it cannot know (a judgement of the final text, the chosen sender's words,
// what else went out to the chat) is found out here, between its steps.
func (s *Service) confirmSuggestionReply(ctx context.Context, id string, answer ledger.Response, in suggestionReq, judged *record.InboxReplyPolicySnapshot, judgeErr error) (record.InboxItem, bool, error) {
	clientID := strings.ToLower(strings.TrimSpace(in.ClientID))
	if !validClientID(clientID) { // the same suggestion confirmed again is the same send
		clientID = namedClientID(fmt.Sprintf("suggestion\n%s\n%d", id, in.Version))
	}
	approved := in.SelectedSender
	existing := inboxSelectedSenderFromCtx(ctx)
	if approved == "" && existing != nil {
		approved = existing.key
	}
	c, out, err := s.inbox.ConfirmReply(ctx, id, answer, ledger.NewReplyRequest(clientID, in.Changes, in.SelectedSender, approved))
	if c == nil {
		return out, err != nil, err
	}
	if subject, ask := c.Subject(); ask && err == nil {
		if judged == nil && judgeErr == nil {
			judged, judgeErr = s.gateReplyPolicySend(ctx, c.Policy(), subject, c.Text())
		}
		fresh, freshErr := s.inboxConfigFresh(ctx)
		out, err = c.Authorize(ctx, judged, judgeErr, ledger.NewReplyRules(fresh.ReplyPolicy, fresh.Visibility), freshErr)
	}
	var sender *inboxSelectedSender
	if to, chosen := c.Destination(); chosen && err == nil {
		var transport *record.ReplyTransport
		if sender, transport, err = s.prepareSelectedReply(ctx, c, to, in.SelectedSender); err != nil {
			return c.Listed(), true, err
		}
		out, err = c.SendAs(ctx, transport)
	}
	if chat, since, look := c.Chat(); look && err == nil {
		facts, peers := s.approvalDurable().QueryConfirmSendFacts(ctx, chat, since)
		out, err = c.SentSince(ctx, record.NewSendFacts(facts, peers, s.inbox.TargetKey))
	}
	if err != nil {
		if c.Refused() {
			out, err = s.settleSuggestionReply(ctx, c, err)
		}
		return out, true, err
	}
	fresh, err := s.inboxConfigFresh(ctx)
	if err != nil {
		err = &rpc.Error{Code: assistantwire.CodeInboxSendFailed, Message: "inbox configuration unavailable"}
	} else if err = c.StillAllowed(ledger.NewReplyRules(fresh.ReplyPolicy, fresh.Visibility)); err == nil {
		err = s.sendConfirmedReply(ctx, c, sender, existing, fresh.ReplyPolicy)
	}
	out, err = s.settleSuggestionReply(ctx, c, err)
	return out, true, err
}

// prepareSelectedReply renders the reply as the chosen sender puts it out. The transport is nil when that send was
// delivered before: only the item is still to be settled.
func (s *Service) prepareSelectedReply(ctx context.Context, c *ledger.Confirmation, to record.ReplyDestination, key proto.SenderKey) (*inboxSelectedSender, *record.ReplyTransport, error) {
	state, err := s.userDirectSendState(ctx, replySendID(c.ID(), c.Text(), c.ClientID(), nil, c.Mentions()...))
	switch {
	case err != nil:
		return nil, nil, record.ErrReplyUnrecorded()
	case state == db.SendStateDelivered:
		return &inboxSelectedSender{key: key}, nil, nil
	case state != "":
		return nil, nil, record.ErrReplyInDoubt()
	}
	msg, mentions, err := outboundtext.PrepareInboxOutboundPayload(c.Text(), c.Mentions())
	if err != nil {
		return nil, nil, record.ErrInvalidSender
	}
	chosen, err := s.resolveSelectedInboxSender(ctx, to, c.Text(), mentions, key)
	if err != nil {
		return nil, nil, err
	}
	send, err := outboundtext.InboxSendText(msg, chosen)
	if err != nil {
		return nil, nil, record.ErrInvalidSender
	}
	replyTo := to.ReplyTo()
	if chosen.Connector != to.Channel() {
		replyTo = ""
	}
	hash := outboundvoice.ComputeInboxTransportPayloadHash(chosen.Connector, chosen.OptionKey, to.Channel(), cmp.Or(chosen.DispatchTarget, to.Target()), chosen.ResolvedTarget, replyTo, to.InThread(), send, mentions, visiblewrite.RendererVersionV1)
	return &inboxSelectedSender{key: key, spec: to, resolved: &chosen}, record.NewReplyTransport(hash, send, send, mentions), nil
}

// sendConfirmedReply sends the stored attempt through the shared reply path, which leaves the item to the settlement.
func (s *Service) sendConfirmedReply(ctx context.Context, c *ledger.Confirmation, sender, existing *inboxSelectedSender, policy *assistantwire.InboxReplyPolicyConfig) error {
	a := c.Attempt()
	ctx = context.WithValue(ctx, suggestionReplyOnly{}, c)
	ctx = context.WithValue(ctx, suggestionReplyPolicyBeforeSend{}, cloneReplyPolicyForSend(policy))
	if sender != nil {
		surface := inboxSurfaceSuggestion
		if a.Conversation != nil {
			surface = inboxSurfaceHandoff
		} else if existing != nil && existing.surface != "" {
			surface = existing.surface
		}
		if sender.resolved != nil {
			ctx = withResolvedInboxSender(ctx, sender.key, surface, sender.spec, *sender.resolved)
		} else {
			ctx = withInboxSelectedSender(ctx, sender.key, surface)
		}
	}
	id := c.ID()
	if target := a.Proposal.MailTarget; target != nil {
		_, err := s.replyInboxCheckedDo(ctx, id, a.Text, a.ClientID, false, false, &target.UID, &target.Version, a.Proposal.Changes...)
		return err
	}
	if c.Fixed() { // a suggestion stored before mail ones named their message: never guess what its text answered
		return record.ErrMailReplyTargetChanged
	}
	_, err := s.replyInboxDoMentions(ctx, id, a.Text, a.ClientID, false, false, a.Mentions, a.Proposal.Changes...)
	return err
}

// settleSuggestionReply settles the attempt with what its send answered, and does what follows from a reply that went
// out.
func (s *Service) settleSuggestionReply(ctx context.Context, c *ledger.Confirmation, err error) (record.InboxItem, error) {
	outcome := inboxsend.FinishOutcome(err, inboxsend.NewOutcomeSentinels(
		record.ErrSuggestionStale, record.ErrReplyTargetChanged, record.ErrMailReplyTargetChanged, record.ErrReplyPolicyBlocked,
		record.ErrCannotReply, record.ErrInvalidSender, errInboxSenderChanged, outboundvoice.ErrApprovedTextMismatch),
		func(code string) (inboxsend.Failure, bool) { f, ok := inboxSendFailures[code]; return f, ok })
	retryAfter := 0
	// Retry-After is only decoded for a coded RPC failure, exactly as the table branch did.
	if outcome.Status() == inboxsend.AttemptFailed {
		var re *rpc.Error
		if errors.As(err, &re) {
			if _, coded := inboxSendFailures[re.Code]; coded {
				var data struct {
					RetryAfter int `json:"retry_after"`
				}
				if json.Unmarshal(re.Data, &data) == nil && data.RetryAfter > 0 {
					retryAfter = data.RetryAfter
				}
			}
		}
	}
	if outcome.Status() == inboxsend.AttemptUnknown {
		// An in-doubt/unclassified send is reported as the typed assistant_in_doubt error.
		err = record.ErrReplyInDoubt()
	}
	now, loc := time.Now().UTC(), s.location(ctx)
	settled := c.Settle(ctx, ledger.NewReplyOutcome(outcome.Status(), outcome.Code(), outcome.Retryable(), retryAfter), now, loc)
	if settled.Applied() && err == nil {
		a, id := c.Attempt(), c.ID()
		s.markCardsSent(ctx, id, now, a.Text, true)
		if note := settled.HandoffNote(); note != nil {
			s.tellHandoff(ctx, id, clip(oneLine(settled.Item().Title), 80), *a.Conversation, *note)
		}
		if settled.Tell() {
			s.tellSoon(ctx, c.Ref())
		}
		settleInboxSpawnedTodos(ctx, s, id, inboxcontext.TriggerReplied)
	}
	return settled.Item(), err
}
