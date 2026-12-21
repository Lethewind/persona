// Package cardreceipt renders the one truthful receipt a dispatched Agent receives when a plan or permission card is
// denied or otherwise settled: the message names the party that actually settled it — the owner, the conversation that
// dispatched the Agent, a higher level on the custody chain, or the capability policy that decided before a card
// existed — in the hub language. The node hook uses the rendered message verbatim; it must never describe a policy
// denial or a supervisor answer as an owner rejection on the phone.
//
// The actor and kind values are plain wire strings (the same vocabulary as proto.Resolution.AnsweredBy and the card
// kinds), shared by the Claude hook paths and any other runtime that surfaces a card resolution as a tool error.
//
//persona:layer library
package cardreceipt

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/callerror"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/screen"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Actors that settle a card outcome. They are plain strings so the package adds no named primitive type; callers
// pass them as the actor argument.
const (
	// ActorOwner is the human owner, answering from an app, a channel or the local terminal dialog.
	ActorOwner = "owner"
	// ActorDispatcher is the conversation that dispatched the Agent (its direct custody parent / supervisor).
	ActorDispatcher = "dispatcher"
	// ActorChain is a supervising conversation above the dispatcher on the custody chain (a space lead or main).
	ActorChain = "chain"
	// ActorPolicy is the capability rule that settled the card before it was created (for example a readonly
	// level denying ExitPlanMode or a write).
	ActorPolicy = "policy"
	// ActorDefault is a deadline default or timeout assumption, not a live answer.
	ActorDefault = "default"
	// ActorAssistant is an assistant conversation whose exact custody position is not proven.
	ActorAssistant = "assistant"
)

// Card kinds whose outcomes are rendered, matching proto.Interaction kinds.
const (
	// KindPlan is an ExitPlanMode plan card.
	KindPlan = "plan"
	// KindPermission is a tool permission card.
	KindPermission = "permission"
	// KindQuestion is an AskUserQuestion card.
	KindQuestion = "question"
)

// Deny renders the complete tool-error message for a denied plan or permission outcome. kind and actor are the
// Kind* and Actor* constants. feedback is the answerer's note or the policy's instruction; when it is empty the
// feedback label is omitted. The returned text is plain text for the runtime's hook decision message.
func Deny(lang i18n.Lang, kind, actor, feedback string) string {
	prefix := Prefix(lang, kind, actor)
	feedback = strings.TrimSpace(feedback)
	if feedback == "" {
		return prefix
	}
	var b strings.Builder
	b.WriteString(prefix)
	b.WriteString(i18n.T(lang, "agent-receipts.feedback_label"))
	b.WriteString(feedback)
	return b.String()
}

// Attribution renders the non-owner attribution for an approval allow, plan approval or answered question. The
// runtime already shows the tool result or the selected answers; this sentence adds only who decided and that it
// was not the user. Owner, policy and default outcomes return "" because their native wording already says what
// happened or the existing denial prefix covers them.
func Attribution(lang i18n.Lang, kind, actor string) string {
	msg := decisionText(lang, kind, actor)
	if kind == KindPlan && msg != "" {
		return msg + "\n" + i18n.T(lang, "agent-receipts.plan_permission_scope")
	}
	return msg
}

// decisionText also identifies the original single-sentence plan receipts written before the scope reminder.
func decisionText(lang i18n.Lang, kind, actor string) string {
	switch actor {
	case ActorDispatcher, ActorChain, ActorAssistant:
	default:
		return ""
	}
	var label string
	switch actor {
	case ActorChain:
		label = i18n.T(lang, "agent-receipts.actor_chain")
	case ActorAssistant:
		label = i18n.T(lang, "agent-receipts.actor_assistant")
	default:
		label = i18n.T(lang, "agent-receipts.actor_dispatcher")
	}
	switch kind {
	case KindPlan:
		return i18n.T(lang, "agent-receipts.plan_approve_attribution", i18n.Args{"actor": label})
	case KindQuestion:
		return i18n.T(lang, "agent-receipts.question_answer_attribution", i18n.Args{"actor": label})
	default:
		return i18n.T(lang, "agent-receipts.perm_allow_attribution", i18n.Args{"actor": label})
	}
}

// AttributionSource is the trusted provenance of a supervisor decision receipt steered into the source session. It is
// a notice, not an owner-subscribed card answer: OwnerSubscribed must stay false or the next permission in the same
// background turn would be classified as owner-owned.
func AttributionSource() *proto.MessageSource {
	return &proto.MessageSource{Kind: proto.SourceNotice, Title: "Persona"}
}

// StampAttribution records the same attribution on the resolution that goes to the node. It never overwrites a
// precise message a caller already supplied, and a failed answer call must not invoke it.
func StampAttribution(lang i18n.Lang, kind, actor string, r *proto.Resolution) {
	if r == nil || r.ReceiptMessage != "" {
		return
	}
	r.ReceiptMessage = Attribution(lang, kind, actor)
}

// Prefix renders only the actor-attributed prefix for a denied outcome, without the feedback note. Each branch
// calls i18n.T with a full literal catalog key so the i18n call-site and key-usage checks see every shipped string.
func Prefix(lang i18n.Lang, kind, actor string) string {
	if kind == KindPlan {
		switch actor {
		case ActorOwner:
			return i18n.T(lang, "agent-receipts.plan_prefix_owner")
		case ActorDispatcher:
			return i18n.T(lang, "agent-receipts.plan_prefix_dispatcher")
		case ActorChain:
			return i18n.T(lang, "agent-receipts.plan_prefix_chain")
		case ActorPolicy:
			return i18n.T(lang, "agent-receipts.plan_prefix_policy")
		default:
			return i18n.T(lang, "agent-receipts.plan_prefix_default")
		}
	}
	switch actor {
	case ActorOwner:
		return i18n.T(lang, "agent-receipts.perm_prefix_owner")
	case ActorDispatcher:
		return i18n.T(lang, "agent-receipts.perm_prefix_dispatcher")
	case ActorChain:
		return i18n.T(lang, "agent-receipts.perm_prefix_chain")
	case ActorPolicy:
		return i18n.T(lang, "agent-receipts.perm_prefix_policy")
	default:
		return i18n.T(lang, "agent-receipts.perm_prefix_default")
	}
}

// ActorFromAnsweredBy maps proto.Resolution.AnsweredBy plus the hub's custody comparison to a receipt actor string.
// assistantIsDispatcher says the assistant that answered is the Agent's direct dispatching conversation;
// assistantIsChain says it is a higher custody level. Terminal decisions are the owner's own local action; an empty
// AnsweredBy is an owner answer from an app or channel.
func ActorFromAnsweredBy(answeredBy string, assistantIsDispatcher, assistantIsChain bool) string {
	switch answeredBy {
	case proto.AnsweredByAssistant:
		switch {
		case assistantIsDispatcher:
			return ActorDispatcher
		case assistantIsChain:
			return ActorChain
		default:
			// An assistant answer whose custody position could not be proven is attributed to the dispatching
			// supervision side rather than to the owner's phone.
			return ActorDispatcher
		}
	case proto.AnsweredByTerminal:
		return ActorOwner
	case proto.AnsweredByDefault, proto.AnsweredByTimeout:
		return ActorDefault
	default:
		return ActorOwner
	}
}

// ActorFromChain classifies the conversation self that settled a card from the custody chain levels, nearest the
// child first. kinds and sessions are the parallel Kind/Session slices of custodyadapt.Levels; the kinds use the
// chain vocabulary "agent", "session", "lead", "main". The nearest conversation level matching self is the
// dispatcher; a later matching conversation rung is an upper chain level; an agent-parent match is the dispatcher.
// It returns ActorDispatcher when the chain cannot place self (an assistant answer is never the owner's phone).
func ActorFromChain(self string, kinds, sessions []string) string {
	if self == "" {
		return ActorOwner
	}
	convLevelSeen := false
	for i, kind := range kinds {
		var session string
		if i < len(sessions) {
			session = sessions[i]
		}
		switch kind {
		case "session", "lead", "main":
			if session == self {
				if !convLevelSeen {
					return ActorDispatcher
				}
				return ActorChain
			}
			convLevelSeen = true
		case "agent":
			if session == self {
				return ActorDispatcher
			}
		}
	}
	return ActorDispatcher
}

// ActorForCard is the root card-route composition over a projected custody chain: an empty self is the owner; a
// failed chain lookup (chainOK false) attributes an assistant answer to the dispatching side; otherwise the chain
// classification applies. kinds and sessions are custodyadapt's parallel projection (nil when the lookup failed).
func ActorForCard(self string, chainOK bool, kinds, sessions []string) string {
	if self == "" {
		return ActorOwner
	}
	if !chainOK {
		return ActorDispatcher
	}
	return ActorFromChain(self, kinds, sessions)
}

// DenyResolution renders the unified receipt for a plan/permission denial carried by r for card kind. It returns ""
// when r already carries a hub-rendered ReceiptMessage (the precise policy/supervisor paths stamped it), when the
// resolution is not a denial of kind, or when there is nothing to render. It is the pure boundary helper the
// interaction.create RPC uses so the root package needs no receipt-composition method.
func DenyResolution(lang i18n.Lang, kind string, r *proto.Resolution) string {
	if r == nil || r.ReceiptMessage != "" {
		return ""
	}
	var actor, note string
	denied := false
	switch kind {
	case KindPlan:
		if r.Approve != nil && !*r.Approve {
			actor, note, denied = ActorFromAnsweredBy(r.AnsweredBy, false, false), r.Feedback, true
		}
	case KindPermission:
		if r.Allow != nil && !*r.Allow {
			actor, note, denied = ActorFromAnsweredBy(r.AnsweredBy, false, false), r.Message, true
		}
	}
	if !denied {
		return ""
	}
	return Deny(lang, kind, actor, note)
}

// ReadonlyPolicyText is the child-facing instruction for a capability denial. The plan-exit and write cases differ:
// a plan denial must not tell the Agent to keep planning when it was refused for a write. Both are localized with the
// receipt prefix and label, so no English-only prompt is appended after a localized "Feedback:" label.
func ReadonlyPolicyText(lang i18n.Lang, reason string) string {
	if reason == "readonly_plan_exit" {
		return i18n.T(lang, "agent-receipts.readonly_plan_exit_feedback")
	}
	return i18n.T(lang, "agent-receipts.readonly_write_feedback")
}

// PolicyDenyResolution builds the pre-card capability-policy denial for kind (KindPlan or KindPermission): the card
// is refused before it is created, carries the policy instruction as the feedback/message, and stamps the
// policy-attributed receipt the node hook renders verbatim. Keeping the proto.Resolution construction here keeps
// the root card route to a single call per verdict.
func PolicyDenyResolution(lang i18n.Lang, kind, policyText string) proto.Resolution {
	receipt := Deny(lang, kind, ActorPolicy, policyText)
	deny := false
	if kind == KindPlan {
		return proto.Resolution{Approve: &deny, Feedback: policyText, ReceiptMessage: receipt}
	}
	return proto.Resolution{Allow: &deny, Message: policyText, ReceiptMessage: receipt}
}

// StampDenyResolution stamps r.ReceiptMessage with the rendered denial receipt for kind when the interaction call
// succeeded (err is nil); a failed call leaves r untouched. It is the boundary helper the node interaction route
// calls so the root keeps one statement per interaction.
func StampDenyResolution(lang i18n.Lang, kind string, r *proto.Resolution, err error) {
	if err != nil {
		return
	}
	if msg := DenyResolution(lang, kind, r); msg != "" {
		r.ReceiptMessage = msg
	}
}

const receiptPrefix = "card-receipt-"

// AttributionText persists the receipt identity through transcript reloads. A notice alone
// is insufficient: unrelated notices can start independent turns.
func AttributionText(id, msg string) string {
	return prompts.RelayMessageText(msg, AttributionSource(), receiptPrefix+id)
}

// IsAttribution requires both manager provenance and the dedicated delivery identity.
func IsAttribution(item proto.Item) bool {
	if item.Role != "user" || item.Kind != proto.KindText {
		return false
	}
	src := prompts.ItemSource(item)
	if src == nil || *src != *AttributionSource() {
		return false
	}
	if id := prompts.RelayMessageID(item.Text); id != "" {
		return strings.HasPrefix(id, receiptPrefix) && len(id) > len(receiptPrefix)
	}
	// Older managers wrote the notice envelope without a delivery ID. Recover
	// only exact, attributed receipts, never a bare sentence or a generic notice.
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		for _, actor := range []string{ActorDispatcher, ActorChain, ActorAssistant} {
			for _, kind := range []string{KindPermission, KindQuestion, KindPlan} {
				if item.Text == prompts.MessageSourceText(decisionText(lang, kind, actor), src) {
					return true
				}
			}
		}
	}
	return false
}

func Delivery(sent bool) string {
	if sent {
		return "the attribution was sent to the Agent runtime, with no model-read acknowledgement"
	}
	return "delivery of the attribution to the Agent session was not confirmed"
}

func ApprovalResult(plan, allow, sent bool, todo string) string {
	return ApprovalResultForMode(plan, allow, sent, proto.ModeDefault, todo)
}

// ApprovalResultForMode describes an assistant approval result, omitting the write-permission caveat when the approved
// plan keeps or restores bypassPermissions.
func ApprovalResultForMode(plan, allow, sent bool, planMode, todo string) string {
	verb := "Allowed"
	switch {
	case plan && allow:
		verb = "Approved the plan"
	case plan:
		verb = "Rejected the plan"
	case !allow:
		verb = "Denied"
	}
	actor := "an assistant decision"
	if todo != "" {
		actor = fmt.Sprintf("your supervising decision (task %s)", todo)
	}
	result := fmt.Sprintf("%s for the agent as %s, not the user's own; %s.", verb, actor, Delivery(sent))
	if plan && allow && proto.PlanAfterMode(planMode) != proto.ModeBypass {
		result += " Writes may still require separate permission."
	}
	return result
}

// Approval keeps native answer fields separate from the localized attribution.
func Approval(lang i18n.Lang, plan bool, actor string, allow bool, reason, sanitized string) proto.Resolution {
	return ApprovalForMode(lang, plan, actor, allow, proto.ModeDefault, reason, sanitized)
}

// ApprovalForMode builds a supervisor Resolution for a permission or plan card, using planMode when approving a plan
// (defaulting to "default" when no valid non-plan mode is known).
func ApprovalForMode(lang i18n.Lang, plan bool, actor string, allow bool, planMode, reason, sanitized string) proto.Resolution {
	r := proto.Resolution{AnsweredBy: proto.AnsweredByAssistant, Reason: sanitized}
	kind := KindPermission
	if plan {
		kind = KindPlan
		r.Approve = &allow
		if allow {
			mode := proto.PlanAfterMode(planMode)
			if mode == "" {
				mode = proto.ModeDefault
			}
			r.Mode = mode
		} else {
			r.Feedback = reason
		}
	} else {
		r.Allow = &allow
		if !allow {
			r.Message = reason
		}
	}
	if allow {
		StampAttribution(lang, kind, actor, &r)
	} else {
		r.ReceiptMessage = Deny(lang, kind, actor, reason)
	}
	return r
}

// ForCard labels the decision without copying tool arguments, answers or plan contents.
func ForCard(ix proto.Interaction, msg string) string {
	label := strings.Join(append([]string{ix.Kind}, strings.Fields(ix.ToolName)...), " ")
	return fmt.Sprintf("[%s #%s] %s", label, ix.ID, msg)
}

// Confirm accepts explicit delivery even when a later stage failed. Only retry a
// known refusal after release. Unknown delivery must never duplicate a notice.
func Confirm(err error, retry func() error) bool {
	for _, delay := range []time.Duration{100 * time.Millisecond, 300 * time.Millisecond, time.Second, 2 * time.Second, 4 * time.Second} {
		var re *rpc.Error
		if !errors.As(err, &re) || re.Code != screen.DialogOpen || callerror.Delivered(re) != "none" {
			break
		}
		time.Sleep(delay)
		err = retry()
	}
	return err == nil || callerror.Delivered(err) == "yes"
}

// Deliver uses the node's existing send deduplication and transcript echo. A
// waiting hook takes at most one bounded attempt. Probes and safe retries run
// after release so they cannot wait on the very dialog the answer must close.
func Deliver(ctx context.Context, ix proto.Interaction, msg string, resolve func(func()) error,
	call func(context.Context, string, string, any, any) error, outcome func(error) string) (bool, error) {
	ctx = context.WithoutCancel(ctx)
	id := fmt.Sprintf("%s%x", receiptPrefix, sha256.Sum256([]byte(ix.SessionID+"\x00"+ix.ID+"\x00"+ix.CreatedAt.UTC().Format(time.RFC3339Nano))))
	var sendErr error
	attempted, queued := false, false
	send := func() {
		attempted = true
		sendCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		var reply struct {
			Queued    bool   `json:"queued"`
			Held      bool   `json:"waits_on_computer"`
			Delivered string `json:"delivered"`
		}
		params := map[string]any{"session_id": ix.SessionID, "client_msg_id": id, "text": AttributionText(ix.ID, msg), "steer": true, "message_source": AttributionSource()}
		sendErr = call(sendCtx, ix.MachineID, assistantwire.DeviceSessionSend, params, &reply)
		queued = reply.Queued || reply.Held || reply.Delivered == "later"
	}
	if resolve != nil {
		if err := resolve(send); err != nil {
			return false, err
		}
	}
	if !attempted {
		send()
	}
	confirmed := Confirm(sendErr, func() error { send(); return sendErr })
	if !queued && (confirmed || outcome(sendErr) == "yes") {
		return true, nil
	}
	if !queued && outcome(sendErr) != "unknown" {
		return false, nil
	}
	probe, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	params := proto.SessionEchoParams{SessionID: wireids.SessionID(ix.SessionID), ClientMsgID: wireids.ClientMsgID(id)}
	for _, delay := range []time.Duration{0, 200 * time.Millisecond, 600 * time.Millisecond, time.Second} {
		select {
		case <-probe.Done():
			return false, nil
		case <-time.After(delay):
		}
		var receipt proto.SessionEchoStatus
		if err := call(probe, ix.MachineID, proto.MethodSessionEchoStatus, params, &receipt); err != nil {
			continue
		}
		if receipt.State == proto.EchoSeen {
			return true, nil
		}
	}
	return false, nil
}
