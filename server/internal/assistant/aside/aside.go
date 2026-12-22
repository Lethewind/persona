package aside

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/codereview"
	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// Side chats of assistant conversations (docs/assistant/assistant.md "Side chats"): the owner asks a question beside an
// assistant conversation (the main chat, a direction's lead, an ordinary chat) without interrupting it or adding to it.
// The side knows the conversation (a copy or a record) and inherits its execution permissions. The prompt asks it to
// read and answer by default; explicitly requested actions use the source's authority (the root's aside_policy.go).
//
// POST /api/v1/assistant/conversations/{id}/aside {text, lang?, client_msg_id?, machine_id?} → {session_id, send_error?}
//
// The side's origin is noted before anything exists on the node (the copy takes the id chosen here), so no moment
// can lose the source identity used for task attribution. A node without side-chat support is refused (409
// aside_unsupported) rather than given a plain branch.

// DeviceAssistantAside and DeviceAssistantAsideLink are the node's side chat calls (node/assistant_aside.go).
const (
	DeviceAssistantAside     = "assistant.aside"
	DeviceAssistantAsideLink = "assistant.aside_link"
)

// asideTextCap bounds the question, in runes (the Agent side chats' cap).
const asideTextCap = 32000

// asideTitleCap bounds the side's name, cut from the question, in runes.
const asideTitleCap = 40

type asideRequest struct {
	Text        string `json:"text"`
	Lang        string `json:"lang"`
	ClientMsgID string `json:"client_msg_id"`
	MachineID   string `json:"machine_id"` // "" is the conversation's own
}

type asideResult struct {
	SessionID string `json:"session_id"`
	SendError string `json:"send_error,omitempty"`
}

// asideNodeResult is assistant.aside's answer (node/assistant_aside.go assistantAsideResult).
type asideNodeResult struct {
	SessionID      string `json:"session_id"`
	MidTurn        bool   `json:"mid_turn"`
	Record         string `json:"record"`
	Agent          string `json:"agent"`
	Launcher       string `json:"launcher"`
	Model          string `json:"model"`
	Parent         string `json:"parent"`
	Cwd            string `json:"cwd"`
	PermissionMode string `json:"permission_mode"`
	Effort         string `json:"effort"`
	ConfigDir      string `json:"config_dir"`
}

// asideError is a refusal with its code and the HTTP status it goes out as.
type asideError struct {
	status int
	code   string
	err    error
}

func (e *asideError) Error() string { return e.err.Error() }
func (e *asideError) Unwrap() error { return e.err }

func asideRefused(status int, code, key string) error {
	return &asideError{status: status, code: code, err: i18n.Err("assistant-aside." + key)}
}

// Routes serves the side chats' two routes: the opening above, and the promotion of a side question.
func (c *Component) Routes() {
	c.asidePromoteRoute()
	c.host.Handle("POST /api/v1/assistant/conversations/{id}/aside", func(w http.ResponseWriter, r *http.Request) {
		if !requestrole.Full(r) {
			apierr.Write(w, http.StatusForbidden, errors.New("only a full device can open a side chat"))
			return
		}
		var in asideRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&in); err != nil && !errors.Is(err, io.EOF) {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		lang := c.host.AppLang(r.Context(), in.Lang)
		ctx := i18n.With(r.Context(), lang)
		ctx, cancel := context.WithTimeout(ctx, 2*time.Minute) // a copy, then a process to start for its first message
		defer cancel()
		res, err := c.openAside(ctx, in.MachineID, r.PathValue("id"), in, lang)
		var ae *asideError
		switch {
		case errors.As(err, &ae):
			apierr.WriteCode(w, ae.status, ae.code, errors.New(i18n.Localize(ae.err, lang)))
		case err != nil:
			apierr.Call(w, err)
		default:
			apierr.WriteJSON(w, res)
		}
	})
}

// openAside opens a side chat of conversation id (its public id) with the question in.Text.
func (s *Component) openAside(ctx context.Context, machine, id string, in asideRequest, lang i18n.Lang) (asideResult, error) {
	text := strings.TrimSpace(in.Text)
	if text == "" {
		return asideResult{}, asideRefused(http.StatusBadRequest, "aside_text_required", "text_required")
	}
	if utf8.RuneCountInString(text) > asideTextCap {
		return asideResult{}, asideRefused(http.StatusBadRequest, "aside_text_too_long", "text_too_long")
	}
	id = strings.TrimSpace(id)
	if machine == "" {
		machine = s.host.DirectionMachine(ctx, id)
	}
	if err := s.asideEligible(ctx, machine, id); err != nil {
		return asideResult{}, err
	}
	if !s.asideNodeReady(machine) {
		return asideResult{}, asideRefused(http.StatusConflict, "aside_unsupported", "node_outdated")
	}
	parentTitle, parentSpace := "", ""
	if c, ok := s.host.Session(ctx, machine, id); ok {
		parentTitle = strings.TrimSpace(c.Title)
		parentSpace = spaceOf(c)
	}
	sideID := codereview.NewUUID()
	// Noted first: should the response be lost, the copy still has a recorded source.
	s.host.OriginSet(ctx, machine, sideID, conversationhistory.OriginAside, id, "")
	var made asideNodeResult
	err := s.host.Call(ctx, machine, DeviceAssistantAside, map[string]any{"session_id": id, "new_session_id": sideID, "title": asideTitle(text)}, &made)
	if err != nil {
		var re *rpc.Error
		if errors.As(err, &re) && re.Code == "aside_unsupported" {
			return asideResult{}, &asideError{status: http.StatusConflict, code: "aside_unsupported", err: err}
		}
		return asideResult{}, err
	}
	note := prompts.AssistantAside{SourceID: id, Language: string(lang), Parent: parentTitle, Message: text}
	if made.SessionID != "" {
		if made.SessionID != sideID { // a node that picked its own id: noted as well before the first message
			s.host.OriginSet(ctx, machine, made.SessionID, conversationhistory.OriginAside, id, "")
		}
		note.Forked, note.MidTurn = true, made.MidTurn
		res := asideResult{SessionID: made.SessionID}
		params := map[string]any{"session_id": made.SessionID, "text": prompts.RenderAssistantAside(note)}
		if in.ClientMsgID != "" {
			params["client_msg_id"] = in.ClientMsgID
		}
		if err := s.host.Call(ctx, machine, assistantwire.DeviceAssistantSend, params, nil); err != nil {
			res.SendError = i18n.Localize(err, lang)
		}
		return res, nil
	}
	// No copy (a Codex conversation): a new conversation on what it runs on, told the record.
	note.Record = made.Record
	sess, err := s.host.Start(ctx, assistantwire.StartParams{MachineID: machine, Space: parentSpace, Cwd: made.Cwd, Launcher: made.Launcher, Model: made.Model,
		PermissionMode: made.PermissionMode, Effort: made.Effort, ConfigDir: made.ConfigDir,
		Text: prompts.RenderAssistantAside(note), Origin: conversationhistory.OriginAside, OriginRef: id, ClientMsgID: in.ClientMsgID})
	if err != nil {
		return asideResult{}, err
	}
	parent := textfmt.FirstNonEmpty(made.Parent, id)
	if err := s.host.Call(ctx, sess.MachineID, DeviceAssistantAsideLink, map[string]any{"session_id": sess.SessionID, "side_of": parent}, nil); err != nil {
		s.host.Logf("assistant: link side chat %s to %s: %v", textfmt.Short(sess.SessionID), textfmt.Short(parent), err)
	}
	return asideResult{SessionID: sess.SessionID}, nil
}

// asideNodeReady: machine's node makes assistant side chats (nodeproto.AssistantAside, which the Host asks).
func (c *Component) asideNodeReady(machine string) bool {
	if c.asideAnnounced != nil {
		return c.asideAnnounced(machine)
	}
	return c.host.NodeAnnounced(machine)
}

// asideEligible refuses a side chat of a conversation that cannot have one: not an assistant conversation of this
// manager's, archived, a guest's, in a private-chat visitor's tree (or one whose tree cannot be told: the side chat
// would read as the owner's), an Inbox handling chat, the background supervisor, a scheduled task's own conversation,
// a meeting's room, or a side chat itself.
func (s *Component) asideEligible(ctx context.Context, machine, id string) error {
	unsupported := asideRefused(http.StatusConflict, "aside_unsupported", "unsupported")
	if id == "" || machine == "" {
		return unsupported
	}
	c, ok := s.host.Session(ctx, machine, id)
	if !ok || !c.Assistant || c.IsDeleted() || c.Archived {
		return unsupported
	}
	if s.host.IsBackground(ctx, id) || s.host.IsRoom(id) {
		return unsupported
	}
	if closed, err := s.host.GuestOrVisitor(ctx, machine, id); err != nil {
		return err
	} else if closed {
		return unsupported
	}
	origin, ok := s.host.OriginOf(ctx, id)
	if !ok {
		return errors.New("the conversations' origins could not be read")
	}
	switch origin {
	case conversationhistory.OriginInbox, conversationhistory.OriginAside, conversationhistory.OriginTask:
		return unsupported
	}
	return nil
}

// asideTitle is a side chat's name: its question on one line, cut.
func asideTitle(text string) string {
	// Composer quote blocks carry source links before the question; titles name the question itself.
	lines := strings.Split(text, "\n")
	for len(lines) > 0 && (strings.TrimSpace(lines[0]) == "" || strings.HasPrefix(strings.TrimSpace(lines[0]), ">")) {
		lines = lines[1:]
	}
	if question := strings.TrimSpace(strings.Join(lines, "\n")); question != "" {
		text = question
	}
	t := strings.Join(strings.Fields(text), " ")
	if r := []rune(t); len(r) > asideTitleCap {
		t = string(r[:asideTitleCap]) + "…"
	}
	return t
}
