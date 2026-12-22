package approvaldurable

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// ErrSendFactStoreUnavailable is returned when the configured store cannot query send facts.
var ErrSendFactStoreUnavailable = errors.New("outbound send fact store is unavailable")

// ErrGroupBotReviewRequired means verification refused the send before a
// transport write, the refusal was recorded, and the claim was released.
var ErrGroupBotReviewRequired = errors.New("group bot unavailable before sending, owner review required")

const (
	sendFactNotifyBuffer    = 256
	defaultStaleSameBootAge = 5 * time.Minute
)

type sendFactCoordinator struct {
	mu                sync.RWMutex
	bootEpochOverride string
	stalePendingAge   time.Duration
	inFlight          map[int64]int
	nextSubID         uint64
	subs              map[uint64]func(SendFactEvent)
	queue             chan SendFactEvent
	workerOnce        sync.Once
}

type outboundAuditStore interface {
	RecordSentAsUser(context.Context, db.SentAsUser) (int64, error)
	SetSentAsUserOutcome(context.Context, int64, string) error
	ClaimSend(context.Context, string, string, string) (string, error)
	SettleSend(context.Context, string, string) error
}

type outboundAuditIntentStore interface {
	RecordSentAsUserIntent(context.Context, db.SentAsUser) (int64, bool, error)
}

type outboundAuditResultStore interface {
	SetSentAsUserResult(context.Context, int64, string, string) error
}

type outboundAuditSettlementStore interface {
	SetSentAsUserSettlement(context.Context, int64, string, string, string, map[string]string) error
}

type outboundAuditSettlementSeqStore interface {
	SetSentAsUserSettlementSeq(context.Context, int64, string, string, string, map[string]string) (int64, bool, error)
}

type interruptedSendStore interface {
	PendingSentAsUsers(context.Context, int) ([]db.SentAsUser, error)
	SetSentAsUserSettlementSeq(context.Context, int64, string, string, string, map[string]string) (int64, bool, error)
}

type pendingSendAfterStore interface {
	PendingSentAsUsersAfter(context.Context, int64, int) ([]db.SentAsUser, error)
}

type atomicReconcileSendStore interface {
	ReconcilePendingSentAsUser(context.Context, int64, string) (int64, bool, error)
}

type sentAsUserLookupStore interface {
	SentAsUserByID(context.Context, int64) (db.SentAsUser, bool, error)
}

type sendSendingToUnknownStore interface {
	SettleSendingToUnknown(context.Context, string) (bool, error)
}

type sendStateCheckStore interface {
	SendState(context.Context, string) (string, error)
	SettleSend(context.Context, string, string) error
}

type sendFactReadStore interface {
	QuerySendFacts(context.Context, db.SendFactQuery) ([]db.SentAsUser, error)
	SentAsUserWatermark(context.Context, db.SendFactQuery) (int64, error)
	CurrentSentAsUserSeq(context.Context) (int64, error)
}

var (
	_ outboundAuditStore              = (*db.DB)(nil)
	_ outboundAuditIntentStore        = (*db.DB)(nil)
	_ outboundAuditResultStore        = (*db.DB)(nil)
	_ outboundAuditSettlementStore    = (*db.DB)(nil)
	_ outboundAuditSettlementSeqStore = (*db.DB)(nil)
	_ interruptedSendStore            = (*db.DB)(nil)
	_ pendingSendAfterStore           = (*db.DB)(nil)
	_ atomicReconcileSendStore        = (*db.DB)(nil)
	_ sentAsUserLookupStore           = (*db.DB)(nil)
	_ sendSendingToUnknownStore       = (*db.DB)(nil)
	_ sendFactReadStore               = (*db.DB)(nil)
)

// BootEpoch returns this component's boot epoch token (overridable in tests,
// otherwise the process-wide outboundvoice.ProcessBootEpoch).
func (c *Component) BootEpoch() string {
	c.sendFacts.mu.RLock()
	override := c.sendFacts.bootEpochOverride
	c.sendFacts.mu.RUnlock()
	if override != "" {
		return override
	}
	return outboundvoice.ProcessBootEpoch()
}

// SetBootEpoch overrides this component's boot epoch (used in restart-reconciliation tests).
func (c *Component) SetBootEpoch(epoch string) {
	c.sendFacts.mu.Lock()
	c.sendFacts.bootEpochOverride = strings.TrimSpace(epoch)
	c.sendFacts.mu.Unlock()
}

func (c *Component) trackInFlight(rowID int64) func() {
	if rowID <= 0 {
		return func() {}
	}
	releaseGlobal := outboundvoice.TrackInFlightSend(rowID)
	c.sendFacts.mu.Lock()
	if c.sendFacts.inFlight == nil {
		c.sendFacts.inFlight = map[int64]int{}
	}
	c.sendFacts.inFlight[rowID]++
	c.sendFacts.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			c.sendFacts.mu.Lock()
			if n := c.sendFacts.inFlight[rowID]; n <= 1 {
				delete(c.sendFacts.inFlight, rowID)
			} else {
				c.sendFacts.inFlight[rowID] = n - 1
			}
			c.sendFacts.mu.Unlock()
			releaseGlobal()
		})
	}
}

func (c *Component) isInFlight(rowID int64) bool {
	if rowID <= 0 {
		return false
	}
	c.sendFacts.mu.RLock()
	_, local := c.sendFacts.inFlight[rowID]
	c.sendFacts.mu.RUnlock()
	return local || outboundvoice.IsSendInFlight(rowID)
}

// SendFactEvent is the non-blocking async notification payload emitted strictly after a send fact settles.
type SendFactEvent struct {
	rowID               int64
	settledSeq          int64
	eventID             connectorwire.OutboundEventID
	connector           string
	target              string
	resolvedTarget      string
	thread              string
	replyTo             string
	accountScope        string
	targetKind          connectorwire.TargetKind
	identity            connectorwire.OutboundIdentity
	originKind          connectorwire.SentOriginKind
	outcome             connectorwire.SendFactOutcome
	messageRef          string
	inboxItemID         string
	suggestionVersion   int
	logicalMachine      string
	logicalSession      string
	approvalID          string
	draftPayloadHash    string
	approvedPayloadHash string
	sentPayloadHash     string
	at                  time.Time
}

func (e SendFactEvent) RowID() int64                             { return e.rowID }
func (e SendFactEvent) SettledSeq() int64                        { return e.settledSeq }
func (e SendFactEvent) EventID() connectorwire.OutboundEventID   { return e.eventID }
func (e SendFactEvent) Connector() string                        { return e.connector }
func (e SendFactEvent) Target() string                           { return e.target }
func (e SendFactEvent) ResolvedTarget() string                   { return e.resolvedTarget }
func (e SendFactEvent) Thread() string                           { return e.thread }
func (e SendFactEvent) ReplyTo() string                          { return e.replyTo }
func (e SendFactEvent) AccountScope() string                     { return e.accountScope }
func (e SendFactEvent) TargetKind() connectorwire.TargetKind     { return e.targetKind }
func (e SendFactEvent) Identity() connectorwire.OutboundIdentity { return e.identity }
func (e SendFactEvent) OriginKind() connectorwire.SentOriginKind { return e.originKind }
func (e SendFactEvent) Outcome() connectorwire.SendFactOutcome   { return e.outcome }
func (e SendFactEvent) MessageRef() string                       { return e.messageRef }
func (e SendFactEvent) InboxItemID() string                      { return e.inboxItemID }
func (e SendFactEvent) SuggestionVersion() int                   { return e.suggestionVersion }
func (e SendFactEvent) LogicalConversation() (string, string) {
	return e.logicalMachine, e.logicalSession
}
func (e SendFactEvent) ApprovalID() string          { return e.approvalID }
func (e SendFactEvent) DraftPayloadHash() string    { return e.draftPayloadHash }
func (e SendFactEvent) ApprovedPayloadHash() string { return e.approvedPayloadHash }
func (e SendFactEvent) SentPayloadHash() string     { return e.sentPayloadHash }
func (e SendFactEvent) At() time.Time               { return e.at }
func (e SendFactEvent) Delivered() bool             { return e.outcome.Delivered() }

// ChatTargetKey returns the chat-level scoped TargetKey for e (empty thread).
func (e SendFactEvent) ChatTargetKey() TargetKey {
	return NewTargetKey(e.accountScope, e.targetKind, e.connector, cmp.Or(e.target, e.resolvedTarget), "")
}

// SendFactEventFromRow projects a settled SentAsUser row into a SendFactEvent.
func SendFactEventFromRow(row connectorwire.SentAsUser, settledSeq int64) SendFactEvent {
	fact := SendFactFromRow(row)
	seq := settledSeq
	if seq <= 0 {
		seq = fact.settledSeq
	}
	at := row.At
	if at.IsZero() {
		at = time.Now().UTC()
	}
	return SendFactEvent{
		rowID:               row.ID,
		settledSeq:          seq,
		eventID:             fact.eventID,
		connector:           row.Connector,
		target:              fact.target,
		resolvedTarget:      fact.resolvedTarget,
		thread:              fact.thread,
		replyTo:             fact.replyTo,
		accountScope:        fact.accountScope,
		targetKind:          fact.targetKind,
		identity:            fact.identity,
		originKind:          fact.originKind,
		outcome:             fact.outcome,
		messageRef:          row.MessageRef,
		inboxItemID:         fact.inboxItemID,
		suggestionVersion:   fact.suggestionVersion,
		logicalMachine:      fact.logicalMachine,
		logicalSession:      fact.logicalSession,
		approvalID:          fact.approvalID,
		draftPayloadHash:    fact.draftPayloadHash,
		approvedPayloadHash: fact.approvedPayloadHash,
		sentPayloadHash:     fact.sentPayloadHash,
		at:                  at,
	}
}

// SubscribeSendFacts registers an asynchronous subscriber invoked strictly after send fact settlement,
// outside any DB transaction, inbox mutex, or standing mutex. Call the returned func to unsubscribe.
func (c *Component) SubscribeSendFacts(fn func(SendFactEvent)) func() {
	if fn == nil {
		return func() {}
	}
	c.sendFacts.mu.Lock()
	if c.sendFacts.subs == nil {
		c.sendFacts.subs = map[uint64]func(SendFactEvent){}
	}
	c.sendFacts.nextSubID++
	id := c.sendFacts.nextSubID
	c.sendFacts.subs[id] = fn
	c.sendFacts.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			c.sendFacts.mu.Lock()
			delete(c.sendFacts.subs, id)
			c.sendFacts.mu.Unlock()
		})
	}
}

func (c *Component) ensureNotifyWorker() chan SendFactEvent {
	c.sendFacts.workerOnce.Do(func() {
		q := make(chan SendFactEvent, sendFactNotifyBuffer)
		c.sendFacts.mu.Lock()
		c.sendFacts.queue = q
		c.sendFacts.mu.Unlock()
		go c.runSendFactNotifier(q)
	})
	c.sendFacts.mu.RLock()
	q := c.sendFacts.queue
	c.sendFacts.mu.RUnlock()
	return q
}

func (c *Component) runSendFactNotifier(q <-chan SendFactEvent) {
	var done <-chan struct{}
	if c.host != nil {
		if runCtx := c.host.RunCtx(); runCtx != nil {
			done = runCtx.Done()
		}
	}
	for {
		var ev SendFactEvent
		select {
		case <-done:
			return
		case ev = <-q:
		}
		c.sendFacts.mu.RLock()
		if len(c.sendFacts.subs) == 0 {
			c.sendFacts.mu.RUnlock()
			continue
		}
		ids := make([]uint64, 0, len(c.sendFacts.subs))
		for id := range c.sendFacts.subs {
			ids = append(ids, id)
		}
		slices.Sort(ids)
		callbacks := make([]func(SendFactEvent), 0, len(ids))
		for _, id := range ids {
			callbacks = append(callbacks, c.sendFacts.subs[id])
		}
		c.sendFacts.mu.RUnlock()
		for _, cb := range callbacks {
			c.invokeSendFactSubscriber(cb, ev)
		}
	}
}

func (c *Component) invokeSendFactSubscriber(cb func(SendFactEvent), ev SendFactEvent) {
	defer func() {
		if r := recover(); r != nil {
			c.host.Logf("send fact subscriber panic (row=%d seq=%d): %T", ev.rowID, ev.settledSeq, r)
		}
	}()
	cb(ev)
}

// NotifySendFact enqueues ev on the component's bounded ordered async notifier without blocking.
// If no subscribers are registered it returns immediately; if the queue is saturated it drops and logs.
func (c *Component) NotifySendFact(ev SendFactEvent) {
	if c.host != nil {
		if runCtx := c.host.RunCtx(); runCtx != nil && runCtx.Err() != nil {
			return
		}
	}
	c.sendFacts.mu.RLock()
	hasSubs := len(c.sendFacts.subs) > 0
	c.sendFacts.mu.RUnlock()
	if !hasSubs {
		return
	}
	q := c.ensureNotifyWorker()
	select {
	case q <- ev:
	default:
		c.host.Logf("send fact notifier queue full; dropping event row=%d seq=%d", ev.rowID, ev.settledSeq)
	}
}

// NotifySentRow converts a settled SentAsUser row and dispatches an async non-blocking SendFactEvent.
func (c *Component) NotifySentRow(row connectorwire.SentAsUser, settledSeq int64) {
	c.NotifySendFact(SendFactEventFromRow(row, settledSeq))
}

// SendFact is an authoritative read view over one sent_as_user row.
type SendFact struct {
	row                 connectorwire.SentAsUser
	settledSeq          int64
	outcome             connectorwire.SendFactOutcome
	eventID             connectorwire.OutboundEventID
	target              string
	resolvedTarget      string
	thread              string
	replyTo             string
	accountScope        string
	targetKind          connectorwire.TargetKind
	identity            connectorwire.OutboundIdentity
	originKind          connectorwire.SentOriginKind
	inboxItemID         string
	suggestionVersion   int
	logicalMachine      string
	logicalSession      string
	approvalID          string
	draftPayloadHash    string
	approvedPayloadHash string
	sentPayloadHash     string
}

func (f SendFact) ID() int64                                { return f.row.ID }
func (f SendFact) Row() connectorwire.SentAsUser            { return f.row }
func (f SendFact) SettledSeq() int64                        { return f.settledSeq }
func (f SendFact) Outcome() connectorwire.SendFactOutcome   { return f.outcome }
func (f SendFact) EventID() connectorwire.OutboundEventID   { return f.eventID }
func (f SendFact) Connector() string                        { return f.row.Connector }
func (f SendFact) MessageRef() string                       { return f.row.MessageRef }
func (f SendFact) Text() string                             { return f.row.Text }
func (f SendFact) Target() string                           { return f.target }
func (f SendFact) ResolvedTarget() string                   { return f.resolvedTarget }
func (f SendFact) Thread() string                           { return f.thread }
func (f SendFact) ReplyTo() string                          { return f.replyTo }
func (f SendFact) AccountScope() string                     { return f.accountScope }
func (f SendFact) TargetKind() connectorwire.TargetKind     { return f.targetKind }
func (f SendFact) Identity() connectorwire.OutboundIdentity { return f.identity }
func (f SendFact) OriginKind() connectorwire.SentOriginKind { return f.originKind }
func (f SendFact) InboxItemID() string                      { return f.inboxItemID }
func (f SendFact) SuggestionVersion() int                   { return f.suggestionVersion }
func (f SendFact) LogicalConversation() (string, string)    { return f.logicalMachine, f.logicalSession }
func (f SendFact) ApprovalID() string                       { return f.approvalID }
func (f SendFact) DraftPayloadHash() string                 { return f.draftPayloadHash }
func (f SendFact) ApprovedPayloadHash() string              { return f.approvedPayloadHash }
func (f SendFact) SentPayloadHash() string                  { return f.sentPayloadHash }
func (f SendFact) Delivered() bool                          { return f.outcome.Delivered() }
func (f SendFact) RecalledAt() *time.Time                   { return f.row.RecalledAt }
func (f SendFact) At() time.Time                            { return f.row.At }

// ChatTargetKey returns the chat-level scoped TargetKey for f (empty thread).
func (f SendFact) ChatTargetKey() TargetKey {
	return NewTargetKey(f.accountScope, f.targetKind, f.row.Connector, cmp.Or(f.target, f.resolvedTarget), "")
}

// SendFactFromRow extracts structured send fact metadata from a SentAsUser ledger row.
func SendFactFromRow(row connectorwire.SentAsUser) SendFact {
	seq := row.SettledSeq
	if seq <= 0 {
		seq = row.ID
	}
	var lt struct {
		Outcome             string `json:"outcome"`
		EventID             string `json:"outbound_event_id"`
		InboxItemID         string `json:"inbox_item_id"`
		SuggestionVersion   any    `json:"suggestion_version"`
		InteractionID       string `json:"interaction_id"`
		AuthorizationID     string `json:"authorization_id"`
		ID                  string `json:"id"`
		DraftPayloadHash    string `json:"draft_payload_hash"`
		ApprovedPayloadHash string `json:"approved_payload_hash"`
		SentPayloadHash     string `json:"sent_payload_hash"`
	}
	if len(row.LetThrough) > 0 {
		_ = json.Unmarshal(row.LetThrough, &lt)
	}
	outcome := parseSendFactOutcome(lt.Outcome)
	if outcome == connectorwire.SendFactOutcomePending && row.SettledSeq <= 0 {
		seq = 0
	}
	eventID := row.OutboundEventID.Normalize()
	if eventID == "" {
		eventID = connectorwire.OutboundEventID(lt.EventID).Normalize()
	}
	var tgt struct {
		Chat           string `json:"chat"`
		Conversation   string `json:"conversation"`
		ResolvedTarget string `json:"resolved_target"`
		Thread         string `json:"thread"`
		ThreadID       string `json:"thread_id"`
		ReplyTo        string `json:"reply_to"`
		ReplyInThread  any    `json:"reply_in_thread"`
		AccountScope   string `json:"account_scope"`
		AccountID      string `json:"account_id"`
		Account        string `json:"account"`
		TargetKind     string `json:"target_kind"`
		ChatScope      string `json:"chat_scope"`
		Ref            string `json:"ref"`
	}
	if len(row.Target) > 0 {
		_ = json.Unmarshal(row.Target, &tgt)
	}
	target := firstNonEmpty(tgt.Chat, tgt.Conversation, tgt.Ref, tgt.Thread)
	accountScope := cmp.Or(firstNonEmpty(tgt.AccountScope, tgt.AccountID, tgt.Account), "default")
	// Only extract genuine thread scope (explicit thread_id or reply_in_thread=true + reply_to);
	// never project chat-level wrapper keys (tgt.Thread like "chat:..." or "conn:chat:...") into Thread().
	thread := strings.TrimSpace(tgt.ThreadID)
	if thread == "" && parseJSONBool(tgt.ReplyInThread) {
		thread = strings.TrimSpace(tgt.ReplyTo)
	}
	kind := connectorwire.TargetKind(strings.TrimSpace(tgt.TargetKind))
	if !kind.Valid() {
		if derived, ok := connectorwire.TargetKindFromChatScope(connectorwire.OutboundChatScope(strings.TrimSpace(tgt.ChatScope))); ok {
			kind = derived
		} else {
			kind = ""
		}
	}
	var orig struct {
		MachineID string `json:"machine_id"`
		SessionID string `json:"session_id"`
	}
	if len(row.Origin) > 0 {
		_ = json.Unmarshal(row.Origin, &orig)
	}
	identity := connectorwire.OutboundIdentityUser
	if outboundvoice.IsBotIdentitySend(row) {
		identity = connectorwire.OutboundIdentityBot
	}
	var originKind connectorwire.SentOriginKind
	if row.OriginKind.Valid() {
		originKind = row.OriginKind
	}
	suggVer := parseJSONInt(lt.SuggestionVersion)
	return SendFact{
		row:                 row,
		settledSeq:          seq,
		outcome:             outcome,
		eventID:             eventID,
		target:              target,
		resolvedTarget:      strings.TrimSpace(tgt.ResolvedTarget),
		thread:              thread,
		replyTo:             strings.TrimSpace(tgt.ReplyTo),
		accountScope:        accountScope,
		targetKind:          kind,
		identity:            identity,
		originKind:          originKind,
		inboxItemID:         strings.TrimSpace(lt.InboxItemID),
		suggestionVersion:   suggVer,
		logicalMachine:      strings.TrimSpace(orig.MachineID),
		logicalSession:      strings.TrimSpace(orig.SessionID),
		approvalID:          firstNonEmpty(lt.InteractionID, lt.AuthorizationID, lt.ID),
		draftPayloadHash:    strings.TrimSpace(lt.DraftPayloadHash),
		approvedPayloadHash: strings.TrimSpace(lt.ApprovedPayloadHash),
		sentPayloadHash:     strings.TrimSpace(lt.SentPayloadHash),
	}
}

func parseSendFactOutcome(raw string) connectorwire.SendFactOutcome {
	s := strings.ToLower(strings.TrimSpace(raw))
	switch s {
	case "", "sent":
		return connectorwire.SendFactOutcomeSent
	case "already_delivered":
		return connectorwire.SendFactOutcomeAlreadyDelivered
	case "pending":
		return connectorwire.SendFactOutcomePending
	case "outcome_unknown", "failed_or_unknown", "unknown":
		return connectorwire.SendFactOutcomeOutcomeUnknown
	case "refused":
		return connectorwire.SendFactOutcomeRefused
	case "unavailable":
		return connectorwire.SendFactOutcomeUnavailable
	default:
		return connectorwire.SendFactOutcomeOutcomeUnknown
	}
}

func parseJSONInt(v any) int {
	switch x := v.(type) {
	case float64:
		return int(x)
	case int:
		return x
	case string:
		n, _ := strconv.Atoi(strings.TrimSpace(x))
		return n
	default:
		return 0
	}
}

func parseJSONBool(v any) bool {
	switch x := v.(type) {
	case bool:
		return x
	case string:
		s := strings.ToLower(strings.TrimSpace(x))
		return s == "true" || s == "1"
	case float64:
		return x != 0
	default:
		return false
	}
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

// SendFactQuery specifies an authoritative read over sent_as_user with optional trusted alias expansion.
type SendFactQuery struct {
	target             TargetKey
	hasTarget          bool
	expandAliases      bool
	includeChatAliases bool
	since              time.Time
	until              time.Time
	afterSettledSeq    int64
	afterRowID         int64
	deliveredOnly      bool
	includePending     bool
	excludeRecalled    bool
	newestFirst        bool
	limit              int
}

// NewSendFactQuery constructs a SendFactQuery scoped to target (expanding trusted scoped aliases by default).
func NewSendFactQuery(target TargetKey) SendFactQuery {
	return SendFactQuery{
		target:        target,
		hasTarget:     true,
		expandAliases: true,
	}
}

// NewGlobalSendFactQuery constructs an unscoped SendFactQuery (for example after a global settled_seq).
func NewGlobalSendFactQuery() SendFactQuery {
	return SendFactQuery{}
}

func (q SendFactQuery) WithExpandAliases(v bool) SendFactQuery { q.expandAliases = v; return q }
func (q SendFactQuery) WithIncludeChatAliases(v bool) SendFactQuery {
	q.includeChatAliases = v
	return q
}
func (q SendFactQuery) WithWindow(since, until time.Time) SendFactQuery {
	q.since, q.until = since, until
	return q
}
func (q SendFactQuery) WithAfterSettledSeq(seq int64) SendFactQuery {
	q.afterSettledSeq = seq
	q.afterRowID = 0
	return q
}
func (q SendFactQuery) WithAfterCursor(seq, rowID int64) SendFactQuery {
	q.afterSettledSeq = seq
	q.afterRowID = rowID
	return q
}
func (q SendFactQuery) WithDeliveredOnly(v bool) SendFactQuery   { q.deliveredOnly = v; return q }
func (q SendFactQuery) WithIncludePending(v bool) SendFactQuery  { q.includePending = v; return q }
func (q SendFactQuery) WithExcludeRecalled(v bool) SendFactQuery { q.excludeRecalled = v; return q }
func (q SendFactQuery) WithNewestFirst(v bool) SendFactQuery     { q.newestFirst = v; return q }
func (q SendFactQuery) WithLimit(limit int) SendFactQuery        { q.limit = limit; return q }

func (c *Component) buildDBSendFactQuery(ctx context.Context, q SendFactQuery) (db.SendFactQuery, error) {
	dbq, _, err := c.buildDBSendFactQueryWithPeers(ctx, q)
	return dbq, err
}

func (c *Component) buildDBSendFactQueryWithPeers(ctx context.Context, q SendFactQuery) (db.SendFactQuery, []TargetKey, error) {
	dbq := db.SendFactQuery{
		Since:           q.since,
		Until:           q.until,
		AfterSettledSeq: q.afterSettledSeq,
		AfterRowID:      q.afterRowID,
		DeliveredOnly:   q.deliveredOnly,
		IncludePending:  q.includePending,
		ExcludeRecalled: q.excludeRecalled,
		NewestFirst:     q.newestFirst,
		Limit:           q.limit,
	}
	if !q.hasTarget {
		return dbq, nil, nil
	}
	if !q.target.Valid() {
		return db.SendFactQuery{}, nil, ErrInvalidTargetAlias
	}
	dbq.AccountScope = q.target.accountScope
	dbq.TargetKind = q.target.kind

	var keys []TargetKey
	if q.expandAliases {
		expanded, err := c.ExpandTargetAliasesSymmetric(ctx, q.target)
		if err != nil {
			return db.SendFactQuery{}, nil, err
		}
		keys = append(keys, expanded...)
		if q.target.IsThreadScoped() && q.includeChatAliases {
			chatExpanded, err := c.ExpandTargetAliasesSymmetric(ctx, q.target.ChatOnly())
			if err != nil {
				return db.SendFactQuery{}, nil, err
			}
			for _, ck := range chatExpanded {
				if !slices.Contains(keys, ck) {
					keys = append(keys, ck)
				}
			}
		}
	} else {
		keys = append(keys, q.target)
		if q.target.IsThreadScoped() && q.includeChatAliases {
			keys = append(keys, q.target.ChatOnly())
		}
	}
	dbq.Targets = make([]db.SendFactTargetFilter, 0, len(keys))
	for _, k := range keys {
		targetAcct := ""
		if k.accountScope != q.target.accountScope {
			targetAcct = k.accountScope
		}
		dbq.Targets = append(dbq.Targets, db.SendFactTargetFilter{
			Connector:           k.connector,
			Target:              k.target,
			Thread:              k.thread,
			AccountScope:        targetAcct,
			AllowDefaultAccount: k.accountScope == "default" || (targetAcct == "" && k.connector != q.target.connector && q.target.accountScope != "default"),
		})
	}
	return dbq, keys, nil
}

// QuerySendFacts executes an authoritative Postgres query over sent_as_user,
// expanding trusted scoped aliases within the same (account_scope, target_kind).
func (c *Component) QuerySendFacts(ctx context.Context, q SendFactQuery) ([]SendFact, error) {
	st, ok := c.host.Store().(sendFactReadStore)
	if !ok {
		return nil, ErrSendFactStoreUnavailable
	}
	dbq, err := c.buildDBSendFactQuery(ctx, q)
	if err != nil {
		return nil, err
	}
	rows, err := st.QuerySendFacts(ctx, dbq)
	if err != nil {
		return nil, err
	}
	out := make([]SendFact, len(rows))
	for i, row := range rows {
		out[i] = SendFactFromRow(row)
	}
	return out, nil
}

// TargetWatermark returns the authoritative max(COALESCE(settled_seq, id)) across delivered sends
// matching target (expanding trusted scoped aliases within the same (account_scope, target_kind)).
// When target is thread-scoped and includeChatAliases is false, thread isolation is strictly preserved.
func (c *Component) TargetWatermark(ctx context.Context, target TargetKey, includeChatAliases bool) (int64, error) {
	if !target.Valid() {
		return 0, ErrInvalidTargetAlias
	}
	st, ok := c.host.Store().(sendFactReadStore)
	if !ok {
		return 0, ErrSendFactStoreUnavailable
	}
	dbq, err := c.buildDBSendFactQuery(ctx, NewSendFactQuery(target).WithIncludeChatAliases(includeChatAliases).WithDeliveredOnly(true))
	if err != nil {
		return 0, err
	}
	return st.SentAsUserWatermark(ctx, dbq)
}

// CurrentGlobalSeq returns the authoritative global monotonic send fact sequence watermark
// for PR 6's draft.seq snapshotting.
func (c *Component) CurrentGlobalSeq(ctx context.Context) (int64, error) {
	st, ok := c.host.Store().(sendFactReadStore)
	if !ok {
		return 0, ErrSendFactStoreUnavailable
	}
	return st.CurrentSentAsUserSeq(ctx)
}

// ReconcileInterruptedSends transitions dangling prior-boot 'pending' sent_as_user rows
// (as well as stale same-boot non-in-flight pending rows older than defaultStaleSameBootAge)
// to 'outcome_unknown' (allocating strictly monotonic settled_seq) and moves any associated
// 'sending' sent_messages claim to 'unknown' atomically when supported. Skips rows actively
// owned in-flight. Safe and 100% idempotent on re-run.
func (c *Component) ReconcileInterruptedSends(ctx context.Context) {
	st, ok := c.host.Store().(interruptedSendStore)
	if !ok {
		return
	}
	curEpoch := c.BootEpoch()
	c.sendFacts.mu.RLock()
	staleAge := c.sendFacts.stalePendingAge
	c.sendFacts.mu.RUnlock()
	if staleAge <= 0 {
		staleAge = defaultStaleSameBootAge
	}
	now := time.Now()
	const batchLimit = 500
	var afterID int64
	afterStore, hasCursor := c.host.Store().(pendingSendAfterStore)
	atomicStore, hasAtomic := c.host.Store().(atomicReconcileSendStore)
	for range 100 {
		readCtx, cancel := context.WithTimeout(ctx, c.host.HistoryTimeout())
		var (
			rows []db.SentAsUser
			err  error
		)
		if hasCursor {
			rows, err = afterStore.PendingSentAsUsersAfter(readCtx, afterID, batchLimit)
		} else {
			rows, err = st.PendingSentAsUsers(readCtx, batchLimit)
		}
		cancel()
		if err != nil {
			c.host.Logf("reconcile interrupted sends: read pending rows: %v", err)
			return
		}
		if len(rows) == 0 {
			return
		}
		progressed := false
		for _, row := range rows {
			if row.ID > afterID {
				afterID = row.ID
			}
			if c.isInFlight(row.ID) {
				continue
			}
			var lt struct {
				BootEpoch string `json:"boot_epoch"`
				ClaimKey  string `json:"claim_key"`
			}
			if len(row.LetThrough) > 0 {
				_ = json.Unmarshal(row.LetThrough, &lt)
			}
			if strings.TrimSpace(lt.BootEpoch) == curEpoch {
				if row.At.IsZero() || now.Sub(row.At) <= staleAge {
					continue
				}
			}
			claimKey := strings.TrimSpace(lt.ClaimKey)
			writeCtx, wCancel := context.WithTimeout(context.WithoutCancel(ctx), c.host.HistoryTimeout())
			var (
				seq          int64
				transitioned bool
				finErr       error
			)
			if hasAtomic {
				seq, transitioned, finErr = atomicStore.ReconcilePendingSentAsUser(writeCtx, row.ID, claimKey)
			} else {
				// Non-atomic fallback: settle sent_messages (sending -> unknown) BEFORE
				// settling sent_as_user so a crash mid-recovery leaves sent_as_user pending
				// and self-heals on retry without stranding sent_messages in 'sending'.
				if claimKey != "" {
					if su, ok := c.host.Store().(sendSendingToUnknownStore); ok {
						if _, claimErr := su.SettleSendingToUnknown(writeCtx, claimKey); claimErr != nil {
							wCancel()
							c.host.Logf("reconcile interrupted send %d claim %s: %v", row.ID, claimKey, claimErr)
							continue
						}
					} else if sc, ok := c.host.Store().(sendStateCheckStore); ok {
						if state, sErr := sc.SendState(writeCtx, claimKey); sErr == nil && state == db.SendStateSending {
							if claimErr := sc.SettleSend(writeCtx, claimKey, db.SendStateUnknown); claimErr != nil {
								wCancel()
								c.host.Logf("reconcile interrupted send %d claim %s: %v", row.ID, claimKey, claimErr)
								continue
							}
						}
					}
				}
				seq, transitioned, finErr = st.SetSentAsUserSettlementSeq(writeCtx, row.ID, string(connectorwire.SendFactOutcomeOutcomeUnknown), "", "", nil)
			}
			wCancel()
			if finErr != nil {
				c.host.Logf("reconcile interrupted send %d: %v", row.ID, finErr)
				continue
			}
			if transitioned {
				progressed = true
				row.SettledSeq = seq
				row.LetThrough = setLetThroughOutcomeJSON(row.LetThrough, string(connectorwire.SendFactOutcomeOutcomeUnknown))
				c.NotifySentRow(row, seq)
			}
		}
		if len(rows) < batchLimit || (!hasCursor && !progressed) {
			return
		}
	}
}

// AuditedSendSettlement is the transport outcome returned by the send closure passed to ExecuteAuditedSend.
type AuditedSendSettlement struct {
	already          bool
	messageRef       string
	recallAction     string
	target           map[string]string
	auditOutcome     string
	releaseSendClaim bool
}

// NewAuditedSendSettlement constructs an AuditedSendSettlement value.
func NewAuditedSendSettlement(already bool, messageRef, recallAction string, target map[string]string, auditOutcome string, releaseSendClaim bool) AuditedSendSettlement {
	return AuditedSendSettlement{
		already:          already,
		messageRef:       messageRef,
		recallAction:     recallAction,
		target:           target,
		auditOutcome:     auditOutcome,
		releaseSendClaim: releaseSendClaim,
	}
}

func (s AuditedSendSettlement) Already() bool             { return s.already }
func (s AuditedSendSettlement) MessageRef() string        { return s.messageRef }
func (s AuditedSendSettlement) RecallAction() string      { return s.recallAction }
func (s AuditedSendSettlement) Target() map[string]string { return s.target }
func (s AuditedSendSettlement) AuditOutcome() string      { return s.auditOutcome }
func (s AuditedSendSettlement) ReleaseSendClaim() bool    { return s.releaseSendClaim }

// AuditedSendRequest holds all write-ahead provenance, scoping, and hook fields for ExecuteAuditedSend.
type AuditedSendRequest struct {
	source                string
	target                string
	text                  string
	summary               string
	sendID                string
	maxTextBytes          int
	metaSource            any
	eventID               string
	approvalID            string
	kind                  string
	surface               string
	scenario              string
	identity              string
	machine               string
	session               string
	thread                string
	editedFrom            string
	selectedSender        string
	decision              string
	todo                  string
	replyTo               string
	recipient             string
	draft                 string
	accountScope          string
	targetKind            connectorwire.TargetKind
	resolvedTarget        string
	inboxItemID           string
	suggestionVersion     int
	replyInThread         bool
	originKind            connectorwire.SentOriginKind
	voiceTier             connectorwire.VoiceTier
	lintReport            *proto.VoiceLintReport
	editReason            proto.VoiceLintEditReason
	toneCard              proto.ToneCardRef
	draftPayloadHash      string
	approvedPayloadHash   string
	sentPayloadHash       string
	unresolvedEntityCount int
	onPreSend             func(outboundvoice.AuditedRowMeta)
	onSettled             func(meta outboundvoice.AuditedRowMeta, ref string, already bool, sendErr error)
	errAuditUnrecorded    error
	errAlreadyAttempted   error
	unknownUserDirectErr  func() error
}

// NewAuditedSendRequest constructs a base AuditedSendRequest.
func NewAuditedSendRequest(source, target, text, summary, sendID string, maxTextBytes int, metaSource any) AuditedSendRequest {
	return AuditedSendRequest{
		source:       source,
		target:       target,
		text:         text,
		summary:      summary,
		sendID:       sendID,
		maxTextBytes: maxTextBytes,
		metaSource:   metaSource,
	}
}

func (r AuditedSendRequest) WithApproval(eventID, id, kind, surface, scenario, identity, machine, session, thread, editedFrom, selectedSender, decision, todo, replyTo, recipient, draft string, replyInThread bool) AuditedSendRequest {
	r.eventID, r.approvalID, r.kind, r.surface, r.scenario = eventID, id, kind, surface, scenario
	r.identity, r.machine, r.session, r.thread = identity, machine, session, thread
	r.editedFrom, r.selectedSender, r.decision, r.todo = editedFrom, selectedSender, decision, todo
	r.replyTo, r.recipient, r.draft, r.replyInThread = replyTo, recipient, draft, replyInThread
	return r
}

func (r AuditedSendRequest) WithScope(accountScope string, targetKind connectorwire.TargetKind, resolvedTarget, inboxItemID string, suggestionVersion int) AuditedSendRequest {
	r.accountScope = strings.TrimSpace(accountScope)
	r.targetKind = targetKind
	r.resolvedTarget = strings.TrimSpace(resolvedTarget)
	r.inboxItemID = strings.TrimSpace(inboxItemID)
	r.suggestionVersion = suggestionVersion
	return r
}

func (r AuditedSendRequest) WithVoice(originKind connectorwire.SentOriginKind, voiceTier connectorwire.VoiceTier, lintReport *proto.VoiceLintReport, editReason proto.VoiceLintEditReason, toneCard proto.ToneCardRef, draftHash, approvedHash, sentHash string, unresolvedEntities int) AuditedSendRequest {
	r.originKind, r.voiceTier, r.lintReport, r.editReason, r.toneCard = originKind, voiceTier, lintReport, editReason, toneCard
	r.draftPayloadHash, r.approvedPayloadHash, r.sentPayloadHash, r.unresolvedEntityCount = draftHash, approvedHash, sentHash, unresolvedEntities
	return r
}

func (r AuditedSendRequest) WithHooks(onPreSend func(outboundvoice.AuditedRowMeta), onSettled func(outboundvoice.AuditedRowMeta, string, bool, error), errAuditUnrecorded, errAlreadyAttempted error, unknownUserDirectErr func() error) AuditedSendRequest {
	r.onPreSend = onPreSend
	r.onSettled = onSettled
	r.errAuditUnrecorded = errAuditUnrecorded
	r.errAlreadyAttempted = errAlreadyAttempted
	r.unknownUserDirectErr = unknownUserDirectErr
	return r
}

// ExecuteAuditedSend persists a durable write-ahead intent in sent_as_user before
// contacting transport, tracks live in-flight ownership against startup crash
// reconciliation, settles the row atomically with strictly monotonic settled_seq,
// and emits a post-commit non-blocking SendFactEvent notification.
func (c *Component) ExecuteAuditedSend(
	ctx context.Context,
	req AuditedSendRequest,
	send func(eventID string) (AuditedSendSettlement, error),
) (bool, error) {
	st, ok := c.host.Store().(outboundAuditStore)
	if !ok {
		return false, req.errAuditUnrecorded
	}
	attempt := "outbound-audit:" + req.sendID
	if req.kind == "user_direct" {
		// Share the exact sent_messages claim namespace with extmgr.sendInboxOnce
		// so direct /reply retries switching between selected_sender=="" and
		// selected_sender!="" cannot double-send after an uncertain outcome.
		attempt = "inbox:" + req.sendID
	}
	state, err := st.ClaimSend(ctx, attempt, req.machine, req.session)
	if err != nil {
		return false, fmt.Errorf("%w: claim attempt: %w", req.errAuditUnrecorded, err)
	}
	if state != "" {
		if req.kind == "user_direct" {
			if state == db.SendStateDelivered {
				return true, nil
			}
			return false, req.unknownUserDirectErr()
		}
		return false, req.errAlreadyAttempted
	}

	row, auditMeta := outboundvoice.BuildAuditedSentRow(
		req.source, req.target, req.text, req.summary, req.maxTextBytes, req.metaSource,
		req.eventID, req.approvalID, req.kind, req.surface, req.scenario, req.identity,
		req.machine, req.session, req.thread, req.editedFrom, req.selectedSender,
		req.decision, req.todo, req.replyTo, req.recipient, req.draft, req.replyInThread,
		req.originKind, req.voiceTier, req.lintReport, req.editReason, req.toneCard,
		req.draftPayloadHash, req.approvedPayloadHash, req.sentPayloadHash, req.unresolvedEntityCount,
	)
	eventID := auditMeta.EventID()
	row.At = time.Now()
	row.OutboundEventID = connectorwire.OutboundEventID(eventID)
	row.Target = enrichJSONObject(row.Target, func(m map[string]any) {
		if req.accountScope != "" {
			m["account_scope"] = req.accountScope
		} else if existing, _ := m["account_scope"].(string); strings.TrimSpace(existing) == "" {
			m["account_scope"] = "default"
		}
		if req.targetKind.Valid() {
			m["target_kind"] = string(req.targetKind)
		}
		if req.resolvedTarget != "" {
			m["resolved_target"] = req.resolvedTarget
		}
		if req.replyInThread && strings.TrimSpace(req.replyTo) != "" {
			m["thread_id"] = strings.TrimSpace(req.replyTo)
		}
	})
	row.Origin = enrichJSONObject(row.Origin, func(m map[string]any) {
		if req.machine != "" && req.session != "" {
			m["logical_conversation"] = req.machine + "/" + req.session
		} else if req.session != "" {
			m["logical_conversation"] = req.session
		}
	})
	row.LetThrough = enrichJSONObject(row.LetThrough, func(m map[string]any) {
		m["boot_epoch"] = c.BootEpoch()
		m["claim_key"] = attempt
		if req.inboxItemID != "" {
			m["inbox_item_id"] = req.inboxItemID
		}
		if req.suggestionVersion > 0 {
			m["suggestion_version"] = req.suggestionVersion
		}
	})

	var (
		id       int64
		existing bool
	)
	if is, ok := st.(outboundAuditIntentStore); ok {
		id, existing, err = is.RecordSentAsUserIntent(ctx, row)
	} else {
		id, err = st.RecordSentAsUser(ctx, row)
	}
	if err != nil {
		relCtx, relCancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		_ = st.SettleSend(relCtx, attempt, "") // no transport call happened
		relCancel()
		return false, fmt.Errorf("%w: %w", req.errAuditUnrecorded, err)
	}
	if existing {
		// Never re-send onto an already-recorded outbound_event_id.
		relCtx, relCancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		var existingFact SendFact
		hasFact := false
		if ls, ok := c.host.Store().(sentAsUserLookupStore); ok {
			if existingRow, okRow, lookupErr := ls.SentAsUserByID(relCtx, id); lookupErr == nil && okRow {
				existingFact = SendFactFromRow(existingRow)
				hasFact = true
			}
		}
		if hasFact && existingFact.Delivered() {
			_ = st.SettleSend(relCtx, attempt, db.SendStateDelivered)
			relCancel()
			return true, nil
		}
		_ = st.SettleSend(relCtx, attempt, db.SendStateUnknown)
		relCancel()
		if req.kind == "user_direct" {
			return false, req.unknownUserDirectErr()
		}
		return false, req.errAlreadyAttempted
	}
	row.ID = id
	releaseInFlight := c.trackInFlight(id)
	defer releaseInFlight()

	if req.onPreSend != nil {
		req.onPreSend(auditMeta)
	}
	settled, err := send(eventID)
	outcome := string(connectorwire.SendFactOutcomeSent)
	ref := ""
	recallAction := ""
	var targetMerge map[string]string
	if err != nil {
		outcome = string(connectorwire.SendFactOutcomeOutcomeUnknown)
		if settled.auditOutcome != "" {
			outcome = settled.auditOutcome
		}
	} else {
		if settled.already {
			outcome = string(connectorwire.SendFactOutcomeAlreadyDelivered)
		}
		ref = proto.CleanMessageRef(settled.messageRef)
		recallAction = settled.recallAction
		targetMerge = settled.target
	}

	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	var (
		saveErr      error
		settledSeq   int64
		transitioned = true
	)
	if seqStore, ok := st.(outboundAuditSettlementSeqStore); ok {
		settledSeq, transitioned, saveErr = seqStore.SetSentAsUserSettlementSeq(saveCtx, id, outcome, ref, recallAction, targetMerge)
	} else if ss, ok := st.(outboundAuditSettlementStore); ok {
		saveErr = ss.SetSentAsUserSettlement(saveCtx, id, outcome, ref, recallAction, targetMerge)
		settledSeq = id
	} else if rs, ok := st.(outboundAuditResultStore); ok {
		saveErr = rs.SetSentAsUserResult(saveCtx, id, outcome, ref)
		settledSeq = id
	} else {
		saveErr = st.SetSentAsUserOutcome(saveCtx, id, outcome)
		settledSeq = id
	}
	if saveErr != nil {
		_ = st.SettleSend(saveCtx, attempt, db.SendStateUnknown)
		if req.kind == "user_direct" {
			c.host.Logf("outbound audit %d settlement failed: %v", id, saveErr)
			return false, req.unknownUserDirectErr()
		}
		return false, fmt.Errorf("delivery may have occurred; audit %d is pending; inspect before retrying: %w", id, saveErr)
	}
	reviewGroup := err != nil && settled.releaseSendClaim && req.kind == "standing_authorization" &&
		settled.auditOutcome == string(connectorwire.SendFactOutcomeUnavailable) &&
		outboundvoice.IsGroupBotKey(proto.SenderKey(req.selectedSender))
	if reviewGroup && !transitioned {
		// Recovery may have settled the row first. Preserve its claim and
		// never offer a new card for a send with an uncertain outcome.
		return false, ErrAlreadyAttempted
	}
	state = db.SendStateDelivered
	if err != nil {
		if reviewGroup || (req.kind == "user_direct" && settled.releaseSendClaim) {
			state = ""
		} else {
			state = db.SendStateUnknown // even a known failure needs a deliberate, manual retry
		}
	}
	if settleErr := st.SettleSend(saveCtx, attempt, state); settleErr != nil {
		if req.kind == "user_direct" {
			c.host.Logf("outbound send %s settle failed (audit %d): %v", attempt, id, settleErr)
			return false, req.unknownUserDirectErr()
		}
		return false, fmt.Errorf("delivery may have occurred; inspect audit %d before retrying: %w", id, settleErr)
	}
	releaseInFlight()
	if req.onSettled != nil {
		req.onSettled(auditMeta, ref, settled.already, err)
	}
	if transitioned {
		row.MessageRef = ref
		row.SettledSeq = settledSeq
		if len(targetMerge) > 0 {
			row.Target = db.MergeSentAsUserTargetAddOnly(row.Target, targetMerge)
		}
		row.LetThrough = setLetThroughOutcomeJSON(row.LetThrough, outcome)
		c.NotifySentRow(row, settledSeq)
	}
	if reviewGroup {
		return false, ErrGroupBotReviewRequired
	}
	return settled.already, err
}

func enrichJSONObject(raw json.RawMessage, fn func(map[string]any)) json.RawMessage {
	m := map[string]any{}
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &m)
		if m == nil {
			m = map[string]any{}
		}
	}
	fn(m)
	b, err := json.Marshal(m)
	if err != nil {
		return raw
	}
	return b
}

func setLetThroughOutcomeJSON(raw json.RawMessage, outcome string) json.RawMessage {
	return enrichJSONObject(raw, func(m map[string]any) {
		m["outcome"] = outcome
	})
}

// ResolveOptionAccountScope returns explicit if non-empty, else extracts an account identifier
// from optionKey, else falls back to "default".
func ResolveOptionAccountScope(explicit, optionKey string) string {
	return cmp.Or(strings.TrimSpace(explicit), outboundvoice.ExtractOptionAccount(optionKey), "default")
}

type inboxReplyScopeKey struct{}

type inboxReplyScope struct {
	accountScope  string
	targetKind    connectorwire.TargetKind
	replyTo       string
	replyInThread bool
}

// TargetKindFromInboxKind maps an InboxItem.Kind string to a closed TargetKind when known.
func TargetKindFromInboxKind(itemKind string) connectorwire.TargetKind {
	switch strings.ToLower(strings.TrimSpace(itemKind)) {
	case "group", "mention":
		return connectorwire.TargetKindGroup
	case "dm":
		return connectorwire.TargetKindUserP2P
	case "bot":
		return connectorwire.TargetKindBotP2P
	default:
		return ""
	}
}

// WithInboxReplyScope attaches server-trusted reply scoping metadata to ctx for connectorReply.
func WithInboxReplyScope(ctx context.Context, accountID int, itemKind, replyTo string, replyInThread bool) context.Context {
	acct := ""
	if accountID > 0 {
		acct = strconv.Itoa(accountID)
	}
	return context.WithValue(ctx, inboxReplyScopeKey{}, inboxReplyScope{
		accountScope:  acct,
		targetKind:    TargetKindFromInboxKind(itemKind),
		replyTo:       strings.TrimSpace(replyTo),
		replyInThread: replyInThread,
	})
}

// ApplyInboxReplyScope copies scoped metadata from ctx into InboxReply RPC params and optional
// approval fields (when automatic is true), and stamps outbound_event_id / pre_recorded / inbox_item_id.
func ApplyInboxReplyScope(
	ctx context.Context,
	params map[string]any,
	automatic bool,
	itemID string,
	eventID, inboxItemID, accountScope, replyTo *string,
	targetKind *connectorwire.TargetKind,
	replyInThread *bool,
) {
	if sc, ok := ctx.Value(inboxReplyScopeKey{}).(inboxReplyScope); ok {
		if sc.accountScope != "" {
			params["account_scope"] = sc.accountScope
		}
		if sc.targetKind.Valid() {
			params["target_kind"] = sc.targetKind
		}
		if sc.replyTo != "" {
			params["reply_to"] = sc.replyTo
		}
		if sc.replyInThread {
			params["reply_in_thread"] = true
		}
		if automatic {
			if *accountScope == "" {
				*accountScope = sc.accountScope
			}
			if !targetKind.Valid() {
				*targetKind = sc.targetKind
			}
			if *replyTo == "" {
				*replyTo = sc.replyTo
			}
			*replyInThread = *replyInThread || sc.replyInThread
		}
	}
	if automatic {
		if *inboxItemID == "" {
			*inboxItemID = itemID
		}
		if *eventID == "" {
			*eventID = outboundvoice.NewOutboundEventID()
		}
		params["outbound_event_id"] = *eventID
		params["pre_recorded"] = true
		if *inboxItemID != "" {
			params["inbox_item_id"] = *inboxItemID
		}
		return
	}
	params["outbound_event_id"] = outboundvoice.NewOutboundEventID()
	if itemID != "" {
		params["inbox_item_id"] = itemID
	}
}
