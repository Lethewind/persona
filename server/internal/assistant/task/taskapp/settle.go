package taskapp

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/fleetstate"
	"github.com/nwverse/persona/server/internal/assistant/logicalrow"
	todoruntime "github.com/nwverse/persona/server/internal/assistant/todo/runtime"
	"github.com/nwverse/persona/server/internal/assistant/turnread"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
	"github.com/nwverse/persona/server/internal/transcript"
)

var loopInspectionRequest = lazyre.New(`^/loop(?:\s|$)`)

func isTerminalStopCause(cause proto.StopCause) bool {
	switch cause {
	case proto.StopExit, proto.StopIdle, proto.StopTaskCompleted, proto.StopUser, proto.StopTimeout:
		return true
	}
	return false
}

// RecoverableStopCause reports whether cause indicates a recoverable/interrupted stop rather than
// terminal completion (usage limit, transient error, or restart).
func RecoverableStopCause(cause proto.StopCause) bool {
	switch cause {
	case proto.StopUsageLimit, proto.StopTransientError, proto.StopRestart:
		return true
	}
	return false
}

// SessionPendingWorkVeto reports whether c is starting or has queued input waiting to run.
func SessionPendingWorkVeto(c proto.Session) bool {
	return c.Starting || len(c.Queued) > 0 || c.QueuedRelayed > 0
}

// SessionSettleVeto reports whether c has an active compaction, pending interaction, future
// scheduled wake, or transient wait that must veto task settlement regardless of done reports.
func SessionSettleVeto(c proto.Session, now time.Time) bool {
	if c.Compaction.Running() || c.PendingInteractions > 0 || c.State == proto.StateNeedsYou {
		return true
	}
	if w := c.Work; w != nil {
		if w.InteractionID != "" {
			return true
		}
		if w.Phase == proto.WorkBlocked && w.On == proto.WaitTransient && !w.WakeAt.IsZero() {
			return true
		}
		if !w.WakeAt.IsZero() && (now.IsZero() || w.WakeAt.After(now)) {
			return true
		}
	}
	return false
}

// RequiresNativeTurnEnd reports whether c's runtime writes native turn-end markers (Claude Code or Codex).
func RequiresNativeTurnEnd(c proto.Session) bool {
	return c.Agent == "claude" || c.Agent == "codex" ||
		c.Launcher == "claude" || c.Launcher == "codex" ||
		c.SourceKind == "codex_app_server" || c.SourceKind == "codex_history"
}

// WritesNativeTurnEnd reports whether c's runtime emits native turn_duration turn-end records
// (Claude Code, Codex, and Antigravity CLI). Antigravity Desktop does not pass turnEnded to map.js
// and therefore settles by row status via KnownNoNativeTurnEnd.
func WritesNativeTurnEnd(c proto.Session) bool {
	return RequiresNativeTurnEnd(c) ||
		assistantwire.EngineForCLIName(c.Agent) == assistantwire.CLIAgy ||
		assistantwire.EngineForCLIName(c.Launcher) == assistantwire.CLIAgy
}

// KnownNoNativeTurnEnd reports whether c belongs to a known shipped runtime that never emits native
// turn_duration markers and therefore settles by row status even when its transcript cannot be read.
func KnownNoNativeTurnEnd(c proto.Session) bool {
	if WritesNativeTurnEnd(c) {
		return false
	}
	for _, name := range []string{c.Agent, c.Launcher} {
		switch name {
		case "antigravity-desktop", "pi", "omp", "opencode", "cursor", "cursor-cli", "kiro", "grok", "hermes", "traex", "paseo", "gemini", "aider", "dsh", "managed-agents":
			return true
		}
	}
	return false
}

// HasTurnDurationItem reports whether items contains at least one native turn_duration record,
// indicating that the session's runtime emits native turn boundaries even if not listed in WritesNativeTurnEnd.
func HasTurnDurationItem(items []proto.Item) bool {
	for _, it := range items {
		if it.Kind == "turn_duration" {
			return true
		}
	}
	return false
}

// NativeTurnEndClosed reports whether items ends with a native turn-end marker (turn_duration or
// InterruptedNotice) outside any running or covering compaction, without falling back to replyTurnEnd.
func NativeTurnEndClosed(row proto.Session, items []proto.Item) bool {
	if row.Compaction.Running() {
		return false
	}
	key, at := transcript.LastTurnEnd(items)
	if key == "" {
		return false
	}
	if c := row.Compaction; c != nil && c.FinishedAt != nil && !c.StartedAt.IsZero() &&
		!at.Before(c.StartedAt) && !at.After(*c.FinishedAt) {
		return false
	}
	return true
}

// UnheardPeerSettled evaluates a reachable non-proven-stopped peer on the unheard settle path.
// Returns (skipRow=true, closed=true) when row status alone suffices (empty transcript, unreadable
// transcript for a known non-native runtime, or a readable non-native-end runtime whose two-turn
// window has no turn_duration), (false, true) when transcript proves the turn closed (native end or
// agy error end), and (false, false) when the peer is still open or unreadable.
func UnheardPeerSettled(c proto.Session, earlier, peerItems []proto.Item, peerRead bool, rowTurnError string, now time.Time) (skipRow, closed bool) {
	knownNonNative := KnownNoNativeTurnEnd(c) || c.Agent == "" && c.Launcher == ""
	if !peerRead {
		return knownNonNative, knownNonNative
	}
	if len(peerItems) == 0 || !WritesNativeTurnEnd(c) && !HasTurnDurationItem(earlier) && !HasTurnDurationItem(peerItems) {
		return true, true
	}
	return false, NativeTurnEndClosed(c, peerItems) || AgyErrorTurnClosed(c, peerItems, rowTurnError, now)
}

// AgyErrorTurnClosed reports whether an Antigravity (agy) peer row whose transcript omitted agy_turn_end
// on an error ending has cleanly terminated on rowTurnError: WritesNativeTurnEnd && !RequiresNativeTurnEnd,
// row not working, not compacting, no settle/pending-work veto, non-empty rowTurnError, and the trailing
// non-notice transcript item is an assistant text item matching rowTurnError outside compaction.
func AgyErrorTurnClosed(row proto.Session, items []proto.Item, rowTurnError string, now time.Time) bool {
	if !WritesNativeTurnEnd(row) || RequiresNativeTurnEnd(row) {
		return false
	}
	errText := strings.TrimSpace(rowTurnError)
	if errText == "" || row.Status == proto.StatusWorking || row.State == proto.StateWorking ||
		row.Compaction.Running() || SessionSettleVeto(row, now) || SessionPendingWorkVeto(row) {
		return false
	}
	for i := len(items) - 1; i >= 0; i-- {
		it := items[i]
		if it.Kind == proto.KindNotice && it.Text != transcript.InterruptedNotice && !it.Wake && it.Task == nil && it.Injected == nil {
			continue
		}
		if it.Role != "assistant" || it.Kind != proto.KindText {
			return false
		}
		got := strings.TrimSpace(it.Text)
		if got == "" {
			return false
		}
		if c := row.Compaction; c != nil && c.FinishedAt != nil && !c.StartedAt.IsZero() &&
			!it.TS.Before(c.StartedAt) && !it.TS.After(*c.FinishedAt) {
			return false
		}
		if got == errText {
			return true
		}
		ng := strings.TrimSpace(strings.TrimPrefix(got, "API Error:"))
		ne := strings.TrimSpace(strings.TrimPrefix(errText, "API Error:"))
		return ng != "" && ng == ne
	}
	return false
}

// TurnEndInterrupted reports whether the latest turn boundary in items is a native interruption
// notice (such as Codex turn_aborted) rather than a clean turn_duration completion.
func TurnEndInterrupted(items []proto.Item) bool {
	for i := len(items) - 1; i >= 0; i-- {
		it := items[i]
		switch {
		case it.Kind == "turn_duration":
			return false
		case it.Kind == proto.KindNotice && it.Text == transcript.InterruptedNotice:
			return true
		case it.Kind == proto.KindText, it.Kind == proto.KindToolUse, it.Kind == proto.KindToolResult, it.Kind == proto.KindThinking,
			it.Kind == proto.KindImage, it.Role == "user", it.Wake, it.Task != nil, it.Injected != nil:
			return false
		}
	}
	return false
}

// IsLateNativeAbortAfterTurnEnd reports whether items ends with a native InterruptedNotice immediately
// following a closed turn's turn_duration (skipping only non-abort notices), with no intervening prompt,
// reply, tool activity, or injection. Such an abort belongs to an already-closed turn rather than a new round.
func IsLateNativeAbortAfterTurnEnd(items []proto.Item) bool {
	sawAbort := false
	for i := len(items) - 1; i >= 0; i-- {
		it := items[i]
		switch {
		case !sawAbort && it.Kind == proto.KindNotice && it.Text == transcript.InterruptedNotice:
			sawAbort = true
		case it.Kind == proto.KindNotice && it.Text != transcript.InterruptedNotice:
			continue
		case sawAbort && it.Kind == "turn_duration":
			return true
		default:
			return false
		}
	}
	return false
}

const nativeArchivePendingState = "pending"

// archivedUnknownHasWork reports work or interactive state that an archived unknown row must not hide.
func archivedUnknownHasWork(c proto.Session) bool {
	if todoruntime.SessionActive(c) || logicalrow.HasPendingInput(&c) || c.ExternalTurn() {
		return true
	}
	if c.Work != nil && (c.Work.Running > 0 || c.Work.NeedsYou > 0 || !c.Work.ResetsAt.IsZero()) {
		return true
	}
	if c.Children().NeedsYou > 0 || c.TurnErrorResetsAt != nil && !c.TurnErrorResetsAt.IsZero() {
		return true
	}
	if c.NativeArchive != nil && c.NativeArchive.State == nativeArchivePendingState {
		return true
	}
	for _, w := range c.Workflows {
		if w.Running || w.Status == proto.WorkflowRunning {
			return true
		}
	}
	caps := c.Capabilities
	return caps != nil && (caps.Attach || caps.PluginInput || caps.A2AWakeOnSend ||
		caps.Takeover != nil && caps.Takeover.Running ||
		caps.ClaudeTakeover != nil && caps.ClaudeTakeover.Running)
}

// ProvenStoppedRow reports whether c carries positive node/runtime evidence that the session is
// stopped, history-only, or archived and not running, waiting, or stopped for a recoverable cause.
// An archived row may report unknown after its terminal is gone; the archive mark supplies the missing
// stopped evidence only when no active or recoverable-work signal remains.
// In the next sentence, "unknown" means an unarchived row.
// Bare offline, unknown, working, blocked, pane-attached, compacting, queued, or background-active
// rows return false. Callers still verify that its last transcript turn closed cleanly.
func ProvenStoppedRow(c proto.Session) bool {
	archivedUnknown := c.Archived && c.Status == proto.StatusUnknown
	if (c.Status != proto.StatusOffline && !archivedUnknown) ||
		archivedUnknown && archivedUnknownHasWork(c) ||
		SessionSettleVeto(c, time.Time{}) || SessionPendingWorkVeto(c) ||
		c.TurnErrorResumes || (c.Capabilities != nil && RecoverableStopCause(c.Capabilities.StopCause)) ||
		c.AwaitsReply || c.Loop != nil || c.PaneID != "" ||
		c.BackgroundWorking || c.BackgroundWaiting || todoruntime.BackgroundRunning(c) {
		return false
	}
	if c.State == proto.StateWorking {
		return false
	}
	if c.SourceKind == "identity_conflict" {
		return false
	}
	if c.SourceKind == "codex_history" && (c.Capabilities == nil || !c.Capabilities.Send) {
		return !strings.Contains(c.ReadOnlyReason, "多个 app-server") // i18n-ignore: matches errCodexMultipleOwners
	}
	if c.Archived {
		return true
	}
	return c.Capabilities != nil && c.Capabilities.Read && !c.Capabilities.Send &&
		(c.Capabilities.Terminal || isTerminalStopCause(c.Capabilities.StopCause))
}

// NonRunnableStoppedChild reports whether c is a proven-stopped, read-only session that cannot run
// again (such as a Codex spawned sub-agent converted to codex_history or an archived read-only row).
func NonRunnableStoppedChild(c proto.Session) bool {
	return ProvenStoppedRow(c) && (c.Capabilities == nil || !c.Capabilities.Send)
}

// ReconnectBackoff returns exponential backoff starting at base and capped at maxDelay.
func ReconnectBackoff(retryCount int, base, maxDelay time.Duration) time.Duration {
	if base <= 0 {
		return 0
	}
	d := base
	for i := 0; i < retryCount && d < maxDelay; i++ {
		d *= 2
	}
	if maxDelay > 0 && d > maxDelay {
		return maxDelay
	}
	return d
}

// AnnotateAbortedSubagentReply prepends a factual marker for the completion judge when a stopped
// non-representative sub-agent's last turn was interrupted/aborted.
func AnnotateAbortedSubagentReply(text string) string {
	text = strings.TrimSpace(text)
	if text == "" {
		return "[sub-agent stopped: last turn was interrupted/aborted with no reply]"
	}
	return "[sub-agent stopped: last turn was interrupted/aborted]\n" + text
}

// AnnotateInterruptedReply prepends a factual marker for the completion judge when a turn ended
// with a native interruption before its final answer (or on a non-runnable stopped sub-agent).
func AnnotateInterruptedReply(text string, stoppedChild bool) string {
	if stoppedChild {
		return AnnotateAbortedSubagentReply(text)
	}
	text = strings.TrimSpace(text)
	if text == "" {
		return "[agent turn interrupted before final answer with no reply]"
	}
	return "[agent turn interrupted before final answer]\n" + text
}

// AnnotateAbortedSubagentReceipt appends a concise note to a done receipt summary when one or more
// non-representative stopped sub-agents ended their last turn with a native interruption.
func AnnotateAbortedSubagentReceipt(summary string, aborted []string) string {
	if len(aborted) == 0 {
		return summary
	}
	sorted := slices.Clone(aborted)
	slices.Sort(sorted)
	note := "(Stopped sub-agent ended with an interrupted turn: " + strings.Join(sorted, ", ") + ")"
	if strings.TrimSpace(summary) == "" {
		return note
	}
	return summary + "\n" + note
}

// SessionActiveWork reports whether c is actively running a turn, starting, compacting, or running
// foreground/background work.
func SessionActiveWork(c proto.Session) bool {
	return c.Starting || c.Compaction.Running() || c.Status == proto.StatusWorking ||
		c.State == proto.StateWorking || c.BackgroundWorking || todoruntime.BackgroundRunning(c)
}

// SessionSettleState returns a concise plain label describing why a session is or is not settled.
func SessionSettleState(c proto.Session) string {
	switch {
	case c.Compaction.Running():
		return "compacting"
	case c.PendingInteractions > 0 || c.State == proto.StateNeedsYou:
		return "needs_you"
	case c.Starting:
		return "starting"
	case c.Status == proto.StatusWorking || c.State == proto.StateWorking:
		if c.BackgroundWorking {
			return "background_working"
		}
		return "working"
	case c.BackgroundWorking || c.BackgroundWaiting || todoruntime.BackgroundRunning(c):
		return "background_working"
	case c.Status == proto.StatusBlocked:
		return "blocked"
	case c.Status == proto.StatusOffline:
		switch {
		case c.SourceKind == "codex_history":
			return "offline (codex_history)"
		case c.Archived:
			return "offline (archived)"
		case strings.TrimSpace(c.ReadOnlyReason) != "":
			return "offline (stopped)"
		default:
			return "offline"
		}
	case c.Status == proto.StatusUnknown:
		return "unknown"
	default:
		return cmp.Or(c.State, c.Status, "unknown")
	}
}

func shortSessionID(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}

// FormatSettleHolders returns a deterministic comma-separated list of active linked agents that
// hold task settlement, each naming machine, title, and state. stateOverride, when non-empty,
// replaces the derived SessionSettleState (for example "usage_limit" or "rate_limited").
func FormatSettleHolders(
	count int,
	agentAt func(i int) (machine, sessionID, title string, listed, unreachable, settled bool, row proto.Session),
) string {
	return FormatSettleHoldersWithState(count, func(i int) (string, string, string, bool, bool, bool, string, proto.Session) {
		machine, sid, title, listed, unreachable, settled, row := agentAt(i)
		return machine, sid, title, listed, unreachable, settled, "", row
	})
}

// FormatSettleHoldersWithState is FormatSettleHolders with an optional per-agent state override.
func FormatSettleHoldersWithState(
	count int,
	agentAt func(i int) (machine, sessionID, title string, listed, unreachable, settled bool, stateOverride string, row proto.Session),
) string {
	var holders []string
	for i := range count {
		machine, sid, fallbackTitle, listed, unreachable, settled, override, row := agentAt(i)
		if settled && listed && !unreachable {
			continue
		}
		m := cmp.Or(strings.TrimSpace(row.MachineID), strings.TrimSpace(machine), "unknown-machine")
		title := textfmt.Clip(textfmt.OneLine(cmp.Or(strings.TrimSpace(row.Title), strings.TrimSpace(fallbackTitle), shortSessionID(sid))), 80)
		state := "missing"
		switch {
		case unreachable:
			state = "machine unreachable"
		case override != "":
			state = override
		case listed:
			state = SessionSettleState(row)
		}
		holders = append(holders, fmt.Sprintf("%s / %s (%s)", m, title, state))
	}
	if len(holders) == 0 {
		return ""
	}
	slices.Sort(holders)
	return strings.Join(holders, ", ")
}

// FormatResumedAcceptWait explains what a refused task_review(accepted) is waiting for when
// supervision.resumed_at still holds. Returns "" while an agent is actively running so callers keep
// the standard in-progress refusal wording.
func FormatResumedAcceptWait(
	count int,
	agentAt func(i int) (machine, sessionID, title string, listed, unreachable, settled, activeWork bool, row proto.Session),
) string {
	return FormatResumedAcceptWaitWithState(count, func(i int) (string, string, string, bool, bool, bool, bool, string, proto.Session) {
		machine, sid, title, listed, unreachable, settled, activeWork, row := agentAt(i)
		return machine, sid, title, listed, unreachable, settled, activeWork, "", row
	})
}

// FormatResumedAcceptWaitWithState is FormatResumedAcceptWait with an optional per-agent state override.
func FormatResumedAcceptWaitWithState(
	count int,
	agentAt func(i int) (machine, sessionID, title string, listed, unreachable, settled, activeWork bool, stateOverride string, row proto.Session),
) string {
	return FormatResumedAcceptWaitForRound(count, agentAt, nil)
}

// FormatResumedAcceptWaitForRound is FormatResumedAcceptWaitWithState, also accounting for a latest
// round that refuses (RoundStop: interrupted, unfinished, or its workers unread) so acceptance refusal never promises
// a judgment that will not run.
func FormatResumedAcceptWaitForRound(
	count int,
	agentAt func(i int) (machine, sessionID, title string, listed, unreachable, settled, activeWork bool, stateOverride string, row proto.Session),
	stop func() RoundStop,
) string {
	hasUnreachable, hasMissing := false, false
	for i := range count {
		_, _, _, listed, unreachable, _, activeWork, _, _ := agentAt(i)
		if listed && !unreachable && activeWork {
			return ""
		}
		if unreachable {
			hasUnreachable = true
		} else if !listed {
			hasMissing = true
		}
	}
	holders := FormatSettleHoldersWithState(count, func(i int) (string, string, string, bool, bool, bool, string, proto.Session) {
		machine, sid, title, listed, unreachable, settled, _, override, row := agentAt(i)
		return machine, sid, title, listed, unreachable, settled, override, row
	})
	// How the round ended is read only now, past the workers still at work (stop is read lazily: transcripts). An
	// interrupted round is run again or left to the owner, whatever holds its settle (named, so the supervisor knows
	// whose round it is). So is one whose stopped worker cannot show that it finished (RoundStop.unsure): waiting for
	// that one changes nothing, only for a worker whose computer is away. A round otherwise unfinished or unread keeps
	// the holders' own advice when it has holders (reconnect, check the transcript): its workers may still finish it,
	// and a rerun would duplicate the work.
	var round RoundStop
	if stop != nil {
		round = stop()
	}
	if round.interrupted {
		reason := round.reason()
		if holders != "" {
			reason += "; settle held by " + holders
		}
		return reason + "; run this round again, or ask the owner to decide"
	}
	if round.unsure != "" {
		reason := round.reason()
		if holders != "" {
			reason += "; settle held by " + holders
		}
		if hasUnreachable {
			reason += "; wait for the unreachable machine to reconnect: its worker may still finish the round. Otherwise"
		} else {
			reason += ";"
		}
		return reason + " run this round again, or ask the owner to check the result and mark the task done in the app"
	}
	if holders == "" && round.reason() != "" {
		return round.reason() + "; run this round again, or ask the owner to decide"
	}
	if holders != "" {
		switch {
		case hasUnreachable:
			return "waiting to confirm agent status; settle held by " + holders + "; wait for the machine to reconnect or re-dispatch work"
		case hasMissing:
			return "waiting to confirm agent status; settle held by " + holders + "; check the unlisted session's transcript or re-dispatch work to a new agent"
		default:
			return "all agents have stopped; waiting on settle held by " + holders + "; check the agent's transcript or re-dispatch work"
		}
	}
	return "all agents have stopped; waiting for completion judgment on the latest round"
}

// SelectRepresentativeSession picks the most recently updated session from sessions, preferring
// sessions for which preferred returns true (for example, a live settled primary session over a
// proven-stopped spawned sub-agent).
func SelectRepresentativeSession(sessions []proto.Session, preferred func(proto.Session) bool) (proto.Session, bool) {
	var best proto.Session
	bestPref := false
	found := false
	for _, c := range sessions {
		pref := preferred == nil || preferred(c)
		if !found || (pref && !bestPref) || (pref == bestPref && c.UpdatedAt.After(best.UpdatedAt)) {
			best, bestPref, found = c, pref, true
		}
	}
	return best, found
}

// StaleUnknownSession identifies an indeterminate row with no sign of execution or pending
// interaction.
func StaleUnknownSession(c proto.Session) bool {
	return c.Status == proto.StatusUnknown && (c.State == "" || c.State == proto.StateUnknown) &&
		c.PaneID == "" && c.Host == "" && !c.Starting && c.PendingInteractions == 0 && !todoruntime.BackgroundRunning(c)
}

// TaskTurnAwaitingAnswer reports whether a turn stopped between tool output and the next model
// response, so earlier assistant words cannot finish that still-open exchange.
func TaskTurnAwaitingAnswer(items []proto.Item) bool {
	for i := len(items) - 1; i >= 0; i-- {
		it := items[i]
		switch it.Kind {
		case "turn_duration":
			return false
		case proto.KindText:
			return it.Role != "assistant"
		case proto.KindToolUse, proto.KindToolResult, proto.KindThinking:
			return true
		}
	}
	return false
}

// AllStoppedSince reports when c stopped with no observed activity or scheduled resumption.
// Offline rows require separate transcript proof (AllStoppedSinceProven) so unproven history or
// bare offline rows never suppress orphanSignal.
func AllStoppedSince(c proto.Session, now time.Time) (time.Time, bool) {
	return AllStoppedSinceProven(c, now, false)
}

// AllStoppedSinceProven is AllStoppedSince, allowing a ProvenStoppedRow when provenClosed confirms
// its transcript closed cleanly.
func AllStoppedSinceProven(c proto.Session, now time.Time, provenClosed bool) (time.Time, bool) {
	background := c.BackgroundWorking || c.BackgroundWaiting || todoruntime.BackgroundRunning(c)
	provenStopped := provenClosed && ProvenStoppedRow(c)
	if !provenStopped && (c.State != proto.StateIdle && c.State != proto.StateUnread && !(c.State == proto.StateWorking && background) ||
		c.Status != proto.StatusIdle && c.Status != proto.StatusDone) || c.Starting ||
		c.PendingInteractions > 0 || c.AwaitsReply || len(c.Queued) > 0 || c.Loop != nil ||
		c.TurnErrorResumes {
		return time.Time{}, false
	}
	since, waiting := AllStoppedBackground(c, now)
	if waiting {
		return time.Time{}, false
	}
	advance := func(at time.Time) {
		if at.After(since) {
			since = at
		}
	}
	advance(c.StateSince)
	if c.ActivityAt != nil {
		advance(*c.ActivityAt)
	}
	if w := c.Work; w != nil {
		if w.InteractionID != "" || !w.WakeAt.IsZero() && w.WakeAt.After(now) {
			return time.Time{}, false
		}
		advance(w.TurnAt)
		if !w.WakeAt.IsZero() {
			advance(w.WakeAt) // a missed wake must also be overdue for the full interval
		}
	}
	return since, !since.IsZero() && !since.After(now)
}

// AllStoppedBackground returns the latest observed background/session activity timestamp and
// whether a future wake or open interaction still holds c.
func AllStoppedBackground(c proto.Session, now time.Time) (latest time.Time, waiting bool) {
	latest = c.UpdatedAt
	advance := func(at time.Time) {
		if at.After(latest) {
			latest = at
		}
	}
	advance(c.StateSince)
	if c.Work != nil {
		advance(c.Work.TurnAt)
	}
	if c.ActivityAt != nil {
		advance(*c.ActivityAt)
	}
	for b := range c.BlockingBackground() {
		if b.Kind == "monitor" && b.ExpiresAt != nil && b.ExpiresAt.After(now) {
			return latest, true
		}
		advance(b.StartedAt)
	}
	for _, a := range c.Subagents {
		if a.Running {
			advance(a.StartedAt)
			advance(a.UpdatedAt)
		}
	}
	for _, w := range c.Workflows {
		if w.Running || w.Status == proto.WorkflowRunning {
			at := w.StartedAt
			if w.UpdatedAt.After(at) {
				at = w.UpdatedAt
			}
			for _, a := range w.Agents {
				if a.StartedAt.After(at) {
					at = a.StartedAt
				}
				if a.UpdatedAt.After(at) {
					at = a.UpdatedAt
				}
			}
			advance(at)
		}
	}
	if w := c.Work; w != nil && (w.InteractionID != "" || !w.WakeAt.IsZero() && w.WakeAt.After(now)) {
		return latest, true
	}
	return latest, false
}

// AgentSettled checks the turn and any remaining background work. Only a
// verified wait can waive the background check independently of a report.
func AgentSettled(c proto.Session, reportedDone bool, reportAt time.Time, waiting bool) bool {
	if SessionSettleVeto(c, time.Now()) || SessionPendingWorkVeto(c) || c.Status != proto.StatusDone && c.Status != proto.StatusIdle {
		return false
	}
	if (c.State == proto.StateWorking || todoruntime.BackgroundRunning(c)) &&
		!BackgroundLeftOver(c, reportedDone, reportAt) && !waiting {
		return false
	}
	return true
}

// BackgroundLeftOver reports whether a finished turn left only shells that no longer hold up the
// task (#16418). Daemons never count as leftover shells.
func BackgroundLeftOver(c proto.Session, reportedDone bool, reportAt time.Time) bool {
	if c.State == proto.StateWorking && !c.BackgroundWorking {
		return false
	}
	if fleetstate.BackgroundStalledShellOnly(c) {
		return true
	}
	if !reportedDone || fleetstate.BackgroundIsWork(c) {
		return false
	}
	leftOver := false
	for b := range c.BlockingBackground() {
		if b.Kind != proto.BackgroundTaskKindShell {
			return false
		}
		if !reportAt.IsZero() && !b.StartedAt.IsZero() && b.StartedAt.After(reportAt) {
			return false
		}
		if !b.MovedFromForeground && !c.BackgroundWaiting && c.BackgroundStalledSince == 0 {
			return false
		}
		leftOver = true
	}
	return leftOver
}

// SupersededAgents identifies active links taken over by a later live link (#6483).
func SupersededAgents(
	agentCount int,
	agentAt func(i int) (machine, session string, active bool, linkedAt time.Time),
	sessions []proto.Session,
) map[[2]string]bool {
	return SupersededAgentsWith(agentCount, func(i int) (string, string, bool, bool, time.Time) {
		m, s, active, linkedAt := agentAt(i)
		return m, s, active, false, linkedAt
	}, sessions, nil, nil)
}

// SupersededAgentsWith identifies active links taken over by a later live or proven clean-in-round
// worker. When fresh is non-nil, rows from non-fresh machines are ignored as live candidates so a
// stale cached row on an unreachable computer cannot block takeover by a newer reachable main
// worker, and a spawned sub-agent never supersedes a main predecessor on an unreachable computer.
// cleanTakeover, when non-nil, also accepts a stopped non-subagent main session whose last turn
// was proven to close cleanly within the current round.
func SupersededAgentsWith(
	agentCount int,
	agentAt func(i int) (machine, session string, active, sub bool, linkedAt time.Time),
	sessions []proto.Session,
	fresh func(machine string) bool,
	cleanTakeover func(proto.Session) bool,
) map[[2]string]bool {
	listed := make(map[[2]string]proto.Session, len(sessions))
	for _, c := range sessions {
		if fresh != nil && !fresh(c.MachineID) {
			continue
		}
		listed[[2]string{c.MachineID, c.SessionID}] = c
	}
	var latestMain, latestAny time.Time
	for i := range agentCount {
		machine, session, active, sub, linkedAt := agentAt(i)
		if !active {
			continue
		}
		c, ok := listed[[2]string{machine, session}]
		if !ok {
			continue
		}
		stoppedUnknown := c.Status == proto.StatusUnknown && ProvenStoppedRow(c)
		live := c.Status != proto.StatusOffline && c.State != proto.StateOffline && !StaleUnknownSession(c) && !stoppedUnknown
		isMain := !sub && !c.IsSubagent
		if !live && (!isMain || cleanTakeover == nil || !cleanTakeover(c)) {
			continue
		}
		if linkedAt.After(latestAny) {
			latestAny = linkedAt
		}
		if isMain && linkedAt.After(latestMain) {
			latestMain = linkedAt
		}
	}
	if latestAny.IsZero() {
		return nil
	}
	var gone map[[2]string]bool
	for i := range agentCount {
		machine, session, active, sub, linkedAt := agentAt(i)
		if !active || !linkedAt.Before(latestAny) {
			continue
		}
		key := [2]string{machine, session}
		c, ok := listed[key]
		if !ok && fresh != nil && !fresh(machine) && !sub && !linkedAt.Before(latestMain) {
			continue
		}
		archivedStopped := ok && c.Archived && ProvenStoppedRow(c) && !c.UpdatedAt.After(latestAny)
		if !ok || c.Status == proto.StatusOffline || c.State == proto.StateOffline || archivedStopped ||
			StaleUnknownSession(c) && !c.UpdatedAt.After(latestAny) {
			if gone == nil {
				gone = map[[2]string]bool{}
			}
			gone[key] = true
		}
	}
	return gone
}

// CurrentAgentsReached reports whether every active unsuperseded link was reached: either reached
// is already true, or at least one unsuperseded active link exists and every such link is on a
// fresh machine and present in cur.
func CurrentAgentsReached(
	reached bool,
	agentCount int,
	agentAt func(i int) (machine, sid string, active bool),
	cur []proto.Session,
	gone map[[2]string]bool,
	fresh func(machine string) bool,
) bool {
	if reached {
		return true
	}
	expected := 0
	for i := range agentCount {
		m, sid, active := agentAt(i)
		if !active || gone[[2]string{m, sid}] {
			continue
		}
		expected++
		if fresh != nil && !fresh(m) {
			return false
		}
		if _, ok := FindListedMachineSession(cur, m, sid); !ok {
			return false
		}
	}
	return expected > 0
}

// ReplacedRoundAgents returns indices of earlier active links that are no longer responsible for
// the round once last closes it cleanly: older links superseded in gone, or older links proven
// interrupted that last is permitted to replace. A spawned sub-agent never releases an earlier
// non-subagent main link unless it is already superseded in gone.
func ReplacedRoundAgents(
	agentCount int,
	agentAt func(i int) (machine, session string, active, sub bool, linkedAt time.Time),
	last proto.Session,
	gone map[[2]string]bool,
	interrupted func(machine, session string) bool,
) []int {
	var lastAt time.Time
	var lastSub, found bool
	for i := range agentCount {
		m, sid, active, sub, linkedAt := agentAt(i)
		if active && m == last.MachineID && proto.SessionNamesID(last, sid) {
			lastAt, lastSub, found = linkedAt, sub || last.IsSubagent, true
			break
		}
	}
	if !found {
		return nil
	}
	var out []int
	for i := range agentCount {
		m, sid, active, sub, linkedAt := agentAt(i)
		if !active || (m == last.MachineID && proto.SessionNamesID(last, sid)) || !linkedAt.Before(lastAt) {
			continue
		}
		if gone[[2]string{m, sid}] || interrupted != nil && interrupted(m, sid) && (!lastSub || sub) {
			out = append(out, i)
		}
	}
	return out
}

// WatchFallbackCandidates returns the sweep recovery candidate list for a task's fallback path.
// Normally only last is inspected; when the round's prior turn or selected representative is
// interrupted, other settled peers are appended so a newer worker's unread clean end is not
// shadowed by an already-looked interrupted session.
func WatchFallbackCandidates(last proto.Session, agents []proto.Session, interrupted bool) []proto.Session {
	candidates := []proto.Session{last}
	if !interrupted || len(agents) <= 1 {
		return candidates
	}
	for _, c := range agents {
		if c.MachineID == last.MachineID && c.SessionID == last.SessionID {
			continue
		}
		candidates = append(candidates, c)
	}
	return candidates
}

// WithPersonWait attaches persisted triage work state to any background-running session in agents
// whose current turn stopped on a person before the next list publish.
func WithPersonWait(
	agents []proto.Session,
	stoppedOnPerson func(proto.Session) bool,
	sameTurn func(proto.Session, time.Time) bool,
	workEntry func(string, string) (proto.WorkState, time.Time, bool),
) []proto.Session {
	for i, c := range agents {
		if !todoruntime.BackgroundRunning(c) || stoppedOnPerson(c) {
			continue
		}
		if w, turnAt, ok := workEntry(c.MachineID, c.SessionID); ok && sameTurn(c, turnAt) {
			if w.TurnAt.IsZero() {
				w.TurnAt = turnAt
			}
			if c.Work = &w; stoppedOnPerson(c) {
				agents[i] = c
			}
		}
	}
	return agents
}

// OwnTaskInput reports whether a message with a conversation source (#26538) is the task's own
// input rather than another conversation's: its start prompt, words from the conversation that
// handed it out or supervises it, or words matching the task's notes.
func OwnTaskInput(startIDPrefix, origin, supervisor, notes string, it proto.Item, source *proto.MessageSource) bool {
	switch id := source.ConversationID; {
	case strings.HasPrefix(it.ClientMsgID, startIDPrefix):
		return true
	case id != "" && (id == origin || supervisor != "" && id == supervisor):
		return true
	}
	return notes != "" && SameTaskRequest(it.Text, notes)
}

// CurrentTaskAgents filters out superseded sessions listed in gone.
func CurrentTaskAgents(agents []proto.Session, gone map[[2]string]bool) []proto.Session {
	if len(gone) == 0 {
		return agents
	}
	out := make([]proto.Session, 0, len(agents))
	for _, c := range agents {
		if !gone[[2]string{c.MachineID, c.SessionID}] {
			out = append(out, c)
		}
	}
	return out
}

// TaskAgentsSettledCurrent reports whether every active unsuperseded agent link is accounted for in
// agents and passes settledIn.
func TaskAgentsSettledCurrent(
	agentCount int,
	agentAt func(int) (machine, sid string, active bool),
	agents []proto.Session,
	gone map[[2]string]bool,
	settledIn func([]proto.Session, proto.Session) bool,
) bool {
	expected := 0
	for i := range agentCount {
		m, sid, active := agentAt(i)
		if active && !gone[[2]string{m, sid}] {
			expected++
		}
	}
	agents = CurrentTaskAgents(agents, gone)
	if expected == 0 || len(agents) != expected {
		return false
	}
	for _, c := range agents {
		if !settledIn(agents, c) {
			return false
		}
	}
	return true
}

// FormatTaskSettleHolders formats the settle holders for active unsuperseded agents using proven
// stopped-row promotion and unreachable-machine status.
func FormatTaskSettleHolders(
	activeCount int,
	activeAt func(int) (machine, sid, title string),
	cur []proto.Session,
	proven map[[2]string]bool,
	unreachable map[string]bool,
	settledIn func([]proto.Session, proto.Session) bool,
) string {
	return FormatSettleHolders(activeCount, func(i int) (string, string, string, bool, bool, bool, proto.Session) {
		m, sid, title := activeAt(i)
		if unreachable[m] {
			return m, sid, title, false, true, false, proto.Session{}
		}
		c, ok := FindListedMachineSession(cur, m, sid)
		if !ok {
			return m, sid, title, false, false, false, proto.Session{}
		}
		check := c
		if proven[[2]string{c.MachineID, c.SessionID}] && (check.Status == proto.StatusUnknown || ProvenStoppedRow(check)) {
			check.Status = proto.StatusIdle
		}
		return m, sid, title, true, false, settledIn(cur, check), c
	})
}

// DistinctActiveAgentCount counts distinct active (non-released, non-dismissed) task agents
// keyed by (machine, session). Callers pass canonical session IDs so alias duplicates count once.
func DistinctActiveAgentCount(count int, agentAt func(i int) (machine, session string, active bool)) int {
	seen := make(map[[2]string]struct{}, count)
	for i := range count {
		machine, session, active := agentAt(i)
		if !active || session == "" {
			continue
		}
		seen[[2]string{machine, session}] = struct{}{}
	}
	return len(seen)
}

// DistinctSessionCount counts distinct (MachineID, SessionID) pairs in sessions.
func DistinctSessionCount(sessions []proto.Session) int {
	return DistinctActiveAgentCount(len(sessions), func(i int) (string, string, bool) {
		return sessions[i].MachineID, sessions[i].SessionID, true
	})
}

// SessionBlocksResumedRecovery reports whether a settled-looking session still has live input,
// pending interaction, rate-limit/usage-limit continuation, or a transient wake that must keep
// recovery from judging its round.
func SessionBlocksResumedRecovery(c proto.Session, pendingInput, limitWaiting, rateLimited, endHeld bool) bool {
	return c.Starting || len(c.Queued) > 0 || c.QueuedRelayed > 0 || pendingInput ||
		limitWaiting || rateLimited || endHeld ||
		c.Work != nil && c.Work.Phase == proto.WorkBlocked && (c.Work.InteractionID != "" || c.Work.On == proto.WaitTransient && !c.Work.WakeAt.IsZero())
}

// ConnectedTaskComponents builds connected task-ID groups across persisted worker links and
// supervisor session ownership without touching external IO.
func ConnectedTaskComponents(
	taskCount int,
	taskAt func(i int) (id string, open bool, supervisor string, agentCount int, agentAt func(j int) (machine, session, source, via string, active bool)),
) map[string][]string {
	openTasks := map[string]bool{}
	owners := map[string]string{}
	owner := func(ref, id string) {
		if previous, exists := owners[ref]; exists && previous != id {
			owners[ref] = ""
		} else {
			owners[ref] = id
		}
	}
	for i := range taskCount {
		id, open, _, agentCount, agentAt := taskAt(i)
		if !open {
			continue
		}
		openTasks[id] = true
		for j := range agentCount {
			machine, session, _, _, active := agentAt(j)
			if active {
				owner(machine+"/"+session, id)
				owner(session, id)
			}
		}
	}
	edges := map[string][]string{}
	link := func(child, parent string) {
		if !openTasks[parent] || child == parent {
			return
		}
		edges[child] = append(edges[child], parent)
		edges[parent] = append(edges[parent], child)
	}
	for i := range taskCount {
		id, open, supervisor, agentCount, agentAt := taskAt(i)
		if !open {
			continue
		}
		for j := range agentCount {
			_, _, source, via, active := agentAt(j)
			if active && source == "worker" && via != "" {
				link(id, via)
			}
		}
		if supervisor != "" {
			link(id, owners[supervisor])
		}
	}
	groups := map[string][]string{}
	seen := map[string]bool{}
	for root := range openTasks {
		if seen[root] {
			continue
		}
		seen[root] = true
		queue := []string{root}
		var group []string
		for len(queue) > 0 {
			id := queue[0]
			queue = queue[1:]
			group = append(group, id)
			for _, next := range edges[id] {
				if !seen[next] {
					seen[next] = true
					queue = append(queue, next)
				}
			}
		}
		for _, id := range group {
			groups[id] = group
		}
	}
	return groups
}

// TaskTurnSource classifies whether items belong to a side exchange rather than the task's own work.
func TaskTurnSource(
	supervisor string,
	items []proto.Item,
	ownInput func(proto.Item, *proto.MessageSource) bool,
) (from, source string) {
	for _, it := range items {
		if it.Kind != proto.KindText && it.Kind != proto.KindNotice && !(it.Kind == proto.KindImage && it.ToolUseID == "") {
			continue
		}
		if it.Role != "user" && !(it.Role == "system" && it.Kind == proto.KindNotice) {
			continue
		}
		if f := strings.TrimSpace(it.From); f != "" {
			from = f
			if f != "Persona" && (supervisor == "" || f != supervisor) {
				return f, "peer"
			}
		}
		if src := prompts.ItemSource(it); src != nil && src.Kind == proto.SourceConversation {
			if !ownInput(it, src) {
				return src.ConversationID, "side-conversation"
			}
		} else if src != nil && src.Kind == proto.SourceMeeting {
			return from, "meeting"
		}
		text := strings.TrimSpace(it.Text)
		if it.Role == "user" && it.Kind == proto.KindText && loopInspectionRequest.MatchString(text) {
			return from, "inspection"
		}
		if prompts.IsSideConversation(text) {
			return from, "side-conversation"
		}
		if strings.Contains(text, "<cross-session-message") || strings.Contains(text, "<teammate-message") {
			return from, "peer"
		}
		injected := it.Injected
		if injected == nil {
			injected = prompts.ParseInjected(text)
		}
		if injected != nil {
			if injected.Kind == proto.InjectedFollowup && prompts.ContinuesOwnWork(injected) {
				continue
			}
			return from, "injected"
		}
	}
	return from, ""
}

// FreshTaskDoneReport verifies that a side turn still submitted a fresh, successful, task-scoped
// report_to_supervisor(kind="done") matching the live progress record and current criteria.
func FreshTaskDoneReport(
	title, notes string,
	createdAt time.Time,
	reopenedAt *time.Time,
	supUpdatedAt time.Time,
	doneWhen []string,
	progressKind, progressText string,
	progressAt time.Time,
	items []proto.Item,
	since time.Time,
	reportArgs func(proto.Item) json.RawMessage,
) (text string, evidence []string, ok bool) {
	turnKnown := !since.IsZero()
	if createdAt.After(since) {
		since = createdAt
	}
	if reopenedAt != nil && reopenedAt.After(since) {
		since = *reopenedAt
	}
	if supUpdatedAt.After(since) {
		since = supUpdatedAt
	}
	for _, it := range items {
		if (it.Role == "user" || it.Wake || it.Task != nil) && (it.Kind == proto.KindText || it.Kind == proto.KindNotice) && !it.TS.IsZero() {
			turnKnown = true
			if it.TS.After(since) {
				since = it.TS
			}
		}
	}
	if !turnKnown || progressKind != "done" || progressAt.IsZero() || progressAt.Before(since) {
		return "", nil, false
	}
	criteria := append([]string{title, notes}, doneWhen...)
	for i, it := range items {
		if it.Kind != proto.KindToolUse || it.Role != "assistant" || it.ToolUseID == "" || it.TS.IsZero() || it.TS.Before(since) {
			continue
		}
		var report struct {
			Kind     string   `json:"kind"`
			Text     string   `json:"text"`
			Evidence []string `json:"evidence"`
		}
		if json.Unmarshal(reportArgs(it), &report) != nil || report.Kind != "done" || strings.TrimSpace(report.Text) == "" ||
			progressText != textfmt.Clip(textfmt.OneLine(textfmt.Clip(strings.TrimSpace(report.Text), 2000)), 200) {
			continue
		}
		related := false
		for _, e := range report.Evidence {
			for _, criterion := range criteria {
				if c := strings.TrimSpace(criterion); c != "" && strings.Contains(e, c) {
					related = true
				}
			}
		}
		if !related {
			continue
		}
		for _, result := range items[i+1:] {
			if result.Kind == proto.KindToolResult && result.ToolUseID == it.ToolUseID {
				if !result.IsError {
					return report.Text, report.Evidence, true
				}
				break
			}
		}
	}
	return "", nil, false
}

// AllStoppedSummary evaluates whether all members in members (and any runtime child sessions in
// sessions) have been stopped for at least after at now, returning sorted dedup key, detail lines,
// and elapsed minutes.
func AllStoppedSummary(
	members map[[2]string]proto.Session,
	sessions []proto.Session,
	now time.Time,
	after time.Duration,
	extraLine string,
	proven map[[2]string]bool,
) (key, detail string, minutes int, ok bool) {
	var keys, lines []string
	var latest time.Time
	for mkey, c := range members {
		since, stopped := AllStoppedSinceProven(c, now, proven[mkey])
		if !stopped {
			return "", "", 0, false
		}
		for _, child := range sessions {
			if child.MachineID != mkey[0] || child.ParentSessionID != mkey[1] && child.RootSessionID != mkey[1] {
				continue
			}
			w := child.Work
			hasWake := w != nil && !w.WakeAt.IsZero()
			if child.Starting || len(child.Queued) > 0 ||
				child.PendingInteractions > 0 || child.State == proto.StateNeedsYou || child.AwaitsReply ||
				child.Loop != nil || child.TurnErrorResumes ||
				w != nil && w.InteractionID != "" || hasWake && w.WakeAt.After(now) {
				return "", "", 0, false
			}
			running := child.State == proto.StateWorking || child.Status == proto.StatusWorking ||
				child.BackgroundWorking || child.BackgroundWaiting || todoruntime.BackgroundRunning(child)
			// A due wake starts the quiet interval for an idle child, even without
			// UpdatedAt. Later activity wins. Running work still needs its own timestamp.
			if running || hasWake {
				at, waiting := AllStoppedBackground(child, now)
				if waiting || running && at.IsZero() {
					return "", "", 0, false
				}
				if hasWake && w.WakeAt.After(at) {
					at = w.WakeAt
				}
				if now.Sub(at) < after {
					return "", "", 0, false
				}
				if at.After(since) {
					since = at
				}
			}
		}
		if since.After(latest) {
			latest = since
		}
		ref := mkey[0] + "/" + mkey[1]
		keys = append(keys, ref+"@"+since.UTC().Format(time.RFC3339Nano))
		last := cmp.Or(strings.TrimSpace(c.Activity), strings.TrimSpace(c.LastText), "No last statement recorded")
		if w := c.Work; w != nil && (w.Wait != "" || w.Line != "") {
			last = cmp.Or(strings.TrimSpace(w.Wait), strings.TrimSpace(w.Line))
			if w.On != "" {
				last = w.On + ": " + last
			}
		}
		lines = append(lines, ref+": "+textfmt.Clip(textfmt.OneLine(last), 600))
	}
	if len(keys) == 0 || now.Sub(latest) < after {
		return "", "", 0, false
	}
	slices.Sort(keys)
	slices.Sort(lines)
	if extraLine != "" {
		lines = append(lines, extraLine)
	}
	return strings.Join(keys, "|"), strings.Join(lines, "\n"), int(now.Sub(latest).Minutes()), true
}

// TurnOpenItemID returns the opening user item ID of a paged turn, or "" if absent.
func TurnOpenItemID(items []proto.Item) string {
	if len(items) == 0 || items[0].Role != "user" {
		return ""
	}
	return items[0].ID
}

// SameUnnamedTurn reports whether a newly named closed turn matches a prior unnamed ledger entry.
func SameUnnamedTurn(
	entryKey, entryState, entryMachine, entrySession, entryOpen string,
	entryRev int64,
	entrySeen time.Time,
	c proto.Session,
	items []proto.Item,
	endKey string,
	endAt time.Time,
) bool {
	if entryKey != "" || endKey == "" || entryState == "before" || entryMachine != c.MachineID || !proto.SessionNamesID(c, entrySession) {
		return false
	}
	if open := TurnOpenItemID(items); entryOpen != "" && open != "" {
		return entryOpen == open
	}
	if entryRev != 0 && entryRev == c.Rev {
		return true
	}
	began := endAt
	if len(items) > 0 && !items[0].TS.IsZero() {
		began = items[0].TS
	}
	return !began.IsZero() && !entrySeen.IsZero() && !began.After(entrySeen)
}

// AnswerStands reports whether the answer a ledger entry was taken up with is still session c's latest: every turn
// since, the one of items too, ended with nothing to say (proto.Session.QuietEnd). That end is then the entry's own: it
// has no answer to receipt, judge or tell the supervisor of.
func AnswerStands(entryMachine, entrySession string, entrySeen time.Time, c proto.Session, items []proto.Item) bool {
	return turnread.Quiet(items) && entryMachine == c.MachineID && proto.SessionNamesID(c, entrySession) && !entrySeen.Before(c.SaidAt())
}

// TurnReceiptID computes the deterministic feed ID for a named turn receipt.
func TurnReceiptID(todo, machine, session, key string) string {
	if key == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(todo + "\x00" + machine + "\x00" + session + "\x00" + key))
	return "feed_turn_" + hex.EncodeToString(sum[:10])
}

// TurnRetryBackoff returns the exponential backoff for the n-th failed recovery attempt.
func TurnRetryBackoff(n int, base, maxDelay time.Duration) time.Duration {
	if n <= 1 {
		return 0
	}
	d := base
	for i := 2; i < n && d < maxDelay; i++ {
		d *= 2
	}
	return min(d, maxDelay)
}

// JudgmentRetryDue reports whether a failed/outage turn judgment is due for retry at now.
func JudgmentRetryDue(retryAt, judgedAt time.Time, judgedErr string, judgeDown bool, recoveryInterval time.Duration, now time.Time) bool {
	if !retryAt.IsZero() {
		return !now.Before(retryAt)
	}
	return judgedErr != "" && judgeDown && !now.Before(judgedAt.Add(recoveryInterval))
}

// TurnSignalMatches reports whether a stored turn signal matches an incoming supervision signal,
// including legacy nanosecond-precision ordinary review keys.
func TurnSignalMatches(sigKind, sigKey, sigRecipient, gKind, gKey, gRecipient, gTo string) bool {
	if sigKind != gKind || sigRecipient != gRecipient {
		return false
	}
	if sigKey == gKey {
		return true
	}
	if gKind != "review" || gRecipient != "" || gTo != "" {
		return false
	}
	old, stored := sigKey, gKey
	if len(old) < len(stored) {
		old, stored = stored, old
	}
	raw, ok := strings.CutPrefix(old, "review@")
	if !ok {
		return false
	}
	at, err := time.Parse(time.RFC3339Nano, raw)
	return err == nil && OrdinaryReviewKey(at) == stored
}

// OrdinaryReviewKey names the review a task waits for since at. updated_at is a PostgreSQL timestamptz. A review raised
// before restarting must have the same identity as the watch obtains after reading that timestamp back at microsecond
// precision.
func OrdinaryReviewKey(at time.Time) string {
	return "review@" + at.UTC().Truncate(time.Microsecond).Format(time.RFC3339Nano)
}

// NormalJSON marshals raw as a canonical sorted-key JSON object string when possible.
func NormalJSON(raw json.RawMessage) string {
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) != nil {
		return string(raw)
	}
	out, _ := json.Marshal(m)
	return string(out)
}

// InterruptCause maps a classified turn error code (or silent turn) to its receipt cause string.
func InterruptCause(code string, silent bool) string {
	if silent {
		return "no_output"
	}
	switch code {
	case proto.TurnErrorRateLimited:
		return "rate_limited"
	case proto.TurnErrorNotLoggedIn, proto.TurnErrorAuthFailed:
		return "auth"
	case proto.TurnErrorModelRoute, proto.TurnErrorModelFallbackUnavailable:
		return "model_route"
	}
	return "model_error"
}

// DeriveInterruptions computes updated receipt JSON bodies (resolution, cause, group, batch) for
// every interrupted receipt among the feed items provided via itemAt.
func DeriveInterruptions(
	count int,
	itemAt func(i int) (id, kind, ref string, at time.Time, rawBody json.RawMessage),
	resolve func(i int, wentOn bool) string,
	causeOf func(errText string, silent bool) string,
) map[string]json.RawMessage {
	type cutBody struct {
		Title   string `json:"title"`
		State   string `json:"state"`
		Machine string `json:"machine"`
		Error   string `json:"error"`
		Cause   string `json:"cause"`
		Group   string `json:"group"`
	}
	type cutItem struct {
		idx  int
		id   string
		ref  string
		at   time.Time
		raw  json.RawMessage
		body cutBody
		res  string
	}
	type batchEntry struct {
		Receipt    string `json:"receipt"`
		TodoID     string `json:"todo_id"`
		Title      string `json:"title"`
		Resolution string `json:"resolution"`
		At         string `json:"at"`
	}
	type receiptBatch struct {
		Cause    string       `json:"cause"`
		Machine  string       `json:"machine,omitempty"`
		Total    int          `json:"total"`
		Pending  int          `json:"pending"`
		Resolved int          `json:"resolved"`
		Tasks    []batchEntry `json:"tasks"`
	}
	var cuts []*cutItem
	later := map[string]time.Time{}
	for i := range count {
		id, kind, ref, at, rawBody := itemAt(i)
		if kind == "receipt" && ref != "" && at.After(later[ref]) {
			later[ref] = at
		}
		if kind != "receipt" {
			continue
		}
		var rb cutBody
		if json.Unmarshal(rawBody, &rb) == nil && rb.State == "interrupted" {
			cuts = append(cuts, &cutItem{idx: i, id: id, ref: ref, at: at, raw: rawBody, body: rb})
		}
	}
	if len(cuts) == 0 {
		return nil
	}
	slices.SortFunc(cuts, func(a, b *cutItem) int {
		if c := a.at.Compare(b.at); c != 0 {
			return c
		}
		return strings.Compare(a.id, b.id)
	})
	for _, c := range cuts {
		c.res = resolve(c.idx, later[c.ref].After(c.at))
	}
	members := map[string][]*cutItem{}
	for _, c := range cuts {
		head := c.body.Group
		if head == "" {
			head = c.id
		}
		members[head] = append(members[head], c)
	}
	distinctTasks := func(group []*cutItem) int {
		seen := map[string]bool{}
		for _, c := range group {
			seen[c.ref] = true
		}
		return len(seen)
	}
	buildBatch := func(all []*cutItem) receiptBatch {
		latest := map[string]int{}
		for i, c := range all {
			latest[c.ref] = i
		}
		group := make([]*cutItem, 0, len(all))
		for i, c := range all {
			if latest[c.ref] == i {
				group = append(group, c)
			}
		}
		cause := all[0].body.Cause
		if cause == "" {
			cause = causeOf(all[0].body.Error, false)
		}
		b := receiptBatch{Cause: cause, Total: len(group), Tasks: make([]batchEntry, 0, len(group))}
		same := true
		for _, c := range group {
			b.Tasks = append(b.Tasks, batchEntry{
				Receipt: c.id, TodoID: c.ref, Title: c.body.Title, Resolution: c.res,
				At: c.at.UTC().Format(time.RFC3339Nano),
			})
			if c.res == "pending" {
				b.Pending++
			} else {
				b.Resolved++
			}
			if c.body.Machine != group[0].body.Machine {
				same = false
			}
		}
		if same {
			b.Machine = group[0].body.Machine
		}
		return b
	}
	out := make(map[string]json.RawMessage, len(cuts))
	for _, c := range cuts {
		var raw map[string]json.RawMessage
		_ = json.Unmarshal(c.raw, &raw)
		if raw == nil {
			raw = map[string]json.RawMessage{}
		}
		raw["resolution"], _ = json.Marshal(c.res)
		if c.body.Cause == "" {
			raw["cause"], _ = json.Marshal(causeOf(c.body.Error, false))
		}
		delete(raw, "batch")
		if c.body.Group != "" && distinctTasks(members[c.body.Group]) < 2 {
			delete(raw, "group")
		}
		if group := members[c.id]; c.body.Group == "" && len(group) > 1 && distinctTasks(group) > 1 {
			raw["batch"], _ = json.Marshal(buildBatch(group))
		}
		out[c.id], _ = json.Marshal(raw)
	}
	return out
}

// SameTaskRequest reports whether ask matches the task prompt (up to the first 80 runes).
func SameTaskRequest(ask, prompt string) bool {
	ask, prompt = textfmt.OneLine(ask), textfmt.OneLine(prompt)
	if ask == "" || prompt == "" {
		return ask == prompt
	}
	if r := []rune(prompt); len(r) > 80 {
		prompt = string(r[:80])
	}
	return strings.Contains(ask, prompt)
}

// AutoDoneSkip returns why automatic done judgment should be skipped, or "" when eligible.
func AutoDoneSkip(origin string, cancelled, done bool, supState string, reopenedAt *time.Time, work time.Time, worked bool) string {
	switch {
	case origin == "":
		return "not_a_task"
	case cancelled:
		return "cancelled"
	case done:
		return "done"
	case supState == reviewTimedOutState || supState == reviewClosingState:
		return "held"
	case reopenedAt != nil && !(worked && work.After(*reopenedAt)):
		return "reopened"
	}
	return ""
}

// TaskDoneWithoutModel classifies deterministic non-model done verdicts (side turn, no reply,
// cut-off reply, or sentinel placeholder). Returns ok=false when the model judge should decide.
func TaskDoneWithoutModel(
	replyCount int,
	replyText func(i int) string,
	cutOff func(string) bool,
	sideTurnBlocked, sentinelEnabled, criteriaMet bool,
) (verdict, reasonKey string, sentinelTurn, ok bool) {
	if sideTurnBlocked {
		return "not_done", "assistant-tasks.check_side_turn", false, true
	}
	if replyCount == 0 {
		return "unsure", "assistant-tasks.check_no_reply", false, true
	}
	for i := range replyCount {
		if cutOff(replyText(i)) {
			return "not_done", "assistant-tasks.interrupted", false, true
		}
	}
	if sentinelEnabled && !criteriaMet && replyCount > 0 && transcript.ReplyPlaceholder(replyText(replyCount-1)) {
		return "not_done", "assistant-tasks.interrupted", true, true
	}
	return "", "", false, false
}

// FilterTaskRouteAgents filters routeable task sessions, removing stopped sub-agents and non-sendable
// sessions when restricted is true.
func FilterTaskRouteAgents(agents []proto.Session, restricted bool, liveOf func([]proto.Session) ([]proto.Session, proto.Session)) (live []proto.Session, last proto.Session) {
	if restricted {
		agents = slices.DeleteFunc(agents, func(c proto.Session) bool {
			return c.IsSubagent && (c.Status == proto.StatusDone || c.Status == proto.StatusOffline || c.Status == proto.StatusInterrupted)
		})
	}
	live, last = liveOf(agents)
	if restricted {
		live = slices.DeleteFunc(live, func(c proto.Session) bool { return c.Capabilities != nil && !c.Capabilities.Send })
	}
	return live, last
}

// ReceiptResolution classifies how an interrupted receipt was resolved given its todo state.
func ReceiptResolution(
	loaded, hasRef, found, cancelled, rerouted, done, accepted, newAgentLinked, wentOn, workingAfter bool,
) string {
	if !loaded || !hasRef {
		return "pending"
	}
	if !found {
		return "cancelled"
	}
	if cancelled {
		if rerouted {
			return "rerouted"
		}
		return "cancelled"
	}
	if done {
		if accepted {
			return "accepted"
		}
		return "done"
	}
	if newAgentLinked {
		return "rerouted"
	}
	if wentOn || workingAfter {
		return "resumed"
	}
	return "pending"
}

// MergeUniqueByID returns a followed by items in b whose ID is not already present in a.
func MergeUniqueByID[T any](a, b []T, idOf func(T) string) []T {
	seen := make(map[string]bool, len(a))
	out := append([]T(nil), a...)
	for _, it := range a {
		seen[idOf(it)] = true
	}
	for _, it := range b {
		if !seen[idOf(it)] {
			out = append(out, it)
		}
	}
	return out
}

// SortFeedItemsStable sorts feed items stably by timestamp then ID.
func SortFeedItemsStable[T any](items []T, atOf func(T) time.Time, idOf func(T) string) {
	slices.SortStableFunc(items, func(a, b T) int {
		if c := atOf(a).Compare(atOf(b)); c != 0 {
			return c
		}
		return strings.Compare(idOf(a), idOf(b))
	})
}

// NormalizeDoneVerdict normalizes a model judge verdict string, falling back to "unsure".
func NormalizeDoneVerdict(raw string) string {
	switch v := strings.ToLower(strings.TrimSpace(raw)); v {
	case "done", "not_done", "waiting", "needs_user":
		return v
	default:
		return "unsure"
	}
}

// ComputeDoneSignals derives merged-PR and build-number signals from unstructured replies.
func ComputeDoneSignals(
	count int,
	replyAt func(i int) (structured bool, pr string, otherPR bool, text string),
	hasMergedWords func(string) bool,
	hasBuildNumbers func(string) bool,
) (mergedPR, build bool) {
	for i := range count {
		structured, pr, otherPR, text := replyAt(i)
		if structured {
			continue
		}
		if pr != "" && !otherPR && hasMergedWords(text) {
			mergedPR = true
		}
		if hasBuildNumbers(text) {
			build = true
		}
	}
	return mergedPR, build
}

// ApplyRuntimeDoneRules enforces structured runtime delivery and owner-action verdict overrides.
func ApplyRuntimeDoneRules(verdict, reason, ownerAction string, hasRuntimeDelivery, delivery, deliveryClosable bool) (string, string) {
	reason = textfmt.Clip(textfmt.OneLine(reason), 40)
	if verdict != "needs_user" && ownerAction != "" {
		verdict, reason = "needs_user", textfmt.Clip(textfmt.OneLine(ownerAction), 40)
	}
	if hasRuntimeDelivery {
		if verdict == "waiting" || verdict == "needs_user" {
			verdict = "not_done"
		}
		if delivery && verdict == "done" && !deliveryClosable {
			verdict = "undelivered"
		}
	}
	return verdict, reason
}

// ReconnectRowUnchanged reports whether row still matches its reconnect snapshot version.
func ReconnectRowUnchanged(row proto.Session, rev int64, updatedAt time.Time) bool {
	if rev != 0 {
		return row.Rev == rev
	}
	return updatedAt.IsZero() || row.UpdatedAt.Equal(updatedAt)
}

// PruneProofCache removes entries from m whose keys are absent from active.
func PruneProofCache[K comparable, V any](m map[K]V, active map[K]bool) {
	if active == nil {
		return
	}
	for k := range m {
		if !active[k] {
			delete(m, k)
		}
	}
}

// DeleteMatching removes every entry in m for which match(k, v) is true.
func DeleteMatching[K comparable, V any](m map[K]V, match func(K, V) bool) {
	for k, v := range m {
		if match(k, v) {
			delete(m, k)
		}
	}
}

// AppendMapKeys appends every key of m to dst.
func AppendMapKeys[K comparable, V any](dst []K, m map[K]V) []K {
	for k := range m {
		dst = append(dst, k)
	}
	return dst
}

// CollectAllStoppedMembers gathers every current listed session across a connected task group for
// allStoppedSignal. Returns ok=false if any task in the group is closed, cancelled, parked, pending_review,
// has zero current agents, or has an unlisted current agent.
func CollectAllStoppedMembers(
	sessions []proto.Session,
	taskCount int,
	taskAt func(i int) (closedOrCancelled bool, supState string, gone map[[2]string]bool, agentCount int, agentAt func(j int) (machine, sid string, active bool)),
) (map[[2]string]proto.Session, bool) {
	listed := make(map[[2]string]proto.Session, len(sessions))
	for _, c := range sessions {
		listed[[2]string{c.MachineID, c.SessionID}] = c
	}
	members := map[[2]string]proto.Session{}
	for i := range taskCount {
		closed, supState, gone, agentCount, agentAt := taskAt(i)
		if closed || supState == parkedState || supState == reviewPendingState {
			return nil, false
		}
		n := 0
		for j := range agentCount {
			m, sid, active := agentAt(j)
			key := [2]string{m, sid}
			if !active || gone[key] {
				continue
			}
			c, ok := listed[key]
			if !ok {
				return nil, false
			}
			members[key] = c
			n++
		}
		if n == 0 {
			return nil, false
		}
	}
	return members, true
}

// GroupValuesByComponents maps each component member ID to a shared slice of values looked up from byID.
func GroupValuesByComponents[T any](comps map[string][]string, byID map[string]T) map[string][]T {
	groups := make(map[string][]T, len(comps))
	built := make(map[*string][]T)
	for id, ids := range comps {
		if len(ids) == 0 {
			continue
		}
		group, ok := built[&ids[0]]
		if !ok {
			group = make([]T, 0, len(ids))
			for _, memberID := range ids {
				group = append(group, byID[memberID])
			}
			built[&ids[0]] = group
		}
		groups[id] = group
	}
	return groups
}
