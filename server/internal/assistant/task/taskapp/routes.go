package taskapp

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/nwverse/persona/server/internal/apierr"
	wire "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
)

type commands struct {
	host Host
}

// RegisterInbox installs the owner-only commands through the caller's Task Kernel route registrar.
func RegisterInbox(handle func(string, http.HandlerFunc), full func(*http.Request) bool, host Host) {
	c := commands{host: host}
	register := func(route string, run func(http.ResponseWriter, *http.Request, inboxStore) error) {
		handle(route, func(w http.ResponseWriter, r *http.Request) {
			if !full(r) {
				apierr.Write(w, http.StatusForbidden, i18n.Err("http-status.forbidden"))
				return
			}
			store, ok := host.Store().(inboxStore)
			if !ok {
				writeError(w, ErrInboxUnavailable)
				return
			}
			if err := run(w, r, store); err != nil {
				writeError(w, err)
			}
		})
	}
	register(wire.RouteTaskLinkInbox, c.linkRequest)
	register(wire.RouteTaskUnlinkInbox, c.unlinkRequest)
	register(wire.RouteTaskConfirmInbox, c.confirmRequest)
	register(wire.RouteTaskRebindInbox, c.rebindRequest)
	register(wire.RouteTaskUndoInbox, c.undoRequest)
	register(wire.RouteTaskFromInbox, c.createRequest)
	register(wire.RouteTaskBindInbox, c.bindRequest)
}

type invalidBody struct{ error }

func decodeBody[T any](w http.ResponseWriter, r *http.Request) (T, error) {
	var in T
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		return in, invalidBody{err}
	}
	if err := dec.Decode(new(json.RawMessage)); err != io.EOF {
		return in, invalidBody{errors.New("expected one JSON object")}
	}
	return in, nil
}

func (c commands) linkRequest(w http.ResponseWriter, r *http.Request, store inboxStore) error {
	in, err := decodeBody[wire.TaskInboxLinkInput](w, r)
	if err != nil {
		return err
	}
	result, err := c.link(r.Context(), store, wire.TaskID(r.PathValue("id")), in)
	if err == nil {
		apierr.WriteJSON(w, result)
	}
	return err
}

func (c commands) unlinkRequest(w http.ResponseWriter, r *http.Request, store inboxStore) error {
	task, item := wire.TaskID(r.PathValue("id")), wire.ExternalInboxItemID(r.PathValue("inbox_id"))
	_, err := c.reject(r.Context(), store, task, item, db.TaskLinkSourceManual)
	if err == nil {
		w.WriteHeader(http.StatusNoContent)
	}
	return err
}

func (c commands) confirmRequest(w http.ResponseWriter, r *http.Request, store inboxStore) error {
	task, item := wire.TaskID(r.PathValue("id")), wire.ExternalInboxItemID(r.PathValue("inbox_id"))
	result, err := c.confirm(r.Context(), store, task, item, true, db.TaskLinkSourceManual)
	if err == nil {
		apierr.WriteJSON(w, result)
	}
	return err
}

func (c commands) rebindRequest(w http.ResponseWriter, r *http.Request, store inboxStore) error {
	in, err := decodeBody[wire.TaskInboxRebindInput](w, r)
	if err != nil {
		return err
	}
	task, item := wire.TaskID(r.PathValue("id")), wire.ExternalInboxItemID(r.PathValue("inbox_id"))
	result, _, err := c.rebind(r.Context(), store, task, item, in, true, db.TaskLinkSourceManual)
	if err == nil {
		apierr.WriteJSON(w, result)
	}
	return err
}

func (c commands) undoRequest(w http.ResponseWriter, r *http.Request, store inboxStore) error {
	in, err := decodeBody[wire.TaskInboxUndo](w, r)
	if err != nil {
		return err
	}
	if len(in.Items) == 0 || len(in.Items) > maxInboxSelection {
		return errInvalidSelection
	}
	var archiveItems []wire.TaskInboxArchive
	var restoreIDs []wire.ExternalInboxItemID
	seenRestore := make(map[wire.ExternalInboxItemID]bool)
	for _, item := range in.Items {
		if !validInboxItemID(item.ID) {
			return errInvalidSelection
		}
		if item.ArchiveID != "" {
			if item.Version == "" {
				return errInvalidSelection
			}
			archiveItems = append(archiveItems, item)
			continue
		}
		if !seenRestore[item.ID] {
			seenRestore[item.ID] = true
			restoreIDs = append(restoreIDs, item.ID)
		}
	}
	ctx := r.Context()
	task := wire.TaskID(r.PathValue("id"))
	var restored map[wire.ExternalInboxItemID]bool
	if len(restoreIDs) > 0 {
		ordered := slices.Clone(restoreIDs)
		slices.SortFunc(ordered, cmp.Compare)
		now := time.Now().UTC()
		restored = make(map[wire.ExternalInboxItemID]bool, len(restoreIDs))
		err := store.TransactionContext(ctx, func(ctx context.Context, tx pgx.Tx) error {
			if err := requireTask(ctx, tx, task); err != nil {
				return err
			}
			st := db.TaskLinksTx(tx)
			for _, id := range ordered {
				_, err := st.RestoreRejectedInboxTaskLink(ctx, string(task), InboxLinkID(task, id), string(id), now)
				if errors.Is(err, pgx.ErrNoRows) {
					continue
				}
				if err != nil {
					return err
				}
				restored[id] = true
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	var reply wire.TaskInboxFiling
	if len(archiveItems) > 0 {
		// The archive token identifies its task even if the task was later removed.
		reply = c.host.FileTaskInbox(ctx, task, archiveItems, true)
	}
	if len(restoreIDs) > 0 {
		for _, id := range restoreIDs {
			if restored[id] {
				reply.Changed = append(reply.Changed, id)
				c.host.SyncInboxTaskLink(ctx, id, "", task)
			} else {
				reply.Skipped = append(reply.Skipped, id)
			}
		}
		if len(restored) > 0 {
			c.host.TaskInboxChanged(ctx, false)
		}
	}
	apierr.WriteJSON(w, reply)
	return nil
}

func (c commands) createRequest(w http.ResponseWriter, r *http.Request, store inboxStore) error {
	in, err := decodeBody[wire.TaskFromInboxInput](w, r)
	if err != nil {
		return err
	}
	result, err := c.create(r.Context(), store, in)
	if err == nil {
		writeCreated(w, result)
	}
	return err
}

func (c commands) bindRequest(w http.ResponseWriter, r *http.Request, store inboxStore) error {
	in, err := decodeBody[wire.TaskInboxBindingInput](w, r)
	if err != nil {
		return err
	}
	task := wire.TaskID(r.PathValue("id"))
	binding, err := bindingInput(task, in)
	if err != nil {
		return err
	}
	ctx := r.Context()
	var result wire.TaskInboxBindingReply
	err = store.TransactionContext(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if err := requireTask(ctx, tx, task); err != nil {
			return err
		}
		var err error
		result, err = writeBinding(ctx, tx, binding, time.Now().UTC())
		return err
	})
	if err == nil {
		c.host.TaskInboxChanged(ctx, false)
		writeCreated(w, result)
	}
	return err
}

func writeCreated(w http.ResponseWriter, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(value)
}

func writeError(w http.ResponseWriter, err error) {
	var body invalidBody
	var tooBig *http.MaxBytesError
	var pgErr *pgconn.PgError
	switch {
	case errors.As(err, &tooBig), errors.As(err, &body) && errors.As(body.error, &tooBig):
		apierr.Write(w, http.StatusRequestEntityTooLarge, err)
	case errors.As(err, &body), errors.Is(err, errInvalidSelection), errors.Is(err, errInvalidEntity),
		errors.Is(err, errInvalidTitle), errors.Is(err, ErrInvalidPlacement), errors.Is(err, db.ErrRebindSameTask):
		apierr.Write(w, http.StatusBadRequest, err)
	case errors.Is(err, errInboxItemMissing):
		apierr.WriteCode(w, http.StatusNotFound, "inbox_item_not_found", i18n.Err("inbox-errors.no_item"))
	case errors.Is(err, errInboxItemChanged), errors.Is(err, db.ErrTaskLinkTombstoned):
		apierr.WriteCode(w, http.StatusConflict, "inbox_item_changed", i18n.Err("http-status.conflict"))
	case errors.Is(err, db.ErrTodoNotFound), errors.As(err, &pgErr) && pgErr.Code == "23503":
		apierr.WriteCode(w, http.StatusNotFound, wire.CodeTaskNotFound, i18n.Err("assistant-task_reads.not_found"))
	case errors.Is(err, ErrInboxUnavailable):
		apierr.Write(w, http.StatusServiceUnavailable, i18n.Err("http-status.unavailable"))
	default:
		apierr.Write(w, http.StatusInternalServerError, err)
	}
}

// RouteConversation handles an authorized task message. Only verification
// feedback has a bounded response wait. Decisions keep their pending receipt
// and may carry validated reply images.
func RouteConversation(w http.ResponseWriter, r *http.Request, start func(func()),
	verify func(context.Context, string, string, string, string) (wire.FeedItem, error),
	decide func(context.Context, string, string, string, string) (wire.FeedItem, wire.TodoAskAnswered, error),
	send func(context.Context, string, string, string) (wire.FeedItem, error),
	writeTypedNothing func(http.ResponseWriter, int, string, error), writeFailure func(error, bool),
) {
	var in struct {
		TodoID       string                    `json:"todo_id"`
		Text         string                    `json:"text"`
		AskedAt      string                    `json:"asked_at"`
		Verification bool                      `json:"verification"`
		Images       []wire.TodoAskAnswerImage `json:"images"`
	}
	ctx, ok := DecodeConversationRoute(r.Context(), w, r, &in, &in.TodoID, &in.Text, &in.AskedAt, &in.Verification, &in.Images)
	if !ok {
		return
	}
	var it wire.FeedItem
	var answered wire.TodoAskAnswered // a decision's answer recorded, not yet with its Agent: pending (#25289)
	var err error
	if in.Verification {
		conversation := r.PathValue("id")
		it, err = awaitVerificationFeedback(ctx, start, func(waitCtx context.Context) (wire.FeedItem, error) {
			return verify(waitCtx, conversation, in.TodoID, in.AskedAt, in.Text)
		})
	} else if in.AskedAt != "" {
		it, answered, err = decide(ctx, r.PathValue("id"), in.TodoID, in.AskedAt, in.Text)
	} else {
		it, err = send(ctx, r.PathValue("id"), in.TodoID, in.Text)
	}
	if err != nil { // 409 with delivered: send_in_doubt for words that may be with the Agent (todo_write_outcome.go)
		writeFailure(err, in.AskedAt != "")
		return
	} else if answered.Delivered == "pending" {
		apierr.WriteJSON(w, map[string]any{"item": it, "delivered": "pending", "delivery_ref": answered.DeliveryRef})
		return
	} else if answered.Delivered == "none" {
		apierr.WriteJSON(w, map[string]any{"item": it, "delivered": "none"})
		return
	}
	apierr.WriteJSON(w, map[string]any{"item": it})
}

// awaitVerificationFeedback bounds the HTTP wait, including Agent startup.
// A node may already have the words. Let its existing delivery deadline and
// round guard govern completion, and report uncertainty to the caller.
func awaitVerificationFeedback(ctx context.Context, start func(func()), route func(context.Context) (wire.FeedItem, error)) (wire.FeedItem, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	type result struct {
		item wire.FeedItem
		err  error
	}
	done := make(chan result, 1)
	start(func() {
		item, err := route(ctx)
		done <- result{item, err}
	})
	select {
	case r := <-done:
		return r.item, r.err
	case <-ctx.Done():
		return wire.FeedItem{}, ctx.Err()
	}
}
