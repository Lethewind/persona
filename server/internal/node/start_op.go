package node

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modelhttp"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexask"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	assistantguest "github.com/nwverse/persona/server/internal/node/assistant/guest"
	"github.com/nwverse/persona/server/internal/node/hooks"
	"github.com/nwverse/persona/server/internal/node/machineops"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/node/secgate/readonlyreport"
	"github.com/nwverse/persona/server/internal/node/secgate/secrets"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/node/startreceipt"
	localws "github.com/nwverse/persona/server/internal/node/taskworkspace/local"
	"github.com/nwverse/persona/server/internal/node/transcriptindex"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

func init() {
	nodeRPC(proto.MethodStartStatus, (*Node).startStatus)
	nodeRPC(devicewire.MethodResumeSessionOnce, (*Node).resumeSessionOnce)
}

func (n *Node) resumeSessionOnce(ctx context.Context, raw json.RawMessage) (any, error) {
	return n.books().Starts().Resume(ctx, n.dir, raw, func(raw json.RawMessage) (any, error) { return n.handleMethod(ctx, "session.start", raw) })
}

// beginStartOp guards a new-Agent start carrying opID against duplicates on this node (#10674). If a session for opID
// already exists (in memory or loaded from state.load), existing is returned and no new start should run. Otherwise finish
// must be called with the started session (or nil if the start failed, which releases opID for retry).
func (n *Node) beginStartOp(ctx context.Context, opID string) (existing *proto.Session, finish func(*proto.Session), err error) {
	if err := n.state.Loaded(ctx); err != nil {
		return nil, nil, err
	}
	existing, end, err := n.startOps.Begin(ctx, opID, func() (proto.Session, bool) {
		sid, st, ok := n.state.ByStartOp(opID)
		if !ok {
			return proto.Session{}, false
		}
		return n.reconciledSession(sid, st), true
	})
	if end == nil {
		return existing, nil, err
	}
	return nil, func(s *proto.Session) {
		owner := startOwner(ctx, n)
		owner.state.IdentifyStart(s, owner.resolveAlias, opID) // before a waiting call or start.status reads the end
		end(s)
	}, nil
}

func (n *Node) reconciledSession(sid string, st record.View) proto.Session {
	if rec := n.starts.get(sid); rec != nil && rec.session.SessionID != "" {
		return rec.session
	}
	return proto.Session{
		SessionID: sid,
		Launcher:  st.Launcher(),
		Cwd:       st.Cwd(),
		Status:    proto.StatusIdle,
	}
}

// startRequestStatus is what the start receipts say of key, with the session this node's state says a start with key
// opened.
func (n *Node) startRequestStatus(ctx context.Context, key proto.StartIdempotencyKey) (proto.StartStatus, error) {
	return n.books().Starts().Status(ctx, n.dir, key, func(ctx context.Context) (string, bool, error) {
		if err := n.state.Loaded(ctx); err != nil {
			return "", false, err
		}
		sid, _, ok := n.state.ByStartOp(string(key))
		return sid, ok, nil
	})
}

// startStatus answers proto.MethodStartStatus ("start.status"): whether a new-Agent start carrying op_id already
// started, is currently in flight, or is unknown on this node.
func (n *Node) startStatus(ctx context.Context, raw json.RawMessage) (any, error) {
	var p proto.StartStatusParams
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, &rpc.Error{Code: "invalid_params", Message: "start.status: " + err.Error()}
		}
	}
	if p.IdempotencyKey != "" {
		return n.startRequestStatus(ctx, p.IdempotencyKey)
	}
	opID := strings.TrimSpace(p.OpID.String())
	if opID == "" {
		return nil, &rpc.Error{Code: "invalid_params", Message: "start.status: op_id is required"}
	}
	key := proto.StartIdempotencyKey(opID)
	if issued, err := key.IssuedAt(); err == nil {
		status, err := n.startRequestStatus(ctx, key)
		if err != nil || status.State == proto.StartStatusUnknown && time.Since(issued) >= proto.StartIdempotencyKeep {
			return proto.StartStatus{State: proto.StartStatusPending}, nil
		}
		return status, nil
	}
	if err := n.state.Loaded(ctx); err != nil {
		return nil, err
	}
	sid, running := n.startOps.State(opID)
	if running {
		return proto.StartStatus{State: proto.StartStatusPending}, nil
	}
	if sid == "" {
		sid, _, _ = n.state.ByStartOp(opID)
	}
	if sid != "" {
		return proto.StartStatus{State: proto.StartStatusStarted, SessionID: wireids.SessionID(sid)}, nil
	}
	return proto.StartStatus{State: proto.StartStatusUnknown}, nil
}

// beginWorkspaceStart prevents two concurrent exclusive task starts from entering runtime/terminal launch simultaneously
// for the same normalized workspace directory (#21106). release is called once.
func (n *Node) beginWorkspaceStart(cwd string) (release func(), ok bool) {
	if cwd = strings.TrimSpace(cwd); cwd == "" {
		return func() {}, true
	}
	return n.workspaceStarts.TryTake(realPath(filepath.Clean(cwd)))
}

// liveSessionInWorkspace reports whether a live non-assistant session already
// runs in the exact normalized workspace directory cwd (#21106).
func (n *Node) liveSessionInWorkspace(cwd string) (proto.Session, bool) {
	cwd = strings.TrimSpace(cwd)
	if cwd == "" {
		return proto.Session{}, false
	}
	key := realPath(filepath.Clean(cwd))
	if n.runtimes != nil {
		for _, row := range n.runtimes.appendSessions(nil) {
			if row.Assistant || row.Archived || row.StartError != "" ||
				row.Status == proto.StatusOffline || row.Status == proto.StatusInterrupted ||
				row.ReadOnlyReason == stoppedReason || strings.TrimSpace(row.Cwd) == "" {
				continue
			}
			if realPath(filepath.Clean(row.Cwd)) == key {
				return row, true
			}
		}
	}
	for sid, a := range n.panes.View().Agents() {
		if a.AgentStatus == proto.StatusOffline {
			continue
		}
		for _, dir := range []string{a.ForegroundCwd, a.Cwd} {
			if strings.TrimSpace(dir) != "" && realPath(filepath.Clean(dir)) == key {
				return proto.Session{
					SessionID: sid,
					Cwd:       cmp.Or(a.ForegroundCwd, a.Cwd),
					Agent:     a.Agent,
					Status:    a.AgentStatus,
				}, true
			}
		}
	}
	return proto.Session{}, false
}

// sessionStartParams is what session.start and session.start.work read of their request. handleMethod's shared parameters
// embed it, so a call that is no start reads the same fields.
type sessionStartParams struct {
	SessionID               string                     `json:"session_id"`
	CreationID              string                     `json:"creation_id"`
	Incarnation             string                     `json:"incarnation"`
	TodoCreationID          string                     `json:"todo_creation_id"`
	OpID                    string                     `json:"op_id"`
	ExclusiveWorkspace      bool                       `json:"exclusive_workspace"`
	CodexEffortFallback     string                     `json:"codex_effort_fallback"`
	TaskTerminalToken       string                     `json:"task_terminal_token"`
	Cwd                     string                     `json:"cwd"`
	Launcher                string                     `json:"launcher"`
	RequireLauncher         bool                       `json:"require_launcher"`
	AgentType               string                     `json:"agent_type"`
	Model                   string                     `json:"model"`
	ModelAliases            proto.ModelAliases         `json:"model_aliases"`
	ExplicitModel           string                     `json:"explicit_model"`
	ModelFingerprint        string                     `json:"model_fingerprint"`
	Prompt                  string                     `json:"prompt"`
	CompactHandoffID        string                     `json:"compact_handoff_id"`
	ResumeSessionID         string                     `json:"resume_session_id"`
	ResumeAutomatic         bool                       `json:"resume_automatic"`
	ResumeOutsideHealth     bool                       `json:"resume_outside_health"` // session.start: an extension's resume the hub does not list (resumeOutsideHealth)
	Host                    string                     `json:"host"`                  // session.start: the enabled host to open in ("" the default host, #2576)
	TaskID                  string                     `json:"task_id"`
	WorkspaceID             string                     `json:"workspace_id"`
	WorkspaceLabel          string                     `json:"workspace_label"`
	ReopenWorktreeWorkspace bool                       `json:"reopen_worktree_workspace"`
	NameHint                string                     `json:"name_hint"` // session.start: what a start whose first message goes after it is named after (codexapp_new.go)
	Images                  []proto.Image              `json:"images"`
	InPane                  string                     `json:"in_pane"` // session.start: a failed start's kept tab to start in (startremedy.go)
	TabName                 *string                    `json:"tab_name"`
	DesktopProjectID        string                     `json:"desktop_project_id"`
	IdempotencyKey          string                     `json:"idempotency_key"`
	ContentTaint            *proto.ContentTaint        `json:"content_taint,omitzero"`
	ClearContentTaint       bool                       `json:"clear_content_taint,omitempty"`
	BoundaryConstraints     *proto.BoundaryConstraints `json:"boundary_constraints,omitempty"`
	ToolEnv                 map[string]string          `json:"tool_env,omitempty"`
	Async                   bool                       `json:"async"`
	DeferMCP                bool                       `json:"defer_mcp"` // a supervised agy start links its role before MCP and the first prompt
	Title                   *string                    `json:"title"`
	TitlePlaceholder        *bool                      `json:"title_placeholder"` // true: local tab placeholder; false: explicit title; nil: legacy peer
	PermissionMode          string                     `json:"permission_mode"`
	EnforceReadonly         bool                       `json:"enforce_readonly"` // hub-resolved readonly capability, independent of the legacy permission mode (Y1)
	SkipLiveReplies         bool                       `json:"skip_live_replies,omitempty"`
	PlanThen                string                     `json:"plan_then"`     // session.start in plan mode: the mode after its plan (planthen.go)
	SecretTicket            string                     `json:"secret_ticket"` // session.start: a hand-off's values for this new Claude Code start (secgate/secrets)
	Effort                  string                     `json:"effort"`
	Orchestrator            *proto.OrchestratorConfig  `json:"orchestrator"`
	Speed                   string                     `json:"speed"`
	ServiceTier             string                     `json:"service_tier"`
	Ultracode               *bool                      `json:"ultracode"`
	TaskAttachments         string                     `json:"task_attachments"`
	TaskInstructions        string                     `json:"task_instructions"`
	Goal                    string                     `json:"goal"` // session.start: a /goal typed after the first message is in (startgoal.go)
	MessageSource           *proto.MessageSource       `json:"message_source"`
	ClientMsgID             string                     `json:"client_msg_id"`
	Configured              bool                       `json:"configured"` // launchers.models, .probe, .http, .model.check: hub.json names this launcher

	// Optional guest fields of the assistant.send wire request.
	Guest *struct {
		Tools   []string `json:"tools"`
		Kind    string   `json:"kind,omitempty"`
		WebRead *bool    `json:"web_read,omitempty"`
	} `json:"guest"`

	ModelSource     modelhttp.Source `json:"model_source"`
	VisitorBind     string           `json:"visitor_bind"`
	VisitorRuntime  string           `json:"visitor_runtime"`  // the runtime a visitor's start is for, under the id given
	Visitor         bool             `json:"visitor"`          // manager-vouched visitor-tree session
	NewSessionID    string           `json:"new_session_id"`   // assistant.send: start the new conversation under this id
	ConfiguredAgent string           `json:"configured_agent"` // strict work-session options: hub.json specifies the harness
	IsSubagent      bool             `json:"is_subagent"`
	ParentSessionID string           `json:"parent_session_id"`
	ParentMachineID string           `json:"parent_machine_id"`
	SubagentOrigin  string           `json:"subagent_origin"`
}

// prepareSessionStart takes a start from its request to startSession: the visitor, the reserved sessions and the route's
// lease (admitCall), then settleSessionStart. The caller calls release once the start has ended.
func (n *Node) prepareSessionStart(ctx context.Context, method string, p *sessionStartParams, params json.RawMessage) (_ context.Context, release func(), err error) {
	ctx, _, err = n.admitCall(ctx, method, p, params)
	if err != nil {
		return nil, nil, err
	}
	return n.settleSessionStart(ctx, method, p, params)
}

// admitCall checks a visitor's start and the reserved sessions, then holds the call to its route's lease. id is the
// session the lease is for. A start in a task workspace comes here after its executor looked for a session it already
// has, which a retry is told whatever would refuse it here.
func (n *Node) admitCall(ctx context.Context, method string, p *sessionStartParams, params json.RawMessage) (_ context.Context, id string, err error) {
	if p.VisitorBind != "" {
		if !p.Visitor || p.Guest != nil || p.ResumeSessionID != "" || !(method == "assistant.send" && p.NewSessionID != "" && p.SessionID == "" || method == "session.start" && p.Host == proto.HostAgy && p.SessionID != "" && p.InPane == "") {
			return nil, "", nodekit.ErrVisitorMismatch
		}
		ctx = nodekit.WithVisitorBinding(ctx, p.VisitorBind)
	}
	if p.VisitorRuntime != "" {
		if !p.Visitor || p.Guest != nil || p.ResumeSessionID != "" || !(method == "assistant.send" && p.NewSessionID != "" && p.SessionID == "" ||
			method == "session.start" && p.SessionID != "" && p.InPane == "") {
			return nil, "", nodekit.ErrVisitorMismatch
		}
		ctx = nodekit.WithVisitorRuntime(ctx, p.VisitorRuntime)
	}
	if webBundleSessionReserved(p.SessionID, p.ResumeSessionID, p.NewSessionID) {
		return nil, "", errWebBundleReviewSession
	}
	id = p.SessionID
	if id == "" && devicewire.IsSessionStart(method) {
		id = p.ResumeSessionID
	}
	if id != "" {
		id = n.resolveSessionAlias(method, id)
	}
	ctx, err = n.admitSession(ctx, id, params)
	return ctx, id, err
}

// settleSessionStart decides which session an admitted start names and whose it is, and fetches what its launcher needs.
// The order decides which of two refusals the manager reads. release lets a pinned workspace go.
func (n *Node) settleSessionStart(ctx context.Context, method string, p *sessionStartParams, params json.RawMessage) (_ context.Context, release func(), err error) {
	release = func() {}
	defer func() {
		if err != nil {
			release()
		}
	}()
	// Before anything else reads the id (a backend session's pin, an alias, a Codex thread, a runtime's session): an
	// extension's resume of a conversation the hub does not list goes on only for one this computer has outside the
	// health space (#10941). A refusal that holds for any id comes first (resumeHostRefusal): an engine that is away
	// may have it, and the owner's resume is told the same, whatever the id.
	if p.ResumeOutsideHealth && p.ResumeSessionID != "" && !n.resumeOutsideHealth(ctx, p.ResumeSessionID) {
		if err := n.resumeHostRefusal(ctx, p.Host); err != nil {
			return nil, release, err
		}
		return nil, release, resumeUnknown()
	}
	if method == "session.start" && p.ResumeSessionID != "" {
		if ctx, release, err = n.pinBackend(ctx, p.ResumeSessionID, &p.Cwd, true); err != nil {
			return nil, release, err
		}
	}
	if t := n.panes.View().Attached(p.SessionID); t != "" { // the thread a waiting Codex became since the client looked
		p.SessionID, params = t, codexask.WithSessionID(params, t)
	}
	params = n.resolveCallAliases(method, p, params)
	p.ClearContentTaint = p.ClearContentTaint && nodekit.ClearContentTaintExact(params)
	if method == "session.start" && p.ResumeSessionID != "" {
		if err := n.checkpoints.Wait(ctx, p.ResumeSessionID); err != nil {
			return nil, release, err
		}
	}
	if err := n.identityConflict(method, p); err != nil {
		return nil, release, err
	}
	if n.externalCodex(p.ResumeSessionID) && !n.codexResumableIn(withStartHost(ctx, p.Host), p.ResumeSessionID, nil) { // codex_resume.go
		if src, ok := n.codexSource(p.ResumeSessionID); ok && codexAppOriginIn(src, nil) {
			if running, _ := n.codexAppRunningNow(src.home); running {
				return nil, release, refusal("codex_read_only", i18n.T(i18n.From(ctx), "codex-takeover.app_running"), nil)
			}
		}
		return nil, release, refusal("codex_read_only", "外部 Codex 会话只能接入原 app-server，不能用启动器恢复", nil)
	}
	route, hasRoute, err := callRoute(ctx, params)
	if err != nil {
		return nil, release, err
	}
	if hasRoute {
		if route.Kind == proto.SessionRouteAppServer {
			p.SessionID = n.codexSessionIDForRoute(p.SessionID, route)
		}
		ctx = withSessionRoute(ctx, route)
	}
	if err := n.startOwnerRefusal(ctx, method, p.SessionID, route, hasRoute); err != nil {
		return nil, release, err
	}
	// A Persona-managed provider whose secrets this computer has not fetched yet: fetched before anything runs it
	// (managed.go; the manager refuses one out of this computer's scope).
	if name := nodekit.ManagedUser(method, p.Launcher, ""); name != "" {
		if err := n.ensureManaged(ctx, name); err != nil {
			return nil, release, err
		}
	}
	return ctx, release, nil
}

// startOwnerRefusal refuses a start whose leased runtime does not have the session, and one named after an Antigravity
// conversation that a terminal has open. Without a leased route session.start.work is also refused for a desktop
// Antigravity session whose owner is away or unclear, and for a Cursor conversation read from disk; runtimeForGen and
// cursorStored let session.start through.
func (n *Node) startOwnerRefusal(ctx context.Context, method, id string, route proto.SessionRouteRef, hasRoute bool) error {
	var h *runtimeConn
	var gen, memRev uint64
	if hasRoute {
		if route.Kind != proto.SessionRouteRuntime {
			return nil // a leased app-server or terminal route has said whose the session is
		}
		var ok bool
		if h, id, gen, ok = n.runtimeForRouteGen(route); !ok {
			return routeUnavailable(route)
		}
		var err error
		if gen, memRev, err = n.validateDesktopOwner(ctx, method, id, h, gen, true); err != nil {
			return err
		}
	}
	if _, _, held := n.agyOpenCall(method, id); held {
		return refusal(codeAgyInTerminal, i18n.T(i18n.Default, "rpc-errors.agy_in_terminal"), nil)
	}
	if !hasRoute {
		if a, ok := n.agent(id); ok && a.Agent == cursorAgent {
			return nil // a live Cursor pane owns its conversation
		}
		var err error
		if h, gen, memRev, err = n.runtimeForGen(ctx, method, id); err != nil {
			return err
		}
		if h == nil {
			if n.cursorStored(method, id) {
				_, err = n.cursorOfflineCalls(ctx, method, id, nil)
			}
			return err
		}
	}
	desktop, dctx := isAgyDesktopSessionID(id), runtimeextras.WithRuntimeDispatchCtx(ctx, gen, hasRoute)
	if desktop {
		dctx = runtimeextras.WithRuntimeDesktopDispatchCtx(ctx, gen, hasRoute, memRev)
	}
	_, err := n.runtimes.checkDispatchCtx(h, id, desktop, runtimeDispatchFrom(dctx))
	return err
}

// pinBackend holds the task workspace that session id was started in, if any, and moves the call there.
func (n *Node) pinBackend(ctx context.Context, id string, cwd *string, resume bool) (context.Context, func(), error) {
	if localws.LaunchFrom(ctx) != nil {
		return ctx, func() {}, nil
	}
	b, lock, err := n.localWorkspace().PinBackendSession(ctx, id, *cwd, resume)
	if err != nil || b == nil {
		return ctx, func() {}, err
	}
	*cwd = b.Root()
	return b.Context(ctx), func() { lock.Close() }, nil
}

// resolveCallAliases names a session call's sessions by the ids they have now, in p and in the params that it returns.
func (n *Node) resolveCallAliases(method string, p *sessionStartParams, params json.RawMessage) json.RawMessage {
	if !strings.HasPrefix(method, "session.") {
		return params
	}
	if id := n.resolveSessionAlias(method, p.SessionID); p.SessionID != "" && id != p.SessionID {
		p.SessionID, params = id, codexask.WithSessionID(params, id)
	}
	if id := n.resolveAlias(p.ResumeSessionID); p.ResumeSessionID != "" && id != p.ResumeSessionID {
		p.ResumeSessionID, params = id, codexask.WithParam(params, "resume_session_id", id)
	}
	return params
}

// identityConflict refuses a call about a session whose id another source has too.
func (n *Node) identityConflict(method string, p *sessionStartParams) error {
	if n.codexBlocked(p.SessionID) && (strings.HasPrefix(method, "session.") || strings.HasPrefix(method, "terminal.") || method == "assistant.send" || method == assistantwire.DeviceAssistantAnswerAgain || method == "assistant.permissions.reset") {
		return refusal("identity_conflict", "会话 ID 与另一来源重复，不能判断操作目标；未读取或发送", nil)
	}
	if n.codexBlocked(p.ResumeSessionID) && devicewire.IsSessionStart(method) {
		return refusal("identity_conflict", "会话 ID 与另一来源重复，不能恢复", nil)
	}
	return nil
}

// callRoute is the route the manager leased for a call, in its params or else in ctx.
func callRoute(ctx context.Context, params json.RawMessage) (proto.SessionRouteRef, bool, error) {
	route, present, valid := parseRouteParamStrict(params)
	if present && !valid {
		return route, false, routeUnavailable(route)
	}
	if !present {
		route, present = sessionRouteFrom(ctx)
	}
	return route, present, nil
}

// startSession starts, or resumes, the session of a prepared start (prepareSessionStart). Its results are named: the
// defers read and set them.
func (n *Node) startSession(ctx context.Context, method string, p sessionStartParams) (result any, resultErr error) {
	startKey := proto.StartIdempotencyKey(p.IdempotencyKey)
	if startKey == "" && p.OpID != "" && p.ResumeSessionID == "" && p.InPane == "" {
		key := proto.StartIdempotencyKey(p.OpID)
		if _, err := key.IssuedAt(); err == nil {
			startKey = key // same reservation even through an older manager
		}
	}
	if startKey != "" {
		if p.ResumeSessionID != "" || p.InPane != "" {
			return nil, refusal("invalid_params", "idempotency_key requires a new Agent", nil)
		}
		replay, finish, err := n.books().Starts().Begin(ctx, n.dir, startKey)
		if err != nil {
			return nil, err
		}
		if finish == nil {
			return replay, nil
		}
		defer startreceipt.Finish(finish, &result, &resultErr, n.logf)
		ctx = context.WithValue(ctx, startOwnerKey{}, &startOwnerRef{})
	}
	var modelAliases *proto.ModelAliases
	if err := p.ModelAliases.Validate(); err != nil {
		return nil, err
	}
	if err := p.Orchestrator.Validate(); err != nil {
		return nil, refusal("invalid_orchestrator_model", err.Error(), nil)
	}
	p.Orchestrator = p.Orchestrator.Normalized()
	if dec, blocked := n.stopLoss.CheckStart(cmp.Or(p.TodoCreationID, p.TaskID, p.CreationID), cmp.Or(p.SessionID, p.ResumeSessionID), p.Launcher, p.Model, n.lookupStopLossSession); blocked {
		return nil, refusal(proto.CodeStopLossBlocked, dec.Reason(), nil)
	}
	if p.Orchestrator != nil && p.ResumeSessionID != "" {
		return nil, refusal("orchestrator_override_unsupported", "orchestrator settings require a new Antigravity session", nil)
	}
	if (p.IsSubagent || p.ParentSessionID != "" || p.ParentMachineID != "" || p.SubagentOrigin != "") && p.ResumeSessionID != "" {
		return nil, refusal("subagent_resume_unsupported", "subagent provenance requires a new session", nil)
	}
	subagentStart := p.IsSubagent || p.ParentSessionID != "" || p.ParentMachineID != "" || p.SubagentOrigin != ""
	if len(p.ModelAliases) != 0 {
		_, onRuntime := engineRuntimes[cmp.Or(p.Host, n.defaultKind())]
		runtime, _ := n.startRuntimeIn(withStartHost(ctx, p.Host), p.Launcher)
		if p.ResumeSessionID != "" || onRuntime || runtime != nil || isDesktopLauncher(p.Launcher) ||
			isCodexAppLauncher(p.Launcher) || !n.claudeOwner(n.startAgentType(p.Launcher, p.AgentType)).modelAliases() {
			return nil, refusal("model_aliases_unsupported", "model_aliases require a new Claude Code terminal session", nil)
		}
		modelAliases = &p.ModelAliases
	}
	if p.ResumeSessionID == "" && p.OpID != "" {
		existing, finishOp, err := n.beginStartOp(ctx, p.OpID)
		if err != nil {
			return nil, err
		}
		if existing != nil {
			return n.creationResultWithTodo(existing, nil, "", p.CreationID, p.Incarnation, p.TodoCreationID)
		}
		defer func() {
			var sess *proto.Session
			if resultErr == nil {
				if out, ok := result.(map[string]any); ok {
					sess, _ = out["session"].(*proto.Session)
				}
			}
			finishOp(sess)
		}()
	}
	if p.ResumeSessionID == "" && (p.ExclusiveWorkspace || localws.LaunchFrom(ctx) != nil) && strings.TrimSpace(p.Cwd) != "" {
		releaseWS, ok := n.beginWorkspaceStart(p.Cwd)
		if !ok {
			return nil, refusal(proto.CodeWorkspaceStartInFlight, "Another task session is already starting in this workspace.", map[string]any{"retryable": true})
		}
		defer releaseWS()
		if p.ExclusiveWorkspace {
			if existing, active := n.liveSessionInWorkspace(p.Cwd); active {
				return nil, refusal(proto.CodeWorkspaceSessionActive, "A live session is already running in this workspace.", map[string]any{"session_id": existing.SessionID})
			}
		}
	}
	if p.BoundaryConstraints != nil {
		normBC, err := p.BoundaryConstraints.Normalize()
		if err != nil {
			return nil, refusal("invalid_params", err.Error(), nil)
		}
		if normBC.Active() {
			n.applySessionBoundaryConstraints(cmp.Or(p.SessionID, p.ResumeSessionID), normBC)
			defer func() {
				if sess := nodekit.StartResultSession(result, resultErr); sess != nil {
					n.applySessionBoundaryConstraints(sess.SessionID, normBC)
				}
			}()
		}
	}
	if len(p.ToolEnv) > 0 {
		normToolEnv, err := proto.SanitizeToolEnv(p.ToolEnv)
		if err != nil {
			return nil, refusal("invalid_params", err.Error(), nil)
		}
		ctx = withStartToolEnv(ctx, normToolEnv)
	}
	if p.ContentTaint.Active() || p.ClearContentTaint {
		ct, clr := p.ContentTaint.Clone(), p.ClearContentTaint
		if pre := cmp.Or(p.SessionID, p.ResumeSessionID); pre != "" {
			n.applySessionContentTaint(pre, ct, clr)
		}
		defer func() {
			if sess := nodekit.StartResultSession(result, resultErr); sess != nil {
				n.applySessionContentTaint(sess.SessionID, ct, clr)
			}
		}()
	}
	if subagentStart {
		parentSID, parentMID := strings.TrimSpace(p.ParentSessionID), strings.TrimSpace(p.ParentMachineID)
		origin := cmp.Or(strings.TrimSpace(p.SubagentOrigin), proto.SubagentOriginDispatch)
		defer func() {
			if sess := nodekit.StartResultSession(result, resultErr); sess != nil && sess.SessionID != "" {
				n.state.AttachParent(sess, n.resolveAlias, parentSID, parentMID, origin)
				n.applySubagentState(sess, parentSID, parentMID, origin)
			}
		}()
	}
	if err := n.guardAgentDirectory(ctx, p.Cwd); err != nil {
		return nil, err
	}
	// A full disk, or processes or open files at their limit, would break the start: say so (machine_health.go).
	if err := machineops.StartRefusal(ctx, n.health.StartBlocking(ctx, p.Cwd, time.Now(), n.home, n.dir, n.logf)); err != nil {
		return nil, err
	}
	// A launcher may append rules to the first message. Machine rules alone must never start a turn.
	hasInput := strings.TrimSpace(p.Prompt) != "" || strings.TrimSpace(p.TaskInstructions) != "" ||
		strings.TrimSpace(p.TaskAttachments) != "" || len(p.Images) > 0
	if p.ResumeSessionID == "" && hasInput && !p.Visitor && !n.sessionFlags().Visitor(p.SessionID) {
		p.TaskInstructions = n.agentStartRules(p.TaskInstructions)
	}
	speed, err := n.prepareSessionStartSpeed(ctx, p.Speed, p.Launcher, p.AgentType, p.Host, p.ResumeSessionID)
	if err != nil {
		return nil, err
	}
	p.Speed = speed
	if err := n.checkStartServiceTier(withStartHost(ctx, p.Host), p.ServiceTier, p.Speed, p.Launcher, p.AgentType, p.ResumeSessionID); err != nil {
		return nil, err
	}
	var rp runtimeStartParams
	var runtimeImages []proto.Image
	if method == "session.start" && len(p.Images) > 0 &&
		(p.ResumeSessionID == "" || p.AgentType != ompAgent && launcherAgentType(p.Launcher) != ompAgent) {
		startCtx := withStartHost(ctx, p.Host)
		runtime, _ := n.startRuntimeIn(startCtx, p.Launcher)
		if (p.ResumeSessionID == "" && runtime != nil && (runtime.id() == agyAgent || runtime.id() == agyDesktopRuntimeID) && !n.usesAgyPane(startCtx, p.Launcher, p.AgentType)) ||
			n.willRouteCursorACPStart(ctx, p.Host, p.InPane, p.ResumeSessionID, p.Launcher, p.AgentType) {
			runtimeImages = p.Images
		} else {
			paths, err := n.saveImages(p.Images)
			if err != nil {
				return nil, err
			}
			// Terminal starts use the same attachment block as session.send.
			p.Prompt = strings.TrimSpace(n.attachSavedImages(p.Prompt, paths, p.Images))
		}
	}
	ctx, taskSpace := withTaskSpace(ctx, p.TaskID, p.WorkspaceID, p.WorkspaceLabel)
	if p.ReopenWorktreeWorkspace && taskSpace == nil {
		ctx = context.WithValue(ctx, reopenWorktreeWorkspaceKey{}, true)
	}
	// Capture the resume boundary before launching, so an identical historical input cannot match.
	var tiReceipt nodekit.RuntimeTaskInstructionReceipt
	ctx = nodekit.WithRuntimeTaskInstructionReceipt(ctx, &tiReceipt)
	defer func() { tiReceipt.AttachResult(result, resultErr) }()
	var echoPrompt string
	var echo *transcriptindex.EchoRecord
	if p.ClientMsgID != "" {
		after := echoAfter{in: transcriptindex.EchoInTranscript}
		if p.ResumeSessionID != "" {
			after = n.echoBase(p.ResumeSessionID)
		}
		echo = &transcriptindex.EchoRecord{ClientMsgID: p.ClientMsgID, Source: p.MessageSource, Images: len(p.Images), SentAt: time.Now(), AfterSeq: after.seq, In: after.in}
		defer func() {
			out, _ := result.(map[string]any)
			session, _ := out["session"].(*proto.Session)
			if resultErr == nil && echo != nil && session != nil {
				recordEchoStart(n, echo, session.SessionID, tiReceipt.EchoText(echoPrompt))
			}
		}()
	}
	if p.ResumeSessionID != "" {
		defer n.execution().Recovery().Take(p.ResumeSessionID)()
		ctx = withOmpResumeSend(ctx, p.Images, p.ClientMsgID) // what a resumed omp is sent with the prompt (ompresume.go)
	}
	if p.ResumeAutomatic {
		if err := n.supervisorResumeAllowed(p.ResumeSessionID, p.PermissionMode, p.Launcher); err != nil {
			return nil, err
		}
	}
	if n.effectiveStopCause(p.ResumeSessionID).AllowsSupervisorResume() {
		// Consume the old stop before starting: a failed/interrupted resume is not another confirmed idle stop.
		if err := n.saveStopCause(ctx, p.ResumeSessionID, proto.StopUnknown); err != nil {
			return nil, err
		}
	}
	if p.ResumeSessionID != "" {
		// The owner's resume too: an uncertain start of either holds off the assistant's next one (sessionexec.ResumeSettle).
		id, done := p.ResumeSessionID, n.uncertainResumes.BeginResume(p.ResumeSessionID, time.Now())
		automatic := p.ResumeAutomatic
		defer func() {
			done(resultErr)
			if automatic {
				// The assistant's own resume that does not bring the Agent up leaves it stopped by that step, not by
				// the user: resume_failed, which the assistant may try again, never unknown (#11441).
				n.noteResumeFailed(id, resultErr)
			}
		}()
	}
	requestedHost := p.Host
	if p.ResumeSessionID != "" && p.Host == "" {
		resumeCtx, err := n.forkTerminal(n.withResumeHost(ctx, p.ResumeSessionID), p.ResumeSessionID)
		if err != nil {
			return nil, err
		}
		p.Host = n.startKind(resumeCtx)
	}
	var work workStartOptions
	if method == devicewire.MethodStartWorkSession {
		if p.ResumeSessionID != "" {
			return nil, workStartRefused("work_target_required", "A work session must be new.")
		}
		cwd, _, err := n.checkStart(p.Cwd, p.Launcher, "", p.PermissionMode, p.Effort, p.AgentType)
		if err != nil {
			return nil, workStartRefused("work_project_unavailable", "The project folder or start options are no longer valid.")
		}
		p.Cwd = cwd
		opts, err := n.workSessionOptions(ctx, p.Launcher, p.ConfiguredAgent, p.Host, p.Configured, p.Model != "")
		if err != nil {
			return nil, err
		}
		if err := opts.validate(p.AgentType, p.Model, p.Prompt, p.Async); err != nil {
			return nil, err
		}
		work, p.Host = opts, opts.host
	}
	if (p.CreationID != "" || p.TodoCreationID != "") && p.ResumeSessionID == "" && p.SessionID != "" {
		if _, exists := n.state.Get(p.SessionID); exists {
			return nil, errors.New("creation identifier requires a new session")
		}
		if n.transcriptPath(p.SessionID) != "" {
			return nil, errors.New("creation identifier cannot adopt existing history")
		}
	}
	if p.Ultracode != nil && !*p.Ultracode {
		p.Ultracode = nil // off is what a new process is anyway: as if left out (no checks, no command)
	}
	if p.Ultracode != nil {
		kind := p.AgentType
		if kind == "" {
			kind = launcherAgentType(p.Launcher)
		}
		if kind == ompAgent {
			return nil, ompOptionsRefusal(ctx)
		}
		if _, runtime := engineRuntimes[cmp.Or(p.Host, n.defaultKind())]; runtime { // the start's host is a runtime (Paseo)
			kind = "runtime"
		}
		if h, _ := n.startRuntimeIn(withStartHost(ctx, p.Host), p.Launcher); h != nil { // what runtimeStart below would start it in
			kind = "runtime"
		}
		if err := n.checkUltracodeStart(ctx, kind); err != nil {
			return nil, err
		}
	}
	// A goal is set after the first message is in, so a start without a first message cannot take one: a new
	// Claude Code or Codex in a terminal is the only start that does (startgoal.go, codex_start_goal.go).
	goal := cleanStartGoal(p.Goal)
	if goal != "" {
		kind := p.AgentType
		if kind == "" {
			kind = launcherAgentType(p.Launcher)
		}
		if _, runtime := engineRuntimes[cmp.Or(p.Host, n.defaultKind())]; runtime {
			kind = "runtime"
		}
		if h, _ := n.startRuntime(p.Launcher); h != nil {
			kind = "runtime"
		}
		if isDesktopLauncher(p.Launcher) || isCodexAppLauncher(p.Launcher) {
			kind = "app"
		}
		if err := n.checkStartGoal(goal, kind, cmp.Or(p.Host, n.defaultKind()), p.ResumeSessionID, p.Prompt); err != nil {
			return nil, err
		}
	}
	tab := runtimeextras.DerefString(p.TabName)
	rp = runtimeStartParams{Cwd: p.Cwd, Prompt: p.Prompt, Launcher: p.Launcher, Model: p.Model, PermissionMode: p.PermissionMode,
		Effort: p.Effort, Title: runtimeextras.ExplicitRuntimeTitle(p.Title, p.TabName, p.TitlePlaceholder), PlanThen: p.PlanThen, EnforceReadonly: p.EnforceReadonly, Orchestrator: p.Orchestrator, ModelSource: p.ModelSource, WorkspaceID: p.WorkspaceID, DesktopProjectID: p.DesktopProjectID, Resume: p.ResumeSessionID, AgentType: p.AgentType, ClientMsgID: p.ClientMsgID, Images: runtimeImages, RequireLauncher: p.RequireLauncher, DeferMCP: p.DeferMCP, TaskInstructions: p.TaskInstructions, TaskAttachments: p.TaskAttachments}
	echoPrompt = nodekit.TaskFallbackPrompt(rp.Prompt, rp.TaskInstructions, rp.TaskAttachments)
	if isDesktopLauncher(p.Launcher) || isCodexAppLauncher(p.Launcher) {
		rp.Prompt, rp.TaskInstructions, rp.TaskAttachments = echoPrompt, "", ""
		if strings.TrimSpace(p.Prompt) == "" && strings.TrimSpace(p.TaskAttachments) == "" {
			// Platform instructions configure a task; they are not a desktop conversation's first message.
			rp.Prompt, echoPrompt = "", ""
		}
	}
	if p.ResumeSessionID == "" && runtimeIDRe.MatchString(p.SessionID) {
		// Preserve the hub ID for recovery after a lost start response.
		rp.SessionID = p.SessionID
	}
	if p.SecretTicket != "" { // only a new Claude Code start in a terminal takes one (secrets.Stage.Reserve)
		_, onRuntime := engineRuntimes[cmp.Or(p.Host, n.defaultKind())]
		if h, _ := n.startRuntimeIn(withStartHost(ctx, p.Host), p.Launcher); h != nil || onRuntime || p.ResumeSessionID != "" || isDesktopLauncher(p.Launcher) || isCodexAppLauncher(p.Launcher) {
			return nil, secrets.RefuseStart()
		}
		if err := secrets.Process().CheckTicket(p.SecretTicket); err != nil {
			return nil, err
		}
	}
	if !p.Orchestrator.Empty() && (isDesktopLauncher(p.Launcher) || isCodexAppLauncher(p.Launcher)) {
		return nil, refusal("orchestrator_unsupported", "Orchestrator settings require an Antigravity launcher", nil)
	}
	visitor, err := n.sessionFlags().CheckAgentVisitor(ctx, n.guests(nil), p.ResumeSessionID, p.SessionID, p.Cwd, p.Visitor, n.awaitStateLoaded)
	if err != nil {
		return nil, err
	}
	before := n.sessionsBefore(visitor)
	if visitor {
		if p.SecretTicket != "" {
			return nil, nodekit.ErrVisitorSecret
		}
		p.PlanThen, rp.PlanThen, rp.Visitor = "", "", true
		if n.claudeOwner(n.startAgentType(p.Launcher, p.AgentType)).visitorDefaultMode() {
			p.PermissionMode, rp.PermissionMode = proto.ModeDefault, proto.ModeDefault
		}
	}
	if p.VisitorBind != "" {
		// An attested start must not fall through to a desktop or shell launcher.
		h, model := n.startRuntimeIn(withStartHost(ctx, p.Host), p.Launcher)
		if !n.runtimeSupportsGuest(h) {
			return nil, nodekit.ErrVisitorMismatch
		}
		work.runtime, work.runtimeModel = h, cmp.Or(rp.Model, model)
	}
	if p.ResumeSessionID == "" && rp.SessionID != "" {
		if err := n.checkReadonlySessionIDReplayRoute(ctx, p.Host, p.Launcher, p.AgentType, rp.SessionID); err != nil {
			return nil, err
		}
	}
	if p.VisitorRuntime != "" && (isDesktopLauncher(p.Launcher) || isCodexAppLauncher(p.Launcher) || p.VisitorRuntime == opencodeRuntimeID) {
		return nil, nodekit.ErrVisitorMismatch
	}
	if work.runtime != nil {
		rp.Model = work.runtimeModel
		if !p.Orchestrator.Empty() && !workAgentFamily(work.runtime.agent()).Orchestrator {
			return nil, refusal("orchestrator_unsupported", "Orchestrator settings require an Antigravity launcher", nil)
		}
		s, instead, err := n.runtimeStartOn(ctx, work.runtime, rp)
		res, err := n.creationResultWithTodo(s, err, p.ResumeSessionID, p.CreationID, p.Incarnation, p.TodoCreationID, taskSpace)
		return withInstead(res, err, instead)
	}
	if method == "session.start" {
		if s, err, ok := n.startInDesktopApp(ctx, rp); ok { // a new session in Claude's desktop app (claudedesktop_new.go)
			if err = n.noteUnisolatedVisitorStart(before, visitor, s, err, "claude-desktop"); err != nil {
				s = nil
			}
			return n.creationResultWithTodo(s, err, p.ResumeSessionID, p.CreationID, p.Incarnation, p.TodoCreationID, taskSpace)
		}
	}
	if method == "session.start" && p.ResumeSessionID == "" {
		if s, err, ok := n.startInCodexApp(ctx, rp, p.NameHint); ok { // a new chat in the Codex App (codexapp_new.go)
			if err = n.noteUnisolatedVisitorStart(before, visitor, s, err, "codex-app"); err != nil {
				s = nil
			}
			return n.creationResultWithTodo(s, err, p.ResumeSessionID, p.CreationID, p.Incarnation, p.TodoCreationID, taskSpace)
		}
		// A runtime's launcher; on a host whose engine runs only its own launchers, any name it offers (#8140).
		if s, instead, err, ok := n.runtimeStart(withStartHost(ctx, p.Host), rp); ok {
			res, err := n.creationResultWithTodo(s, err, p.ResumeSessionID, p.CreationID, p.Incarnation, p.TodoCreationID, taskSpace)
			return withInstead(res, err, instead)
		}
	}
	if method == "session.start" {
		if s, err, ok := n.tryStartCursorACP(ctx, p.Host, p.InPane, p.ResumeSessionID, p.Launcher, p.AgentType, rp); ok {
			if err = n.noteUnisolatedVisitorStart(before, visitor, s, err, "cursor"); err != nil {
				s = nil
			}
			return n.creationResultWithTodo(s, err, p.ResumeSessionID, p.CreationID, p.Incarnation, p.TodoCreationID, taskSpace)
		}
	}
	startHostErr := n.checkStartHost(p.Host)
	if method == "session.start" && p.ResumeSessionID != "" {
		if err := n.checkReadonlyResumeHost(requestedHost, p.ResumeSessionID); err != nil {
			return nil, err
		}
	}
	if startHostErr != nil && !(p.Host == proto.HostAgy && p.ResumeSessionID != "" && runtimeextras.ReadonlyResumeHostMatchesAgy(n.enforcedReadonlyRuntimeOf(p.ResumeSessionID))) {
		return nil, startHostErr
	}
	if method == "session.start" && p.ResumeSessionID != "" {
		if s, instead, err, handled := n.runtimeResume(withStartHost(ctx, p.Host), rp); handled {
			res, err := n.creationResultWithTodo(s, err, p.ResumeSessionID, p.CreationID, p.Incarnation, p.TodoCreationID, taskSpace)
			return withInstead(res, err, instead)
		}
	}
	ctx = withStartHost(ctx, p.Host)
	if _, ok := engineRuntimes[n.startKind(ctx)]; ok { // the start's host is a runtime (Paseo): it is its (runtimecontrol.go)
		s, instead, err := n.startOnEngineRuntime(ctx, rp)
		res, err := n.creationResultWithTodo(s, err, p.ResumeSessionID, p.CreationID, p.Incarnation, p.TodoCreationID, taskSpace)
		return withInstead(res, err, instead)
	} else if p.VisitorRuntime != "" { // for a runtime, not a terminal
		return nil, nodekit.ErrVisitorMismatch
	}
	// The terminal worker owns the echo, including when the RPC returns before it starts.
	terminalEcho := echo
	echo = nil
	if workAgentFamily(n.startAgentType(p.Launcher, p.AgentType)).ReadonlyStartUnsupported &&
		(p.EnforceReadonly || (p.ResumeSessionID != "" && n.isDispatchReadonly(p.ResumeSessionID))) {
		return nil, readonlyStartUnsupported()
	}
	if p.Async && p.ResumeSessionID == "" && n.claudeOwner(n.startAgentType(p.Launcher, p.AgentType)).asyncStart() {
		s, err := n.startAsyncIn(p.Host, p.SessionID, p.Cwd, p.Launcher, p.Prompt, p.WorkspaceID, p.PermissionMode, p.Effort, tab, modelExecution{startEcho: terminalEcho, ModelAliases: modelAliases, ExplicitModel: p.ExplicitModel, CodexEffortFallback: p.CodexEffortFallback, Source: p.ModelSource, InPane: p.InPane, PlanThen: p.PlanThen, EnforceReadonly: p.EnforceReadonly, SkipLiveReplies: p.SkipLiveReplies, Visitor: visitor, Model: p.Model, Effort: p.Effort, Orchestrator: p.Orchestrator, UseEffort: p.ModelFingerprint != "", Fingerprint: p.ModelFingerprint, Ultracode: p.Ultracode, SecretTicket: p.SecretTicket, Goal: goal, Speed: p.Speed, TaskInstructions: p.TaskInstructions, TaskAttachments: p.TaskAttachments, taskSpace: taskSpace})
		return n.creationResultWithTodo(s, err, p.ResumeSessionID, p.CreationID, p.Incarnation, p.TodoCreationID, taskSpace)
	}
	r := resumed{cwd: p.Cwd, launcher: p.Launcher, mode: p.PermissionMode, effort: p.Effort, tab: tab,
		taskID: p.TaskID, workspaceID: p.WorkspaceID, workspaceLabel: p.WorkspaceLabel,
		execution: modelExecution{startEcho: terminalEcho, ModelAliases: modelAliases, ExplicitModel: p.ExplicitModel, CodexEffortFallback: p.CodexEffortFallback, Source: p.ModelSource, InPane: p.InPane, PlanThen: p.PlanThen, EnforceReadonly: p.EnforceReadonly, SkipLiveReplies: p.SkipLiveReplies, Visitor: visitor, Model: p.Model, Effort: p.Effort, Orchestrator: p.Orchestrator, ServiceTier: p.ServiceTier, UseEffort: p.ModelFingerprint != "", Fingerprint: p.ModelFingerprint, Ultracode: p.Ultracode, SecretTicket: p.SecretTicket, Goal: goal, Speed: p.Speed, TaskInstructions: p.TaskInstructions, TaskAttachments: p.TaskAttachments, taskSpace: taskSpace}}
	if p.ResumeSessionID == "" {
		r.execution.CompactHandoffID = p.CompactHandoffID
	} else {
		// Serialize Resume with launcher switches and other resumes.
		defer n.resumeTurn(ctx, p.ResumeSessionID)() // and a switch to the other engine does not resume it beside this
		r = n.fillResume(p.ResumeSessionID, r)       // what it ran with, for what the start leaves out (retire.go)
		if isGuest, isRoom, _, _, _ := n.guests(nil).Resolve(p.ResumeSessionID, r.cwd); isGuest {
			if isRoom {
				return nil, assistantguest.ErrRoomRecord
			}
			return nil, assistantguest.ErrAgent
		}
		if n.startAgentType(r.launcher, p.AgentType) == ompAgent {
			// omp restores the model from its session file. Only an explicit override should reach the refusal.
			r.execution.Model = p.Model
		}
		ctx, taskSpace = withTaskSpace(ctx, r.taskID, r.workspaceID, r.workspaceLabel)
		// Resume in the previous shell when still available (stopped.go).
		ctx = n.inKeptTerminal(ctx, p.ResumeSessionID, r.cwd)
	}
	// A hub-assigned Claude ID lets the hub reconcile a lost response.
	newID := ""
	if validID(p.SessionID) {
		newID = p.SessionID
	}
	mark := taskTerminalStart{token: p.TaskTerminalToken}
	if method == "session.start" && p.ResumeSessionID == "" && p.InPane == "" && validID(mark.token) {
		ctx = context.WithValue(ctx, taskTerminalStartKey{}, &mark)
	}
	var roReceipt *readonlyreport.StartReceipt
	ctx, roReceipt = readonlyreport.WithStartReceipt(ctx)
	s, err := n.start(ctx, r.cwd, r.launcher, p.Prompt, p.ResumeSessionID, r.workspaceID, r.mode, r.effort, r.tab, newID, p.AgentType, r.execution)
	n = startOwner(ctx, n)
	if err == nil && s != nil && p.ResumeSessionID == "" && p.Title != nil && strings.TrimSpace(*p.Title) != "" {
		s.Title = cmp.Or(s.HerdrTabName(), strings.TrimSpace(*p.Title))
	}
	if err == nil && p.ResumeSessionID != "" {
		n.forkStarted(p.ResumeSessionID)
	}
	result, err = n.creationResultWithTodo(s, err, p.ResumeSessionID, p.CreationID, p.Incarnation, p.TodoCreationID, taskSpace)
	if err == nil && s != nil && mark.pane != "" {
		if target := n.taskTerminalReceipt(ctx, s, mark); target != nil {
			result.(map[string]any)["task_terminal"] = target
		}
	}
	if err == nil && s != nil {
		if verified, ok := roReceipt.Result(); ok {
			result.(map[string]any)["readonly_report_channel_verified"] = verified
		}
	}
	return result, err
}

var errWebBundleReviewSession = i18n.Err("web-bundle.restricted_session")

func webBundleSessionReserved(ids ...string) bool {
	return slices.ContainsFunc(ids, extwire.IsWebBundleReviewSession)
}

// Only the goroutine holding the resident start receipt can move completion
// to a new connection. Duplicates wait on that receipt, including over a reconnect.
type startOwnerKey struct{}
type startOwnerRef struct{ owner *Node }

func startOwner(ctx context.Context, original *Node) *Node {
	if ref, _ := ctx.Value(startOwnerKey{}).(*startOwnerRef); ref != nil && ref.owner != nil {
		return ref.owner
	}
	return original
}

// reviewSeat is a connection as a Codex review sees it: it can ask the user there, and have the start it holds up go on
// there. The zero seat is none.
type reviewSeat struct{ n *Node }

func (s reviewSeat) connected() bool { return s.n != nil && s.n.peer != nil && s.n.peer.Err() == nil }

func (s reviewSeat) ask(ctx context.Context, ix proto.Interaction) (proto.Resolution, bool, error) {
	return s.n.askOnce(ctx, ix)
}

// takeStart has the start in pane go on under s, with session id when claimed says its old connection held it.
func (s reviewSeat) takeStart(ref *startOwnerRef, pane, id string, claimed bool) (*Node, error) {
	if claimed && !s.n.panes.Claim(pane, id) {
		return nil, startreceipt.UnknownOutcome()
	}
	ref.owner = s.n
	return s.n, nil
}

// reviewSeat is where a review of n's is asked now: on n while its hub is there, else on the connection that serves by
// then.
func (n *Node) reviewSeat() reviewSeat {
	own := reviewSeat{n}
	if own.connected() || n.reviews == nil {
		return own
	}
	next, _ := n.reviews.Serving()
	return next
}

// joinReviews: n begins. Reviews that outlive their connection go to it once its state has loaded (takeReviews), until
// it ends (stopReviews).
func (n *Node) joinReviews() {
	if n.reviews != nil {
		n.reviews.Begin(reviewSeat{n})
	}
}

func (n *Node) takeReviews() {
	if n.reviews != nil {
		n.reviews.Loaded(reviewSeat{n})
	}
}

func (n *Node) stopReviews() {
	if n.reviews != nil {
		n.reviews.End(reviewSeat{n})
	}
}

func (n *Node) askCodexReview(ctx context.Context, ix proto.Interaction) proto.Resolution {
	res, ok, err := nodeassistant.AskResumableWith(ctx, ix, n.handsOn != nil, time.Until(ix.ExpiresAt), nodeclient.ResumeRetry, time.Now,
		func(ctx context.Context, ix proto.Interaction) (proto.Resolution, bool, error) {
			if seat := n.reviewSeat(); seat.connected() {
				return seat.ask(ctx, ix)
			}
			return proto.Resolution{}, false, hooks.ErrDisconnected
		}, func(err error) bool { return errors.Is(err, hooks.ErrDisconnected) }, nil)
	if err != nil || !ok {
		return proto.Resolution{Dismiss: true}
	}
	return res
}
