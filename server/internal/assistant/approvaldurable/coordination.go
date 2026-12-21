package approvaldurable

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	// CoordinationSendWindow bounds how far back the read-only coordination view inspects settled sends.
	CoordinationSendWindow = 2 * time.Hour
	// CoordinationMaxRecentSends caps the recent send metadata entries included in one CoordinationView.
	CoordinationMaxRecentSends = 5
	// CoordinationMaxBindings caps the explicit binding labels included in one CoordinationView.
	CoordinationMaxBindings = 5
	// OriginWakeDedupTTL enforces at most one silent origin wake per (logicalConv, canonicalTarget) per 10 minutes.
	OriginWakeDedupTTL = 10 * time.Minute

	maxCardNotices   = 512
	maxWakeDedupKeys = 2048
)

type cardCoordinationNotice struct {
	text      string
	updatedAt time.Time
}

type coordinationState struct {
	mu          sync.Mutex
	cardNotices map[string]cardCoordinationNotice
	wakeDedup   map[string]time.Time
}

func cardNoticeKey(interactionID string, createdAt time.Time) string {
	id := strings.TrimSpace(interactionID)
	if id == "" {
		return ""
	}
	return id + "\x00" + createdAt.UTC().Format(time.RFC3339Nano)
}

// SetCardNotice records a non-blocking coordination notice for a live message_send approval card.
// The notice is injected into ix.Summary at display/snapshot time and never affects frozen payload hashes.
func (c *Component) SetCardNotice(interactionID string, createdAt time.Time, notice string) {
	if c == nil {
		return
	}
	key := cardNoticeKey(interactionID, createdAt)
	notice = strings.TrimSpace(notice)
	if key == "" || notice == "" {
		return
	}
	now := time.Now().UTC()
	c.coord.mu.Lock()
	defer c.coord.mu.Unlock()
	if c.coord.cardNotices == nil {
		c.coord.cardNotices = map[string]cardCoordinationNotice{}
	}
	if len(c.coord.cardNotices) >= maxCardNotices {
		oldestKey := ""
		var oldestAt time.Time
		for k, v := range c.coord.cardNotices {
			if oldestKey == "" || v.updatedAt.Before(oldestAt) {
				oldestKey, oldestAt = k, v.updatedAt
			}
		}
		if oldestKey != "" {
			delete(c.coord.cardNotices, oldestKey)
		}
	}
	c.coord.cardNotices[key] = cardCoordinationNotice{text: notice, updatedAt: now}
}

// CardNotice returns the current coordination notice for (interactionID, createdAt), or "".
func (c *Component) CardNotice(interactionID string, createdAt time.Time) string {
	if c == nil {
		return ""
	}
	key := cardNoticeKey(interactionID, createdAt)
	if key == "" {
		return ""
	}
	c.coord.mu.Lock()
	defer c.coord.mu.Unlock()
	if c.coord.cardNotices == nil {
		return ""
	}
	return c.coord.cardNotices[key].text
}

// ClearCardNotice removes any stored coordination notice for a finished approval card.
func (c *Component) ClearCardNotice(interactionID string, createdAt time.Time) {
	if c == nil {
		return
	}
	key := cardNoticeKey(interactionID, createdAt)
	if key == "" {
		return
	}
	c.coord.mu.Lock()
	defer c.coord.mu.Unlock()
	delete(c.coord.cardNotices, key)
}

// ShouldWakeOrigin enforces the 10-minute deduplication window per (logicalConvKey, canonicalTargetKey).
// It returns true and records now when a silent origin wake is allowed; false while within the TTL.
func (c *Component) ShouldWakeOrigin(logicalConvKey, canonicalTargetKey string, now time.Time) bool {
	if c == nil {
		return false
	}
	logicalConvKey = strings.TrimSpace(logicalConvKey)
	canonicalTargetKey = strings.TrimSpace(canonicalTargetKey)
	if logicalConvKey == "" || canonicalTargetKey == "" {
		return false
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	key := logicalConvKey + "\x00" + canonicalTargetKey
	c.coord.mu.Lock()
	defer c.coord.mu.Unlock()
	if c.coord.wakeDedup == nil {
		c.coord.wakeDedup = map[string]time.Time{}
	}
	if len(c.coord.wakeDedup) > 64 {
		for k, ts := range c.coord.wakeDedup {
			if now.Sub(ts) >= OriginWakeDedupTTL {
				delete(c.coord.wakeDedup, k)
			}
		}
	}
	if last, ok := c.coord.wakeDedup[key]; ok {
		elapsed := now.Sub(last)
		if elapsed >= 0 && elapsed < OriginWakeDedupTTL {
			return false
		}
	}
	if len(c.coord.wakeDedup) >= maxWakeDedupKeys {
		oldestKey := ""
		var oldestAt time.Time
		for k, ts := range c.coord.wakeDedup {
			if oldestKey == "" || ts.Before(oldestAt) {
				oldestKey, oldestAt = k, ts
			}
		}
		if oldestKey != "" {
			delete(c.coord.wakeDedup, oldestKey)
		}
	}
	c.coord.wakeDedup[key] = now
	return true
}

// CanonicalTargetKeyForWake produces a deterministic canonical key across a verified alias peer set
// so sends arriving via aliased connectors (e.g. feed ID vs chat ID, or explicit account vs "default")
// share one 10-minute wake bucket. When any non-"default" peer exists, the canonical key is chosen
// strictly over the non-"default" peers so "default" never flips the lexicographic minimum.
func CanonicalTargetKeyForWake(peers []TargetKey) string {
	bestNonDefault := ""
	bestDefault := ""
	for _, p := range peers {
		if !p.Valid() {
			continue
		}
		cand := p.accountScope + "|" + string(p.kind) + "|" + p.connector + "|" + p.target
		if p.accountScope != "default" {
			if bestNonDefault == "" || cand < bestNonDefault {
				bestNonDefault = cand
			}
		} else if bestDefault == "" || cand < bestDefault {
			bestDefault = cand
		}
	}
	if bestNonDefault != "" {
		return bestNonDefault
	}
	return bestDefault
}

// PendingCardMeta is the privacy-safe metadata snapshot of one live pending message_send approval card.
// It carries scoped target keys and payload hashes only — never draft body text or cancel controls.
type PendingCardMeta struct {
	interactionID       string
	logicalMachine      string
	logicalSession      string
	channel             string
	target              string
	scopedTargets       []TargetKey
	accountScope        string
	targetKind          connectorwire.TargetKind
	draftPayloadHash    string
	approvedPayloadHash string
	createdAt           time.Time
	waitingOrClarified  bool
	private             bool
}

// NewPendingCardMeta constructs a PendingCardMeta from sanitized fields and validated scoped target keys.
func NewPendingCardMeta(
	interactionID, logicalMachine, logicalSession, channel, target string,
	scopedTargets []TargetKey,
	accountScope string,
	targetKind connectorwire.TargetKind,
	draftPayloadHash, approvedPayloadHash string,
	createdAt time.Time,
	waitingOrClarified, private bool,
) PendingCardMeta {
	scoped := make([]TargetKey, 0, len(scopedTargets))
	for _, st := range scopedTargets {
		st = st.ChatOnly()
		if st.Valid() && (!targetKind.Valid() || st.kind == targetKind) && !slices.Contains(scoped, st) {
			scoped = append(scoped, st)
		}
	}
	return PendingCardMeta{
		interactionID:       strings.TrimSpace(interactionID),
		logicalMachine:      strings.TrimSpace(logicalMachine),
		logicalSession:      strings.TrimSpace(logicalSession),
		channel:             strings.TrimSpace(channel),
		target:              strings.TrimSpace(target),
		scopedTargets:       scoped,
		accountScope:        strings.TrimSpace(accountScope),
		targetKind:          targetKind,
		draftPayloadHash:    strings.TrimSpace(draftPayloadHash),
		approvedPayloadHash: strings.TrimSpace(approvedPayloadHash),
		createdAt:           createdAt,
		waitingOrClarified:  waitingOrClarified,
		private:             private,
	}
}

func (m PendingCardMeta) InteractionID() string { return m.interactionID }
func (m PendingCardMeta) LogicalConversation() (string, string) {
	return m.logicalMachine, m.logicalSession
}
func (m PendingCardMeta) Channel() string                      { return m.channel }
func (m PendingCardMeta) Target() string                       { return m.target }
func (m PendingCardMeta) ScopedTargets() []TargetKey           { return slices.Clone(m.scopedTargets) }
func (m PendingCardMeta) AccountScope() string                 { return m.accountScope }
func (m PendingCardMeta) TargetKind() connectorwire.TargetKind { return m.targetKind }
func (m PendingCardMeta) DraftPayloadHash() string             { return m.draftPayloadHash }
func (m PendingCardMeta) ApprovedPayloadHash() string          { return m.approvedPayloadHash }
func (m PendingCardMeta) CreatedAt() time.Time                 { return m.createdAt }
func (m PendingCardMeta) WaitingOrClarified() bool             { return m.waitingOrClarified }
func (m PendingCardMeta) Private() bool                        { return m.private }

// MatchesTargetPeers reports whether m targets any verified peer in peers under strict
// (accountScope, targetKind, connector, target) isolation. Every candidate target must match
// exact (connector, target, targetKind) and remain compatible with any explicit non-"default"
// account scope present on the card.
func (m PendingCardMeta) MatchesTargetPeers(sourceConnector, sourceAccount string, kind connectorwire.TargetKind, peers []TargetKey) bool {
	if !kind.Valid() || !m.targetKind.Valid() || m.targetKind != kind {
		return false
	}
	candidates := make([]TargetKey, 0, 1+len(m.scopedTargets))
	if primary := NewTargetKey(m.accountScope, m.targetKind, m.channel, m.target, ""); primary.Valid() {
		candidates = append(candidates, primary)
	}
	for _, st := range m.scopedTargets {
		if st.Valid() && st.kind == kind && !slices.Contains(candidates, st) {
			candidates = append(candidates, st)
		}
	}
	if len(candidates) == 0 {
		return false
	}
	var explicitAccts []string
	for _, cand := range candidates {
		if cand.accountScope != "" && cand.accountScope != "default" && !slices.Contains(explicitAccts, cand.accountScope) {
			explicitAccts = append(explicitAccts, cand.accountScope)
		}
	}
	for _, cand := range candidates {
		for _, p := range peers {
			if !p.Valid() || p.kind != kind {
				continue
			}
			if p.connector != cand.connector || p.target != cand.target {
				continue
			}
			if cand.accountScope == p.accountScope {
				if cand.accountScope != "default" || len(explicitAccts) == 0 || sourceAccount == "default" || slices.Contains(explicitAccts, sourceAccount) {
					return true
				}
				continue
			}
			if cand.connector != sourceConnector && cand.accountScope == "default" && p.accountScope != "" {
				if len(explicitAccts) == 0 || slices.Contains(explicitAccts, p.accountScope) {
					return true
				}
			}
		}
	}
	return false
}

// MatchTargetKeyAgainstPeers reports whether candidate matches any verified peer in peers
// under strict (accountScope, targetKind, connector, target) isolation.
func MatchTargetKeyAgainstPeers(candidate TargetKey, sourceConnector, _ string, peers []TargetKey) bool {
	if !candidate.Valid() {
		return false
	}
	for _, p := range peers {
		if !p.Valid() || p.kind != candidate.kind {
			continue
		}
		if p.connector != candidate.connector || p.target != candidate.target {
			continue
		}
		if candidate.accountScope == p.accountScope {
			return true
		}
		if candidate.connector != sourceConnector && candidate.accountScope == "default" && p.accountScope != "" {
			return true
		}
	}
	return false
}

// TargetKeyFromMessageSend derives the fail-closed chat-level TargetKey for a prepared message_send card.
func TargetKeyFromMessageSend(
	channel, target, sourceAccount string,
	defaultSender proto.SenderKey,
	opts []assistantwire.InboxOutboundOption,
) TargetKey {
	channel = strings.TrimSpace(channel)
	target = strings.TrimSpace(target)
	if channel == "" || target == "" {
		return TargetKey{}
	}
	var chosen *assistantwire.InboxOutboundOption
	for i := range opts {
		if defaultSender != "" && opts[i].Key == defaultSender {
			chosen = &opts[i]
			break
		}
	}
	if chosen == nil {
		for i := range opts {
			if !opts[i].Disabled {
				chosen = &opts[i]
				break
			}
		}
	}
	if chosen == nil && len(opts) > 0 {
		chosen = &opts[0]
	}
	if chosen == nil {
		return TargetKey{}
	}
	kind, ok := connectorwire.TargetKindFromChatScope(chosen.ChatScope)
	if !ok {
		return TargetKey{}
	}
	conn := cmp.Or(strings.TrimSpace(chosen.Connector), channel)
	dst := cmp.Or(strings.TrimSpace(chosen.DispatchTarget), strings.TrimSpace(chosen.ResolvedTarget), target)
	acct := ResolveOptionAccountScope(sourceAccount, chosen.OptionKey)
	return NewTargetKey(acct, kind, conn, dst, "")
}

// PendingMessageSendMeta extracts a privacy-safe PendingCardMeta from a live message_send durable descriptor.
func PendingMessageSendMeta(ix proto.Interaction, d *approvalops.Durable, waitingOrClarified bool) (PendingCardMeta, bool) {
	if ix.ToolName != "message_send" || d == nil || d.Family() != approvalops.FamilyMessageSend {
		return PendingCardMeta{}, false
	}
	var in struct {
		Channel       string `json:"channel"`
		Target        string `json:"target"`
		SourceAccount string `json:"source_account"`
	}
	if err := json.Unmarshal(d.CanonicalArgs(), &in); err != nil {
		return PendingCardMeta{}, false
	}
	var meta struct {
		DefaultSender       proto.SenderKey                     `json:"default_sender"`
		PrepOptions         []assistantwire.InboxOutboundOption `json:"prep_options"`
		DraftPayloadHash    string                              `json:"draft_payload_hash"`
		ApprovedPayloadHash string                              `json:"approved_payload_hash"`
	}
	if err := json.Unmarshal(d.Meta(), &meta); err != nil {
		return PendingCardMeta{}, false
	}
	tk := TargetKeyFromMessageSend(in.Channel, in.Target, in.SourceAccount, meta.DefaultSender, meta.PrepOptions)
	if !tk.Valid() {
		return PendingCardMeta{}, false
	}
	scoped := []TargetKey{tk}
	addScoped := func(k TargetKey) {
		k = k.ChatOnly()
		if k.Valid() && k.kind == tk.kind && !slices.Contains(scoped, k) {
			scoped = append(scoped, k)
		}
	}
	if rawTarget := strings.TrimSpace(in.Target); rawTarget != "" && rawTarget != tk.Target() {
		addScoped(NewTargetKey(cmp.Or(strings.TrimSpace(in.SourceAccount), tk.AccountScope()), tk.Kind(), in.Channel, rawTarget, ""))
	}
	for _, opt := range meta.PrepOptions {
		if opt.Disabled {
			continue
		}
		optKind, ok := connectorwire.TargetKindFromChatScope(opt.ChatScope)
		if !ok || optKind != tk.Kind() {
			continue
		}
		optConn := cmp.Or(strings.TrimSpace(opt.Connector), strings.TrimSpace(in.Channel))
		optAcct := ResolveOptionAccountScope(in.SourceAccount, opt.OptionKey)
		if dt := strings.TrimSpace(opt.DispatchTarget); dt != "" {
			addScoped(NewTargetKey(optAcct, optKind, optConn, dt, ""))
		}
		if rt := strings.TrimSpace(opt.ResolvedTarget); rt != "" {
			addScoped(NewTargetKey(optAcct, optKind, optConn, rt, ""))
		}
	}
	return NewPendingCardMeta(
		ix.ID, ix.MachineID, ix.SessionID,
		tk.Connector(), tk.Target(), scoped,
		tk.AccountScope(), tk.Kind(),
		meta.DraftPayloadHash, meta.ApprovedPayloadHash,
		ix.CreatedAt, waitingOrClarified, ix.Private,
	), true
}

// SendFactMatchesCardPayload reports whether a settled send fact shares a non-empty frozen payload hash
// with a pending card (D2 read-only signal; never blocks or exposes other-session bodies).
func SendFactMatchesCardPayload(factDraftHash, factApprovedHash, factSentHash, cardDraftHash, cardApprovedHash string) bool {
	candidates := [3]string{strings.TrimSpace(factSentHash), strings.TrimSpace(factApprovedHash), strings.TrimSpace(factDraftHash)}
	cardHashes := [2]string{strings.TrimSpace(cardDraftHash), strings.TrimSpace(cardApprovedHash)}
	for _, fh := range candidates {
		if fh == "" {
			continue
		}
		for _, ch := range cardHashes {
			if ch != "" && fh == ch {
				return true
			}
		}
	}
	return false
}

// CoordinationSendEntry holds non-sensitive metadata for one recent settled send in CoordinationView.
// Raw message body, session IDs, and internal approval IDs are strictly omitted.
type CoordinationSendEntry struct {
	at              time.Time
	connector       string
	identity        connectorwire.OutboundIdentity
	originKind      connectorwire.SentOriginKind
	samePayloadHash bool
}

// NewCoordinationSendEntry constructs a CoordinationSendEntry.
func NewCoordinationSendEntry(at time.Time, connector string, identity connectorwire.OutboundIdentity, originKind connectorwire.SentOriginKind, samePayloadHash bool) CoordinationSendEntry {
	return CoordinationSendEntry{
		at:              at,
		connector:       strings.TrimSpace(connector),
		identity:        identity,
		originKind:      originKind,
		samePayloadHash: samePayloadHash,
	}
}

func (e CoordinationSendEntry) At() time.Time                            { return e.at }
func (e CoordinationSendEntry) Connector() string                        { return e.connector }
func (e CoordinationSendEntry) Identity() connectorwire.OutboundIdentity { return e.identity }
func (e CoordinationSendEntry) OriginKind() connectorwire.SentOriginKind { return e.originKind }
func (e CoordinationSendEntry) SamePayloadHash() bool                    { return e.samePayloadHash }

// CoordinationBindingSummary holds the privacy-safe display label of one explicit external binding.
type CoordinationBindingSummary struct {
	targetKind string
	label      string
}

// NewCoordinationBindingSummary constructs a CoordinationBindingSummary.
func NewCoordinationBindingSummary(targetKind, label string) CoordinationBindingSummary {
	return CoordinationBindingSummary{
		targetKind: strings.TrimSpace(targetKind),
		label:      strings.TrimSpace(label),
	}
}

func (b CoordinationBindingSummary) TargetKind() string { return b.targetKind }
func (b CoordinationBindingSummary) Label() string      { return b.label }

// CoordinationView is the read-only scoped coordination summary for one chat target.
// It never exposes other sessions' draft bodies, interaction IDs, session IDs, or cancel controls.
type CoordinationView struct {
	recentSends             []CoordinationSendEntry
	pendingApprovalCount    int
	samePayloadPending      bool
	samePayloadRecentlySent bool
	bindings                []CoordinationBindingSummary
}

func (v CoordinationView) RecentSends() []CoordinationSendEntry   { return slices.Clone(v.recentSends) }
func (v CoordinationView) PendingApprovalCount() int              { return v.pendingApprovalCount }
func (v CoordinationView) SamePayloadPending() bool               { return v.samePayloadPending }
func (v CoordinationView) SamePayloadRecentlySent() bool          { return v.samePayloadRecentlySent }
func (v CoordinationView) Bindings() []CoordinationBindingSummary { return slices.Clone(v.bindings) }
func (v CoordinationView) Empty() bool {
	return len(v.recentSends) == 0 && v.pendingApprovalCount == 0 && len(v.bindings) == 0
}

// BuildCoordinationView assembles a read-only, strictly scoped CoordinationView for targetKey:
//   - recent delivered, non-recalled sends within the last 2 hours (at most 5 newest entries);
//   - same-target pending message_send approval count (excluding callerCardID) + D2 SamePayloadPending signal;
//   - deduplicated read-only explicit binding summaries.
//
// Fail-closed on invalid targetKey; fail-open on transient DB errors.
func (c *Component) BuildCoordinationView(
	ctx context.Context,
	targetKey TargetKey,
	callerCardID string,
	callerPayloadHash string,
	pendingCards []PendingCardMeta,
	bindings []CoordinationBindingSummary,
	now time.Time,
) CoordinationView {
	if c == nil || !targetKey.Valid() {
		return CoordinationView{}
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	callerCardID = strings.TrimSpace(callerCardID)
	callerPayloadHash = strings.TrimSpace(callerPayloadHash)
	chatKey := targetKey.ChatOnly()

	peers, err := c.ExpandTargetAliasesSymmetric(ctx, chatKey)
	if err != nil || len(peers) == 0 {
		peers = []TargetKey{chatKey}
	}

	var out CoordinationView
	since := now.Add(-CoordinationSendWindow)
	until := now.Add(time.Minute)
	facts, qErr := c.QuerySendFacts(ctx, NewSendFactQuery(chatKey).
		WithIncludeChatAliases(true).
		WithWindow(since, until).
		WithDeliveredOnly(true).
		WithExcludeRecalled(true).
		WithNewestFirst(true).
		WithLimit(CoordinationMaxRecentSends))
	if qErr == nil && len(facts) > 0 {
		out.recentSends = make([]CoordinationSendEntry, 0, len(facts))
		for _, f := range facts {
			sameHash := callerPayloadHash != "" &&
				SendFactMatchesCardPayload(f.DraftPayloadHash(), f.ApprovedPayloadHash(), f.SentPayloadHash(), callerPayloadHash, callerPayloadHash)
			if sameHash {
				out.samePayloadRecentlySent = true
			}
			out.recentSends = append(out.recentSends, NewCoordinationSendEntry(
				f.At(), f.Connector(), f.Identity(), f.OriginKind(), sameHash,
			))
		}
	}

	for _, card := range pendingCards {
		if callerCardID != "" && card.interactionID == callerCardID {
			continue
		}
		if !card.MatchesTargetPeers(chatKey.Connector(), chatKey.AccountScope(), chatKey.Kind(), peers) {
			continue
		}
		out.pendingApprovalCount++
		if callerPayloadHash != "" && (card.draftPayloadHash == callerPayloadHash || card.approvedPayloadHash == callerPayloadHash) {
			out.samePayloadPending = true
		}
	}

	if len(bindings) > 0 {
		seen := make(map[string]bool, len(bindings))
		for _, b := range bindings {
			if b.label == "" {
				continue
			}
			key := b.targetKind + "\x00" + b.label
			if seen[key] {
				continue
			}
			seen[key] = true
			out.bindings = append(out.bindings, b)
			if len(out.bindings) >= CoordinationMaxBindings {
				break
			}
		}
	}
	return out
}

// BindingsFromPairs converts [][2]string{targetKind, label} pairs into CoordinationBindingSummary entries.
func BindingsFromPairs(pairs [][2]string) []CoordinationBindingSummary {
	if len(pairs) == 0 {
		return nil
	}
	out := make([]CoordinationBindingSummary, 0, len(pairs))
	for _, p := range pairs {
		out = append(out, NewCoordinationBindingSummary(p[0], p[1]))
	}
	return out
}

// BuildRepositoryAddDurable constructs the durable descriptor for a repository binding card.
func BuildRepositoryAddDurable(
	machine, session, tool string,
	args any,
	binding any,
	card proto.Interaction,
	replacement, denied, unanswered string,
) *approvalops.Durable {
	rawArgs, err := json.Marshal(args)
	if err != nil {
		return nil
	}
	d, err := approvalops.NewDurable(approvalops.FamilyRepositoryAdd, tool, rawArgs)
	if err != nil {
		return nil
	}
	d, err = d.WithMeta(struct {
		Binding any `json:"binding"`
	}{Binding: binding})
	if err != nil {
		return nil
	}
	d = d.WithOrigin(machine, session).
		WithPolicy(card.DecisionClass, card.Private, false).
		WithOccurrence(card.ID, card.CreatedAt, card.ExpiresAt).
		WithOutcomeText(replacement, denied, unanswered)
	return &d
}

// MessageSendDeclineTargets returns the deduplicated bot-group targets whose standing-rule
// counters should be reset when the owner declines a plain bot-group message_send card.
func MessageSendDeclineTargets(plainBotGroup, needsPrivacy bool, target string, opts []assistantwire.InboxOutboundOption, validTarget func(string) bool) []string {
	if !plainBotGroup || needsPrivacy {
		return nil
	}
	out := []string{target}
	for _, opt := range opts {
		if opt.Connector == "larkcli" && validTarget(opt.DispatchTarget) && opt.DispatchTarget == target && !slices.Contains(out, opt.DispatchTarget) {
			out = append(out, opt.DispatchTarget)
		}
	}
	return out
}

// MapInboxOutboundSendResult maps an InboxOutboundSendResult into an AuditedSendSettlement plus
// an optional refusal/unavailable error message (empty when delivered or uncertain).
func MapInboxOutboundSendResult(out assistantwire.InboxOutboundSendResult) (settlement AuditedSendSettlement, failedMsg string, uncertain bool) {
	switch out.Outcome {
	case connectorwire.OutboundOutcomeSent:
		return NewAuditedSendSettlement(false, out.MessageRef, out.RecallAction, out.Target, "", false), "", false
	case connectorwire.OutboundOutcomeAlreadyDelivered:
		return NewAuditedSendSettlement(true, out.MessageRef, out.RecallAction, out.Target, "", false), "", false
	case connectorwire.OutboundOutcomeRefused:
		return NewAuditedSendSettlement(false, "", "", nil, "refused", true), "outbound send refused", false
	case connectorwire.OutboundOutcomeUnavailable:
		return NewAuditedSendSettlement(false, "", "", nil, "unavailable", true), "outbound sender unavailable", false
	default:
		return AuditedSendSettlement{}, "", true
	}
}

// ExpandPeersForSendFact resolves the full verified peer set for a delivered SendFactEvent outside
// any inbox or fleet lock, using symmetric fail-closed alias expansion when account_scope is "default".
func (c *Component) ExpandPeersForSendFact(ctx context.Context, ev SendFactEvent) []TargetKey {
	chatKey := ev.ChatTargetKey()
	if !chatKey.Valid() {
		return nil
	}
	peers, err := c.ExpandTargetAliasesSymmetric(ctx, chatKey)
	if err != nil || len(peers) == 0 {
		peers = []TargetKey{chatKey}
	}
	addPeer := func(k TargetKey) {
		if k.Valid() && !slices.Contains(peers, k) {
			peers = append(peers, k)
		}
	}
	if rt := ev.ResolvedTarget(); rt != "" && rt != ev.Target() {
		rtKey := NewTargetKey(ev.AccountScope(), ev.TargetKind(), ev.Connector(), rt, "")
		if expanded, rErr := c.ExpandTargetAliasesSymmetric(ctx, rtKey); rErr == nil {
			for _, p := range expanded {
				addPeer(p)
			}
		} else {
			addPeer(rtKey)
		}
	}
	return peers
}

const confirmSendFactsPageSize = 200

// QueryConfirmSendFacts performs the unlock-window authoritative watermark and complete ascending
// keyset-paginated fact scan for confirmSuggestionReplyLocked, ensuring arbitrarily many newer
// intervening sends never truncate an earlier attributable reply or linked send.
// It fails open on unavailable/transient DB errors (logging non-unavailable errors).
func (c *Component) QueryConfirmSendFacts(ctx context.Context, chatKey TargetKey, draftSeq int64) (facts []SendFact, peers []TargetKey) {
	if c == nil || c.host == nil || !chatKey.Valid() {
		return nil, nil
	}
	st, ok := c.host.Store().(sendFactReadStore)
	if !ok {
		return nil, nil
	}
	chatKey = chatKey.ChatOnly()
	dbq, peers, err := c.buildDBSendFactQueryWithPeers(ctx, NewSendFactQuery(chatKey).
		WithIncludeChatAliases(true).
		WithDeliveredOnly(true).
		WithExcludeRecalled(true))
	if err != nil {
		if !errors.Is(err, ErrSendFactStoreUnavailable) {
			c.host.Logf("send fact confirm query build (%s/%s): %v", chatKey.Connector(), chatKey.Target(), err)
		}
		return nil, nil
	}
	if len(peers) == 0 {
		peers = []TargetKey{chatKey}
	}
	wm, err := st.SentAsUserWatermark(ctx, dbq)
	if err != nil {
		if !errors.Is(err, ErrSendFactStoreUnavailable) {
			c.host.Logf("send fact confirm watermark (%s/%s): %v", chatKey.Connector(), chatKey.Target(), err)
		}
		return nil, nil
	}
	if wm <= draftSeq {
		return nil, nil
	}

	dbq.NewestFirst = false
	dbq.Limit = confirmSendFactsPageSize
	afterSeq, afterID := draftSeq, int64(0)
	for {
		if ctx.Err() != nil {
			break
		}
		dbq.AfterSettledSeq = afterSeq
		dbq.AfterRowID = afterID
		rows, qErr := st.QuerySendFacts(ctx, dbq)
		if qErr != nil {
			if !errors.Is(qErr, ErrSendFactStoreUnavailable) {
				c.host.Logf("send fact confirm query (%s/%s): %v", chatKey.Connector(), chatKey.Target(), qErr)
			}
			break
		}
		if len(rows) == 0 {
			break
		}
		for _, row := range rows {
			facts = append(facts, SendFactFromRow(row))
		}
		last := facts[len(facts)-1]
		nextSeq, nextID := last.SettledSeq(), last.ID()
		if nextSeq < afterSeq || (nextSeq == afterSeq && nextID <= afterID) {
			break
		}
		if len(rows) < confirmSendFactsPageSize {
			break
		}
		afterSeq, afterID = nextSeq, nextID
	}
	if len(facts) == 0 {
		return nil, nil
	}
	return facts, peers
}

// CardSendFactAction describes the in-place refresh and optional silent origin wake for one
// pending message_send approval card affected by a settled send fact.
type CardSendFactAction struct {
	interactionID string
	createdAt     time.Time
	machineID     string
	sessionID     string
	notice        string
	shouldWake    bool
	private       bool
}

func (a CardSendFactAction) InteractionID() string { return a.interactionID }
func (a CardSendFactAction) CreatedAt() time.Time  { return a.createdAt }
func (a CardSendFactAction) MachineID() string     { return a.machineID }
func (a CardSendFactAction) SessionID() string     { return a.sessionID }
func (a CardSendFactAction) Notice() string        { return a.notice }
func (a CardSendFactAction) ShouldWake() bool      { return a.shouldWake }
func (a CardSendFactAction) Private() bool         { return a.private }

// ApplySendFactToPendingCards updates stored coordination notices and evaluates 10-minute deduped
// cross-logical-conversation origin wakes for affected pending message_send cards.
// When onLive is non-nil, it is invoked per matching card to confirm live non-terminal state under
// the caller's fleet lock and invoke applyNotice atomically before reading the display snapshot;
// returning false skips the card without recording a notice or consuming the 10m wake bucket.
func (c *Component) ApplySendFactToPendingCards(
	ev SendFactEvent,
	peers []TargetKey,
	senderLogical string,
	cards []PendingCardMeta,
	lang i18n.Lang,
	loc *time.Location,
	now time.Time,
	resolveLogical func(machine, session string) string,
	formatNotice func(time.Time, connectorwire.OutboundIdentity, connectorwire.SentOriginKind, bool, i18n.Lang, *time.Location) string,
	onLive func(interactionID string, createdAt time.Time, applyNotice func()) bool,
) []CardSendFactAction {
	if c == nil || len(cards) == 0 || formatNotice == nil {
		return nil
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	canonTarget := CanonicalTargetKeyForWake(peers)
	var actions []CardSendFactAction
	for _, card := range cards {
		if ev.ApprovalID() != "" && card.interactionID == ev.ApprovalID() {
			continue
		}
		if !card.MatchesTargetPeers(ev.Connector(), ev.AccountScope(), ev.TargetKind(), peers) {
			continue
		}
		samePayload := SendFactMatchesCardPayload(
			ev.DraftPayloadHash(), ev.ApprovedPayloadHash(), ev.SentPayloadHash(),
			card.draftPayloadHash, card.approvedPayloadHash,
		)
		notice := formatNotice(ev.At(), ev.Identity(), ev.OriginKind(), samePayload, lang, loc)
		applyNotice := func() {
			c.SetCardNotice(card.interactionID, card.createdAt, notice)
		}
		if onLive != nil {
			if !onLive(card.interactionID, card.createdAt, applyNotice) {
				c.ClearCardNotice(card.interactionID, card.createdAt)
				continue
			}
		} else {
			applyNotice()
		}
		wake := false
		if card.waitingOrClarified && card.logicalMachine != "" && card.logicalSession != "" && canonTarget != "" {
			originLogical := card.logicalMachine + "/" + card.logicalSession
			if resolveLogical != nil {
				if resolved := strings.TrimSpace(resolveLogical(card.logicalMachine, card.logicalSession)); resolved != "" {
					originLogical = resolved
				}
			}
			if senderLogical == "" || senderLogical != originLogical {
				wake = c.ShouldWakeOrigin(originLogical, canonTarget, now)
			}
		}
		actions = append(actions, CardSendFactAction{
			interactionID: card.interactionID,
			createdAt:     card.createdAt,
			machineID:     card.logicalMachine,
			sessionID:     card.logicalSession,
			notice:        notice,
			shouldWake:    wake,
			private:       card.private,
		})
	}
	return actions
}
