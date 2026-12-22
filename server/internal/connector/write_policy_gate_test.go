package connector

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// policyFake is a neutral extension connector whose manifest declares write policies.
type policyFake struct {
	id       string
	actions  []string
	confirm  []string
	policies []WritePolicy
	ident    ExtensionIdentity
	noIdent  bool
	format   string // the Format its Describe gives

	mu   sync.Mutex
	done []string
}

func (f *policyFake) ID() string   { return f.id }
func (f *policyFake) Name() string { return "Example" }
func (f *policyFake) Manifest() Manifest {
	return Manifest{Capabilities: []Capability{CapStatus, CapActions}, ConfirmAlways: f.confirm, WritePolicies: f.policies, Proxy: true}
}
func (f *policyFake) Status(context.Context) Status { return Status{State: StateOK} }
func (f *policyFake) ExtensionIdentity() (ExtensionIdentity, bool) {
	return f.ident, !f.noIdent
}
func (f *policyFake) Actions() []proto.Tool {
	out := make([]proto.Tool, len(f.actions))
	for i, n := range f.actions {
		out[i] = proto.Tool{Name: n}
	}
	return out
}
func (f *policyFake) Describe(_ context.Context, name string, _ json.RawMessage) (Action, string, error) {
	return Action{Name: name, Format: f.format}, "Write " + name, nil
}
func (f *policyFake) Do(_ context.Context, name string, args json.RawMessage) (string, error) {
	f.mu.Lock()
	f.done = append(f.done, name+" "+string(args))
	f.mu.Unlock()
	return "ok", nil
}
func (f *policyFake) runs() int { f.mu.Lock(); defer f.mu.Unlock(); return len(f.done) }

const (
	exUpsert   = "example_rule_upsert"
	exWithdraw = "example_rule_withdraw"
	exNote     = "example_note_add"
)

func newPolicyFake() *policyFake {
	return &policyFake{
		id:      "example",
		actions: []string{exUpsert, exWithdraw, exNote, "example_message_send", "example_token_set"},
		policies: []WritePolicy{
			{Action: exUpsert, Reversible: true, ResourceArg: "book", Ledger: connectorwire.LedgerRulebook},
			{Action: exWithdraw, Reversible: true, ResourceArg: "book", Ledger: connectorwire.LedgerRulebook},
			{Action: exNote, Reversible: true, ResourceArg: "list"},
			// Declared although the manifest check refuses such entries: the gate must refuse them on its own too.
			{Action: "example_message_send", Reversible: true, ResourceArg: "chat"},
			{Action: "example_token_set", Reversible: true, ResourceArg: "slot"},
		},
		ident: ExtensionIdentity{Extension: "example-ext", Version: "1.0.0", Source: "installed"},
	}
}

func ownerIn(conversation string) context.Context {
	return WithCallContext(WithOwnerCaller(context.Background()), CallContext{ConversationID: conversation})
}

// countingAsk counts the cards shown and answers allow.
type countingAsk struct {
	n         atomic.Int32
	allow     bool
	summaries []string
	mu        sync.Mutex
}

func (a *countingAsk) ask(ctx context.Context, summary string, _ json.RawMessage) bool {
	a.n.Add(1)
	a.mu.Lock()
	a.summaries = append(a.summaries, summary)
	a.mu.Unlock()
	TellAskCard(ctx, fmt.Sprintf("ix_%d", a.n.Load()))
	return a.allow
}

func registryWith(t *testing.T, c Connector, rules []Rule) (*Registry, *[]Sent) {
	t.Helper()
	r := NewRegistry(rules)
	if err := r.Add(c); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	sent := &[]Sent{}
	r.SetSent(func(_ context.Context, s Sent) { mu.Lock(); *sent = append(*sent, s); mu.Unlock() })
	return r, sent
}

// guardFor authorizes conversation on the rulebooks listed, and records what it was asked.
type guardAsk struct {
	action  string
	through LetThrough
}

func guardFor(conversation string, books ...string) (LedgerGuard, *[]guardAsk) {
	var mu sync.Mutex
	asked := &[]guardAsk{}
	return func(_ context.Context, action string, c LetThrough) bool {
		mu.Lock()
		*asked = append(*asked, guardAsk{action, c})
		mu.Unlock()
		if c.Conversation != conversation || c.Ledger != connectorwire.LedgerRulebook {
			return false
		}
		for _, b := range books {
			if b == c.Resource {
				return true
			}
		}
		return false
	}, asked
}

func TestAnAuthorizedRulebookWriterWritesWithoutACard(t *testing.T) {
	c := newPolicyFake()
	r, sent := registryWith(t, c, nil)
	guard, asked := guardFor("main-1", "shared")
	r.SetLedgerGuard(guard)
	a := &countingAsk{allow: true}
	for i := range 63 {
		res := r.Call(ownerIn("main-1"), exUpsert, json.RawMessage(fmt.Sprintf(`{"book":"shared","key":"k%d"}`, i)), a.ask)
		if res.IsError {
			t.Fatalf("write %d: %+v", i, res)
		}
	}
	if res := r.Call(ownerIn("main-1"), exWithdraw, json.RawMessage(`{"book":"shared","id":"e1"}`), a.ask); res.IsError {
		t.Fatalf("withdraw: %+v", res)
	}
	if got := a.n.Load(); got != 0 {
		t.Fatalf("cards = %d, want 0 for an authorized writer", got)
	}
	if c.runs() != 64 || len(*sent) != 64 {
		t.Fatalf("runs = %d, sent = %d, want 64", c.runs(), len(*sent))
	}
	s := (*sent)[0]
	if s.Through.Kind != ThroughLedger || s.Through.Resource != "shared" ||
		s.Through.Conversation != "main-1" || s.Through.Extension != "example-ext" || s.Through.Ledger != connectorwire.LedgerRulebook {
		t.Fatalf("audit = %+v", s.Through)
	}
	if (*asked)[0].action != exUpsert || (*asked)[0].through.Kind != ThroughLedger {
		t.Fatalf("guard asked %+v", (*asked)[0])
	}
}

func TestARulebookWriteOutsideTheWriterRolesStillAsks(t *testing.T) {
	cases := map[string]struct {
		ctx  context.Context
		args string
		mod  func(*policyFake)
	}{
		"another conversation":                    {ctx: ownerIn("side-2"), args: `{"book":"shared"}`},
		"a rulebook it cannot write":              {ctx: ownerIn("main-1"), args: `{"book":"other"}`},
		"no resource":                             {ctx: ownerIn("main-1"), args: `{"key":"k"}`},
		"a resource that is no text":              {ctx: ownerIn("main-1"), args: `{"book":7}`},
		"not the owner":                           {ctx: WithCallContext(context.Background(), CallContext{ConversationID: "main-1"}), args: `{"book":"shared"}`},
		"no conversation":                         {ctx: WithOwnerCaller(context.Background()), args: `{"book":"shared"}`},
		"a conversation that confirms each write": {ctx: ConfirmEach(ownerIn("main-1")), args: `{"book":"shared"}`},
		"an unidentified connector":               {ctx: ownerIn("main-1"), args: `{"book":"shared"}`, mod: func(f *policyFake) { f.noIdent = true }},
		"a remote extension": {ctx: ownerIn("main-1"), args: `{"book":"shared"}`,
			mod: func(f *policyFake) { f.ident.Remote = true }},
		"confirm_always":  {ctx: ownerIn("main-1"), args: `{"book":"shared"}`, mod: func(f *policyFake) { f.confirm = []string{"example_rule_*"} }},
		"no write policy": {ctx: ownerIn("main-1"), args: `{"book":"shared"}`, mod: func(f *policyFake) { f.policies = nil }},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			c := newPolicyFake()
			if tc.mod != nil {
				tc.mod(c)
			}
			r, sent := registryWith(t, c, nil)
			guard, _ := guardFor("main-1", "shared")
			r.SetLedgerGuard(guard)
			a := &countingAsk{allow: false}
			res := r.Call(tc.ctx, exUpsert, json.RawMessage(tc.args), a.ask)
			if !res.IsError || a.n.Load() != 1 || c.runs() != 0 || len(*sent) != 0 {
				t.Fatalf("res = %+v, cards = %d, runs = %d: a write outside the writers must be asked and, declined, not run", res, a.n.Load(), c.runs())
			}
		})
	}
}

func TestAnExplicitRuleWinsOverAWritePolicy(t *testing.T) {
	for _, d := range []string{Confirm, Deny} {
		t.Run(d, func(t *testing.T) {
			c := newPolicyFake()
			r, _ := registryWith(t, c, []Rule{{Connector: "example", Action: exUpsert, Decision: d}})
			guard, asked := guardFor("main-1", "shared")
			r.SetLedgerGuard(guard)
			a := &countingAsk{allow: false}
			res := r.Call(ownerIn("main-1"), exUpsert, json.RawMessage(`{"book":"shared"}`), a.ask)
			if !res.IsError || c.runs() != 0 || len(*asked) != 0 {
				t.Fatalf("an explicit %s rule must decide alone: res=%+v runs=%d guard asked=%d", d, res, c.runs(), len(*asked))
			}
			if d == Confirm && a.n.Load() != 1 || d == Deny && a.n.Load() != 0 {
				t.Fatalf("cards = %d", a.n.Load())
			}
		})
	}
}

func TestTheLedgerGuardFailsClosedWithoutOne(t *testing.T) {
	c := newPolicyFake()
	r, _ := registryWith(t, c, nil)
	a := &countingAsk{allow: true}
	// No ledger guard: the rulebook write falls back to a batch card, as any reversible write.
	for range 3 {
		if res := r.Call(ownerIn("main-1"), exUpsert, json.RawMessage(`{"book":"shared"}`), a.ask); res.IsError {
			t.Fatal(res)
		}
	}
	if a.n.Load() != 1 {
		t.Fatalf("cards = %d, want one batch card", a.n.Load())
	}
}

func pinBatchClock(t *testing.T, at time.Time) *time.Time {
	t.Helper()
	now := at
	old := batchNow
	batchNow = func() time.Time { return now }
	t.Cleanup(func() { batchNow = old })
	return &now
}

// countWaiters counts the calls that wait on a batch's open card; waitFor returns once n have.
func countWaiters(t *testing.T) (waitFor func(n int)) {
	t.Helper()
	ch := make(chan struct{}, 64)
	old := batchWaiting
	batchWaiting = func() { ch <- struct{}{} }
	t.Cleanup(func() { batchWaiting = old })
	return func(n int) {
		for range n {
			select {
			case <-ch:
			case <-time.After(5 * time.Second):
				t.Fatal("calls did not wait on the batch's card")
			}
		}
	}
}

func TestOneCardCoversABatchOfReversibleWrites(t *testing.T) {
	pinBatchClock(t, time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC))
	c := newPolicyFake()
	r, sent := registryWith(t, c, nil)
	a := &countingAsk{allow: true}
	for i := range 63 {
		if res := r.Call(ownerIn("main-1"), exNote, json.RawMessage(fmt.Sprintf(`{"list":"inbox","text":"n%d"}`, i)), a.ask); res.IsError {
			t.Fatalf("write %d: %+v", i, res)
		}
	}
	if a.n.Load() != 1 || c.runs() != 63 {
		t.Fatalf("cards = %d, runs = %d: 63 writes of one batch want one card", a.n.Load(), c.runs())
	}
	if !strings.Contains(a.summaries[0], "inbox") || !strings.Contains(a.summaries[0], exNote) {
		t.Fatalf("the first card must say what the batch covers: %q", a.summaries[0])
	}
	first, later := (*sent)[0], (*sent)[1]
	if first.Through.Kind != ThroughCard {
		t.Fatalf("first write: %+v", first.Through)
	}
	if later.Through.Kind != ThroughBatch || later.Through.Card != "ix_1" || later.Through.Resource != "inbox" ||
		later.Through.Conversation != "main-1" || later.Through.Expires.IsZero() {
		t.Fatalf("later write audit: %+v", later.Through)
	}
}

func TestABatchNeverCrossesItsResourceActionOrConversation(t *testing.T) {
	pinBatchClock(t, time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC))
	c := newPolicyFake()
	r, _ := registryWith(t, c, nil)
	a := &countingAsk{allow: true}
	call := func(ctx context.Context, action, args string) {
		t.Helper()
		if res := r.Call(ctx, action, json.RawMessage(args), a.ask); res.IsError {
			t.Fatal(res)
		}
	}
	call(ownerIn("main-1"), exNote, `{"list":"a"}`)
	call(ownerIn("main-1"), exNote, `{"list":"a"}`) // covered
	call(ownerIn("main-1"), exNote, `{"list":"b"}`) // another resource
	call(ownerIn("side-2"), exNote, `{"list":"a"}`) // another conversation
	call(ownerIn("main-1"), exUpsert, `{"book":"a"}`)
	if got := a.n.Load(); got != 4 {
		t.Fatalf("cards = %d, want 4 (one per resource, conversation and action)", got)
	}
}

func TestABatchEndsWithItsWindowItsCountOrADecline(t *testing.T) {
	now := pinBatchClock(t, time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC))
	c := newPolicyFake()
	r, _ := registryWith(t, c, nil)
	a := &countingAsk{allow: true}
	note := func() proto.ToolResult {
		return r.Call(ownerIn("main-1"), exNote, json.RawMessage(`{"list":"a"}`), a.ask)
	}
	note()
	*now = now.Add(BatchApprovalTTL - time.Second)
	note()
	if a.n.Load() != 1 {
		t.Fatalf("cards = %d inside the window", a.n.Load())
	}
	*now = now.Add(2 * time.Second)
	note()
	if a.n.Load() != 2 {
		t.Fatalf("cards = %d: a write after the window must ask again", a.n.Load())
	}
	for range BatchApprovalMost - 1 {
		note()
	}
	if a.n.Load() != 2 {
		t.Fatalf("cards = %d within the count", a.n.Load())
	}
	note()
	if a.n.Load() != 3 {
		t.Fatalf("cards = %d: the %dth write must ask again", a.n.Load(), BatchApprovalMost+1)
	}

	no := &countingAsk{allow: false}
	for range 2 {
		if res := r.Call(ownerIn("main-1"), exNote, json.RawMessage(`{"list":"declined"}`), no.ask); !res.IsError {
			t.Fatal("a declined batch ran")
		}
	}
	if no.n.Load() != 2 {
		t.Fatalf("cards = %d: a declined card opens no batch", no.n.Load())
	}
}

func TestWritesMadeWhileTheFirstCardWaitsShareIt(t *testing.T) {
	pinBatchClock(t, time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC))
	c := newPolicyFake()
	r, _ := registryWith(t, c, nil)
	waitFor := countWaiters(t)
	release := make(chan struct{})
	var cards atomic.Int32
	ask := func(ctx context.Context, _ string, _ json.RawMessage) bool {
		cards.Add(1)
		<-release
		return true
	}
	var wg sync.WaitGroup
	errs := make(chan string, 10)
	for range 10 {
		wg.Go(func() {
			if res := r.Call(ownerIn("main-1"), exNote, json.RawMessage(`{"list":"a"}`), ask); res.IsError {
				errs <- res.Content[0].Text
			}
		})
	}
	waitFor(9)
	close(release)
	wg.Wait()
	close(errs)
	for e := range errs {
		t.Fatal(e)
	}
	if cards.Load() != 1 || c.runs() != 10 {
		t.Fatalf("cards = %d, runs = %d: parallel writes of one batch want one card", cards.Load(), c.runs())
	}
}

func TestThePrivacyReviewKeepsBatchCardsButIsNotAskedForTheLedger(t *testing.T) {
	pinBatchClock(t, time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC))
	c := newPolicyFake()
	r, _ := registryWith(t, c, nil)
	guard, _ := guardFor("main-1", "shared")
	r.SetLedgerGuard(guard)
	var reviews atomic.Int32
	ctx := WithOutboundPrivacy(ownerIn("main-1"), func(context.Context) bool { reviews.Add(1); return true })
	a := &countingAsk{allow: true}
	for range 3 {
		if res := r.Call(ctx, exNote, json.RawMessage(`{"list":"a"}`), a.ask); res.IsError {
			t.Fatal(res)
		}
	}
	if a.n.Load() != 3 {
		t.Fatalf("cards = %d: a write the privacy review holds is asked each time", a.n.Load())
	}
	reviews.Store(0)
	if res := r.Call(ctx, exUpsert, json.RawMessage(`{"book":"shared"}`), a.ask); res.IsError || a.n.Load() != 3 || reviews.Load() != 0 {
		t.Fatalf("ledger write: res=%+v cards=%d reviews=%d", res, a.n.Load(), reviews.Load())
	}
}

func TestWritesWaitingOnADeclinedBatchCardAreDeclinedWithIt(t *testing.T) {
	pinBatchClock(t, time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC))
	c := newPolicyFake()
	r, _ := registryWith(t, c, nil)
	waitFor := countWaiters(t)
	release := make(chan struct{})
	var cards atomic.Int32
	ask := func(context.Context, string, json.RawMessage) bool {
		cards.Add(1)
		<-release
		return false
	}
	var wg sync.WaitGroup
	var declined atomic.Int32
	for range 5 {
		wg.Go(func() {
			if res := r.Call(ownerIn("main-1"), exNote, json.RawMessage(`{"list":"a"}`), ask); res.IsError {
				declined.Add(1)
			}
		})
	}
	waitFor(4)
	close(release)
	wg.Wait()
	if cards.Load() != 1 || declined.Load() != 5 || c.runs() != 0 {
		t.Fatalf("cards = %d, declined = %d, runs = %d: one decline answers the whole batch", cards.Load(), declined.Load(), c.runs())
	}
	// A later write asks again.
	a := &countingAsk{allow: false}
	r.Call(ownerIn("main-1"), exNote, json.RawMessage(`{"list":"a"}`), a.ask)
	if a.n.Load() != 1 {
		t.Fatalf("a write after the declined batch must ask again: %d", a.n.Load())
	}
}

func TestKeptAndSensitiveActionsNeverShareOrSkipACard(t *testing.T) {
	pinBatchClock(t, time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC))
	for _, action := range []string{"example_message_send", "example_token_set"} {
		t.Run(action, func(t *testing.T) {
			c := newPolicyFake()
			r, _ := registryWith(t, c, nil)
			r.SetLedgerGuard(func(context.Context, string, LetThrough) bool { return true })
			a := &countingAsk{allow: true}
			for range 3 {
				if res := r.Call(ownerIn("main-1"), action, json.RawMessage(`{"chat":"a","slot":"a"}`), a.ask); res.IsError {
					t.Fatal(res)
				}
			}
			if a.n.Load() != 3 {
				t.Fatalf("cards = %d, want one per write", a.n.Load())
			}
		})
	}
}

func TestCheckWritePolicies(t *testing.T) {
	ok := []WritePolicy{
		{Action: "example_rule_upsert", Reversible: true, ResourceArg: "book", Ledger: connectorwire.LedgerRulebook},
		{Action: "example_note_add", Reversible: true},
	}
	if err := connectorwire.CheckWritePolicies("example", ok, connectorwire.KeptVerb); err != nil {
		t.Fatal(err)
	}
	bad := map[string]WritePolicy{
		"pattern":                              {Action: "example_*"},
		"another's action":                     {Action: "other_rule_upsert"},
		"bare prefix":                          {Action: "example_"},
		"bad resource arg":                     {Action: "example_note_add", ResourceArg: "Book"},
		"unknown ledger":                       {Action: "example_note_add", Reversible: true, ResourceArg: "a", Ledger: "files"},
		"ledger needs reversible and resource": {Action: "example_rule_upsert", Ledger: connectorwire.LedgerRulebook},
		"send":                                 {Action: "example_message_send", Reversible: true},
		"pay":                                  {Action: "example_invoice_pay", Reversible: true},
		"delete":                               {Action: "example_item_delete", Reversible: true},
		"password":                             {Action: "example_password_update", Reversible: true},
		"token":                                {Action: "example_token_set", Reversible: true},
	}
	for name, p := range bad {
		if err := connectorwire.CheckWritePolicies("example", []WritePolicy{p}, connectorwire.KeptVerb); err == nil {
			t.Errorf("%s: %+v was accepted", name, p)
		}
	}
	twice := []WritePolicy{{Action: "example_note_add"}, {Action: "example_note_add"}}
	if err := connectorwire.CheckWritePolicies("example", twice, connectorwire.KeptVerb); err == nil {
		t.Error("an action listed twice was accepted")
	}
}

type hookedPolicyFake struct {
	*policyFake
	describeFn func(ctx context.Context, name string, args json.RawMessage, protocol string) (Action, string, *AutoConfirmGrant, error)
}

func (f *hookedPolicyFake) Describe(ctx context.Context, name string, args json.RawMessage) (Action, string, error) {
	act, sum, _, err := f.describeFn(ctx, name, args, "")
	return act, sum, err
}

func (f *hookedPolicyFake) DescribeWithApproval(ctx context.Context, name string, args json.RawMessage, protocol string) (Action, string, *AutoConfirmGrant, error) {
	return f.describeFn(ctx, name, args, protocol)
}

func (f *hookedPolicyFake) DoWithApproval(ctx context.Context, name string, args json.RawMessage, _ AutoConfirmApproval) (DoResult, error) {
	text, err := f.Do(ctx, name, args)
	return DoResult{Text: text}, err
}

func TestBatchWaitersNotDeclinedWhenLeaderDescribeFails(t *testing.T) {
	pinBatchClock(t, time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC))
	waitFor := countWaiters(t)
	leaderInDescribe := make(chan struct{})
	releaseLeader := make(chan struct{})

	base := newPolicyFake()
	c := &hookedPolicyFake{
		policyFake: base,
		describeFn: func(_ context.Context, name string, args json.RawMessage, _ string) (Action, string, *AutoConfirmGrant, error) {
			if strings.Contains(string(args), `"bad"`) {
				close(leaderInDescribe)
				<-releaseLeader
				return Action{}, "", nil, errors.New("invalid note payload")
			}
			return Action{Name: name}, "Write " + name, nil, nil
		},
	}
	r, _ := registryWith(t, c, nil)
	ask := &countingAsk{allow: true}

	var (
		leaderRes proto.ToolResult
		waiterRes proto.ToolResult
		wg        sync.WaitGroup
	)
	wg.Go(func() {
		leaderRes = r.Call(ownerIn("main-1"), exNote, json.RawMessage(`{"list":"a","text":"bad"}`), ask.ask)
	})
	<-leaderInDescribe
	wg.Go(func() {
		waiterRes = r.Call(ownerIn("main-1"), exNote, json.RawMessage(`{"list":"a","text":"good"}`), ask.ask)
	})
	waitFor(1)
	close(releaseLeader)
	wg.Wait()

	if !leaderRes.IsError {
		t.Fatalf("leader should fail Describe, got %+v", leaderRes)
	}
	if waiterRes.IsError {
		t.Fatalf("valid sibling write was falsely declined when leader failed Describe: %+v", waiterRes)
	}
	if ask.n.Load() != 1 || base.runs() != 1 {
		t.Fatalf("cards = %d, runs = %d, want 1 card and 1 execution for the valid sibling", ask.n.Load(), base.runs())
	}
}

func TestBatchWaitersNotDeclinedWhenLeaderAutoConfirms(t *testing.T) {
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	pinBatchClock(t, now)
	oldAC := autoConfirmNow
	autoConfirmNow = func() time.Time { return now }
	t.Cleanup(func() { autoConfirmNow = oldAC })

	waitFor := countWaiters(t)
	leaderInDescribe := make(chan struct{})
	releaseLeader := make(chan struct{})
	var leaderEntered atomic.Bool

	base := newPolicyFake()
	c := &hookedPolicyFake{
		policyFake: base,
		describeFn: func(_ context.Context, name string, _ json.RawMessage, _ string) (Action, string, *AutoConfirmGrant, error) {
			if leaderEntered.CompareAndSwap(false, true) {
				close(leaderInDescribe)
				<-releaseLeader
			}
			return Action{Name: name}, "Write " + name, &AutoConfirmGrant{
				Token:     "tok-valid-123",
				ExpiresAt: now.Add(30 * time.Second),
			}, nil
		},
	}
	r, _ := registryWith(t, c, nil)
	if err := r.SetAutoConfirmPolicies([]AutoConfirmPolicy{{
		Name:      "auto-note",
		Extension: "example-ext",
		Connector: "example",
		Actions:   []string{exNote},
	}}); err != nil {
		t.Fatalf("SetAutoConfirmPolicies: %v", err)
	}
	ask := &countingAsk{allow: false}

	var (
		res1 proto.ToolResult
		res2 proto.ToolResult
		wg   sync.WaitGroup
	)
	wg.Go(func() {
		res1 = r.Call(ownerIn("main-1"), exNote, json.RawMessage(`{"list":"a","text":"one"}`), ask.ask)
	})
	<-leaderInDescribe
	wg.Go(func() {
		res2 = r.Call(ownerIn("main-1"), exNote, json.RawMessage(`{"list":"a","text":"two"}`), ask.ask)
	})
	waitFor(1)
	close(releaseLeader)
	wg.Wait()

	if res1.IsError || res2.IsError {
		t.Fatalf("concurrent auto-confirmed batchable writes should both succeed: res1=%+v res2=%+v", res1, res2)
	}
	if ask.n.Load() != 0 || base.runs() != 2 {
		t.Fatalf("cards = %d, runs = %d, want 0 cards and 2 executions", ask.n.Load(), base.runs())
	}
}

type memBatchGrantStore struct {
	mu      sync.Mutex
	grants  []PersistedBatchGrant
	loadErr error
	saveErr error
	saves   int
}

func (s *memBatchGrantStore) Load(context.Context) ([]PersistedBatchGrant, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.loadErr != nil {
		return nil, s.loadErr
	}
	out := make([]PersistedBatchGrant, len(s.grants))
	copy(out, s.grants)
	return out, nil
}

func (s *memBatchGrantStore) Save(_ context.Context, grants []PersistedBatchGrant) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.saves++
	if s.saveErr != nil {
		return s.saveErr
	}
	out := make([]PersistedBatchGrant, len(grants))
	copy(out, grants)
	s.grants = out
	return nil
}

func (s *memBatchGrantStore) snapshot() []PersistedBatchGrant {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]PersistedBatchGrant, len(s.grants))
	copy(out, s.grants)
	return out
}

func TestBatchGrantsPersistAcrossRestartAndFilterInvalid(t *testing.T) {
	now := pinBatchClock(t, time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC))
	store := &memBatchGrantStore{}

	c1 := newPolicyFake()
	r1, _ := registryWith(t, c1, nil)
	r1.SetBatchGrantStore(store)
	a1 := &countingAsk{allow: true}
	if res := r1.Call(ownerIn("main-1"), exNote, json.RawMessage(`{"list":"inbox","text":"one"}`), a1.ask); res.IsError {
		t.Fatalf("first call: %+v", res)
	}
	if res := r1.Call(ownerIn("main-1"), exNote, json.RawMessage(`{"list":"inbox","text":"two"}`), a1.ask); res.IsError {
		t.Fatalf("second call: %+v", res)
	}
	if a1.n.Load() != 1 {
		t.Fatalf("r1 cards = %d, want 1", a1.n.Load())
	}
	saved := store.snapshot()
	if len(saved) != 1 || saved[0].Conversation != "main-1" || saved[0].Connector != "example" ||
		saved[0].Action != exNote || saved[0].Resource != "inbox" || saved[0].Left != BatchApprovalMost-2 || saved[0].Card != "ix_1" {
		t.Fatalf("persisted snapshot = %+v", saved)
	}

	// Simulate restart: new Registry loads the persisted grant and runs without a card.
	c2 := newPolicyFake()
	r2, sent2 := registryWith(t, c2, nil)
	r2.SetBatchGrantStore(store)
	a2 := &countingAsk{allow: false}
	if res := r2.Call(ownerIn("main-1"), exNote, json.RawMessage(`{"list":"inbox","text":"after-restart"}`), a2.ask); res.IsError {
		t.Fatalf("post-restart call failed: %+v", res)
	}
	if a2.n.Load() != 0 || c2.runs() != 1 {
		t.Fatalf("post-restart cards = %d, runs = %d, want 0 cards and 1 run", a2.n.Load(), c2.runs())
	}
	if len(*sent2) != 1 || (*sent2)[0].Through.Kind != ThroughBatch || (*sent2)[0].Through.Card != "ix_1" {
		t.Fatalf("post-restart ledger = %+v", *sent2)
	}

	// Red-line callers never reuse a persisted batch grant.
	if res := r2.Call(ConfirmEach(ownerIn("main-1")), exNote, json.RawMessage(`{"list":"inbox"}`), a2.ask); !res.IsError || a2.n.Load() != 1 {
		t.Fatalf("ConfirmEach bypassed persisted batch: res=%+v cards=%d", res, a2.n.Load())
	}
	guestCtx := WithCallContext(context.Background(), CallContext{ConversationID: "main-1"})
	if res := r2.Call(guestCtx, exNote, json.RawMessage(`{"list":"inbox"}`), a2.ask); !res.IsError || a2.n.Load() != 2 {
		t.Fatalf("non-owner bypassed persisted batch: res=%+v cards=%d", res, a2.n.Load())
	}

	// Expired grant is discarded on load and on take.
	*now = now.Add(BatchApprovalTTL + time.Second)
	c3 := newPolicyFake()
	r3, _ := registryWith(t, c3, nil)
	r3.SetBatchGrantStore(store)
	a3 := &countingAsk{allow: false}
	if res := r3.Call(ownerIn("main-1"), exNote, json.RawMessage(`{"list":"inbox"}`), a3.ask); !res.IsError || a3.n.Load() != 1 {
		t.Fatalf("expired persisted grant was reused: res=%+v cards=%d", res, a3.n.Load())
	}
	// Take on an in-memory expired grant removes it from store too.
	if res := r2.Call(ownerIn("main-1"), exNote, json.RawMessage(`{"list":"inbox"}`), a3.ask); !res.IsError {
		t.Fatalf("r2 expired grant was reused: %+v", res)
	}
	if got := store.snapshot(); len(got) != 0 {
		t.Fatalf("expired grant not cleaned from store: %+v", got)
	}

	// Filtering invalid / red-line / over-cap entries on SetBatchGrantStore.
	validExp := now.Add(5 * time.Minute)
	badStore := &memBatchGrantStore{grants: []PersistedBatchGrant{
		{Conversation: "main-1", Connector: "example", Action: "example_message_send", Resource: "chat", Expires: validExp, Left: 10},
		{Conversation: "main-1", Connector: "example", Action: "example_token_set", Resource: "slot", Expires: validExp, Left: 10},
		{Conversation: "main-1", Connector: "example", Action: exNote, Resource: "zero-left", Expires: validExp, Left: 0},
		{Conversation: "main-1", Connector: "example", Action: exNote, Resource: "over-max", Expires: validExp, Left: BatchApprovalMost + 1},
		{Conversation: "", Connector: "example", Action: exNote, Resource: "missing-conv", Expires: validExp, Left: 10},
		{Conversation: "main-1", Connector: "example", Action: exNote, Resource: "expired", Expires: *now, Left: 10},
	}}
	for i := range 520 {
		badStore.grants = append(badStore.grants, PersistedBatchGrant{
			Conversation: "main-1", Connector: "example", Action: exNote, Resource: fmt.Sprintf("r-%03d", i), Expires: validExp, Left: 5,
		})
	}
	c4 := newPolicyFake()
	r4, _ := registryWith(t, c4, nil)
	r4.SetBatchGrantStore(badStore)
	if got := len(r4.batches.m); got != 500 {
		t.Fatalf("loaded grants = %d, want 500 cap after filtering invalid/red-line entries", got)
	}
	a4 := &countingAsk{allow: false}
	for _, tc := range []struct{ action, args string }{
		{"example_message_send", `{"chat":"chat"}`},
		{"example_token_set", `{"slot":"slot"}`},
		{exNote, `{"list":"zero-left"}`},
		{exNote, `{"list":"over-max"}`},
		{exNote, `{"list":"expired"}`},
	} {
		if res := r4.Call(ownerIn("main-1"), tc.action, json.RawMessage(tc.args), a4.ask); !res.IsError {
			t.Fatalf("filtered entry %s %s was allowed", tc.action, tc.args)
		}
	}

	// Store Save failure must not break in-memory batch state.
	failStore := &memBatchGrantStore{saveErr: errors.New("disk full")}
	c5 := newPolicyFake()
	r5, _ := registryWith(t, c5, nil)
	r5.SetBatchGrantStore(failStore)
	a5 := &countingAsk{allow: true}
	for range 3 {
		if res := r5.Call(ownerIn("main-1"), exNote, json.RawMessage(`{"list":"resilient"}`), a5.ask); res.IsError {
			t.Fatalf("call failed under save error: %+v", res)
		}
	}
	if a5.n.Load() != 1 || c5.runs() != 3 {
		t.Fatalf("save error broke in-memory batch: cards=%d runs=%d", a5.n.Load(), c5.runs())
	}
}

func TestBatchGrantPersistenceConcurrentRace(t *testing.T) {
	pinBatchClock(t, time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC))
	store := &memBatchGrantStore{}
	c := newPolicyFake()
	r, _ := registryWith(t, c, nil)
	r.SetBatchGrantStore(store)
	a := &countingAsk{allow: true}

	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			for j := range 10 {
				res := r.Call(ownerIn("main-1"), exNote, json.RawMessage(fmt.Sprintf(`{"list":"list-%d","text":"%d"}`, i%3, j)), a.ask)
				if res.IsError {
					t.Errorf("concurrent batch call failed: %+v", res)
				}
			}
		})
	}
	wg.Wait()
	if c.runs() != 80 {
		t.Fatalf("runs = %d, want 80", c.runs())
	}
	if len(store.snapshot()) != 3 {
		t.Fatalf("persisted batches = %d, want 3", len(store.snapshot()))
	}
}
