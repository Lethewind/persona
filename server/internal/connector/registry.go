package connector

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/visiblewrite"
	"github.com/nwverse/persona/server/internal/wireids"
)

var validID = lazyre.New(`^[a-z][a-z0-9]*$`)

// Ask asks the user on the phone to allow a write (the hub's approval card) and says whether they did.
type Ask func(ctx context.Context, summary string, input json.RawMessage) bool

// Registry holds the hub's connectors, in the order added, and the write gate's rules.
type Registry struct {
	mu   sync.RWMutex
	list []Connector
	// rules are the hand-written ones (hub.json connector_gate), read once at start; user are the rules the user made
	// from the ledger (SetUserRules), which can change while it runs and come after them.
	rules []Rule
	user  []Rule
	uses  map[string]*userRuleUse
	// ruleUsed is notified when a bounded user rule consumes a turn.
	ruleUsed func(ctx context.Context, id string, used int)
	// autoAllowed is notified when an auto-allow rule lets a write through without a card (SetAutoAllowed).
	autoAllowed func(ctx context.Context, ruleID, connector, action string)
	// autoConfirm are the hub-side guarded conditional auto-confirm policies (manager.json connector_auto_confirm).
	autoConfirm []AutoConfirmPolicy
	off         map[string]bool // switched off by the user (SetEnabled)
	// feedsOff are the feeds the user turned off, by connector (SetFeed).
	feedsOff        map[string]map[Feed]bool
	archiveRevision map[string]uint64
	// run is what Start was given. Each registered ID tracks its workers through cancellation.
	run     *starter
	running map[string]*connectorRun
	// lifecycle orders whole-registry starts and stops. workers includes a removed connector until it returns.
	lifecycle sync.Mutex
	workers   sync.WaitGroup
	// sent is told of every gated write that went out (SetSent).
	sent func(ctx context.Context, s Sent)
	// callerRoleAudit persists safe attribution when a caller_roles rule lets a write through without a card.
	callerRoleAudit CallerRoleAuditSink
	// ledgerGuard authorizes writes of declared ledger policies (SetLedgerGuard); batches are the write batches the
	// user allowed with one card (write_policy_gate.go).
	ledgerGuard LedgerGuard
	batches     batchGrants
}

type starter struct {
	ctx     context.Context
	changed func(id string, scope Scope)
	logf    func(string, ...any)
	backoff watchBackoff
}

type connectorRun struct {
	cancel  context.CancelFunc // nil after cancellation has been requested under the registry lock
	workers sync.WaitGroup     // includes workers still exiting from an earlier switch or replacement
}

// NewRegistry holds no connector yet; rules are the write gate's (hub.json connector_gate, ValidateRules).
func NewRegistry(rules []Rule) *Registry {
	return &Registry{rules: rules, off: map[string]bool{}, feedsOff: map[string]map[Feed]bool{},
		archiveRevision: map[string]uint64{}, running: map[string]*connectorRun{}}
}

// SetUserRules sets the rules the user made from the ledger ("don't ask again in this chat", ChatRuleFor), replacing
// the ones set before, at once and without a restart: the next write is decided by them. They come after the
// hand-written rules given to NewRegistry, so a hand-written deny or confirm that matches still wins, and an allow of
// theirs is clamped to a card as any allow is (Manifest.ConfirmAlways, ConfirmEach). A rule that is not a one-chat
// allow (UserRule.Validate) is left out and named in the error, the rest are set all the same: a rule left out can only
// make the gate ask more. nil or empty leaves the gate as the hand-written rules alone make it.
func (r *Registry) SetUserRules(list []UserRule) error {
	r.mu.Lock()
	rules, uses, err := userRuleSetWithUses(list, r.uses)
	r.user = rules
	r.uses = uses
	r.mu.Unlock()
	return err
}

// SetUserRuleUsed registers a callback invoked whenever a user rule with a turn limit or TTL consumes a turn.
func (r *Registry) SetUserRuleUsed(f func(ctx context.Context, id string, used int)) {
	r.mu.Lock()
	r.ruleUsed = f
	r.mu.Unlock()
}

// SetAutoAllowed registers f, told of every write an auto-allow rule (autoallow.go) lets through without a card, with
// the rule's id, before the write runs: the manager records it in the audit (approval_rule_id).
func (r *Registry) SetAutoAllowed(f func(ctx context.Context, ruleID, connector, action string)) {
	r.mu.Lock()
	r.autoAllowed = f
	r.mu.Unlock()
}

// SetBatchGrantStore binds s for WritePolicy batch grant persistence and immediately loads valid unexpired grants.
func (r *Registry) SetBatchGrantStore(s BatchGrantStore) {
	if r == nil {
		return
	}
	r.batches.setStore(s, batchNow())
}

func (r *Registry) autoAllowedHook() func(ctx context.Context, ruleID, connector, action string) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.autoAllowed
}

func (r *Registry) callerRoleAuditHook() CallerRoleAuditSink {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.callerRoleAudit
}

func (r *Registry) userRuleUsed() func(ctx context.Context, id string, used int) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.ruleUsed
}

// UserRuleUsedCount returns the current atomic used count for the user rule with id (0 if none is tracked).
func (r *Registry) UserRuleUsedCount(id string) int {
	if r == nil {
		return 0
	}
	r.mu.RLock()
	use := r.uses[id]
	r.mu.RUnlock()
	if use == nil {
		return 0
	}
	return int(use.used.Load())
}

// UserRules are the rules SetUserRules set, as the gate runs them (do not change them): what the node's Lark gate is
// served too. nil when none are, and for a nil Registry.
func (r *Registry) UserRules() []Rule {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.user
}

// gateRules are the rules a write is decided by: the hand-written ones, then the user's. With no user rule they are the
// hand-written ones as they were given.
func (r *Registry) gateRules() []Rule {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if len(r.user) == 0 {
		return r.rules
	}
	return slices.Concat(r.rules, r.user)
}

// SetAutoConfirmPolicies sets the hub-side guarded conditional auto-confirm policies (manager.json
// connector_auto_confirm). Policies are validated before replacing; an invalid list leaves existing policies untouched
// (fail closed). nil or empty disables guarded auto-confirm for all connectors.
func (r *Registry) SetAutoConfirmPolicies(policies []AutoConfirmPolicy) error {
	if err := ValidateAutoConfirmPolicies(policies); err != nil {
		return err
	}
	cloned := cloneAutoConfirmPolicies(policies)
	r.mu.Lock()
	r.autoConfirm = cloned
	r.mu.Unlock()
	return nil
}

func (r *Registry) autoConfirmPolicies() []AutoConfirmPolicy {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.autoConfirm
}

// switchedOff are the connectors switched off, by instance: StatusOf answers StateDisabled for them, so every pipe
// that goes by the status (tools, the inbox, the archive) leaves them alone without knowing about the switch.
var switchedOff sync.Map

// comparableConnector reports whether c can safely be used as a map key or compared with == without panicking.
// reflect.Value.Comparable inspects dynamic interface fields as well as static types.
func comparableConnector(c Connector) bool {
	return c != nil && reflect.ValueOf(c).Comparable()
}

// SetEnabled switches a connector on or off. Off, it does not run (its Run and Watch are cancelled), offers no tools
// and brings nothing into the inbox or the knowledge base, and its status is StateDisabled; on, it starts again.
// Signing in and out (Login) still work while it is off. The hub keeps the choice (it calls this before Start).
func (r *Registry) SetEnabled(id string, on bool) error {
	r.mu.Lock()
	c := r.currentLocked(id)
	if c == nil {
		r.mu.Unlock()
		return fmt.Errorf("no connector %q", id)
	}
	if err := CheckSwitch(c); err != nil {
		r.mu.Unlock()
		return err
	}
	var cancel context.CancelFunc
	if on {
		delete(r.off, id)
		switchedOff.Delete(c)
		r.startOneLocked(c)
	} else {
		r.off[id] = true
		r.archiveRevision[id]++
		switchedOff.Store(c, true)
		cancel = r.takeCancelLocked(id)
	}
	r.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	return nil
}

// CheckSwitch reports whether the registry can apply a connector's main switch.
func CheckSwitch(c Connector) error {
	if !comparableConnector(c) {
		return fmt.Errorf("connector %q cannot be switched off (not comparable)", c.ID())
	}
	return nil
}

// StartOff marks a connector not registered yet as switched off, so adding it after Start does not run it first.
func (r *Registry) StartOff(id string) {
	r.startOff(id)
}

// StartOffAndWait keeps the slot registered for an atomic replacement, but
// joins the old Run and Watch first. Serialize with enabling the same id.
func (r *Registry) StartOffAndWait(id string) {
	if running := r.startOff(id); running != nil {
		running.workers.Wait()
	}
}

func (r *Registry) startOff(id string) *connectorRun {
	r.mu.Lock()
	r.off[id] = true
	r.archiveRevision[id]++
	if c := r.currentLocked(id); comparableConnector(c) {
		switchedOff.Store(c, true)
	}
	running := r.running[id]
	cancel := r.takeCancelLocked(id)
	r.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	return running
}

// Enabled says whether a connector is switched on (every one is, until SetEnabled says otherwise).
func (r *Registry) Enabled(id string) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return !r.off[id]
}

// Feed is where a connector's things go besides the assistant's tools: each is on until the user turns it off
// (Settings › Connectors' "Add to knowledge base" and "Add to inbox"), while the connector itself keeps running.
type Feed string

const (
	FeedArchive Feed = "archive" // its conversations, items and posts into the knowledge base
	FeedInbox   Feed = "inbox"   // its things into the inbox (Inbox)
)

// feedCaps is the capability a feed needs.
var feedCaps = map[Feed]Capability{FeedArchive: CapArchive, FeedInbox: CapInbox}

// SetFeed turns one of a connector's feeds on or off. The hub keeps the choice (it calls this before Start).
func (r *Registry) SetFeed(id string, f Feed, on bool) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	c := r.currentLocked(id)
	if c == nil {
		return fmt.Errorf("no connector %q", id)
	}
	if err := CheckFeed(c, f); err != nil {
		return err
	}
	if on {
		delete(r.feedsOff[id], f)
	} else {
		if r.feedsOff[id] == nil {
			r.feedsOff[id] = map[Feed]bool{}
		}
		r.feedsOff[id][f] = true
		if f == FeedArchive {
			r.archiveRevision[id]++
		}
	}
	return nil
}

// CheckFeed reports whether the connector offers the requested feed switch.
func CheckFeed(c Connector, f Feed) error {
	cp, ok := feedCaps[f]
	if !ok {
		return fmt.Errorf("no feed %q", f)
	}
	m := c.Manifest()
	if !m.Has(cp) && !(f == FeedInbox && m.InboxSwitch) {
		return fmt.Errorf("%s has no %s", c.Name(), cp)
	}
	return nil
}

// ArchiveRevision changes when an outstanding archive read loses its source.
// Switching back on or installing another connector under the same ID cannot
// restore permission for a response already in flight.
func (r *Registry) ArchiveRevision(id string) uint64 {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.archiveRevision[id]
}

// WithArchiveRevision drains a local write before the feed or its owner
// can change. The caller resolves identity before entering this section.
func (r *Registry) WithArchiveRevision(id string, revision uint64, publish func() error) error {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if r.archiveRevision[id] != revision || r.off[id] || r.feedsOff[id][FeedArchive] || r.currentLocked(id) == nil {
		return errors.New("archive source changed")
	}
	return publish()
}

// Feeds says whether a connector's feed is on (every one is, until SetFeed says otherwise).
func (r *Registry) Feeds(id string, f Feed) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return !r.feedsOff[id][f]
}

// currentLocked is the connector currently registered under id, or nil. Callers hold r.mu.
func (r *Registry) currentLocked(id string) Connector {
	for _, c := range r.list {
		if c.ID() == id {
			return c
		}
	}
	return nil
}

// Add registers a connector; its ID must be new and look like one, its manifest pass Check.
func (r *Registry) Add(c Connector) error {
	id := c.ID()
	if !validID.MatchString(id) {
		return fmt.Errorf("connector id %q: lowercase letters and digits only", id)
	}
	if err := Check(c); err != nil {
		return err
	}
	r.mu.Lock()
	if r.currentLocked(id) != nil {
		r.mu.Unlock()
		return fmt.Errorf("connector %q is registered twice", id)
	}
	r.list = append(r.list, c)
	if r.off[id] && comparableConnector(c) {
		switchedOff.Store(c, true)
	}
	r.startOneLocked(c) // added after Start (a plugin installed or switched on): it runs at once, unless switched off
	r.mu.Unlock()
	return nil
}

// Remove stops a connector and takes it out (a plugin switched off or removed). Its switches stay, for when it
// comes back.
func (r *Registry) Remove(id string) {
	r.remove(id)
}

// RemoveAndWait removes the connector and joins its workers, including any already stopping.
// The caller must order this with registration of the same ID when the new workers must wait for the old ones.
func (r *Registry) RemoveAndWait(id string) {
	if running := r.remove(id); running != nil {
		running.workers.Wait()
	}
}

func (r *Registry) remove(id string) *connectorRun {
	r.mu.Lock()
	i := slices.IndexFunc(r.list, func(o Connector) bool { return o.ID() == id })
	if i < 0 {
		r.mu.Unlock()
		return nil
	}
	c := r.list[i]
	r.list = slices.Delete(r.list, i, i+1)
	r.archiveRevision[id]++
	if comparableConnector(c) {
		switchedOff.Delete(c)
	}
	running := r.running[id]
	cancel := r.takeCancelLocked(id)
	delete(r.running, id)
	r.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	return running
}

// Replace atomically swaps the connector holding c.ID() for c. The replacement is validated (the id pattern and
// Check) before the registry is touched, so an invalid replacement leaves the incumbent serving; the incumbent's
// removal and the replacement's insertion happen under one lock, so All/Get readers never observe the id missing or
// registered twice during a hand-off (#16271, T16271-5 follow-up). The incumbent's run is cancelled after the lock
// is released and the replacement starts with the same switched-off state Add applies. It returns the replaced
// connector, or nil when no connector of the id was registered (then the call behaves like Add).
func (r *Registry) Replace(c Connector) (Connector, error) {
	id := c.ID()
	if !validID.MatchString(id) {
		return nil, fmt.Errorf("connector id %q: lowercase letters and digits only", id)
	}
	if err := Check(c); err != nil {
		return nil, err
	}
	r.mu.Lock()
	old := r.currentLocked(id)
	var oldCancel context.CancelFunc
	if old != nil {
		i := slices.IndexFunc(r.list, func(o Connector) bool { return o.ID() == id })
		r.list = slices.Delete(r.list, i, i+1)
		r.archiveRevision[id]++
		if comparableConnector(old) {
			switchedOff.Delete(old)
		}
		oldCancel = r.takeCancelLocked(id)
	}
	r.list = append(r.list, c)
	if r.off[id] && comparableConnector(c) {
		switchedOff.Store(c, true)
	}
	r.startOneLocked(c) // the replacement is added after Start: it runs at once, unless switched off
	r.mu.Unlock()
	if oldCancel != nil {
		oldCancel()
	}
	return old, nil
}

// All are the connectors in the order added.
func (r *Registry) All() []Connector {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	return slices.Clone(r.list)
}

// Get is the connector with id, nil when none is registered.
func (r *Registry) Get(id string) Connector {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.currentLocked(id)
}

// Owner is the connector a tool name belongs to (its "<ID>_" prefix), nil when none.
func (r *Registry) Owner(tool string) Connector {
	id, _, ok := strings.Cut(tool, "_")
	if !ok {
		return nil
	}
	return r.Get(id)
}

// ToolNames are the names of every read tool and action a connector offers, whatever its status.
func ToolNames(c Connector) []string {
	var out []string
	for _, tl := range allTools(c) {
		out = append(out, tl.Name)
	}
	return out
}

// allTools are c's read tools, then its actions.
func allTools(c Connector) []proto.Tool {
	var tools, actions []proto.Tool
	if t, ok := As[ReadTools](c); ok {
		tools = t.Tools()
	}
	if a, ok := As[Actions](c); ok {
		actions = a.Actions()
	}
	return slices.Concat(tools, actions)
}

// anyTool says whether match holds for one of c's read tools or actions.
func anyTool(c Connector, match func(proto.Tool) bool) bool {
	if t, ok := As[ReadTools](c); ok && slices.ContainsFunc(t.Tools(), match) {
		return true
	}
	a, ok := As[Actions](c)
	return ok && slices.ContainsFunc(a.Actions(), match)
}

// Offers says whether a registered connector offers the tool name (its own: the "<ID>_" prefix and in its list).
// A connector named like the hub's own tools ("lark") does not take those over until it offers them itself.
func (r *Registry) Offers(name string) bool {
	return anyTool(r.Owner(name), func(t proto.Tool) bool { return t.Name == name })
}

// ReadOnly says whether name is one of its connector's declared ReadTools. Actions are never read-only, including
// actions added after a caller's policy was written.
func (r *Registry) ReadOnly(name string) bool {
	c := r.Owner(name)
	t, ok := As[ReadTools](c)
	return ok && has(t.Tools(), name)
}

// InboxVisibilityPreflight says whether the tool's provider positively declares the manager's source-visibility
// enforcement. Absence is not evidence of enforcement: the assistant refuses unverifiable reads, and repeats this
// declaration check before accepting a global search or chat-list result for its independent per-row filter.
func (r *Registry) InboxVisibilityPreflight(name string) bool {
	c := r.Owner(name)
	return c != nil && c.Manifest().Has(CapInboxVisibility)
}

// ForAgents says whether the tool name is a connector's that the coding agents get too (Manifest.AgentTools).
func (r *Registry) ForAgents(name string) bool {
	c := r.Owner(name)
	return c != nil && c.Manifest().ForAgents(name)
}

// StatusOf is a connector's status: StateDisabled when the user switched it off; one without a status is always ok.
func StatusOf(ctx context.Context, c Connector) Status {
	if comparableConnector(c) {
		if _, off := switchedOff.Load(c); off {
			return Status{State: StateDisabled}
		}
	}
	// A proxy's status is always its own: it answers for a program while the program does not run.
	if a, ok := c.(Accounts); ok && (c.Manifest().Has(CapStatus) || c.Manifest().Proxy) {
		return a.Status(ctx)
	}
	return Status{State: StateOK}
}

// Tools are the read tools and the actions of every connector that is ok, in the order added.
func (r *Registry) Tools(ctx context.Context) []proto.Tool {
	return append(r.ToolsFor(ctx, true), r.ToolsFor(ctx, false)...)
}

// ToolsFor are the tools of the connectors that are ok that go to the agents too (agents), or only to the
// assistant (!agents), in the order added; not the unlisted ones (Manifest.Unlisted), which are called by name.
func (r *Registry) ToolsFor(ctx context.Context, agents bool) []proto.Tool {
	var out []proto.Tool
	for _, c := range r.All() {
		if StatusOf(ctx, c).State != StateOK {
			continue
		}
		m := c.Manifest()
		for _, t := range allTools(c) {
			// A tool without the connector's prefix would be dispatched to someone else.
			if strings.HasPrefix(t.Name, c.ID()+"_") && WorkspaceOperation(t.Name) == "" && m.ForAgents(t.Name) == agents && m.Listed(t.Name) {
				localized := prompts.LocalizeTool(prompts.MCPTool{Name: t.Name, Description: t.Description, InputSchema: t.InputSchema}, string(i18n.From(ctx)))
				t.Description, t.InputSchema = localized.Description, localized.InputSchema
				out = append(out, t)
			}
		}
	}
	return out
}

func has(tools []proto.Tool, name string) bool {
	return slices.ContainsFunc(tools, func(t proto.Tool) bool { return t.Name == name })
}

// ErrPrecheckFailed reports that a prepared connector write failed pre-execution validation
// (for example the connector was disabled/unavailable or a gate Deny rule now blocks it), so
// nothing was executed.
var ErrPrecheckFailed = errors.New("connector action pre-execution check failed")

// ErrAlreadyApplied reports that a prepared connector write was already executed once.
var ErrAlreadyApplied = errors.New("connector action was already applied")

// PayloadHash computes the canonical SHA-256 payload hash for a connector write action.
func PayloadHash(connectorID, action string, args json.RawMessage) string {
	target := visiblewrite.NewPayloadTarget(visiblewrite.ChannelGeneric, connectorID)
	return visiblewrite.CanonicalToolRawJSONPayloadHash(action, args, target)
}

// PreparedAction is a gated connector action ready for owner confirmation. Callers present
// Summary and Input on an approval card, then invoke Apply once on owner approval, Detach when
// the calling turn releases while the card stays pending, or Discard if the card ends without approval.
type PreparedAction struct {
	connectorID         string
	action              string
	summary             string
	preview             *proto.ApprovalMessagePreview
	outboundReviewState proto.OutboundReviewState
	cardTruncated       bool
	format              string
	input               json.RawMessage
	approvedPayloadHash string

	r         *Registry
	through   LetThrough
	batch     *batchOwner
	ownerOnly bool
	batchMu   sync.Mutex
	settled   bool
	applied   atomic.Bool
}

// ConnectorID returns the owning connector's ID.
func (p *PreparedAction) ConnectorID() string { return p.connectorID }

// Action returns the connector action tool name.
func (p *PreparedAction) Action() string { return p.action }

// Summary returns the card summary prepared by the connector and gate.
func (p *PreparedAction) Summary() string { return p.summary }

// Preview returns the optional canonical outbound message preview prepared by the connector.
func (p *PreparedAction) Preview() *proto.ApprovalMessagePreview { return p.preview }

// OutboundReviewState returns the server-resolved outbound review state of the prepared card.
func (p *PreparedAction) OutboundReviewState() proto.OutboundReviewState {
	return p.outboundReviewState
}

// CardTruncated reports whether the server card cap cut the prepared summary.
func (p *PreparedAction) CardTruncated() bool { return p.cardTruncated }

// Format returns how the card draws Summary: connectorwire.FormatMarkdown, or "" for literal text.
func (p *PreparedAction) Format() string { return p.format }

// Input returns a defensive copy of the exact JSON arguments approved by the card.
func (p *PreparedAction) Input() json.RawMessage { return slices.Clone(p.input) }

// ApprovedPayloadHash returns the canonical SHA-256 payload hash frozen at preparation time.
func (p *PreparedAction) ApprovedPayloadHash() string { return p.approvedPayloadHash }

// ThroughSummary returns the gate summary recorded in the sent ledger on apply.
func (p *PreparedAction) ThroughSummary() string { return p.through.Summary }

// OwnerOnly reports whether the gate requires explicit owner confirmation on the
// card (for example, a hub-guarded ledger write policy whose guard did not admit
// the calling conversation).
func (p *PreparedAction) OwnerOnly() bool { return p != nil && p.ownerOnly }

// IsLedgerAction reports whether name is currently offered by a connector whose
// manifest declares a hub-guarded ledger write policy for it.
func (r *Registry) IsLedgerAction(name string) bool {
	if r == nil {
		return false
	}
	c := r.Owner(name)
	if c == nil {
		return false
	}
	wp, ok := c.Manifest().WritePolicyFor(name)
	return ok && wp.Ledger != ""
}

type rejectLedgerOnApplyKey struct{}

// RejectLedgerIf marks ctx so ApplyApproved / ApplyApprovedVerified rejects actions whose
// current connector snapshot declares a hub-guarded ledger write policy.
func RejectLedgerIf(ctx context.Context, reject bool) context.Context {
	if !reject {
		return ctx
	}
	return context.WithValue(ctx, rejectLedgerOnApplyKey{}, true)
}

func rejectLedgerOnApply(ctx context.Context) bool {
	v, _ := ctx.Value(rejectLedgerOnApplyKey{}).(bool)
	return v
}

// Detach releases any concurrent calls waiting on an open batch card while keeping the card
// eligible to grant the batch once the owner later approves it.
func (p *PreparedAction) Detach() {
	if p == nil || p.batch == nil {
		return
	}
	p.batchMu.Lock()
	defer p.batchMu.Unlock()
	if p.settled {
		return
	}
	p.r.batches.detach(p.batch.key, p.batch.grant)
}

// Discard closes any open batch without granting it when the card ends without approval.
func (p *PreparedAction) Discard() {
	if p == nil || p.batch == nil {
		return
	}
	p.batchMu.Lock()
	defer p.batchMu.Unlock()
	if p.settled {
		return
	}
	p.settled = true
	p.r.batches.settle(p.batch.key, p.batch.grant, false, "", batchNow())
}

// Release clears any open batch without marking it user-declined when no
// confirmation card could be shown, so waiting sibling calls re-evaluate
// independently instead of inheriting a false decline.
func (p *PreparedAction) Release() {
	if p == nil || p.batch == nil {
		return
	}
	p.batchMu.Lock()
	defer p.batchMu.Unlock()
	if p.settled {
		return
	}
	p.settled = true
	p.r.batches.release(p.batch.key, p.batch.grant)
}

// Apply re-verifies connector availability and gate policy, settles any batch, executes the action
// at most once, and records the sent ledger entry on success.
func (p *PreparedAction) Apply(ctx context.Context, cardID string) (proto.ToolResult, error) {
	if p == nil || p.r == nil {
		return proto.TextResult("invalid prepared connector action", true), ErrPrecheckFailed
	}
	if !p.applied.CompareAndSwap(false, true) {
		return proto.TextResult(p.action+" was already applied", true), ErrAlreadyApplied
	}
	c := p.r.Owner(p.action)
	if c == nil || c.ID() != p.connectorID || !p.r.Enabled(c.ID()) || !permittedWriter(ctx, c, p.action) {
		p.Discard()
		res := proto.ErrorResult(proto.ToolErrorUnavailable, fmt.Sprintf("%s is not available", p.action), 0)
		return res, fmt.Errorf("%w: connector %s is unavailable or disabled", ErrPrecheckFailed, p.connectorID)
	}
	if st := StatusOf(ctx, c); st.State != StateOK {
		p.Discard()
		why := st.Error
		if why == "" {
			why = st.State
		}
		kind := proto.ToolErrorUnavailable
		if st.State == StateRateLimited {
			kind = proto.ToolErrorRateLimited
		}
		res := proto.ErrorResult(kind, fmt.Sprintf("%s is not available: %s", c.Name(), why), 0)
		return res, fmt.Errorf("%w: %s is not available: %s", ErrPrecheckFailed, c.Name(), why)
	}
	a, ok := As[Actions](c)
	if !ok || !has(a.Actions(), p.action) {
		p.Discard()
		res := proto.TextResult("unknown tool "+p.action, true)
		return res, fmt.Errorf("%w: unknown tool %s", ErrPrecheckFailed, p.action)
	}
	sentInput := slices.Clone(p.input)
	if d, rule, _ := decide(p.r.gateRules(), c.Manifest(), c.ID(), p.action, sentInput, false, gateCall{}); d == Deny {
		p.Discard()
		text := "The hub's rules (connector_gate) do not allow " + p.action + "."
		if rule == nil {
			field, _ := repeatedField(sentInput)
			text = repeatedText(p.action, field)
		}
		res := proto.ErrorResult(proto.ToolErrorDeclined, text, 0)
		return res, fmt.Errorf("%w: %s", ErrPrecheckFailed, text)
	}
	sentHash := PayloadHash(p.connectorID, p.action, sentInput)
	if err := visiblewrite.VerifyPayloadHash(p.approvedPayloadHash, sentHash); err != nil {
		p.Discard()
		res := proto.TextResult(p.action+" payload changed after approval: nothing was executed", true)
		return res, fmt.Errorf("%w: %w", ErrPrecheckFailed, err)
	}
	if p.batch != nil {
		p.batchMu.Lock()
		if !p.settled {
			p.settled = true
			p.r.batches.settle(p.batch.key, p.batch.grant, true, cardID, batchNow())
		}
		p.batchMu.Unlock()
	}
	done, err := Write(ctx, a, p.action, sentInput)
	if err == nil {
		p.r.recordSent(ctx, c.ID(), p.action, sentInput, done, p.through)
	}
	return result(done.Text, err), err
}

// ApplyApproved executes a previously prepared connector action after a manager
// restart from its persisted descriptor. It re-verifies connector presence,
// enabled state, status, action availability and Deny gate rules before running
// Write and recording the sent ledger entry.
func (r *Registry) ApplyApproved(ctx context.Context, connectorID, action string, args json.RawMessage, through LetThrough) (proto.ToolResult, error) {
	return r.applyApproved(ctx, connectorID, action, args, "", false, through)
}

// ApplyApprovedVerified executes a previously prepared connector action only when the canonical
// payload hash of args matches approvedPayloadHash (fail-closed).
func (r *Registry) ApplyApprovedVerified(ctx context.Context, connectorID, action string, args json.RawMessage, approvedPayloadHash string, through LetThrough) (proto.ToolResult, error) {
	return r.applyApproved(ctx, connectorID, action, args, approvedPayloadHash, true, through)
}

func (r *Registry) applyApproved(ctx context.Context, connectorID, action string, args json.RawMessage, approvedPayloadHash string, verifyHash bool, through LetThrough) (proto.ToolResult, error) {
	if r == nil {
		return proto.TextResult("connector registry is unavailable", true), ErrPrecheckFailed
	}
	frozenArgs := slices.Clone(args)
	if len(frozenArgs) == 0 {
		frozenArgs = json.RawMessage(`{}`)
	}
	c := r.Owner(action)
	if c == nil || c.ID() != connectorID || !r.Enabled(c.ID()) || !permittedWriter(ctx, c, action) {
		res := proto.ErrorResult(proto.ToolErrorUnavailable, fmt.Sprintf("%s is not available", action), 0)
		return res, fmt.Errorf("%w: connector %s is unavailable or disabled", ErrPrecheckFailed, connectorID)
	}
	if rejectLedgerOnApply(ctx) {
		if wp, ok := c.Manifest().WritePolicyFor(action); ok && wp.Ledger != "" {
			res := proto.TextResult(action+" requires owner confirmation", true)
			return res, fmt.Errorf("%w: owner confirmation is required for ledger action %s", ErrPrecheckFailed, action)
		}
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
		res := proto.ErrorResult(kind, fmt.Sprintf("%s is not available: %s", c.Name(), why), 0)
		return res, fmt.Errorf("%w: %s is not available: %s", ErrPrecheckFailed, c.Name(), why)
	}
	a, ok := As[Actions](c)
	if !ok || !has(a.Actions(), action) {
		res := proto.TextResult("unknown tool "+action, true)
		return res, fmt.Errorf("%w: unknown tool %s", ErrPrecheckFailed, action)
	}
	if d, rule, _ := decide(r.gateRules(), c.Manifest(), c.ID(), action, frozenArgs, false, gateCall{}); d == Deny {
		text := "The hub's rules (connector_gate) do not allow " + action + "."
		if rule == nil {
			field, _ := repeatedField(frozenArgs)
			text = repeatedText(action, field)
		}
		res := proto.ErrorResult(proto.ToolErrorDeclined, text, 0)
		return res, fmt.Errorf("%w: %s", ErrPrecheckFailed, text)
	}
	if verifyHash {
		sentHash := PayloadHash(connectorID, action, frozenArgs)
		if err := visiblewrite.VerifyPayloadHash(approvedPayloadHash, sentHash); err != nil {
			res := proto.TextResult(action+" payload changed after approval: nothing was executed", true)
			return res, fmt.Errorf("%w: %w", ErrPrecheckFailed, err)
		}
	}
	done, err := Write(ctx, a, action, frozenArgs)
	if err == nil {
		r.recordSent(ctx, c.ID(), action, frozenArgs, done, through)
	}
	return result(done.Text, err), err
}

// PrepareCall runs read tools and already-authorized writes (Allow rule, ledger guard, live batch,
// guarded auto-confirm) immediately, returning (nil, &result). When owner confirmation is required,
// it returns a PreparedAction without executing the write yet.
func (r *Registry) PrepareCall(ctx context.Context, name string, args json.RawMessage) (*PreparedAction, *proto.ToolResult) {
	c := r.Owner(name)
	source, chat, _, delegated := DelegatedReadOf(ctx, name)
	if delegated {
		if !DelegableRead(c, name) || source != "connector:"+c.ID() || chat != ChatProvider(c) || chat && !c.Manifest().Has(CapInboxVisibility) {
			res := proto.TextResult("Read access unavailable.", true)
			return nil, &res
		}
		if chat {
			ctx = connectorwire.WithGroupRead(ctx)
			args = bytes.TrimSpace(args)
		}
	}
	if c == nil || !permittedWriter(ctx, c, name) {
		res := proto.TextResult("unknown tool "+name, true)
		return nil, &res
	}
	if len(args) == 0 {
		args = json.RawMessage(`{}`)
	} else {
		args = slices.Clone(args)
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
		res := proto.ErrorResult(kind, fmt.Sprintf("%s is not available: %s", c.Name(), why), 0)
		return nil, &res
	}
	if t, ok := As[ReadTools](c); ok && WorkspaceOperation(name) == "" && has(t.Tools(), name) {
		if it, ok := t.(ImageTools); ok { // its answer may carry pictures for the model (#8484)
			a, err := it.CallImages(ctx, name, args)
			if err != nil {
				res := result(a.Text, err)
				return nil, &res
			}
			res := ToolResult(a)
			return nil, &res
		}
		res := result(t.Call(ctx, name, args))
		return nil, &res
	}
	if delegated {
		res := proto.TextResult("Read access unavailable.", true)
		return nil, &res
	}
	a, ok := As[Actions](c)
	if !ok || !has(a.Actions(), name) {
		res := proto.TextResult("unknown tool "+name, true)
		return nil, &res
	}
	plan := prepareGate(ctx, r.gateRules(), r.autoConfirmPolicies(), gatePolicy{ledger: r.ledger(), batches: &r.batches, autoAllowed: r.autoAllowedHook(), callerRoleAudit: r.callerRoleAuditHook()}, c, a, name, args, r.userRuleUsed())
	if plan.result != nil {
		return nil, plan.result
	}
	if plan.needsCard {
		frozenInput := slices.Clone(args)
		return &PreparedAction{
			connectorID:         c.ID(),
			action:              name,
			summary:             plan.summary,
			preview:             plan.preview,
			outboundReviewState: plan.outboundReviewState,
			cardTruncated:       plan.cardTruncated,
			format:              plan.format,
			input:               frozenInput,
			approvedPayloadHash: PayloadHash(c.ID(), name, frozenInput),
			r:                   r,
			through:             plan.through,
			batch:               plan.batch,
			ownerOnly:           plan.ownerOnly,
		}, nil
	}
	var done DoResult
	var err error
	if plan.autoConfirm != nil {
		if !plan.autoConfirm.ExpiresAt.After(autoConfirmNow()) {
			res := proto.TextResult("guarded auto-confirm credential expired before execution", true)
			return nil, &res
		}
		done, err = WriteWithApproval(ctx, a, name, args, *plan.autoConfirm)
	} else {
		done, err = Write(ctx, a, name, args)
	}
	if err == nil {
		r.recordSent(ctx, c.ID(), name, args, done, plan.through)
	}
	res := result(done.Text, err)
	return nil, &res
}

func (r *Registry) recordSent(ctx context.Context, connectorID, name string, args json.RawMessage, done DoResult, through LetThrough) {
	r.mu.RLock()
	sent := r.sent
	r.mu.RUnlock()
	if sent != nil {
		sent(ctx, Sent{At: time.Now(), Connector: connectorID, Action: name, Args: args, Text: writtenText(args), Result: done.Text,
			MessageRef: done.MessageRef, Through: through})
	}
}

// Call runs the tool name for the AI: a read tool right away, an action only when the gate lets it through — Allow
// runs it, Deny refuses, Confirm runs it once ask says the user allowed it on the phone.
func (r *Registry) Call(ctx context.Context, name string, args json.RawMessage, ask Ask) proto.ToolResult {
	return r.call(ctx, name, args, ask, true)
}

// Run runs the tool name the user themselves asked for (the app's reply box, sent by their own hand): no gate. The
// gate is there for what the AI writes; asking the user to allow what they just sent would be asking them twice.
func (r *Registry) Run(ctx context.Context, name string, args json.RawMessage) proto.ToolResult {
	if WorkspaceOperation(name) != "" {
		return proto.TextResult("unknown tool "+name, true)
	}
	return r.call(ctx, name, args, nil, false)
}

func (r *Registry) call(ctx context.Context, name string, args json.RawMessage, ask Ask, gated bool) proto.ToolResult {
	if gated {
		prep, immediate := r.PrepareCall(ctx, name, args)
		if immediate != nil {
			return *immediate
		}
		askCtx, told := withAskOutcome(ctx)
		askCtx, shown := withAskCard(askCtx)
		allowed := ask != nil && ask(askCtx, prep.Summary(), prep.Input())
		if !allowed {
			prep.Discard()
			if outcome := *told; ask != nil && outcome != "" && outcome != proto.OutcomeDeclined {
				// Nobody answered the card (TellAskOutcome): not the user's decline, and never told as one.
				return proto.ErrorResult(proto.ToolErrorUnanswered, prompts.RenderOutboundUnanswered(prompts.OutboundUnanswered{
					Outcome: outcome, Nothing: name + " did not run"}), 0)
			}
			return proto.ErrorResult(proto.ToolErrorDeclined, "The user declined "+name+".", 0)
		}
		res, _ := prep.Apply(ctx, *shown)
		return res
	}
	c := r.Owner(name)
	if c == nil {
		return proto.TextResult("unknown tool "+name, true)
	}
	if len(args) == 0 {
		args = json.RawMessage(`{}`)
	} else {
		args = slices.Clone(args)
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
		return proto.ErrorResult(kind, fmt.Sprintf("%s is not available: %s", c.Name(), why), 0)
	}
	if t, ok := As[ReadTools](c); ok && has(t.Tools(), name) {
		if it, ok := t.(ImageTools); ok { // its answer may carry pictures for the model (#8484)
			a, err := it.CallImages(ctx, name, args)
			if err != nil {
				return result(a.Text, err)
			}
			return ToolResult(a)
		}
		return result(t.Call(ctx, name, args))
	}
	a, ok := As[Actions](c)
	if !ok || !has(a.Actions(), name) {
		return proto.TextResult("unknown tool "+name, true)
	}
	done, err := Write(ctx, a, name, args)
	return result(done.Text, err)
}

// result is a tool's answer, or its error: a program's error with code rate_limited (serve.CodeRateLimited) is a
// rate limit, its data's retry_after how long it lasts.
func result(text string, err error) proto.ToolResult {
	if err == nil {
		return proto.TextResult(text, false)
	}
	if re := (*rpc.Error)(nil); errors.As(err, &re) && re.Code == proto.ToolErrorRateLimited {
		var data struct {
			RetryAfter float64 `json:"retry_after"`
		}
		_ = json.Unmarshal(re.Data, &data)
		return proto.ErrorResult(proto.ToolErrorRateLimited, err.Error(), int(math.Ceil(data.RetryAfter)))
	}
	return proto.TextResult(err.Error(), true)
}

// Connector configuration sources reported on Info.ConfigSource (GET /api/v1/connectors).
const (
	// ConfigSourceHubConfig is a hub-side connector configured in manager.json.
	ConfigSourceHubConfig = "hub_config"
	// ConfigSourceExtension is a connector managed through an extension's own settings UI.
	ConfigSourceExtension = "extension"
)

// Connector authentication modes reported on Info.AuthMode (GET /api/v1/connectors).
const (
	// AuthModeAccount indicates the connector has an account/sign-in authentication model.
	AuthModeAccount = "account"
	// AuthModeNone indicates the connector runs without account sign-in (for example public/read-only tools).
	AuthModeNone = "none"
)

// Info is one connector as GET /api/v1/connectors lists it.
type Info struct {
	ID            string     `json:"id"`
	Name          string     `json:"name"`
	Status        string     `json:"status"`
	Account       string     `json:"account,omitempty"`
	Via           string     `json:"via,omitempty"`
	Error         string     `json:"error,omitempty"`
	Guide         []string   `json:"guide,omitempty"`
	GuideURL      string     `json:"guide_url,omitempty"`
	MissingScopes []string   `json:"missing_scopes,omitempty"`
	LastSync      *time.Time `json:"last_sync,omitempty"`
	LastEvent     *time.Time `json:"last_event,omitempty"`
	Capabilities  []string   `json:"capabilities"`
	Hosts         []string   `json:"hosts,omitempty"`
	// Enabled: switched on (SetEnabled); off, Status is "disabled".
	Enabled bool `json:"enabled"`
	// Archive and Inbox: its feeds are on (SetFeed); only there when it has an archive, an inbox.
	Archive *bool `json:"archive,omitempty"`
	Inbox   *bool `json:"inbox,omitempty"`
	// Options are its own settings (Options), as it gives them.
	Options json.RawMessage `json:"options,omitempty"`
	// ConfigSource reports where this connector is configured ("hub_config" or "extension"). Omitted by older hubs.
	ConfigSource string `json:"config_source,omitempty"`
	// AuthMode reports whether this connector uses account sign-in ("account") or runs accountless ("none"). Omitted by older hubs.
	AuthMode   string                     `json:"auth_mode,omitempty"`
	SyncHealth []connectorwire.SyncHealth `json:"sync_health,omitempty"`
	// ExtensionID is the installed extension that hosts this connector, so a client lists it under that extension
	// instead of as a second row of its own. Omitted for built-in connectors and by older hubs.
	ExtensionID wireids.ExtensionID `json:"extension_id,omitempty"`
}

// MachineOnline tells every connector that depends on a computer that machine id just connected.
func (r *Registry) MachineOnline(id string) {
	for _, c := range r.All() {
		if m, ok := As[Machines](c); ok {
			m.MachineOnline(id)
		}
	}
}

// Infos lists every connector with its status and what it can do.
func (r *Registry) Infos(ctx context.Context) []Info {
	out := []Info{}
	for _, c := range r.All() {
		st := StatusOf(ctx, c)
		configSource, authMode := connectorMetadata(c, st)
		info := Info{ID: c.ID(), Name: DisplayName(ctx, c), Status: st.State, Account: st.Account, Via: st.Via, Error: st.Error, Guide: st.Guide, GuideURL: st.GuideURL, MissingScopes: st.MissingScopes,
			LastSync: when(st.LastSync), LastEvent: when(st.LastEvent), Capabilities: Capabilities(c), Enabled: r.Enabled(c.ID()),
			ConfigSource: configSource, AuthMode: authMode, SyncHealth: st.SyncHealth}
		if hosts := c.Manifest().Hosts; len(hosts) > 0 {
			info.Hosts = hosts
		}
		if o, ok := As[Options](c); ok {
			info.Options = o.Options()
		}
		if c.Manifest().Has(CapArchive) {
			info.Archive = new(r.Feeds(c.ID(), FeedArchive))
		}
		if m := c.Manifest(); m.Has(CapInbox) || m.InboxSwitch {
			info.Inbox = new(r.Feeds(c.ID(), FeedInbox))
		}
		out = append(out, info)
	}
	return out
}

// connectorMetadata derives baseline config_source and auth_mode for GET /api/v1/connectors.
// Callers with extension registry metadata (extmgr) refine these using the extension manifest.
func connectorMetadata(c Connector, st Status) (configSource, authMode string) {
	if ic, ok := c.(IdentifiedConnector); ok {
		if ident, has := ic.ExtensionIdentity(); has {
			if ident.Source == "hub.json" {
				configSource = ConfigSourceHubConfig
			} else {
				configSource = ConfigSourceExtension
			}
			if c.Manifest().Has(CapLogin) || strings.TrimSpace(st.Account) != "" || st.State == StateNotSignedIn {
				authMode = AuthModeAccount
			} else {
				authMode = AuthModeNone
			}
			return configSource, authMode
		}
	}
	if c.ID() == "imessage" {
		return ConfigSourceExtension, AuthModeNone
	}
	return ConfigSourceHubConfig, AuthModeAccount
}

func when(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

// Named is a connector whose display name follows the reader's language. ID and Name stay stable for logs and errors;
// what people read (the settings list, the switch, an Inbox item's source) comes from DisplayName.
type Named interface {
	DisplayName(ctx context.Context) string
}

// DisplayName is the connector's name for people reading in ctx's language: its own when it is Named, else Name.
func DisplayName(ctx context.Context, c Connector) string {
	if n, ok := c.(Named); ok {
		if name := n.DisplayName(ctx); name != "" {
			return name
		}
	}
	return c.Name()
}
