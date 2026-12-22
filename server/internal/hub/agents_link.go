package hub

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/hub/machinecards"
	"github.com/nwverse/persona/server/internal/hub/startplan"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

// The Agents business is the manager's (internal/assistant, agents_*.go; docs/assistant/agent-work.md "Responsibilities"): the triage of
// an agent's turn, "Continue" after a transient model error, the wakes, the cards it opens and their answers, its switches,
// state and history; the tab names of new agents; what a new or resumed agent runs on. The hub carries it: it tells
// the manager what happened (session.turn_started / turn_ended, session.seen), shows what it reports (the snapshot's
// work on the session lists, its cards with the other interactions) and asks it to fill in a start
// (agents.start_params, agents.resume_params, agents.tab_name). While the manager is not connected the lists keep
// what it reported last (a long overdue wake no longer counts as one) and answers to its cards wait for it
// (heldActs); a start right after the hub started waits for it to connect, and without it there is no start at all:
// the computers are the manager's to reach (devices_link.go), so it is answered 503 assistant_offline.

// AgentsConfig is the manager's "agents" defaults (Hello.Agents): its manager.json's, not the hub's.
type AgentsConfig = assistantwire.AgentsConfig

// workCardTool is the tool_name of the manager's cards about an agent's turn.
const workCardTool = assistantwire.WorkCardTool

// agentWork is whether the manager is there to wait for (waitManager).
type agentWork struct {
	mu sync.RWMutex

	everUp    bool      // it connected since the hub started
	firstWait time.Time // when a start first waited for it (never connected yet)
}

// ---- telling the manager, asking it ----

// Waiting for the manager: a hub that just started takes requests (queued on its socket, the apps' replays) before its
// child has shaken hands, and one that restarts is back in a second or two. A start or a resume waits for it this
// long. Once it connected, a manager that is gone is not waited for: what follows needs it anyway (the machines are
// its), and is answered 503 assistant_offline at once.
var managerStartWait = 60 * time.Second // after the hub started, for a manager that never connected

// waitManager waits, within ctx (less a few seconds for the call that follows), for the manager to be connected,
// only while it has not connected since the hub started; false when it is not.
func (h *Hub) waitManager(ctx context.Context) bool { return h.waitManagerOf(ctx, h.defaultOwner(ctx)) }

// waitManagerOf is waitManager for manager id.
func (h *Hub) waitManagerOf(ctx context.Context, id string) bool {
	if h.busConnOf(id) != nil {
		return true
	}
	aw := &h.agentWork
	now := time.Now()
	aw.mu.Lock()
	if aw.everUp {
		aw.mu.Unlock()
		return false
	}
	if aw.firstWait.IsZero() {
		aw.firstWait = now
	}
	until := aw.firstWait.Add(managerStartWait)
	aw.mu.Unlock()
	if d, ok := ctx.Deadline(); ok && d.Add(-5*time.Second).Before(until) {
		until = d.Add(-5 * time.Second)
	}
	for time.Now().Before(until) && ctx.Err() == nil {
		time.Sleep(100 * time.Millisecond)
		if h.busConnOf(id) != nil {
			return true
		}
	}
	return h.busConnOf(id) != nil
}

// managerConnected: the manager's handshake went through. A build other than the hub's may not split the Agents
// business the same way (both triage, or neither): said in the log.
func (h *Hub) managerConnected() {
	aw := &h.agentWork
	aw.mu.Lock()
	aw.everUp = true
	aw.mu.Unlock()
	h.bus.mu.Lock()
	c := h.bus.current[assistantwire.AssistantID]
	var version string
	if c != nil {
		version = c.presence.Version
	}
	h.bus.mu.Unlock()
	if c != nil && machinecards.NodeMismatch(h.version, version) {
		h.logf("assistant: its build %q is not the hub's %q: the Agents triage may run in both or in neither", version, h.version)
	}
}

// requireStartCapability keeps the ordinary startup wait and distinguishes an offline manager from an older one.
func (h *Hub) requireStartCapability(w http.ResponseWriter, ctx context.Context, owner, capability string) bool {
	if !h.waitManagerOf(ctx, owner) {
		callErrNoRequest(w, errManagerOffline)
		return false
	}
	if !h.managerCan(owner, capability) {
		writeErrCode(w, http.StatusConflict, "manager_outdated", i18n.Err("assistant-execution.err_start_manager_outdated"))
		return false
	}
	return true
}

// Capture capability and connection together. A status update can change either
// while an HTTP request is in flight.
func (h *Hub) startConnection(owner, capability string) (*busConn, bool) {
	c, caps := h.startPeer(owner)
	return c, slices.Contains(caps, capability)
}

func (h *Hub) startPeer(owner string) (*busConn, []string) {
	h.bus.mu.Lock()
	defer h.bus.mu.Unlock()
	c := h.bus.current[owner]
	if c == nil || c.replaced {
		return nil, nil
	}
	return c, c.presence.Capabilities
}

// The pool belongs to the request's manager, even if another manager owns
// the machine. Choose reserve or the older check-only method before calling.
func (h *Hub) reserveExecutionPool(ctx context.Context, owner string, req proto.ExecutionPoolResolveRequest) (proto.ExecutionPoolResolveResult, assistantwire.ExecutionPoolReservationID, error) {
	var out assistantwire.ExecutionPoolReserveResult
	p := assistantwire.ExecutionPoolResolveParams{Request: req, Lang: string(h.contextLang(ctx))}
	conn, reserve := h.startConnection(owner, assistantwire.CapabilityExecutionPoolReserve)
	if conn == nil {
		return out.Result, "", errManagerOffline
	}
	var err error
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, busCallTimeout)
		defer cancel()
	}
	if reserve {
		err = conn.Call(ctx, assistantwire.MethodExecutionPoolReserve, p, &out)
	} else {
		err = conn.Call(ctx, assistantwire.MethodExecutionPoolResolve, p, &out.Result)
	}
	var re *rpc.Error
	if errors.As(err, &re) && re.Code == assistantwire.CodeBadRequest {
		err = &startRefused{re.Message}
	}
	return out.Result, out.ReservationID, assistantOffline(err)
}

// releaseExecutionPoolSlot releases a pool slot reservation minted by reserveExecutionPool. Best effort: uses a fresh
// bounded context so client disconnects still free the slot; a lost hub is covered by the manager's reservation TTL.
// machine and sid name the session the reservation started ("" none): the manager then counts it as that pool's own.
func (h *Hub) releaseExecutionPoolSlot(owner string, id assistantwire.ExecutionPoolReservationID, machine, sid string) {
	if id == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var out assistantwire.ExecutionPoolReleaseResult
	err := h.callBus(ctx, owner, assistantwire.MethodExecutionPoolRelease, assistantwire.ExecutionPoolReleaseParams{
		ReservationID: id,
		MachineID:     wireids.MachineID(machine),
		SessionID:     wireids.SessionID(sid),
	}, &out)
	if err != nil && !errors.Is(err, errBusOffline) {
		h.logf("pool release %s on %s: %v", id, owner, err)
	}
}

// poolSlotSettleWait bounds how long an async HTTP start holds its pool reservation while waiting for the session to
// settle out of Starting (matches the manager's reservation TTL).
var poolSlotSettleWait = 4 * time.Minute

// Pool reservations and legacy model notifications both wait for a terminal row.
func (h *Hub) settledStart(machine, sid string, wait time.Duration) (proto.Session, bool) {
	for end := time.Now().Add(wait); time.Now().Before(end); time.Sleep(startSettlePoll) {
		if m := h.localMachine(machine); m != nil {
			if s, ok := m.session(sid); ok && !s.Starting {
				return s, true
			}
		}
	}
	return proto.Session{}, false
}

func (h *Hub) releasePoolSlotOnceSettled(owner, machine, sid string, id assistantwire.ExecutionPoolReservationID) {
	h.settledStart(machine, sid, poolSlotSettleWait)
	h.releaseExecutionPoolSlot(owner, id, machine, sid)
}

// attachSessionLinks has the manager keep the links a start asked for (POST /api/v1/sessions parent and links): all of
// them or none. The session runs either way, so the start's answer carries the error for the caller to attach them again.
func (h *Hub) attachSessionLinks(ctx context.Context, owner, machineID, sessionID string, links []proto.EntityLinkInput) error {
	if len(links) == 0 || machineID == "" || sessionID == "" {
		return nil
	}
	err := errBusOffline
	if h.waitManagerOf(ctx, owner) {
		var out map[string]any
		err = h.asstOf(owner).call(ctx, assistantwire.MethodEntitySessionLinks, assistantwire.EntitySessionLinksParams{
			Session: proto.SessionEntityRef(machineID, sessionID),
			Links:   links,
		}, &out)
	}
	if err != nil {
		h.logf("session links %s/%s: %v", machineID, sessionID, err)
	}
	return err
}

// agentStartParams selects the protocol once, on the connection that will take
// the request. The manager cannot replace the admitted input in a typed plan.
func (h *Hub) agentStartParams(ctx context.Context, owner string, m *Machine, p sessionStartRequest, params map[string]any, nameFrom string, start assistantwire.StartKey) (note string, results *busConn, err error) {
	if !h.waitManagerOf(ctx, owner) {
		return "", nil, errManagerOffline
	}
	conn, caps := h.startPeer(owner)
	if conn == nil || h.machineOwner(m.cfg.ID) != owner {
		return "", nil, errManagerOffline
	}
	req := assistantwire.AgentStartParams{MachineID: m.cfg.ID, Start: start, NameFrom: nameFrom, Lang: string(h.contextLang(ctx))}
	if p.TodoID == "" && slices.Contains(caps, assistantwire.CapabilityAgentStartPlan) {
		if slices.Contains(caps, assistantwire.CapabilityAgentStartResults) {
			results = conn
		}
		req.Plan = &assistantwire.AgentStartIntent{
			AgentStartSelection: assistantwire.AgentStartSelection{
				Launcher: p.Launcher, Model: p.Model, Effort: p.Effort, AgentType: assistantwire.AgentRuntime(p.AgentType),
				Host: p.Host, Async: p.Async, Speed: p.Speed, PermissionMode: p.PermissionMode, TabName: p.TabName,
			},
			Runtime: p.Runtime, Channel: p.Channel, Tier: p.Tier, Capability: p.Capability, Cwd: p.Cwd,
			ResumeSessionID: wireids.SessionID(p.ResumeSessionID),
			RequireLauncher: params["require_launcher"] == true, LauncherDefaultEffort: p.LauncherDefaultEffort,
			WorkSession: p.WorkSession, ModelAliases: p.ModelAliases, Orchestrator: p.Orchestrator,
			ServiceTier: p.ServiceTier, Ultracode: p.Ultracode != nil && *p.Ultracode, Goal: p.Goal,
			ConfiguredAgents: make(map[string]string, len(m.cfg.Launchers)),
		}
		for _, l := range m.cfg.Launchers {
			req.Plan.ConfiguredAgents[l.Name] = l.AgentType
		}
		var plan assistantwire.AgentStartPlan
		err = conn.Call(ctx, assistantwire.MethodAgentStartParams, req, &plan)
		if err == nil {
			req.Params = params
			err = startplan.Apply(req, plan)
			note = plan.LauncherNote
		}
	} else {
		var res struct {
			Params       map[string]any `json:"params"`
			LauncherNote string         `json:"launcher_note"`
		}
		inferred := configuredAgent(m, p.Launcher)
		if p.AgentType == "" && inferred != "" {
			params["agent_type"] = inferred
		}
		req.Params = params
		err = conn.Call(ctx, assistantwire.MethodAgentStartParams, req, &res)
		if err == nil && res.Params != nil {
			clear(params)
			maps.Copy(params, res.Params)
		}
		launcher, _ := params["launcher"].(string)
		agent, _ := params["agent_type"].(string)
		if agent == "" || p.AgentType == "" && launcher != p.Launcher && agent == inferred {
			agent = configuredAgent(m, launcher)
			req.SetOption("agent_type", agent)
		}
		params["async"] = assistantwire.CanStartAsync(params["async"] == true, p.ResumeSessionID, launcher, agent)
		note = res.LauncherNote
	}
	var re *rpc.Error
	switch {
	case errors.As(err, &re) && re.Code == assistantwire.CodeBadRequest:
		return "", nil, &startRefused{re.Message}
	case errors.Is(err, errBusOffline):
		return "", nil, fmt.Errorf("%s: %w", m.cfg.ID, errManagerOffline)
	}
	return note, results, err
}

// startRefused is the manager's refusal of a start (the request itself is wrong: 400).
type startRefused struct{ msg string }

func (e *startRefused) Error() string { return e.msg }

// applyResumeLauncher adds "New agent"'s launcher and model to p, a message that resumes sid on m (the manager's
// agents.resume_params: asked with no params, what it answers goes over p's). Without the manager nothing is added:
// the send that follows goes through it too and is answered 503 assistant_offline.
func (h *Hub) applyResumeLauncher(ctx context.Context, m *Machine, sid string, p map[string]any) {
	var res struct {
		Params map[string]any `json:"params"`
	}
	err := errBusOffline
	if owner := h.sessionOwner(m.cfg.ID, sid); h.waitManagerOf(ctx, owner) {
		err = h.asstOf(owner).call(ctx, assistantwire.MethodAgentResumeParams, assistantwire.AgentResumeParams{MachineID: m.cfg.ID,
			SessionID: sid, Params: map[string]any{}}, &res)
	}
	if err != nil {
		h.logf("resume %s: the manager did not say what it runs on: %v", sid, err)
		return
	}
	for _, k := range []string{"launcher", "model", "effort", "model_fingerprint", "proc_fingerprint"} {
		if v, ok := res.Params[k]; ok {
			p[k] = v
		}
	}
}

// autoTabName is a short name for the herdr tab of a new agent, from its first message (the manager's
// agents.tab_name). "" when there is no message, or no name came: the node names it agent-<n>.
func (h *Hub) autoTabName(ctx context.Context, prompt string) string {
	cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if !h.waitManager(cctx) {
		return ""
	}
	res, err := callAssistant(cctx, h.asst(), assistantwire.AgentTabNameMethod, assistantwire.AgentTabNameParams{Prompt: prompt})
	if err != nil {
		h.logf("tab name: %v", err)
		return ""
	}
	return res.Name
}

// startSettleWait is how long the hub watches a start the node answered before it ran (async) for how it went: longer
// than a start may take on the node (node/claudeready.go startWait), within the time a failed one stays listed with its
// error (node/starting.go startFailedFor). startSettlePoll is how often it looks.
const (
	startSettleWait = 10 * time.Minute
	startSettlePoll = 250 * time.Millisecond
)

// Older managers still rely on the Hub to wait before sending models.used.
func (h *Hub) modelUsedOnceStarted(owner, machine, sid, launcher, model string) {
	if s, ok := h.settledStart(machine, sid, startSettleWait); ok && s.StartError == "" && s.StartErrorCode == "" {
		h.modelUsed(owner, machine, launcher, model)
	}
}

// modelUsed tells the manager of machine that model, picked in an app, ran there with launcher (models.used, #1644):
// a start, a running session's switch or a message to an assistant conversation that went through with it. The
// manager remembers an id the launcher's own /model list does not have and offers it there again. Best effort: a
// manager that is away misses it, an older one ignores it.
func (h *Hub) modelUsed(owner, machine, launcher, model string) {
	model = strings.TrimSpace(model)
	if launcher == "" || model == "" {
		return
	}
	err := h.notifyBus(owner, assistantwire.EventModelUsed, assistantwire.ModelUsed{MachineID: machine, Launcher: launcher, Model: model})
	if err != nil && !errors.Is(err, errBusOffline) {
		h.logf("model used %s on %s: %v", launcher, machine, err)
	}
}
