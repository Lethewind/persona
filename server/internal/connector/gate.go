package connector

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"path"
	"reflect"
	"strings"
	"unicode"

	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// Decisions of the write gate.
const (
	Allow   = "allow"   // run it
	Confirm = "confirm" // the user allows it on the phone first (the default)
	Deny    = "deny"    // refuse, and tell the model why
)

// Rule is one rule of the write gate (hub.json connector_gate): an action of a connector — both path.Match
// patterns, "*" for any — whose arguments' top-level fields equal Match when it is set (a string value is a pattern
// too) gets Decision. The first matching rule decides; when none matches, the user confirms.
type Rule struct {
	Connector string         `json:"connector"`
	Action    string         `json:"action"`
	Match     map[string]any `json:"match,omitempty"`
	Decision  string         `json:"decision"`

	// fromUser marks a rule the user made from the ledger (SetUserRules), so a write it let through is told apart from one a
	// hand-written rule did (LetThrough.UserRule). Not in the JSON: no file can say it.
	fromUser bool
	ruleID   string
	use      *userRuleUse
	// scope and conversation are an auto-allow rule's (autoallow.go): such a rule matches only an owner caller, and a
	// conversation one only in its conversation (matchAutoAllow).
	scope        string
	conversation string
}

// Lark is the connector id whose rules are the assistant's Feishu writes (an extension's gated command, lark-cli). Those run on
// the assistant's machine, where node/larkgate.go reads the command: they are not the Registry's actions, so a rule
// of connector "lark" goes there instead (LarkRules) and its action is "<METHOD> <path>" in lark_gate's terms —
// "POST /conversations/*/messages", "CLI /im/+messages-send", "*" for any call.
const Lark = "lark"

// ValidateRules reports a rule the gate could not use, so a typo in hub.json stops the start instead of quietly
// asking (or worse, quietly allowing) something else.
func ValidateRules(rules []Rule) error {
	for i, r := range rules {
		switch r.Decision {
		case Allow, Confirm, Deny:
		default:
			return fmt.Errorf("connector_gate[%d]: decision %q is not allow, confirm or deny", i, r.Decision)
		}
		for _, p := range []string{r.Connector, r.Action} {
			if _, err := path.Match(p, ""); err != nil || p == "" {
				return fmt.Errorf("connector_gate[%d]: bad pattern %q", i, p)
			}
		}
		if r.Connector == Lark {
			if _, ok := larkRule(r); !ok {
				return fmt.Errorf("connector_gate[%d]: a lark action is \"<METHOD> <path>\" or \"*\", not %q", i, r.Action)
			}
		}
	}
	return nil
}

// LarkRules are the rules the assistant's Feishu gate gets (proto.AssistantLark.Rules): connector_gate's rules of
// connector "lark" first, then hub.json's older lark_gate ones, which keep working as they are; the node puts its
// built-in rules after them.
func LarkRules(rules []Rule, larkGate []proto.LarkRule) []proto.LarkRule {
	var out []proto.LarkRule
	now := userRuleNow()
	for _, r := range rules {
		if r.Connector != Lark || r.scope != "" {
			continue
		}
		if r.Decision == Allow && !r.use.available(now) {
			continue
		}
		if lr, ok := larkRule(r); ok {
			out = append(out, lr)
		}
	}
	return append(out, larkGate...)
}

// GateRules are connector_gate's rules of connector id written as HTTP calls ("<METHOD> <path>" or "*"), for a
// plugin's command gate whose calls go to that connector's service (docs/extensions/extensions.md "Assistant"): the user's say first.
func GateRules(rules []Rule, id string) []proto.LarkRule {
	var out []proto.LarkRule
	now := userRuleNow()
	for _, r := range rules {
		if r.Connector != id || r.scope != "" {
			continue
		}
		if r.Decision == Allow && !r.use.available(now) {
			continue
		}
		if lr, ok := larkRule(r); ok {
			out = append(out, lr)
		}
	}
	return out
}

// larkRule is r in lark_gate's terms: the action's method and path, Match as the body's fields.
func larkRule(r Rule) (proto.LarkRule, bool) {
	lr := proto.LarkRule{Method: "*", Path: "**", Body: r.Match, Action: r.Decision}
	if r.Action == "*" {
		return lr, true
	}
	method, p, ok := strings.Cut(strings.TrimSpace(r.Action), " ")
	p = strings.TrimSpace(p)
	if !ok || method == "" || !strings.HasPrefix(p, "/") {
		return lr, false
	}
	lr.Method, lr.Path = strings.ToUpper(method), p
	return lr, true
}

// Decide is what the gate says about the action name of connector id (whose manifest is m) with args: the first
// matching rule's decision, Confirm when none matches. An action the manifest lists in ConfirmAlways is never
// Allow: a rule that allows it (a "*" one, say) still has the user confirm on the phone. A call whose args give a field
// more than once is Deny whatever the rules say (repeatedField): no rule is read for it. A Deny or a Confirm with a
// Match reads a name whatever its capitals, so a field spelled in other capitals cannot slip past it (matchFieldsAny);
// an Allow reads the exact names.
func Decide(rules []Rule, m Manifest, id, name string, args json.RawMessage) string {
	d, _, _ := decide(rules, m, id, name, args, false, gateCall{})
	return d
}

// decide is Decide and the rule that said so: nil when no rule did (Confirm because none matched, or because
// ConfirmAlways turned an Allow into one; Deny because args give a field more than once). When consume is true, a
// matching Allow rule with a turn limit atomically consumes one turn; if it is already exhausted or expired, decide
// continues to the remaining rules.
func decide(rules []Rule, m Manifest, id, name string, args json.RawMessage, consume bool, call gateCall) (string, *Rule, int) {
	if _, repeated := repeatedField(args); repeated {
		return Deny, nil, 0
	}
	var fields map[string]any
	_ = json.Unmarshal(args, &fields)
	now := userRuleNow()
	for _, r := range rules {
		if r.scope != "" {
			if !matchAutoAllow(r, call, id, name, args, fields) {
				continue
			}
		} else if !matchRule(r, id, name, fields) {
			continue
		}
		if r.Decision == Allow && !r.use.available(now) {
			continue
		}
		explicitActionAllow := r.scope == "" && r.Action != "" && !strings.ContainsAny(r.Action, "*?")
		if r.Decision == Allow && m.AlwaysConfirms(name) && !explicitActionAllow {
			return Confirm, nil, 0
		}
		var used int
		if r.Decision == Allow && consume && r.use != nil {
			var ok bool
			used, ok = r.use.tryConsume(now)
			if !ok {
				continue
			}
		}
		return r.Decision, &r, used
	}
	return Confirm, nil, 0
}

// matchRule reports whether rule r matches a call to action name on connector id with top-level argument fields.
func matchRule(r Rule, id, name string, fields map[string]any) bool {
	if r.Decision == Allow && r.Connector == clubConnector {
		if kind, val, ok := clubRuleOf(r); ok {
			if id != clubConnector {
				return false
			}
			return matchClubRule(kind, val, name, fields)
		}
	}
	if !matches(r.Connector, id) || !matches(r.Action, name) {
		return false
	}
	if r.Decision != Allow {
		if matchFieldsAny(r.Match, fields) {
			return true
		}
		if id == clubConnector && (isClubSessionAction(name) || name == clubAgentStart) {
			if withAcc := clubFieldsWithSessionAccount(fields); withAcc != nil {
				return matchFieldsAny(r.Match, withAcc)
			}
		}
		return false
	}
	return matchFields(r.Match, fields)
}

func lookupFieldAny(fields map[string]any, target string) (val any, exact, found bool) {
	if v, ok := fields[target]; ok {
		return v, true, true
	}
	want := strings.Map(foldRune, target)
	for k, v := range fields {
		if strings.Map(foldRune, k) == want {
			return v, false, true
		}
	}
	return nil, false, false
}

func matchClubRule(kind, val, name string, fields map[string]any) bool {
	switch kind {
	case "session":
		if !isClubSessionAction(name) {
			return false
		}
		got, ok := fields["session_key"].(string)
		if !ok || !clubSessionKeyOK(got) || got != val {
			return false
		}
		if rawAcc, exact, hasAcc := lookupFieldAny(fields, "account_id"); hasAcc {
			acc, ok := rawAcc.(string)
			if !exact || !ok || !clubAccountIDOK(acc) {
				return false
			}
			_, skAcc, _, ok := parseClubSessionKey(got)
			if !ok || acc != skAcc {
				return false
			}
		}
		return true
	case "account":
		switch {
		case name == clubAgentStart:
			gotAcc, ok := fields["account_id"].(string)
			if !ok || !clubAccountIDOK(gotAcc) || gotAcc != val {
				return false
			}
			if rawSK, exact, hasSK := lookupFieldAny(fields, "session_key"); hasSK {
				sk, ok := rawSK.(string)
				if !exact || !ok {
					return false
				}
				_, skAcc, _, ok := parseClubSessionKey(sk)
				if !ok || skAcc != val {
					return false
				}
			}
			return true
		case isClubSessionAction(name):
			gotSK, ok := fields["session_key"].(string)
			if !ok {
				return false
			}
			_, skAcc, _, ok := parseClubSessionKey(gotSK)
			if !ok || skAcc != val {
				return false
			}
			if rawAcc, exact, hasAcc := lookupFieldAny(fields, "account_id"); hasAcc {
				gotAcc, ok := rawAcc.(string)
				if !exact || !ok || gotAcc != val {
					return false
				}
			}
			return true
		default:
			return false
		}
	}
	return false
}

func clubFieldsWithSessionAccount(fields map[string]any) map[string]any {
	accFold := strings.Map(foldRune, "account_id")
	skFold := strings.Map(foldRune, "session_key")
	var sk string
	for k, v := range fields {
		if strings.Map(foldRune, k) == skFold {
			s, ok := v.(string)
			if !ok {
				return nil
			}
			sk = s
		}
	}
	_, acc, _, ok := parseClubSessionKey(sk)
	if !ok {
		return nil
	}
	out := make(map[string]any, len(fields)+1)
	for k, v := range fields {
		if strings.Map(foldRune, k) == accFold {
			continue
		}
		out[k] = v
	}
	out["account_id"] = acc
	return out
}

// HasRepeatedField reports whether args contain any duplicate top-level JSON field (including case-folded duplicates).
func HasRepeatedField(args json.RawMessage) bool {
	_, repeated := repeatedField(args)
	return repeated
}

// repeatedField is the first top-level field args give more than once, as it was first written, and whether there is one.
// Two names are the same field when they are written alike or when encoding/json would take them for one (they
// differ only in capitals, by its case folding). A connector that decodes its arguments into a struct reads such a
// call by rules a map of the same text does not follow: it takes the last value in the plain case, but ignores a null
// and decodes an object or an array onto what the earlier one left. A rule reads the exact names and cannot know which
// value the write will use, and an extension written in another language may read the names some other way. So such a
// call is not run and no rule sees it; the model is told to give each field once (repeatedText). Only the top level is
// read, which is all a rule's Match reads.
func repeatedField(args json.RawMessage) (string, bool) {
	dec := json.NewDecoder(bytes.NewReader(args))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return "", false
	}
	first := map[string]string{} // a name as folded -> as first written
	for dec.More() {
		t, err := dec.Token()
		key, isName := t.(string)
		if err != nil || !isName {
			return "", false
		}
		folded := strings.Map(foldRune, key)
		if was, again := first[folded]; again {
			return was, true
		}
		first[folded] = key
		var value json.RawMessage
		if dec.Decode(&value) != nil {
			return "", false
		}
	}
	return "", false
}

// repeatedText is what the model is told when repeatedField refuses its call: which field, and what to do.
func repeatedText(name, field string) string {
	if r := []rune(field); len(r) > 60 {
		field = string(r[:60]) + "…"
	}
	return fmt.Sprintf("The hub's gate does not run %s: the field %q is written more than once in its arguments (names that differ only in capitals count as the same field). Write each field once, spelled as the tool defines it.", name, field)
}

// foldRune is the smallest rune of r's case-folding orbit, so that names equal under strings.EqualFold map to the same
// string.
func foldRune(r rune) rune {
	m := r
	for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
		m = min(m, f)
	}
	return m
}

type confirmEachKey struct{}

// ConfirmEach is ctx for a call whose writes the user confirms every time, whatever a rule allows (a health
// conversation's, docs/assistant/health.md "Outbound"). Deny stays Deny.
func ConfirmEach(ctx context.Context) context.Context {
	return context.WithValue(ctx, confirmEachKey{}, true)
}

type outboundPrivacyKey struct{}

// WithOutboundPrivacy lets the host require a fresh card on otherwise authorized writes.
func WithOutboundPrivacy(ctx context.Context, needsOwner func(context.Context) bool) context.Context {
	return context.WithValue(ctx, outboundPrivacyKey{}, needsOwner)
}

func outboundPrivacy(ctx context.Context) func(context.Context) bool {
	if ctx == nil {
		return nil
	}
	fn, _ := ctx.Value(outboundPrivacyKey{}).(func(context.Context) bool)
	return fn
}

func confirmsEach(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	v, _ := ctx.Value(confirmEachKey{}).(bool)
	return v
}

// ConfirmsEach reports whether ctx marks a call whose writes must be confirmed every time, whatever a rule allows.
func ConfirmsEach(ctx context.Context) bool { return confirmsEach(ctx) }

// cardMost is the most of Describe's words the card shows (a program's could be any length): more than a Telegram
// message or a long comment, and the card says when it was cut.
const cardMost = 16000

// card is Describe's words as the card shows them: at most cardMost runes, saying how much was left out.
func card(summary string) string {
	r := []rune(summary)
	if len(r) <= cardMost {
		return summary
	}
	return string(r[:cardMost]) + fmt.Sprintf("\n\n（后面还有 %d 字，卡片只显示前 %d 字）", len(r)-cardMost, cardMost)
}

// gatePlan is the result of evaluating the write gate before asking the owner on the phone:
//   - result != nil: the call was refused (or a batch wait ended without letting it through)
//   - needsCard: the caller must obtain owner confirmation using summary and input, then apply through/batch
//   - otherwise: the gate let the call through directly (Allow rule, ledger, live batch, or guarded auto-confirm)
type gatePlan struct {
	result      *proto.ToolResult
	through     LetThrough
	autoConfirm *AutoConfirmApproval
	needsCard   bool
	summary     string
	// format is how the card draws summary: connectorwire.FormatMarkdown, or "" for literal text.
	format string
	batch  *batchOwner
}

// prepareGate evaluates the write gate up to (but not including) displaying the phone approval card.
// If needsCard is true and batch != nil, the caller owns settling or detaching *batch via pol.batches.
func prepareGate(ctx context.Context, rules []Rule, autoConfirm []AutoConfirmPolicy, pol gatePolicy, c Connector, a Actions, name string, args json.RawMessage, onUsed func(ctx context.Context, id string, used int)) gatePlan {
	each := confirmsEach(ctx)
	privacy := outboundPrivacy(ctx)
	cc, _ := CallContextOf(ctx)
	call := gateCall{conversation: cc.ConversationID, owner: OwnerCallerOf(ctx)}
	d, rule, used := decide(rules, c.Manifest(), c.ID(), name, args, !each && privacy == nil, call)
	if d == Allow && each {
		d = Confirm
	}
	if d == Allow && privacy != nil {
		if privacy(ctx) {
			d = Confirm
		} else {
			privacy = nil
			if rule != nil && rule.use != nil {
				d, rule, used = decide(rules, c.Manifest(), c.ID(), name, args, true, call)
			}
		}
	}
	if d == Allow && rule != nil && rule.use != nil && used > 0 && onUsed != nil && rule.use.id != "" {
		onUsed(ctx, rule.use.id, used)
	}
	switch d {
	case Deny:
		text := "The hub's rules (connector_gate) do not allow " + name + "."
		if rule == nil { // no rule said it: the arguments give a field more than once
			field, _ := repeatedField(args)
			text = repeatedText(name, field)
		}
		res := proto.ErrorResult(proto.ToolErrorDeclined, text, 0)
		return gatePlan{result: &res}
	case Allow:
		if rule != nil && rule.scope != "" && pol.autoAllowed != nil {
			pol.autoAllowed(ctx, rule.ruleID, c.ID(), name)
		}
		return gatePlan{through: LetThrough{Kind: ThroughRule, Rule: rule, UserRule: rule != nil && rule.fromUser}}
	case Confirm:
		var batch *batchOwner // the batch whose first card this is (write_policy_gate.go)
		// A declared write policy may let it through without a card (the hub's ledger guard) or join a batch the user
		// already allowed, only when nothing else asks for a card (policyFor).
		// The ledger's content stays in the hub, so the outbound privacy review is not asked for it; a batch's may
		// leave, so a review that asks keeps each write on its own card.
		w, hasPolicy := policyWrite{}, false
		if _, declared := c.Manifest().WritePolicyFor(name); declared && rule == nil && !confirmsEach(ctx) && OwnerCallerOf(ctx) {
			w, hasPolicy = policyFor(ctx, d, rule, c.Manifest(), name, args)
		}
		if hasPolicy {
			if t, ok := ledgerThrough(ctx, pol.ledger, c, name, w); ok {
				return gatePlan{through: t}
			}
		}
		notice := ""
		if hasPolicy && w.batchable() && pol.batches != nil && (privacy == nil || !privacy(ctx)) {
			key := batchKey{conversation: w.conversation, connector: c.ID(), action: name, resource: w.resource}
			for batch == nil {
				t, wait, ok := pol.batches.take(key, batchNow())
				switch {
				case ok:
					return gatePlan{through: t}
				case wait != nil:
					batchWaiting()
					select {
					case <-wait.done:
						if wait.grant.refused { // the batch's card was not allowed: this write goes with it
							res := proto.ErrorResult(proto.ToolErrorDeclined, "The user did not allow the batch "+name+" belongs to.", 0)
							return gatePlan{result: &res}
						}
						if wait.grant.detached {
							res := proto.ErrorResult(proto.ToolErrorUnanswered, prompts.RenderOutboundUnanswered(prompts.OutboundUnanswered{
								Outcome: proto.OutcomeUnanswered, Nothing: name + " did not run"}), 0)
							return gatePlan{result: &res}
						}
					case <-ctx.Done():
						res := proto.ErrorResult(proto.ToolErrorUnanswered, prompts.RenderOutboundUnanswered(prompts.OutboundUnanswered{
							Outcome: proto.OutcomeUnanswered, Nothing: name + " did not run"}), 0)
						return gatePlan{result: &res}
					}
				default:
					if g := pol.batches.open(key); g != nil {
						batch = &batchOwner{key: key, grant: g}
					}
				}
			}
			notice = batchNotice(ctx, name, w.resource)
		}
		plan := prepareCardFor(ctx, rule, autoConfirm, c, a, name, args, privacy, notice)
		if plan.needsCard {
			plan.batch = batch
			return plan
		}
		if batch != nil {
			// Describe failed or guarded auto-confirm let the call through without a card: release the pending batch
			// without marking it user-declined so waiting sibling calls can re-evaluate their own requests.
			pol.batches.release(batch.key, batch.grant)
		}
		return plan
	}
	return gatePlan{}
}

// gatePolicy is what the gate needs for write policies (write_policy_gate.go): the hub's ledger guard and the
// batches the user allowed.
type gatePolicy struct {
	ledger  LedgerGuard
	batches *batchGrants
	// autoAllowed is told of a write an auto-allow rule let through (Registry.SetAutoAllowed); nil tells nobody.
	autoAllowed func(ctx context.Context, ruleID, connector, action string)
}

// prepareCardFor evaluates guarded auto-confirm and otherwise describes the action for an approval card.
func prepareCardFor(ctx context.Context, rule *Rule, autoConfirm []AutoConfirmPolicy, c Connector, a Actions, name string, args json.RawMessage,
	privacy func(context.Context) bool, notice string) gatePlan {
	var (
		act     Action
		summary string
		err     error
	)
	// Guarded conditional auto-confirm requires ALL of:
	//  1. no explicit Confirm rule in connector_gate (rule == nil)
	//  2. not a ConfirmEach conversation (health / space / restricted)
	//  3. verified owner assistant caller (OwnerCallerOf)
	//  4. connector supporting ApprovalActions and carrying a hub-verified ExtensionIdentity
	//  5. an enabled hub-side AutoConfirmPolicy matching that extension, connector and exact action
	//  6. a valid, unexpired, TTL-bounded AutoConfirmGrant returned from negotiated actions.describe
	// If any condition is unmet, fall back to the ordinary phone confirmation card.
	if rule == nil && !confirmsEach(ctx) && OwnerCallerOf(ctx) {
		if aa, ok := a.(ApprovalActions); ok {
			if ic, ok := c.(IdentifiedConnector); ok {
				if ident, ok := ic.ExtensionIdentity(); ok {
					if match, ok := matchAutoConfirmPolicy(autoConfirm, ident, c.ID(), name); ok {
						var grant *AutoConfirmGrant
						act, summary, grant, err = aa.DescribeWithApproval(ctx, name, args, match.protocol)
						if err != nil {
							res := proto.TextResult(err.Error(), true)
							return gatePlan{result: &res}
						}
						summary = card(summary)
						if validateAutoConfirmGrant(grant, autoConfirmNow(), match.maxTTL) && (privacy == nil || !privacy(ctx)) {
							return gatePlan{
								through: LetThrough{
									Kind:    ThroughAutoConfirm,
									Summary: summary,
									AutoConfirm: &AutoConfirmAudit{
										Policy:          match.name,
										Extension:       ident.Extension,
										Version:         ident.Version,
										Source:          ident.Source,
										Protocol:        match.protocol,
										OwnerAuthorized: true,
									},
								},
								autoConfirm: &AutoConfirmApproval{
									Mode:      ApprovalModeAutoConfirm,
									Token:     grant.Token,
									ExpiresAt: grant.ExpiresAt,
								},
							}
						}
						// Missing, malformed, expired or over-TTL grant: fall back to the phone card using the
						// same Describe result without calling Describe a second time.
						goto confirmCard
					}
				}
			}
		}
	}
	act, summary, err = a.Describe(ctx, name, args)
	if err != nil {
		res := proto.TextResult(err.Error(), true)
		return gatePlan{result: &res}
	}
	summary = card(summary)
confirmCard:
	through := LetThrough{Kind: ThroughCard, Summary: summary}
	if act.Visible != "" {
		summary += "\n\n谁会看到：" + act.Visible
	}
	if notice != "" {
		summary += "\n\n" + notice
	}
	return gatePlan{through: through, needsCard: true, summary: summary, format: cardFormat(act.Format)}
}

// cardFormat is a connector's Action.Format as the card takes it: Markdown when it says so, literal text otherwise
// (an extension's unknown value included), as proto.Interaction.Format promises clients.
func cardFormat(format string) string {
	if format == connectorwire.FormatMarkdown {
		return connectorwire.FormatMarkdown
	}
	return ""
}

func matches(pattern, s string) bool {
	ok, err := path.Match(pattern, s)
	return err == nil && ok
}

func matchFields(want, got map[string]any) bool {
	for k, w := range want {
		g, ok := got[k]
		if !ok {
			return false
		}
		if ws, isStr := w.(string); isStr {
			if gs, ok := g.(string); !ok || !matches(ws, gs) {
				return false
			}
		} else if !reflect.DeepEqual(w, g) {
			return false
		}
	}
	return true
}

// matchFieldsAny is matchFields that reads names without regard to capitals: a field of want is met when a key that is
// the same name as it, under encoding/json's case folding, has a value that meets it. A Deny or a Confirm uses it, so
// that a call cannot get past one by spelling a field in other capitals (a rule's own key may be spelled so, too). If
// several keys were the same name it would be enough that one of them met the field. Each field is judged by
// matchFields itself, so a pattern and a value compare as they always do.
func matchFieldsAny(want, got map[string]any) bool {
	for k, w := range want {
		name, met := strings.Map(foldRune, k), false
		for gk, g := range got {
			if strings.Map(foldRune, gk) == name && matchFields(map[string]any{k: w}, map[string]any{k: g}) {
				met = true
				break
			}
		}
		if !met {
			return false
		}
	}
	return true
}

type askOutcomeKey struct{}

// withAskOutcome is ctx for an Ask the gate calls, with where the Ask tells how its card ended (TellAskOutcome).
func withAskOutcome(ctx context.Context) (context.Context, *string) {
	told := new(string)
	return context.WithValue(ctx, askOutcomeKey{}, told), told
}

// TellAskOutcome is how an Ask that showed a card says how the card ended (proto.Resolution.Outcome), with the ctx the
// gate called it with: a refusal whose card the user did not decline themselves (it expired, was withdrawn or cleared,
// someone else answered it) is then no decline (proto.ToolErrorUnanswered). An Ask that tells nothing refuses as the
// user declining, as before.
func TellAskOutcome(ctx context.Context, outcome string) {
	if told, ok := ctx.Value(askOutcomeKey{}).(*string); ok {
		*told = outcome
	}
}
