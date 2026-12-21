package connector

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/visiblewrite"
)

// Auto-allow rules (#30587): from a connector write's approval card the owner can say "always allow" for one exact
// action, either in the assistant conversation that asked (scope AutoAllowConversation) or for the same target across
// conversations (scope AutoAllowToolTarget: one top-level argument, such as account_id, pinned to one exact value).
// They are UserRules like the per-chat ones (chatrule.go): kept by the manager, set on the Registry after the
// hand-written connector_gate rules (a hand-written deny or confirm still wins), clamped to a card by ConfirmAlways, a
// confirm-each conversation and the outbound privacy review as any allow is, and only ever allow.
//
// What no rule lifts (AutoAllowBlocked, autoAllowSensitiveArgs): an action whose name touches credentials or the
// owner's identity (connectorwire.SensitiveWriteName), money (pay, buy, subscribe, transfer…) or an irreversible verb
// (delete, cancel, revoke…); an argument named like a password, a token or a card number; and actions whose extension
// keeps its own leases via AutoAllowDelegateArg (handled by delegated options). A conversation rule only matches a call
// that carries that conversation in its verified call context, and any auto-allow rule only matches an owner assistant
// caller (OwnerCallerOf). Auto-allow rules are never exported to the node's Lark/command gates (LarkRules, GateRules).
//
// A write a rule let through says so (LetThrough.Rule.UserRuleID), so the ledger and the audit name the rule, never a
// tap on a card.

// Scopes of an auto-allow rule (UserRule.Scope). "" is a per-chat rule (chatrule.go).
const (
	AutoAllowConversation = "conversation"
	AutoAllowToolTarget   = "tool_target"
)

// Durations of an auto-allow rule (UserRule.Duration): how long the owner said it holds. The manager turns 24h and 7d
// into ExpiresAt; AutoAllowWhileConversation is a conversation rule with no clock; AutoAllowForever has none either and
// holds until revoked.
const (
	AutoAllowWhileConversation = "conversation"
	AutoAllowDay               = "24h"
	AutoAllowWeek              = "7d"
	AutoAllowForever           = "forever"
)

// AutoAllowDelegateArg is the argument an action takes when its extension keeps an "always allow" lease of its own and
// re-checks every later call itself (docs/protocol/connector-protocol.md "Always allow"): the hub never makes a rule
// for such an action. When the owner picks "always allow" on its card the manager runs the same arguments plus this
// one, and the extension's later calls come through guarded auto-confirm (connector_auto_confirm).
const AutoAllowDelegateArg = "always_allow"

// autoAllowTargetArgs are the argument names a tool_target rule may pin, in order of preference after a write
// policy's resource_arg: a target account or the like, never free text.
var autoAllowTargetArgs = []string{"account_id"}

var (
	autoAllowArgName = lazyre.New(`^[a-z][a-z0-9_]{0,63}$`)
	// autoAllowConversationID is an assistant conversation id a rule can pin: no pattern character, no space.
	autoAllowConversationID = lazyre.New(`^[A-Za-z0-9][A-Za-z0-9_.:-]{0,199}$`)
)

// autoAllowExtraWords are words that keep an action (or an argument's name) for the owner beyond the hub's verb classes:
// payments the classes do not name, and secrets SensitiveWriteName does not list.
var autoAllowExtraWords = map[string]bool{
	"payment": true, "payments": true, "checkout": true, "transfer": true, "refund": true, "withdraw": true, "donate": true,
	"tip": true, "billing": true, "invoice": true, "wallet": true, "card": true, "cvv": true, "cvc": true, "iban": true,
	"passwd": true, "passcode": true, "totp": true, "mfa": true, "2fa": true, "cookie": true, "cookies": true, "apikey": true,
	"privatekey": true, "seed": true, "mnemonic": true, "ssn": true,
}

// AutoAllowBlocked reports whether action of connector id is one no auto-allow rule may ever let through: actions
// whose name touches credentials, money or an irreversible change.
func AutoAllowBlocked(_, action string) bool {
	if connectorwire.SensitiveWriteName(action) {
		return true
	}
	return autoAllowKeptWords(action)
}

// autoAllowKeptWords reports whether a word of name is a money or irreversible verb, or one of autoAllowExtraWords.
func autoAllowKeptWords(name string) bool {
	for _, w := range nameWords(name) {
		switch proto.ConnectorVerbDecisionClass(w) {
		case proto.DecisionMoney, proto.DecisionIrreversible:
			return true
		}
		if autoAllowExtraWords[w] {
			return true
		}
	}
	return false
}

// autoAllowSensitiveArgs reports whether any argument (including nested objects/arrays) of args is named like a
// credential or a payment, or whether args is not a JSON object: such a call is shown on a card whatever an
// auto-allow rule says.
func autoAllowSensitiveArgs(args json.RawMessage) bool {
	var fields map[string]any
	if json.Unmarshal(args, &fields) != nil || fields == nil {
		return true // not an object: nothing an auto-allow rule was made for
	}
	return hasSensitiveArgKey(fields)
}

func hasSensitiveArgKey(v any) bool {
	switch node := v.(type) {
	case map[string]any:
		for k, child := range node {
			if autoAllowSensitiveArgName(k) || hasSensitiveArgKey(child) {
				return true
			}
		}
	case []any:
		for _, elem := range node {
			if hasSensitiveArgKey(elem) {
				return true
			}
		}
	}
	return false
}

// autoAllowSensitiveArgParts are pieces of an argument's name (lowercase, separators removed) that mark a credential or
// a payment. "key" alone is not one of them: a session_key or an idempotency_key names a thing, not a secret.
var autoAllowSensitiveArgParts = []string{
	"password", "passwd", "passcode", "secret", "token", "credential", "apikey", "privatekey", "accesskey", "otp", "totp",
	"cookie", "cardnumber", "cvv", "cvc", "iban", "pin", "mnemonic", "seedphrase", "payment", "amount", "price", "ssn",
}

// autoAllowSensitiveArgName reports whether an argument named k is a credential or a payment field.
func autoAllowSensitiveArgName(k string) bool {
	flat := strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return unicode.ToLower(r)
		}
		return -1
	}, k)
	for _, part := range autoAllowSensitiveArgParts {
		if part == "pin" || part == "otp" {
			if slices.Contains(nameWords(k), part) {
				return true
			}
			continue
		}
		if strings.Contains(flat, part) {
			return true
		}
	}
	return false
}

// AutoAllowSensitiveArgs is autoAllowSensitiveArgs for the manager, which decides whether a card offers auto-allow.
func AutoAllowSensitiveArgs(args json.RawMessage) bool { return autoAllowSensitiveArgs(args) }

// AutoAllowTarget is the argument a tool_target rule for this call would pin and its value: the write policy's
// resource_arg when m declares one for action, else the first of autoAllowTargetArgs the call gives as a short string.
// ok is false when the call names no such target.
func AutoAllowTarget(m Manifest, action string, args json.RawMessage) (field, value string, ok bool) {
	if HasRepeatedField(args) {
		return "", "", false
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(args, &fields) != nil || fields == nil {
		return "", "", false
	}
	names := autoAllowTargetArgs
	if p, declared := m.WritePolicyFor(action); declared && p.ResourceArg != "" {
		names = append([]string{p.ResourceArg}, names...)
	}
	for _, name := range names {
		if !autoAllowArgName.MatchString(name) || autoAllowSensitiveArgName(name) {
			continue
		}
		var v string
		if json.Unmarshal(fields[name], &v) != nil || !autoAllowValueOK(v) {
			continue
		}
		return name, v, true
	}
	return "", "", false
}

// autoAllowValueOK is a target value a rule can pin: short, no pattern character, no space or control character.
func autoAllowValueOK(v string) bool {
	if v == "" || len(v) > 200 || strings.ContainsAny(v, "*?[]\\") {
		return false
	}
	for _, r := range v {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return false
		}
	}
	return true
}

// AutoAllowRule is the rule an owner's "always allow" makes for action of connector id: scope AutoAllowConversation
// pins conversation, scope AutoAllowToolTarget pins the argument field to value. at is when it is made (the caller's
// clock): a 24h or 7d rule expires that long after it. Validate is checked before it is returned.
func AutoAllowRule(id, action, scope, conversation, field, value, duration string, at time.Time) (UserRule, error) {
	u := UserRule{Rule: Rule{Connector: id, Action: action, Decision: Allow}, Scope: scope, Duration: duration, At: at}
	switch duration {
	case AutoAllowDay:
		u.ExpiresAt = at.Add(24 * time.Hour)
	case AutoAllowWeek:
		u.ExpiresAt = at.Add(7 * 24 * time.Hour)
	}
	switch scope {
	case AutoAllowConversation:
		u.Conversation = conversation
	case AutoAllowToolTarget:
		u.Rule.Match = map[string]any{field: value}
	}
	if err := u.Validate(); err != nil {
		return UserRule{}, err
	}
	return u, nil
}

// validateAutoAllow holds an auto-allow rule (Scope set) to its shape.
func (u UserRule) validateAutoAllow() error {
	r := u.Rule
	if !validID.MatchString(r.Connector) {
		return fmt.Errorf("connector %q must be an exact connector id", r.Connector)
	}
	if strings.ContainsAny(r.Action, "*?[]\\ \t\n") || !strings.HasPrefix(r.Action, r.Connector+"_") || len(r.Action) == len(r.Connector)+1 {
		return fmt.Errorf("action %q must be one exact action of connector %s", r.Action, r.Connector)
	}
	if AutoAllowBlocked(r.Connector, r.Action) {
		return fmt.Errorf("%s is kept for the owner: no rule lets it through without a card", r.Action)
	}
	if u.MaxUses != 0 {
		return errors.New("an auto-allow rule has no turn limit")
	}
	switch u.Scope {
	case AutoAllowConversation:
		if !autoAllowConversationID.MatchString(u.Conversation) {
			return errors.New("a conversation rule names the conversation it holds in")
		}
		if len(r.Match) != 0 {
			return errors.New("a conversation rule matches no argument")
		}
		switch u.Duration {
		case AutoAllowWhileConversation, AutoAllowDay, AutoAllowWeek, AutoAllowForever:
		default:
			return fmt.Errorf("duration %q is not conversation, 24h, 7d or forever", u.Duration)
		}
	case AutoAllowToolTarget:
		if u.Conversation != "" {
			return errors.New("a tool_target rule holds in every conversation: it names none")
		}
		if len(r.Match) != 1 {
			return errors.New("a tool_target rule pins exactly one argument")
		}
		for k, v := range r.Match {
			s, ok := v.(string)
			if !autoAllowArgName.MatchString(k) || !ok || !autoAllowValueOK(s) || autoAllowSensitiveArgName(k) {
				return fmt.Errorf("a tool_target rule pins a target argument to one exact value, not %q", k)
			}
		}
		switch u.Duration {
		case AutoAllowDay, AutoAllowWeek, AutoAllowForever:
		default:
			return fmt.Errorf("duration %q is not 24h, 7d or forever", u.Duration)
		}
	default:
		return fmt.Errorf("scope %q is not conversation or tool_target", u.Scope)
	}
	if (u.Duration == AutoAllowDay || u.Duration == AutoAllowWeek) && u.ExpiresAt.IsZero() {
		return fmt.Errorf("a %s rule has an expiry", u.Duration)
	}
	if (u.Duration == AutoAllowForever || u.Duration == AutoAllowWhileConversation) && !u.ExpiresAt.IsZero() {
		return fmt.Errorf("a %s rule has no expiry", u.Duration)
	}
	return nil
}

// autoAllowID is the id of an auto-allow rule, the same for the same scope, action and conversation or target: a
// second "always allow" for it replaces the first.
func (u UserRule) autoAllowID() string {
	switch u.Scope {
	case AutoAllowConversation:
		return "auto:conversation:" + u.Conversation + ":" + u.Rule.Action
	case AutoAllowToolTarget:
		for k, v := range u.Rule.Match {
			s, _ := v.(string)
			return "auto:tool_target:" + u.Rule.Action + ":" + k + "=" + s
		}
	}
	return ""
}

// autoAllowChat is what an auto-allow rule holds for, as the list shows it: "conversation:<id>" or "<field>=<value>".
func (u UserRule) autoAllowChat() string {
	if u.Scope == AutoAllowConversation {
		return "conversation:" + u.Conversation
	}
	for k, v := range u.Rule.Match {
		s, _ := v.(string)
		return k + "=" + s
	}
	return ""
}

// AutoAllow reports whether u is an auto-allow rule (#30587) rather than a per-chat one.
func (u UserRule) AutoAllow() bool { return u.Scope != "" }

// UserRuleID is the id of the user's rule r is (UserRule.ID), "" for a hand-written one: what the ledger and the audit
// name as approval_rule_id for a write it let through.
func (r *Rule) UserRuleID() string {
	if r == nil || !r.fromUser {
		return ""
	}
	return r.ruleID
}

// gateCall is what the gate knows of who calls, for the rules that depend on it (auto-allow): the verified assistant
// conversation and whether the caller is the owner's assistant. The zero value matches no auto-allow rule.
type gateCall struct {
	conversation string
	owner        bool
}

// matchAutoAllow reports whether auto-allow rule r matches a call to action name of connector id with args' fields.
func matchAutoAllow(r Rule, call gateCall, id, name string, args json.RawMessage, fields map[string]any) bool {
	if !call.owner || r.Connector != id || r.Action != name || AutoAllowBlocked(id, name) || autoAllowSensitiveArgs(args) {
		return false
	}
	if r.conversation != "" && r.conversation != call.conversation {
		return false
	}
	for k, w := range r.Match {
		ws, _ := w.(string)
		if g, ok := fields[k].(string); !ok || g != ws {
			return false
		}
	}
	return true
}

// ActionTakesArg reports whether action name of a registered connector declares arg among its input schema's
// top-level properties (AutoAllowDelegateArg: the extension keeps its own always-allow lease).
func (r *Registry) ActionTakesArg(name, arg string) bool {
	c := r.Owner(name)
	if c == nil {
		return false
	}
	a, ok := As[Actions](c)
	if !ok {
		return false
	}
	for _, t := range a.Actions() {
		if t.Name != name {
			continue
		}
		var schema struct {
			Properties map[string]json.RawMessage `json:"properties"`
		}
		if json.Unmarshal(t.InputSchema, &schema) != nil {
			return false
		}
		_, has := schema.Properties[arg]
		return has
	}
	return false
}

// AutoAllowKeptName reports whether action's name touches credentials, money or an irreversible change: what no
// "always allow" covers, whether the hub keeps the rule or the extension keeps the lease.
func AutoAllowKeptName(action string) bool {
	return connectorwire.SensitiveWriteName(action) || autoAllowKeptWords(action)
}

// DelegatedAlwaysAllow is the always_allow argument (AutoAllowDelegateArg) an extension that keeps its own lease is
// given for the owner's pick (docs/protocol/connector-protocol.md "Always allow"): this conversation is
// {"scope":"session"}; a target for 24h or 7d is {"scope":"ttl","ttl":…,"account_wide":true}; a target until revoked
// is {"scope":"until_revoked","account_wide":true}. ok is false for a pick with no such shape.
func DelegatedAlwaysAllow(scope, duration string) (json.RawMessage, bool) {
	var v map[string]any
	switch {
	case scope == AutoAllowConversation && duration == AutoAllowWhileConversation:
		v = map[string]any{"scope": "session"}
	case scope == AutoAllowToolTarget && (duration == AutoAllowDay || duration == AutoAllowWeek):
		v = map[string]any{"scope": "ttl", "ttl": duration, "account_wide": true}
	case scope == AutoAllowToolTarget && duration == AutoAllowForever:
		v = map[string]any{"scope": "until_revoked", "account_wide": true}
	default:
		return nil, false
	}
	b, err := json.Marshal(v)
	return b, err == nil
}

// ApplyDelegatedAlwaysAllow runs an action the owner allowed on its card with "always allow" picked, for an extension
// that keeps the lease itself: the same arguments plus always_allow (which args must not give already) are described
// again, so the extension checks the grant and words it, then run as ApplyApproved runs a card's write. The ledger says
// the card let it through, with the new description.
func (r *Registry) ApplyDelegatedAlwaysAllow(ctx context.Context, connectorID, action string, args, alwaysAllow json.RawMessage) (proto.ToolResult, error) {
	return r.applyDelegatedAlwaysAllow(ctx, connectorID, action, args, "", false, alwaysAllow)
}

// ApplyDelegatedAlwaysAllowVerified enforces Hard Invariant I1 on the original approved args
// (fail-closed) before injecting always_allow, re-describing, and running ApplyApprovedVerified
// on the merged payload.
func (r *Registry) ApplyDelegatedAlwaysAllowVerified(ctx context.Context, connectorID, action string, args json.RawMessage, approvedPayloadHash string, alwaysAllow json.RawMessage) (proto.ToolResult, error) {
	return r.applyDelegatedAlwaysAllow(ctx, connectorID, action, args, approvedPayloadHash, true, alwaysAllow)
}

func (r *Registry) applyDelegatedAlwaysAllow(ctx context.Context, connectorID, action string, args json.RawMessage, approvedPayloadHash string, verifyHash bool, alwaysAllow json.RawMessage) (proto.ToolResult, error) {
	if r == nil {
		return proto.TextResult("connector registry is unavailable", true), ErrPrecheckFailed
	}
	frozenArgs := slices.Clone(args)
	if verifyHash {
		if err := visiblewrite.VerifyPayloadHash(approvedPayloadHash, PayloadHash(connectorID, action, frozenArgs)); err != nil {
			return proto.TextResult(action+" payload changed after approval: nothing was executed", true), fmt.Errorf("%w: %w", ErrPrecheckFailed, err)
		}
	}
	if field, repeated := repeatedField(frozenArgs); repeated {
		text := repeatedText(action, field)
		return proto.ErrorResult(proto.ToolErrorDeclined, text, 0), fmt.Errorf("%w: %s", ErrPrecheckFailed, text)
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(frozenArgs, &fields) != nil || fields == nil {
		return proto.TextResult("the arguments are not an object", true), fmt.Errorf("%w: arguments are not an object", ErrPrecheckFailed)
	}
	for k := range fields {
		if strings.EqualFold(k, AutoAllowDelegateArg) {
			return proto.TextResult(action+" already says always_allow", true), fmt.Errorf("%w: arguments already give always_allow", ErrPrecheckFailed)
		}
	}
	c := r.Owner(action)
	if c == nil || c.ID() != connectorID || !r.Enabled(c.ID()) || !permittedWriter(ctx, c, action) {
		return proto.ErrorResult(proto.ToolErrorUnavailable, action+" is not available", 0), fmt.Errorf("%w: connector %s is unavailable or disabled", ErrPrecheckFailed, connectorID)
	}
	if st := StatusOf(ctx, c); st.State != StateOK {
		why := st.Error
		if why == "" {
			why = st.State
		}
		kind := proto.ToolErrorUnavailable
		if st.State == StateRateLimited {
			kind = proto.ToolErrorRateLimited
		}
		return proto.ErrorResult(kind, fmt.Sprintf("%s is not available: %s", c.Name(), why), 0), fmt.Errorf("%w: %s is not available: %s", ErrPrecheckFailed, c.Name(), why)
	}
	a, ok := As[Actions](c)
	if !ok || !has(a.Actions(), action) {
		return proto.TextResult("unknown tool "+action, true), fmt.Errorf("%w: unknown tool %s", ErrPrecheckFailed, action)
	}
	if d, rule, _ := decide(r.gateRules(), c.Manifest(), c.ID(), action, frozenArgs, false, gateCall{}); d == Deny {
		text := "The hub's rules (connector_gate) do not allow " + action + "."
		if rule == nil {
			field, _ := repeatedField(frozenArgs)
			text = repeatedText(action, field)
		}
		return proto.ErrorResult(proto.ToolErrorDeclined, text, 0), fmt.Errorf("%w: %s", ErrPrecheckFailed, text)
	}
	fields[AutoAllowDelegateArg] = alwaysAllow
	merged, err := json.Marshal(fields)
	if err != nil {
		return proto.TextResult(err.Error(), true), fmt.Errorf("%w: %v", ErrPrecheckFailed, err)
	}
	_, summary, err := a.Describe(ctx, action, merged)
	if err != nil {
		return proto.TextResult(err.Error(), true), fmt.Errorf("%w: %v", ErrPrecheckFailed, err)
	}
	through := LetThrough{Kind: ThroughCard, Summary: card(summary)}
	if verifyHash {
		return r.ApplyApprovedVerified(ctx, connectorID, action, merged, PayloadHash(connectorID, action, merged), through)
	}
	return r.ApplyApproved(ctx, connectorID, action, merged, through)
}
