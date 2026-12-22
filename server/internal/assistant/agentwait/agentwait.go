// Package agentwait is the bounded inline observation that agent_send, agent_start and task_plan run while waiting
// for a dispatched input's reply. Wait (wait.go) is the loop: it reads the agent's session, its recent exchanges and
// the pending questions through platform.Base until an outcome settles or the wait ends. The rules in this file decide
// whether a recent-exchanges page holds this exact input's completed reply, which pending question the input raised
// and when a read is due, so they can be tested without a Service harness and shared by every wait entry point.
//
//persona:layer library
package agentwait

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
	"github.com/nwverse/persona/server/internal/transcript"
)

// MaxWait is the clamp for a requested wait_seconds; it stays below the transport's normal
// tool deadline. Expiring this budget never cancels, resends or reviews the dispatched task.
const MaxWait = 50 * time.Second

// FixedTarget returns a wait target that always resolves to one machine and session.
func FixedTarget(machine, session string) Target {
	return func(context.Context) (string, string, error) { return machine, session, nil }
}

// WaitDuration parses the wait_seconds argument and clamps it to [0, MaxWait], multiplying
// after the clamp to avoid integer overflow on untrusted input.
func WaitDuration(args json.RawMessage) (time.Duration, error) {
	var a struct {
		Seconds int `json:"wait_seconds"`
	}
	if err := json.Unmarshal(args, &a); err != nil {
		return 0, fmt.Errorf("wait_seconds: %w", err)
	}
	if a.Seconds < 0 {
		return 0, fmt.Errorf("wait_seconds must be a nonnegative integer")
	}
	return time.Duration(min(a.Seconds, int(MaxWait/time.Second))) * time.Second, nil
}

// PollInterval is how often a wait re-reads the agent's recent exchanges.
const PollInterval = time.Second

// FinalReadBudget bounds transcript reconciliation after the wait deadline when the last
// regular poll did not settle an outcome: a reply landing in the final window must be
// returned, not reported as a timeout.
const FinalReadBudget = time.Second

// FallbackPollMultiplier scales the fallback item-read cadence from the poll interval so
// unchanged or still-working sessions only re-read transcripts periodically (8s at 1s polls).
const FallbackPollMultiplier = 8

type sessionSnapshot struct {
	status              string
	rev                 int64
	updatedAt           int64
	lastText            string
	pendingInteractions int
}

func snapshotOf(c proto.Session) sessionSnapshot {
	var updated int64
	if !c.UpdatedAt.IsZero() {
		updated = c.UpdatedAt.UnixNano()
	}
	return sessionSnapshot{
		status:              c.Status,
		rev:                 c.Rev,
		updatedAt:           updated,
		lastText:            c.LastText,
		pendingInteractions: c.PendingInteractions,
	}
}

// PollGate skips redundant session.items RPCs while waiting on a child session whose live snapshot
// cannot yet produce a completed reply, while always reading on the first poll, target change,
// state/metadata transitions, one immediate retry after a non-working read (covering single-tick
// Working->Done transcript flush races), periodic fallback, or final deadline recheck.
type PollGate struct {
	hasRead             bool
	machine             string
	session             string
	lastReadAt          time.Time
	lastSnap            sessionSnapshot
	nonWorkingUnchanged int
}

// HasRead reports whether at least one transcript read with a live session snapshot has completed.
func (g *PollGate) HasRead() bool { return g.hasRead }

// ShouldRead reports whether pollOnce should issue a session.items RPC at now.
func (g *PollGate) ShouldRead(machine, session string, now time.Time, fallback time.Duration, c proto.Session) bool {
	if !g.hasRead || machine != g.machine || session != g.session {
		return true
	}
	if fallback <= 0 || now.Sub(g.lastReadAt) >= fallback {
		return true
	}
	snap := snapshotOf(c)
	if snap.status == proto.StatusWorking {
		return g.lastSnap.status != proto.StatusWorking || snap.pendingInteractions != g.lastSnap.pendingInteractions
	}
	if snap != g.lastSnap {
		return true
	}
	return g.nonWorkingUnchanged < 1
}

// Record notes a completed session.items read and its observed live session snapshot.
func (g *PollGate) Record(machine, session string, now time.Time, c proto.Session, hasSnap bool) {
	if !hasSnap {
		g.hasRead = false
		g.nonWorkingUnchanged = 0
		return
	}
	snap := snapshotOf(c)
	if g.hasRead && machine == g.machine && session == g.session && snap == g.lastSnap && snap.status != proto.StatusWorking {
		g.nonWorkingUnchanged++
	} else {
		g.nonWorkingUnchanged = 0
	}
	g.hasRead = true
	g.machine = machine
	g.session = session
	g.lastReadAt = now
	g.lastSnap = snap
}

// RunLoop polls until pollOnce settles a terminal outcome, ctx is cancelled, or wait expires.
// When wait expires while ctx is still alive without a decision, it forces a final read. Only an unsettled
// terminal snapshot needs further reads within FinalReadBudget. Returns "" when pollOnce decided, otherwise "cancelled" or "timeout".
func RunLoop(ctx context.Context, wait, pollInterval time.Duration, pollOnce func(pollCtx context.Context, force bool) (decided, stop bool)) string {
	// Session status and transcript pages are published independently. Both phases
	// use the same decision rules, with forced reads while the last page catches up.
	poll := func(window context.Context, interval time.Duration, force bool) bool {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for window.Err() == nil {
			if decided, stop := pollOnce(window, force); decided || stop {
				return decided
			}
			select {
			case <-window.Done():
			case <-ticker.C:
			}
		}
		return false
	}
	wctx, cancel := context.WithTimeout(ctx, min(wait, MaxWait))
	defer cancel()
	if poll(wctx, pollInterval, false) {
		return ""
	}
	if ctx.Err() == nil && wctx.Err() != nil {
		finalCtx, finish := context.WithTimeout(ctx, FinalReadBudget)
		defer finish()
		if poll(finalCtx, FinalReadBudget/5, true) {
			return ""
		}
	}
	if ctx.Err() != nil {
		return "cancelled"
	}
	return "timeout"
}

// MatchQuestion returns the first non-private pending question or elicitation for machine/session
// created at or after inputTS.
func MatchQuestion(interactions []proto.Interaction, machine, session string, inputTS time.Time) (proto.Interaction, bool) {
	if inputTS.IsZero() {
		return proto.Interaction{}, false
	}
	for _, ix := range interactions {
		if ix.SessionID == session && (ix.MachineID == "" || ix.MachineID == machine) &&
			(ix.Kind == proto.IxQuestion || ix.Kind == proto.IxElicitation) && !ix.Private &&
			!ix.CreatedAt.Before(inputTS) {
			return ix, true
		}
	}
	return proto.Interaction{}, false
}

// FindInput returns the user item carrying the exact input correlator. A later plain user
// text without the correlator makes attribution ambiguous and reports not found, so the
// wait never substitutes a newer message for the input it sent.
func FindInput(items []proto.Item, inputID string) (proto.Item, bool) {
	var input proto.Item
	for _, it := range items {
		if it.Role != "user" {
			continue
		}
		if it.ClientMsgID == inputID {
			input = it
		} else if it.Kind == proto.KindText && input.ID != "" {
			return proto.Item{}, false
		}
	}
	return input, input.ID != ""
}

// Observe accepts only the final reply to this input. A system turn marker need
// not advance the session's last activity beyond the reply itself.
func Observe(items []proto.Item, inputID string, c proto.Session) (state, reply, detail string, ok bool) {
	if inputID == "" {
		return "", "", "", false
	}
	seen, active, ended, hasEvidence := false, false, false, false
	var replyItem proto.Item
	var activityTS time.Time
	noteActivity := func(it proto.Item) {
		if (it.Role == "user" || it.Role == "assistant") && !it.TS.IsZero() && it.TS.After(activityTS) {
			activityTS = it.TS
		}
	}
	for _, it := range items {
		switch {
		case it.Role == "user" && it.ClientMsgID == inputID:
			seen, replyItem, hasEvidence, activityTS, active, ended = true, proto.Item{}, false, it.TS, false, false
		case !seen:
			continue
		case it.Role == "user" && it.Kind == proto.KindText:
			return "", "", "", false
		case it.Role == "assistant" && it.Kind == proto.KindText && !it.Narration && strings.TrimSpace(it.Text) != "":
			noteActivity(it)
			if it.ID != "" && !it.TS.IsZero() {
				hasEvidence = true
			}
			if it.IsError || it.ModelRefusal != nil || it.CodexHeartbeatQuiet ||
				assistantwire.CutOff(it.Text) || (it.FullSize == 0 && transcript.ReplyPlaceholder(it.Text)) {
				active = true
				continue
			}
			replyItem, active, ended = it, false, false
		case it.Kind == proto.KindVisualization, it.Kind == proto.KindRecap, it.Role == "system" && it.Kind == "model_change":
			noteActivity(it)
			continue
		case it.Kind == "turn_duration":
			ended = true
		case it.Kind == proto.KindNotice && !it.IsError && it.ModelRefusal == nil &&
			it.Text != transcript.InterruptedNotice && !strings.HasPrefix(it.Text, transcript.APIErrorPrefix) && !assistantwire.CutOff(it.Text) &&
			!it.Wake && it.Task == nil && it.Injected == nil:
			noteActivity(it)
			continue
		default:
			noteActivity(it)
			if it.Role == "assistant" && it.ID != "" && !it.TS.IsZero() {
				hasEvidence = true
			}
			if it.Kind == proto.KindNotice && (it.IsError || it.ModelRefusal != nil || it.Text == transcript.InterruptedNotice ||
				strings.HasPrefix(it.Text, transcript.APIErrorPrefix) || assistantwire.CutOff(it.Text)) {
				// System notices do not advance Meta.LastActivity (observeActivity skips Role=="system"),
				// so record turn failure/stop evidence without advancing activityTS beyond non-system items.
				hasEvidence = true
			}
			active = true
		}
	}
	switch c.Status {
	case proto.StatusDone, proto.StatusIdle:
		if replyItem.ID == "" || replyItem.TS.IsZero() || active {
			return "", "", "", false
		}
		fresh := !c.UpdatedAt.Before(replyItem.TS)
		// Only an actual end marker can supersede a stale snapshot. Some runtimes
		// otherwise infer an end from the very reply we are trying to confirm.
		if !fresh && ended {
			key, end := transcript.LastTurnEndForSession(c, items)
			fresh = key != "" && !end.Before(replyItem.TS)
		}
		if fresh {
			return "completed", textfmt.Clip(replyItem.Text, 40000), "", true
		}
	case proto.StatusInterrupted, proto.StatusOffline:
		if hasEvidence && !activityTS.IsZero() && !c.UpdatedAt.Before(activityTS) {
			return "interrupted", "", "The agent stopped; its latest text is not confirmed as a completed reply.", true
		}
	}
	return "", "", "", false
}
