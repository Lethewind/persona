// Package taskconversation starts independent task conversations and restores their durable identity.
// It uses the existing task and conversation stores through a narrow manager adapter.
//
//persona:layer application
package taskconversation

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistant/startops"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Via marks the existing task/session link. Released links retain the task's identity.
const Via = "task-conversation"

// Task is a detached read of the existing task and its execution links.
type Task struct {
	row        db.TodoRow
	links      []db.TodoAgentRow
	supervised bool
	closed     bool
}

// Restore reads a task without taking ownership of the manager's mutable state.
func Restore(row db.TodoRow, links []db.TodoAgentRow, supervised, closed bool) Task {
	return Task{row: row, links: links, supervised: supervised, closed: closed}
}

// Host supplies the existing manager operations. It owns persistence, permissions and memory selection.
type Host interface {
	Lang(context.Context) i18n.Lang
	Load(context.Context) error
	Find(string) (Task, bool)
	Insert(context.Context, string, string) (Task, error)
	Link(context.Context, string, proto.Session) error
	Supervise(context.Context, string, string) error
	Overview(context.Context, string, string)
	Send(context.Context, assistantwire.StartParams, proto.Session) error
	Archive(context.Context, proto.Session)
	Start(context.Context, assistantwire.StartParams, func(context.Context, assistantwire.StartParams) (proto.Session, error)) (proto.Session, error)
	Tasks() []Task
	Root(context.Context, string) string
}

// ID is deterministic for the original execution, including reconciliation after a restart.
func ID(session proto.Session) string {
	sum := sha256.Sum256([]byte(session.MachineID + "\x00" + session.SessionID))
	return "todo_" + hex.EncodeToString(sum[:16])
}

// MessageID reuses the node's existing send-once deduplication.
func MessageID(session proto.Session) string { return "task-first:" + ID(session) }

// Failure retains the original execution receipt when task setup or first delivery is uncertain.
func Failure(lang i18n.Lang, session proto.Session, err error) startops.Outcome {
	status, body := startops.CaptureResponse(lang, func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		_ = json.NewEncoder(w).Encode(map[string]any{"session": session, "task_id": ID(session), "error": i18n.Localize(err, lang)})
	})
	return startops.Unknown(status, body)
}

// Start creates an empty execution, binds its task, and only then delivers the instruction.
func Start(ctx context.Context, h Host, p assistantwire.StartParams, start func(context.Context, assistantwire.StartParams) (proto.Session, error)) (proto.Session, error) {
	if p.Main || p.GuestTools != nil || p.Visitor || p.Public || strings.TrimSpace(p.Text) == "" {
		return proto.Session{}, &rpc.Error{Code: assistantwire.CodeBadRequest, Message: i18n.Err("assistant-task_conversation.invalid_input").Error()}
	}
	if err := h.Load(ctx); err != nil {
		return proto.Session{}, err
	}
	initial := p
	p.Task, p.Text, p.Images = false, "", nil
	session, err := h.Start(ctx, p, start)
	if err != nil {
		return session, err
	}
	if err := Ensure(ctx, h, initial, session); err != nil {
		if _, exists := h.Find(ID(session)); !exists {
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			h.Archive(cleanup, session)
			cancel()
		}
		return session, fmt.Errorf("%s: %w", i18n.T(h.Lang(ctx), "assistant-task_conversation.start_location", i18n.Args{"task": ID(session), "session": session.SessionID}), err)
	}
	return session, nil
}

// Ensure reconciles a completed node start without creating another execution or another delivery identity.
func Ensure(ctx context.Context, h Host, p assistantwire.StartParams, session proto.Session) error {
	if session.MachineID == "" || session.SessionID == "" {
		return i18n.Err("assistant-task_conversation.missing_execution")
	}
	if err := h.Load(ctx); err != nil {
		return err
	}
	id := ID(session)
	task, exists := h.Find(id)
	if !exists {
		request := p.TaskText
		if request == "" {
			request = p.Text
		}
		var err error
		task, err = h.Insert(ctx, id, request)
		if err != nil {
			return err
		}
	}
	if task.closed {
		return nil
	}
	linked := false
	for _, link := range task.links {
		if link.Via == Via && link.MachineID == session.MachineID && link.SessionID == session.SessionID && link.DismissedAt == nil {
			linked = true
		}
	}
	if !linked {
		if len(task.links) != 0 {
			return i18n.Err("assistant-task_conversation.different_binding")
		}
		if err := h.Link(ctx, id, session); err != nil {
			return err
		}
	}
	if task.row.Origin != "" && !task.supervised {
		if err := h.Supervise(ctx, id, task.row.Origin); err != nil {
			return err
		}
	}
	if !exists && task.row.Origin != "" {
		h.Overview(ctx, id, task.row.Origin)
	}
	return h.Send(ctx, p, session)
}

// Binding returns the original execution even when its worker link has been released.
func Binding(links []db.TodoAgentRow) (assistantwire.SessionRef, bool) {
	var binding assistantwire.SessionRef
	for _, link := range links {
		if link.Via != Via {
			continue
		}
		candidate := assistantwire.SessionRef{MachineID: link.MachineID, SessionID: link.SessionID}
		if binding.SessionID != "" && binding != candidate {
			return assistantwire.SessionRef{}, true
		}
		binding = candidate
	}
	return binding, binding.SessionID != ""
}

// Of recognizes all physical segments of the task's logical conversation, without consulting global history.
func Of(ctx context.Context, h Host, machine, session string) (string, bool, error) {
	if err := h.Load(ctx); err != nil {
		return "", false, err
	}
	root := h.Root(ctx, session)
	matched := ""
	for _, task := range h.Tasks() {
		for _, link := range task.links {
			if link.Via != Via || machine != "" && link.MachineID != machine || h.Root(ctx, link.SessionID) != root {
				continue
			}
			if matched != "" && matched != task.row.ID {
				return "", true, i18n.Err("assistant-task_conversation.ambiguous_binding")
			}
			matched = task.row.ID
		}
	}
	return matched, matched != "", nil
}

func bounded(text string, bytes int) string {
	text = prompts.ContextBody(text)
	if len(text) <= bytes {
		return text
	}
	text = text[:bytes]
	for !utf8.ValidString(text) {
		text = text[:len(text)-1]
	}
	return text
}

// Context is the task's bounded starting request. Shared memory is added by the manager's existing selector.
func Context(language, id, title, notes string, closed bool) string {
	state := "open"
	if closed {
		state = "closed"
	}
	return prompts.RenderTaskConversationContext(language, id, bounded(title, 512), bounded(notes, 2048), state)
}
