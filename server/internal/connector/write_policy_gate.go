package connector

import (
	"cmp"
	"context"
	"encoding/json"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Write policies at the gate (docs/extensions/connectors.md "Write policies"). A connector may declare, per exact
// action, that the action is reversible, which argument names the resource it writes to, and that its only effect is a
// ledger the hub guards itself (Manifest.WritePolicies). The gate then asks less, and only when nothing else asks for a
// card: no connector_gate rule matched (a confirm or deny rule always wins), the action is not in ConfirmAlways, the
// conversation does not confirm each write (ConfirmEach), the caller is a verified owner conversation, and the
// action's name reads as neither a verb the owner keeps (send, pay, delete…) nor credentials. Two ways:
//
//   - Ledger: the hub's LedgerGuard says the conversation may write that resource of that ledger (a managed rulebook
//     whose writers name it). The write runs without a card; the ledger keeps who wrote it and can undo it.
//   - Batch: the first card of a reversible action says that allowing it also covers the same action on the same
//     resource in the same conversation for a short while (BatchApprovalTTL, at most BatchApprovalMost writes). Calls
//     made while that card waits wait for it, and are refused with it when it is not allowed. Another action, resource or conversation, a declined card, or the end of
//     the window asks again. A batch is not opened when the outbound privacy review asks (its content may leave
//     the hub); the ledger's content does not, so that review is not asked for it.
//
// Every write let through is told to the sent ledger with how (ThroughLedger, ThroughBatch), as any other.

// How a write policy let a write through (LetThrough.Kind).
const (
	// ThroughLedger: the hub's ledger guard authorized it (a managed rulebook's writers), no card.
	ThroughLedger = "ledger"
	// ThroughBatch: a card the user allowed earlier in the conversation covers it (the same action and resource).
	ThroughBatch = "batch"
)

// BatchApprovalTTL is how long one allowed card covers further writes of its batch; BatchApprovalMost is how many
// writes it covers at most, the first included.
const (
	BatchApprovalTTL       = 10 * time.Minute
	BatchApprovalMost      = 200
	batchGrantMaxPersisted = 500
	batchGrantStoreTimeout = 10 * time.Second
)

// PersistedBatchGrant is one persisted WritePolicy batch approval entry.
type PersistedBatchGrant = connectorwire.PersistedBatchGrant

// BatchGrantStore persists active WritePolicy batch approvals across restarts.
type BatchGrantStore interface {
	Load(ctx context.Context) ([]PersistedBatchGrant, error)
	Save(ctx context.Context, grants []PersistedBatchGrant) error
}

// LedgerGuard says whether the hub itself authorizes action to go through as through (a ThroughLedger let-through
// naming the ledger, resource, conversation and extension; nil: no ledger is guarded, every ledger policy asks as
// before). It must fail closed: any doubt is false.
type LedgerGuard func(ctx context.Context, action string, through LetThrough) bool

// SetLedgerGuard sets the hub's ledger guard.
func (r *Registry) SetLedgerGuard(g LedgerGuard) {
	r.mu.Lock()
	r.ledgerGuard = g
	r.mu.Unlock()
}

func (r *Registry) ledger() LedgerGuard {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.ledgerGuard
}

// batchKey is one batch: a conversation, a connector's action and the resource it writes.
type batchKey struct{ conversation, connector, action, resource string }

// batchOwner binds a prepared card to the specific pending batch entry it opened.
type batchOwner struct {
	key   batchKey
	grant *batchGrant
}

type batchGrant struct {
	pending  chan struct{} // closed once the first card is answered or detached; nil once granted
	refused  bool          // the first card was not allowed (set before pending is closed): its waiters do not ask again
	detached bool          // the first card detached into the 24h waiting window (set before pending is closed)
	expires  time.Time
	left     int
	card     string
}

// batchWait is a batch's first card to wait for: done closes when it is answered, and then grant.refused says whether
// it was not allowed (written before done closes, so read after it without the lock).
type batchWait struct {
	done  <-chan struct{}
	grant *batchGrant
}

// batchGrants are the batches allowed and waiting, by key, with optional persistence through store.
type batchGrants struct {
	mu     sync.Mutex
	saveMu sync.Mutex // serializes store.Save outside mu; lock order is always saveMu -> mu
	m      map[batchKey]*batchGrant
	store  BatchGrantStore
}

func validPersistedBatchGrant(g PersistedBatchGrant, now time.Time) bool {
	if g.Conversation == "" || g.Connector == "" || g.Action == "" || g.Resource == "" {
		return false
	}
	if !now.Before(g.Expires) {
		return false
	}
	if g.Left <= 0 || g.Left > BatchApprovalMost {
		return false
	}
	if connectorwire.KeptVerb(g.Action) || connectorwire.SensitiveWriteName(g.Action) {
		return false
	}
	return true
}

func (b *batchGrants) setStore(s BatchGrantStore, now time.Time) {
	var (
		loaded []PersistedBatchGrant
		err    error
	)
	if s != nil {
		ctx, cancel := context.WithTimeout(context.Background(), batchGrantStoreTimeout)
		loaded, err = s.Load(ctx)
		cancel()
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.store = s
	if s == nil || err != nil || len(loaded) == 0 {
		return
	}
	if b.m == nil {
		b.m = map[batchKey]*batchGrant{}
	}
	count := 0
	for _, g := range loaded {
		if count >= batchGrantMaxPersisted {
			break
		}
		if !validPersistedBatchGrant(g, now) {
			continue
		}
		key := batchKey{
			conversation: g.Conversation,
			connector:    g.Connector,
			action:       g.Action,
			resource:     g.Resource,
		}
		if cur := b.m[key]; cur != nil && cur.pending != nil {
			continue
		}
		b.m[key] = &batchGrant{expires: g.Expires, left: g.Left, card: g.Card}
		count++
	}
}

func (b *batchGrants) snapshotLocked(now time.Time) []PersistedBatchGrant {
	if len(b.m) == 0 {
		return []PersistedBatchGrant{}
	}
	out := make([]PersistedBatchGrant, 0, min(len(b.m), batchGrantMaxPersisted))
	for k, g := range b.m {
		if g == nil || g.pending != nil || !now.Before(g.expires) || g.left <= 0 {
			continue
		}
		entry := PersistedBatchGrant{
			Conversation: k.conversation,
			Connector:    k.connector,
			Action:       k.action,
			Resource:     k.resource,
			Expires:      g.expires,
			Left:         g.left,
			Card:         g.card,
		}
		if !validPersistedBatchGrant(entry, now) {
			continue
		}
		out = append(out, entry)
	}
	slices.SortFunc(out, func(a, b PersistedBatchGrant) int {
		if c := cmp.Compare(a.Conversation, b.Conversation); c != 0 {
			return c
		}
		if c := cmp.Compare(a.Connector, b.Connector); c != 0 {
			return c
		}
		if c := cmp.Compare(a.Action, b.Action); c != 0 {
			return c
		}
		return cmp.Compare(a.Resource, b.Resource)
	})
	if len(out) > batchGrantMaxPersisted {
		out = out[:batchGrantMaxPersisted]
	}
	return out
}

func (b *batchGrants) persist(now time.Time) {
	b.saveMu.Lock()
	defer b.saveMu.Unlock()
	b.mu.Lock()
	store := b.store
	if store == nil {
		b.mu.Unlock()
		return
	}
	snap := b.snapshotLocked(now)
	b.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), batchGrantStoreTimeout)
	defer cancel()
	_ = store.Save(ctx, snap)
}

// batchNow is the clock batches read (tests pin it); batchWaiting is told each time a call starts to wait on a batch's
// open first card (tests count it).
var (
	batchNow     = time.Now
	batchWaiting = func() {}
)

// policyWrite is a write a policy may apply to, with what was read from its arguments.
type policyWrite struct {
	policy       WritePolicy
	resource     string
	conversation string
}

// policyFor is the write policy that may apply to the action name of c with args, when everything else would only
// card it: d is Confirm and no rule said so, the conversation does not confirm each write (ConfirmEach), the caller is a
// verified owner conversation with an id, the action is not ConfirmAlways, its name is neither kept nor sensitive, and
// the resource argument, when the policy names one, is a non-empty string.
func policyFor(ctx context.Context, d string, rule *Rule, m Manifest, name string, args json.RawMessage) (policyWrite, bool) {
	if d != Confirm || rule != nil || confirmsEach(ctx) || !OwnerCallerOf(ctx) || m.AlwaysConfirms(name) {
		return policyWrite{}, false
	}
	p, ok := m.WritePolicyFor(name)
	if !ok || connectorwire.KeptVerb(name) || connectorwire.SensitiveWriteName(name) {
		return policyWrite{}, false
	}
	cc, _ := CallContextOf(ctx)
	if cc.ConversationID == "" {
		return policyWrite{}, false
	}
	w := policyWrite{policy: p, conversation: cc.ConversationID}
	if p.ResourceArg != "" {
		var fields map[string]json.RawMessage
		if json.Unmarshal(args, &fields) != nil {
			return policyWrite{}, false
		}
		var v string
		if json.Unmarshal(fields[p.ResourceArg], &v) != nil || v == "" || len(v) > 200 {
			return policyWrite{}, false
		}
		w.resource = v
	}
	return w, true
}

// ledgerThrough lets w through without a card when the hub's guard authorizes it, for an installed extension's
// connector only (never a remote socket's).
func ledgerThrough(ctx context.Context, guard LedgerGuard, c Connector, name string, w policyWrite) (LetThrough, bool) {
	if guard == nil || w.policy.Ledger == "" || w.resource == "" || !w.policy.Reversible {
		return LetThrough{}, false
	}
	ic, ok := c.(IdentifiedConnector)
	if !ok {
		return LetThrough{}, false
	}
	ident, ok := ic.ExtensionIdentity()
	if !ok || ident.Extension == "" || ident.Remote {
		return LetThrough{}, false
	}
	through := LetThrough{Kind: ThroughLedger, Ledger: w.policy.Ledger, Resource: w.resource, Conversation: w.conversation,
		Extension: ident.Extension}
	if !guard(ctx, name, through) {
		return LetThrough{}, false
	}
	return through, true
}

// batchable says whether w may share a card: reversible, with a resource.
func (w policyWrite) batchable() bool { return w.policy.Reversible && w.resource != "" }

// take is a live grant's let-through for key, using one of its writes, or the grant whose first card is still open,
// to wait on; neither when there is no batch (then the caller opens one: open).
func (b *batchGrants) take(key batchKey, now time.Time) (LetThrough, *batchWait, bool) {
	b.mu.Lock()
	g := b.m[key]
	switch {
	case g == nil:
		b.mu.Unlock()
		return LetThrough{}, nil, false
	case g.pending != nil:
		wait := &batchWait{done: g.pending, grant: g}
		b.mu.Unlock()
		return LetThrough{}, wait, false
	case !now.Before(g.expires) || g.left <= 0:
		delete(b.m, key)
		hasStore := b.store != nil
		b.mu.Unlock()
		if hasStore {
			b.persist(now)
		}
		return LetThrough{}, nil, false
	}
	g.left--
	card, expires := g.card, g.expires
	if g.left <= 0 {
		delete(b.m, key)
	}
	hasStore := b.store != nil
	b.mu.Unlock()
	if hasStore {
		b.persist(now)
	}
	return LetThrough{Kind: ThroughBatch, Resource: key.resource, Conversation: key.conversation, Card: card,
		Expires: expires}, nil, true
}

// open starts the batch of key, its card about to be shown; nil when someone else already holds it.
func (b *batchGrants) open(key batchKey) *batchGrant {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.m == nil {
		b.m = map[batchKey]*batchGrant{}
	}
	if _, ok := b.m[key]; ok {
		return nil
	}
	g := &batchGrant{pending: make(chan struct{})}
	b.m[key] = g
	return g
}

// settle ends the first card of key: allowed, the batch covers BatchApprovalMost-1 more writes until now+TTL; not,
// it is gone and the calls that waited on it are refused with it (one decline, not one card each). Either way they go
// on. owner identifies the pending entry opened by the caller's card so stale transitions after a detach never corrupt
// a newer card's pending batch. When allowed is true after an earlier detach, it opens a fresh batch grant only when
// no newer pending card or live grant currently owns key.
func (b *batchGrants) settle(key batchKey, owner *batchGrant, allowed bool, card string, now time.Time) time.Time {
	b.mu.Lock()
	g := b.m[key]
	if !allowed {
		if g == nil || g != owner || g.pending == nil {
			b.mu.Unlock()
			return time.Time{}
		}
		g.refused = true
		close(g.pending)
		delete(b.m, key)
		b.mu.Unlock()
		return time.Time{}
	}
	var exp time.Time
	switch {
	case g != nil && g == owner && g.pending != nil:
		close(g.pending)
		exp = now.Add(BatchApprovalTTL)
		g.pending, g.expires, g.left, g.card = nil, exp, BatchApprovalMost-1, card
	case g != nil && (g.pending != nil || (now.Before(g.expires) && g.left > 0)):
		b.mu.Unlock()
		return time.Time{}
	default:
		if b.m == nil {
			b.m = map[batchKey]*batchGrant{}
		}
		exp = now.Add(BatchApprovalTTL)
		b.m[key] = &batchGrant{expires: exp, left: BatchApprovalMost - 1, card: card}
	}
	hasStore := b.store != nil
	b.mu.Unlock()
	if hasStore {
		b.persist(now)
	}
	return exp
}

// detach releases any sibling calls waiting on the first card of key when that card detaches into the 24-hour waiting
// window, without granting or permanently refusing the batch yet. Only the owner of the live pending entry may detach it.
func (b *batchGrants) detach(key batchKey, owner *batchGrant) {
	b.mu.Lock()
	defer b.mu.Unlock()
	g := b.m[key]
	if g == nil || g != owner || g.pending == nil {
		return
	}
	g.detached = true
	close(g.pending)
	delete(b.m, key)
}

// release clears a pending batch when the opening call did not show a card (Describe failed or guarded auto-confirm
// allowed it without a card), waking waiting sibling calls to re-evaluate independently rather than treating the
// batch as user-declined.
func (b *batchGrants) release(key batchKey, owner *batchGrant) {
	b.mu.Lock()
	defer b.mu.Unlock()
	g := b.m[key]
	if g == nil || g != owner || g.pending == nil {
		return
	}
	close(g.pending)
	delete(b.m, key)
}

// batchNotice is the line a batch's first card ends with, in the conversation's language.
func batchNotice(ctx context.Context, name, resource string) string {
	return i18n.T(i18n.From(ctx), "connector-gate.batch_notice", i18n.Args{"action": name, "resource": resource,
		"minutes": int(BatchApprovalTTL / time.Minute), "most": BatchApprovalMost})
}

type askCardKey struct{}

// withAskCard is ctx for an Ask the gate calls, with where the Ask tells the id of the card it showed (TellAskCard).
func withAskCard(ctx context.Context) (context.Context, *string) {
	told := new(string)
	return context.WithValue(ctx, askCardKey{}, told), told
}

// TellAskCard is how an Ask says which card it showed (the interaction's id), so a batch it opens names that card in
// the ledger of every write it covers. An Ask that does not tell leaves the card unnamed.
func TellAskCard(ctx context.Context, id string) {
	if told, ok := ctx.Value(askCardKey{}).(*string); ok {
		*told = id
	}
}
