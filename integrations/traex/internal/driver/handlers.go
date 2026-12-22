package driver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/nwverse/persona/integrations/codex-sdk-go/appserver"
	runtimesdk "github.com/nwverse/persona/integrations/runtime-sdk-go"

	"github.com/nwverse/persona/integrations/traex/internal/apprun"
	"github.com/nwverse/persona/integrations/traex/internal/traexhome"
	"github.com/nwverse/persona/integrations/traex/internal/traexstore"
)

// requestParams is the subset of session.start the plugin consumes.
type startParams struct {
	SessionID      string                 `json:"session_id"`
	CWD            string                 `json:"cwd"`
	Prompt         string                 `json:"prompt"`
	Text           string                 `json:"text"`
	Model          string                 `json:"model"`
	Effort         string                 `json:"effort"`
	PermissionMode string                 `json:"permission_mode"`
	Resume         string                 `json:"resume"`
	Images         []runtimesdk.SendImage `json:"images"`
}

type interruptParams struct {
	SessionID   string `json:"session_id"`
	Interactive bool   `json:"interactive"`
}

type closeParams struct {
	SessionID string `json:"session_id"`
}

// itemsParams is the full session.items / session.read paging contract.
// AfterSeq is a pointer so an explicit after_seq:0 (oldest page) is distinct
// from an omitted cursor (newest backward window).
type itemsParams struct {
	SessionID  string `json:"session_id"`
	AfterSeq   *int64 `json:"after_seq"`
	BeforeSeq  int64  `json:"before_seq"`
	FromSeq    int64  `json:"from_seq"`
	ThroughSeq int64  `json:"through_seq"`
	Turns      int    `json:"turns"`
	Limit      int    `json:"limit"`
}

type historyParams struct {
	Since  string `json:"since"`
	Until  string `json:"until"`
	Limit  int    `json:"limit"`
	Cursor string `json:"cursor"`
}

type modesParams struct {
	SessionID      string `json:"session_id"`
	PermissionMode string `json:"permission_mode"`
	Effort         string `json:"effort"`
	Model          string `json:"model"`
}

type watchParams struct {
	SessionID  string `json:"session_id"`
	SinceSeq   int64  `json:"since_seq"`
	History    string `json:"history"`
	Transcript bool   `json:"transcript"`
}

// handlers registers the additional node→runtime methods the SDK Client does
// not model natively (start/interrupt/close/items/history/modes/watch).
func (d *Driver) handlers() map[string]runtimesdk.RequestHandler {
	return map[string]runtimesdk.RequestHandler{
		runtimesdk.MethodRuntimeCheckIdle: d.handleIdle,
		runtimesdk.MethodSessionStart:     d.handleStart,
		runtimesdk.MethodSessionInterrupt: d.handleInterrupt,
		runtimesdk.MethodSessionClose:     d.handleClose,
		runtimesdk.MethodSessionItems:     d.handleItems,
		runtimesdk.MethodSessionsHistory:  d.handleHistory,
		runtimesdk.MethodSessionModes:     d.handleModes,
		runtimesdk.MethodSessionWatch:     d.handleWatch,
		runtimesdk.MethodSessionUnwatch:   d.handleUnwatch,
		"session.history":                 d.handleHistory,
		"session.list":                    d.handleSessionList,
		"session.read":                    d.handleSessionRead,
	}
}

// startResult is the session.start reply envelope the node decodes:
// {"session": {SessionRow}}.
type startResult struct {
	Session runtimesdk.SessionRow `json:"session"`
}

func (d *Driver) handleStart(ctx context.Context, _ string, raw json.RawMessage) (any, error) {
	var p startParams
	if err := decodeParams(raw, &p); err != nil {
		return nil, runtimesdk.NewRPCError(runtimesdk.ErrCodeInvalidParams, err.Error(), nil)
	}
	if p.CWD == "" {
		p.CWD = d.home
	}
	mode := p.PermissionMode
	spec := policyForMode(mode)

	app, gen, err := d.ensureAppGen(ctx)
	if err != nil {
		return nil, runtimesdk.NewRPCError(runtimesdk.ErrCodeInternal, err.Error(), nil)
	}

	var threadID string
	if p.Resume != "" {
		resumeID := d.identity.ResolveThread(p.Resume)
		res, err := app.Client().ResumeThread(ctx, appserver.ThreadResumeParams{ThreadID: resumeID})
		if err != nil {
			return nil, runtimesdk.NewRPCError(runtimesdk.ErrCodeInternal, "resume thread: "+err.Error(), nil)
		}
		threadID = res.Thread.ID
	} else {
		res, err := app.Client().StartThread(ctx, appserver.ThreadStartParams{
			Cwd:            p.CWD,
			Model:          p.Model,
			Effort:         p.Effort,
			ApprovalPolicy: spec.approval,
			SandboxPolicy:  spec.sandbox,
		})
		if err != nil {
			return nil, runtimesdk.NewRPCError(runtimesdk.ErrCodeInternal, "thread/start: "+err.Error(), nil)
		}
		threadID = res.Thread.ID
	}
	d.turns.markThreadLoaded(gen, threadID)

	sid := p.SessionID
	if sid == "" {
		sid = threadID
	}
	source := ownedStarted
	if p.Resume != "" {
		source = ownedAdopted
	}
	d.identity.Bind(sid, threadID, true, source)

	st := d.stateFor(sid)
	d.mu.Lock()
	st.AppThread = threadID
	st.CWD = p.CWD
	st.Model = p.Model
	st.Effort = p.Effort
	st.Mode = modeString(mode)
	st.owned = true
	if st.book == nil {
		st.book = newSeqBook()
	}
	if p.Resume == "" {
		// A freshly started thread has no pre-existing rollout history to skip:
		// seed the cursor at offset 0 so the first syncDisk pushes first-turn
		// rollout items live instead of advancing past them silently.
		st.cursor = 0
		st.cursorSeeded = true
	}
	d.mu.Unlock()

	// A resumed thread already has a rollout projection; seed the book before
	// the first turn so live seqs continue the canonical disk sequence without
	// re-pushing historical items.
	if p.Resume != "" {
		_ = d.seedStateFromDisk(st, threadID)
	}

	row := runtimesdk.SessionRow{
		SessionID:        sid,
		CWD:              p.CWD,
		Status:           "working",
		Agent:            "traex",
		AgentLabel:       "TRAE CLI",
		Model:            p.Model,
		Effort:           runtimesdk.DriverEffortLevel(p.Effort),
		PermissionMode:   runtimesdk.DriverPermissionMode(modeString(mode)),
		StartedAt:        time.Now().UTC().Format(time.RFC3339Nano),
		Launcher:         "traex",
		Starting:         false,
		StartedByPersona: true,
	}

	// A first message rides with start (the node's prompt field). Send it as
	// the first turn; the app-server event handler streams deltas. Images may
	// accompany the prompt (pure-image starts are allowed too).
	first := p.Prompt
	if first == "" {
		first = p.Text
	}
	if first != "" || len(p.Images) > 0 {
		if err := d.startTurnWithApp(ctx, app, gen, sid, threadID, turnOptions{
			Text:   first,
			Images: p.Images,
			Model:  p.Model,
			Effort: p.Effort,
			Mode:   mode,
		}); err != nil {
			return nil, runtimesdk.NewRPCError(runtimesdk.ErrCodeInternal, err.Error(), nil)
		}
	}

	// The list snapshot now includes the new session.
	_ = d.PushSnapshot(context.Background())
	return startResult{Session: row}, nil
}

// resolveState finds the live state for a node-facing session id, accepting
// either the node alias or the canonical app-server thread id.
func (d *Driver) resolveState(sid string) *sessionState {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.resolveStateLocked(sid)
}

// resolveStateLocked finds a live sessionState by node alias or canonical
// app-server thread id. Callers must hold d.mu.
func (d *Driver) resolveStateLocked(sid string) *sessionState {
	if st := d.sessions[sid]; st != nil {
		return st
	}
	for _, st := range d.sessions {
		if st.AppThread == sid {
			return st
		}
	}
	return nil
}

// handleSend implements session.send / session.send_unseen. The SDK deduplicates
// by client_msg_id before invoking this.
func (d *Driver) handleSend(ctx context.Context, req runtimesdk.SendRequest) (runtimesdk.SendResult, error) {
	sid := req.SessionID
	threadID := d.identity.ResolveThread(sid)

	app, gen, err := d.ensureAppGen(ctx)
	if err != nil {
		return runtimesdk.SendResult{}, err
	}

	st := d.resolveState(sid)
	var owned bool
	if st != nil {
		d.mu.Lock()
		owned = st.owned
		if st.AppThread != "" {
			threadID = st.AppThread
		}
		d.mu.Unlock()
	}
	if st == nil || !owned || !d.turns.isThreadLoaded(gen, threadID) {
		// A send may target a discovered on-disk session (including one whose
		// unowned sessionState was created by tailDisk or handleModes), a
		// persisted session after a driver restart, or an owned session after
		// the app-server subprocess crashed and restarted: attach it to the
		// active app-server generation via resume before starting the turn.
		res, err := app.Client().ResumeThread(ctx, appserver.ThreadResumeParams{ThreadID: threadID})
		if err != nil {
			return runtimesdk.SendResult{}, runtimesdk.NewRPCError(runtimesdk.ErrCodeNotConnected,
				"session not resumable: "+err.Error(), nil)
		}
		threadID = res.Thread.ID
		d.turns.markThreadLoaded(gen, threadID)
		nodeSID := sid
		if st != nil && st.ID != "" {
			nodeSID = st.ID
		}
		d.identity.Bind(nodeSID, threadID, true, ownedAdopted)
		if st == nil {
			st = d.stateFor(sid)
		}
		d.mu.Lock()
		st.AppThread = threadID
		st.owned = true
		d.mu.Unlock()
		_ = d.seedStateFromDisk(st, threadID)
	}

	if err := d.startTurnWithApp(ctx, app, gen, sid, threadID, turnOptions{
		Text:   req.Text,
		Images: req.Images,
		Model:  req.Model,
		Effort: string(req.Effort),
		Mode:   string(req.Mode),
	}); err != nil {
		return runtimesdk.SendResult{}, err
	}
	return runtimesdk.SendResult{OK: true}, nil
}

// turnOptions carries the per-turn content and policy.
type turnOptions struct {
	Text   string
	Images []runtimesdk.SendImage
	Model  string
	Effort string
	Mode   string
}

func (d *Driver) startTurn(ctx context.Context, sid, threadID string, opts turnOptions) error {
	app, gen, err := d.ensureAppGen(ctx)
	if err != nil {
		return err
	}
	return d.startTurnWithApp(ctx, app, gen, sid, threadID, opts)
}

func (d *Driver) startTurnWithApp(ctx context.Context, app *apprun.Server, gen uint64, sid, threadID string, opts turnOptions) error {

	images, err := d.materializeImages(opts.Images)
	if err != nil {
		return err
	}
	input := buildTurnInput(opts.Text, images)

	mode := opts.Mode
	model := opts.Model
	effort := opts.Effort
	if mode == "" || model == "" || effort == "" {
		if st := d.resolveState(sid); st != nil {
			d.mu.Lock()
			if mode == "" {
				mode = st.Mode
			}
			if model == "" {
				model = st.Model
			}
			if effort == "" {
				effort = st.Effort
			}
			d.mu.Unlock()
		}
	}
	spec := policyForMode(mode)

	res, err := app.Client().StartTurn(ctx, appserver.TurnStartParams{
		ThreadID:       threadID,
		Input:          input,
		Model:          model,
		Effort:         effort,
		ApprovalPolicy: spec.approval,
		SandboxPolicy:  spec.sandbox,
	})
	if err != nil {
		return fmt.Errorf("turn/start: %w", err)
	}
	turnID := res.Turn.ID
	d.turns.registerGen(gen, turnID)
	d.mu.Lock()
	if st := d.resolveStateLocked(sid); st != nil {
		st.turnID = turnID
		if opts.Model != "" {
			st.Model = opts.Model
		}
		if opts.Effort != "" {
			st.Effort = opts.Effort
		}
		if opts.Mode != "" {
			st.Mode = modeString(opts.Mode)
		}
	}
	d.mu.Unlock()
	return nil
}

func (d *Driver) handleInterrupt(ctx context.Context, _ string, raw json.RawMessage) (any, error) {
	var p interruptParams
	if err := decodeParams(raw, &p); err != nil {
		return nil, runtimesdk.NewRPCError(runtimesdk.ErrCodeInvalidParams, err.Error(), nil)
	}
	st := d.resolveState(p.SessionID)
	if st == nil {
		// No tracked turn: nothing running, settled immediately.
		return map[string]any{"ok": true, "settled": true}, nil
	}
	d.mu.Lock()
	threadID, turnID := st.AppThread, st.turnID
	d.mu.Unlock()
	if threadID == "" {
		threadID = d.identity.ResolveThread(p.SessionID)
	}

	app, err := d.ensureApp(ctx)
	if err != nil {
		return nil, err
	}
	if err := app.Client().InterruptTurn(ctx, threadID, turnID); err != nil {
		return nil, runtimesdk.NewRPCError(runtimesdk.ErrCodeInternal, err.Error(), nil)
	}

	// Do not claim settled until the corresponding turn/completed arrives.
	// Bound the wait so a wedged app-server reports settled:false instead of
	// hanging the node's interrupt call.
	timeout := d.cfg.InterruptSettleTimeout
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	waitCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	settled := d.turns.wait(waitCtx, turnID)
	return map[string]any{"ok": true, "settled": settled}, nil
}

func (d *Driver) handleClose(ctx context.Context, _ string, raw json.RawMessage) (any, error) {
	var p closeParams
	if err := decodeParams(raw, &p); err != nil {
		return nil, runtimesdk.NewRPCError(runtimesdk.ErrCodeInvalidParams, err.Error(), nil)
	}
	d.mu.Lock()
	st := d.resolveStateLocked(p.SessionID)
	var stID, threadID, turnID string
	if st != nil {
		stID = st.ID
		threadID = st.AppThread
		turnID = st.turnID
		if stID != "" {
			delete(d.sessions, stID)
		}
	}
	delete(d.sessions, p.SessionID)
	d.mu.Unlock()
	if threadID == "" {
		threadID = d.identity.ResolveThread(p.SessionID)
	}
	if turnID != "" {
		d.turns.complete(turnID)
	}
	d.watchMu.Lock()
	delete(d.watches, p.SessionID)
	if stID != "" {
		delete(d.watches, stID)
	}
	d.watchMu.Unlock()
	if threadID != "" {
		d.clearThreadPendingFileChanges(threadID)
		d.turns.forgetThread(threadID)
		if app := d.currentApp(); app != nil {
			_ = app.Client().Notify(appserver.MethodThreadClose, map[string]any{"threadId": threadID})
		}
	}
	return map[string]any{"ok": true, "closed": true}, nil
}

// handleItems answers session.items with the full bidirectional paging
// contract over the rollout projection (or the live log for rollout-less
// sessions).
func (d *Driver) handleItems(ctx context.Context, _ string, raw json.RawMessage) (any, error) {
	var p itemsParams
	if err := decodeParams(raw, &p); err != nil {
		return nil, runtimesdk.NewRPCError(runtimesdk.ErrCodeInvalidParams, err.Error(), nil)
	}
	pageParams := traexstore.PageParams{
		AfterSeq:   p.AfterSeq,
		BeforeSeq:  p.BeforeSeq,
		FromSeq:    p.FromSeq,
		ThroughSeq: p.ThroughSeq,
		Turns:      p.Turns,
		Limit:      p.Limit,
	}
	page, history, committedToSeq, err := d.readSessionPage(p.SessionID, pageParams)
	if err != nil {
		if errors.Is(err, traexstore.ErrSessionNotFound) {
			return nil, runtimesdk.NewRPCError("not_found", "session not found", nil)
		}
		return nil, runtimesdk.NewRPCError(runtimesdk.ErrCodeInternal, err.Error(), nil)
	}
	return itemsResponse(page, history, committedToSeq, p), nil
}

// handleSessionList is the explicit session.list extension method: it returns
// the same unified snapshot projection the periodic runtime.sessions push uses.
func (d *Driver) handleSessionList(_ context.Context, _ string, _ json.RawMessage) (any, error) {
	rows, err := d.snapshotRows()
	if err != nil {
		return nil, runtimesdk.NewRPCError(runtimesdk.ErrCodeInternal, err.Error(), nil)
	}
	return map[string]any{"sessions": rows}, nil
}

// handleSessionRead is the explicit session.read extension method: it returns
// the full item page for one session and shares the items handler.
func (d *Driver) handleSessionRead(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	return d.handleItems(ctx, method, raw)
}

// handleModes switches model/effort/permission mode for a session. Model and
// effort are forwarded to thread/settings/update immediately; the permission
// policy (approval + sandbox) is applied to the next turn/start so plan mode
// is read-only before the first prompt.
func (d *Driver) handleModes(ctx context.Context, _ string, raw json.RawMessage) (any, error) {
	var p modesParams
	if err := decodeParams(raw, &p); err != nil {
		return nil, runtimesdk.NewRPCError(runtimesdk.ErrCodeInvalidParams, err.Error(), nil)
	}
	if p.SessionID == "" {
		return nil, runtimesdk.NewRPCError(runtimesdk.ErrCodeInvalidParams, "session_id required", nil)
	}
	st := d.resolveState(p.SessionID)
	var threadID, model, effort string
	if st != nil {
		d.mu.Lock()
		threadID = st.AppThread
		model = st.Model
		effort = st.Effort
		d.mu.Unlock()
	}
	if threadID == "" {
		threadID = d.identity.ResolveThread(p.SessionID)
	}
	if p.Model != "" {
		model = p.Model
	}
	if p.Effort != "" {
		effort = p.Effort
	}

	if threadID != "" && (p.Model != "" || p.Effort != "") {
		app, gen, err := d.ensureAppGen(ctx)
		if err != nil {
			return nil, runtimesdk.NewRPCError(runtimesdk.ErrCodeInternal, err.Error(), nil)
		}
		if !d.turns.isThreadLoaded(gen, threadID) {
			res, err := app.Client().ResumeThread(ctx, appserver.ThreadResumeParams{ThreadID: threadID})
			if err != nil {
				return nil, runtimesdk.NewRPCError(runtimesdk.ErrCodeInternal, "resume thread: "+err.Error(), nil)
			}
			threadID = res.Thread.ID
			d.turns.markThreadLoaded(gen, threadID)
		}
		if err := app.Client().UpdateThreadSettings(ctx, threadID, model, effort); err != nil {
			return nil, runtimesdk.NewRPCError(runtimesdk.ErrCodeInternal, "thread/settings/update: "+err.Error(), nil)
		}
	}

	if st == nil {
		st = d.stateFor(p.SessionID)
	}
	d.mu.Lock()
	if threadID != "" {
		st.AppThread = threadID
	}
	if p.PermissionMode != "" {
		st.Mode = modeString(p.PermissionMode)
	}
	if p.Effort != "" {
		st.Effort = p.Effort
	}
	if p.Model != "" {
		st.Model = p.Model
	}
	mode := st.Mode
	d.mu.Unlock()

	_ = d.PushSnapshot(context.Background())
	return map[string]any{"ok": true, "permission_mode": mode}, nil
}

// handleWatch registers an idempotent watch and performs the since_seq
// backfill catch-up as session.items notifications. Re-watching replaces the
// cursor but is never an error.
func (d *Driver) handleWatch(ctx context.Context, _ string, raw json.RawMessage) (any, error) {
	var p watchParams
	if err := decodeParams(raw, &p); err != nil {
		return nil, runtimesdk.NewRPCError(runtimesdk.ErrCodeInvalidParams, err.Error(), nil)
	}
	if p.SessionID == "" {
		return nil, runtimesdk.NewRPCError(runtimesdk.ErrCodeInvalidParams, "session_id required", nil)
	}
	d.watchMu.Lock()
	prev := d.watches[p.SessionID]
	knownHistory := p.History
	if knownHistory == "" {
		knownHistory = prev.History
	}
	d.watches[p.SessionID] = watchState{SinceSeq: p.SinceSeq, History: knownHistory, Transcript: p.Transcript}
	d.watchMu.Unlock()

	if p.SinceSeq > 0 && !p.Transcript {
		d.backfillWatch(ctx, p.SessionID, p.SinceSeq, knownHistory)
	}
	return map[string]any{"ok": true}, nil
}

// watchItemsEvent mirrors runtimesdk.SessionItemsEvent and carries the optional
// committed_to_seq frontier when watch backfill includes an un-flushed live tail.
type watchItemsEvent struct {
	SessionID      string                   `json:"session_id"`
	Items          []runtimesdk.SessionItem `json:"items"`
	History        string                   `json:"history,omitempty"`
	FromSeq        *int                     `json:"from_seq,omitempty"`
	ToSeq          int64                    `json:"to_seq"`
	CommittedToSeq *int64                   `json:"committed_to_seq,omitempty"`
	BatchMore      bool                     `json:"batch_more,omitempty"`
	MoreAfter      bool                     `json:"more_after,omitempty"`
}

// backfillWatch pages items after since_seq and pushes each window as a
// session.items notification, bounded to the same eight-page catch-up loop
// the canonical JS SDK uses. When the rollout's current history token differs
// from knownHistory, backfill restarts from from_seq:0 so rewritten
// generations (including same-length rewrites) replace stale rows cleanly; an
// unchanged idle watch sends no empty batch.
func (d *Driver) backfillWatch(ctx context.Context, sid string, since int64, knownHistory string) {
	after := since
	for i := 0; i < 8; i++ {
		if ctx.Err() != nil {
			return
		}
		page, history, committedToSeq, err := d.readSessionPage(sid, traexstore.PageParams{AfterSeq: &after, Limit: traexstore.MaxForwardLimit})
		if err != nil {
			return
		}
		historyChanged := history != "" && knownHistory != "" && history != knownHistory
		if i == 0 && historyChanged && after > 0 {
			after = 0
			page, history, committedToSeq, err = d.readSessionPage(sid, traexstore.PageParams{AfterSeq: &after, Limit: traexstore.MaxForwardLimit})
			if err != nil {
				return
			}
		}
		if history != "" {
			knownHistory = history
			d.watchMu.Lock()
			if w, ok := d.watches[sid]; ok {
				w.History = history
				d.watches[sid] = w
			}
			d.watchMu.Unlock()
		}
		items := page.Items
		if items == nil {
			items = []runtimesdk.SessionItem{}
		}
		if len(items) > 0 || page.ToSeq != after || historyChanged || after == 0 {
			from := int(after)
			ev := watchItemsEvent{
				SessionID:      sid,
				Items:          items,
				History:        history,
				FromSeq:        &from,
				ToSeq:          page.ToSeq,
				CommittedToSeq: committedToSeq,
				BatchMore:      page.MoreAfter,
				MoreAfter:      i == 7 && page.MoreAfter,
			}
			_ = d.rt.Notify(runtimesdk.EventSessionItems, ev)
		}
		if !page.MoreAfter {
			return
		}
		after = page.ToSeq
	}
}

// handleUnwatch removes a watch registration. It is idempotent: unwatching a
// session that was never watched still succeeds.
func (d *Driver) handleUnwatch(_ context.Context, _ string, raw json.RawMessage) (any, error) {
	var p closeParams
	if err := decodeParams(raw, &p); err != nil {
		return nil, runtimesdk.NewRPCError(runtimesdk.ErrCodeInvalidParams, err.Error(), nil)
	}
	d.watchMu.Lock()
	delete(d.watches, p.SessionID)
	d.watchMu.Unlock()
	return map[string]any{"ok": true}, nil
}

// handleHistory answers sessions.history within a time window. Rows are newest
// active time first, ties by session id ascending, with an opaque keyset
// next_cursor and a truthful complete flag.
func (d *Driver) handleHistory(_ context.Context, _ string, raw json.RawMessage) (any, error) {
	var p historyParams
	if err := decodeParams(raw, &p); err != nil {
		return nil, runtimesdk.NewRPCError(runtimesdk.ErrCodeInvalidParams, err.Error(), nil)
	}
	since := time.Time{}
	if p.Since != "" {
		parsed, err := time.Parse(time.RFC3339Nano, p.Since)
		if err != nil {
			return nil, runtimesdk.NewRPCError(runtimesdk.ErrCodeInvalidParams, "since must be RFC3339", nil)
		}
		since = parsed
	}
	until := time.Now().UTC()
	if p.Until != "" {
		parsed, err := time.Parse(time.RFC3339Nano, p.Until)
		if err != nil {
			return nil, runtimesdk.NewRPCError(runtimesdk.ErrCodeInvalidParams, "until must be RFC3339", nil)
		}
		until = parsed
	}
	limit := p.Limit
	if limit <= 0 {
		limit = 200
	}
	if limit > 500 {
		limit = 500
	}

	rows, err := d.snapshotRows()
	if err != nil {
		// Enumeration failure: report an incomplete window rather than a
		// false complete page.
		return map[string]any{"rows": []any{}, "next_cursor": "", "complete": false}, nil
	}

	type entry struct {
		row runtimesdk.SessionRow
		at  time.Time
	}
	entries := make([]entry, 0, len(rows))
	for _, row := range rows {
		at := rowTime(row)
		if at.Before(since) || !at.Before(until) {
			continue
		}
		entries = append(entries, entry{row: row, at: at})
	}
	sort.SliceStable(entries, func(i, j int) bool {
		if entries[i].at.Equal(entries[j].at) {
			return entries[i].row.SessionID < entries[j].row.SessionID
		}
		return entries[i].at.After(entries[j].at)
	})

	// Keyset continuation: skip rows at or before the cursor position in
	// descending order (time < cursor time, or same time with id > cursor id).
	if curT, curID, ok := decodeHistoryCursor(p.Cursor); ok {
		filtered := entries[:0]
		for _, e := range entries {
			if e.at.Before(curT) || (e.at.Equal(curT) && e.row.SessionID > curID) {
				filtered = append(filtered, e)
			}
		}
		entries = filtered
	}

	hasMore := len(entries) > limit
	page := entries
	if hasMore {
		page = entries[:limit]
	}
	out := make([]runtimesdk.SessionRow, 0, len(page))
	for _, e := range page {
		out = append(out, e.row)
	}
	nextCursor := ""
	if hasMore && len(page) > 0 {
		last := page[len(page)-1]
		nextCursor = encodeHistoryCursor(last.at, last.row.SessionID)
	}
	return map[string]any{
		"rows":        out,
		"next_cursor": nextCursor,
		"complete":    true,
	}, nil
}

// handleHealth answers driver.health with the probed CLI state.
func (d *Driver) handleHealth(ctx context.Context, req runtimesdk.DriverHealthRequest) (runtimesdk.DriverHealthResult, error) {
	version, err := d.probeVersion(ctx)
	if err != nil {
		return runtimesdk.DriverHealthResult{OK: false, Error: err.Error(), Code: "cli_unavailable"}, nil
	}
	return runtimesdk.DriverHealthResult{OK: true, Version: version}, nil
}

// handleModels reports the known TRAE model catalog. The external plugin
// ships the Codex-family defaults; live discovery is a future extension.
func (d *Driver) handleModels(_ context.Context, _ runtimesdk.DriverModelsRequest) (runtimesdk.DriverModelsResult, error) {
	models := []runtimesdk.DriverModelInfo{
		{ID: "gpt-5", Name: "GPT-5", DefaultEffort: runtimesdk.DriverEffortMedium,
			Efforts: []runtimesdk.DriverEffortLevel{
				runtimesdk.DriverEffortMinimal, runtimesdk.DriverEffortLow, runtimesdk.DriverEffortMedium,
				runtimesdk.DriverEffortHigh, runtimesdk.DriverEffortXHigh, runtimesdk.DriverEffortMax,
			}},
	}
	return runtimesdk.DriverModelsResult{Models: models, DefaultModel: "gpt-5"}, nil
}

// A turn can be live before its transcript is visible on disk.
func (d *Driver) handleIdle(ctx context.Context, _ string, _ json.RawMessage) (any, error) {
	rows, err := d.snapshotRows()
	idle := err == nil && idleRows(rows) && traexhome.WritersQuiet(d.home) && d.turns.quiet() && ctx.Err() == nil
	return map[string]bool{"idle": idle}, nil
}

func idleRows(rows []runtimesdk.SessionRow) bool {
	if rows == nil {
		return false
	}
	for _, s := range rows {
		if s.SessionID == "" || s.Starting {
			return false
		}
		switch s.Status {
		case "idle", "offline", "done", "interrupted":
		default:
			return false
		}
	}
	return true
}
