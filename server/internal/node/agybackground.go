package node

import (
	"encoding/json"
	"os"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/agy"
	"github.com/nwverse/persona/server/internal/node/agysubagent"
	"github.com/nwverse/persona/server/internal/proto"
)

// Antigravity background-task reconciliation. The pure step→task state machine
// (reconcile, restart/inventory/status/subagent rules, timer parsing, log-path
// validation) lives in agentexec/agy. This file keeps the Node-coupled companion
// row decoding, runtime registry read and transcript-log projection, plus thin
// aliases so the root call sites and white-box tests keep their names.

const (
	agyBackgroundEndedLimit = agy.BackgroundEndedLimit
	agyTaskPrefix           = agy.TaskPrefix
)

// agyBackgroundTasks is the reconciled background state owned by the leaf.
type agyBackgroundTasks = agy.BackgroundTasks

func agyBackgroundAt(steps []agyStep, conversation, dir string, brain *os.Root, now time.Time) agyBackgroundTasks {
	return agy.BackgroundAt(steps, conversation, dir, brain, now)
}

func agyStopped(status string) bool { return agy.BackgroundStopped(status) }

// agyRowExtras is what the Antigravity companion says on its rows beyond what the apps see.
type agyRowExtras struct {
	// background: the tasks it hides on ACP history rows for a live pane (agy_pane_background).
	background map[string][]proto.BackgroundTask
	// native: the rows whose conversation Persona neither started nor continued (agy_native, agyexited.go).
	native map[string]bool
	// acpActive says whether the companion itself has this conversation loaded or is running a turn.
	// An absent entry means the companion did not report its own activity.
	acpActive map[string]bool
	acpPIDs   map[string]int // ACP child PID, verified against the local companion before sampling CPU.
}

// agyRowExtrasFrom reads the companion-specific fields of a runtime.sessions push.
func agyRowExtrasFrom(params json.RawMessage) agyRowExtras {
	var rows agyRowExtras
	rows.background, rows.native, rows.acpActive, rows.acpPIDs = agysubagent.DecodeCompanionRows(params, runtimeIDRe.MatchString, func(tasks []proto.BackgroundTask) []proto.BackgroundTask {
		return runtimeBackground(tasks, maxRuntimeBackground, true)
	})
	return rows
}

// agyPaneRuntimeRow reads the companion row and its pane inventory from the same list update.
func (b *runtimeRegistry) agyPaneRuntimeRow(id string) (proto.Session, agyPreview, bool) {
	h := b.ownerOf(id)
	if h == nil {
		return proto.Session{}, *newAgyPreview(), false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.hello.Runtime != agyRuntimeID || h.daemon != "" {
		return proto.Session{}, *newAgyPreview(), false
	}
	row, ok := h.rowLocked(id)
	if tasks := h.agyPaneBackground[id]; len(row.Background) == 0 && len(tasks) > 0 {
		row.Background = tasks
	}
	return row, h.agyPreviews[id], ok
}

// Runtime metadata cannot grant access to node-local files. Use the local transcript
// for log paths and identify daemons before judging the remaining commands.
func (n *Node) agyRuntimeTaskLogs(s *proto.Session, conversation string, pass *codexListPass) {
	if len(s.Background) == 0 && len(s.BackgroundEnded()) == 0 {
		return
	}
	meta, ok := n.agyTranscriptMetaForList(conversation, pass)
	if !ok {
		return
	}
	agysubagent.AttachBackgroundMetadata(s, meta.background.Running(), meta.background.Ended())
	n.setAgyBackgroundWait(s, conversation, meta.background, time.Now())
}

const agyTimerExpiryGrace = agy.TimerExpiryGrace

func agyTaskLog(uri, dir, conversation, name string, brain *os.Root) string {
	return agy.TaskLog(uri, dir, conversation, name, brain)
}
