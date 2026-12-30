package extmgr

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/lifecycle"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/botport"
	"github.com/nwverse/persona/server/internal/i18n"
)

const (
	todoConfirmationPrefix = "extensions.todo_confirmation."
	coreTodoFromSourcePath = "/api/v1/todos/from-source"
)

type todoConfirmation struct {
	ID        string                          `json:"id"`
	Scope     string                          `json:"scope"`
	AppID     string                          `json:"app_id"`
	Owner     string                          `json:"owner"`
	Chat      string                          `json:"chat"`
	Request   assistantwire.SourceTodoRequest `json:"request"`
	ExpiresAt time.Time                       `json:"expires_at"`
	State     string                          `json:"state"`
	TodoID    string                          `json:"todo_id,omitempty"`
}

type todoConfirmationRequest struct {
	assistantwire.SourceTodoRequest
	ExpiresAt time.Time `json:"expires_at"`
}

type todoConfirmationReply struct {
	ID        string    `json:"id"`
	State     string    `json:"state"`
	ExpiresAt time.Time `json:"expires_at"`
	TodoID    string    `json:"todo_id,omitempty"`
}

func confirmationView(rec todoConfirmation, now time.Time) todoConfirmationReply {
	state := rec.State
	if state == "pending" && !now.Before(rec.ExpiresAt) {
		state = "expired"
	}
	return todoConfirmationReply{rec.ID, state, rec.ExpiresAt, rec.TodoID}
}

func confirmationID(scope, source, key string) string {
	raw, _ := json.Marshal([]string{scope, source, key})
	hash := sha256.Sum256(raw)
	return hex.EncodeToString(hash[:])
}

func (h *Manager) todoConfirmationRoutes(api *http.ServeMux) {
	api.HandleFunc("POST /api/v1/bots/feishu/todo-confirmations", h.postTodoConfirmation)
	api.HandleFunc("GET /api/v1/bots/feishu/todo-confirmations/{id}", h.getTodoConfirmation)
}

func (h *Manager) postTodoConfirmation(w http.ResponseWriter, r *http.Request) {
	scope, err := lifecycle.SourceTodoScope(r)
	if err != nil {
		writeErr(w, http.StatusForbidden, err)
		return
	}
	var in todoConfirmationRequest
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if err := lifecycle.ValidateSourceTodo(&in.SourceTodoRequest); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	now := time.Now().UTC()
	if in.ExpiresAt.IsZero() {
		in.ExpiresAt = now.Add(24 * time.Hour)
	}
	if !now.Before(in.ExpiresAt) || in.ExpiresAt.After(now.Add(7*24*time.Hour)) {
		writeErr(w, http.StatusBadRequest, errors.New("expires_at must be within the next seven days"))
		return
	}
	api, set := h.botAPI()
	if api == nil || set.Owner == nil || set.Owner.OpenID == "" || set.Owner.ChatID == "" {
		writeErr(w, http.StatusServiceUnavailable, errors.New("the owner must pair the private Feishu/Lark bot first"))
		return
	}
	st, ok := h.store.(connectorSettingsStore)
	if !ok {
		writeErr(w, http.StatusServiceUnavailable, errors.New("confirmation store unavailable"))
		return
	}
	rec := todoConfirmation{ID: confirmationID(scope, in.Source, in.SourceKey), Scope: scope, AppID: api.AppID(), Owner: set.Owner.OpenID, Chat: set.Owner.ChatID, Request: in.SourceTodoRequest, ExpiresAt: in.ExpiresAt, State: "pending"}
	_, err = st.UpdateSetting(r.Context(), todoConfirmationPrefix+rec.ID, func(raw json.RawMessage) (json.RawMessage, error) {
		if len(raw) > 0 && string(raw) != "null" {
			var old todoConfirmation
			if err := json.Unmarshal(raw, &old); err != nil {
				return nil, err
			}
			if old.Scope != rec.Scope || old.Request != rec.Request || old.Owner != rec.Owner || old.Chat != rec.Chat || old.AppID != rec.AppID {
				return nil, errors.New("source confirmation conflicts with its original request or paired owner")
			}
			rec = old
			return raw, nil
		}
		return json.Marshal(rec)
	})
	if err != nil {
		writeErr(w, http.StatusConflict, err)
		return
	}
	if confirmationView(rec, now).State == "pending" {
		lang := h.userLang()
		card := botcard.NewCard(i18n.T(lang, "todo-confirmation.title"), "blue", in.Title)
		card.Markdown(botcard.EscapeMarkdown(in.Title))
		if in.Notes != "" {
			card.Markdown(botcard.EscapeMarkdown(in.Notes))
		}
		card.Markdown(i18n.T(lang, "todo-confirmation.expires", i18n.Args{"time": rec.ExpiresAt.Format(time.RFC3339)}))
		card.Buttons(botcard.Btn(i18n.T(lang, "todo-confirmation.accept"), "primary", map[string]any{"a": "todo_confirm", "id": rec.ID, "choice": "accept"}), botcard.Btn(i18n.T(lang, "todo-confirmation.reject"), "default", map[string]any{"a": "todo_confirm", "id": rec.ID, "choice": "reject"}))
		content, err := json.Marshal(card)
		if err == nil {
			_, err = api.Send(r.Context(), "chat_id", rec.Chat, botcard.TypeInteractive, h.markCard(string(content)), rec.ID[:32])
		}
		if err != nil {
			writeErr(w, http.StatusBadGateway, err)
			return
		}
	}
	writeJSON(w, confirmationView(rec, now))
}

func (h *Manager) getTodoConfirmation(w http.ResponseWriter, r *http.Request) {
	scope, err := lifecycle.SourceTodoScope(r)
	if err != nil {
		writeErr(w, http.StatusForbidden, err)
		return
	}
	id := r.PathValue("id")
	if len(id) != 64 {
		writeErr(w, http.StatusNotFound, errors.New("confirmation not found"))
		return
	}
	if _, err := hex.DecodeString(id); err != nil {
		writeErr(w, http.StatusNotFound, errors.New("confirmation not found"))
		return
	}
	if h.store == nil {
		writeErr(w, http.StatusServiceUnavailable, errors.New("confirmation store unavailable"))
		return
	}
	var rec todoConfirmation
	found, err := h.store.Setting(r.Context(), todoConfirmationPrefix+id, &rec)
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, err)
		return
	}
	if !found || rec.Scope != scope {
		writeErr(w, http.StatusNotFound, errors.New("confirmation not found"))
		return
	}
	writeJSON(w, confirmationView(rec, time.Now()))
}

// claimTodoConfirmation persists acceptance before its effect. A retry of an accepted request may finish
// after expiry, but a pending request can never acquire acceptance after expiry or from another pairing.
func claimTodoConfirmation(ctx context.Context, st connectorSettingsStore, id, app, owner, chat, choice string, now time.Time) (todoConfirmation, error) {
	var rec todoConfirmation
	_, err := st.UpdateSetting(ctx, todoConfirmationPrefix+id, func(raw json.RawMessage) (json.RawMessage, error) {
		if err := json.Unmarshal(raw, &rec); err != nil {
			return nil, errors.New("confirmation not found")
		}
		if rec.ID != id || rec.AppID != app || rec.Owner != owner || rec.Chat != chat || app == "" || owner == "" || chat == "" {
			return nil, errors.New("confirmation belongs to a different owner or private chat")
		}
		if choice != "accept" && choice != "reject" {
			return nil, errors.New("invalid confirmation choice")
		}
		if rec.State == "pending" {
			switch {
			case !now.Before(rec.ExpiresAt):
				rec.State = "expired"
			case choice == "reject":
				rec.State = "rejected"
			default:
				rec.State = "accepting"
			}
		}
		return json.Marshal(rec)
	})
	return rec, err
}

func (h *Manager) todoConfirmationAction(ctx context.Context, api botport.Client, set FeishuBotSettings, app, chat string, a *botcard.CardAction) any {
	lang := h.userLang()
	refused := func() any { return toast("error", i18n.T(lang, "todo-confirmation.refused")) }
	if set.Owner == nil || chat == "" || chat != set.Owner.ChatID || a.Operator.OpenID != set.Owner.OpenID || app == "" || app != api.AppID() || !botcard.FromOfficialConnection(ctx) || a.Context.MessageID == "" {
		return refused()
	}
	id := a.Str("id")
	if len(id) != 64 {
		return refused()
	}
	if _, err := hex.DecodeString(id); err != nil {
		return refused()
	}
	st, ok := h.store.(connectorSettingsStore)
	if !ok {
		return refused()
	}
	rec, err := claimTodoConfirmation(ctx, st, id, app, set.Owner.OpenID, chat, a.Str("choice"), time.Now())
	if err != nil {
		return refused()
	}
	if rec.State == "accepting" && a.Str("choice") == "accept" {
		body, err := json.Marshal(rec.Request)
		if err != nil {
			return refused()
		}
		header := map[string][]string{assistantwire.RoleHeader: {"full"}}
		if strings.HasPrefix(rec.Scope, "extension:") {
			header[assistantwire.RoleHeader] = []string{"extension"}
			header[assistantwire.ExtensionHeader] = []string{strings.TrimPrefix(rec.Scope, "extension:")}
		}
		var out assistantwire.HTTPResponse
		err = h.callAssistant(ctx, assistantwire.MethodHTTP, assistantwire.HTTPRequest{Method: http.MethodPost, Path: assistantwire.PersonalTodoFromSourcePath, Header: header, Body: body}, &out)
		if err == nil && out.Status == http.StatusNotFound {
			// The optional module is switched off or absent from a core-only build. Its business errors are
			// 400, 410 and 503, so 404 means the route itself is missing: make one Core attempt with the same
			// authenticated scope and payload (#34745).
			out = assistantwire.HTTPResponse{}
			err = h.callAssistant(ctx, assistantwire.MethodHTTP, assistantwire.HTTPRequest{Method: http.MethodPost, Path: coreTodoFromSourcePath, Header: header, Body: body}, &out)
		}
		var result assistantwire.SourceTodoReply
		if err != nil || out.Status < 200 || out.Status >= 300 || json.Unmarshal(out.Body, &result) != nil || result.TodoID == "" {
			return toast("error", i18n.T(lang, "todo-confirmation.retry"))
		}
		_, err = st.UpdateSetting(ctx, todoConfirmationPrefix+id, func(raw json.RawMessage) (json.RawMessage, error) {
			if err := json.Unmarshal(raw, &rec); err != nil {
				return nil, err
			}
			if rec.State != "accepting" && rec.State != "accepted" {
				return nil, errors.New("confirmation is no longer accepted")
			}
			rec.State, rec.TodoID = "accepted", string(result.TodoID)
			return json.Marshal(rec)
		})
		if err != nil {
			return toast("error", i18n.T(lang, "todo-confirmation.retry"))
		}
	}
	return toast("info", i18n.T(lang, "todo-confirmation."+rec.State))
}
