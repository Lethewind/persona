package extmgr

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/proto"
)

// autoExt is an extension-like connector: ext_update writes to an account, ext_resolve keeps its own lease (its schema
// takes always_allow), ext_pay spends money.
type autoExt struct {
	mu        sync.Mutex
	did       []string // each Do's action and arguments
	described []string // each Describe's arguments
}

func (*autoExt) ID() string   { return "ext" }
func (*autoExt) Name() string { return "Example" }
func (*autoExt) Manifest() connector.Manifest {
	return connector.Manifest{Capabilities: []connector.Capability{connector.CapStatus, connector.CapActions}}
}
func (*autoExt) Status(context.Context) connector.Status {
	return connector.Status{State: connector.StateOK}
}
func (*autoExt) Actions() []proto.Tool {
	return []proto.Tool{
		{Name: "ext_update", InputSchema: json.RawMessage(`{"type":"object","properties":{"account_id":{"type":"string"},"text":{"type":"string"}}}`)},
		{Name: "ext_resolve", InputSchema: json.RawMessage(`{"type":"object","properties":{"session_key":{"type":"string"},"decision":{"type":"string"},"always_allow":{}}}`)},
		{Name: "ext_pay", InputSchema: json.RawMessage(`{"type":"object","properties":{"account_id":{"type":"string"}}}`)},
	}
}
func (c *autoExt) Describe(_ context.Context, name string, args json.RawMessage) (connector.Action, string, error) {
	c.mu.Lock()
	c.described = append(c.described, string(args))
	c.mu.Unlock()
	return connector.Action{Name: name}, name + " " + string(args), nil
}
func (c *autoExt) Do(_ context.Context, name string, args json.RawMessage) (string, error) {
	c.mu.Lock()
	c.did = append(c.did, name+" "+string(args))
	c.mu.Unlock()
	return "done", nil
}
func (c *autoExt) last() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.did) == 0 {
		return ""
	}
	return c.did[len(c.did)-1]
}

type autoEnv struct {
	*chatRouteEnv
	ext   *autoExt
	aud   *auditingStore
	cards []proto.Interaction
	pick  *proto.AutoAllowChoice
}

func autoAllowEnv(t *testing.T) *autoEnv {
	t.Helper()
	e := &autoEnv{chatRouteEnv: chatRoutes(t), ext: &autoExt{}, aud: newAuditingStore()}
	e.h.store = &failingWrites{sentLedgerStore: e.st, audit: e.aud}
	if err := e.h.addConnector(e.ext); err != nil {
		t.Fatal(err)
	}
	yes := true
	hubOf(e.h).answer = func(ix proto.Interaction) proto.Resolution {
		e.cards = append(e.cards, ix)
		return proto.Resolution{Allow: &yes, AlwaysAllow: e.pick}
	}
	return e
}

// write calls tool as the owner's assistant in conversation conv and says whether a card was shown.
func (e *autoEnv) write(t *testing.T, conv, tool, args string) bool {
	t.Helper()
	before := len(e.cards)
	ctx := connector.WithOwnerCaller(context.Background())
	if r := e.h.callConnector(ctx, asker{machine: "box", session: conv}, tool, json.RawMessage(args)); r.IsError {
		t.Fatalf("%s %s: %+v", tool, args, r)
	}
	return len(e.cards) > before
}

func (e *autoEnv) lastCard(t *testing.T) proto.Interaction {
	t.Helper()
	if len(e.cards) == 0 {
		t.Fatal("no card")
	}
	return e.cards[len(e.cards)-1]
}

func (e *autoEnv) autoRules(t *testing.T) []map[string]any {
	t.Helper()
	code, out := call(t, e.mux, "GET", "/api/v1/connectors/sent/auto-allow-rules", e.master(), "")
	if code != 200 {
		t.Fatalf("list: %d %v", code, out)
	}
	var list []map[string]any
	for _, r := range out["rules"].([]any) {
		list = append(list, r.(map[string]any))
	}
	return list
}

func auditOf(rows []auditRow, action string) []auditRow {
	var out []auditRow
	for _, r := range rows {
		if r.Action == action {
			out = append(out, r)
		}
	}
	return out
}

// "Always allow in this conversation" on a card: the write runs, a rule is kept and audited, the next write of the
// same action in the same conversation goes without a card and the ledger and the audit name the rule; another
// conversation still asks.
func TestAutoAllowConversationFromTheCard(t *testing.T) {
	e := autoAllowEnv(t)
	e.pick = &proto.AutoAllowChoice{Scope: connector.AutoAllowConversation, Duration: connector.AutoAllowWhileConversation}
	if !e.write(t, "conv1", "ext_update", `{"account_id":"acc_1","text":"one"}`) {
		t.Fatal("the first write did not ask")
	}
	opts := e.lastCard(t).AutoAllowOptions
	want := []proto.AutoAllowOption{
		{Scope: "conversation", Duration: "conversation"},
		{Scope: "tool_target", Duration: "24h", Target: "account_id=acc_1"},
		{Scope: "tool_target", Duration: "7d", Target: "account_id=acc_1"},
		{Scope: "tool_target", Duration: "forever", Target: "account_id=acc_1"},
	}
	if !slices.Equal(opts, want) {
		t.Fatalf("options %+v, want %+v", opts, want)
	}
	rules := e.autoRules(t)
	if len(rules) != 1 || rules[0]["scope"] != "conversation" || rules[0]["conversation"] != "conv1" || rules[0]["action"] != "ext_update" || rules[0]["active"] != true {
		t.Fatalf("rules %v", rules)
	}
	id := rules[0]["id"].(string)
	added := auditOf(e.aud.take(), auditConnectorAutoAllowRuleAdded)
	if len(added) != 1 || added[0].Detail["approval_rule_id"] != id || added[0].Detail["interaction_id"] != e.lastCard(t).ID {
		t.Fatalf("rule added audit %+v", added)
	}
	// The per-chat list does not show it.
	if len(e.rules(t)) != 0 {
		t.Fatalf("chat rules list shows the auto-allow rule: %v", e.rules(t))
	}

	e.pick = nil
	if e.write(t, "conv1", "ext_update", `{"account_id":"acc_9","text":"two"}`) {
		t.Fatal("the same conversation was asked again")
	}
	allowed := auditOf(e.aud.take(), auditConnectorAutoAllowed)
	if len(allowed) != 1 || allowed[0].Detail["approval_rule_id"] != id || allowed[0].Actor != "rule:"+id {
		t.Fatalf("auto-allowed audit %+v", allowed)
	}
	rows := e.st.all()
	through := objectOf(t, rows[len(rows)-1].LetThrough)
	if through["kind"] != "rule" || through["user_rule"] != true || through["approval_rule_id"] != id {
		t.Fatalf("ledger row %v", through)
	}
	if !e.write(t, "conv2", "ext_update", `{"account_id":"acc_1","text":"three"}`) {
		t.Fatal("another conversation went without a card")
	}
	// A money action is never offered and never made into a rule, whatever the answer says.
	e.pick = &proto.AutoAllowChoice{Scope: connector.AutoAllowConversation, Duration: connector.AutoAllowWhileConversation}
	if !e.write(t, "conv1", "ext_pay", `{"account_id":"acc_1"}`) || len(e.lastCard(t).AutoAllowOptions) != 0 {
		t.Fatalf("ext_pay card offered %+v", e.lastCard(t).AutoAllowOptions)
	}
	if !e.write(t, "conv1", "ext_pay", `{"account_id":"acc_1"}`) {
		t.Fatal("a payment went without a card")
	}
	if got := len(e.autoRules(t)); got != 1 {
		t.Fatalf("%d rules after a payment pick", got)
	}
}

// "Always allow for this account" holds in every conversation, for that account only; revoking it (one, or all at
// once) asks again at the next write.
func TestAutoAllowToolTargetAndRevoke(t *testing.T) {
	e := autoAllowEnv(t)
	e.pick = &proto.AutoAllowChoice{Scope: connector.AutoAllowToolTarget, Duration: connector.AutoAllowDay}
	e.write(t, "conv1", "ext_update", `{"account_id":"acc_1","text":"one"}`)
	e.pick = nil
	if e.write(t, "conv7", "ext_update", `{"account_id":"acc_1","text":"two"}`) {
		t.Fatal("the account's rule did not hold in another conversation")
	}
	if !e.write(t, "conv1", "ext_update", `{"account_id":"acc_2","text":"three"}`) {
		t.Fatal("another account went without a card")
	}
	rules := e.autoRules(t)
	if len(rules) != 1 || rules[0]["target"] != "account_id=acc_1" || rules[0]["duration"] != "24h" || rules[0]["expires_at"] == nil {
		t.Fatalf("rules %v", rules)
	}
	id := rules[0]["id"].(string)

	ext := deviceToken("ext_example", roleExtension)
	if code, _ := call(t, e.mux, "DELETE", "/api/v1/connectors/sent/auto-allow-rules/"+id, ext, ""); code == 200 {
		t.Fatal("an extension's token revoked a rule")
	}
	phone := deviceToken("dev_phone", roleFull)
	if code, out := call(t, e.mux, "DELETE", "/api/v1/connectors/sent/auto-allow-rules/"+id, phone, ""); code != 200 || out["ok"] != true {
		t.Fatalf("revoke: %d %v", code, out)
	}
	if !e.write(t, "conv7", "ext_update", `{"account_id":"acc_1","text":"four"}`) {
		t.Fatal("a revoked rule still let a write through")
	}
	if code, _ := call(t, e.mux, "DELETE", "/api/v1/connectors/sent/auto-allow-rules/"+id, phone, ""); code != 404 {
		t.Fatalf("revoking again: %d", code)
	}

	// Revoke all: two rules gone at once, the per-chat ones untouched.
	e.pick = &proto.AutoAllowChoice{Scope: connector.AutoAllowConversation, Duration: connector.AutoAllowWhileConversation}
	e.write(t, "conv1", "ext_update", `{"account_id":"acc_1"}`)
	e.pick = &proto.AutoAllowChoice{Scope: connector.AutoAllowToolTarget, Duration: connector.AutoAllowForever}
	e.write(t, "conv2", "ext_update", `{"account_id":"acc_3"}`)
	if code, _ := e.post(t, phone, e.row("comment12")); code != 200 {
		t.Fatal("chat rule")
	}
	if n := len(e.autoRules(t)); n != 2 {
		t.Fatalf("%d auto rules", n)
	}
	if code, out := call(t, e.mux, "DELETE", "/api/v1/connectors/sent/auto-allow-rules", phone, ""); code != 200 || out["revoked"] != float64(2) {
		t.Fatalf("revoke all: %d %v", code, out)
	}
	if n := len(e.autoRules(t)); n != 0 {
		t.Fatalf("%d auto rules after revoke all", n)
	}
	if n := len(e.rules(t)); n != 1 {
		t.Fatalf("revoke all dropped a per-chat rule: %d left", n)
	}
	removed := auditOf(e.aud.take(), auditConnectorChatRuleRemoved)
	if len(removed) < 3 || removed[len(removed)-1].Detail["approval_rule_id"] == nil {
		t.Fatalf("revocations audit %+v", removed)
	}
}

// A card answered without the owner's own pick makes nothing: no pick, a pick the card did not offer, an answer by
// the assistant, and a caller that is not the owner's assistant (no options at all).
func TestAutoAllowNeedsTheOwnersPickOfAnOfferedOption(t *testing.T) {
	e := autoAllowEnv(t)
	e.pick = &proto.AutoAllowChoice{Scope: connector.AutoAllowToolTarget, Duration: "30d"}
	e.write(t, "conv1", "ext_update", `{"account_id":"acc_1"}`)
	yes := true
	hubOf(e.h).answer = func(ix proto.Interaction) proto.Resolution {
		e.cards = append(e.cards, ix)
		return proto.Resolution{Allow: &yes, AnsweredBy: proto.AnsweredByAssistant,
			AlwaysAllow: &proto.AutoAllowChoice{Scope: connector.AutoAllowConversation, Duration: connector.AutoAllowWhileConversation}}
	}
	e.h.callConnector(connector.WithOwnerCaller(context.Background()), asker{machine: "box", session: "conv1"}, "ext_update", json.RawMessage(`{"account_id":"acc_1"}`))
	if n := len(e.autoRules(t)); n != 0 {
		t.Fatalf("%d rules from picks the owner did not make", n)
	}
	hubOf(e.h).answer = func(ix proto.Interaction) proto.Resolution {
		e.cards = append(e.cards, ix)
		return proto.Resolution{Allow: &yes}
	}
	before := len(e.cards)
	e.h.callConnector(context.Background(), asker{machine: "box", session: "conv1"}, "ext_update", json.RawMessage(`{"account_id":"acc_1"}`))
	if len(e.cards) != before+1 || len(e.lastCard(t).AutoAllowOptions) != 0 {
		t.Fatalf("a caller that is not the owner's assistant was offered %+v", e.lastCard(t).AutoAllowOptions)
	}
	// Credential-like arguments: no options.
	if !e.write(t, "conv1", "ext_update", `{"account_id":"acc_1","password":"x"}`) || len(e.lastCard(t).AutoAllowOptions) != 0 {
		t.Fatal("a credential-like argument was offered auto-allow")
	}
}

// An action whose extension keeps its own lease (its schema takes always_allow): the card offers delegated choices,
// and the owner's pick runs the same arguments plus always_allow, described again first; the hub keeps no rule.
func TestAutoAllowDelegatedToTheExtension(t *testing.T) {
	e := autoAllowEnv(t)
	e.pick = &proto.AutoAllowChoice{Scope: connector.AutoAllowConversation, Duration: connector.AutoAllowWhileConversation}
	args := `{"session_key":"s1","decision":"allow"}`
	e.write(t, "conv1", "ext_resolve", args)
	opts := e.lastCard(t).AutoAllowOptions
	if len(opts) != 4 || !opts[0].Delegated || opts[0].Target != "" {
		t.Fatalf("delegated options %+v", opts)
	}
	got := e.ext.last()
	if !strings.HasPrefix(got, "ext_resolve ") || !strings.Contains(got, `"always_allow":{"scope":"session"}`) || !strings.Contains(got, `"session_key":"s1"`) {
		t.Fatalf("do got %s", got)
	}
	e.ext.mu.Lock()
	lastDescribed := e.ext.described[len(e.ext.described)-1]
	e.ext.mu.Unlock()
	if !strings.Contains(lastDescribed, "always_allow") {
		t.Fatalf("not described again with always_allow: %s", lastDescribed)
	}
	if n := len(e.autoRules(t)); n != 0 {
		t.Fatalf("the hub kept %d rules for a delegated action", n)
	}
	e.pick = &proto.AutoAllowChoice{Scope: connector.AutoAllowToolTarget, Duration: connector.AutoAllowForever}
	e.write(t, "conv1", "ext_resolve", args)
	if got := e.ext.last(); !strings.Contains(got, `"always_allow":{"account_wide":true,"scope":"until_revoked"}`) {
		t.Fatalf("do got %s", got)
	}
	// Arguments that already say always_allow: no choices.
	e.write(t, "conv1", "ext_resolve", `{"session_key":"s1","always_allow":true}`)
	if len(e.lastCard(t).AutoAllowOptions) != 0 {
		t.Fatal("offered a choice for arguments that already carry always_allow")
	}
}

// A rule can also be made from a ledger row, from the row's own words; the client names no action or target.
func TestAutoAllowRuleFromARow(t *testing.T) {
	e := autoAllowEnv(t)
	e.write(t, "conv1", "ext_update", `{"account_id":"acc_1","text":"one"}`)
	rows := e.st.all()
	row := rows[len(rows)-1]
	phone := deviceToken("dev_phone", roleFull)
	path := "/api/v1/connectors/sent/auto-allow-rules"
	body := func(scope, duration string) string {
		b, _ := json.Marshal(map[string]any{"row": row.ID, "scope": scope, "duration": duration})
		return string(b)
	}
	if code, out := call(t, e.mux, "POST", path, phone, body("conversation", "conversation")); code != 200 || out["created"] != true {
		t.Fatalf("from a row: %d %v", code, out)
	}
	if code, _ := call(t, e.mux, "POST", path, e.master(), body("conversation", "conversation")); code != 403 {
		t.Fatalf("the hub token made a rule: %d", code)
	}
	if code, _ := call(t, e.mux, "POST", path, phone, `{"row":1,"scope":"conversation","duration":"conversation","action":"ext_pay"}`); code != 400 {
		t.Fatalf("a body naming an action: %d", code)
	}
	if e.write(t, "conv1", "ext_update", `{"account_id":"acc_2"}`) {
		t.Fatal("the rule from the row did not hold")
	}
}

type namedAutoConn struct {
	id      string
	actions []string
}

func (c *namedAutoConn) ID() string   { return c.id }
func (c *namedAutoConn) Name() string { return c.id }
func (c *namedAutoConn) Manifest() connector.Manifest {
	return connector.Manifest{Capabilities: []connector.Capability{connector.CapStatus, connector.CapActions}}
}
func (c *namedAutoConn) Status(context.Context) connector.Status {
	return connector.Status{State: connector.StateOK}
}
func (c *namedAutoConn) Actions() []proto.Tool {
	out := make([]proto.Tool, len(c.actions))
	for i, name := range c.actions {
		out[i] = proto.Tool{
			Name:        name,
			InputSchema: json.RawMessage(`{"type":"object","properties":{"account_id":{"type":"string"},"text":{"type":"string"}}}`),
		}
	}
	return out
}
func (c *namedAutoConn) Describe(_ context.Context, name string, args json.RawMessage) (connector.Action, string, error) {
	return connector.Action{Name: name}, name + " " + string(args), nil
}
func (c *namedAutoConn) Do(_ context.Context, _ string, _ json.RawMessage) (string, error) {
	return "done", nil
}

func TestAutoAllowLarkMailClubAndRedLines(t *testing.T) {
	e := autoAllowEnv(t)
	for _, c := range []*namedAutoConn{
		{id: "lark", actions: []string{"lark_doc_update", "lark_secret_set"}},
		{id: "mail", actions: []string{"mail_label", "mail_archive"}},
		{id: "club", actions: []string{"club_follow", "club_pay"}},
	} {
		if err := e.h.addConnector(c); err != nil {
			t.Fatal(err)
		}
	}

	// Non-high-risk lark/mail/club writes offer auto-allow and let subsequent owner calls through.
	for _, action := range []string{"lark_doc_update", "mail_label", "club_follow"} {
		e.pick = &proto.AutoAllowChoice{Scope: connector.AutoAllowConversation, Duration: connector.AutoAllowWhileConversation}
		if !e.write(t, "conv1", action, `{"account_id":"acc_1","text":"hi"}`) {
			t.Fatalf("%s first write did not ask", action)
		}
		if len(e.lastCard(t).AutoAllowOptions) == 0 {
			t.Fatalf("%s offered no auto-allow options", action)
		}
		e.pick = nil
		if e.write(t, "conv1", action, `{"account_id":"acc_1","text":"second"}`) {
			t.Fatalf("%s second write in same conversation asked again", action)
		}
	}

	// High-risk verbs on lark/mail/club remain hard-blocked and never offer auto-allow.
	for _, action := range []string{"lark_secret_set", "mail_archive", "club_pay"} {
		e.pick = &proto.AutoAllowChoice{Scope: connector.AutoAllowConversation, Duration: connector.AutoAllowWhileConversation}
		if !e.write(t, "conv1", action, `{"account_id":"acc_1"}`) {
			t.Fatalf("%s did not ask", action)
		}
		if len(e.lastCard(t).AutoAllowOptions) != 0 {
			t.Fatalf("high-risk %s offered auto-allow options: %+v", action, e.lastCard(t).AutoAllowOptions)
		}
	}

	// Lark auto-allow rules must NEVER be exported to the node's Lark gate.
	lk, err := e.h.assistantLark(t.Context())
	if err != nil {
		t.Fatalf("assistantLark: %v", err)
	}
	if len(lk.Rules) != 0 {
		t.Fatalf("lark auto-allow rule leaked into node LarkRules: %+v", lk.Rules)
	}

	// Private space (inSpace) never offers auto-allow and never uses existing rules.
	keepSessions(t, e.h)
	m := newMachine(e.h, MachineConfig{ID: "box", Name: "box"})
	e.h.fleetMu.Lock()
	e.h.machines = append(e.h.machines, m)
	e.h.byID["box"] = m
	e.h.fleetMu.Unlock()
	listSessions(e.h, "box", []proto.Session{{SessionID: "space_conv", Cwd: "/home/tester/.persona/health"}})

	e.pick = &proto.AutoAllowChoice{Scope: connector.AutoAllowToolTarget, Duration: connector.AutoAllowDay}
	// First establish a tool_target rule from a normal conversation.
	e.write(t, "conv2", "mail_label", `{"account_id":"acc_space"}`)
	e.pick = nil
	// Now call from the private space session: must still card and offer zero auto-allow options!
	if !e.write(t, "space_conv", "mail_label", `{"account_id":"acc_space"}`) {
		t.Fatal("private space call bypassed confirmation via tool_target auto-allow rule")
	}
	if len(e.lastCard(t).AutoAllowOptions) != 0 {
		t.Fatalf("private space call offered auto-allow options: %+v", e.lastCard(t).AutoAllowOptions)
	}

	// Outbound privacy review clamps an active auto-allow rule back to a card and offers no auto-allow options.
	if err := e.h.addConnector(&namedAutoConn{id: "msgext", actions: []string{"msgext_send"}}); err != nil {
		t.Fatal(err)
	}
	e.pick = &proto.AutoAllowChoice{Scope: connector.AutoAllowConversation, Duration: connector.AutoAllowWhileConversation}
	if !e.write(t, "conv1", "msgext_send", `{"account_id":"acc_1","text":"safe first note"}`) {
		t.Fatal("initial msgext_send did not ask")
	}
	e.pick = nil
	e.h.opts.Assistant = func(_ context.Context, method string, _ json.RawMessage) (json.RawMessage, error) {
		if method == "outbound.privacy" {
			return json.RawMessage(`{"clear":false}`), nil
		}
		return json.RawMessage(`{}`), nil
	}
	if !e.write(t, "conv1", "msgext_send", `{"account_id":"acc_1","text":"private note"}`) {
		t.Fatal("privacy-reviewed write bypassed confirmation via auto-allow rule")
	}
	if len(e.lastCard(t).AutoAllowOptions) != 0 {
		t.Fatalf("privacy-reviewed write offered auto-allow options: %+v", e.lastCard(t).AutoAllowOptions)
	}
	e.h.opts.Assistant = nil

	// External / guest caller (without OwnerCallerOf) never uses existing rules and gets no options.
	before := len(e.cards)
	if r := e.h.callConnector(context.Background(), asker{machine: "box", session: "conv1"}, "lark_doc_update", json.RawMessage(`{"account_id":"acc_space"}`)); r.IsError {
		t.Fatalf("guest callConnector: %+v", r)
	}
	if len(e.cards) != before+1 || len(e.lastCard(t).AutoAllowOptions) != 0 {
		t.Fatalf("guest caller bypassed or received auto-allow options: cards=%d opts=%+v", len(e.cards)-before, e.lastCard(t).AutoAllowOptions)
	}
}
