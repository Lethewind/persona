package driver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/integrations/codex-sdk-go/appserver"
	runtimesdk "github.com/nwverse/persona/integrations/runtime-sdk-go"

	"github.com/nwverse/persona/integrations/traex/internal/apprun"
	"github.com/nwverse/persona/integrations/traex/internal/traexstore"
)

var errDriverClosed = errors.New("driver: closed")

// ensureApp returns the shared app-server, starting it once. A previously held
// client whose child process has exited is reaped and replaced, so a crash or
// exit of the app-server is self-healing on the next request. The caller's
// context bounds startup.
func (d *Driver) ensureApp(ctx context.Context) (*apprun.Server, error) {
	app, _, err := d.ensureAppGen(ctx)
	return app, err
}

// ensureAppGen returns the shared app-server along with its monotonic
// generation in d.turns so callers can bind turn registrations to the exact
// subprocess that accepted StartTurn.
func (d *Driver) ensureAppGen(ctx context.Context) (*apprun.Server, uint64, error) {
	for {
		d.appMu.Lock()
		if d.appClosed {
			d.appMu.Unlock()
			return nil, 0, errDriverClosed
		}
		if d.app != nil {
			app := d.app
			gen := d.turns.activeGeneration(app)
			if !app.Exited() {
				d.appMu.Unlock()
				return app, gen, nil
			}
			// Dead handle: detach and close only its turn generation before
			// restarting so a replacement subprocess cannot be affected.
			d.app = nil
			d.appMu.Unlock()
			d.turns.closeGeneration(gen)
			_ = app.Close()
		} else {
			d.appMu.Unlock()
		}

		factory := d.cfg.NewAppServer
		var app *apprun.Server
		var err error
		if factory != nil {
			app, err = factory(ctx, d.handleAppEvent, d.handleApproval)
		} else {
			app, err = apprun.Start(ctx, apprun.Config{
				Bin:          d.cfg.Bin,
				Args:         d.cfg.AppArgs,
				Home:         d.home,
				Env:          d.cfg.AppEnv,
				StartTimeout: 20 * time.Second,
				NewClient: func(tr appserver.Transport) *appserver.Client {
					return appserver.NewClient(tr,
						appserver.WithEventHandler(d.handleAppEvent),
						appserver.WithApprovalHandler(d.handleApproval))
				},
			})
		}
		if err != nil {
			return nil, 0, err
		}

		d.appMu.Lock()
		if d.appClosed {
			d.appMu.Unlock()
			_ = app.Close()
			return nil, 0, errDriverClosed
		}
		if d.app != nil {
			// A concurrent start won (or another goroutine restarted after a
			// crash); close the loser and return the winner.
			winner := d.app
			gen := d.turns.activeGeneration(winner)
			d.appMu.Unlock()
			_ = app.Close()
			return winner, gen, nil
		}
		d.app = app
		gen := d.turns.installApp(app)
		d.appMu.Unlock()
		d.watchAppExit(app, gen)
		return app, gen, nil
	}
}

// watchAppExit settles orphaned turns belonging to gen as soon as the
// app-server client shuts down or crashes without emitting turn/completed.
func (d *Driver) watchAppExit(app *apprun.Server, gen uint64) {
	client := app.Client()
	if client == nil {
		return
	}
	done := client.Done()
	go func() {
		select {
		case <-done:
			d.turns.closeGeneration(gen)
		case <-d.closed:
			d.turns.closeGeneration(gen)
		}
	}()
}

func (d *Driver) currentApp() *apprun.Server {
	d.appMu.Lock()
	defer d.appMu.Unlock()
	return d.app
}

// WaitAppExit blocks until the app-server subprocess exits or the timeout
// elapses. It is primarily for lifecycle/leak verification.
func (d *Driver) WaitAppExit(timeout time.Duration) error {
	app := d.currentApp()
	if app == nil {
		return nil
	}
	return app.WaitExit(timeout)
}

// AppProcessExited reports whether the app-server child has exited.
func (d *Driver) AppProcessExited() bool {
	app := d.currentApp()
	return app == nil || app.Exited()
}

// AppPID returns the app-server child PID (0 when not started).
func (d *Driver) AppPID() int {
	app := d.currentApp()
	if app == nil {
		return 0
	}
	return app.PID()
}

// handleAppEvent translates app-server notifications into runtime.sock
// session.delta / session.items pushes. It runs on the app-server read
// goroutine and must not block.
func (d *Driver) handleAppEvent(method string, p *appserver.EventParams) {
	if p == nil {
		return
	}
	switch method {
	case appserver.NotifyAgentMessageDelta:
		if p.Delta == "" {
			return
		}
		sid := d.resolveSessionID(p.ThreadID)
		if sid == "" {
			return
		}
		_ = d.rt.PushSessionDelta(sid, p.Delta)
	case appserver.NotifyItemStarted:
		if p.Item == nil || p.Item.ID == "" || !isFileChangeItemType(p.Item.Type) {
			return
		}
		var paths []string
		for _, ch := range p.Item.Changes {
			if path := strings.TrimSpace(ch.Path); path != "" {
				paths = append(paths, path)
			}
		}
		if len(paths) > 0 {
			d.recordPendingFileChanges(p.ThreadID, p.Item.ID, paths)
		}
	case appserver.NotifyItemCompleted:
		if p.Item == nil {
			return
		}
		if p.Item.ID != "" {
			d.clearPendingFileChanges(p.ThreadID, p.Item.ID)
		}
		if p.Item.Type != "" && p.Item.Type != "agentMessage" {
			return
		}
		text := p.Item.Text
		if text == "" {
			return
		}
		sid := d.resolveSessionID(p.ThreadID)
		if sid == "" {
			return
		}
		item := runtimesdk.SessionItem{
			Kind: "text", Role: "assistant", Text: text,
			ToolName: p.Item.Type,
		}
		if p.Item.ID != "" {
			item.ID = p.Item.ID
		}
		d.emitLiveItem(sid, item)
	case appserver.NotifyTurnCompleted:
		if p.ThreadID != "" {
			d.clearThreadPendingFileChanges(p.ThreadID)
		}
		turnID := eventTurnID(p)
		// Resolve the interrupt settlement before emitting the boundary.
		d.turns.complete(turnID)
		// Empty delta is the stream-end boundary the node uses to clear the
		// live buffer; then push a completion marker so the transcript has a
		// terminal record.
		sid := d.resolveSessionID(p.ThreadID)
		if sid != "" {
			_ = d.rt.PushSessionDelta(sid, "")
			kind := "turn_end"
			if p.Turn != nil && p.Turn.Status == "interrupted" {
				kind = "turn_aborted"
			}
			d.emitLiveItem(sid, runtimesdk.SessionItem{
				ID:   turnMarkerID(turnID),
				Kind: kind, Role: "system",
			})
		}
	}
}

func isFileChangeItemType(typ string) bool {
	switch typ {
	case "fileChange", "FileChange", "file_change":
		return true
	}
	return false
}

func (d *Driver) recordPendingFileChanges(threadID, itemID string, paths []string) {
	if itemID == "" || len(paths) == 0 {
		return
	}
	cp := append([]string(nil), paths...)
	d.mu.Lock()
	if d.pendingFiles == nil {
		d.pendingFiles = map[pendingFileKey][]string{}
	}
	d.pendingFiles[pendingFileKey{threadID: threadID, itemID: itemID}] = cp
	d.mu.Unlock()
}

func (d *Driver) pendingFileChanges(threadID, itemID string) []string {
	if itemID == "" {
		return nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if paths, ok := d.pendingFiles[pendingFileKey{threadID: threadID, itemID: itemID}]; ok {
		return append([]string(nil), paths...)
	}
	if threadID != "" {
		if paths, ok := d.pendingFiles[pendingFileKey{itemID: itemID}]; ok {
			return append([]string(nil), paths...)
		}
	}
	return nil
}

func (d *Driver) clearPendingFileChanges(threadID, itemID string) {
	if itemID == "" {
		return
	}
	d.mu.Lock()
	delete(d.pendingFiles, pendingFileKey{threadID: threadID, itemID: itemID})
	if threadID != "" {
		delete(d.pendingFiles, pendingFileKey{itemID: itemID})
	}
	d.mu.Unlock()
}

func (d *Driver) clearThreadPendingFileChanges(threadID string) {
	if threadID == "" {
		return
	}
	d.mu.Lock()
	for k := range d.pendingFiles {
		if k.threadID == threadID {
			delete(d.pendingFiles, k)
		}
	}
	d.mu.Unlock()
}

func eventTurnID(p *appserver.EventParams) string {
	if p == nil {
		return ""
	}
	if p.TurnID != "" {
		return p.TurnID
	}
	if p.Turn != nil {
		return p.Turn.ID
	}
	return ""
}

// turnMarkerID is the stable identity shared by the live turn/completed marker
// and the disk rollout task-complete projection.
func turnMarkerID(turnID string) string {
	if turnID == "" {
		return "turn-end"
	}
	return "turn:" + turnID
}

// resolveSessionID maps an app-server thread id to the node-facing session id
// and ensures a live state exists. Known aliases (Persona-started sessions)
// resolve to the hub id; unknown threads are keyed by their canonical id.
func (d *Driver) resolveSessionID(threadID string) string {
	if threadID == "" {
		return ""
	}
	nodeID := d.identity.ResolveNodeID(threadID)
	d.mu.Lock()
	defer d.mu.Unlock()
	if st := d.sessions[nodeID]; st != nil {
		if st.AppThread == "" {
			st.AppThread = threadID
		}
		return st.ID
	}
	for _, st := range d.sessions {
		if st.AppThread == threadID {
			return st.ID
		}
	}
	st := &sessionState{ID: nodeID, AppThread: threadID, book: newSeqBook()}
	d.sessions[nodeID] = st
	return nodeID
}

// stateFor returns the live state for a node-facing session id, creating it if
// absent. New states get a fresh sequence book.
func (d *Driver) stateFor(sid string) *sessionState {
	d.mu.Lock()
	defer d.mu.Unlock()
	st := d.sessions[sid]
	if st == nil {
		st = &sessionState{ID: sid, book: newSeqBook()}
		d.sessions[sid] = st
	}
	if st.book == nil {
		st.book = newSeqBook()
	}
	return st
}

// emitLiveItem routes one live app-server item through the unified sequence
// book and pushes it once. Duplicate stable identities (the same record also
// tailed from disk) are suppressed. The assigned item is retained in the
// state's live log so sessions without a readable rollout can still answer
// session.items.
func (d *Driver) emitLiveItem(sid string, item runtimesdk.SessionItem) {
	st := d.stateFor(sid)

	// P1-3: absorb the durable rollout prefix before allocating this live
	// sequence. A fast assistant event can otherwise claim a low seq before a
	// newly appended user prompt is tailed, pushing seqs that disagree with
	// ReadPage and arrive out of order. syncDisk pushes any such predecessors
	// first and is a no-op once the cursor is current.
	d.mu.Lock()
	canonical := st.AppThread
	d.mu.Unlock()
	d.syncDisk(st, sid, canonical)

	seq, dup := st.book.assignItem(item)
	if dup {
		return
	}
	item.Seq = seq
	curHistory := ""
	if canonical != "" {
		if path, err := d.store.PathFor(canonical); err == nil {
			curHistory = traexstore.HistoryToken(path)
		}
	}
	d.mu.Lock()
	if curHistory != "" {
		if st.logHistory != "" && st.logHistory != curHistory {
			st.log = nil
		}
		st.logHistory = curHistory
	}
	st.log = append(st.log, item)
	d.mu.Unlock()
	_ = d.rt.PushSessionItems(runtimesdk.SessionItemsEvent{
		SessionID: sid,
		Items:     []runtimesdk.SessionItem{item},
		ToSeq:     seq,
	})
}

// handleApproval is the strict fail-closed approval bridge. With no Approver
// configured it returns an error, which the app-server client sends as a JSON-RPC
// error; it never auto-allows. With an Approver it dispatches by app-server
// request method so permissions, user-input, elicitation, and legacy requests
// receive their required wire shapes.
func (d *Driver) handleApproval(ctx context.Context, req *appserver.ServerRequest, p *appserver.ApprovalRequest) (any, error) {
	d.approverMu.RLock()
	approver := d.approver
	useNode := d.useNodeApproval
	d.approverMu.RUnlock()
	if approver == nil {
		return nil, errors.New("traex: no approval handler configured; failing closed")
	}
	if p == nil {
		p = &appserver.ApprovalRequest{}
	}
	method := ""
	if req != nil {
		method = req.Method
	}
	sid := p.ThreadID
	approve := func() (ApprovalDecision, string, error) {
		if useNode {
			return d.nodeApproverForMethod(ctx, sid, method, p)
		}
		return approver(ctx, sid, p)
	}

	switch method {
	case appserver.RequestUserInput:
		if useNode {
			return d.nodeUserInput(ctx, sid, p), nil
		}
		_, _, _ = approver(ctx, sid, p)
		return appserver.NewUserInputAnswer(nil), nil

	case appserver.RequestPermissions:
		decision, _, err := approve()
		if err != nil {
			return denyPermissionsReply(), nil
		}
		switch decision {
		case DecisionAccept:
			return permissionsReply{Permissions: grantedPermissions(p.Permissions), Scope: "turn"}, nil
		case DecisionAcceptSession:
			return permissionsReply{Permissions: grantedPermissions(p.Permissions), Scope: "session"}, nil
		default:
			return denyPermissionsReply(), nil
		}

	case requestElicitationMethod:
		if p.Meta.Kind != "mcp_tool_call" {
			return elicitationReply{Action: "decline"}, nil
		}
		decision, _, err := approve()
		if err != nil {
			return elicitationReply{Action: "decline"}, nil
		}
		switch decision {
		case DecisionAccept, DecisionAcceptSession:
			return elicitationReply{Action: "accept", Content: json.RawMessage(`{}`)}, nil
		case DecisionCancel:
			return elicitationReply{Action: "cancel"}, nil
		default:
			return elicitationReply{Action: "decline"}, nil
		}

	case appserver.RequestExecCommandApproval, appserver.RequestApplyPatchApproval:
		decision, reason, err := approve()
		if err != nil {
			return legacyDecline("approval unavailable: " + err.Error()), nil
		}
		switch decision {
		case DecisionAccept:
			return appserver.LegacyApproved(), nil
		case DecisionAcceptSession:
			return appserver.ApprovalDecision{Decision: map[string]any{"decision": appserver.DecisionApprovedForSession}}, nil
		case DecisionCancel:
			return appserver.LegacyAbort(), nil
		case DecisionDecline:
			return legacyDecline(reason), nil
		default:
			return legacyDecline(fmt.Sprintf("unknown decision %d", decision)), nil
		}
	}

	decision, reason, err := approve()
	if err != nil {
		// Transport/timeout failure: explicit decline, never allow.
		return appserver.Decline("approval unavailable: " + err.Error()), nil
	}
	switch decision {
	case DecisionAccept:
		return appserver.Accept(), nil
	case DecisionAcceptSession:
		return appserver.AcceptForSession(), nil
	case DecisionCancel:
		return appserver.Cancel(), nil
	case DecisionDecline:
		return appserver.Decline(reason), nil
	default:
		return appserver.Decline(fmt.Sprintf("unknown decision %d", decision)), nil
	}
}
