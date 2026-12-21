package relaypriority

import (
	"crypto/sha256"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// A2A state and waiting-reason constants shared between assistant A2A handlers and delivery helpers.
const (
	A2AMaxText = 12000

	ComputerOfflineWaitingReason  = "The receiving computer is offline; the session cannot be woken until the computer reconnects, and this request will fail if it is not delivered within 10 minutes."
	NonAssistantOfflineReason     = "The receiving session is offline. New A2A requests only wake idle-released assistant conversations; this request will fail if it does not come online within 10 minutes."
	AssistantStoppedWaitingReason = "The receiving assistant conversation was stopped and cannot be woken automatically; this request will fail if it does not resume within 10 minutes."
	SessionStoppedWaitingReason   = "The receiving session was stopped and cannot be woken automatically."
	OwnerTurnWaitingReason        = "Waiting for the owner's active turn in the receiving assistant conversation to finish."
	WakingWaitingReason           = "Waking the idle-released assistant conversation to deliver this request."
	WakeCoalescedWaitingReason    = "A wake for the receiving assistant conversation is already in progress; waiting for it to become live and idle."
	TurnInterruptedWaitingReason  = "Interrupted a non-urgent turn on the receiving session; waiting for it to settle before delivering this urgent request."
	WakeModelWaitingReason        = "The receiving assistant conversation's model configuration could not be loaded for wake; waiting for it to become live and idle."
)

// PendingInteraction reports whether a target session waits on a Persona-owned permission or question.
func PendingInteraction(status, state string, pending int) bool {
	return status == "blocked" || state == "needs_you" || pending > 0
}

// AuthStaleKey hashes the turn end and reply observed before an approval wait; empty when neither exists.
func AuthStaleKey(end, reply string) string {
	if end == "" && reply == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(end + "\x1f" + reply))
	return fmt.Sprintf("%x", sum)
}

// AuthStaleReply reports whether a reply is the same pre-approval answer whose finalization is temporarily held.
// An explicit input_required or failed marker in the reply always wins.
func AuthStaleReply(stored, id, end, reply string) bool {
	if stored == "" || stored != AuthStaleKey(end, reply) {
		return false
	}
	state, _ := FinalReply(id, reply)
	return state == "completed"
}

// A2ATerminal reports whether state is a terminal A2A task state.
func A2ATerminal(state string) bool {
	return state == "completed" || state == "failed" || state == "canceled"
}

// NoteUnlistedWait advances the grace clock for a confirmed-unlisted receipt. A zero timestamp starts the wait;
// only a continuous wait of at least grace expires it. Callers must first confirm absence with the live node.
func NoteUnlistedWait(since *time.Time, now time.Time, grace time.Duration) (started, expired bool) {
	if since.IsZero() {
		*since = now
		return true, false
	}
	return false, now.Sub(*since) >= grace
}

// ClearUnlistedWait forgets a confirmed-unlisted wait once the destination is listed again.
func ClearUnlistedWait(since *time.Time) bool {
	if since.IsZero() {
		return false
	}
	*since = time.Time{}
	return true
}

// ValidA2AID validates an A2A identifier (message_id, task_id, context_id, cursor).
func ValidA2AID(id string) bool {
	return id != "" && len(id) <= 200 && strings.IndexFunc(id, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r)
	}) < 0
}

// ValidA2AText validates an A2A message body.
func ValidA2AText(text string) bool {
	return len(text) <= A2AMaxText && strings.TrimSpace(text) != "" && strings.IndexFunc(text, func(r rune) bool {
		return unicode.IsControl(r) && r != '\n' && r != '\t'
	}) < 0
}

// ReplyText strips non-whitespace control characters and trims surrounding whitespace.
func ReplyText(text string) string {
	text = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && r != '\n' && r != '\t' {
			return -1
		}
		return r
	}, text)
	return strings.TrimSpace(text)
}

// CleanText clips ReplyText to 2800 runes.
func CleanText(text string) string {
	return textfmt.Clip(ReplyText(text), 2800)
}

// PermissionRank assigns an explicit privilege rank to every supported permission mode.
// Unknown modes fail closed with (-1, false).
func PermissionRank(mode string) (int, bool) {
	switch mode {
	case "plan":
		return 0, true
	case "default":
		return 1, true
	case "acceptEdits":
		return 2, true
	case "auto":
		return 3, true
	case "bypassPermissions":
		return 4, true
	default:
		return -1, false
	}
}

// FormatWaitShort formats a compact wait duration such as "15s", "2m", or "1m30s".
func FormatWaitShort(d time.Duration) string {
	d = d.Round(time.Second)
	if d < time.Second {
		d = time.Second
	}
	if d >= time.Minute {
		mins := int(d / time.Minute)
		secs := int((d % time.Minute) / time.Second)
		if secs == 0 {
			return fmt.Sprintf("%dm", mins)
		}
		return fmt.Sprintf("%dm%ds", mins, secs)
	}
	return fmt.Sprintf("%ds", int(d/time.Second))
}

// A2AStopped reports whether sess stopped for a non-wakeable cause.
func A2AStopped(sess proto.Session) bool {
	if sess.Capabilities == nil {
		return false
	}
	switch sess.Capabilities.StopCause {
	case proto.StopUser, proto.StopExit, proto.StopResumeFailed, proto.StopCompactFailed:
		return true
	}
	return false
}

// A2AIdle reports whether sess is live, not starting, has no queued input, and is idle/done.
func A2AIdle(sess proto.Session) bool {
	return !sess.Starting && len(sess.Queued) == 0 && (sess.Status == proto.StatusIdle || sess.Status == proto.StatusDone)
}

// A2ACannotDeliverReason returns a truthful waiting reason when sess cannot accept or be woken right now.
func A2ACannotDeliverReason(sess proto.Session, request bool) string {
	if sess.Status != proto.StatusOffline {
		return ""
	}
	if sess.Assistant {
		if A2AStopped(sess) {
			return AssistantStoppedWaitingReason
		}
		return ""
	}
	if request {
		return NonAssistantOfflineReason
	}
	if A2AStopped(sess) {
		return SessionStoppedWaitingReason
	}
	return ""
}

// IsManagedWaitingReason reports whether reason is one of Persona's managed A2A wait explanations.
func IsManagedWaitingReason(reason string) bool {
	switch reason {
	case "",
		ComputerOfflineWaitingReason,
		NonAssistantOfflineReason,
		AssistantStoppedWaitingReason,
		SessionStoppedWaitingReason,
		OwnerTurnWaitingReason,
		WakingWaitingReason,
		WakeCoalescedWaitingReason,
		TurnInterruptedWaitingReason,
		WakeModelWaitingReason:
		return true
	}
	return strings.HasPrefix(reason, "cannot wake the receiving assistant conversation:")
}

// WaitingReason returns deliveryReason or the default idle-wait wording.
func WaitingReason(deliveryReason string) string {
	if deliveryReason != "" {
		return deliveryReason
	}
	return "Waiting for the receiving session to become live and idle."
}

// NotStarted formats the failure message for an A2A subagent launch that did not start.
func NotStarted(why string) string {
	if why = textfmt.OneLine(why); why == "" {
		return "Persona could not confirm the Agent started."
	}
	return "The Agent did not start: " + textfmt.Clip(why, 1000)
}

// FinalReply parses text-only A2A marker lines ("A2A <taskID> input_required|failed").
func FinalReply(taskID, reply string) (string, string) {
	for _, state := range []string{"input_required", "failed"} {
		if body, ok := ReplyBody(reply, "A2A "+taskID+" "+state); ok {
			return state, body
		}
	}
	return "completed", reply
}

// ReplyBody extracts the trimmed body following a single-line marker header.
func ReplyBody(reply, marker string) (string, bool) {
	head, body, hasBody := strings.Cut(reply, "\n")
	body = strings.TrimSpace(body)
	return body, hasBody && head == marker && body != ""
}

// WakeWindowCheck evaluates target and sender wake counts against sliding-window caps.
func WakeWindowCheck(targetTimes, senderTimes []time.Time, targetMax, senderMax int, window time.Duration, now time.Time) (time.Duration, string) {
	windowMins := max(1, int(window.Minutes()))
	if targetMax > 0 && len(targetTimes) >= targetMax {
		sorted := slices.Clone(targetTimes)
		slices.SortFunc(sorted, time.Time.Compare)
		wait := max(time.Second, sorted[len(sorted)-targetMax].Add(window).Sub(now))
		return wait, fmt.Sprintf(
			"cannot wake the receiving assistant conversation: it already reached the wake rate limit (%d wakes in %d minutes); wait %s or until it is live",
			targetMax, windowMins, FormatWaitShort(wait),
		)
	}
	if senderMax > 0 && len(senderTimes) >= senderMax {
		sorted := slices.Clone(senderTimes)
		slices.SortFunc(sorted, time.Time.Compare)
		wait := max(time.Second, sorted[len(sorted)-senderMax].Add(window).Sub(now))
		return wait, fmt.Sprintf(
			"cannot wake the receiving assistant conversation: this sender already reached the wake rate limit (%d assistant wakes in %d minutes); wait %s or until it is live",
			senderMax, windowMins, FormatWaitShort(wait),
		)
	}
	return 0, ""
}

// CountDirectionTurns counts direction changes between from and to within window since the owner
// last spoke in either session (roundsFrom), across one or more sent-history maps, counting the
// imminent send from -> to at now.
func CountDirectionTurns(from, to string, now time.Time, window time.Duration, roundsFrom map[string]time.Time, sentMaps ...map[[2]string][]time.Time) int {
	since := now.Add(-window)
	for _, id := range []string{from, to} {
		if at, ok := roundsFrom[id]; ok && at.After(since) {
			since = at
		}
	}
	type sent struct {
		at   time.Time
		back bool
	}
	var all []sent
	for _, m := range sentMaps {
		for _, t := range m[[2]string{from, to}] {
			if t.After(since) {
				all = append(all, sent{t, false})
			}
		}
		for _, t := range m[[2]string{to, from}] {
			if t.After(since) {
				all = append(all, sent{t, true})
			}
		}
	}
	slices.SortStableFunc(all, func(x, y sent) int { return x.at.Compare(y.at) })
	all = append(all, sent{now, false})
	turns := 0
	for i := 1; i < len(all); i++ {
		if all[i].back != all[i-1].back {
			turns++
		}
	}
	return turns
}

// WakeBook tracks coalescing and sliding-window wake rate limits keyed by target and sender.
// Callers provide external synchronization or use its internal mutex.
type WakeBook struct {
	mu       sync.Mutex
	inFlight map[[2]string]bool
	lastWake map[[2]string]time.Time
	byTarget map[[2]string][]time.Time
	bySender map[string][]time.Time
}

func (b *WakeBook) IsInFlight(target [2]string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.inFlight[target]
}

func (b *WakeBook) IsCoalesced(target [2]string, now time.Time, coalesce time.Duration) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.isCoalescedLocked(target, now, coalesce)
}

func (b *WakeBook) isCoalescedLocked(target [2]string, now time.Time, coalesce time.Duration) bool {
	if b.inFlight[target] {
		return true
	}
	if last := b.lastWake[target]; !last.IsZero() && now.Sub(last) < coalesce {
		return true
	}
	return false
}

func (b *WakeBook) CheckRate(target [2]string, senderKey string, now time.Time, window time.Duration, targetMax, senderMax int) (time.Duration, string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.checkRateLocked(target, senderKey, now, window, targetMax, senderMax)
}

func (b *WakeBook) checkRateLocked(target [2]string, senderKey string, now time.Time, window time.Duration, targetMax, senderMax int) (time.Duration, string) {
	b.pruneLocked(now, window)
	var senderTimes []time.Time
	if senderKey != "" {
		senderTimes = b.bySender[senderKey]
	}
	return WakeWindowCheck(b.byTarget[target], senderTimes, targetMax, senderMax, window, now)
}

func (b *WakeBook) Begin(target [2]string, senderKey string, now time.Time, coalesce, window time.Duration, targetMax, senderMax int) (bool, string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.isCoalescedLocked(target, now, coalesce) {
		return false, WakeCoalescedWaitingReason
	}
	if wait, reason := b.checkRateLocked(target, senderKey, now, window, targetMax, senderMax); wait > 0 {
		return false, reason
	}
	if b.inFlight == nil {
		b.inFlight = map[[2]string]bool{}
		b.lastWake = map[[2]string]time.Time{}
		b.byTarget = map[[2]string][]time.Time{}
		b.bySender = map[string][]time.Time{}
	}
	b.inFlight[target] = true
	b.lastWake[target] = now
	b.byTarget[target] = append(b.byTarget[target], now)
	if senderKey != "" {
		b.bySender[senderKey] = append(b.bySender[senderKey], now)
	}
	return true, ""
}

func (b *WakeBook) Finish(target [2]string, senderKey string, startedAt time.Time, refundRate bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.inFlight, target)
	if !refundRate {
		return
	}
	if ts := b.byTarget[target]; len(ts) > 0 {
		if idx := slices.IndexFunc(ts, func(t time.Time) bool { return t.Equal(startedAt) }); idx >= 0 {
			b.byTarget[target] = slices.Delete(ts, idx, idx+1)
			if len(b.byTarget[target]) == 0 {
				delete(b.byTarget, target)
			}
		}
	}
	if senderKey != "" {
		if ts := b.bySender[senderKey]; len(ts) > 0 {
			if idx := slices.IndexFunc(ts, func(t time.Time) bool { return t.Equal(startedAt) }); idx >= 0 {
				b.bySender[senderKey] = slices.Delete(ts, idx, idx+1)
				if len(b.bySender[senderKey]) == 0 {
					delete(b.bySender, senderKey)
				}
			}
		}
	}
}

// RefundLastWake clears the coalesce marker recorded by Begin at startedAt so a
// failed or aborted wake is retried immediately instead of being reported as
// already in progress.
func (b *WakeBook) RefundLastWake(target [2]string, startedAt time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if last, ok := b.lastWake[target]; ok && last.Equal(startedAt) {
		delete(b.lastWake, target)
	}
}

func (b *WakeBook) pruneLocked(now time.Time, window time.Duration) {
	for target, ts := range b.byTarget {
		kept := ts[:0]
		for _, at := range ts {
			if now.Sub(at) < window {
				kept = append(kept, at)
			}
		}
		if len(kept) == 0 {
			delete(b.byTarget, target)
		} else {
			b.byTarget[target] = kept
		}
	}
	for sender, ts := range b.bySender {
		kept := ts[:0]
		for _, at := range ts {
			if now.Sub(at) < window {
				kept = append(kept, at)
			}
		}
		if len(kept) == 0 {
			delete(b.bySender, sender)
		} else {
			b.bySender[sender] = kept
		}
	}
}

// A2AEndpointVisible checks session visibility without rejecting subagents.
func A2AEndpointVisible(sess proto.Session) bool {
	return !sess.Archived && !sess.IsDeleted() && !sess.HiddenByDirectory()
}

// A2ADiscoverable reports whether sess may appear in peer discovery and accept unsolicited A2A requests.
func A2ADiscoverable(sess proto.Session) bool {
	return A2AEndpointVisible(sess) && !sess.IsSubagent
}

// A2ACanSendCapability reports whether sess advertises send capability (or legacy nil capabilities).
func A2ACanSendCapability(sess proto.Session) bool {
	return sess.Capabilities == nil && sess.SourceKind == "" || sess.Capabilities != nil && sess.Capabilities.Send
}

// A2ASendable reports whether sess can receive unsolicited A2A peer messages.
func A2ASendable(sess proto.Session) bool { return A2ADiscoverable(sess) && A2ACanSendCapability(sess) }

// A2AEndpointSendable reports whether sess can receive task-bound A2A messages.
func A2AEndpointSendable(sess proto.Session) bool {
	return A2AEndpointVisible(sess) && A2ACanSendCapability(sess)
}

// A2AResumeAllowed reports whether a returning reply/status may wake offline session sess.
func A2AResumeAllowed(sess proto.Session, allowSubagent bool) bool {
	visible := A2ADiscoverable(sess)
	if allowSubagent {
		visible = A2AEndpointVisible(sess)
	}
	if sess.Status != proto.StatusOffline || !visible || sess.Capabilities == nil || A2AStopped(sess) {
		return false
	}
	return sess.Capabilities.Send && sess.Capabilities.A2AWakeOnSend ||
		sess.Capabilities.StopCause == proto.StopIdle || sess.Capabilities.StopCause == proto.StopRestart
}

// A2AAssistantWakeAllowed reports whether an offline assistant conversation may be woken on send.
func A2AAssistantWakeAllowed(sess proto.Session, sendable bool) bool {
	return sess.Assistant && sess.Status == proto.StatusOffline && !sess.Starting && len(sess.Queued) == 0 && sendable && !A2AStopped(sess)
}

// A2ABusyEligible evaluates whether an urgent A2A message may proceed against a non-idle target session
// under opt-in PriorityQueue and UrgentInterrupt settings.
func A2ABusyEligible(isMessage, priorityQueue, urgentInterrupt, interrupt, urgent, isAssistant bool, agent, status string, starting bool) (allowBusy, canInterrupt bool) {
	if !isMessage || !urgent || starting {
		return false, false
	}
	canInterrupt = urgentInterrupt && interrupt
	busyClaudeUrgent := priorityQueue && isAssistant && (agent == "" || agent == "claude") && status != proto.StatusOffline
	busyInterrupt := canInterrupt && status == proto.StatusWorking
	return busyClaudeUrgent || busyInterrupt, canInterrupt
}

// A2ANextCheck computes the next_check timestamp for a saved A2A row.
// Queued tasks only schedule checks when opt-in urgent preemption, queue-wait alerts, or returning
// alert deliveries are active, preserving NULL next_check under default-off settings.
func A2ANextCheck(queued, terminal, hasActive, hasReturning, urgentPreemptPending, wantQueueAlert bool, created, now time.Time, alertMins int) *time.Time {
	if queued {
		switch {
		case hasReturning || urgentPreemptPending:
			soon := now.Add(time.Second)
			return &soon
		case wantQueueAlert && alertMins > 0:
			base := created
			if base.IsZero() {
				base = now
			}
			due := base.Add(time.Duration(alertMins) * time.Minute)
			return &due
		}
		return nil
	}
	if !terminal || hasActive {
		soon := now.Add(time.Second)
		return &soon
	}
	return nil
}

// A2AKnownRuntimeLauncher reports whether launcher is a known runtime launcher without terminal CLI exec.
func A2AKnownRuntimeLauncher(name string) bool {
	if proto.RuntimeEngine(name) {
		return true
	}
	switch name {
	case "dsh", "grok", "opencode":
		return true
	}
	return false
}

// A2AMessageSource constructs the MessageSource metadata for an A2A message from (machine, session).
func A2AMessageSource(machine, session string) *proto.MessageSource {
	fromName := machine + "/" + session
	if session == "" {
		fromName = "A2A client"
	}
	return &proto.MessageSource{Kind: proto.SourceConversation, ConversationID: session, Title: fromName}
}

// A2AWireState formats an internal A2A task state as the A2A wire TASK_STATE_* token.
func A2AWireState(state string) string {
	if state == "queued" {
		state = "submitted"
	}
	return "TASK_STATE_" + strings.ToUpper(state)
}

// A2ABaseURL validates and parses the configured A2A public URL, returning nil when invalid.
func A2ABaseURL(raw string) *url.URL {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Scheme != "https" && u.Scheme != "http" {
		return nil
	}
	return u
}

// ResolveLaunchPermissionMode validates an explicit permission_mode on an A2A launch against
// live node-attested caller permission evidence, wrapping invalid errors with errInvalid.
func ResolveLaunchPermissionMode(requested string, proofValid bool, proofSession, callerSession, proofClass string, errInvalid error) (string, error) {
	requested = strings.TrimSpace(requested)
	reqRank, ok := PermissionRank(requested)
	if !ok || !slices.Contains(proto.PermissionModes, requested) {
		return "", fmt.Errorf("%w: unsupported permission_mode %q", errInvalid, requested)
	}
	if reqRank == 0 {
		return "plan", nil
	}
	if !proofValid || proofSession != callerSession {
		return "", fmt.Errorf("%w: cannot start a subagent with permission_mode %q because this session is currently in read-only (plan) mode or its current permission level could not be verified; a subagent cannot have higher permissions than its caller. Omit permission_mode or use \"plan\", or switch this session to full access (bypassPermissions) and retry to start a full-access subagent", errInvalid, requested)
	}
	maxRank := -1
	switch proofClass {
	case "prompting":
		maxRank = 1 // "default"
	case "bypass":
		maxRank = 4 // "bypassPermissions"
	}
	if reqRank > maxRank {
		if proofClass == "prompting" {
			return "", fmt.Errorf("%w: cannot start a subagent with permission_mode %q because this session currently runs with approval prompts (not full access); a subagent cannot have higher permissions than its caller. Use permission_mode \"default\" or \"plan\" (or omit permission_mode), or switch this session to full access (bypassPermissions) first to start a full-access subagent", errInvalid, requested)
		}
		return "", fmt.Errorf("%w: cannot start a subagent with permission_mode %q because this session's current permission level does not permit it; a subagent cannot have higher permissions than its caller. Omit permission_mode or use \"plan\", or switch this session to full access (bypassPermissions) first", errInvalid, requested)
	}
	return requested, nil
}

// ValidateA2ALaunchParams validates deterministic A2A launch request inputs and normalizes
// permission_mode and cwd (expanding a leading "~" against machineHome).
func ValidateA2ALaunchParams(callerSession, targetMachine, targetSession, contextID, rawCWD, rawPermissionMode, resolvedMachineID, machineHome string, machineAllowed bool, errInvalid, errUnavailable error) (cwd, permissionMode string, err error) {
	if callerSession == "" || targetSession != "" || contextID != "" {
		return "", "", errInvalid
	}
	if resolvedMachineID == "" || resolvedMachineID != targetMachine || !machineAllowed || !ValidA2AText(rawCWD) {
		return "", "", errUnavailable
	}
	return proto.ExpandHome(rawCWD, machineHome), strings.TrimSpace(rawPermissionMode), nil
}

// A2AAliasTarget returns the currently listed id for a session reference. A direct listing returns
// session without calling rows. A unique alias owner supplies the current id; no match or two
// claimants return the original session unchanged.
func A2AAliasTarget(session string, listed bool, rows func() []proto.Session) string {
	if listed {
		return session
	}
	found := ""
	ambiguous := false
	for _, row := range rows() {
		if row.SessionID == session {
			return session
		}
		if slices.Contains(row.Aliases(), session) {
			ambiguous = ambiguous || found != "" && found != row.SessionID
			found = row.SessionID
		}
	}
	if ambiguous || found == "" {
		return session
	}
	return found
}

// ParseA2AListParams validates ListTasks paging and status filter parameters.
func ParseA2AListParams(pageSize int, pageToken, status string, errInvalid error) (int, string, error) {
	limit := pageSize
	if limit == 0 {
		limit = 50
	}
	if limit < 1 || limit > 100 || pageToken != "" && !ValidA2AID(pageToken) {
		return 0, "", errInvalid
	}
	state := strings.ToLower(strings.TrimPrefix(status, "TASK_STATE_"))
	switch state {
	case "", "completed", "failed", "canceled", "auth_required", "input_required", "working", "submitted", "rejected":
		return limit, state, nil
	default:
		return 0, "", errInvalid
	}
}
