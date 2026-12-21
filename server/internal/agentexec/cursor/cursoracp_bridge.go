package cursor

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/nwverse/persona/server/internal/agentjson"
	"io"

	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

var (
	cursorACPScanEvery     = 15 * time.Second
	cursorACPBridgeRestart = 2 * time.Second
	cursorACPIdleTimeout   = 5 * time.Minute
	cursorACPAskTimeout    = 30 * time.Minute
)

var cursorACPPermissionModes = proto.PermissionModeSetOf(
	proto.ModeDefault,
	"acceptEdits",
	proto.ModePlan,
	proto.ModeBypass,
)

type cursorACPBridge struct {
	home     string
	conn     io.ReadWriteCloser
	peer     *rpc.Peer
	logf     func(format string, args ...any)
	nodeInfo func() (bin, dir string)
	instance string
	version  string

	nextCardSeq atomic.Int64
	wake        chan struct{}

	mu          sync.Mutex
	ctx         context.Context
	defaultMode string                       // default permission mode for new sessions when no explicit permission_mode is passed
	sessions    map[string]*cursorACPSession // by Persona session ID (cursor-cli-<uuid>)
	kept        map[string]bool
	hubUp       bool
	pushed      string
	pushedPIDs  string
}

type cursorACPQueuedPrompt struct {
	text   string
	images []proto.Image
}

type cursorACPPendingPerm struct {
	cardID    string
	toolName  string
	toolInput json.RawMessage
	cwd       string
	approve   func()
}

type cursorACPSession struct {
	id   string // cursor-cli-<uuid>
	uuid string // lowercase native UUID

	// opMu serializes subprocess spawn, session/load, and teardown for this session
	// so two goroutines never open two subprocesses for the same ACP session.
	opMu sync.Mutex

	mu               sync.Mutex
	cwd              string
	title            string
	dir              string // <cursorRoot>/acp-sessions/<uuid>
	storeDB          string // <dir>/store.db
	mode             string // Persona permission_mode: default, acceptEdits, plan, bypassPermissions
	acpMode          string // Last known ACP modeId on active proc: "agent" or "plan"
	modeGen          uint64 // Monotonic counter incremented on explicit mode updates
	model            string
	effort           string
	modelGen         uint64 // Monotonic counter incremented on explicit model/effort updates
	acpModel         string // Authoritative ACP base model currentValue from ConfigOptions
	acpThought       string // Authoritative ACP raw thought_level currentValue from ConfigOptions
	acpFast          bool   // Authoritative ACP fast currentValue == "true"
	acpContext       string // Authoritative ACP context currentValue (e.g. "300k", "1m")
	modelConfigID    string
	modelValues      []acpConfigOptionValue
	thoughtConfigID  string
	thoughtValues    []acpConfigOptionValue
	fastConfigID     string
	contextConfigID  string
	contextValues    []acpConfigOptionValue
	availableModels  []acpModelInfo
	status           string
	updatedAt        time.Time
	rev              int64
	lastText         string
	plan             *proto.PlanInfo
	externalOpenPID  int
	closedExplicitly bool
	stopping         bool

	proc         *cursorACPProc
	lock         *cursorACPSessionLock
	idleTimer    *time.Timer
	turnCtx      context.Context
	turnCancel   context.CancelFunc
	turnDone     chan struct{}
	busy         bool
	activeAsks   int
	pendingPerms map[string]*cursorACPPendingPerm
	watched      bool

	loading    bool
	loaded     bool
	historyGen int
	items      []proto.Item
	images     map[string]*proto.Image
	nextSeq    int
	// Streaming accumulators flushed into items on kind switch or turn end.
	curUser    strings.Builder
	curThought strings.Builder
	curText    strings.Builder
	toolCalls  map[string]*cursorACPToolCall
	refusals   []string
	queued     []cursorACPQueuedPrompt

	turnError          string
	turnErrorKind      string
	turnErrorCode      string
	turnErrorAfterWork bool
	stopCause          proto.StopCause
}

func newCursorACPBridge(home string, conn io.ReadWriteCloser, logf func(string, ...any)) *cursorACPBridge {
	if home == "" {
		home = userHome()
	}
	if logf == nil {
		logf = func(string, ...any) {}
	}
	return &cursorACPBridge{
		home:        home,
		conn:        conn,
		logf:        logf,
		instance:    newUUID(),
		wake:        make(chan struct{}, 1),
		defaultMode: proto.ModeBypass,
		sessions:    make(map[string]*cursorACPSession),
		kept:        make(map[string]bool),
	}
}

func (b *cursorACPBridge) setDefaultMode(mode string) {
	mode = strings.TrimSpace(mode)
	if mode != "" {
		mode = normalizeCursorACPMode(mode)
	}
	if !cursorACPPermissionModes.Has(mode) {
		mode = proto.ModeBypass
	}
	b.mu.Lock()
	b.defaultMode = mode
	b.mu.Unlock()
}

func (b *cursorACPBridge) defaultPermissionMode() string {
	b.mu.Lock()
	mode := b.defaultMode
	b.mu.Unlock()
	if cursorACPPermissionModes.Has(mode) {
		return mode
	}
	return proto.ModeBypass
}

func (b *cursorACPBridge) run(ctx context.Context, version string) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer b.conn.Close()
	defer b.stopAllWorkers()

	b.mu.Lock()
	b.ctx = ctx
	b.version = version
	b.mu.Unlock()

	b.peer = rpc.New("ca", b.conn)
	b.peer.OnRequest = b.request
	b.peer.OnEvent = b.notify
	served := make(chan error, 1)
	go func() { served <- b.peer.Serve(ctx, b.conn) }()

	hello := agentjson.Object{
		"runtime":  cursorACPRuntimeID,
		"name":     "Cursor",
		"agent":    cursorAgent,
		"version":  version,
		"instance": b.instance,
		"caps": agentjson.Object{
			"check_idle":     true,
			"start":          true,
			"send":           true,
			"interrupt":      true,
			"close":          true,
			"modes":          true,
			"model":          true,
			"keep_always":    true,
			"readonly":       true,
			"history":        true,
			"queue_edit":     true,
			"queue_send_now": true,
		},
	}
	var helloRes struct {
		Hub bool `json:"hub"`
	}
	if err := b.peer.Call(ctx, "runtime.hello", hello, &helloRes); err != nil {
		return fmt.Errorf("hello: %w", err)
	}
	b.mu.Lock()
	b.hubUp = helloRes.Hub
	b.mu.Unlock()

	b.refresh(true)

	t := time.NewTicker(cursorACPScanEvery)
	defer t.Stop()
	for {
		select {
		case err := <-served:
			if err == nil {
				err = errors.New("runtime host closed connection")
			}
			return err
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
			b.refresh(false)
		case <-b.wake:
			b.refresh(false)
		}
	}
}

func (b *cursorACPBridge) stopAllWorkers() {
	b.mu.Lock()
	list := make([]*cursorACPSession, 0, len(b.sessions))
	for _, s := range b.sessions {
		list = append(list, s)
	}
	b.mu.Unlock()
	for _, s := range list {
		s.stopWorker()
	}
}

func (b *cursorACPBridge) wakeSoon() {
	select {
	case b.wake <- struct{}{}:
	default:
	}
}

func (b *cursorACPBridge) notify(method string, params json.RawMessage) {
	switch method {
	case "runtime.hub":
		var p struct {
			Connected bool `json:"connected"`
		}
		if json.Unmarshal(params, &p) == nil {
			b.mu.Lock()
			b.hubUp = p.Connected
			b.mu.Unlock()
			if p.Connected {
				b.refresh(true)
			}
		}
	case "runtime.keep":
		var p struct {
			Sessions []string `json:"sessions"`
		}
		if json.Unmarshal(params, &p) == nil {
			kept := make(map[string]bool, len(p.Sessions))
			for _, id := range p.Sessions {
				kept[id] = true
			}
			b.mu.Lock()
			b.kept = kept
			b.mu.Unlock()
			b.wakeSoon()
		}
	}
}

func (b *cursorACPBridge) refresh(force bool) {
	disk := scanCursorACPSessions(b.home)
	now := time.Now().UTC()
	cutoff := now.Add(-time.Duration(cursorRecentDays) * 24 * time.Hour)

	b.mu.Lock()
	for _, rec := range disk {
		s, ok := b.sessions[rec.ID]
		if !ok {
			st := readCursorACPState(rec.Dir)
			s = &cursorACPSession{
				id:        rec.ID,
				uuid:      rec.UUID,
				cwd:       rec.Cwd,
				title:     rec.Title,
				dir:       rec.Dir,
				storeDB:   rec.StoreDB,
				mode:      st.PermissionMode,
				model:     st.Model,
				effort:    st.Effort,
				status:    cursorACPDiskStatus(rec.Modified, now),
				updatedAt: rec.Modified,
				toolCalls: make(map[string]*cursorACPToolCall),
			}
			b.sessions[rec.ID] = s
			continue
		}
		s.mu.Lock()
		if s.dir == "" {
			s.dir = rec.Dir
			s.storeDB = rec.StoreDB
		}
		if s.cwd == "" {
			s.cwd = rec.Cwd
		}
		if rec.Title != "" && s.title == "" {
			s.title = rec.Title
		}
		if rec.Modified.After(s.updatedAt) {
			s.updatedAt = rec.Modified
		}
		if s.proc == nil && !s.busy && s.activeAsks == 0 {
			s.status = cursorACPDiskStatus(s.updatedAt, now)
		}
		s.mu.Unlock()
	}

	list := make([]*cursorACPSession, 0, len(b.sessions))
	for _, s := range b.sessions {
		list = append(list, s)
	}
	kept := make(map[string]bool, len(b.kept))
	for k, v := range b.kept {
		kept[k] = v
	}
	b.mu.Unlock()

	// Filter closed/stale sessions first, then inspect external open status in one batched /proc pass.
	type entry struct {
		s         *cursorACPSession
		storeDB   string
		ownPID    int
		updatedAt time.Time
		active    bool
	}
	entries := make([]entry, 0, len(list))
	var checkDBs []string
	for _, s := range list {
		s.mu.Lock()
		ownPID := 0
		if s.proc != nil && s.proc.Alive() {
			ownPID = s.proc.pid
		}
		storeDB := s.storeDB
		active := s.proc != nil || s.busy || s.activeAsks > 0
		updatedAt := s.updatedAt
		closed := s.closedExplicitly
		s.mu.Unlock()

		if closed && !active && !kept[s.id] {
			continue
		}
		if !active && !kept[s.id] && updatedAt.Before(cutoff) {
			continue
		}
		if storeDB != "" && ownPID == 0 {
			checkDBs = append(checkDBs, storeDB)
		}
		entries = append(entries, entry{s: s, storeDB: storeDB, ownPID: ownPID, updatedAt: updatedAt, active: active})
	}
	extByDB := checkCursorACPExternalOpenBatch(checkDBs)
	for _, e := range entries {
		extPID := 0
		if e.storeDB != "" && e.ownPID == 0 {
			extPID = extByDB[filepath.Clean(e.storeDB)]
		}
		e.s.mu.Lock()
		e.s.externalOpenPID = extPID
		e.s.mu.Unlock()
	}

	sort.Slice(entries, func(i, j int) bool {
		if entries[i].active != entries[j].active {
			return entries[i].active
		}
		if !entries[i].updatedAt.Equal(entries[j].updatedAt) {
			return entries[i].updatedAt.After(entries[j].updatedAt)
		}
		return entries[i].s.id < entries[j].s.id
	})
	if len(entries) > cursorRecentMax {
		entries = entries[:cursorRecentMax]
	}

	rows := make([]agentjson.Object, 0, len(entries))
	for _, e := range entries {
		rows = append(rows, e.s.rowMap())
	}
	raw, err := json.Marshal(rows)
	if err != nil {
		return
	}
	sig := string(raw)
	b.mu.Lock()
	changed := force || sig != b.pushed
	if changed {
		b.pushed = sig
	}
	peer := b.peer
	b.mu.Unlock()
	if changed && peer != nil {
		_ = peer.Notify("runtime.sessions", agentjson.Object{"sessions": rows})
	}
}

func cursorACPDiskStatus(mod, now time.Time) string {
	if !mod.IsZero() && now.Sub(mod) <= cursorIdleWindow {
		return proto.StatusIdle
	}
	return proto.StatusOffline
}

func (s *cursorACPSession) rowMap() agentjson.Object {
	s.mu.Lock()
	defer s.mu.Unlock()
	status := s.status
	if s.activeAsks > 0 {
		status = proto.StatusBlocked
	} else if s.busy {
		status = proto.StatusWorking
	} else if status == "" {
		status = proto.StatusIdle
	}
	title := strings.TrimSpace(s.title)
	if title == "" && s.cwd != "" {
		title = filepath.Base(s.cwd)
	}
	row := agentjson.Object{
		"session_id":       s.id,
		"agent":            cursorAgent,
		"agent_label":      "Cursor",
		"cwd":              s.cwd,
		"title":            title,
		"status":           status,
		"updated_at":       s.updatedAt.UTC().Format(time.RFC3339),
		"permission_mode":  cmp.Or(s.mode, proto.ModeDefault),
		"bypass_available": true,
	}
	if s.rev > 0 {
		row["rev"] = s.rev
	} else if !s.updatedAt.IsZero() {
		row["rev"] = s.updatedAt.UnixMilli()
	}
	if s.model != "" {
		row["model"] = s.model
	}
	if s.effort != "" {
		row["effort"] = s.effort
	}
	if efforts := cursorACPEffortList(s.thoughtValues); len(efforts) > 0 {
		row["efforts"] = efforts
	}
	if s.lastText != "" {
		row["last_text"] = s.lastText
	}
	if s.plan != nil {
		row["plan"] = s.plan
	}
	if s.turnError != "" {
		row["turn_error"] = s.turnError
	}
	if s.turnErrorKind != "" {
		row["turn_error_kind"] = s.turnErrorKind
	}
	if s.turnErrorCode != "" {
		row["turn_error_code"] = s.turnErrorCode
	}
	if s.turnErrorAfterWork {
		row["turn_error_after_work"] = true
	}
	if queued := s.queuedTextsLocked(); len(queued) > 0 {
		row["queued"] = queued
	}
	if s.externalOpenPID > 0 {
		row["capabilities"] = agentjson.Object{
			"read":           true,
			"send":           false,
			"interrupt":      false,
			"approve":        false,
			"close":          false,
			"modes":          false,
			"model":          false,
			"queue_edit":     false,
			"queue_send_now": false,
		}
		row["read_only_reason"] = fmt.Sprintf("Open in another process (pid %d)", s.externalOpenPID)
	} else {
		caps := agentjson.Object{
			"permission_modes": cursorACPPermissionModes,
		}
		if s.stopCause != "" {
			caps["stop_cause"] = s.stopCause
		}
		row["capabilities"] = caps
	}
	return row
}

func (s *cursorACPSession) queuedTextsLocked() []string {
	if len(s.queued) == 0 {
		return nil
	}
	out := make([]string, len(s.queued))
	for i, q := range s.queued {
		out[i] = q.text
	}
	return out
}

func (b *cursorACPBridge) request(ctx context.Context, method string, params json.RawMessage) (any, error) {
	if method == "runtime.check_idle" {
		return map[string]bool{"idle": b.checkIdle(ctx) && ctx.Err() == nil}, nil
	}
	switch method {
	case "session.start":
		return b.handleStart(ctx, params)
	case "session.send":
		return b.handleSend(ctx, params)
	case "session.interrupt":
		return b.handleInterrupt(ctx, params)
	case "session.close":
		return b.handleClose(ctx, params)
	case "session.items":
		return b.handleItems(ctx, params)
	case "session.item":
		return b.handleItem(ctx, params)
	case "session.image":
		return b.handleImage(ctx, params)
	case "session.watch":
		return b.handleWatch(ctx, params, true)
	case "session.unwatch":
		return b.handleWatch(ctx, params, false)
	case "session.modes":
		return b.handleModes(ctx, params)
	case "session.queue.edit":
		return b.handleQueueEdit(ctx, params)
	case "session.queue.send_now":
		return b.handleQueueSendNow(ctx, params)
	case "sessions.history":
		return b.handleHistory(ctx, params)
	default:
		return nil, &rpc.Error{Code: "unsupported", Message: "unsupported: " + method}
	}
}

func (b *cursorACPBridge) handleStart(ctx context.Context, params json.RawMessage) (any, error) {
	var p struct {
		Cwd            string        `json:"cwd"`
		Prompt         string        `json:"prompt"`
		Images         []proto.Image `json:"images"`
		Resume         string        `json:"resume"`
		Model          string        `json:"model"`
		Effort         string        `json:"effort"`
		PermissionMode string        `json:"permission_mode"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, &rpc.Error{Code: "invalid_params", Message: err.Error()}
	}
	if p.Resume != "" {
		s, err := b.getOrDiscoverSession(p.Resume)
		if err != nil {
			return nil, err
		}
		if p.PermissionMode != "" {
			mode := normalizeCursorACPMode(p.PermissionMode)
			if !cursorACPPermissionModes.Has(mode) {
				return nil, &rpc.Error{Code: "unsupported", Message: "unsupported permission mode: " + p.PermissionMode}
			}
			s.mu.Lock()
			s.mode = mode
			s.modeGen++
			s.persistStateLocked()
			s.mu.Unlock()
		}
		reqModel := normalizeCursorACPModelParam(p.Model)
		reqEffort := strings.TrimSpace(p.Effort)
		if reqModel != "" || reqEffort != "" {
			// Seed requested model/effort before ensureLoaded when unloaded so the respawned
			// cursor-agent acp subprocess receives the matching --model flag too.
			s.mu.Lock()
			if s.proc == nil || !s.proc.Alive() {
				if reqModel != "" {
					s.model = reqModel
				}
				if reqEffort != "" {
					s.effort = normalizeCursorACPEffort(reqEffort)
				}
				s.modelGen++
			}
			s.mu.Unlock()
		}
		if err := b.ensureLoaded(ctx, s); err != nil {
			return nil, mapCursorACPError(err)
		}
		if p.PermissionMode != "" {
			if err := b.applySessionMode(ctx, s, normalizeCursorACPMode(p.PermissionMode)); err != nil {
				return nil, mapCursorACPError(err)
			}
		}
		if reqModel != "" || reqEffort != "" {
			if err := b.applySessionModelAndEffort(ctx, s, reqModel, reqEffort); err != nil {
				return nil, mapCursorACPError(err)
			}
			s.mu.Lock()
			s.persistStateLocked()
			s.mu.Unlock()
		}
		if strings.TrimSpace(p.Prompt) != "" || len(p.Images) > 0 {
			if _, err := b.enqueuePrompt(s, p.Prompt, p.Images); err != nil {
				return nil, err
			}
		}
		b.refresh(true)
		return agentjson.Object{"session": s.rowMap()}, nil
	}

	cwd := strings.TrimSpace(p.Cwd)
	if cwd == "" {
		cwd = b.home
	}
	if !filepath.IsAbs(cwd) {
		if abs, err := filepath.Abs(cwd); err == nil {
			cwd = abs
		}
	}
	cwd = filepath.Clean(cwd)

	mode := b.defaultPermissionMode()
	if strings.TrimSpace(p.PermissionMode) != "" {
		mode = normalizeCursorACPMode(p.PermissionMode)
		if !cursorACPPermissionModes.Has(mode) {
			return nil, &rpc.Error{Code: "unsupported", Message: "unsupported permission mode: " + p.PermissionMode}
		}
	}
	model := normalizeCursorACPModelParam(p.Model)
	effort := strings.TrimSpace(p.Effort)

	// Spawn a dedicated cursor-agent acp subprocess with cmd.Dir = cwd and --model <concrete>.
	// Leave s.model / s.effort empty until session/new reports ACP's authoritative configOptions
	// and applySessionModelAndEffort verifies any explicitly requested model/effort.
	s := &cursorACPSession{
		cwd:       cwd,
		mode:      mode,
		status:    proto.StatusIdle,
		updatedAt: time.Now().UTC(),
		toolCalls: make(map[string]*cursorACPToolCall),
	}

	proc, _, err := startCursorACPProc(
		ctx,
		cwd,
		model,
		b.version,
		b.extraProcEnv(""),
		func(method string, raw json.RawMessage) { b.handleACPNotify(s, method, raw) },
		func(rctx context.Context, method string, raw json.RawMessage) (any, *acpRPCError) {
			return b.handleACPRequest(rctx, s, method, raw)
		},
		func(exitErr error) { b.onProcExit(s, exitErr) },
	)
	if err != nil {
		return nil, mapCursorACPError(err)
	}

	var newRes acpSessionNewResult
	callCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	err = proc.Call(callCtx, "session/new", agentjson.Object{
		"cwd":        cwd,
		"mcpServers": b.buildMCPServers(""),
	}, &newRes)
	cancel()
	if err != nil {
		proc.Close()
		return nil, mapCursorACPError(err)
	}
	uuid := strings.ToLower(strings.TrimSpace(newRes.SessionID))
	if uuid == "" {
		proc.Close()
		return nil, &rpc.Error{Code: codeCursorACPHandshakeFailed, Message: "cursor-agent acp session/new returned empty sessionId"}
	}
	sid := cursorIDPrefix + uuid
	sessionDir := filepath.Join(cursorACPSessionsRoot(b.home), uuid)
	lock, lockErr := acquireCursorACPSessionLock(sessionDir)
	if lockErr != nil {
		// Non-fatal on brand new session if dir wasn't created yet, log only.
		b.logf("cursor-acp: lock new session %s: %v", sid, lockErr)
	}

	s.mu.Lock()
	s.id = sid
	s.uuid = uuid
	s.dir = sessionDir
	s.storeDB = filepath.Join(sessionDir, "store.db")
	s.proc = proc
	s.lock = lock
	s.loaded = true
	s.historyGen = 1
	s.closedExplicitly = false
	s.stopping = false
	s.applySessionMetadataLocked(newRes.Modes, newRes.Models, newRes.ConfigOptions)
	if s.acpMode == "" {
		s.acpMode = "agent"
	}
	s.mu.Unlock()

	// Apply requested ACP mode (e.g., plan mode) before the first turn.
	if mode == proto.ModePlan {
		_ = b.applySessionMode(ctx, s, mode)
	}
	// Apply requested model and/or effort via ACP config options (cursor-agent acp ignores
	// --model on session/new and uses parameterizedModelPicker config options instead).
	// Fail loudly rather than silently starting on Cursor's global default while reporting the requested model.
	if model != "" || effort != "" {
		if err := b.applySessionModelAndEffort(ctx, s, model, effort); err != nil {
			s.mu.Lock()
			s.proc = nil
			s.lock = nil
			s.mu.Unlock()
			proc.Close()
			if lock != nil {
				lock.Release()
			}
			return nil, mapCursorACPError(err)
		}
	}
	s.mu.Lock()
	s.persistStateLocked()
	s.mu.Unlock()

	b.mu.Lock()
	b.sessions[sid] = s
	b.mu.Unlock()

	// Publish the session row and worker PID BEFORE starting the first prompt so RuntimeHost
	// already recognizes ownership and process-tree attribution if the first turn immediately
	// raises a card or invokes Persona MCP / CLI tools.
	b.refresh(true)
	b.publishSessionPIDs()

	if strings.TrimSpace(p.Prompt) != "" || len(p.Images) > 0 {
		if _, err := b.enqueuePrompt(s, p.Prompt, p.Images); err != nil {
			return nil, err
		}
	} else {
		b.armIdleTimer(s)
	}

	return agentjson.Object{"session": s.rowMap()}, nil
}

func (b *cursorACPBridge) handleSend(ctx context.Context, params json.RawMessage) (any, error) {
	var p struct {
		SessionID      string        `json:"session_id"`
		Text           string        `json:"text"`
		Images         []proto.Image `json:"images"`
		FallbackModel  string        `json:"fallback_model"`
		FallbackEffort string        `json:"fallback_effort"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, &rpc.Error{Code: "invalid_params", Message: err.Error()}
	}
	if strings.TrimSpace(p.Text) == "" && len(p.Images) == 0 {
		return agentjson.Object{"ok": true}, nil
	}
	s, err := b.getOrDiscoverSession(p.SessionID)
	if err != nil {
		return nil, err
	}
	if fbModel := normalizeCursorACPModelParam(p.FallbackModel); fbModel != "" {
		// Recover a legacy session's recorded model (e.g. from node state when
		// .persona-acp-state.json didn't exist yet) before ensureLoaded spawns ACP.
		s.mu.Lock()
		if s.model == "" {
			s.model = fbModel
			if fbEffort := strings.TrimSpace(p.FallbackEffort); fbEffort != "" && s.effort == "" {
				s.effort = normalizeCursorACPEffort(fbEffort)
			}
			s.modelGen++
		}
		s.mu.Unlock()
	}
	if err := b.ensureLoaded(ctx, s); err != nil {
		return nil, mapCursorACPError(err)
	}
	queued, err := b.enqueuePrompt(s, p.Text, p.Images)
	if err != nil {
		return nil, err
	}
	if queued {
		return agentjson.Object{"ok": true, "queued": true}, nil
	}
	return agentjson.Object{"ok": true}, nil
}

func (b *cursorACPBridge) cancelActiveTurn(s *cursorACPSession) {
	s.mu.Lock()
	proc := s.proc
	uuid := s.uuid
	cancel := s.turnCancel
	done := s.turnDone
	s.mu.Unlock()
	if proc != nil && proc.Alive() {
		_ = proc.Notify("session/cancel", agentjson.Object{"sessionId": uuid})
		if cancel != nil {
			// Give the ACP subprocess a brief grace window to finish the active
			// session/prompt cleanly with stopReason=cancelled so the next queued
			// prompt never races with an in-flight cancel.
			if done != nil {
				go func() {
					select {
					case <-done:
					case <-time.After(300 * time.Millisecond):
						cancel()
					}
				}()
			} else {
				cancel()
			}
		}
		return
	}
	if cancel != nil {
		cancel()
	}
}

func (b *cursorACPBridge) handleInterrupt(_ context.Context, params json.RawMessage) (any, error) {
	var p struct {
		SessionID string `json:"session_id"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, &rpc.Error{Code: "invalid_params", Message: err.Error()}
	}
	s, err := b.getOrDiscoverSession(p.SessionID)
	if err != nil {
		return nil, err
	}
	// Interrupt cancels only the active turn and preserves s.queued so queued
	// follow-ups continue in order once the cancelled turn finishes. Clearing
	// the queue is an explicit session.queue.edit(keep=[]) action.
	b.cancelActiveTurn(s)
	return agentjson.Object{"ok": true}, nil
}

func (b *cursorACPBridge) handleQueueEdit(_ context.Context, params json.RawMessage) (any, error) {
	var p struct {
		SessionID string `json:"session_id"`
		Keep      []int  `json:"keep"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, &rpc.Error{Code: "invalid_params", Message: err.Error()}
	}
	s, err := b.getOrDiscoverSession(p.SessionID)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	if len(s.queued) == 0 {
		s.mu.Unlock()
		return nil, &rpc.Error{Code: "nothing_queued", Message: "nothing is queued for the conversation any more"}
	}
	answer := proto.QueueEdit{
		Queue:  s.queuedTextsLocked(),
		Images: make([][]proto.Image, len(s.queued)),
	}
	hasImages := false
	for i, q := range s.queued {
		if len(q.images) > 0 {
			answer.Images[i] = slices.Clone(q.images)
			hasImages = true
		}
	}
	if !hasImages {
		answer.Images = nil
	}
	seen := make(map[int]bool, len(p.Keep))
	next := make([]cursorACPQueuedPrompt, 0, len(p.Keep))
	for _, k := range p.Keep {
		if k < 0 || k >= len(s.queued) || seen[k] {
			s.mu.Unlock()
			return nil, &rpc.Error{Code: "queue_changed", Message: "the queue changed meanwhile: look again"}
		}
		seen[k] = true
		next = append(next, s.queued[k])
	}
	s.queued = next
	s.rev++
	s.updatedAt = time.Now().UTC()
	s.mu.Unlock()
	b.refresh(true)
	return answer, nil
}

func (b *cursorACPBridge) handleQueueSendNow(_ context.Context, params json.RawMessage) (any, error) {
	var p struct {
		SessionID string `json:"session_id"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, &rpc.Error{Code: "invalid_params", Message: err.Error()}
	}
	s, err := b.getOrDiscoverSession(p.SessionID)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	if len(s.queued) == 0 {
		s.mu.Unlock()
		return nil, &rpc.Error{Code: "nothing_queued", Message: "nothing is queued for the conversation any more"}
	}
	busy := s.busy
	var startFirst cursorACPQueuedPrompt
	if !busy {
		startFirst = s.queued[0]
		s.queued = s.queued[1:]
		s.cancelIdleTimerLocked()
		s.busy = true
		s.status = proto.StatusWorking
		s.rev++
		s.updatedAt = time.Now().UTC()
	}
	s.mu.Unlock()
	if busy {
		b.cancelActiveTurn(s)
		return agentjson.Object{"sent": true}, nil
	}
	b.mu.Lock()
	baseCtx := b.ctx
	b.mu.Unlock()
	if baseCtx == nil {
		baseCtx = context.Background()
	}
	b.refresh(true)
	go b.runTurnLoop(baseCtx, s, startFirst)
	return agentjson.Object{"sent": true}, nil
}

func (b *cursorACPBridge) handleClose(_ context.Context, params json.RawMessage) (any, error) {
	var p struct {
		SessionID string `json:"session_id"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, &rpc.Error{Code: "invalid_params", Message: err.Error()}
	}
	s, err := b.getOrDiscoverSession(p.SessionID)
	if err != nil {
		return nil, err
	}
	s.stopWorker()
	s.mu.Lock()
	s.status = proto.StatusOffline
	s.closedExplicitly = true
	s.mu.Unlock()
	b.publishSessionPIDs()
	b.refresh(true)
	return agentjson.Object{"ok": true}, nil
}

func (b *cursorACPBridge) handleItems(ctx context.Context, params json.RawMessage) (any, error) {
	var p struct {
		SessionID string `json:"session_id"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, &rpc.Error{Code: "invalid_params", Message: err.Error()}
	}
	s, err := b.getOrDiscoverSession(p.SessionID)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	loaded := s.loaded
	s.mu.Unlock()
	if !loaded {
		if err := b.ensureLoaded(ctx, s); err != nil {
			return nil, mapCursorACPError(err)
		}
	}

	s.mu.Lock()
	items := slices.Clone(s.items)
	toSeq := s.nextSeq
	history := s.historyTokenLocked()
	s.mu.Unlock()

	return cursorItemsOf(&cursorSnapshot{items: items, toSeq: toSeq, history: history}, params), nil
}

func (b *cursorACPBridge) handleItem(ctx context.Context, params json.RawMessage) (any, error) {
	var p struct {
		SessionID string `json:"session_id"`
		ItemID    string `json:"item_id"`
		ID        string `json:"id"`
		Seq       int    `json:"seq"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, &rpc.Error{Code: "invalid_params", Message: err.Error()}
	}
	s, err := b.getOrDiscoverSession(p.SessionID)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	loaded := s.loaded
	s.mu.Unlock()
	if !loaded {
		if err := b.ensureLoaded(ctx, s); err != nil {
			return nil, mapCursorACPError(err)
		}
	}
	wantID := cmp.Or(strings.TrimSpace(p.ItemID), strings.TrimSpace(p.ID))
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, it := range s.items {
		if (wantID != "" && it.ID == wantID) || (p.Seq > 0 && it.Seq == p.Seq) {
			return it, nil
		}
	}
	return nil, &rpc.Error{Code: codeNotFound, Message: fmt.Sprintf("item %s/%d not found", wantID, p.Seq)}
}

func (b *cursorACPBridge) sessionImagesDir(s *cursorACPSession) string {
	s.mu.Lock()
	dir := s.dir
	uuid := s.uuid
	s.mu.Unlock()
	if dir == "" && uuid != "" {
		dir = filepath.Join(cursorACPSessionsRoot(b.home), uuid)
	}
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, ".persona-acp-images")
}

func (b *cursorACPBridge) saveSessionImage(s *cursorACPSession, full *proto.Image) {
	if full == nil || full.Data == "" {
		return
	}
	imgDir := b.sessionImagesDir(s)
	if imgDir == "" {
		return
	}
	ver := full.ContentVersion()
	if ver == "" {
		return
	}
	if err := os.MkdirAll(imgDir, 0o700); err != nil {
		return
	}
	target := filepath.Join(imgDir, ver+".json")
	if _, err := os.Stat(target); err == nil {
		return
	}
	raw, err := json.Marshal(proto.Image{
		Mime:    cmp.Or(strings.TrimSpace(full.Mime), "image/png"),
		Data:    full.Data,
		Version: ver,
	})
	if err != nil {
		return
	}
	tmp := target + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return
	}
	_ = os.Rename(tmp, target)
}

func (b *cursorACPBridge) loadSessionImage(s *cursorACPSession, version string) (*proto.Image, bool) {
	version = strings.TrimSpace(version)
	if version == "" || strings.ContainsAny(version, `/\`) || strings.Contains(version, "..") {
		return nil, false
	}
	imgDir := b.sessionImagesDir(s)
	if imgDir == "" {
		return nil, false
	}
	raw, err := os.ReadFile(filepath.Join(imgDir, version+".json"))
	if err != nil {
		return nil, false
	}
	var img proto.Image
	if err := json.Unmarshal(raw, &img); err != nil || img.Data == "" {
		return nil, false
	}
	img.Mime = cmp.Or(strings.TrimSpace(img.Mime), "image/png")
	if img.Version == "" {
		img.Version = img.ContentVersion()
	}
	return &img, true
}

func (b *cursorACPBridge) handleImage(ctx context.Context, params json.RawMessage) (any, error) {
	var p struct {
		SessionID string `json:"session_id"`
		ItemID    string `json:"item_id"`
		ID        string `json:"id"`
		Seq       int    `json:"seq"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, &rpc.Error{Code: "invalid_params", Message: err.Error()}
	}
	s, err := b.getOrDiscoverSession(p.SessionID)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	loaded := s.loaded
	s.mu.Unlock()
	if !loaded {
		if err := b.ensureLoaded(ctx, s); err != nil {
			return nil, mapCursorACPError(err)
		}
	}
	wantID := cmp.Or(strings.TrimSpace(p.ItemID), strings.TrimSpace(p.ID))
	s.mu.Lock()
	var version string
	for _, it := range s.items {
		if (wantID != "" && it.ID == wantID) || (wantID == "" && p.Seq > 0 && it.Seq == p.Seq) {
			if wantID == "" {
				wantID = it.ID
			}
			if it.Image != nil {
				version = it.Image.Version
			}
			break
		}
	}
	var cached *proto.Image
	if wantID != "" && s.images != nil {
		cached = s.images[wantID]
	}
	s.mu.Unlock()

	if cached != nil && cached.Data != "" {
		return &proto.Image{
			Mime:    cmp.Or(strings.TrimSpace(cached.Mime), "image/png"),
			Data:    cached.Data,
			Version: cached.ContentVersion(),
		}, nil
	}
	if version != "" {
		if img, ok := b.loadSessionImage(s, version); ok {
			s.mu.Lock()
			if s.images == nil {
				s.images = make(map[string]*proto.Image)
			}
			if wantID != "" {
				s.images[wantID] = img
			}
			s.mu.Unlock()
			return img, nil
		}
	}
	return nil, &rpc.Error{Code: codeNotFound, Message: fmt.Sprintf("image %s/%d not found", wantID, p.Seq)}
}

func (b *cursorACPBridge) handleWatch(_ context.Context, params json.RawMessage, on bool) (any, error) {
	var p struct {
		SessionID string `json:"session_id"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, &rpc.Error{Code: "invalid_params", Message: err.Error()}
	}
	b.mu.Lock()
	s := b.sessions[p.SessionID]
	b.mu.Unlock()
	if s != nil {
		s.mu.Lock()
		s.watched = on
		s.mu.Unlock()
	}
	return agentjson.Object{"ok": true}, nil
}

func (b *cursorACPBridge) handleModes(ctx context.Context, params json.RawMessage) (any, error) {
	var p struct {
		SessionID      string `json:"session_id"`
		PermissionMode string `json:"permission_mode"`
		Model          string `json:"model"`
		Effort         string `json:"effort"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, &rpc.Error{Code: "invalid_params", Message: err.Error()}
	}
	s, err := b.getOrDiscoverSession(p.SessionID)
	if err != nil {
		return nil, err
	}
	var mode string
	if p.PermissionMode != "" {
		mode = normalizeCursorACPMode(p.PermissionMode)
		if !cursorACPPermissionModes.Has(mode) {
			return nil, &rpc.Error{Code: "unsupported", Message: "unsupported permission mode: " + p.PermissionMode}
		}
	}
	reqModel := normalizeCursorACPModelParam(p.Model)
	reqEffort := strings.TrimSpace(p.Effort)
	wantModelOrEffort := reqModel != "" || reqEffort != ""
	if wantModelOrEffort {
		if err := b.ensureLoaded(ctx, s); err != nil {
			return nil, mapCursorACPError(err)
		}
	}
	if mode != "" {
		if err := b.applySessionMode(ctx, s, mode); err != nil {
			return nil, mapCursorACPError(err)
		}
	}
	if wantModelOrEffort {
		if err := b.applySessionModelAndEffort(ctx, s, reqModel, reqEffort); err != nil {
			return nil, mapCursorACPError(err)
		}
		s.mu.Lock()
		s.persistStateLocked()
		s.mu.Unlock()
	}
	b.refresh(true)
	s.mu.Lock()
	res := agentjson.Object{
		"ok":              true,
		"applied":         "now",
		"changed":         true,
		"permission_mode": cmp.Or(s.mode, proto.ModeDefault),
		"model":           s.model,
		"effort":          s.effort,
	}
	s.mu.Unlock()
	return res, nil
}

func (b *cursorACPBridge) handleHistory(_ context.Context, params json.RawMessage) (any, error) {
	var p struct {
		Since  string `json:"since"`
		Until  string `json:"until"`
		Cursor string `json:"cursor"`
		Limit  int    `json:"limit"`
	}
	_ = json.Unmarshal(params, &p)
	now := time.Now().UTC()
	var since, until time.Time
	if s := strings.TrimSpace(p.Since); s != "" {
		t, err := parseCursorACPTime(s)
		if err != nil {
			return nil, &rpc.Error{Code: "invalid_params", Message: "invalid since: " + err.Error()}
		}
		since = t
	}
	if u := strings.TrimSpace(p.Until); u != "" {
		t, err := parseCursorACPTime(u)
		if err != nil {
			return nil, &rpc.Error{Code: "invalid_params", Message: "invalid until: " + err.Error()}
		}
		until = t
	}
	limit := p.Limit
	if limit <= 0 {
		limit = 200
	}
	if limit > 500 {
		limit = 500
	}
	var afterNano int64
	var afterID string
	hasAfter := false
	if cur := strings.TrimSpace(p.Cursor); cur != "" {
		if nsStr, id, ok := strings.Cut(cur, "|"); ok {
			if ns, err := strconv.ParseInt(nsStr, 10, 64); err == nil {
				afterNano, afterID, hasAfter = ns, id, true
			}
		}
	}

	disk := scanCursorACPSessions(b.home)
	rows := make([]agentjson.Object, 0, min(len(disk), limit))
	var lastNano int64
	var lastID string
	more := false
	for _, rec := range disk {
		if !since.IsZero() && rec.Modified.Before(since) {
			continue
		}
		if !until.IsZero() && !rec.Modified.Before(until) {
			continue
		}
		recNano := rec.Modified.UnixNano()
		if hasAfter && (recNano > afterNano || (recNano == afterNano && rec.ID <= afterID)) {
			continue
		}
		if len(rows) >= limit {
			more = true
			break
		}
		title := rec.Title
		if title == "" {
			title = filepath.Base(rec.Cwd)
		}
		rows = append(rows, agentjson.Object{
			"session_id":  rec.ID,
			"agent":       cursorAgent,
			"agent_label": "Cursor",
			"cwd":         rec.Cwd,
			"title":       title,
			"status":      cursorACPDiskStatus(rec.Modified, now),
			"updated_at":  rec.Modified.UTC().Format(time.RFC3339),
		})
		lastNano, lastID = recNano, rec.ID
	}
	nextCursor := ""
	if more && lastID != "" {
		nextCursor = strconv.FormatInt(lastNano, 10) + "|" + lastID
	}
	return agentjson.Object{
		"rows":        rows,
		"next_cursor": nextCursor,
		"complete":    !more,
	}, nil
}

func parseCursorACPTime(raw string) (time.Time, error) {
	if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return t.UTC(), nil
	}
	t, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return time.Time{}, err
	}
	return t.UTC(), nil
}

func (b *cursorACPBridge) getOrDiscoverSession(id string) (*cursorACPSession, error) {
	b.mu.Lock()
	if s := b.sessions[id]; s != nil {
		b.mu.Unlock()
		return s, nil
	}
	b.mu.Unlock()

	uuid, ok := cursorACPUUIDFromID(id)
	if !ok {
		return nil, &rpc.Error{Code: codeNotFound, Message: "unknown cursor ACP session: " + id}
	}
	dir := filepath.Join(cursorACPSessionsRoot(b.home), uuid)
	rec, ok := readCursorACPDiskSession(dir, uuid)
	if !ok {
		return nil, &rpc.Error{Code: codeNotFound, Message: "cursor ACP session not found: " + id}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if s := b.sessions[rec.ID]; s != nil {
		return s, nil
	}
	st := readCursorACPState(rec.Dir)
	s := &cursorACPSession{
		id:        rec.ID,
		uuid:      rec.UUID,
		cwd:       rec.Cwd,
		title:     rec.Title,
		dir:       rec.Dir,
		storeDB:   rec.StoreDB,
		mode:      st.PermissionMode,
		model:     st.Model,
		effort:    st.Effort,
		status:    cursorACPDiskStatus(rec.Modified, time.Now().UTC()),
		updatedAt: rec.Modified,
		toolCalls: make(map[string]*cursorACPToolCall),
	}
	b.sessions[rec.ID] = s
	return s, nil
}

func (b *cursorACPBridge) ensureLoaded(ctx context.Context, s *cursorACPSession) error {
	s.opMu.Lock()
	defer s.opMu.Unlock()

	s.mu.Lock()
	if s.proc != nil && s.proc.Alive() {
		s.mu.Unlock()
		return nil
	}
	cwd := s.cwd
	model := s.model
	effort := s.effort
	modelGen := s.modelGen
	uuid := s.uuid
	dir := s.dir
	storeDB := s.storeDB
	desiredMode := s.mode
	modeGen := s.modeGen
	s.mu.Unlock()

	// Cross-process guard 1: check whether an external process already has store.db open.
	if storeDB != "" {
		if extPID, open := checkCursorACPExternalOpen(storeDB, 0); open {
			return &rpc.Error{
				Code:    codeCursorACPOpenElsewhere,
				Message: fmt.Sprintf("Cursor ACP session %s is already open in another process (pid %d)", s.id, extPID),
			}
		}
	}
	// Cross-process guard 2: acquire exclusive non-blocking flock on .persona-acp.lock.
	lock, err := acquireCursorACPSessionLock(dir)
	if err != nil {
		return &rpc.Error{
			Code:    codeCursorACPOpenElsewhere,
			Message: fmt.Sprintf("Cursor ACP session %s is already open in another Persona process", s.id),
		}
	}

	proc, _, err := startCursorACPProc(
		ctx,
		cwd,
		model,
		b.version,
		b.extraProcEnv(s.id),
		func(method string, raw json.RawMessage) { b.handleACPNotify(s, method, raw) },
		func(rctx context.Context, method string, raw json.RawMessage) (any, *acpRPCError) {
			return b.handleACPRequest(rctx, s, method, raw)
		},
		func(exitErr error) { b.onProcExit(s, exitErr) },
	)
	if err != nil {
		lock.Release()
		return err
	}

	// Prepare replay state: suppress live notifications while session/load replays history.
	s.mu.Lock()
	s.proc = proc
	s.lock = lock
	s.loading = true
	s.items = nil
	s.nextSeq = 0
	s.curUser.Reset()
	s.curThought.Reset()
	s.curText.Reset()
	s.toolCalls = make(map[string]*cursorACPToolCall)
	s.closedExplicitly = false
	s.stopping = false
	s.mu.Unlock()
	b.publishSessionPIDs()

	var loadRes acpSessionLoadResult
	loadCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
	err = proc.Call(loadCtx, "session/load", agentjson.Object{
		"sessionId":  uuid,
		"cwd":        cwd,
		"mcpServers": b.buildMCPServers(s.id),
	}, &loadRes)
	cancel()
	if err != nil {
		s.mu.Lock()
		s.loading = false
		if s.proc == proc {
			s.proc = nil
		}
		if s.lock == lock {
			s.lock = nil
		}
		s.mu.Unlock()
		proc.Close()
		lock.Release()
		b.publishSessionPIDs()
		return err
	}

	s.mu.Lock()
	s.flushAllLocked(false)
	s.loading = false
	s.loaded = true
	s.historyGen++
	loadedACPMode := ""
	if loadRes.Modes != nil {
		loadedACPMode = strings.TrimSpace(loadRes.Modes.CurrentModeID)
	}
	s.applySessionMetadataLocked(loadRes.Modes, loadRes.Models, loadRes.ConfigOptions)
	if s.acpMode == "" {
		s.acpMode = cmp.Or(loadedACPMode, "agent")
	}
	if s.modeGen != modeGen && s.mode != "" {
		// A mode change landed while session/load was in flight; preserve the newer mode.
		desiredMode = s.mode
	} else if desiredMode != "" {
		s.mode = desiredMode
	} else if s.mode == "" {
		s.mode = proto.ModeDefault
	}
	if s.modelGen != modelGen {
		// A model/effort change landed while session/load was in flight; preserve the newer values.
		model = s.model
		effort = s.effort
	}
	if s.status == proto.StatusOffline {
		s.status = proto.StatusIdle
	}
	s.mu.Unlock()

	// Re-apply ACP's mode (agent vs plan) if Persona's current mode differs from ACP's restored mode.
	_ = b.syncACPMode(ctx, s)
	if model != "" || effort != "" {
		if err := b.applySessionModelAndEffort(ctx, s, model, effort); err != nil {
			b.logf("cursor-acp %s: re-apply model=%q effort=%q after load: %v", s.id, model, effort, err)
			// Truthfully report what Cursor ACP is actually running instead of showing stale values.
			s.mu.Lock()
			s.syncModelFromConfigLocked()
			s.mu.Unlock()
		} else {
			s.mu.Lock()
			s.persistStateLocked()
			s.mu.Unlock()
		}
	}
	b.armIdleTimer(s)
	b.wakeSoon()
	return nil
}

func (s *cursorACPSession) persistStateLocked() {
	if s.dir == "" {
		return
	}
	writeCursorACPState(s.dir, cursorACPState{
		PermissionMode: normalizeCursorACPMode(s.mode),
		Model:          strings.TrimSpace(s.model),
		Effort:         normalizeCursorACPEffort(s.effort),
	})
}

func normalizeCursorACPModelParam(raw string) string {
	m := strings.TrimSpace(raw)
	if strings.EqualFold(m, "default") {
		return ""
	}
	return m
}

func cursorACPCanonicalModel(baseModel, rawThought string, fast, ctx1M bool) string {
	m := strings.TrimSpace(baseModel)
	if m == "" {
		return ""
	}
	if t := strings.ToLower(strings.TrimSpace(rawThought)); t != "" {
		m += "-" + t
	}
	if fast {
		m += "-fast"
	}
	if ctx1M {
		m += "[1m]"
	}
	return m
}

func cursorACPEffortList(vals []acpConfigOptionValue) []string {
	if len(vals) == 0 {
		return nil
	}
	out := make([]string, 0, len(vals))
	for _, v := range vals {
		norm := normalizeCursorACPEffort(v.Value)
		if norm == "" || slices.Contains(out, norm) {
			continue
		}
		out = append(out, norm)
	}
	return out
}

func (s *cursorACPSession) syncModelFromConfigLocked() {
	if s.acpModel == "" {
		return
	}
	ctx1M := strings.EqualFold(s.acpContext, "1m") && len(s.contextValues) > 1
	s.model = cursorACPCanonicalModel(s.acpModel, s.acpThought, s.acpFast, ctx1M)
	s.effort = normalizeCursorACPEffort(s.acpThought)
}

func (s *cursorACPSession) applySessionMetadataLocked(modes *acpModesState, models *acpModelsState, opts []acpConfigOption) {
	if modes != nil && modes.CurrentModeID != "" {
		s.acpMode = strings.TrimSpace(modes.CurrentModeID)
		if s.mode == "" {
			if s.acpMode == "plan" {
				s.mode = proto.ModePlan
			} else {
				s.mode = proto.ModeDefault
			}
		}
	}
	if models != nil {
		if len(models.AvailableModels) > 0 {
			s.availableModels = slices.Clone(models.AvailableModels)
		}
		if models.CurrentModelID != "" {
			if s.model == "" {
				s.model = models.CurrentModelID
			}
			if s.effort == "" {
				if eff := extractBracketedCursorEffort(models.CurrentModelID); eff != "" {
					s.effort = eff
				}
			}
		}
	}
	if len(opts) > 0 {
		// Reset per-model config option metadata so switching models never retains stale option IDs or values.
		s.thoughtConfigID = ""
		s.thoughtValues = nil
		s.acpThought = ""
		s.fastConfigID = ""
		s.acpFast = false
		s.contextConfigID = ""
		s.contextValues = nil
		s.acpContext = ""
	}
	for _, opt := range opts {
		cat := strings.ToLower(strings.TrimSpace(opt.Category))
		id := strings.ToLower(strings.TrimSpace(opt.ID))
		switch {
		case cat == "thought_level" || id == "reasoning_effort" || id == "reasoning" || id == "thinking" || id == "effort" || id == "thought_level":
			s.thoughtConfigID = opt.ID
			s.thoughtValues = slices.Clone(opt.Options)
			s.acpThought = strings.TrimSpace(opt.CurrentValue)
			if opt.CurrentValue != "" && s.effort == "" {
				s.effort = normalizeCursorACPEffort(opt.CurrentValue)
			}
		case cat == "model" || id == "model":
			s.modelConfigID = opt.ID
			s.modelValues = slices.Clone(opt.Options)
			s.acpModel = strings.TrimSpace(opt.CurrentValue)
			if opt.CurrentValue != "" && s.model == "" {
				s.model = opt.CurrentValue
			}
		case id == "fast":
			s.fastConfigID = opt.ID
			s.acpFast = strings.EqualFold(strings.TrimSpace(opt.CurrentValue), "true")
		case id == "context":
			s.contextConfigID = opt.ID
			s.contextValues = slices.Clone(opt.Options)
			s.acpContext = strings.TrimSpace(opt.CurrentValue)
		}
	}
	if s.acpModel != "" && s.model == "" {
		s.syncModelFromConfigLocked()
	}
}

func normalizeCursorACPEffort(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "extra-high", "extra_high", "xhigh":
		return "xhigh"
	default:
		return strings.ToLower(strings.TrimSpace(raw))
	}
}

func extractBracketedCursorEffort(modelID string) string {
	i := strings.IndexByte(modelID, '[')
	j := strings.LastIndexByte(modelID, ']')
	if i < 0 || j <= i {
		return ""
	}
	for _, part := range strings.Split(modelID[i+1:j], ",") {
		k, v, ok := strings.Cut(part, "=")
		if !ok {
			continue
		}
		switch strings.ToLower(strings.TrimSpace(k)) {
		case "reasoning_effort", "reasoning", "effort", "thought_level":
			if norm := normalizeCursorACPEffort(v); norm != "" {
				return norm
			}
		}
	}
	return ""
}

func matchCursorACPEffortOption(effort string, vals []acpConfigOptionValue) (string, bool) {
	want := strings.ToLower(strings.TrimSpace(effort))
	if want == "" {
		return "", false
	}
	if len(vals) == 0 {
		return want, true
	}
	candidates := []string{want}
	switch want {
	case "xhigh":
		candidates = append(candidates, "extra-high", "extra_high", "max")
	case "extra-high", "extra_high":
		candidates = append(candidates, "xhigh", "max")
	case "max":
		candidates = append(candidates, "xhigh", "extra-high")
	}
	for _, c := range candidates {
		for _, v := range vals {
			if strings.EqualFold(v.Value, c) || strings.EqualFold(v.Name, c) {
				return v.Value, true
			}
		}
	}
	return "", false
}

func resolveParameterizedCursorModel(reqModel, reqEffort string, vals []acpConfigOptionValue) (baseModel, effort string, wantFast, want1M bool) {
	effort = normalizeCursorACPEffort(reqEffort)
	raw := strings.TrimSpace(reqModel)
	if raw == "" {
		return "", effort, false, false
	}
	if strings.HasSuffix(strings.ToLower(raw), "[1m]") {
		want1M = true
		raw = strings.TrimSpace(raw[:len(raw)-4])
	}
	findExact := func(cand string) (string, bool) {
		for _, v := range vals {
			if strings.EqualFold(v.Value, cand) {
				return v.Value, true
			}
		}
		return "", false
	}
	if exact, ok := findExact(raw); ok {
		return exact, effort, false, want1M
	}
	// Strip optional "-fast" suffix (e.g. "gpt-6.2-sol-low-fast", "composer-2.5-fast").
	trimmed := raw
	if strings.HasSuffix(strings.ToLower(trimmed), "-fast") {
		wantFast = true
		trimmed = trimmed[:len(trimmed)-5]
		if exact, ok := findExact(trimmed); ok {
			return exact, effort, true, want1M
		}
	}
	// Strip known effort suffixes (ordered longest first so "-extra-high" wins over "-high").
	suffixes := []struct {
		sfx string
		eff string
	}{
		{"-extra-high", "xhigh"},
		{"-extra_high", "xhigh"},
		{"-minimal", "minimal"},
		{"-medium", "medium"},
		{"-xhigh", "xhigh"},
		{"-high", "high"},
		{"-none", "none"},
		{"-low", "low"},
		{"-max", "max"},
	}
	low := strings.ToLower(trimmed)
	for _, s := range suffixes {
		if strings.HasSuffix(low, s.sfx) {
			prefix := trimmed[:len(trimmed)-len(s.sfx)]
			if exact, ok := findExact(prefix); ok {
				if effort == "" {
					effort = s.eff
				}
				return exact, effort, wantFast, want1M
			}
		}
	}
	// Fallback: strip bracketed variant suffix if caller passed an ACP bracketed ID.
	if i := strings.IndexByte(trimmed, '['); i > 0 {
		if exact, ok := findExact(trimmed[:i]); ok {
			if effort == "" {
				effort = extractBracketedCursorEffort(trimmed)
			}
			return exact, effort, wantFast, want1M
		}
	}
	return "", effort, wantFast, want1M
}

func (b *cursorACPBridge) setConfigOption(ctx context.Context, s *cursorACPSession, proc *cursorACPProc, uuid, configID, value string) error {
	cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	var res struct {
		ConfigOptions []acpConfigOption `json:"configOptions"`
	}
	err := proc.Call(cctx, "session/set_config_option", agentjson.Object{
		"sessionId": uuid,
		"configId":  configID,
		"value":     value,
	}, &res)
	cancel()
	if err == nil && len(res.ConfigOptions) > 0 {
		s.mu.Lock()
		s.applySessionMetadataLocked(nil, nil, res.ConfigOptions)
		s.mu.Unlock()
	}
	return err
}

func (b *cursorACPBridge) applySessionModelAndEffort(ctx context.Context, s *cursorACPSession, reqModel, reqEffort string) error {
	reqModel = normalizeCursorACPModelParam(reqModel)
	reqEffort = strings.TrimSpace(reqEffort)
	if reqModel == "" && reqEffort == "" {
		return nil
	}

	s.mu.Lock()
	proc := s.proc
	uuid := s.uuid
	modelConfigID := s.modelConfigID
	modelValues := slices.Clone(s.modelValues)
	s.mu.Unlock()

	// Parameterized ACP mode (real cursor-agent acp with _meta.parameterizedModelPicker=true):
	// set base model via `session/set_config_option(model)`, then apply the model's thought_level,
	// fast, and context options from the returned configOptions.
	if proc != nil && proc.Alive() && modelConfigID != "" && len(modelValues) > 0 {
		baseModel, eff, wantFast, want1M := resolveParameterizedCursorModel(reqModel, reqEffort, modelValues)
		usedParamModel := reqModel == ""
		if reqModel != "" && baseModel != "" {
			if err := b.setConfigOption(ctx, s, proc, uuid, modelConfigID, baseModel); err != nil {
				return err
			}
			usedParamModel = true
		} else if reqModel != "" {
			// Model wasn't in parameterized modelValues; fall back to session/set_model.
			if err := b.applySessionModel(ctx, s, reqModel); err != nil {
				return err
			}
		}
		s.mu.Lock()
		thoughtID := s.thoughtConfigID
		thoughtVals := slices.Clone(s.thoughtValues)
		fastID := s.fastConfigID
		curFast := s.acpFast
		ctxID := s.contextConfigID
		ctxVals := slices.Clone(s.contextValues)
		curContext := s.acpContext
		activeModel := cmp.Or(baseModel, s.acpModel, reqModel)
		s.mu.Unlock()

		if eff != "" {
			if thoughtID == "" {
				if usedParamModel && reqModel != "" {
					s.mu.Lock()
					s.syncModelFromConfigLocked()
					s.modelGen++
					s.rev++
					s.mu.Unlock()
				}
				return &rpc.Error{
					Code:    "unsupported",
					Message: fmt.Sprintf("model %s does not support effort selection", activeModel),
				}
			}
			matched, ok := matchCursorACPEffortOption(eff, thoughtVals)
			if !ok {
				if usedParamModel && reqModel != "" {
					s.mu.Lock()
					s.syncModelFromConfigLocked()
					s.modelGen++
					s.rev++
					s.mu.Unlock()
				}
				return &rpc.Error{
					Code:    "unsupported",
					Message: fmt.Sprintf("unsupported effort %q for model %s", eff, activeModel),
				}
			}
			if err := b.setConfigOption(ctx, s, proc, uuid, thoughtID, matched); err != nil {
				return err
			}
		}
		if reqModel != "" && fastID != "" && wantFast != curFast {
			val := "false"
			if wantFast {
				val = "true"
			}
			_ = b.setConfigOption(ctx, s, proc, uuid, fastID, val)
		}
		if reqModel != "" && ctxID != "" {
			if want1M && !strings.EqualFold(curContext, "1m") {
				for _, v := range ctxVals {
					if strings.EqualFold(v.Value, "1m") {
						_ = b.setConfigOption(ctx, s, proc, uuid, ctxID, v.Value)
						break
					}
				}
			} else if !want1M && strings.EqualFold(curContext, "1m") {
				for _, v := range ctxVals {
					if !strings.EqualFold(v.Value, "1m") {
						_ = b.setConfigOption(ctx, s, proc, uuid, ctxID, v.Value)
						break
					}
				}
			}
		}

		s.mu.Lock()
		if usedParamModel && s.acpModel != "" {
			// Derive canonical s.model & s.effort directly from ACP's authoritative ConfigOptions
			// so App display, persisted state, and respawn --model always match Cursor's real runtime state.
			s.syncModelFromConfigLocked()
		} else {
			if reqModel != "" {
				s.model = reqModel
			}
			if eff != "" {
				s.effort = normalizeCursorACPEffort(eff)
			}
		}
		s.modelGen++
		s.rev++
		s.mu.Unlock()
		return nil
	}

	// Legacy / non-parameterized ACP fallback (including variant-mode servers and simple fake servers).
	if reqModel != "" {
		if err := b.applySessionModel(ctx, s, reqModel); err != nil {
			return err
		}
	}
	if reqEffort != "" {
		if err := b.applySessionEffort(ctx, s, reqEffort); err != nil {
			return err
		}
	}
	s.mu.Lock()
	s.modelGen++
	s.mu.Unlock()
	return nil
}

func cursorACPModeID(mode string) string {
	if normalizeCursorACPMode(mode) == proto.ModePlan {
		return "plan"
	}
	return "agent"
}

func (b *cursorACPBridge) syncACPMode(ctx context.Context, s *cursorACPSession) error {
	s.mu.Lock()
	proc := s.proc
	uuid := s.uuid
	prevACPMode := s.acpMode
	wantACPMode := cursorACPModeID(s.mode)
	s.mu.Unlock()
	if proc == nil || !proc.Alive() || prevACPMode == wantACPMode {
		return nil
	}
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	err := proc.Call(cctx, "session/set_mode", agentjson.Object{
		"sessionId": uuid,
		"modeId":    wantACPMode,
	}, nil)
	cancel()
	if err != nil {
		return err
	}
	s.mu.Lock()
	if s.proc == proc {
		s.acpMode = wantACPMode
	}
	s.mu.Unlock()
	return nil
}

func (b *cursorACPBridge) applySessionMode(ctx context.Context, s *cursorACPSession, mode string) error {
	mode = normalizeCursorACPMode(mode)
	acpMode := cursorACPModeID(mode)
	s.mu.Lock()
	proc := s.proc
	uuid := s.uuid
	prevACPMode := s.acpMode
	s.mode = mode
	s.modeGen++
	s.rev++
	s.persistStateLocked()
	var toApprove []*cursorACPPendingPerm
	for _, p := range s.pendingPerms {
		if cursorACPAutoApprove(mode, p.toolName, p.toolInput, p.cwd, b.home) {
			toApprove = append(toApprove, p)
		}
	}
	s.mu.Unlock()

	for _, p := range toApprove {
		p.approve()
	}

	// Only call ACP session/set_mode when the ACP mode ("agent" vs "plan") actually changes.
	// default, acceptEdits, and bypassPermissions all run in ACP "agent" mode, so skipping the
	// redundant RPC avoids deadlocking or timing out while cursor-agent acp is mid-turn.
	if proc != nil && proc.Alive() && prevACPMode != acpMode {
		cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		err := proc.Call(cctx, "session/set_mode", agentjson.Object{
			"sessionId": uuid,
			"modeId":    acpMode,
		}, nil)
		cancel()
		if err != nil {
			return err
		}
		s.mu.Lock()
		if s.proc == proc {
			s.acpMode = acpMode
		}
		s.mu.Unlock()
	}
	return nil
}

func (b *cursorACPBridge) applySessionModel(ctx context.Context, s *cursorACPSession, model string) error {
	s.mu.Lock()
	proc := s.proc
	uuid := s.uuid
	s.mu.Unlock()
	if proc != nil && proc.Alive() {
		cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		err := proc.Call(cctx, "session/set_model", agentjson.Object{
			"sessionId": uuid,
			"modelId":   model,
		}, nil)
		cancel()
		if err != nil {
			return err
		}
	}
	s.mu.Lock()
	s.model = model
	s.rev++
	s.mu.Unlock()
	return nil
}

func (b *cursorACPBridge) applySessionEffort(ctx context.Context, s *cursorACPSession, effort string) error {
	norm := normalizeCursorACPEffort(effort)
	s.mu.Lock()
	proc := s.proc
	uuid := s.uuid
	configID := s.thoughtConfigID
	vals := slices.Clone(s.thoughtValues)
	s.effort = norm
	s.rev++
	s.mu.Unlock()
	if proc == nil || !proc.Alive() || configID == "" {
		return nil
	}
	val, ok := matchCursorACPEffortOption(norm, vals)
	if !ok {
		return nil
	}
	return b.setConfigOption(ctx, s, proc, uuid, configID, val)
}

func (b *cursorACPBridge) enqueuePrompt(s *cursorACPSession, text string, images []proto.Image) (queued bool, err error) {
	s.mu.Lock()
	if s.busy {
		s.queued = append(s.queued, cursorACPQueuedPrompt{text: text, images: slices.Clone(images)})
		s.rev++
		s.updatedAt = time.Now().UTC()
		s.mu.Unlock()
		b.refresh(true)
		return true, nil
	}
	s.cancelIdleTimerLocked()
	s.busy = true
	s.status = proto.StatusWorking
	s.updatedAt = time.Now().UTC()
	s.mu.Unlock()

	b.mu.Lock()
	baseCtx := b.ctx
	b.mu.Unlock()
	if baseCtx == nil {
		baseCtx = context.Background()
	}

	go b.runTurnLoop(baseCtx, s, cursorACPQueuedPrompt{text: text, images: slices.Clone(images)})
	return false, nil
}

func (b *cursorACPBridge) runTurnLoop(baseCtx context.Context, s *cursorACPSession, first cursorACPQueuedPrompt) {
	cur := first
	for {
		b.runOnePrompt(baseCtx, s, cur, true)

		// If the user denied a tool call with an explanation, carry that refusal back to the Agent
		// as a follow-up prompt because ACP's reject-once carries no text field.
		for {
			refusal := s.takeRefusals()
			if refusal == "" {
				break
			}
			b.runOnePrompt(baseCtx, s, cursorACPQueuedPrompt{text: prompts.RenderRefused(refusal)}, false)
		}

		// Drain any queued user message before returning to idle.
		s.mu.Lock()
		if len(s.queued) > 0 {
			cur = s.queued[0]
			s.queued = s.queued[1:]
			s.rev++
			s.updatedAt = time.Now().UTC()
			s.mu.Unlock()
			b.refresh(true)
			continue
		}
		s.busy = false
		if s.status == proto.StatusWorking {
			s.status = proto.StatusDone
		}
		s.updatedAt = time.Now().UTC()
		s.mu.Unlock()
		b.armIdleTimer(s)
		b.refresh(true)
		return
	}
}

func classifyCursorACPTurnError(err error) (text, kind, code string, cause proto.StopCause) {
	text = strings.TrimSpace(err.Error())
	if text == "" {
		text = "Cursor ACP prompt failed"
	}
	lower := strings.ToLower(text)
	if errors.Is(err, errCursorACPAuthRequired) ||
		strings.Contains(lower, "authentication required") ||
		strings.Contains(lower, "cursor-agent login") ||
		strings.Contains(lower, "not authenticated") {
		return "Cursor CLI is not signed in. Run `cursor-agent login` on this machine and try again.", proto.TurnErrorUser, proto.TurnErrorNotLoggedIn, proto.StopUnknown
	}
	if assistantwire.UsageLimitText(text) ||
		strings.Contains(lower, "usage limit") || strings.Contains(lower, "usage_limit") ||
		strings.Contains(lower, "rate limit") || strings.Contains(lower, "rate_limit") ||
		strings.Contains(lower, "too many requests") || strings.Contains(lower, "429") ||
		strings.Contains(lower, "quota_exhausted") || strings.Contains(lower, "insufficient_quota") {
		return text, proto.TurnErrorUsageLimit, proto.TurnErrorRateLimited, proto.StopUsageLimit
	}
	switch cliKind, _ := proto.CLIErrorKind(text); cliKind {
	case proto.CLIErrorQuota:
		return text, proto.TurnErrorUsageLimit, proto.TurnErrorRateLimited, proto.StopUsageLimit
	case proto.CLIErrorSignedOut:
		return text, proto.TurnErrorUser, proto.TurnErrorNotLoggedIn, proto.StopUnknown
	}
	if code := assistantwire.ClassifyUserTurnErrorCode(text); code != "" {
		return text, proto.TurnErrorUser, code, proto.StopUnknown
	}
	switch {
	default:
		return text, proto.TurnErrorTransient, "", proto.StopTransientError
	}
}

func (s *cursorACPSession) recordTurnErrorLocked(err error, didWork bool) proto.Item {
	errText, errKind, errCode, cause := classifyCursorACPTurnError(err)
	errItem := s.appendItemLocked(proto.Item{
		Role:    "assistant",
		Kind:    "text",
		Text:    errText,
		IsError: true,
	})
	s.lastText = errText
	s.turnError = errText
	s.turnErrorKind = errKind
	s.turnErrorCode = errCode
	s.turnErrorAfterWork = didWork
	s.stopCause = cause
	s.status = proto.StatusIdle
	return errItem
}

var errCursorACPProcUnavailable = errors.New("cursor ACP process unavailable before session/prompt")

func (b *cursorACPBridge) settlePromptWithoutProc(baseCtx context.Context, s *cursorACPSession) {
	s.mu.Lock()
	canceled := s.closedExplicitly || s.stopping || baseCtx.Err() != nil
	var errItems []proto.Item
	if canceled {
		if s.status != proto.StatusOffline {
			s.status = proto.StatusIdle
		}
		s.stopCause = proto.StopUser
		s.turnErrorKind = proto.TurnErrorStopped
	} else {
		errItems = []proto.Item{s.recordTurnErrorLocked(errCursorACPProcUnavailable, false)}
	}
	s.rev++
	s.updatedAt = time.Now().UTC()
	history := s.historyTokenLocked()
	s.mu.Unlock()

	if canceled {
		b.logf("cursor-acp %s: skipping session/prompt: session closed or canceled", s.id)
		b.pushDelta(s.id, "")
		return
	}
	b.logf("cursor-acp %s: session/prompt: %v", s.id, errCursorACPProcUnavailable)
	b.pushItems(s.id, errItems, history)
	b.pushDelta(s.id, "")
	b.refresh(true)
}

func (b *cursorACPBridge) runOnePrompt(baseCtx context.Context, s *cursorACPSession, msg cursorACPQueuedPrompt, appendUserItem bool) {
	s.mu.Lock()
	alreadyClosed := s.closedExplicitly || s.stopping || baseCtx.Err() != nil
	s.mu.Unlock()
	if alreadyClosed {
		b.settlePromptWithoutProc(baseCtx, s)
		return
	}
	if err := b.ensureLoaded(baseCtx, s); err != nil {
		b.logf("cursor-acp %s: ensureLoaded failed: %v", s.id, err)
		s.mu.Lock()
		it := s.recordTurnErrorLocked(err, false)
		s.rev++
		s.updatedAt = time.Now().UTC()
		history := s.historyTokenLocked()
		s.mu.Unlock()
		b.pushItems(s.id, []proto.Item{it}, history)
		b.refresh(true)
		return
	}

	if appendUserItem && (strings.TrimSpace(msg.text) != "" || len(msg.images) > 0) {
		var appended []proto.Item
		var toPersist []*proto.Image
		s.mu.Lock()
		if strings.TrimSpace(msg.text) != "" {
			appended = append(appended, s.appendItemLocked(proto.Item{
				Role: "user",
				Kind: "text",
				Text: msg.text,
			}))
		}
		for _, img := range msg.images {
			if img.Data == "" {
				continue
			}
			mime := cmp.Or(strings.TrimSpace(img.Mime), "image/png")
			full := &proto.Image{Mime: mime, Data: img.Data}
			it := s.appendItemLocked(proto.Item{
				Role:  "user",
				Kind:  proto.KindImage,
				Image: full.Placeholder(),
			})
			if s.images == nil {
				s.images = make(map[string]*proto.Image)
			}
			s.images[it.ID] = full
			toPersist = append(toPersist, full)
			appended = append(appended, it)
		}
		history := s.historyTokenLocked()
		s.updatedAt = time.Now().UTC()
		s.mu.Unlock()
		for _, full := range toPersist {
			b.saveSessionImage(s, full)
		}
		if len(appended) > 0 {
			b.pushItems(s.id, appended, history)
		}
	}

	blocks := make([]agentjson.Object, 0, 1+len(msg.images))
	if strings.TrimSpace(msg.text) != "" {
		blocks = append(blocks, agentjson.Object{
			"type": "text",
			"text": msg.text,
		})
	}
	for _, img := range msg.images {
		if img.Data == "" {
			continue
		}
		mime := cmp.Or(strings.TrimSpace(img.Mime), "image/png")
		blocks = append(blocks, agentjson.Object{
			"type":     "image",
			"data":     img.Data,
			"mimeType": mime,
		})
	}
	if len(blocks) == 0 {
		return
	}

	s.mu.Lock()
	proc := s.proc
	uuid := s.uuid
	if s.closedExplicitly || s.stopping || baseCtx.Err() != nil || proc == nil {
		s.mu.Unlock()
		b.settlePromptWithoutProc(baseCtx, s)
		return
	}
	turnCtx, cancel := context.WithCancel(baseCtx)
	turnDone := make(chan struct{})
	s.turnCtx = turnCtx
	s.turnCancel = cancel
	s.turnDone = turnDone
	s.turnError = ""
	s.turnErrorKind = ""
	s.turnErrorCode = ""
	s.turnErrorAfterWork = false
	s.stopCause = proto.StopUnknown
	startItemsLen := len(s.items)
	s.status = proto.StatusWorking
	s.mu.Unlock()
	b.refresh(false)

	var res acpPromptResult
	err := proc.Call(turnCtx, "session/prompt", agentjson.Object{
		"sessionId": uuid,
		"prompt":    blocks,
	}, &res)
	close(turnDone)
	cancel()

	s.mu.Lock()
	s.turnCtx = nil
	s.turnCancel = nil
	s.turnDone = nil
	flushed := s.flushAllLocked(false)
	didWork := len(s.items) > startItemsLen
	if err != nil {
		if errors.Is(err, context.Canceled) || s.closedExplicitly || s.stopping {
			if s.status != proto.StatusOffline {
				s.status = proto.StatusIdle
			}
			s.stopCause = proto.StopUser
			s.turnErrorKind = proto.TurnErrorStopped
		} else {
			b.logf("cursor-acp %s: session/prompt: %v", s.id, err)
			flushed = append(flushed, s.recordTurnErrorLocked(err, didWork))
		}
		s.rev++
	} else if res.StopReason == "cancelled" {
		s.status = proto.StatusIdle
		s.stopCause = proto.StopUser
		s.turnErrorKind = proto.TurnErrorStopped
		s.rev++
	} else {
		s.turnError = ""
		s.turnErrorKind = ""
		s.turnErrorCode = ""
		s.turnErrorAfterWork = false
		s.stopCause = proto.StopUnknown
	}
	history := s.historyTokenLocked()
	s.updatedAt = time.Now().UTC()
	s.mu.Unlock()

	if len(flushed) > 0 {
		b.pushItems(s.id, flushed, history)
	}
	// Always clear live streaming delta when the prompt turn ends so clients never
	// retain stale text or a stuck "Generating…" indicator after the reply is finalized.
	b.pushDelta(s.id, "")
}

func (b *cursorACPBridge) handleACPNotify(s *cursorACPSession, method string, raw json.RawMessage) {
	if method != "session/update" {
		return
	}
	var p acpSessionUpdateParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return
	}
	u := p.Update

	var toPush []proto.Item
	var toUpdate []proto.Item
	var toPersist []*proto.Image
	var deltaText string
	var sendDelta bool
	var clearDelta bool
	var history string
	var needRefresh bool

	s.mu.Lock()
	loading := s.loading
	hadText := s.curText.Len() > 0
	switch u.SessionUpdate {
	case "available_commands_update":
		// Ignore: skills/slash-commands advertisement must not enter the message timeline.
	case "user_message_chunk":
		if loading {
			if txt := extractACPChunkText(u.Content); txt != "" {
				toPush = append(toPush, s.flushNonUserLocked()...)
				s.curUser.WriteString(txt)
			}
			if imgs := extractACPChunkImages(u.Content); len(imgs) > 0 {
				toPush = append(toPush, s.flushAllLocked(false)...)
				for _, img := range imgs {
					full := &proto.Image{Mime: cmp.Or(strings.TrimSpace(img.Mime), "image/png"), Data: img.Data}
					it := s.appendItemLocked(proto.Item{
						Role:  "user",
						Kind:  proto.KindImage,
						Image: full.Placeholder(),
					})
					if s.images == nil {
						s.images = make(map[string]*proto.Image)
					}
					s.images[it.ID] = full
					toPersist = append(toPersist, full)
					toPush = append(toPush, it)
				}
			}
		}
	case "agent_thought_chunk":
		if txt := extractACPChunkText(u.Content); txt != "" {
			toPush = append(toPush, s.flushExceptThoughtLocked()...)
			s.curThought.WriteString(txt)
		}
	case "agent_message_chunk":
		if txt := extractACPChunkText(u.Content); txt != "" {
			toPush = append(toPush, s.flushExceptTextLocked()...)
			s.curText.WriteString(txt)
			if !loading {
				// Persona's session.delta protocol expects full cumulative text of the
				// in-flight assistant message, not a single incremental chunk.
				deltaText = s.curText.String()
				sendDelta = true
			}
		}
		if imgs := extractACPChunkImages(u.Content); len(imgs) > 0 {
			toPush = append(toPush, s.flushAllLocked(false)...)
			for _, img := range imgs {
				full := &proto.Image{Mime: cmp.Or(strings.TrimSpace(img.Mime), "image/png"), Data: img.Data}
				it := s.appendItemLocked(proto.Item{
					Role:  "assistant",
					Kind:  proto.KindImage,
					Image: full.Placeholder(),
				})
				if s.images == nil {
					s.images = make(map[string]*proto.Image)
				}
				s.images[it.ID] = full
				toPersist = append(toPersist, full)
				toPush = append(toPush, it)
			}
		}
	case "tool_call":
		tc := s.upsertToolCallLocked(u)
		status := strings.ToLower(strings.TrimSpace(u.Status))
		incoming := acpPermissionToolCall{
			ToolCallID: u.ToolCallID,
			Title:      u.Title,
			Kind:       u.Kind,
			Status:     u.Status,
			RawInput:   u.RawInput,
			Locations:  u.Locations,
		}
		forceAppend := loading || (status != "" && status != "pending")
		flushed, it, updated, appended := s.syncToolCallItemLocked(tc, incoming, forceAppend)
		if len(flushed) > 0 {
			toPush = append(toPush, flushed...)
		}
		if appended {
			toPush = append(toPush, it)
		}
		if updated {
			toUpdate = append(toUpdate, it)
		}
	case "tool_call_update":
		tc := s.upsertToolCallLocked(u)
		status := strings.ToLower(strings.TrimSpace(u.Status))
		incoming := acpPermissionToolCall{
			ToolCallID: u.ToolCallID,
			Title:      u.Title,
			Kind:       u.Kind,
			Status:     u.Status,
			RawInput:   u.RawInput,
			Locations:  u.Locations,
		}
		forceAppend := status == "in_progress" || status == "completed" || status == "failed"
		flushed, it, updated, appended := s.syncToolCallItemLocked(tc, incoming, forceAppend)
		if len(flushed) > 0 {
			toPush = append(toPush, flushed...)
		}
		if appended {
			toPush = append(toPush, it)
		}
		if updated {
			toUpdate = append(toUpdate, it)
		}
		if status == "completed" || status == "failed" {
			toPush = append(toPush, s.flushAllLocked(false)...)
			outText := extractACPToolResultText(u.RawOutput, u.Content)
			resItem := s.appendItemLocked(proto.Item{
				Role:      "user",
				Kind:      "tool_result",
				ToolUseID: cleanCursorACPToolCallID(u.ToolCallID),
				Text:      outText,
				IsError:   status == "failed",
			})
			toPush = append(toPush, resItem)
		}
	case "plan":
		if len(u.Entries) > 0 {
			steps := make([]proto.PlanStep, 0, len(u.Entries))
			done := 0
			current := ""
			for _, e := range u.Entries {
				st := strings.ToLower(strings.TrimSpace(e.Status))
				txt := strings.TrimSpace(e.Content)
				if st == "completed" {
					done++
				} else if st == "in_progress" && current == "" {
					current = txt
				}
				steps = append(steps, proto.PlanStep{
					Text:   txt,
					Status: proto.PlanStepStatus(st),
				})
			}
			s.plan = &proto.PlanInfo{
				Done:    done,
				Total:   len(steps),
				Current: current,
				At:      time.Now().UTC(),
				Items:   steps,
			}
			needRefresh = true
		}
	case "current_mode_update":
		if u.CurrentModeID == "plan" && s.mode != proto.ModeBypass {
			s.mode = proto.ModePlan
			needRefresh = true
		} else if u.CurrentModeID == "agent" && s.mode == proto.ModePlan {
			s.mode = proto.ModeDefault
			needRefresh = true
		}
	case "session_info_update":
		if title := strings.TrimSpace(u.Title); title != "" && title != s.title {
			s.title = title
			needRefresh = true
		}
	case "config_option_update":
		if len(u.ConfigOptions) > 0 {
			prevModel, prevEffort := s.model, s.effort
			s.applySessionMetadataLocked(nil, nil, u.ConfigOptions)
			if s.acpModel != "" {
				s.syncModelFromConfigLocked()
			}
			if s.model != prevModel || s.effort != prevEffort {
				s.rev++
				needRefresh = true
			}
		}
	}
	if hadText && s.curText.Len() == 0 && !loading {
		clearDelta = true
	}
	if !loading {
		s.updatedAt = time.Now().UTC()
	}
	history = s.historyTokenLocked()
	s.mu.Unlock()

	for _, full := range toPersist {
		b.saveSessionImage(s, full)
	}

	if loading {
		return
	}
	// Push updated/committed items before clearing the delta so clients transition seamlessly
	// from streaming preview to persisted item without duplicate bubbles.
	for _, it := range toUpdate {
		b.pushItemUpdate(s.id, it, history)
	}
	if len(toPush) > 0 {
		b.pushItems(s.id, toPush, history)
	}
	if clearDelta && !sendDelta {
		b.pushDelta(s.id, "")
	}
	if sendDelta {
		b.pushDelta(s.id, deltaText)
	}
	if needRefresh {
		b.wakeSoon()
	}
}

func cursorACPToolCallKey(toolCallID string) string {
	return cmp.Or(cleanCursorACPToolCallID(toolCallID), toolCallID)
}

func (s *cursorACPSession) upsertToolCallLocked(u acpSessionUpdate) *cursorACPToolCall {
	if s.toolCalls == nil {
		s.toolCalls = make(map[string]*cursorACPToolCall)
	}
	key := cursorACPToolCallKey(u.ToolCallID)
	tc := s.toolCalls[key]
	if tc == nil {
		tc = &cursorACPToolCall{ToolCallID: u.ToolCallID, ItemIndex: -1}
		s.toolCalls[key] = tc
	}
	if strings.TrimSpace(u.Title) != "" && (!cursorACPIsGenericToolTitle(u.Title) || strings.TrimSpace(tc.Title) == "") {
		tc.Title = u.Title
	}
	if u.Kind != "" {
		tc.Kind = u.Kind
	}
	if u.Status != "" {
		tc.Status = u.Status
	}
	if cursorACPHasMeaningfulInput(u.RawInput) {
		tc.RawInput = slices.Clone(u.RawInput)
	} else if len(tc.RawInput) == 0 && len(u.RawInput) > 0 && string(bytes.TrimSpace(u.RawInput)) != "null" && string(bytes.TrimSpace(u.RawInput)) != "{}" {
		tc.RawInput = slices.Clone(u.RawInput)
	}
	if len(u.Locations) > 0 {
		tc.Locations = slices.Clone(u.Locations)
	}
	return tc
}

func (s *cursorACPSession) getToolCallLocked(toolCallID string) *cursorACPToolCall {
	if s.toolCalls == nil {
		return nil
	}
	return s.toolCalls[cursorACPToolCallKey(toolCallID)]
}

func (s *cursorACPSession) lookupToolCallLocked(toolCallID string) *cursorACPToolCall {
	tc := s.getToolCallLocked(toolCallID)
	if tc == nil {
		return nil
	}
	cp := *tc
	cp.RawInput = slices.Clone(tc.RawInput)
	cp.Locations = slices.Clone(tc.Locations)
	return &cp
}

func (s *cursorACPSession) syncToolCallItemLocked(tc *cursorACPToolCall, incoming acpPermissionToolCall, forceAppend bool) (flushed []proto.Item, item proto.Item, updated, appended bool) {
	if tc == nil {
		return nil, proto.Item{}, false, false
	}
	toolName, toolInput, _, _ := cursorACPMapTool(incoming, tc)
	hasInput := cursorACPHasMeaningfulInput(toolInput)

	if tc.ItemIndex >= 0 && tc.ItemIndex < len(s.items) {
		cur := &s.items[tc.ItemIndex]
		nextName := cur.ToolName
		if toolName != "" {
			nextName = toolName
		}
		nextInput := cur.ToolInput
		if hasInput {
			nextInput = slices.Clone(toolInput)
		} else if !cursorACPHasMeaningfulInput(cur.ToolInput) && len(toolInput) > 0 {
			nextInput = slices.Clone(toolInput)
		}
		if nextName != cur.ToolName || !bytes.Equal(cur.ToolInput, nextInput) {
			cur.ToolName = nextName
			cur.ToolInput = nextInput
			s.rev++
			return nil, *cur, true, false
		}
		return nil, proto.Item{}, false, false
	}

	if !forceAppend && !s.loading && !hasInput && cursorACPExpectsToolInput(tc.Kind) {
		return nil, proto.Item{}, false, false
	}
	flushed = s.flushAllLocked(false)
	it := s.appendItemLocked(proto.Item{
		Role:      "assistant",
		Kind:      "tool_use",
		ToolUseID: cleanCursorACPToolCallID(tc.ToolCallID),
		ToolName:  toolName,
		ToolInput: toolInput,
	})
	tc.ItemIndex = len(s.items) - 1
	return flushed, it, false, true
}

func (s *cursorACPSession) appendItemLocked(it proto.Item) proto.Item {
	s.nextSeq++
	it.Seq = s.nextSeq
	if it.ID == "" {
		it.ID = fmt.Sprintf("%d#0", it.Seq)
	}
	if it.TS.IsZero() {
		it.TS = time.Now().UTC()
	}
	s.rev++
	s.items = append(s.items, it)
	if it.Role == "assistant" && it.Kind == "text" && strings.TrimSpace(it.Text) != "" {
		s.lastText = strings.TrimSpace(it.Text)
	}
	return it
}

func (s *cursorACPSession) flushNonUserLocked() []proto.Item {
	var out []proto.Item
	if s.curThought.Len() > 0 {
		out = append(out, s.appendItemLocked(proto.Item{Role: "assistant", Kind: "thinking", Text: s.curThought.String()}))
		s.curThought.Reset()
	}
	if s.curText.Len() > 0 {
		out = append(out, s.appendItemLocked(proto.Item{Role: "assistant", Kind: "text", Text: s.curText.String()}))
		s.curText.Reset()
	}
	return out
}

func (s *cursorACPSession) flushExceptThoughtLocked() []proto.Item {
	var out []proto.Item
	if s.curUser.Len() > 0 {
		out = append(out, s.appendItemLocked(proto.Item{Role: "user", Kind: "text", Text: s.curUser.String()}))
		s.curUser.Reset()
	}
	if s.curText.Len() > 0 {
		out = append(out, s.appendItemLocked(proto.Item{Role: "assistant", Kind: "text", Text: s.curText.String()}))
		s.curText.Reset()
	}
	return out
}

func (s *cursorACPSession) flushExceptTextLocked() []proto.Item {
	var out []proto.Item
	if s.curUser.Len() > 0 {
		out = append(out, s.appendItemLocked(proto.Item{Role: "user", Kind: "text", Text: s.curUser.String()}))
		s.curUser.Reset()
	}
	if s.curThought.Len() > 0 {
		out = append(out, s.appendItemLocked(proto.Item{Role: "assistant", Kind: "thinking", Text: s.curThought.String()}))
		s.curThought.Reset()
	}
	return out
}

func (s *cursorACPSession) flushAllLocked(_ bool) []proto.Item {
	var out []proto.Item
	if s.curUser.Len() > 0 {
		out = append(out, s.appendItemLocked(proto.Item{Role: "user", Kind: "text", Text: s.curUser.String()}))
		s.curUser.Reset()
	}
	if s.curThought.Len() > 0 {
		out = append(out, s.appendItemLocked(proto.Item{Role: "assistant", Kind: "thinking", Text: s.curThought.String()}))
		s.curThought.Reset()
	}
	if s.curText.Len() > 0 {
		out = append(out, s.appendItemLocked(proto.Item{Role: "assistant", Kind: "text", Text: s.curText.String()}))
		s.curText.Reset()
	}
	return out
}

func (s *cursorACPSession) historyTokenLocked() string {
	return fmt.Sprintf("cursor-acp:%s:%d", s.uuid, max(s.historyGen, 1))
}

func (s *cursorACPSession) noteRefusal(reason string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refusals = append(s.refusals, reason)
}

func (s *cursorACPSession) takeRefusals() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.refusals) == 0 {
		return ""
	}
	joined := strings.Join(s.refusals, "\n")
	s.refusals = nil
	return joined
}

func (s *cursorACPSession) cancelIdleTimerLocked() {
	if s.idleTimer != nil {
		s.idleTimer.Stop()
		s.idleTimer = nil
	}
}

func (b *cursorACPBridge) armIdleTimer(s *cursorACPSession) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cancelIdleTimerLocked()
	if s.proc == nil || s.busy || s.activeAsks > 0 {
		return
	}
	timeout := cursorACPIdleTimeout
	if timeout <= 0 {
		return
	}
	s.idleTimer = time.AfterFunc(timeout, func() {
		b.reclaimIfIdle(s)
	})
}

func (b *cursorACPBridge) reclaimIfIdle(s *cursorACPSession) {
	s.opMu.Lock()
	defer s.opMu.Unlock()
	s.mu.Lock()
	if s.proc == nil || s.busy || s.activeAsks > 0 {
		s.mu.Unlock()
		return
	}
	proc := s.proc
	lock := s.lock
	s.proc = nil
	s.lock = nil
	s.acpMode = ""
	s.cancelIdleTimerLocked()
	if s.status == proto.StatusWorking || s.status == proto.StatusBlocked {
		s.status = proto.StatusIdle
	}
	s.mu.Unlock()
	proc.Close()
	lock.Release()
	b.publishSessionPIDs()
	b.wakeSoon()
}

func (s *cursorACPSession) stopWorker() {
	s.opMu.Lock()
	defer s.opMu.Unlock()
	s.mu.Lock()
	proc := s.proc
	lock := s.lock
	cancel := s.turnCancel
	s.proc = nil
	s.lock = nil
	s.acpMode = ""
	s.turnCancel = nil
	s.busy = false
	s.stopping = true
	s.queued = nil
	s.cancelIdleTimerLocked()
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if proc != nil {
		proc.Close()
	}
	if lock != nil {
		lock.Release()
	}
}

func (b *cursorACPBridge) onProcExit(s *cursorACPSession, _ error) {
	s.mu.Lock()
	lock := s.lock
	s.proc = nil
	s.lock = nil
	s.acpMode = ""
	s.cancelIdleTimerLocked()
	var flushed []proto.Item
	if !s.loading {
		flushed = s.flushAllLocked(false)
	}
	history := s.historyTokenLocked()
	wasBusy := s.busy
	if s.busy {
		s.busy = false
	}
	if s.status == proto.StatusWorking || s.status == proto.StatusBlocked {
		s.status = proto.StatusIdle
	}
	s.rev++
	s.mu.Unlock()
	if len(flushed) > 0 {
		b.pushItems(s.id, flushed, history)
	}
	if wasBusy || len(flushed) > 0 {
		b.pushDelta(s.id, "")
	}
	if lock != nil {
		lock.Release()
	}
	b.publishSessionPIDs()
	b.wakeSoon()
}

func (b *cursorACPBridge) resolveNodeInfo() (bin, dir string) {
	if b.nodeInfo != nil {
		bin, dir = b.nodeInfo()
	}
	return strings.TrimSpace(bin), strings.TrimSpace(dir)
}

func (b *cursorACPBridge) extraProcEnv(sessionID string) map[string]string {
	_, dir := b.resolveNodeInfo()
	out := map[string]string{}
	if dir != "" {
		out["PERSONA_HOME"] = dir
	}
	if strings.TrimSpace(sessionID) != "" {
		out["PERSONA_SESSION_ID"] = strings.TrimSpace(sessionID)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func (b *cursorACPBridge) buildMCPServers(sessionID string) []agentjson.Object {
	bin, dir := b.resolveNodeInfo()
	if bin == "" {
		return []agentjson.Object{}
	}
	env := make([]map[string]string, 0, 2)
	if dir != "" {
		env = append(env, map[string]string{"name": "PERSONA_HOME", "value": dir})
	}
	if sid := strings.TrimSpace(sessionID); sid != "" {
		env = append(env, map[string]string{"name": "PERSONA_SESSION_ID", "value": sid})
	}
	return []agentjson.Object{
		{
			"name":    "persona",
			"command": bin,
			"args":    []string{"mcp"},
			"env":     env,
		},
	}
}

func (b *cursorACPBridge) publishSessionPIDs() {
	b.mu.Lock()
	peer := b.peer
	sessions := make([]*cursorACPSession, 0, len(b.sessions))
	for _, s := range b.sessions {
		sessions = append(sessions, s)
	}
	b.mu.Unlock()
	if peer == nil {
		return
	}
	pids := make(map[string]int, len(sessions))
	for _, s := range sessions {
		s.mu.Lock()
		proc := s.proc
		sid := s.id
		s.mu.Unlock()
		if sid != "" && proc != nil && proc.Alive() && proc.pid > 1 {
			pids[sid] = proc.pid
		}
	}
	raw, err := json.Marshal(pids)
	if err != nil {
		return
	}
	key := string(raw)
	b.mu.Lock()
	if key == b.pushedPIDs {
		b.mu.Unlock()
		return
	}
	b.pushedPIDs = key
	b.mu.Unlock()
	_ = peer.Notify("runtime.session_pids", agentjson.Object{"pids": pids})
}

func (b *cursorACPBridge) askPermissionCard(
	ctx context.Context,
	s *cursorACPSession,
	req agentjson.Object,
	cardID, toolName string,
	toolInput json.RawMessage,
	cwd string,
) (proto.Resolution, error) {
	askCtx, cancel := context.WithTimeout(ctx, cursorACPAskTimeout)
	defer cancel()

	var autoApproved atomic.Bool
	pending := &cursorACPPendingPerm{
		cardID:    cardID,
		toolName:  toolName,
		toolInput: toolInput,
		cwd:       cwd,
		approve: func() {
			if autoApproved.CompareAndSwap(false, true) {
				cancel()
			}
		},
	}

	s.mu.Lock()
	if cursorACPAutoApprove(s.mode, toolName, toolInput, cwd, b.home) {
		s.mu.Unlock()
		return proto.Resolution{Allow: proto.Bool(true)}, nil
	}
	if s.pendingPerms == nil {
		s.pendingPerms = make(map[string]*cursorACPPendingPerm)
	}
	s.pendingPerms[cardID] = pending
	s.activeAsks++
	s.cancelIdleTimerLocked()
	s.mu.Unlock()
	b.refresh(true)

	defer func() {
		s.mu.Lock()
		delete(s.pendingPerms, cardID)
		if s.activeAsks > 0 {
			s.activeAsks--
		}
		s.mu.Unlock()
		b.refresh(true)
	}()

	var res proto.Resolution
	err := b.peer.Call(askCtx, "interaction.create", agentjson.Object{"interaction": req}, &res)
	if autoApproved.Load() {
		if err != nil || res.Allow == nil {
			_ = b.peer.Notify("interaction.cancel", agentjson.Object{"id": cardID})
			return proto.Resolution{Allow: proto.Bool(true)}, nil
		}
		return res, nil
	}
	if err != nil {
		return proto.Resolution{Dismiss: true}, err
	}
	return res, nil
}

func (b *cursorACPBridge) askCard(ctx context.Context, s *cursorACPSession, req agentjson.Object) (proto.Resolution, error) {
	s.mu.Lock()
	s.activeAsks++
	s.cancelIdleTimerLocked()
	s.mu.Unlock()
	b.refresh(true)

	defer func() {
		s.mu.Lock()
		if s.activeAsks > 0 {
			s.activeAsks--
		}
		s.mu.Unlock()
		b.refresh(true)
	}()

	askCtx, cancel := context.WithTimeout(ctx, cursorACPAskTimeout)
	defer cancel()

	var res proto.Resolution
	if err := b.peer.Call(askCtx, "interaction.create", agentjson.Object{"interaction": req}, &res); err != nil {
		return proto.Resolution{Dismiss: true}, err
	}
	return res, nil
}

func (b *cursorACPBridge) pushDelta(sessionID, text string) {
	b.mu.Lock()
	peer := b.peer
	b.mu.Unlock()
	if peer == nil {
		return
	}
	_ = peer.Notify("session.delta", agentjson.Object{
		"session_id": sessionID,
		"text":       text,
	})
}

func (b *cursorACPBridge) pushItems(sessionID string, items []proto.Item, history string) {
	if len(items) == 0 {
		return
	}
	b.mu.Lock()
	peer := b.peer
	b.mu.Unlock()
	if peer == nil {
		return
	}
	_ = peer.Notify("session.items", agentjson.Object{
		"session_id": sessionID,
		"items":      items,
		"from_seq":   max(0, items[0].Seq-1),
		"to_seq":     items[len(items)-1].Seq,
		"history":    history,
	})
}

func (b *cursorACPBridge) pushItemUpdate(sessionID string, item proto.Item, history string) {
	if item.Seq <= 0 {
		return
	}
	b.mu.Lock()
	peer := b.peer
	b.mu.Unlock()
	if peer == nil {
		return
	}
	_ = peer.Notify("session.items", agentjson.Object{
		"session_id": sessionID,
		"items":      []proto.Item{item},
		"from_seq":   item.Seq,
		"to_seq":     item.Seq,
		"history":    history,
	})
}

func extractACPChunkImages(raw json.RawMessage) []proto.Image {
	if len(raw) == 0 {
		return nil
	}
	var out []proto.Image
	addBlock := func(bl acpContentBlock) {
		if strings.EqualFold(strings.TrimSpace(bl.Type), "image") && bl.Data != "" {
			out = append(out, proto.Image{
				Mime: cmp.Or(strings.TrimSpace(bl.MimeType), "image/png"),
				Data: bl.Data,
			})
			return
		}
		if bl.Content != nil && strings.EqualFold(strings.TrimSpace(bl.Content.Type), "image") && bl.Content.Data != "" {
			out = append(out, proto.Image{
				Mime: cmp.Or(strings.TrimSpace(bl.Content.MimeType), "image/png"),
				Data: bl.Content.Data,
			})
		}
	}
	var block acpContentBlock
	if json.Unmarshal(raw, &block) == nil && (block.Type != "" || block.Content != nil) {
		addBlock(block)
		if len(out) > 0 {
			return out
		}
	}
	var blocks []acpContentBlock
	if json.Unmarshal(raw, &blocks) == nil {
		for _, bl := range blocks {
			addBlock(bl)
		}
	}
	return out
}

func extractACPChunkText(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var block acpContentBlock
	if json.Unmarshal(raw, &block) == nil {
		if block.Text != "" {
			return block.Text
		}
		if block.Content != nil && block.Content.Text != "" {
			return block.Content.Text
		}
	}
	var blocks []acpContentBlock
	if json.Unmarshal(raw, &blocks) == nil {
		var sb strings.Builder
		for _, bl := range blocks {
			if txt := cursorACPBlockText(bl); txt != "" {
				sb.WriteString(txt)
			}
		}
		return sb.String()
	}
	return ""
}

func extractACPToolResultText(rawOutput, content json.RawMessage) string {
	if len(rawOutput) > 0 && string(rawOutput) != "null" {
		var s string
		if json.Unmarshal(rawOutput, &s) == nil && s != "" {
			return s
		}
		var m agentjson.Object
		if json.Unmarshal(rawOutput, &m) == nil {
			for _, k := range []string{"stdout", "output", "text", "result", "error", "stderr"} {
				if v, ok := m[k].(string); ok && v != "" {
					return v
				}
			}
		}
	}
	if txt := extractACPChunkText(content); txt != "" {
		return txt
	}
	if len(rawOutput) > 0 && string(rawOutput) != "null" && string(rawOutput) != "{}" {
		return string(rawOutput)
	}
	return ""
}

func normalizeCursorACPMode(mode string) string {
	switch strings.TrimSpace(mode) {
	case "", proto.ModeDefault:
		return proto.ModeDefault
	case "acceptEdits", "accept-edits":
		return "acceptEdits"
	case proto.ModePlan:
		return proto.ModePlan
	case proto.ModeBypass, "bypass":
		return proto.ModeBypass
	default:
		return strings.TrimSpace(mode)
	}
}

func mapCursorACPError(err error) error {
	if err == nil {
		return nil
	}
	var rpcErr *rpc.Error
	if errors.As(err, &rpcErr) {
		return rpcErr
	}
	switch {
	case isACPAuthError(err):
		return &rpc.Error{
			Code:    codeCursorACPAuthRequired,
			Message: "Cursor CLI is not signed in. Run `cursor-agent login` on this machine and try again.",
		}
	case errors.Is(err, errCursorACPUnavailable):
		return &rpc.Error{
			Code:    codeCursorACPUnavailable,
			Message: err.Error(),
		}
	case errors.Is(err, errCursorACPHandshakeFailed):
		return &rpc.Error{
			Code:    codeCursorACPHandshakeFailed,
			Message: err.Error(),
		}
	default:
		return &rpc.Error{
			Code:    "cursor_acp_error",
			Message: err.Error(),
		}
	}
}

// The UI caps its recent rows. Check every native session, including hidden
// and still-loading sessions, and the external writers behind disk records.
func (b *cursorACPBridge) checkIdle(ctx context.Context) bool {
	b.mu.Lock()
	list := make([]*cursorACPSession, 0, len(b.sessions))
	for _, s := range b.sessions {
		list = append(list, s)
	}
	b.mu.Unlock()
	// Every disk-backed session must be accounted for by the fresh directory read.
	known := map[string]bool{}
	for _, s := range list {
		if ctx.Err() != nil || !s.opMu.TryLock() {
			return false
		}
		s.mu.Lock()
		ok := !s.loading && !s.stopping && !s.busy && s.turnDone == nil && s.activeAsks == 0 && len(s.pendingPerms) == 0 && len(s.queued) == 0 &&
			!proto.BlocksPlannedSwitch(proto.Session{SessionID: s.id, Status: s.status})
		if s.storeDB != "" {
			known[filepath.Clean(s.storeDB)] = s.proc != nil && s.proc.Alive()
		}
		if s.externalOpenPID != 0 {
			ok = false
		}
		s.mu.Unlock()
		s.opMu.Unlock()
		if !ok {
			return false
		}
	}
	root := cursorACPSessionsRoot(b.home)
	entries, err := os.ReadDir(root)
	if err != nil {
		return ctx.Err() == nil && os.IsNotExist(err) && len(known) == 0
	}
	var files []string
	for _, e := range entries {
		if !cursorUUID.MatchString(e.Name()) {
			continue
		}
		if !e.IsDir() || ctx.Err() != nil {
			return false
		}
		db := filepath.Join(root, e.Name(), "store.db")
		if st, err := os.Stat(db); err != nil || !st.Mode().IsRegular() {
			return false
		}
		if !known[db] {
			files = append(files, db)
		}
		delete(known, db)
	}
	return ctx.Err() == nil && len(known) == 0 && (len(files) == 0 || cursorStoresQuiet(ctx, files))
}
