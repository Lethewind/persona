package approvaldurable

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// Plain string outcome codes for same-origin message_send withdrawal (no named primitive types).
const (
	WithdrawStatusWithdrawn           = "withdrawn"
	WithdrawStatusOwnerEngaged        = "owner_engaged"
	WithdrawStatusAlreadySent         = "already_sent"
	WithdrawStatusExecutionInProgress = "execution_in_progress"
	WithdrawStatusExecutionUncertain  = "execution_uncertain"
	WithdrawStatusAlreadyDenied       = "already_denied"
	WithdrawStatusExpired             = "expired"
	WithdrawStatusCancelled           = "cancelled"

	pendingSummaryMaxItems = 5
	pendingSummaryMaxBytes = 600
	sentEventLookback      = 72 * time.Hour
)

var (
	settledWaitTimeout = 300 * time.Millisecond
	// ErrWithdrawn reports that a prepared approval row transitioned to terminal 'withdrawn' state.
	ErrWithdrawn = errors.New("approval card was withdrawn")
	// ErrNotOwner reports that the caller does not belong to the card's originating logical conversation.
	ErrNotOwner = errors.New("not_owner")
	// ErrReasonRequired reports that withdrawing a message_send card omitted a non-empty reason.
	ErrReasonRequired = errors.New("reason is required to withdraw a message_send approval card")
	// ErrAlreadyAttempted reports that an explicit message_send idempotency_key already completed.
	ErrAlreadyAttempted = errors.New("this message was already attempted; inspect its audit and destination before a manual retry")
	// ErrMessageSendConflict reports a non-fallback D2 idempotency_key or lifecycle conflict.
	ErrMessageSendConflict = errors.New("message_send conflict")
)

type preparedApprovalLifecycleStore interface {
	preparedApprovalStore
	SavePreparedApprovalTracked(ctx context.Context, rec db.PreparedApprovalLifecycle) error
	ReservePreparedApprovalComposing(ctx context.Context, rec db.PreparedApprovalLifecycle) error
	CancelComposingPreparedApproval(ctx context.Context, interactionID string, createdAt time.Time) (bool, error)
	PromotePreparedApprovalFromComposing(ctx context.Context, interactionID string, createdAt, expiresAt time.Time, envelope []byte) (promoted bool, state string, err error)
	WithdrawPreparedApproval(ctx context.Context, interactionID, reason string, now time.Time) (withdrawn bool, row db.PreparedApprovalLifecycle, found bool, err error)
	GetPreparedApprovalLifecycle(ctx context.Context, interactionID string) (db.PreparedApprovalLifecycle, bool, error)
	FindActiveMessageSendByOrigin(ctx context.Context, logicalMachines []string, logicalSession, targetKey, draftPayloadHash, sendID string, now time.Time) (bySendID *db.PreparedApprovalLifecycle, byHash *db.PreparedApprovalLifecycle, err error)
	ListActiveMessageSendApprovalsForOrigin(ctx context.Context, logicalMachines []string, logicalSession string, now time.Time, limit int) ([]db.PreparedApprovalLifecycle, error)
}

type preparedApprovalCheckedReserveStore interface {
	ReservePreparedApprovalComposingChecked(ctx context.Context, rec db.PreparedApprovalLifecycle, logicalMachines []string, allowReplaceID string, now time.Time) (bySendID *db.PreparedApprovalLifecycle, byHash *db.PreparedApprovalLifecycle, reserved bool, err error)
}

type originLockEntry struct {
	mu   sync.Mutex
	refs int
}

type onRegisteredKey struct{}

// WithOnRegistered attaches a one-shot callback invoked right after a sync prepared card is
// persisted and registered in the live fleet map (before blocking for an owner click).
func WithOnRegistered(ctx context.Context, fn func()) context.Context {
	if fn == nil {
		return ctx
	}
	var once sync.Once
	return context.WithValue(ctx, onRegisteredKey{}, func() { once.Do(fn) })
}

// NotifyOnRegistered triggers any callback installed via WithOnRegistered (idempotently).
func NotifyOnRegistered(ctx context.Context) {
	if fn, ok := ctx.Value(onRegisteredKey{}).(func()); ok && fn != nil {
		fn()
	}
}

type logicalConversationReader interface {
	LogicalConversation(ctx context.Context, machine, session string) (*db.LogicalConversation, error)
}

type sentAsUserInteractionReader interface {
	SentAsUsersForInteractions(ctx context.Context, ids []string, since time.Time) ([]db.SentAsUser, error)
}

type logicalInteractionFinisher interface {
	FinishConversationInteraction(ctx context.Context, id string) error
}

type occurrenceInteractionFinisher interface {
	FinishInteractionOccurrence(ctx context.Context, ix proto.Interaction, status string, res *proto.Resolution) (matched, currentTerminal bool, err error)
}

func sameInteractionOrigin(a, b proto.Interaction) bool {
	return (a.MachineID == "" || b.MachineID == "" || a.MachineID == b.MachineID) &&
		(a.SessionID == "" || b.SessionID == "" || a.SessionID == b.SessionID)
}

// ParkWatchOwnCard reports whether ix is a watch command approval card its asker may withdraw.
func ParkWatchOwnCard(ix proto.Interaction) bool {
	return ix.ToolName == "park_watch" && ix.Kind == proto.IxPermission
}

// MessageSendOwnCard reports whether ix is a message_send approval card whitelisted for
// same-origin withdrawal through ask_user_withdraw.
func MessageSendOwnCard(ix proto.Interaction) bool {
	return ix.Kind == proto.IxPermission && ix.ToolName == "message_send"
}

// MessageSendDurableRow reports whether a prepared_approvals row is a whitelisted message_send card.
func MessageSendDurableRow(row db.PreparedApprovalLifecycle) bool {
	return row.Family == approvalops.FamilyMessageSend && row.ToolName == "message_send"
}

// WithdrawResolution returns how a withdrawn ask_user or park_watch card ends.
func WithdrawResolution(ix proto.Interaction) proto.Resolution {
	if ParkWatchOwnCard(ix) || MessageSendOwnCard(ix) {
		return proto.Resolution{Dismiss: true, Reason: proto.DismissedWithdrawn}
	}
	return proto.Resolution{Cancel: true}
}

// ValidateAskUserOrigin validates non-message_send ask_user / park_watch withdrawal eligibility and origin.
func ValidateAskUserOrigin(ix proto.Interaction, machine, self string) error {
	if ParkWatchOwnCard(ix) {
		if ix.SessionID != self || ix.MachineID != machine {
			return fmt.Errorf("interaction %s belongs to another conversation; only the conversation that asked for the watch can withdraw it", ix.ID)
		}
		return nil
	}
	if ix.Kind != proto.IxQuestion || ix.ToolName != "ask_user" {
		if ix.Kind != proto.IxQuestion {
			return fmt.Errorf("interaction %s is a %s, not an ask_user question; only the user can decide it", ix.ID, ix.Kind)
		}
		tool := ix.ToolName
		if tool == "" {
			tool = "-"
		}
		return fmt.Errorf("interaction %s is not an ask_user question (%s); only an originating conversation's ask_user card can be withdrawn here", ix.ID, tool)
	}
	if ix.SessionID != self || ix.MachineID != machine {
		return fmt.Errorf("interaction %s belongs to another conversation; only the originating conversation can withdraw it", ix.ID)
	}
	return nil
}

// AskUserWithdrawnResult formats what ask returns when the originating conversation withdrew its own ask_user card.
func AskUserWithdrawnResult(id, reason string) string {
	if reason != "" {
		return fmt.Sprintf("Question %s was withdrawn by this conversation (reason: %s). No answer was supplied; do not act on any option from it.", id, reason)
	}
	return fmt.Sprintf("Question %s was withdrawn by this conversation. No answer was supplied; do not act on any option from it.", id)
}

// EndedAskQuestionResult returns the idempotent already-ended notice when a live ask_user
// question has already been withdrawn, superseded by owner chat, or answered.
func EndedAskQuestionResult(id string, withdrawn bool, withdrawnReason string, userSpoke, answered bool) (string, bool) {
	switch {
	case withdrawn:
		return AlreadyTerminalWithdrawResult(id, "cancelled", withdrawnReason), true
	case userSpoke:
		return AlreadyTerminalWithdrawResult(id, "dismissed", ""), true
	case answered:
		return AlreadyTerminalWithdrawResult(id, "resolved", ""), true
	default:
		return "", false
	}
}

// ClassifyOneShotClaim maps a live one-shot message_send question's lock-held flags into a
// WithdrawOneShotMessageSend claim state.
func ClassifyOneShotClaim(present, withdrawn bool, withdrawnReason string, answered bool) (string, string) {
	switch {
	case !present:
		return "gone", ""
	case withdrawn:
		return "withdrawn", withdrawnReason
	case answered:
		return "answered", ""
	default:
		return "claimed", ""
	}
}

// ClassifyPreparedApplyError maps a prepared operation's Apply failure into its terminal
// history/journal status, resolution, user-facing outcome text, answeredJustNow metadata,
// durable finish state (empty when the row is already terminal 'withdrawn'), and remaining error.
func ClassifyPreparedApplyError(
	applyErr error,
	orig proto.Resolution,
	endedError func(error, string) error,
) (status, reportStatus string, res proto.Resolution, text, code, reason string, msg error, finishState string, outErr error) {
	switch {
	case errors.Is(applyErr, approvalops.ErrStale):
		return "cancelled", "stale", proto.Resolution{Dismiss: true, Reason: "stale"},
			fmt.Sprintf("The setting or resource changed after this card was prepared. Nothing was applied; a fresh approval card is required. (%v)", applyErr),
			"approval_stale", "stale", endedError(applyErr, "assistant-answered.ended_stale"), db.PreparedApprovalCancelled, nil
	case errors.Is(applyErr, ErrWithdrawn):
		return "cancelled", "cancelled", proto.Resolution{Dismiss: true, Reason: proto.DismissedWithdrawn},
			"The approval card was withdrawn before the owner answered; nothing was applied.",
			"approval_cancelled", proto.DismissedWithdrawn, i18n.Err("assistant-feishu_cards.card_withdrawn"), "", nil
	case errors.Is(applyErr, approvalops.ErrNotApplied):
		return "cancelled", "cancelled", proto.Resolution{Dismiss: true, Reason: "not_applied"},
			fmt.Sprintf("The approved change was not started: %v. Nothing was applied; correct the request or ask for a fresh approval before retrying.", applyErr),
			"approval_not_applied", "not_applied", endedError(applyErr, "assistant-answered.ended_not_applied"), db.PreparedApprovalCancelled, nil
	default:
		return "failed", "failed", orig,
			fmt.Sprintf("The owner allowed the change, but its execution outcome is uncertain: %v. Check the current state before retrying; do not assume it applied or that nothing changed.", applyErr),
			"", "", nil, db.PreparedApprovalFailed, applyErr
	}
}

// WithdrawnPreparedOutcomeText returns the cancelled outcome text stored on a withdrawn prepared card.
func WithdrawnPreparedOutcomeText(id, reason string) string {
	return fmt.Sprintf("Message approval %s was withdrawn by its originating conversation (reason: %s). Nothing was sent.", id, reason)
}

// AlreadyTerminalWithdrawResult formats an idempotent notice for an already-ended ask_user or park_watch card.
func AlreadyTerminalWithdrawResult(id, status, reason string) string {
	switch status {
	case "cancelled":
		if reason != "" {
			return fmt.Sprintf("Question %s was already cancelled (reason: %s); nothing changed.", id, reason)
		}
		return fmt.Sprintf("Question %s was already cancelled; nothing changed.", id)
	case "resolved":
		return fmt.Sprintf("Question %s was already answered; nothing changed.", id)
	case "dismissed":
		return fmt.Sprintf("Question %s was already dismissed; nothing changed.", id)
	case "expired":
		return fmt.Sprintf("Question %s already expired; nothing changed.", id)
	default:
		return fmt.Sprintf("Question %s is already finished (%s); nothing changed.", id, status)
	}
}

// WithdrawnConfirmResult formats the confirmation text for withdrawing an ask_user or park_watch card.
func WithdrawnConfirmResult(ix proto.Interaction, summary, reason string) string {
	var head string
	if summary != "" {
		head = fmt.Sprintf("Withdrew question %s (%s): the card is cancelled and no longer waiting.", ix.ID, summary)
	} else {
		head = fmt.Sprintf("Withdrew question %s: the card is cancelled and no longer waiting.", ix.ID)
	}
	if reason != "" {
		return head + " Reason: " + reason
	}
	return head
}

// NotOwnerError returns the uniform cross-origin rejection error without leaking card state.
func NotOwnerError(id string) error {
	return fmt.Errorf("%w: interaction %s belongs to another conversation; only the originating conversation can withdraw it", ErrNotOwner, id)
}

// FormatMessageSendPendingOutcome appends the stable interaction_id and withdrawal hint to a
// non-final WaitingText or ClarifyingText return while preserving the exact prefix required by
// turnread.nonFinalApprovalResult.
func FormatMessageSendPendingOutcome(interactionID, base string) string {
	if interactionID == "" {
		return base
	}
	return base + " (interaction_id: " + interactionID + "; withdraw with ask_user_withdraw if obsolete)"
}

// MessageSendTargetKey builds a deterministic, collision-free destination key for D2 coalescing.
func MessageSendTargetKey(channel, target, replyTo string, replyInThread bool, sourceAccount string) string {
	raw, _ := json.Marshal([]any{
		strings.TrimSpace(channel),
		strings.TrimSpace(target),
		strings.TrimSpace(replyTo),
		replyInThread,
		strings.TrimSpace(sourceAccount),
	})
	return string(raw)
}

// FormatWithdrawOutcome formats the truthful JSON response for a same-origin message_send withdrawal.
func FormatWithdrawOutcome(id, status, reason, outboundEventID string, idempotent bool) string {
	var msg string
	switch status {
	case WithdrawStatusWithdrawn:
		if idempotent {
			msg = fmt.Sprintf("Message approval card %s was already withdrawn; nothing changed.", id)
		} else {
			msg = fmt.Sprintf("Withdrew message_send approval card %s; nothing was sent.", id)
		}
	case WithdrawStatusOwnerEngaged:
		msg = fmt.Sprintf("Cannot withdraw message_send approval card %s: the owner is actively reviewing or clarifying it. Do not send a duplicate message; wait for the owner's decision.", id)
	case WithdrawStatusAlreadySent:
		msg = fmt.Sprintf("Cannot withdraw message_send approval card %s: the message was already sent. Do not resend.", id)
	case WithdrawStatusExecutionInProgress:
		msg = fmt.Sprintf("Cannot withdraw message_send approval card %s: the owner already approved it and delivery is in progress. Do not resend; wait for the outcome.", id)
	case WithdrawStatusExecutionUncertain:
		msg = fmt.Sprintf("Cannot withdraw message_send approval card %s: execution was attempted but its outcome is uncertain. Check current state before retrying; do not assume it was sent or not sent.", id)
	case WithdrawStatusAlreadyDenied:
		msg = fmt.Sprintf("Message approval card %s was already denied by the owner; nothing was sent.", id)
	case WithdrawStatusExpired:
		msg = fmt.Sprintf("Message approval card %s already expired; nothing was sent.", id)
	default:
		msg = fmt.Sprintf("Message approval card %s was already cancelled; nothing was sent.", id)
	}
	raw, _ := json.Marshal(struct {
		InteractionID   string `json:"interaction_id"`
		Status          string `json:"status"`
		Withdrawn       bool   `json:"withdrawn"`
		Idempotent      bool   `json:"idempotent,omitempty"`
		Reason          string `json:"reason,omitempty"`
		OutboundEventID string `json:"outbound_event_id,omitempty"`
		Message         string `json:"message"`
	}{
		InteractionID:   id,
		Status:          status,
		Withdrawn:       status == WithdrawStatusWithdrawn,
		Idempotent:      idempotent,
		Reason:          reason,
		OutboundEventID: outboundEventID,
		Message:         msg,
	})
	return string(raw)
}

func expandAliases(machine string, aliases func(string) []string) []string {
	if aliases == nil {
		return []string{machine}
	}
	out := aliases(machine)
	if len(out) == 0 {
		return []string{machine}
	}
	return out
}

func sameMachineAlias(a, b string, aliases func(string) []string) bool {
	if a == b {
		return true
	}
	if a == "" || b == "" {
		return false
	}
	if slices.Contains(expandAliases(a, aliases), b) {
		return true
	}
	return slices.Contains(expandAliases(b, aliases), a)
}

func (c *Component) resolvePhysicalLogical(ctx context.Context, machine, session string, aliases func(string) []string) (*db.LogicalConversation, error) {
	st, ok := c.host.Store().(logicalConversationReader)
	if !ok || session == "" {
		return nil, nil
	}
	readCtx, cancel := context.WithTimeout(ctx, c.host.HistoryTimeout())
	defer cancel()
	var found *db.LogicalConversation
	for _, alias := range expandAliases(machine, aliases) {
		conv, err := st.LogicalConversation(readCtx, alias, session)
		if err != nil {
			return nil, err
		}
		if conv == nil {
			continue
		}
		if conv.Deleted {
			return nil, db.ErrConversationDeleted
		}
		if found != nil && (found.MachineID != conv.MachineID || found.SessionID != conv.SessionID) {
			return nil, db.ErrConversationEpoch
		}
		found = conv
	}
	return found, nil
}

// ResolveCallerLogicalOrigin resolves an active caller's (physMachine, physSession) to its
// canonical logical conversation root. Deleted logical conversations and retired physical
// segments calling directly are rejected (ok == false).
func (c *Component) ResolveCallerLogicalOrigin(ctx context.Context, physMachine, physSession string, aliases func(string) []string) (logicalMachine, logicalSession string, ok bool) {
	if strings.TrimSpace(physSession) == "" {
		return "", "", false
	}
	conv, err := c.resolvePhysicalLogical(ctx, physMachine, physSession, aliases)
	if err != nil {
		return "", "", false
	}
	if conv == nil {
		return physMachine, physSession, true
	}
	if conv.Deleted {
		return "", "", false
	}
	if len(conv.Segments) > 0 {
		active, hasActive := conv.Active()
		if !hasActive || !sameMachineAlias(active.MachineID, physMachine, aliases) || active.SessionID != physSession {
			return "", "", false
		}
	} else if !sameMachineAlias(conv.MachineID, physMachine, aliases) || conv.SessionID != physSession {
		return "", "", false
	}
	return conv.MachineID, conv.SessionID, true
}

// ResolveCardLogicalOrigin resolves a card's originating logical conversation, preferring
// stored (logicalMachine, logicalSession) and falling back to resolving (machine, session)
// for pre-migration or pre-switch cards (including cards created on now-retired segments of
// the same live logical conversation).
func (c *Component) ResolveCardLogicalOrigin(ctx context.Context, machine, session, storedLM, storedLS string, aliases func(string) []string) (logicalMachine, logicalSession string, ok bool) {
	if storedLM != "" && storedLS != "" {
		return storedLM, storedLS, true
	}
	if strings.TrimSpace(session) == "" {
		return "", "", false
	}
	conv, err := c.resolvePhysicalLogical(ctx, machine, session, aliases)
	if err != nil {
		return "", "", false
	}
	if conv != nil {
		return conv.MachineID, conv.SessionID, true
	}
	return machine, session, true
}

// SameLogicalOrigin reports whether caller and card resolve to the same logical conversation.
func SameLogicalOrigin(callerLM, callerLS, cardLM, cardLS string, aliases func(string) []string) bool {
	return callerLS != "" && callerLS == cardLS && sameMachineAlias(callerLM, cardLM, aliases)
}

// HasLifecycleStore reports whether the configured store supports Postgres CAS lifecycle rows.
func (c *Component) HasLifecycleStore() bool {
	_, ok := c.host.Store().(preparedApprovalLifecycleStore)
	return ok
}

func (c *Component) markComposing(id string, createdAt time.Time) {
	c.composingMu.Lock()
	if c.composing == nil {
		c.composing = map[string]time.Time{}
	}
	c.composing[id] = createdAt.UTC()
	c.composingMu.Unlock()
}

func (c *Component) clearComposing(id string) {
	c.composingMu.Lock()
	delete(c.composing, id)
	c.composingMu.Unlock()
}

// ClearComposing releases in-process live-composing protection for id once the card is
// safely installed in the live fleet map (or aborted).
func (c *Component) ClearComposing(id string) {
	c.clearComposing(id)
}

func canonicalLockMachine(machine string, aliases func(string) []string) string {
	var clean []string
	for _, a := range expandAliases(machine, aliases) {
		if trimmed := strings.TrimSpace(a); trimmed != "" {
			clean = append(clean, trimmed)
		}
	}
	if len(clean) == 0 {
		return strings.TrimSpace(machine)
	}
	return slices.Min(clean)
}

// LockMessageSendOrigin serializes same-origin D2 coalesce checks and card reservation/persistence
// in-process using the canonical minimum alias for logicalMachine. The returned unlock function
// is idempotent and must be called before blocking waits.
func (c *Component) LockMessageSendOrigin(logicalMachine, logicalSession string, aliases func(string) []string) func() {
	lockMachine := canonicalLockMachine(logicalMachine, aliases)
	if lockMachine == "" || logicalSession == "" {
		return func() {}
	}
	key := lockMachine + "\x00" + logicalSession
	c.originLocksMu.Lock()
	if c.originLocks == nil {
		c.originLocks = map[string]*originLockEntry{}
	}
	e := c.originLocks[key]
	if e == nil {
		e = &originLockEntry{}
		c.originLocks[key] = e
	}
	e.refs++
	c.originLocksMu.Unlock()

	e.mu.Lock()
	var once sync.Once
	return func() {
		once.Do(func() {
			e.mu.Unlock()
			c.originLocksMu.Lock()
			e.refs--
			if e.refs == 0 && c.originLocks[key] == e {
				delete(c.originLocks, key)
			}
			c.originLocksMu.Unlock()
		})
	}
}

func (c *Component) isLiveComposing(id string, createdAt time.Time) bool {
	c.composingMu.Lock()
	at, ok := c.composing[id]
	c.composingMu.Unlock()
	return ok && sameTimestampMicro(at, createdAt)
}

// ReserveComposing records an async message_send card in 'composing' state synchronously
// before returning its interaction_id to the model.
func (c *Component) ReserveComposing(
	ctx context.Context,
	ix proto.Interaction,
	logicalMachine, logicalSession, targetKey, draftPayloadHash, outboundEventID, sendID string,
) error {
	st, ok := c.host.Store().(preparedApprovalLifecycleStore)
	if !ok {
		return nil
	}
	c.markComposing(ix.ID, ix.CreatedAt)
	token := sendID + ":" + ix.ID
	if sendID == "" {
		token = "prep:" + ix.ID + ":" + ix.CreatedAt.UTC().Format(time.RFC3339Nano)
	}
	expiresAt := ix.ExpiresAt
	if expiresAt.IsZero() {
		expiresAt = ix.CreatedAt.Add(cmp.Or(c.host.ApprovalWaitingWindow(), 24*time.Hour)).UTC()
	}
	writeCtx, cancel := context.WithTimeout(ctx, c.host.HistoryTimeout())
	defer cancel()
	if err := st.ReservePreparedApprovalComposing(writeCtx, db.PreparedApprovalLifecycle{
		InteractionID:    ix.ID,
		CreatedAt:        ix.CreatedAt,
		ExpiresAt:        expiresAt,
		Family:           approvalops.FamilyMessageSend,
		ToolName:         "message_send",
		MachineID:        ix.MachineID,
		SessionID:        ix.SessionID,
		LogicalMachine:   logicalMachine,
		LogicalSession:   logicalSession,
		TargetKey:        targetKey,
		DraftPayloadHash: draftPayloadHash,
		OutboundEventID:  outboundEventID,
		SendID:           sendID,
		IdempotencyToken: token,
	}); err != nil {
		c.clearComposing(ix.ID)
		return err
	}
	return nil
}

// CancelComposing transitions an aborted in-flight composing reservation to 'cancelled'
// (leaving already-promoted or withdrawn rows untouched).
func (c *Component) CancelComposing(ctx context.Context, id string, createdAt time.Time) {
	c.clearComposing(id)
	if id == "" {
		return
	}
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), c.host.HistoryTimeout())
	defer cancel()
	if lst, ok := c.host.Store().(preparedApprovalLifecycleStore); ok {
		_, _ = lst.CancelComposingPreparedApproval(writeCtx, id, createdAt)
		return
	}
	if st, ok := c.host.Store().(preparedApprovalStore); ok {
		_ = st.FinishPreparedApproval(writeCtx, id, createdAt, db.PreparedApprovalCancelled)
	}
}

// IsWithdrawn reports whether id's durable row is already in terminal 'withdrawn' state.
func (c *Component) IsWithdrawn(ctx context.Context, id string) bool {
	st, ok := c.host.Store().(preparedApprovalLifecycleStore)
	if !ok || id == "" {
		return false
	}
	readCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), c.host.HistoryTimeout())
	defer cancel()
	rec, found, err := st.GetPreparedApprovalLifecycle(readCtx, id)
	return err == nil && found && rec.State == db.PreparedApprovalWithdrawn
}

func (c *Component) prepareDurableEnvelope(ix proto.Interaction, op approvalops.Operation) (approvalops.Durable, []byte, bool) {
	if op.Durable == nil {
		return approvalops.Durable{}, nil, false
	}
	d := *op.Durable
	if !c.hasPreparedExecutor(d.Family()) {
		return approvalops.Durable{}, nil, false
	}
	d = d.WithOrigin(cmp.Or(d.MachineID(), ix.MachineID), cmp.Or(d.SessionID(), ix.SessionID)).
		WithPolicy(cmp.Or(d.DecisionClass(), ix.DecisionClass), d.Private() || ix.Private, d.Redacted()).
		WithOccurrence(ix.ID, ix.CreatedAt, ix.ExpiresAt).
		WithOutcomeText(
			cmp.Or(d.Replacement(), op.Replacement),
			cmp.Or(d.Denied(), op.Denied),
			cmp.Or(d.Unanswered(), op.Unanswered),
		)
	if d.IdempotencyToken() == "" {
		d = d.WithIdempotencyToken("prep:" + ix.ID + ":" + ix.CreatedAt.UTC().Format(time.RFC3339Nano))
	}
	envelope, err := json.Marshal(d)
	if err != nil {
		c.host.Logf("durable approval %s: marshal refused: %v", ix.ID, err)
		return approvalops.Durable{}, nil, false
	}
	return d, envelope, true
}

func extractMessageSendTracking(d approvalops.Durable) (targetKey, draftPayloadHash, outboundEventID, sendID string) {
	if d.Family() != approvalops.FamilyMessageSend {
		return "", "", "", ""
	}
	var args struct {
		Channel       string `json:"channel"`
		Target        string `json:"target"`
		ReplyTo       string `json:"reply_to"`
		ReplyInThread bool   `json:"reply_in_thread"`
		SourceAccount string `json:"source_account"`
	}
	if json.Unmarshal(d.CanonicalArgs(), &args) == nil && (args.Channel != "" || args.Target != "") {
		targetKey = MessageSendTargetKey(args.Channel, args.Target, args.ReplyTo, args.ReplyInThread, args.SourceAccount)
	}
	var meta struct {
		SendID            string `json:"send_id"`
		EventID           string `json:"outbound_event_id"`
		BaselineDraftHash string `json:"baseline_draft_hash"`
		DraftPayloadHash  string `json:"draft_payload_hash"`
	}
	if json.Unmarshal(d.Meta(), &meta) == nil {
		sendID = meta.SendID
		outboundEventID = meta.EventID
		draftPayloadHash = cmp.Or(meta.BaselineDraftHash, meta.DraftPayloadHash)
	}
	return targetKey, draftPayloadHash, outboundEventID, sendID
}

// PersistTracked persists a durable prepared approval descriptor together with its
// message_send tracking metadata when supported by the store.
func (c *Component) PersistTracked(ctx context.Context, ix proto.Interaction, op approvalops.Operation, aliases func(string) []string) (*approvalops.Durable, bool) {
	st, ok := c.host.Store().(preparedApprovalStore)
	if !ok {
		return nil, false
	}
	d, envelope, valid := c.prepareDurableEnvelope(ix, op)
	if !valid {
		return nil, false
	}
	writeCtx, cancel := context.WithTimeout(ctx, c.host.HistoryTimeout())
	defer cancel()
	if lst, hasLC := st.(preparedApprovalLifecycleStore); hasLC && d.Family() == approvalops.FamilyMessageSend {
		lm, ls, okOrigin := c.ResolveCardLogicalOrigin(ctx, d.MachineID(), d.SessionID(), "", "", aliases)
		if !okOrigin {
			lm, ls = d.MachineID(), d.SessionID()
		}
		targetKey, draftHash, eventID, sendID := extractMessageSendTracking(d)
		if err := lst.SavePreparedApprovalTracked(writeCtx, db.PreparedApprovalLifecycle{
			InteractionID:    ix.ID,
			CreatedAt:        ix.CreatedAt,
			ExpiresAt:        ix.ExpiresAt,
			Family:           d.Family(),
			ToolName:         d.ToolName(),
			MachineID:        d.MachineID(),
			SessionID:        d.SessionID(),
			LogicalMachine:   lm,
			LogicalSession:   ls,
			TargetKey:        targetKey,
			DraftPayloadHash: draftHash,
			OutboundEventID:  eventID,
			SendID:           sendID,
			IdempotencyToken: d.IdempotencyToken(),
			Envelope:         envelope,
		}); err != nil {
			c.host.Logf("durable approval %s: save tracked failed: %v", ix.ID, err)
			return nil, false
		}
		return &d, true
	}
	if err := st.SavePreparedApproval(writeCtx, ix.ID, ix.CreatedAt, ix.ExpiresAt,
		d.Family(), d.ToolName(), d.MachineID(), d.SessionID(), d.IdempotencyToken(), envelope); err != nil {
		c.host.Logf("durable approval %s: save failed: %v", ix.ID, err)
		return nil, false
	}
	return &d, true
}

// PromoteOrPersist atomically promotes a 'composing' message_send reservation to 'pending'
// (aborting with ErrWithdrawn if withdrawn while composing), falling back to PersistTracked
// when no composing row existed or the store does not implement lifecycle CAS. On success, the
// caller must call ClearComposing(ix.ID) after installing the live card in the fleet map.
func (c *Component) PromoteOrPersist(ctx context.Context, ix proto.Interaction, op approvalops.Operation, aliases func(string) []string) (*approvalops.Durable, bool, error) {
	d, envelope, valid := c.prepareDurableEnvelope(ix, op)
	if !valid {
		c.clearComposing(ix.ID)
		return nil, false, nil
	}
	lst, hasLC := c.host.Store().(preparedApprovalLifecycleStore)
	if hasLC && d.Family() == approvalops.FamilyMessageSend {
		writeCtx, cancel := context.WithTimeout(ctx, c.host.HistoryTimeout())
		promoted, state, err := lst.PromotePreparedApprovalFromComposing(writeCtx, ix.ID, ix.CreatedAt, ix.ExpiresAt, envelope)
		cancel()
		if err != nil {
			c.clearComposing(ix.ID)
			return nil, false, err
		}
		if promoted {
			return &d, true, nil
		}
		if state == db.PreparedApprovalWithdrawn {
			c.clearComposing(ix.ID)
			return nil, false, ErrWithdrawn
		}
		if state != "" {
			c.clearComposing(ix.ID)
			return nil, false, fmt.Errorf("prepared approval %s is no longer composing (%s)", ix.ID, state)
		}
	}
	saved, ok := c.PersistTracked(ctx, ix, op, aliases)
	if !ok {
		c.clearComposing(ix.ID)
	}
	return saved, ok, nil
}

// WithdrawCAS runs the Postgres CAS withdrawal on a composing or unexpired pending row.
func (c *Component) WithdrawCAS(ctx context.Context, id, reason string, now time.Time) (bool, db.PreparedApprovalLifecycle, bool, error) {
	st, ok := c.host.Store().(preparedApprovalLifecycleStore)
	if !ok {
		return false, db.PreparedApprovalLifecycle{}, false, nil
	}
	writeCtx, cancel := context.WithTimeout(ctx, c.host.HistoryTimeout())
	defer cancel()
	won, row, found, err := st.WithdrawPreparedApproval(writeCtx, id, reason, now)
	if err == nil && (won || (found && row.State != db.PreparedApprovalComposing)) {
		c.clearComposing(id)
	}
	return won, row, found, err
}

// WithdrawLive performs the durable CAS withdrawal for a live in-memory message_send card,
// falling back gracefully for legacy or non-durable stores without WithdrawPreparedApproval.
func (c *Component) WithdrawLive(ctx context.Context, id string, ix proto.Interaction, hasDurable bool, reason string, now time.Time) (bool, db.PreparedApprovalLifecycle, bool, error) {
	if hasDurable && c.HasLifecycleStore() {
		return c.WithdrawCAS(ctx, id, reason, now)
	}
	if !ix.ExpiresAt.IsZero() && !ix.ExpiresAt.After(now) {
		return false, db.PreparedApprovalLifecycle{InteractionID: id, State: db.PreparedApprovalExpired}, true, nil
	}
	if hasDurable {
		if st, ok := c.host.Store().(preparedApprovalStore); ok {
			readCtx, cancel := context.WithTimeout(ctx, c.host.HistoryTimeout())
			state, createdAt, expiresAt, env, found, err := st.GetPreparedApproval(readCtx, id)
			cancel()
			if err != nil {
				return false, db.PreparedApprovalLifecycle{}, false, err
			}
			if found && (state != db.PreparedApprovalPending || !expiresAt.After(now)) {
				return false, db.PreparedApprovalLifecycle{InteractionID: id, CreatedAt: createdAt, ExpiresAt: expiresAt, State: state, Envelope: env}, true, nil
			}
			if found {
				writeCtx, wCancel := context.WithTimeout(ctx, c.host.HistoryTimeout())
				_ = st.FinishPreparedApproval(writeCtx, id, createdAt, db.PreparedApprovalCancelled)
				wCancel()
			}
		}
	}
	return true, db.PreparedApprovalLifecycle{InteractionID: id, State: db.PreparedApprovalWithdrawn, WithdrawReason: reason}, false, nil
}

// AuthorizeMessageSendWithdraw enforces the strict security ordering for message_send
// withdrawal: (1) whitelist check, (2) LogicalConversation same-origin check (uniform
// NotOwnerError without leaking state/body/event ID), and (3) non-empty reason check.
func (c *Component) AuthorizeMessageSendWithdraw(
	ctx context.Context,
	id, physMachine, physSession, reason string,
	liveIx *proto.Interaction,
	aliases func(string) []string,
) (row db.PreparedApprovalLifecycle, hasRow bool, rec *db.InteractionRecord, err error) {
	row, hasRow, err = c.GetLifecycle(ctx, id)
	if err != nil {
		return db.PreparedApprovalLifecycle{}, false, nil, err
	}
	if hasRow && !MessageSendDurableRow(row) {
		return db.PreparedApprovalLifecycle{}, false, nil, fmt.Errorf("interaction %s is not an ask_user or message_send card; only the user can decide it", id)
	}
	if liveIx == nil && !hasRow {
		rec, err = c.readInteractionRecord(ctx, id)
		if err != nil {
			return db.PreparedApprovalLifecycle{}, false, nil, err
		}
		if rec == nil || !MessageSendOwnCard(rec.Interaction) {
			return db.PreparedApprovalLifecycle{}, false, nil, fmt.Errorf("interaction %s is not a withdrawable message_send card", id)
		}
	}
	callerLM, callerLS, callerOK := c.ResolveCallerLogicalOrigin(ctx, physMachine, physSession, aliases)
	if !callerOK {
		return db.PreparedApprovalLifecycle{}, false, nil, NotOwnerError(id)
	}
	var cardM, cardS, storedLM, storedLS string
	switch {
	case hasRow:
		cardM, cardS, storedLM, storedLS = row.MachineID, row.SessionID, row.LogicalMachine, row.LogicalSession
	case liveIx != nil:
		cardM, cardS = liveIx.MachineID, liveIx.SessionID
	default:
		cardM, cardS = rec.Interaction.MachineID, rec.Interaction.SessionID
	}
	cardLM, cardLS, cardOK := c.ResolveCardLogicalOrigin(ctx, cardM, cardS, storedLM, storedLS, aliases)
	if !cardOK || !SameLogicalOrigin(callerLM, callerLS, cardLM, cardLS, aliases) {
		return db.PreparedApprovalLifecycle{}, false, nil, NotOwnerError(id)
	}
	if strings.TrimSpace(reason) == "" {
		return db.PreparedApprovalLifecycle{}, false, nil, ErrReasonRequired
	}
	return row, hasRow, rec, nil
}

func (c *Component) finishLogicalInteractionRoute(ctx context.Context, id string) {
	if id == "" {
		return
	}
	if routes, ok := c.host.Store().(logicalInteractionFinisher); ok {
		routeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), c.host.HistoryTimeout())
		_ = routes.FinishConversationInteraction(routeCtx, id)
		cancel()
	}
}

func (c *Component) abortJournalEntry(ctx context.Context, ix proto.Interaction, abortJournal func(context.Context, proto.Interaction)) {
	if abortJournal != nil {
		abortJournal(context.WithoutCancel(ctx), ix)
		return
	}
	if setStore, ok := c.host.Store().(settingStore); ok {
		var jb JournalBook
		jCtx, jCancel := context.WithTimeout(context.WithoutCancel(ctx), c.host.HistoryTimeout())
		if jb.Load(jCtx, setStore) == nil {
			_ = jb.Aborted(jCtx, setStore, ix)
		}
		jCancel()
	}
}

func (c *Component) finishWithdrawnOccurrence(ctx context.Context, ix proto.Interaction, r *proto.Resolution) (matched bool, err error) {
	if st, ok := c.host.Store().(occurrenceInteractionFinisher); ok {
		writeCtx, cancel := context.WithTimeout(db.WithEndedBy(context.WithoutCancel(ctx), db.EndedByWithdrawn), c.host.HistoryTimeout())
		matched, currentTerminal, ferr := st.FinishInteractionOccurrence(writeCtx, ix, "cancelled", r)
		cancel()
		if ferr != nil {
			if currentTerminal {
				// Exact occurrence is already terminal in interactions with another status;
				// retrying a pending->cancelled write cannot succeed, and we must neither
				// clear a newer route nor emit a conflicting withdrawn notification.
				return false, nil
			}
			return false, ferr
		}
		return matched, nil
	}
	if rerr := c.host.RecordEndBy(ix, "cancelled", db.EndedByWithdrawn, r); rerr != nil {
		return false, rerr
	}
	return true, nil
}

// finalizeWithdrawnInteraction verifies and writes the exact withdrawn interaction occurrence
// BEFORE cleaning up the ID-scoped logical route, aborting any surviving recovery journal,
// or emitting TellResolved / channel end notifications.
//
//   - Transient DB error -> returns err immediately with journal, route, and notifications untouched.
//   - Superseded occurrence (matched == false, err == nil) -> preserves any replacement occurrence
//     and its route, clears only this occurrence's card notice, and aborts only its journal entry.
//   - Exact occurrence finalized (matched == true, err == nil) -> clears card notice, aborts any
//     surviving journal entry, finishes the logical route, emits TellResolved, and calls onFinalized.
func (c *Component) finalizeWithdrawnInteraction(
	ctx context.Context,
	ix proto.Interaction,
	journalIx *proto.Interaction,
	abortJournal func(context.Context, proto.Interaction),
	onFinalized func(proto.Interaction, proto.Resolution),
) error {
	r := proto.Resolution{Dismiss: true, Reason: proto.DismissedWithdrawn}
	matched, err := c.finishWithdrawnOccurrence(ctx, ix, &r)
	if err != nil {
		return err
	}
	c.ClearCardNotice(ix.ID, ix.CreatedAt)
	if journalIx != nil {
		c.abortJournalEntry(ctx, *journalIx, abortJournal)
	}
	if !matched {
		return nil
	}
	c.finishLogicalInteractionRoute(ctx, ix.ID)
	c.host.TellResolved(assistantwire.FleetResolved{ID: assistantwire.FleetResolvedID(ix.ID), CreatedAt: ix.CreatedAt})
	if onFinalized != nil {
		onFinalized(ix, r)
	}
	return nil
}

// WithdrawNonLiveMessageSend runs the composing/terminal DB CAS path for an already-authorized
// message_send card that is not currently live in the fleet pending map. When the CAS wins on
// a materialized pending card (for example owned by another manager process), it also finalizes
// the exact interaction occurrence, finishes its logical route, and emits TellResolved.
func (c *Component) WithdrawNonLiveMessageSend(
	ctx context.Context,
	id, reason string,
	rec *db.InteractionRecord,
	now time.Time,
	abortJournal func(context.Context, proto.Interaction),
	onFinalized func(proto.Interaction, proto.Resolution),
) (string, error) {
	if c.HasLifecycleStore() {
		won, casRow, casFound, err := c.WithdrawCAS(ctx, id, reason, now)
		if err != nil {
			return "", err
		}
		if won {
			createdAt := casRow.CreatedAt
			var d approvalops.Durable
			hasDurable := len(casRow.Envelope) > 0 && json.Unmarshal(casRow.Envelope, &d) == nil && d.Family() != ""
			if hasDurable && !d.CreatedAt().IsZero() {
				createdAt = d.CreatedAt()
			}
			var recErr error
			if rec == nil {
				rec, recErr = c.readInteractionRecord(ctx, id)
			}
			ix := proto.Interaction{
				ID: casRow.InteractionID, MachineID: casRow.MachineID, SessionID: casRow.SessionID,
				Kind: proto.IxPermission, ToolName: cmp.Or(casRow.ToolName, "message_send"), CreatedAt: createdAt,
			}
			if hasDurable {
				ix.MachineID = cmp.Or(d.MachineID(), ix.MachineID)
				ix.SessionID = cmp.Or(d.SessionID(), ix.SessionID)
				ix.ToolName = cmp.Or(d.ToolName(), ix.ToolName)
				ix.DecisionClass = d.DecisionClass()
				ix.Private = d.Private()
			}
			recMatched := rec != nil && sameInteractionOrigin(ix, rec.Interaction) &&
				(sameTimestampMicro(rec.Interaction.CreatedAt, createdAt) || sameTimestampMicro(rec.Interaction.CreatedAt, casRow.CreatedAt))
			if recMatched {
				ix = rec.Interaction
			}
			journalIx := ix
			if hasDurable || recMatched {
				if ferr := c.finalizeWithdrawnInteraction(ctx, ix, &journalIx, abortJournal, onFinalized); ferr != nil {
					c.host.Logf("finalize withdrawn message_send %s: %v", id, ferr)
				}
			} else {
				c.ClearCardNotice(ix.ID, ix.CreatedAt)
				if recErr == nil {
					c.abortJournalEntry(ctx, journalIx, abortJournal)
				} else {
					c.host.Logf("read withdrawn message_send %s before journal abort: %v", id, recErr)
				}
			}
			return FormatWithdrawOutcome(id, WithdrawStatusWithdrawn, reason, "", false), nil
		}
		if casFound {
			return c.ClassifyEndedMessageSend(ctx, id, &casRow, rec, now)
		}
	}
	return c.ClassifyEndedMessageSend(ctx, id, nil, rec, now)
}

// ParseWithdrawArgs decodes and validates ask_user_withdraw tool arguments.
func ParseWithdrawArgs(self string, args json.RawMessage, clipReason func(string) string) (id, reason string, err error) {
	var a struct {
		InteractionID string `json:"interaction_id"`
		Reason        string `json:"reason"`
	}
	if err := json.Unmarshal(args, &a); err != nil {
		return "", "", err
	}
	if strings.TrimSpace(self) == "" {
		return "", "", errors.New("ask_user_withdraw requires an originating conversation")
	}
	id = strings.TrimSpace(a.InteractionID)
	if id == "" {
		return "", "", errors.New("interaction_id is required")
	}
	if clipReason != nil {
		reason = clipReason(a.Reason)
	} else {
		reason = strings.TrimSpace(a.Reason)
	}
	return id, reason, nil
}

// WithdrawMessageSend executes the full same-origin withdrawal state machine for a
// message_send card across live pending cards, composing reservations, and terminal rows.
func (c *Component) WithdrawMessageSend(
	ctx context.Context,
	id, physM, physS, reason string,
	aliases func(string) []string,
	liveIx *proto.Interaction,
	releaseAdmission func(),
	acquireLive func() (action string, ix proto.Interaction, hasDurable bool, wait <-chan struct{}, commit func(), rollback func()),
	abortJournal func(context.Context, proto.Interaction),
	onNonLiveFinalized func(proto.Interaction, proto.Resolution),
) (string, error) {
	_, _, rec, err := c.AuthorizeMessageSendWithdraw(ctx, id, physM, physS, reason, liveIx, aliases)
	if err != nil {
		return "", err
	}
	for {
		action, ix, hasDurable, wait, commit, rollback := acquireLive()
		switch action {
		case "none":
			return c.WithdrawNonLiveMessageSend(ctx, id, reason, rec, time.Now().UTC(), abortJournal, onNonLiveFinalized)
		case "settled":
			if releaseAdmission != nil {
				releaseAdmission()
			}
			settled := true
			if wait != nil {
				timer := time.NewTimer(settledWaitTimeout)
				select {
				case <-wait:
				case <-timer.C:
					settled = false
				case <-ctx.Done():
					timer.Stop()
					return "", ctx.Err()
				}
				timer.Stop()
			}
			row, hasRow, lcErr := c.GetLifecycle(ctx, id)
			if lcErr != nil {
				return "", lcErr
			}
			if !settled && (!hasRow || row.State == db.PreparedApprovalExecuting || row.State == db.PreparedApprovalPending) {
				return FormatWithdrawOutcome(id, WithdrawStatusExecutionInProgress, "", "", false), nil
			}
			var rowPtr *db.PreparedApprovalLifecycle
			if hasRow {
				rowPtr = &row
			}
			return c.ClassifyEndedMessageSend(ctx, id, rowPtr, rec, time.Now().UTC())
		case "wait":
			select {
			case <-wait:
			case <-ctx.Done():
				return "", ctx.Err()
			}
		case "owner_engaged":
			return FormatWithdrawOutcome(id, WithdrawStatusOwnerEngaged, "", "", false), nil
		case "fenced":
			won, casRow, casFound, casErr := c.WithdrawLive(ctx, id, ix, hasDurable, reason, time.Now().UTC())
			if casErr != nil || !won {
				if rollback != nil {
					rollback()
				}
				if casErr != nil {
					return "", casErr
				}
				var rowPtr *db.PreparedApprovalLifecycle
				if casFound {
					rowPtr = &casRow
				}
				return c.ClassifyEndedMessageSend(ctx, id, rowPtr, rec, time.Now().UTC())
			}
			c.ClearCardNotice(id, ix.CreatedAt)
			if commit != nil {
				commit()
			}
			return FormatWithdrawOutcome(id, WithdrawStatusWithdrawn, reason, "", false), nil
		default:
			return "", fmt.Errorf("interaction %s is not a withdrawable message_send card", id)
		}
	}
}

// WithdrawOneShotMessageSend handles same-origin withdrawal for a live one-shot message_send
// card stored in the service's question map (when waitPreparedCard fell back to s.ask).
func (c *Component) WithdrawOneShotMessageSend(
	ctx context.Context,
	ix proto.Interaction,
	physM, physS, reason string,
	aliases func(string) []string,
	errNotPending error,
	claim func() (status string, prevReason string),
	resolve func(string, proto.Resolution) error,
	endedStatus func(context.Context, string, error) string,
	revert func(),
	deliverLocal func(proto.Resolution) bool,
	finalize func(proto.Resolution),
) (string, error) {
	_, _, _, err := c.AuthorizeMessageSendWithdraw(ctx, ix.ID, physM, physS, reason, &ix, aliases)
	if err != nil {
		return "", err
	}
	status, prevReason := claim()
	switch status {
	case "withdrawn":
		return FormatWithdrawOutcome(ix.ID, WithdrawStatusWithdrawn, prevReason, "", true), nil
	case "answered":
		out, err := c.classifyOneShotEnded(ctx, ix.ID, "executing")
		return out, err
	case "gone":
		return c.classifyOneShotEnded(ctx, ix.ID, "")
	}
	cancelRes := WithdrawResolution(ix)
	if rErr := resolve(ix.ID, cancelRes); rErr != nil {
		if !errors.Is(rErr, errNotPending) {
			revert()
			return "", rErr
		}
		if ended := endedStatus(ctx, ix.ID, rErr); ended != "" && ended != "pending" {
			revert()
			return c.classifyOneShotEnded(ctx, ix.ID, ended)
		}
		if !deliverLocal(cancelRes) {
			revert()
			return c.classifyOneShotEnded(ctx, ix.ID, "executing")
		}
		return FormatWithdrawOutcome(ix.ID, WithdrawStatusWithdrawn, reason, "", false), nil
	}
	finalize(cancelRes)
	return FormatWithdrawOutcome(ix.ID, WithdrawStatusWithdrawn, reason, "", false), nil
}

func (c *Component) classifyOneShotEnded(ctx context.Context, id, fallbackStatus string) (string, error) {
	now := time.Now().UTC()
	row, hasRow, err := c.GetLifecycle(ctx, id)
	if err != nil {
		return "", err
	}
	if hasRow {
		return c.ClassifyEndedMessageSend(ctx, id, &row, nil, now)
	}
	rec, err := c.readInteractionRecord(ctx, id)
	if err != nil {
		return "", err
	}
	if rec != nil {
		return c.ClassifyEndedMessageSend(ctx, id, nil, rec, now)
	}
	switch fallbackStatus {
	case "expired":
		return FormatWithdrawOutcome(id, WithdrawStatusExpired, "", "", false), nil
	case "resolved":
		return FormatWithdrawOutcome(id, WithdrawStatusAlreadySent, "", "", false), nil
	case "executing":
		return FormatWithdrawOutcome(id, WithdrawStatusExecutionInProgress, "", "", false), nil
	default:
		return FormatWithdrawOutcome(id, WithdrawStatusCancelled, "", "", false), nil
	}
}

// PrepareMessageSendForOrigin resolves a caller's logical conversation identity, acquires an
// in-process per-logical-origin serialization lock, and runs D2 same-origin pending-only
// coalescing before creating a new message_send approval card. When coalescedID == "" and
// err == nil, the caller owns unlockOrigin and must invoke it once registered or on return.
func (c *Component) PrepareMessageSendForOrigin(
	ctx context.Context,
	machine, session, physM, physS, targetKey, draftHash, sendID string,
	aliases func(string) []string,
	hasClarifyReplace func(string) bool,
) (logicalMachine, logicalSession, coalescedID string, unlockOrigin func(), err error) {
	unlockOrigin = func() {}
	logicalMachine, logicalSession = machine, session
	if strings.TrimSpace(session) != "" {
		lm, ls, okOrigin := c.ResolveCallerLogicalOrigin(ctx, physM, physS, aliases)
		if !okOrigin {
			return "", "", "", unlockOrigin, errors.New("this conversation is no longer active")
		}
		logicalMachine, logicalSession = lm, ls
	}
	unlock := c.LockMessageSendOrigin(logicalMachine, logicalSession, aliases)
	coalescedID, err = c.CheckMessageSendCoalesce(ctx, logicalMachine, logicalSession, targetKey, draftHash, sendID, time.Now().UTC(), aliases, hasClarifyReplace)
	if err != nil || coalescedID != "" {
		unlock()
		return logicalMachine, logicalSession, coalescedID, unlockOrigin, err
	}
	return logicalMachine, logicalSession, "", unlock, nil
}

// ReserveComposingWithJournal atomically reserves an async composing row (using Postgres
// advisory xact lock check-and-reserve when supported) and starts its placeholder journal entry,
// cancelling the reservation if journal persistence fails. If a concurrent process won the
// origin check in Postgres, coalescedID names the winning active card and err is nil.
func (c *Component) ReserveComposingWithJournal(
	ctx context.Context,
	ix proto.Interaction,
	lm, ls, targetKey, draftHash, eventID, sendID string,
	aliases func(string) []string,
	hasClarifyReplace func(string) bool,
	startJournal func(context.Context, proto.Interaction) error,
) (coalescedID string, err error) {
	if checkedStore, ok := c.host.Store().(preparedApprovalCheckedReserveStore); ok && lm != "" && ls != "" {
		c.markComposing(ix.ID, ix.CreatedAt)
		token := sendID + ":" + ix.ID
		if sendID == "" {
			token = "prep:" + ix.ID + ":" + ix.CreatedAt.UTC().Format(time.RFC3339Nano)
		}
		expiresAt := ix.ExpiresAt
		if expiresAt.IsZero() {
			expiresAt = ix.CreatedAt.Add(cmp.Or(c.host.ApprovalWaitingWindow(), 24*time.Hour)).UTC()
		}
		now := time.Now().UTC()
		reserveRec := db.PreparedApprovalLifecycle{
			InteractionID: ix.ID, CreatedAt: ix.CreatedAt, ExpiresAt: expiresAt,
			Family: approvalops.FamilyMessageSend, ToolName: "message_send",
			MachineID: ix.MachineID, SessionID: ix.SessionID,
			LogicalMachine: lm, LogicalSession: ls, TargetKey: targetKey, DraftPayloadHash: draftHash,
			OutboundEventID: eventID, SendID: sendID, IdempotencyToken: token,
		}
		writeCtx, cancel := context.WithTimeout(ctx, c.host.HistoryTimeout())
		bySendID, byHash, reserved, rErr := checkedStore.ReservePreparedApprovalComposingChecked(writeCtx, reserveRec, expandAliases(lm, aliases), "", now)
		cancel()
		if rErr != nil {
			c.clearComposing(ix.ID)
			return "", rErr
		}
		if !reserved {
			c.clearComposing(ix.ID)
			cid, evalErr := evaluateMessageSendCoalesce(bySendID, byHash, targetKey, draftHash, now, hasClarifyReplace)
			if evalErr != nil || cid != "" {
				return cid, evalErr
			}
			// Only retry with allowReplaceID when bySendID is an active clarify-replacement card.
			if bySendID == nil || hasClarifyReplace == nil || !hasClarifyReplace(bySendID.InteractionID) {
				return "", fmt.Errorf("%w: message_send composing reservation did not succeed for %s; retry with current state", ErrMessageSendConflict, ix.ID)
			}
			c.markComposing(ix.ID, ix.CreatedAt)
			now2 := time.Now().UTC()
			wCtx2, c2 := context.WithTimeout(ctx, c.host.HistoryTimeout())
			byS2, byH2, res2, err2 := checkedStore.ReservePreparedApprovalComposingChecked(wCtx2, reserveRec, expandAliases(lm, aliases), bySendID.InteractionID, now2)
			c2()
			if err2 != nil {
				c.clearComposing(ix.ID)
				return "", err2
			}
			if !res2 {
				c.clearComposing(ix.ID)
				cid2, evalErr2 := evaluateMessageSendCoalesce(byS2, byH2, targetKey, draftHash, now2, hasClarifyReplace)
				if evalErr2 != nil || cid2 != "" {
					return cid2, evalErr2
				}
				return "", fmt.Errorf("%w: message_send composing reservation did not succeed for %s; retry with current state", ErrMessageSendConflict, ix.ID)
			}
		}
	} else if err := c.ReserveComposing(ctx, ix, lm, ls, targetKey, draftHash, eventID, sendID); err != nil {
		return "", err
	}
	if err := startJournal(ctx, ix); err != nil {
		c.CancelComposing(ctx, ix.ID, ix.CreatedAt)
		return "", err
	}
	return "", nil
}

// Once wraps fn so it runs at most once.
func Once(fn func()) func() {
	var once sync.Once
	return func() {
		if fn != nil {
			once.Do(fn)
		}
	}
}

// NewMessageSendPlaceholderIx constructs the composing placeholder interaction for async message_send.
func NewMessageSendPlaceholderIx(id, machine, session, summary string, private bool, createdAt time.Time, waitWindow time.Duration) proto.Interaction {
	return proto.Interaction{
		ID: id, MachineID: machine, SessionID: session, Kind: proto.IxPermission, ToolName: "message_send",
		Summary: summary, Private: private, CreatedAt: createdAt, ExpiresAt: createdAt.Add(waitWindow), Resumable: true,
	}
}

// HandleAsyncReserveFailure classifies an async compose submission failure after a composing
// reservation attempt, aborting if withdrawn or cancelling the stale reservation before sync fallback.
func (c *Component) HandleAsyncReserveFailure(ctx context.Context, id string, createdAt time.Time, reserveAttempted bool, raceCoalescedID string, asyncErr error) (coalescedID string, needFreshID bool, err error) {
	if raceCoalescedID != "" {
		return raceCoalescedID, false, nil
	}
	if errors.Is(asyncErr, ErrAlreadyAttempted) {
		return "", false, ErrAlreadyAttempted
	}
	if errors.Is(asyncErr, ErrMessageSendConflict) {
		return "", false, asyncErr
	}
	if reserveAttempted {
		if c.IsWithdrawn(ctx, id) {
			return "", false, ErrWithdrawn
		}
		c.CancelComposing(ctx, id, createdAt)
		return "", true, nil
	}
	return "", false, nil
}

// CancelAsyncPlaceholder cancels an aborted composing placeholder without bouncing a
// self-relay notice if the originating conversation already withdrew it.
func (c *Component) CancelAsyncPlaceholder(
	ctx context.Context,
	ix proto.Interaction,
	abortJournal func(context.Context, proto.Interaction),
	finishCancel func(context.Context, proto.Interaction),
) {
	if c.IsWithdrawn(ctx, ix.ID) {
		abortJournal(ctx, ix)
		return
	}
	c.CancelComposing(ctx, ix.ID, ix.CreatedAt)
	finishCancel(ctx, ix)
}

// RunQuestionWithdraw executes the resolution and fallback delivery sequence for an
// active ask_user or park_watch question withdrawal.
func RunQuestionWithdraw(
	ctx context.Context,
	ix proto.Interaction,
	summary string,
	later bool,
	reason string,
	errNotPending error,
	resolve func(string, proto.Resolution) error,
	endedStatus func(context.Context, string, error) string,
	revert func(ended string),
	deliverLocal func(proto.Resolution) bool,
	finalize func(proto.Resolution),
) (string, error) {
	cancelRes := WithdrawResolution(ix)
	if err := resolve(ix.ID, cancelRes); err != nil {
		if !errors.Is(err, errNotPending) {
			revert("")
			return "", err
		}
		if ended := endedStatus(ctx, ix.ID, err); ended != "" && ended != "pending" {
			revert(ended)
			return AlreadyTerminalWithdrawResult(ix.ID, ended, ""), nil
		}
		if !later {
			if !deliverLocal(cancelRes) {
				return AlreadyTerminalWithdrawResult(ix.ID, "resolved", ""), nil
			}
			return WithdrawnConfirmResult(ix, summary, reason), nil
		}
	}
	finalize(cancelRes)
	return WithdrawnConfirmResult(ix, summary, reason), nil
}

// WithdrawPendingAskCard resolves a pending ask_user or park_watch card on the fleet queue.
func WithdrawPendingAskCard(
	ctx context.Context,
	ix proto.Interaction,
	machine, self, summary, reason string,
	errNotPending error,
	resolve func(string, proto.Resolution) error,
	endedStatus func(context.Context, string, error) string,
	recordTerminal func(proto.Interaction, string, string),
) (string, error) {
	if err := ValidateAskUserOrigin(ix, machine, self); err != nil {
		return "", err
	}
	if err := resolve(ix.ID, WithdrawResolution(ix)); err != nil {
		if errors.Is(err, errNotPending) {
			ended := cmp.Or(endedStatus(ctx, ix.ID, err), "cancelled")
			recordTerminal(ix, ended, "")
			return AlreadyTerminalWithdrawResult(ix.ID, ended, ""), nil
		}
		return "", err
	}
	recordTerminal(ix, "cancelled", reason)
	return WithdrawnConfirmResult(ix, summary, reason), nil
}

// LookupNonLiveWithdraw resolves a non-live withdrawal target across prepared_approvals,
// interaction history, and the in-memory terminal question cache. It returns routeMessageSend=true
// when the target is a whitelisted message_send card.
func (c *Component) LookupNonLiveWithdraw(
	ctx context.Context,
	id, machine, self string,
	hasTerm bool,
	termMachine, termSession, termStatus, termReason string,
) (out string, routeMessageSend bool, err error) {
	row, hasRow, err := c.GetLifecycle(ctx, id)
	if err != nil {
		return "", false, err
	}
	if hasRow {
		if MessageSendDurableRow(row) {
			return "", true, nil
		}
		return "", false, fmt.Errorf("interaction %s is not an ask_user or message_send card; only the user can decide it", id)
	}
	rec, recErr := c.readInteractionRecord(ctx, id)
	if recErr != nil {
		return "", false, recErr
	}
	if rec != nil {
		if MessageSendOwnCard(rec.Interaction) {
			return "", true, nil
		}
		if err := ValidateAskUserOrigin(rec.Interaction, machine, self); err != nil {
			return "", false, err
		}
		if rec.Status != "" && rec.Status != "pending" {
			storedReason := ""
			if hasTerm && termMachine == machine && termSession == self {
				storedReason = termReason
			}
			return AlreadyTerminalWithdrawResult(id, rec.Status, storedReason), false, nil
		}
	}
	if hasTerm {
		if termSession != self || termMachine != machine {
			return "", false, fmt.Errorf("interaction %s belongs to another conversation; only the originating conversation can withdraw it", id)
		}
		return AlreadyTerminalWithdrawResult(id, termStatus, termReason), false, nil
	}
	return "", false, fmt.Errorf("no pending ask_user question %s", id)
}

// GetLifecycle loads a prepared_approvals lifecycle row when supported by the store.
func (c *Component) GetLifecycle(ctx context.Context, id string) (db.PreparedApprovalLifecycle, bool, error) {
	st, ok := c.host.Store().(preparedApprovalLifecycleStore)
	if !ok {
		return db.PreparedApprovalLifecycle{}, false, nil
	}
	readCtx, cancel := context.WithTimeout(ctx, c.host.HistoryTimeout())
	defer cancel()
	return st.GetPreparedApprovalLifecycle(readCtx, id)
}

// ClassifyEndedMessageSend turns a terminal or in-flight prepared_approvals row and/or
// InteractionRecord into the truthful JSON withdrawal status (including outbound_event_id
// for already_sent). Store read errors are propagated rather than downgraded to "cancelled".
func (c *Component) ClassifyEndedMessageSend(ctx context.Context, id string, row *db.PreparedApprovalLifecycle, rec *db.InteractionRecord, now time.Time) (string, error) {
	if row != nil && !row.DBNow.IsZero() {
		now = row.DBNow
	}
	if row != nil && row.State != "" {
		switch row.State {
		case db.PreparedApprovalWithdrawn:
			return FormatWithdrawOutcome(id, WithdrawStatusWithdrawn, row.WithdrawReason, "", true), nil
		case db.PreparedApprovalCompleted:
			return FormatWithdrawOutcome(id, WithdrawStatusAlreadySent, "", c.lookupOutboundEventID(ctx, id, row, now), false), nil
		case db.PreparedApprovalExecuting:
			return FormatWithdrawOutcome(id, WithdrawStatusExecutionInProgress, "", "", false), nil
		case db.PreparedApprovalFailed, db.PreparedApprovalUncertain:
			return FormatWithdrawOutcome(id, WithdrawStatusExecutionUncertain, "", "", false), nil
		case db.PreparedApprovalDenied:
			return FormatWithdrawOutcome(id, WithdrawStatusAlreadyDenied, "", "", false), nil
		case db.PreparedApprovalExpired:
			return FormatWithdrawOutcome(id, WithdrawStatusExpired, "", "", false), nil
		case db.PreparedApprovalPending:
			if !row.ExpiresAt.IsZero() && !row.ExpiresAt.After(now) {
				return FormatWithdrawOutcome(id, WithdrawStatusExpired, "", "", false), nil
			}
		case db.PreparedApprovalCancelled:
			if rec == nil {
				var recErr error
				rec, recErr = c.readInteractionRecord(ctx, id)
				if recErr != nil {
					return "", recErr
				}
			}
			if rec != nil {
				if rec.Status == "expired" {
					return FormatWithdrawOutcome(id, WithdrawStatusExpired, "", "", false), nil
				}
				reason := ""
				if rec.Resolution != nil {
					if rec.Resolution.Reason == proto.DismissedWithdrawn {
						return FormatWithdrawOutcome(id, WithdrawStatusWithdrawn, row.WithdrawReason, "", true), nil
					}
					reason = rec.Resolution.Reason
				}
				return FormatWithdrawOutcome(id, WithdrawStatusCancelled, reason, "", false), nil
			}
			return FormatWithdrawOutcome(id, WithdrawStatusCancelled, "", "", false), nil
		}
	}
	if rec == nil {
		var recErr error
		rec, recErr = c.readInteractionRecord(ctx, id)
		if recErr != nil {
			return "", recErr
		}
	}
	if rec != nil {
		switch rec.Status {
		case "expired":
			return FormatWithdrawOutcome(id, WithdrawStatusExpired, "", "", false), nil
		case "failed":
			return FormatWithdrawOutcome(id, WithdrawStatusExecutionUncertain, "", "", false), nil
		case "resolved":
			if rec.Resolution != nil && rec.Resolution.Allow != nil && !*rec.Resolution.Allow {
				return FormatWithdrawOutcome(id, WithdrawStatusAlreadyDenied, "", "", false), nil
			}
			return FormatWithdrawOutcome(id, WithdrawStatusAlreadySent, "", c.lookupOutboundEventID(ctx, id, row, now), false), nil
		case "cancelled":
			reason := ""
			if rec.Resolution != nil {
				if rec.Resolution.Reason == proto.DismissedWithdrawn {
					return FormatWithdrawOutcome(id, WithdrawStatusWithdrawn, "", "", true), nil
				}
				reason = rec.Resolution.Reason
			}
			return FormatWithdrawOutcome(id, WithdrawStatusCancelled, reason, "", false), nil
		}
	}
	if row != nil && row.State == db.PreparedApprovalPending && (row.ExpiresAt.IsZero() || row.ExpiresAt.After(now)) {
		return FormatWithdrawOutcome(id, WithdrawStatusExecutionInProgress, "", "", false), nil
	}
	return FormatWithdrawOutcome(id, WithdrawStatusCancelled, "", "", false), nil
}

func (c *Component) readInteractionRecord(ctx context.Context, id string) (*db.InteractionRecord, error) {
	recStore, ok := c.host.Store().(interactionRecords)
	if !ok {
		return nil, nil
	}
	readCtx, cancel := context.WithTimeout(ctx, c.host.HistoryTimeout())
	defer cancel()
	return recStore.InteractionRecord(readCtx, id)
}

func (c *Component) lookupOutboundEventID(ctx context.Context, id string, row *db.PreparedApprovalLifecycle, now time.Time) string {
	if row != nil {
		if row.OutboundEventID != "" {
			return row.OutboundEventID
		}
		if len(row.Envelope) > 0 {
			var d approvalops.Durable
			if json.Unmarshal(row.Envelope, &d) == nil {
				var meta struct {
					EventID string `json:"outbound_event_id"`
				}
				if json.Unmarshal(d.Meta(), &meta) == nil && meta.EventID != "" {
					return meta.EventID
				}
			}
		}
	}
	sentStore, ok := c.host.Store().(sentAsUserInteractionReader)
	if !ok {
		return ""
	}
	readCtx, cancel := context.WithTimeout(ctx, c.host.HistoryTimeout())
	defer cancel()
	rows, err := sentStore.SentAsUsersForInteractions(readCtx, []string{id}, now.UTC().Add(-sentEventLookback))
	if err != nil {
		return ""
	}
	for _, s := range rows {
		var through struct {
			InteractionID string `json:"interaction_id"`
			EventID       string `json:"outbound_event_id"`
		}
		if json.Unmarshal(s.LetThrough, &through) == nil && through.InteractionID == id && through.EventID != "" {
			return through.EventID
		}
	}
	return ""
}

func evaluateMessageSendCoalesce(
	bySendID, byHash *db.PreparedApprovalLifecycle,
	targetKey, draftPayloadHash string,
	now time.Time,
	hasClarifyReplace func(id string) bool,
) (string, error) {
	isActive := func(r *db.PreparedApprovalLifecycle) bool {
		if r == nil {
			return false
		}
		ref := now
		if !r.DBNow.IsZero() {
			ref = r.DBNow
		}
		return r.State == db.PreparedApprovalComposing || (r.State == db.PreparedApprovalPending && r.ExpiresAt.After(ref))
	}
	if bySendID != nil {
		samePayload := bySendID.TargetKey != "" && bySendID.DraftPayloadHash != "" &&
			bySendID.TargetKey == targetKey && bySendID.DraftPayloadHash == draftPayloadHash
		switch {
		case isActive(bySendID):
			if samePayload {
				return bySendID.InteractionID, nil
			}
			if hasClarifyReplace != nil && hasClarifyReplace(bySendID.InteractionID) {
				return "", nil
			}
			return "", fmt.Errorf("%w: idempotency_key conflict: active message_send approval %s already exists with different target or payload; withdraw %s with ask_user_withdraw or use a new idempotency_key", ErrMessageSendConflict, bySendID.InteractionID, bySendID.InteractionID)
		case bySendID.State == db.PreparedApprovalCompleted:
			if samePayload {
				return "", ErrAlreadyAttempted
			}
			return "", fmt.Errorf("%w: idempotency_key conflict: message_send approval %s was already completed with different target or payload; use a new idempotency_key", ErrMessageSendConflict, bySendID.InteractionID)
		case bySendID.State == db.PreparedApprovalExecuting || bySendID.State == db.PreparedApprovalFailed || bySendID.State == db.PreparedApprovalUncertain:
			return "", fmt.Errorf("%w: message_send approval %s is already %s; inspect current state before retrying", ErrMessageSendConflict, bySendID.InteractionID, bySendID.State)
		}
		// Terminal withdrawn/denied/expired/cancelled: allow fresh card (unless another active same-payload card exists via byHash).
	}
	if isActive(byHash) &&
		byHash.Family == approvalops.FamilyMessageSend &&
		byHash.TargetKey == targetKey &&
		byHash.DraftPayloadHash != "" &&
		byHash.DraftPayloadHash == draftPayloadHash {
		return byHash.InteractionID, nil
	}
	return "", nil
}

// CheckMessageSendCoalesce applies D2 same-origin pending-only coalescing and explicit
// idempotency_key conflict checks before creating or reserving a new message_send card.
func (c *Component) CheckMessageSendCoalesce(
	ctx context.Context,
	logicalMachine, logicalSession, targetKey, draftPayloadHash, sendID string,
	now time.Time,
	aliases func(string) []string,
	hasClarifyReplace func(id string) bool,
) (string, error) {
	st, ok := c.host.Store().(preparedApprovalLifecycleStore)
	if !ok || logicalMachine == "" || logicalSession == "" {
		return "", nil
	}
	readCtx, cancel := context.WithTimeout(ctx, c.host.HistoryTimeout())
	defer cancel()
	bySendID, byHash, err := st.FindActiveMessageSendByOrigin(readCtx, expandAliases(logicalMachine, aliases), logicalSession, targetKey, draftPayloadHash, sendID, now.UTC())
	if err != nil {
		return "", err
	}
	return evaluateMessageSendCoalesce(bySendID, byHash, targetKey, draftPayloadHash, now, hasClarifyReplace)
}

func (c *Component) listOwnPendingMessageSends(ctx context.Context, machine, session string, aliases func(string) []string) []db.PreparedApprovalLifecycle {
	st, ok := c.host.Store().(preparedApprovalLifecycleStore)
	if !ok || strings.TrimSpace(session) == "" {
		return nil
	}
	lm, ls, okOrigin := c.ResolveCardLogicalOrigin(ctx, machine, session, "", "", aliases)
	if !okOrigin || lm == "" || ls == "" {
		return nil
	}
	readCtx, cancel := context.WithTimeout(ctx, c.host.HistoryTimeout())
	defer cancel()
	rows, err := st.ListActiveMessageSendApprovalsForOrigin(readCtx, expandAliases(lm, aliases), ls, time.Now().UTC(), pendingSummaryMaxItems)
	if err != nil || len(rows) == 0 {
		return nil
	}
	return rows
}

func sanitizeTargetSegment(s string) string {
	cleaned := strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || r == '<' || r == '>' {
			return ' '
		}
		return r
	}, s)
	return textfmt.OneLine(cleaned)
}

func formatSafeTargetFromKey(targetKey string) string {
	var parts []any
	if json.Unmarshal([]byte(targetKey), &parts) == nil && len(parts) >= 2 {
		ch, _ := parts[0].(string)
		tgt, _ := parts[1].(string)
		ch = sanitizeTargetSegment(ch)
		tgt = sanitizeTargetSegment(tgt)
		if ch != "" && tgt != "" {
			return textfmt.ClipBytes(ch+"/"+tgt, 64)
		}
		if tgt != "" {
			return textfmt.ClipBytes(tgt, 64)
		}
	}
	return "external"
}

// FormatOwnPendingMessageSends returns a compact, strictly same-origin pending message_send
// summary for <persona-context>, or "" when this conversation has no active pending sends.
func (c *Component) FormatOwnPendingMessageSends(ctx context.Context, machine, session string, aliases func(string) []string) string {
	rows := c.listOwnPendingMessageSends(ctx, machine, session, aliases)
	if len(rows) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("Pending message_send approvals (withdraw with ask_user_withdraw if obsolete):")
	for _, r := range rows {
		line := fmt.Sprintf("\n- %s (%s, %s)", r.InteractionID, r.State, formatSafeTargetFromKey(r.TargetKey))
		if b.Len()+len(line) > pendingSummaryMaxBytes {
			break
		}
		b.WriteString(line)
	}
	return b.String()
}

// AppendOwnPendingMessageSendWaits appends strictly same-origin active message_send approvals
// into compact-recovery Waits so the model retains interaction_id after compaction or rotation.
func (c *Component) AppendOwnPendingMessageSendWaits(ctx context.Context, waits []prompts.RecoveryEntry, machine, session string, aliases func(string) []string) []prompts.RecoveryEntry {
	rows := c.listOwnPendingMessageSends(ctx, machine, session, aliases)
	if len(rows) == 0 {
		return waits
	}
	for _, r := range rows {
		waits = append(waits, prompts.RecoveryEntry{
			Source: "message_send/" + r.InteractionID,
			Text:   fmt.Sprintf("pending message_send (%s, %s); interaction_id=%s (withdraw with ask_user_withdraw if obsolete)", r.State, formatSafeTargetFromKey(r.TargetKey), r.InteractionID),
		})
	}
	return waits
}

func (c *Component) reconcileComposingRows(ctx context.Context, st preparedApprovalStore, abortJournal func(context.Context, proto.Interaction)) {
	type composingRow struct {
		id        string
		createdAt time.Time
		envelope  []byte
	}
	var rows []composingRow
	readCtx, cancel := context.WithTimeout(ctx, c.host.HistoryTimeout())
	err := st.ScanPreparedApprovalsByState(readCtx, db.PreparedApprovalComposing, func(id string, createdAt, _ time.Time, envelope []byte) error {
		rows = append(rows, composingRow{id: id, createdAt: createdAt, envelope: append([]byte(nil), envelope...)})
		return nil
	})
	cancel()
	if err != nil {
		c.host.Logf("scan interrupted composing approvals: %v", err)
		return
	}
	for _, row := range rows {
		if c.isLiveComposing(row.id, row.createdAt) {
			continue
		}
		if liveAt, live := c.host.LivePreparedCreatedAt(row.id); live && sameTimestampMicro(liveAt, row.createdAt) {
			continue
		}
		var lc db.PreparedApprovalLifecycle
		hasLC := false
		if lst, ok := st.(preparedApprovalLifecycleStore); ok {
			lcCtx, lcCancel := context.WithTimeout(ctx, c.host.HistoryTimeout())
			lc, hasLC, _ = lst.GetPreparedApprovalLifecycle(lcCtx, row.id)
			lcCancel()
		}
		writeCtx, wCancel := context.WithTimeout(ctx, c.host.HistoryTimeout())
		var cancelled bool
		var finErr error
		if lst, ok := st.(preparedApprovalLifecycleStore); ok {
			cancelled, finErr = lst.CancelComposingPreparedApproval(writeCtx, row.id, row.createdAt)
		} else {
			finErr = st.FinishPreparedApproval(writeCtx, row.id, row.createdAt, db.PreparedApprovalCancelled)
			cancelled = finErr == nil
		}
		wCancel()
		if finErr != nil {
			c.host.Logf("cancel interrupted composing approval %s: %v", row.id, finErr)
			continue
		}
		if !cancelled {
			continue
		}
		ix := proto.Interaction{
			ID:        row.id,
			Kind:      proto.IxPermission,
			ToolName:  "message_send",
			CreatedAt: row.createdAt,
		}
		if hasLC {
			ix.MachineID = lc.MachineID
			ix.SessionID = lc.SessionID
			ix.ToolName = cmp.Or(lc.ToolName, "message_send")
		}
		c.abortJournalEntry(ctx, ix, abortJournal)
	}
}
