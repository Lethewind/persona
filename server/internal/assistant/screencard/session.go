package screencard

import (
	"cmp"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/idleclose"
	todoruntime "github.com/nwverse/persona/server/internal/assistant/todo/runtime"
	"github.com/nwverse/persona/server/internal/dialogwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

// Ended detects positive evidence that no running terminal can own the dialog.
// A disconnected host or an unknown state alone is not evidence of exit.
func Ended(s proto.Session) bool {
	return s.Archived || s.IsDeleted() || s.Status == proto.StatusOffline ||
		!s.Starting && s.Status != proto.StatusWorking && s.Capabilities != nil &&
			!s.Capabilities.Send && s.Capabilities.StopCause.String() != "unknown"
}

// IsSession matches an interaction to the session's current or former inventory ID.
func IsSession(s proto.Session, id string) bool {
	return id == s.SessionID || id == s.ConversationID() || slices.Contains(s.Aliases(), id)
}

// CurrentOccurrence prevents a late screen announcement from replacing a newer occurrence.
func CurrentOccurrence(ix proto.Interaction, pending func(string) (proto.Interaction, bool)) bool {
	if ix.Kind != proto.IxScreen {
		return true
	}
	current, ok := pending(ix.ID)
	return ok && current.CreatedAt.Equal(ix.CreatedAt)
}

// TaskScreenOccurrence selects only the old, plain startup cards approved by the task close pass.
func TaskScreenOccurrence(ids []string, now time.Time) func(proto.Interaction) bool {
	return func(ix proto.Interaction) bool {
		return strings.HasPrefix(ix.ID, "scr_") && slices.Contains(ids, ix.ID) && !ix.CreatedAt.Round(0).After(now.Round(0))
	}
}

// ProbeDelay gives a runtime's own approval hooks a head start over the screen probe.
func ProbeDelay(agent string, hooks bool, codex, hook time.Duration) time.Duration {
	switch {
	case agent == "codex" || agent == "traex":
		return codex
	case hooks:
		return hook
	}
	return 0
}

// IdleTaskWait excludes work that can still be active even while a terminal is blocked.
func IdleTaskWait(s proto.Session) bool {
	switch s.Status {
	case proto.StatusBlocked, proto.StatusIdle, proto.StatusDone, proto.StatusInterrupted:
		return !s.Assistant && !s.BackgroundWaiting && !todoruntime.SessionActive(s) &&
			!idleclose.HasUnfinishedWork(s) && (s.Work == nil || s.Work.WakeAt.IsZero())
	default:
		return false
	}
}

// StaleTaskWait requires the same inactive wait to predate a known task closure.
func StaleTaskWait(s proto.Session, done, now time.Time, grace time.Duration) bool {
	done, now = done.Round(0), now.Round(0)
	return IdleTaskWait(s) && !done.IsZero() && !s.UpdatedAt.Round(0).After(done) && now.Sub(done) >= grace
}

// TaskPeer is one live agent link in a closed task.
type TaskPeer struct {
	task, machine, session string
}

// NewTaskPeer links one agent to its closed task.
func NewTaskPeer(task, machine, session string) TaskPeer {
	return TaskPeer{task: task, machine: machine, session: session}
}

// ActiveTaskSibling keeps a closed task's old screen while another agent of that task still has live work.
func ActiveTaskSibling(peers []TaskPeer, row proto.Session, sameMachine func(string, string) bool, lookup func(string, string) (proto.Session, bool)) bool {
	tasks := map[string]bool{}
	for _, p := range peers {
		if sameMachine(p.machine, row.MachineID) && IsSession(row, p.session) {
			tasks[p.task] = true
		}
	}
	for _, p := range peers {
		if !tasks[p.task] || sameMachine(p.machine, row.MachineID) && IsSession(row, p.session) {
			continue
		}
		if sibling, ok := lookup(p.machine, p.session); ok && taskSiblingActive(sibling) {
			return true
		}
	}
	return false
}

func taskSiblingActive(s proto.Session) bool {
	if Ended(s) {
		return false
	}
	switch s.Status {
	case proto.StatusIdle, proto.StatusDone, proto.StatusInterrupted:
	default:
		return true // working, waiting, unknown, and states introduced by newer nodes
	}
	return todoruntime.SessionActive(s) || s.BackgroundWaiting || idleclose.HasUnfinishedWork(s) ||
		s.Work != nil && !s.Work.WakeAt.IsZero()
}

// CoversScreen reports whether an existing card already represents the terminal's wait.
// Codex's async questions and a command's input box are not terminal dialogs.
func CoversScreen(ix proto.Interaction, codex bool) bool {
	return !(codex && (ix.ToolName == "request_user_input_async" || ix.ToolName == proto.CommandInputTool))
}

// ReadDialog decodes a terminal probe. Pane-less sources can return a kept Held
// message but no terminal keys, while older nodes return only the screen text.
func ReadDialog(call func(any) error, locale func() i18n.Lang) (string, *screen.Dialog, bool, error) {
	var scr struct {
		Text  string           `json:"text"`
		Rev   string           `json:"dialog_rev"`
		Owned bool             `json:"codex_approval_owned"`
		Held  *dialogwire.Held `json:"held"`
	}
	if err := call(&scr); err != nil {
		return "", nil, false, err
	}
	lang := locale()
	d := Dialog(scr.Text, scr.Rev, lang)
	if d == nil && scr.Held != nil && scr.Held.Deliver == "" && scr.Held.Deny == "" {
		return scr.Text, ReadOnlyHeld(*scr.Held, cmp.Or(scr.Rev, "ro"+scr.Held.FromSession), lang), scr.Owned, nil
	}
	var sent *dialogwire.HeldSend
	if scr.Held != nil {
		sent = &scr.Held.HeldSend
	}
	return scr.Text, WithHeld(d, sent, lang), scr.Owned, nil
}
