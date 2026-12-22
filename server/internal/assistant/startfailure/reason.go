package startfailure

import (
	"fmt"
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

const (
	defaultStartErrorMax       = 200
	localObjectsMissingLineMax = 2048
)

// FormatReason normalizes a failed start's reason for storage and supervision.
// Plain failures keep the 200-rune summary cap; coded refusals and workspace
// failures keep proto.CodedStartErrorMax; local_objects_missing keeps enough
// room so copyable hydration commands are not truncated mid-command. Workspace
// failures flatten only line breaks so repeated spaces in shell-quoted paths
// remain copyable.
func FormatReason(text string, coded bool, err error) string {
	if wsCode, ok := workspaceProblem(err); ok {
		limit := proto.CodedStartErrorMax
		if wsCode == "local_objects_missing" {
			limit = localObjectsMissingLineMax
		}
		return textfmt.Clip(singleLinePreserveSpaces(text), limit)
	}
	limit := defaultStartErrorMax
	if coded {
		limit = proto.CodedStartErrorMax
	}
	return textfmt.Clip(textfmt.OneLine(text), limit)
}

// FormatStoredReason formats a persisted todo StartError for stuck-task
// supervision without collapsing repeated spaces in workspace command paths or
// truncating local_objects_missing recovery commands.
func FormatStoredReason(startError string) string {
	if strings.HasPrefix(startError, "task_workspace_local_objects_missing:") {
		return textfmt.Clip(singleLinePreserveSpaces(startError), localObjectsMissingLineMax)
	}
	if strings.HasPrefix(startError, "task_workspace_") {
		return textfmt.Clip(singleLinePreserveSpaces(startError), proto.CodedStartErrorMax)
	}
	return textfmt.Clip(textfmt.OneLine(startError), proto.CodedStartErrorMax)
}

// singleLinePreserveSpaces flattens CR/LF line breaks into single spaces while
// preserving internal runs of literal spaces and tabs inside shell-quoted paths.
func singleLinePreserveSpaces(s string) string {
	s = strings.TrimSpace(s)
	if !strings.ContainsAny(s, "\r\n") {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	prevBreak := false
	for _, r := range s {
		if r == '\r' || r == '\n' {
			if !prevBreak {
				b.WriteByte(' ')
				prevBreak = true
			}
			continue
		}
		prevBreak = false
		b.WriteRune(r)
	}
	return strings.TrimSpace(b.String())
}

// AgentStartTaskWarning reports a task link problem after a successful start.
func AgentStartTaskWarning(closed bool, linkErr error) string {
	if linkErr != nil {
		return fmt.Sprintf(" Warning: the Agent started, but its task link could not be recorded: %v. "+
			"Do NOT start it again; use the existing session.", linkErr)
	}
	if closed {
		return " Warning: the task closed while the Agent started; it remains linked to that task for cleanup. Do NOT start it again."
	}
	return ""
}

// PendingAgentStart reports an unknown outcome without inviting a duplicate start.
func PendingAgentStart(machine, cwd, task, note string, closed bool) string {
	result := fmt.Sprintf("The agent may already be starting on %s in %s, but the machine did not answer within the wait, "+
		"so the result is unknown. ", machine, cwd)
	if closed {
		return result + fmt.Sprintf("Task %s closed while the start was in flight; the node's creation-id confirmation can "+
			"still link the Agent to that task for cleanup. Do NOT start it again: check the app's Agents tab (or call "+
			"agents_list) for the new session there.%s", task, note)
	}
	return result + fmt.Sprintf("Task %s stays open for the node's creation-id confirmation. Do NOT start it again: "+
		"check the app's Agents tab (or call agents_list) for a new session there, and only start again if no new session appears.%s",
		task, note)
}
