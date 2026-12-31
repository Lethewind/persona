package hub

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/hub/clientop"
	"github.com/nwverse/persona/server/internal/hub/federation"
	"github.com/nwverse/persona/server/internal/hub/httpauth"
	"github.com/nwverse/persona/server/internal/hub/publicshare"
	"github.com/nwverse/persona/server/internal/hub/pushburst"
	"github.com/nwverse/persona/server/internal/hub/routeowner"
	"github.com/nwverse/persona/server/internal/hub/transcripttext"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/managerconf"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// The assistant (internal/assistant) is a process of its own on the bus (docs/assistant/assistant.md "Boundary with hub"); the hub
// starts it beside itself (assistant_process.go). This file is the hub's end: assistantLink answers the assistant's
// calls (manager.hello, device.call, app.call, notify.request, manager.snapshot, ws.broadcast; registered on the bus
// below) with the hub's own functions, the hub keeps the snapshot the assistant last reported (the session lists the
// apps get are decorated with it), and assistantRemote is what the hub asks of the assistant, as messages on its
// connection. The hub never runs the assistant's code.

// assistantState is what one manager last reported and was told: h.assistant is the assistant the hub starts
// (assistantwire.AssistantID), every other manager has its own (manager_state.go).
type assistantState struct {
	mu              sync.RWMutex
	got             bool // a snapshot came in
	profileReported bool // a snapshot carried a profile in this hub process
	epoch           string
	seq             uint64
	sessions        map[string]assistantwire.SessionView // by session id, guarded by mu
	profile         *assistantwire.Profile               // its settings, possibly restored from the database (assistant_profile.go)

	toolsMu sync.Mutex
	tools   []proto.Tool // its MCP tools (assistant.tools), asked for when it connects
	// toolsFresh: tools were asked for since it last connected (another manager's are asked when needed).
	toolsFresh bool

	helloMu       sync.Mutex
	lastHello     string                 // the hello answer it last got (manager.hello, manager.updated), as JSON
	updating      atomic.Bool            // a manager.updated check is on its way
	skipTaskDelay atomic.Bool            // tests: settle tasks immediately for this hub's assistant
	replyNotices  transcripttext.Notices // what the managers' feeds said of placeholders' recovery notices (http.go)
	tasks         federation.Validators  // which manager answers each merged task list was built from (task_reads.go)
}

// authorizeProjectTodo asks the managers whose ptc_ credential tok is (httpauth/ptc.go); the verdict's manager decides.
func (h *Hub) authorizeProjectTodo(ctx context.Context, tok string) (principal, bool, error) {
	v, id, err := httpauth.PTCAsk(ctx, tok, h.listManagers, h.busConnOf, func(err error) bool { return errors.Is(err, errBusOffline) })
	if v == nil {
		return principal{}, false, err
	}
	return principal{ID: "ptc:" + string(v.CredentialID), Name: "project-todo", Role: httpauth.PTCRole, Manager: id, ptc: v}, true, nil
}

// assistantRoutesRelayed relays the apps' requests on the assistant's routes to it (http.request, forwardHTTP: the
// caller's role goes with them); while it is not connected they are answered 503 assistant_offline.
func (h *Hub) assistantRoutesRelayed(api *http.ServeMux) {
	for _, pattern := range assistantwire.Routes {
		if slices.Contains(assistantwire.ReactionRoutes, pattern) {
			api.HandleFunc(pattern, httpauth.ReactionHandler(func(r *http.Request) (string, bool) {
				p := principalOf(r.Context())
				return p.Role, userDeviceWrite(p)
			}, h.scopedPublicSession, h.sessionOwner, h.forwardHTTP))
			continue
		}
		if httpauth.PTCRouteAllowed(pattern) { // an integration route: a ptc_ principal, to the manager that vouched for it
			api.HandleFunc(pattern, httpauth.PTCOnly(func(r *http.Request) (string, bool) { p := principalOf(r.Context()); return p.Manager, p.ptc != nil }, h.forwardHTTP))
			continue
		}
		if isUIPlacementsRoute(pattern) {
			api.HandleFunc(pattern, h.forwardUIPlacements)
			continue
		}
		switch pattern {
		case assistantwire.RouteHealthCatalogMedia:
			api.HandleFunc(pattern, h.forwardHealthCatalogMedia)
			continue
		case assistantwire.RouteCapabilityInspect, assistantwire.RouteWorkspaceReclaimSummary, assistantwire.RouteWorkspaceReclaimRun:
			api.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
				if !h.requireStorageFullRole(w, r) {
					return
				}
				h.forwardOwned(w, r, h.byRequest)
			})
			continue
		case assistantwire.RouteMachineGitStorage, assistantwire.RouteMachineReclaim:
			api.HandleFunc(pattern, h.forwardMachineGitStorage())
			continue
		case assistantwire.RouteSettingsCopyPreview, assistantwire.RouteSettingsCopy:
			api.HandleFunc(pattern, h.forwardSettingsCopy)
			continue
		case assistantwire.RouteModelOverrideReset, assistantwire.RouteModelOverrideRestore:
			api.HandleFunc(pattern, h.forwardModelOverrideWrite)
			continue
		case assistantwire.RouteModelSwitchAll:
			api.HandleFunc(pattern, h.forwardModelSwitchAll)
			continue
		case assistantwire.RouteTaskList:
			api.HandleFunc(pattern, h.mergeTaskList)
			continue
		case assistantwire.RouteTaskRevision:
			api.HandleFunc(pattern, h.mergeTaskRevision)
			continue
		case assistantwire.RouteTaskDetail, assistantwire.RouteTaskTimeline, assistantwire.RouteTaskImage:
			api.HandleFunc(pattern, h.forwardTaskRead)
			continue
		}
		if slices.Contains(assistantwire.TaskWriteRoutes, pattern) {
			api.HandleFunc(pattern, h.taskWriteRelay(pattern))
			continue
		}
		if pattern == "GET /api/v1/sessions/archived" || pattern == "POST /api/v1/sessions/{mid}/{sid}/archive" || pattern == "POST /api/v1/sessions/{mid}/{sid}/unarchive" {
			api.HandleFunc(pattern, h.forwardAgentArchives)
			continue
		}
		if pattern == assistantwire.RouteAgentIdleArchive || pattern == assistantwire.RouteAgentIdleArchiveAudit {
			api.HandleFunc(pattern, h.forwardAgentManagerCap(assistantwire.CapabilityAgentSessionIdleArchive, "agent_idle_archive_unsupported"))
			continue
		}
		if pattern == assistantwire.RouteAgentHiddenList || pattern == assistantwire.RouteAgentHide || pattern == assistantwire.RouteAgentUnhide {
			api.HandleFunc(pattern, h.forwardAgentManagerCap(assistantwire.CapabilityAgentSessionVisibility, "agent_visibility_unsupported"))
			continue
		}
		if pattern == "POST /api/v1/sessions/{mid}/{sid}/autoname" { // a full device, a capable owner (agent_autoname.go)
			api.HandleFunc(pattern, h.forwardAgentAutoname)
			continue
		}
		if pattern == assistantwire.RouteOutboundAdaptTone || pattern == assistantwire.RouteOutboundDocBrief {
			api.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
				if !userDeviceWrite(principalOf(r.Context())) {
					writeErrCode(w, http.StatusForbidden, httpauth.CodeMessagingWriteNeedsDevice, httpauth.ErrMessagingWriteNeedsDevice)
					return
				}
				h.forwardOwned(w, r, h.byRequest)
			})
			continue
		}
		if pattern == todoRevisionRoute { // the pushed read's cheap validator, merged over every manager
			api.HandleFunc(pattern, h.mergeTodoRevision)
			continue
		}
		if key, ok := mergedLists[pattern]; ok { // the todos: every manager's
			api.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) { h.mergeList(w, r, key, h.forwardHTTP) })
			continue
		}
		if pattern == todoPlacesRoute || pattern == assistantwire.TaskWorkspaceWave0Places { // the To-dos places: every manager's, joined (todo_view.go); the module alias is the same read
			api.HandleFunc(pattern, h.mergeTodoPlaces)
			continue
		}
		if pattern == "POST /api/v1/assistant/conversations" {
			api.HandleFunc(pattern, h.startConversationOnce())
			continue
		}
		if pattern == "POST /api/v1/task-plans/{id}/start" || pattern == assistantwire.RoutePlanPermissionStart {
			api.HandleFunc(pattern, h.startPlanRelayed())
			continue
		}
		by := h.byRequest
		switch {
		case pattern == directionSessionFilingRoute:
			// The selected/default manager owns the direction book. Its 404 for a session on another
			// manager's computer is the route's contract, not a reason to relay to that computer's manager.
			by = h.byRequest
		case strings.Contains(pattern, "/machines/{mid}/"):
			by = h.byMachine
		case routeowner.NamesExecutionMachine(pattern):
			by = h.byExecutionMachine
		case strings.Contains(pattern, "/sessions/{mid}/{sid}/") || strings.Contains(pattern, "/assistant/conversations/{mid}/{sid}/"):
			by = h.bySession
		case strings.Contains(pattern, "/assistant/conversations/{id}"):
			by = h.byConversation
		case routeowner.TodoOwnerRoute(pattern):
			by = h.byTodo
		}
		if kind := clientop.GroupKind(pattern); kind != "" {
			api.HandleFunc(pattern, h.conversationGroupWrite(kind, by))
			continue
		}
		var relay http.HandlerFunc = func(w http.ResponseWriter, r *http.Request) { h.forwardOwned(w, r, by) }
		todoKind, todoReceipt := todoReceiptRoutes[pattern]
		if todoReceipt { // relayed as a send: one cut off on the way may have been taken (todo_receipts.go)
			relay = h.todoRelay(todoKind, by)
		}
		if pattern == "POST /api/v1/assistant/conversations/{id}/aside" {
			relay = func(w http.ResponseWriter, r *http.Request) {
				if id, ok := h.owner(w, r, by); ok && httpauth.GuardAsideImages(w, r, h.busConnOf(id) == nil || h.managerCan(id, assistantwire.CapabilityAssistantAsideImages)) {
					h.forwardHTTP(w, r, id)
				}
			}
		}
		if pattern == "POST /api/v1/sessions/{mid}/{sid}/unread-promote" {
			next := relay
			relay = h.extensionControllable(func(w http.ResponseWriter, r *http.Request) {
				if restrictedAgentData(r) {
					if m := h.localMachine(r.PathValue("mid")); m != nil {
						if s, ok := m.session(r.PathValue("sid")); !ok || s.Archived {
							writeErr(w, http.StatusNotFound, errDeleteUnknown)
							return
						}
					}
				}
				next(w, r)
			})
		}
		if pattern == "GET /api/v1/machines/{mid}/launchers/{name}/start-options" {
			next := relay
			relay = h.withMachine(func(w http.ResponseWriter, r *http.Request, m *Machine) {
				if h.isRevokedID(m.cfg.ID) {
					writeErrCode(w, http.StatusForbidden, "machine_revoked", errors.New("machine is revoked"))
					return
				}
				if h.machineUntrusted(m.cfg.ID) {
					writeErrCode(w, http.StatusConflict, "machine_pending", errors.New("Confirm this computer before starting a session."))
					return
				}
				next(w, r)
			})
		}
		if slices.Contains(storedTerminalTexts, pattern) {
			relay = h.withoutTerminalControls(relay)
		}
		if receipt, ok := assistantwire.RecordingBodyIDReceipt(pattern); ok {
			relay = clientop.OwnedReceipt(func(w http.ResponseWriter, r *http.Request) (string, bool) { return h.owner(w, r, by) }, withManager, func(next http.HandlerFunc) http.HandlerFunc { return h.withBodyIDReceipt(string(receipt.Kind), next) }, func(w http.ResponseWriter, r *http.Request) { h.forwardHTTP(w, r, managerOfContext(r)) })
		}
		if todoReceipt {
			relay = h.withTodoReceipt(todoKind, relay) // todo_receipts.go
		}
		api.HandleFunc(pattern, relay)
	}
}

// storedTerminalTexts are the assistant's routes that keep text it later puts in an agent's prompt (a todo, its
// decisions, a knowledge-base entry): an extension's token may not send terminal control characters on them either.
var storedTerminalTexts = []string{
	"POST /api/v1/todos", "PATCH /api/v1/todos/{id}", "POST /api/v1/todos/{id}/decisions", assistantwire.RouteTodoCancel,
	assistantwire.RouteTaskCreate, assistantwire.RouteTaskEdit, assistantwire.RouteTaskCancel, assistantwire.RouteTaskRecordDecision,
	"PUT /api/v1/kb/{kind}/{id}", "PUT /api/v1/kb/docs/{id}/content",
}

// Bind the receipt and the relay to the same manager. A replacement connection must advertise its own
// deduplication support before it can reconcile a lost reply with the original operation ID.
func (h *Hub) startConversationOnce() http.HandlerFunc {
	receipt := h.withClientOp("assistant_start", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Persona-Op-Id") != "" {
			r = r.WithContext(context.WithoutCancel(r.Context()))
		}
		h.forwardSend(w, r, managerOfContext(r))
	})
	return func(w http.ResponseWriter, r *http.Request) {
		id, ok := h.owner(w, r, h.byRequest)
		if !ok {
			return
		}
		r = withManager(withHumanStart(r), id) // a person's own app: its first message is theirs (secret_handoff.go)
		if legacyAppOwner(r.Context()) {
			r = r.WithContext(assistantwire.WithReplyInput(r.Context()))
		} else if !h.peerComponent().IsMember() && personSent(r.Context()) {
			if caller, tokenHash, ok := h.admitOwnerDevice(r); ok {
				proof := h.mintTurnStartProof(id, tokenHash, caller)
				defer h.deleteTurnStartProof(proof)
				r = withShareTurnStartProof(r, proof)
			}
		}
		turnDone, ok := h.waitHandoverHoldTurnHTTP(w, r, id, false)
		if !ok {
			return
		}
		r, finish := clientop.WithStartTurn(r, turnDone)
		defer finish()
		h.bus.mu.Lock()
		c := h.bus.current[id]
		if c == nil || c.replaced {
			h.bus.mu.Unlock()
			writeErrCode(w, http.StatusServiceUnavailable, assistantwire.CodeAssistantOffline, errAssistantOffline)
			return
		}
		caps := c.presence.Capabilities
		target := managerHTTPConnection{conn: c, bodyStream: slices.Contains(caps, assistantwire.CapabilityHTTPBodyStream)}
		canReconcile := slices.Contains(caps, assistantwire.CapabilityAssistantStartOpID)
		h.bus.mu.Unlock()
		if !h.checkAssistantStartServiceTier(w, r, id) {
			return
		}
		if r.Header.Get("X-Persona-Op-Id") != "" {
			r = withManagerHTTPConnection(r, target)
			r = r.WithContext(context.WithValue(r.Context(), assistantStartOpIDKey{}, canReconcile))
		}
		receipt(w, r)
	}
}

func (h *Hub) startPlanRelayed() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, ok := h.owner(w, r, h.byRequest)
		if !ok {
			return
		}
		if !h.peerComponent().IsMember() && personSent(r.Context()) && !legacyAppOwner(r.Context()) {
			if planID := strings.TrimSpace(r.PathValue("id")); planID != "" {
				if caller, tokenHash, ok := h.admitOwnerDevice(r); ok {
					proof := h.mintPlanStartProof(id, planID, tokenHash, caller)
					defer h.deletePlanStartProof(proof)
					r = withSharePlanStartProof(r, proof)
				}
			}
		}
		h.forwardHTTP(w, r, id)
	}
}

// assistantLink is the hub's side of assistant.Hub: the bus handlers below answer each call with its ...From method
// for the manager that made it (the tests' in-process forms are in assistant_link_helpers_test.go).
type assistantLink struct{ h *Hub }

// Hello is what of the hub's own the manager needs: the machines and where the hub would run the assistant, the
// cards' switches and the finished push's timings (hub.json's, the hub's), the user's language. The manager's own
// sections (owner, notes, agents, kb, models, a card's wait) are in its manager.json, not here (docs/operations/config.md
// "manager.json").
func (l assistantLink) Hello(ctx context.Context) (assistantwire.Hello, error) {
	out := l.helloBase()
	out.QuietPush, out.PushGradingCards, out.PushGrading = l.h.pushGradingForHello(ctx, assistantwire.AssistantID)
	return out, nil
}

func (l assistantLink) helloBase() assistantwire.Hello {
	h := l.h
	// SecretHandoffGate: this hub checks who approves a hand-off card (secret_handoff.go). ArchivedApart: it takes a
	// machine's archived rows apart from its list (fleet.archived, fleet_link.go). TodoAnswerDelivery: it settles the
	// receipts of recorded answers (todo.answer_delivery, todo_receipts.go).
	out := assistantwire.Hello{Locale: string(h.userLang()), SecretHandoffGate: true, ArchivedApart: true, ApprovalMirrors: true, UIPlacementHubScope: h.hubID(),
		SessionsPageBytes: h.busMaxMessage(), SessionsPatch: proto.DecodeChangedSessions, IncompleteSessions: true, TodosTold: proto.DecodeChangedSessions, ContextViewPush: true, QuestionBodyPush: true, TodoAnswerDelivery: true,
		ModelOverrideWrites: true, ModelSwitchAll: true, NotifyOccurrences: true, UnverifiedP0Held: true, LookBundles: true, SlimSnapshot: true, ArchivedPatch: true, CacheInvalidationEvents: true}
	if m, ok := h.mutesEvent(); ok { // the hub's mutes, before the manager pushes anything (fleet_link.go)
		out.Mutes = m.Mutes
	}
	if p, ok := h.pinsEvent(); ok { // the hub's pins, for Agents Highlights ranking (fleet_link.go)
		out.Pins = p.Pins
	}
	if d, ok := h.deletedSessionsEvent(); ok { // the hub's session deletion notes (fleet_link.go, #21216)
		out.DeletedSessions = d.Deleted
	}
	if h.cfg == nil {
		return out
	}
	// The address the apps are told the hub's links start with (hello.go): the managers write theirs from it (#36081).
	out.PublicURL = strings.TrimRight(strings.TrimSpace(h.cfg.PublicURL), "/")
	out.Assistant = assistantwire.Placement{MachineID: h.defaultAssistantMachine(), Standby: h.peerComponent().IsMember() || h.admin.dr.Quarantined(), DRQuarantine: h.admin.dr.Quarantined()}
	out.Assistant.Machines = h.machineIDs()
	out.PersonaView, out.HTMLViews = true, true // for a manager from before #5509, which still reads them
	if !h.assistant.skipTaskDelay.Load() {
		out.DoneDelayMS = h.cfg.Notify.doneDelay().Milliseconds()
	}
	// The finished push's timings: the manager's to apply (fleet_push.go there).
	out.Notify = assistantwire.NotifyTimings{DoneDelayMS: out.DoneDelayMS,
		LongTurnMS: h.cfg.Notify.longTurn().Milliseconds(), BackgroundHoldMS: h.cfg.Notify.backgroundHold().Milliseconds()}
	out.Models = h.hubModels() // the launchers hub.json's machines add (assistant_models.go)
	return out
}

func (h *Hub) pushGradingForHello(ctx context.Context, id string) (bool, *assistantwire.PushGradingCards, *assistantwire.PushGradingSnapshot) {
	if h == nil || h.push == nil {
		return false, nil, nil
	}
	cfg, baseCfg := h.push.EffectiveGradingFor(ctx, id)
	if !cfg.Enabled {
		return false, nil, nil
	}
	reasons := slices.Clone(cfg.Cards.EscalateReasons)
	if reasons == nil {
		reasons = []string{}
	}
	cards := &assistantwire.PushGradingCards{
		SupervisorHold:  cfg.Cards.SupervisorHold,
		EscalateReasons: reasons,
		HoldConclusions: cfg.Cards.HoldConclusions,
		HoldAcceptance:  cfg.Cards.HoldAcceptance,
		DecisionLevel:   cfg.Cards.DecisionLevel,
		ReportLevel:     cfg.Cards.ReportLevel,
	}
	return true, cards, &assistantwire.PushGradingSnapshot{
		Effective: pushburst.WireGradingEffective(cfg),
		Base:      pushburst.WireGradingEffective(baseCfg),
	}
}

// deviceCallFrom answers device.call from manager from: the machines it lists are its own (the others' are in "others":
// known, not its to use).
func (l assistantLink) deviceCallFrom(ctx context.Context, from string, p assistantwire.DeviceCall) (json.RawMessage, error) {
	h := l.h
	if p.Device == assistantwire.DeviceAll {
		switch p.Method {
		case assistantwire.DeviceDevicesList:
			list := []assistantwire.Device{}
			others := []string{} // ids the hub knows that are not listed: untrusted for now, or absorbed by another entry
			for _, m := range h.machinesNow() {
				if h.machineUntrusted(m.cfg.ID) || h.isRevokedID(m.cfg.ID) || h.machineOwner(m.cfg.ID) != from { // none of these (machine_trust.go, ownership.go)
					others = append(others, m.cfg.ID)
					continue
				}
				m.mu.Lock()
				online, info, detail := m.online, m.info, m.err
				m.mu.Unlock()
				computer, browser, _ := h.extrasOf(m)
				list = append(list, assistantwire.Device{ID: m.cfg.ID, Name: m.name(), Kind: m.kind(), SSHHost: m.cfg.SSHHost, Home: info.Home,
					HomeReal: info.HomeReal, DataDir: info.DataDir, Online: online, Reachable: m.reachable(), Version: info.Version, StatusTimedOut: !online && proto.MachineStatusTimedOut(detail),
					ModelConfiguration: info.ModelConfiguration, ClaudeVersion: info.ClaudeVersion, Engine: startEngine(info),
					BrowserDesktop:   proto.MacBrowserDesktop(info.OS, browser, computer),
					TaskInstructions: info.Protocol > 0 && slices.Contains(info.Capabilities, nodeproto.TaskInstructions), StartIdempotency: info.Protocol > 0 && slices.Contains(info.Capabilities, nodeproto.StartIdempotency),
					ScratchWorkspace: info.Protocol > 0 && slices.Contains(info.Capabilities, nodeproto.ScratchWorkspace), SpaceWorkspace: info.Protocol > 0 && slices.Contains(info.Capabilities, nodeproto.SpaceWorkspace),
					ExternalInventory: info.Protocol > 0 && slices.Contains(info.Capabilities, nodeproto.ExternalLauncherInventory),
					RepoAdapters:      online && info.Protocol > 0 && slices.Contains(info.Capabilities, nodeproto.RepoAdapters),
					TodoCreationID:    info.Protocol > 0 && slices.Contains(info.Capabilities, nodeproto.TodoCreationID), BoundaryConstraints: info.Protocol > 0 && slices.Contains(info.Capabilities, nodeproto.BoundaryConstraints)})
			}
			d := &h.devices
			d.mu.Lock()
			for from := range d.absorbed {
				others = append(others, from)
			}
			d.mu.Unlock()
			// complete: the list is every machine there is (from reported its own and the pending computers were
			// read), so an id in neither it nor others was removed.
			return json.Marshal(map[string]any{"devices": list, "phone_online": h.phoneClient() != nil,
				"complete": h.devicesUpFor(from) && !h.trustUnknown(), "others": others, "apps": h.clientAppList(ctx)})
		case assistantwire.DeviceInteractionsList:
			list := []proto.Interaction{}
			cards, _ := h.reported.cards.Snapshot()
			for _, ix := range cards {
				// A manager reconnects authoritative operations; display copies belong only in app snapshots.
				if ix.MirrorOf == "" && cmp.Or(ix.Manager, assistantwire.AssistantID) == from && h.cardAllowed(from, ix) {
					list = append(list, ix)
				}
			}
			return json.Marshal(map[string]any{"interactions": list})
		}
	}
	m := h.localMachine(p.Device)
	if m == nil || h.machineUntrusted(m.cfg.ID) || h.isRevokedID(m.cfg.ID) {
		return nil, rpc.NotSent(noDevice(p.Device))
	}
	// The node is reached only while the machine is still from's (busNode.Call checks it again as it sends): a move
	// after the check does not make this call reach the new manager's node.
	ctx = withCaller(ctx, from)
	if out, ok, err := h.channelsDeviceCall(ctx, m, p); ok { // following a turn, sending once (assistant_channels.go)
		return out, err
	}
	switch p.Method {
	case assistantwire.DeviceInteractionsList:
		if h.machineOwner(m.cfg.ID) != from {
			return nil, noDevice(p.Device)
		}
		list := []proto.Interaction{}
		cards, _ := h.reported.cards.Snapshot()
		for _, ix := range cards {
			// A manager reconnects authoritative operations; display copies belong only in app snapshots.
			if ix.MirrorOf == "" && (ix.MachineID == "" || ix.MachineID == m.cfg.ID) && cmp.Or(ix.Manager, assistantwire.AssistantID) == from && h.cardAllowed(from, ix) {
				list = append(list, ix)
			}
		}
		return json.Marshal(map[string]any{"interactions": list})
	case assistantwire.DeviceSessionsList:
		list := h.decorated(m)
		if h.machineOwner(m.cfg.ID) != from { // moved while it was read
			return nil, noDevice(p.Device)
		}
		return json.Marshal(map[string]any{"sessions": list, "muted": h.mutedSessions(m.cfg.ID, list)})
	case assistantwire.DeviceSessionGet:
		var a struct {
			SessionID string `json:"session_id"`
		}
		if err := json.Unmarshal(p.Params, &a); err != nil {
			return nil, err
		}
		s, ok := m.session(a.SessionID)
		if h.machineOwner(m.cfg.ID) != from { // moved while it was read
			return nil, noDevice(p.Device)
		}
		if ok {
			s.Assistant = m.isAssistant(s)
			if s.Assistant {
				s.Space = assistantSpace(s.Cwd)
			}
		}
		return json.Marshal(map[string]any{"session": s, "ok": ok})
	}
	if strings.HasPrefix(p.Method, "task.workspace.") && p.Method != "task.workspace.capabilities" || p.Method == devicewire.MethodStartBackendSession {
		identity := p.Params
		if p.Method == devicewire.MethodStartBackendSession {
			var in struct {
				Workspace json.RawMessage `json:"backend_workspace"`
			}
			if err := json.Unmarshal(identity, &in); err != nil {
				return nil, rpc.NotSent(err)
			}
			identity = in.Workspace
		}
		var named struct {
			Plan struct {
				Source struct {
					Manager   string `json:"manager"`
					MachineID string `json:"machine_id"`
				} `json:"source"`
			} `json:"plan"`
		}
		if json.Unmarshal(identity, &named) != nil || named.Plan.Source.Manager != from || named.Plan.Source.MachineID != p.Device {
			return nil, rpc.NotSent(&rpc.Error{Code: "invalid_params", Message: "workspace routing identity mismatch"})
		}
	}
	if p.Method == "session.items" && isBackfillItemsParams(p.Params) {
		release, err := h.acquireBackfillRead(ctx, m)
		if err != nil {
			return nil, err
		}
		defer release()
	}
	if devicewire.IsSessionStart(p.Method) {
		m.mu.Lock()
		todoCap := m.info.Protocol > 0 && slices.Contains(m.info.Capabilities, nodeproto.TodoCreationID)
		m.mu.Unlock()
		if !todoCap {
			ctx = withLegacyTodoStart(ctx)
		} else {
			ctx = withAllowTodoCreationID(ctx)
			if p.ShareDelegation != nil && !publicshare.RawParamsHaveResume(p.Params) {
				if res := h.verifyShareDelegation(ctx, from, m.cfg.ID, *p.ShareDelegation); res.Verified {
					ctx = withVerifiedDelegatedShare(ctx, res)
				}
			}
		}
	}
	var out json.RawMessage
	if err := m.call(ctx, p.Method, p.Params, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// appCallFrom answers app.call from manager from: one naming a machine only on a machine of its own (ownership.go), and
// what concerns a manager (its settings, its extensions' pushes) is from's.
func (l assistantLink) appCallFrom(ctx context.Context, from string, p assistantwire.AppCall) (json.RawMessage, error) {
	h := l.h
	var named struct {
		MachineID string `json:"machine_id"`
	}
	_ = json.Unmarshal(p.Params, &named)
	if named.MachineID != "" && h.machineOwner(named.MachineID) != from {
		return nil, h.otherManagersMachine(named.MachineID, fmt.Sprintf("%s on machine %q: another manager's",
			clip(p.Method, 64), clip(named.MachineID, 64)))
	}
	if out, ok, err := h.assistantAppCall(ctx, from, p); ok { // assistant_apps.go
		return out, err
	}
	if out, ok, err := h.extAppCall(ctx, from, p); ok { // what the manager's extensions ask of the hub (extensions_link.go)
		return out, err
	}
	if out, ok, err := h.fleetAppCall(ctx, from, p); ok { // what the hub still runs for the nodes (fleet_link.go)
		return out, err
	}
	if p.Method == assistantwire.AppTool {
		return h.appTool(ctx, from, p.AppID, p.Params)
	}
	return nil, fmt.Errorf("app %s has no method %s", p.AppID, p.Method)
}

// appTool runs the one of the assistant's tools that is still the hub's to run for manager from: the hub's own
// settings (persona_settings without the assistant's, settings_tool.go there).
func (h *Hub) appTool(ctx context.Context, from, app string, params json.RawMessage) (json.RawMessage, error) {
	var a struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
		MachineID string          `json:"machine_id"`
		SessionID string          `json:"session_id"`
		CallID    json.RawMessage `json:"call_id"`
	}
	if err := json.Unmarshal(params, &a); err != nil {
		return nil, err
	}
	var callID string
	_ = json.Unmarshal(a.CallID, &callID)
	if len(a.Arguments) == 0 {
		a.Arguments = json.RawMessage(`{}`)
	}
	var res string
	var err error
	switch app + " " + compat.Tool(a.Name) {
	case assistantwire.AppSettings + " persona_settings":
		m := h.localMachine(a.MachineID)
		if m == nil {
			return nil, fmt.Errorf("%w %q", assistantwire.ErrNoDevice, a.MachineID)
		}
		res, err = h.toolPersonaSettings(ctx, from, m, a.SessionID, a.Arguments, h.mcpWaitReporter(from, a.MachineID, callID))
	default:
		return nil, fmt.Errorf("app %s has no tool %s", app, a.Name)
	}
	if err != nil {
		return json.Marshal(proto.TextResult(err.Error(), true))
	}
	return json.Marshal(proto.TextResult(res, false))
}

// keepSnapshot keeps what a manager reported (manager.snapshot) for the hub's own features.
func (l assistantLink) keepSnapshot(c *busConn, s assistantwire.Snapshot) (assistantwire.SnapshotResult, error) {
	h := l.h
	from := c.managerID()
	a := h.assistantOf(from)
	a.mu.Lock()
	// Commit under the same lock as the active connection swap. A request
	// admitted before decoding can belong to a manager that has since left.
	h.bus.mu.Lock()
	if h.bus.current[from] != c || c.replaced || a.got && s.Epoch == a.epoch && s.Seq <= a.seq {
		h.bus.mu.Unlock()
		a.mu.Unlock()
		return assistantwire.SnapshotResult{}, assistantwire.ErrStaleSnapshot
	}
	oldProfile := a.profile
	if !s.Partial || !a.got {
		a.sessions = make(map[string]assistantwire.SessionView, len(s.Sessions))
		for _, v := range s.Sessions {
			a.sessions[v.SessionID] = v
		}
	} else if s.Profile != nil {
		a.revokeMainExtension(oldProfile)
	}
	a.got, a.epoch, a.seq = true, s.Epoch, s.Seq
	if s.Profile != nil {
		a.profile = s.Profile
		a.profileReported = true
	}
	a.revokeMainExtension(a.profile)
	c.extensionOwnerProfile.Store(s.Profile)
	taskContractsChanged := c.updateTasksKernelLocked(s.TasksKernel)
	h.bus.mu.Unlock()
	// Apply the projections in snapshot order. Only the built-in assistant's profile is kept in the database.
	saveProfile := from == assistantwire.AssistantID && s.Profile != nil && !jsonSame(oldProfile, s.Profile)
	if saveProfile {
		h.queueAssistantProfile(s.Profile)
	}
	h.takeTodoReport(from, s.Todos) // the task notices on the items (injected.go)
	a.mu.Unlock()
	if taskContractsChanged {
		h.tellManagers()
	}
	if saveProfile {
		h.flushAssistantProfile(context.Background())
	}
	return assistantwire.SnapshotResult{OK: true, Seq: s.Seq}, nil
}

// revokeMainExtension clears the origin by conversation ID, as the manager does when setting Main.
// The revocation survives subsequent partial snapshots that preserve the cached session. Caller holds a.mu.
func (a *assistantState) revokeMainExtension(p *assistantwire.Profile) {
	if p == nil || p.Main == "" {
		return
	}
	if v := a.sessions[p.Main]; v.OpenedBy != "" {
		v.OpenedBy = ""
		a.sessions[p.Main] = v
	}
}

// ---- on the bus: what the assistant calls ----

func init() {
	deviceCall := func(h *Hub, ctx context.Context, c *busConn, p assistantwire.DeviceCall) (json.RawMessage, error) {
		// A manager acts only on its own machines (ownership.go deviceCallAllowed); the list of them is its own too.
		if err := h.deviceCallAllowed(c.managerID(), p); err != nil {
			return nil, busCodedError(rpc.NotSent(err))
		}
		out, err := assistantLink{h}.deviceCallFrom(ctx, c.managerID(), p)
		return out, busCodedError(err)
	}
	handleTypedBus(assistantwire.DeviceMethod, assistantwire.MethodDevice+": ", deviceCall)
	handleTypedBus(assistantwire.DeviceRetireMethod, assistantwire.MethodDeviceRetire+": ", func(h *Hub, ctx context.Context, c *busConn, p assistantwire.DeviceCall) (json.RawMessage, error) {
		if !nodeproto.SupportsRetireCancel(p.Method) {
			return nil, &rpc.Error{Code: bus.CodeInvalidParams, Message: "device.retire requires session.stop_if_idle, session.retire_guarded, or session.close"}
		}
		return deviceCall(h, ctx, c, p)
	})
	handleTypedBus(assistantwire.AppMethod, assistantwire.MethodApp+": ", func(h *Hub, ctx context.Context, c *busConn, p assistantwire.AppCall) (json.RawMessage, error) {
		if p.TimeoutMS > 0 { // the assistant stops waiting then: so does the hub (a model call)
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(ctx, time.Duration(p.TimeoutMS)*time.Millisecond)
			defer cancel()
		}
		out, err := assistantLink{h}.appCallFrom(ctx, c.managerID(), p)
		return out, busCodedError(err)
	})
	handleTypedBus(assistantwire.NotifyMethod, assistantwire.MethodNotify+": ", func(h *Hub, ctx context.Context, c *busConn, p assistantwire.NotifyRequest) (assistantwire.NotifyResult, error) {
		if h.admin.dr.Quarantined() {
			return assistantwire.NotifyResult{}, &rpc.Error{Code: h.admin.dr.ErrorCode(), Message: "hub is in disaster-recovery quarantine safe mode"}
		}
		from, id := c.managerID(), p.Notification.ID
		var release func()
		if id != "" {
			first, rel, paused := h.beginHandOver(ctx, from, id)
			if paused {
				return assistantwire.NotifyResult{}, &rpc.Error{Code: bus.CodeStoreUnavailable, Message: "hub writes are paused"}
			}
			if !first {
				res, ok, rerr := h.handedOver.RecallResult(ctx, h.store, from, id, h.logf)
				if rerr != nil {
					return assistantwire.NotifyResult{}, &rpc.Error{Code: bus.CodeStoreUnavailable, Message: "handover result read failed"}
				}
				if !ok {
					res = clientop.UnknownOutboxResult()
				}
				return res, nil
			}
			release = rel
		}
		if release != nil {
			defer release()
		}
		// Only about its own machines, sessions and cards (fleet_link.go deliverPushFrom).
		out, err := h.deliverPushFrom(from, p.Notification)
		if err != nil {
			if id != "" {
				h.forgetHandOver(from, id, release != nil)
			}
			return assistantwire.NotifyResult{}, busCodedError(err)
		}
		res := pushburst.NotifyAnswer(out)
		if id != "" {
			h.handedOver.RememberResult(ctx, h.store, from, id, res, h.logf)
		}
		return res, nil
	})
	handleTypedBus(assistantwire.SnapshotMethod, assistantwire.MethodSnapshot+": ", func(h *Hub, _ context.Context, c *busConn, s assistantwire.Snapshot) (assistantwire.SnapshotResult, error) {
		res, err := assistantLink{h}.keepSnapshot(c, s)
		return res, busCodedError(err)
	})
	// ws.broadcast is relayBroadcastFrom's (bus_forward.go).
}

// busCodedError puts what the assistant's code tells errors apart by on the wire as a code: a machine the hub does
// not have, one that is offline, a node link that dropped, a stale snapshot, a paused model. A node's own coded
// refusal (*rpc.Error) goes as it is; anything else as its message.
func busCodedError(err error) error {
	return buswire.EncodeDispatchError(err, assistantBusError(err))
}

func assistantBusError(err error) error {
	var re *rpc.Error
	switch {
	case err == nil || errors.As(err, &re):
		return err
	case errors.Is(err, assistantwire.ErrNoDevice):
		return &rpc.Error{Code: assistantwire.CodeNoDevice, Message: err.Error()}
	case errors.Is(err, errOffline):
		return &rpc.Error{Code: assistantwire.CodeMachineOffline, Message: err.Error()}
	case errors.Is(err, rpc.ErrClosed):
		return &rpc.Error{Code: assistantwire.CodeNodeClosed, Message: err.Error()}
	case errors.Is(err, assistantwire.ErrStaleSnapshot):
		return &rpc.Error{Code: assistantwire.CodeStaleSnapshot, Message: err.Error()}
	}
	return err
}

// managerHelloFor builds manager.hello's answer for manager id with its placement and per-manager effective push grading.
func (h *Hub) managerHelloFor(ctx context.Context, id string) assistantwire.Hello {
	hello := h.placedFor(assistantLink{h}.helloBase(), id)
	if id == h.uiPlacementsOwner() {
		hello.UIPlacementsOwner = h.publicUIPlacementOwner()
	}
	hello.QuietPush, hello.PushGradingCards, hello.PushGrading = h.pushGradingForHello(ctx, id)
	hello.AssistantName = h.assistantNameFor(ctx, id)
	return hello
}

// assistantNameFor is what manager id's prompts call the assistant (Hello.AssistantName): the default manager's is
// the sign-in identity's (the owner's custom name, else the chosen look's in the owner's language), another manager's
// its own custom name. "" while that is Persona, so a hub with the default branding sends the hello it always did.
func (h *Hub) assistantNameFor(ctx context.Context, id string) string {
	name := h.customManagerName(ctx, id)
	if id == h.defaultOwner(ctx) {
		name = h.resolveAssistantDisplayName(ctx, h.userLang())
	}
	// A look package's name is someone else's text: one line, no tags, at most 64 characters, before any prompt says it.
	name = strings.Join(strings.Fields(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == '<' || r == '>' {
			return ' '
		}
		return r
	}, name)), " ")
	if r := []rune(name); len(r) > 64 {
		name = strings.TrimSpace(string(r[:64]))
	}
	if name == defaultBrandName {
		return ""
	}
	return name
}

// assistantHelloFor is manager.hello's answer for manager id, kept as what it last got.
func (h *Hub) assistantHelloFor(ctx context.Context, id string) assistantwire.Hello {
	hello := h.managerHelloFor(ctx, id)
	hello.Mutes = h.mutesFor(id, assistantwire.FleetMutes{Mutes: hello.Mutes}).Mutes // its own machines' only, as fleet.mutes (fleet_link.go)
	hello.Pins = h.pinsFor(id, assistantwire.FleetPins{Pins: hello.Pins}).Pins       // its own machines' only, as fleet.pins (fleet_link.go)
	hello.DeletedSessions = h.deletedSessionsFor(id, assistantwire.FleetDeletedSessions{Deleted: hello.DeletedSessions}).Deleted
	raw, _ := json.Marshal(updatedHello(hello))
	a := h.assistantOf(id)
	a.helloMu.Lock()
	a.lastHello = string(raw)
	a.helloMu.Unlock()
	return hello
}

// placedFor is hello's placement for manager id, which acts only on the machines it owns (#5760, ownership.go): the
// machines it owns, the hub's default machine when it owns that one (else its first own one, a local one first; ""
// with none), and the launchers of its own machines only. Its manager.json's assistant.machine goes over that only
// when it names one of them (assistant/ownconfig).
func (h *Hub) placedFor(hello assistantwire.Hello, id string) assistantwire.Hello {
	own := []string{}
	for _, mid := range hello.Assistant.Machines {
		if h.machineOwner(mid) == id {
			own = append(own, mid)
		}
	}
	hello.Assistant.Machines = own
	hello.Assistant.WorkMachines = nil
	if !slices.Contains(own, hello.Assistant.MachineID) {
		hello.Assistant.MachineID = ""
		for _, m := range h.machinesNow() {
			if slices.Contains(own, m.cfg.ID) && (hello.Assistant.MachineID == "" || m.cfg.Kind == "local") {
				hello.Assistant.MachineID = m.cfg.ID
				if m.cfg.Kind == "local" {
					break
				}
			}
		}
		if hello.Assistant.MachineID == "" && len(own) > 0 {
			hello.Assistant.MachineID = own[0]
		}
	}
	if hello.Models.Launchers != nil {
		mine := map[string][]assistantwire.ConfiguredLauncher{}
		for mid, l := range hello.Models.Launchers {
			if slices.Contains(own, mid) {
				mine[mid] = l
			}
		}
		hello.Models.Launchers = nil
		if len(mine) > 0 {
			hello.Models.Launchers = mine
		}
	}
	return hello
}

// legacyConfig is what of hub.json the hub used to hand the built-in manager in its hello (managerconf.Legacy), raw:
// passed on, never read here. Only a built-in manager the hub did not start gets it (managerHello): the hub's child
// took them from this hub.json itself.
func (h *Hub) legacyConfig() json.RawMessage {
	if h.cfg == nil || h.cfg.dir == "" {
		return nil
	}
	b, err := os.ReadFile(filepath.Join(h.cfg.dir, "hub.json"))
	if err != nil {
		return nil
	}
	return managerconf.Legacy(b)
}

// assistantUpdated tells the connected assistant its hello answer changed (manager.updated): this hub's mesh role, the
// machines (and with them the default machine). It is called wherever one of them may have changed, often (every
// machine update): bursts are taken together, and only a different answer is sent.
func (h *Hub) assistantUpdated() { h.pushAssistantUpdated(false) }

func (h *Hub) forceAssistantUpdated() { h.pushAssistantUpdated(true) }

func (h *Hub) pushAssistantUpdated(force bool) {
	for _, p := range h.busRoster() {
		if p.Role == bus.RoleManager && p.ID != assistantwire.AssistantID {
			h.managerUpdatedForce(p.ID, force)
		}
	}
	h.managerUpdatedForce(assistantwire.AssistantID, force)
}

func (h *Hub) managerUpdatedForce(id string, force bool) {
	if force {
		a := h.assistantOf(id)
		a.helloMu.Lock()
		a.lastHello = ""
		a.helloMu.Unlock()
	}
	h.managerUpdated(id)
}

// managerUpdated is assistantUpdated for manager id.
func (h *Hub) managerUpdated(id string) {
	a := h.assistantOf(id)
	if !a.updating.CompareAndSwap(false, true) {
		return
	}
	go func() {
		time.Sleep(200 * time.Millisecond)
		a.updating.Store(false)
		if h.busConnOf(id) == nil {
			return // it gets a fresh one when it connects
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		hello := updatedHello(h.managerHelloFor(ctx, id))
		raw, _ := json.Marshal(hello)
		a.helloMu.Lock()
		same := a.lastHello == string(raw)
		a.lastHello = string(raw)
		a.helloMu.Unlock()
		if !same {
			_ = h.notifyBus(id, assistantwire.EventUpdated, hello)
		}
	}()
}

// updatedHello is hello as manager.updated sends it: without the mutes, which go by fleet.mutes after the handshake
// (a change of them alone is no new hello: the manager would read its profile again for nothing).
func updatedHello(hello assistantwire.Hello) assistantwire.Hello {
	hello.Mutes = nil
	hello.Pins = nil
	hello.DeletedSessions = nil
	return hello
}

// assistantConnected runs when the assistant's handshake went through: its tools are asked for again (a new build
// may have others) and kept for when it is not connected (its tools then answer assistant_offline); what waited for it
// goes.
func (h *Hub) assistantConnected() {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	h.managerConnected()    // agents_link.go
	h.fleetClientsRefresh() // what of the apps it needs (fleet_link.go)
	res, err := buswire.Call(ctx, h.managerCaller(assistantwire.AssistantID), assistantwire.ToolsMethod, assistantwire.SessionRef{})
	if err != nil {
		h.logf("assistant: tools: %v", err)
		return
	}
	a := &h.assistant
	a.toolsMu.Lock()
	a.tools = res.Tools
	a.toolsMu.Unlock()
}

// ---- on the bus: what the hub asks of the assistant ----

// asst is the assistant, reached over the bus.
func (h *Hub) asst() assistantRemote { return assistantRemote{h: h} }

// asstOf is manager id's assistant (ownership.go: the one a machine, a session, an interaction belongs to).
func (h *Hub) asstOf(id string) assistantRemote { return assistantRemote{h: h, id: id} }

// assistantRemote is assistant.Handler over the assistant's bus connection: calls for what the hub needs an answer
// to, one-way events for what it saw happen. Not connected, a call fails with assistant_offline and an event is not
// sent (the assistant asks for what it missed when it is back: its snapshot, the session lists).
type assistantRemote struct {
	h  *Hub
	id string // the manager; "" is the default one (ownership.go)
}

// to is the manager the call goes to.
func (a assistantRemote) to(ctx context.Context) string {
	if a.id != "" {
		return a.id
	}
	return a.h.defaultOwner(ctx)
}

// errAssistantOffline is what an assistant tool or request answers while the assistant is not connected.
var errAssistantOffline = i18n.Err("hub-assistant_link.offline")

func (a assistantRemote) call(ctx context.Context, method string, params, out any) error {
	return assistantOffline(a.h.callBus(ctx, a.to(ctx), method, params, out))
}

// callAssistant applies the assistant's routing and offline error to a typed call.
func callAssistant[P, R any](ctx context.Context, a assistantRemote, method buswire.Method[P, R], params P) (R, error) {
	result, err := buswire.Call(ctx, a.h.managerCaller(a.to(ctx)), method, params)
	return result, assistantOffline(err)
}

// callAsIs is call with ctx's own deadline, or none (callBusAsIs): a card is waited for as long as it lives
// (waitInteraction).
func (a assistantRemote) callAsIs(ctx context.Context, method string, params, out any) error {
	return assistantOffline(a.h.callBusAsIs(ctx, a.to(ctx), method, params, out))
}

// assistantOffline is a bus call's error as the assistant's callers get it: assistant_offline while it is not connected.
func assistantOffline(err error) error {
	if errors.Is(err, errBusOffline) || errors.Is(err, bus.ErrHandoverHoldOverflow) || errors.Is(err, bus.ErrHandoverHoldTimeout) || errors.Is(err, bus.ErrHandoverAborted) {
		return &rpc.Error{Code: assistantwire.CodeAssistantOffline, Message: errAssistantOffline.Error()}
	}
	return err
}

func (a assistantRemote) notify(event string, params any) {
	_ = a.h.notifyBus(a.to(context.Background()), event, params)
}

// assistantToolsWait is how long a question about the assistant's tools waits for it while it has not connected since
// the hub started (tests shorten it).
var assistantToolsWait = 10 * time.Second

// Tools are the assistant's own MCP tools, as it said when it last connected; while it has not connected since the
// hub started, the hub waits a little for it (a node that asks right then keeps the list for its conversation's life).
func (a assistantRemote) Tools(ctx context.Context) []proto.Tool {
	if id := a.to(ctx); id != assistantwire.AssistantID {
		return a.h.managerTools(ctx, id)
	}
	for wait := time.Now().Add(assistantToolsWait); ; {
		tools := a.h.assistantToolsNow()
		if tools != nil || time.Now().After(wait) || ctx.Err() != nil {
			return tools
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// assistantToolsNow are the assistant's tools as it last listed them; nil before it first connected.
func (h *Hub) assistantToolsNow() []proto.Tool {
	st := &h.assistant
	st.toolsMu.Lock()
	defer st.toolsMu.Unlock()
	return st.tools
}

// Tool runs one of the assistant's tools (assistant.tool). ask_user and persona_settings wait for the phone: up to
// the question's half hour, and then some.
func (a assistantRemote) Tool(ctx context.Context, call assistantwire.ToolCall) proto.ToolResult {
	ctx, cancel := context.WithTimeout(ctx, time.Hour)
	defer cancel()
	res, err := callAssistant(ctx, a, assistantwire.ToolMethod, call)
	if err != nil {
		return proto.TextResult(err.Error(), true)
	}
	return res
}

func (a assistantRemote) Context(ctx context.Context, p assistantwire.ContextParams) (assistantwire.ContextResult, error) {
	return callAssistant(ctx, a, assistantwire.ContextMethod, p)
}

func (a assistantRemote) Action(ctx context.Context, act assistantwire.Action) (assistantwire.ActionResult, error) {
	return callAssistant(ctx, a, assistantwire.ActionMethod, act)
}

func (a assistantRemote) UserSpoke(ctx context.Context, r assistantwire.SessionRef) {
	a.userSpoke(ctx, assistantwire.UserSpokeParams{SessionRef: r, Sender: assistantwire.UserSpokeSenderPerson})
}

func (a assistantRemote) userSpoke(_ context.Context, p assistantwire.UserSpokeParams) {
	a.notify(assistantwire.EventUserSpoke, p)
}

func (a assistantRemote) UserStopped(_ context.Context, r assistantwire.SessionRef) {
	a.notify(assistantwire.EventUserStopped, r)
}

func (a assistantRemote) TurnStarted(_ context.Context, r assistantwire.SessionRef) {
	a.notify(assistantwire.EventTurnStarted, r)
}

func (a assistantRemote) TurnEnded(_ context.Context, r assistantwire.SessionRef) {
	a.notify(assistantwire.EventTurnEnded, r)
}

func (a assistantRemote) SessionsChanged(_ context.Context, d assistantwire.DeviceSessions) {
	a.notify(assistantwire.EventSessionsChanged, d)
}

func (a assistantRemote) InteractionResolved(_ context.Context, r assistantwire.InteractionResolved) {
	a.notify(assistantwire.EventInteractionResolved, r)
}

func (a assistantRemote) InteractionRaised(_ context.Context, r assistantwire.InteractionRaised) {
	a.notify(assistantwire.EventInteractionRaised, r)
}

// The todos' (assistant_todos.go).

func (a assistantRemote) TodoHandoff(ctx context.Context, p assistantwire.TodoHandoff) (assistantwire.TodoHandoffResult, error) {
	return callAssistant(ctx, a, assistantwire.TodoHandoffMethod, p)
}

func (a assistantRemote) TodoLink(ctx context.Context, p assistantwire.TodoLinkParams) (assistantwire.TodoLinkResult, error) {
	return callAssistant(ctx, a, assistantwire.TodoLinkMethod, p)
}

func (a assistantRemote) TodoSpaceRenamed(_ context.Context, r assistantwire.TodoSpaceRenamed) {
	a.notify(assistantwire.EventTodoSpaceRenamed, r)
}

// ---- the hub's own parts that tell the assistant, or ask it ----

// ---- what the hub answers the assistant from its other parts ----
