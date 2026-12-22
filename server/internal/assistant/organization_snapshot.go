package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/organization"
	"github.com/nwverse/persona/server/internal/assistant/supervisors/supervisionstore"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

const organizationSnapshotRoute = assistantwire.OrganizationSnapshotPath

type orgAvailability = organization.Availability
type orgField[T any] = organization.Field[T]
type orgNode = organization.Node
type orgOpenTodo = organization.OpenTodo
type orgSnapshot = organization.Snapshot

const (
	orgAvailable     = organization.Available
	orgUnknown       = organization.Unknown
	orgOffline       = organization.Offline
	orgStale         = organization.Stale
	orgNotApplicable = organization.NotApplicable
)

var (
	orgObserved = organization.Observed
	orgTime     = organization.Time
	orgString   = organization.String
)

// Compatibility wrappers for the package-private helpers used by snapshot tests.
func orgMainNodeID(cfg Settings) string {
	if cfg.Main == "" {
		return "main"
	}
	return "main:" + cfg.Main
}
func orgDirectionNodeID(id string) string { return "direction:" + id }
func orgRuntimeState(session *proto.Session, sub *proto.Subagent, task *listedTodo, key [2]string, fresh orgAvailability, acceptLoaded bool) (*string, string, orgAvailability) {
	var input organization.Task
	if task != nil {
		input = orgTask{task}
	}
	return organization.RuntimeState(session, sub, input, key, fresh, acceptLoaded, triageStateOf)
}

func (s *Service) organizationSnapshotRoutes() {
	s.handle("GET "+organizationSnapshotRoute, func(w http.ResponseWriter, r *http.Request) {
		if !fullRole(r) {
			apierr.Write(w, http.StatusForbidden, i18n.Err("assistant-organization.full_access_required"))
			return
		}
		out, err := s.organizationSnapshot(r.Context(), time.Now())
		if err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, err)
			return
		}
		apierr.WriteJSON(w, out)
	})
}

// organizationSnapshot assembles one read-only view. Inventory loading is the
// smaller read path, not ensureTodosLoaded, which migrates and schedules.
func (s *Service) organizationSnapshot(ctx context.Context, now time.Time) (orgSnapshot, error) {
	if _, err := s.loadTodoInventory(ctx); err != nil {
		return orgSnapshot{}, errTodosUnavailable
	}
	now = now.UTC()
	tb, cfg, names := s.directionTreeParts(ctx, now)
	titles, _ := s.conversationTitles()
	briefs := s.briefLinksNow()
	h := &orgHost{s: s, ctx: ctx, now: now, cfg: cfg, tb: tb, names: names, titles: titles, briefs: briefs}
	return organization.Build(ctx, h, now), nil
}

type orgTaskAgent struct{ a TodoAgent }

func (a orgTaskAgent) MachineID() string   { return a.a.MachineID }
func (a orgTaskAgent) SessionID() string   { return a.a.SessionID }
func (a orgTaskAgent) LinkedAt() time.Time { return a.a.LinkedAt }
func (a orgTaskAgent) Title() string       { return a.a.Title }
func (a orgTaskAgent) StartError() string  { return a.a.StartError }
func (a orgTaskAgent) Source() string      { return a.a.Source }
func (a orgTaskAgent) Via() string         { return a.a.Via }
func (a orgTaskAgent) Active() bool        { return a.a.active() }

type orgTask struct{ t *listedTodo }

func (t orgTask) ID() string           { return t.t.ID }
func (t orgTask) Title() string        { return t.t.Title }
func (t orgTask) UpdatedAt() time.Time { return t.t.UpdatedAt }
func (t orgTask) PlanID() string       { return t.t.PlanID }
func (t orgTask) DirectionID() string  { return t.t.DirectionID }
func (t orgTask) Project() string      { return t.t.Project }
func (t orgTask) StartError() string   { return t.t.StartError }
func (t orgTask) Agents() []organization.Agent {
	out := make([]organization.Agent, len(t.t.Agents))
	for i := range t.t.Agents {
		out[i] = orgTaskAgent{t.t.Agents[i]}
	}
	return out
}
func (t orgTask) HasSupervision() bool { return t.t.Supervision != nil }
func (t orgTask) Supervisor() string {
	if t.t.Supervision == nil {
		return ""
	}
	return t.t.Supervision.Supervisor
}
func (t orgTask) DoneWhen() []string {
	if t.t.Supervision == nil {
		return nil
	}
	return t.t.Supervision.DoneWhen
}
func (t orgTask) SupervisionUpdatedAt() time.Time {
	if t.t.Supervision == nil {
		return time.Time{}
	}
	return t.t.Supervision.UpdatedAt
}
func (t orgTask) ReviewState() string {
	if t.t.Supervision == nil {
		return ""
	}
	return t.t.Supervision.state(t.t.Todo)
}
func (t orgTask) ReviewPending() bool {
	return t.t.Supervision != nil && t.t.Supervision.state(t.t.Todo) == reviewPending
}
func (t orgTask) AutoReviewRunning() bool {
	return t.t.Supervision != nil && t.t.Supervision.AutoReview != nil && t.t.Supervision.AutoReview.State == autoRunning
}
func (t orgTask) ReviewEvents() ([]time.Time, []string) {
	if t.t.Supervision == nil {
		return nil, nil
	}
	times := make([]time.Time, len(t.t.Supervision.Reviews))
	verdicts := make([]string, len(times))
	for i, review := range t.t.Supervision.Reviews {
		times[i], verdicts[i] = review.At, review.Verdict
	}
	return times, verdicts
}
func (t orgTask) AutoReviewTimes() (time.Time, *time.Time, string) {
	if t.t.Supervision == nil || t.t.Supervision.AutoReview == nil {
		return time.Time{}, nil, ""
	}
	a := t.t.Supervision.AutoReview
	return a.StartedAt, a.EndedAt, a.State
}
func (t orgTask) OwnerDecision() (string, time.Time, bool) {
	v := t.t.Supervision
	if v != nil && v.state(t.t.Todo) == reviewNeedsUser && !ownerDecisionReturned(v) {
		return "current_needs_user_review", v.UpdatedAt, true
	}
	if t.t.Ask != nil && (t.t.Ask.Outcome == outcomeDecide || len(t.t.Ask.Questions) > 0) {
		return "open_acceptance_decision", t.t.Ask.AskedAt, true
	}
	return "", time.Time{}, false
}
func (t orgTask) Planned() bool       { return notStarted(t.t.Todo) }
func (t orgTask) DirectionIdle() bool { return directionIdle(&t.t.Todo) }

type orgTree struct{ tb *treeBuild }

func (t orgTree) OpenIDs() []string { return t.tb.open }
func (t orgTree) State(id string) string {
	task, ok := t.tb.todos[id]
	if !ok {
		return ""
	}
	return t.tb.state(task)
}
func (t orgTree) Section(id string) string { return t.tb.placed[id].Section }
func (t orgTree) Tasks() map[string]organization.Task {
	out := make(map[string]organization.Task, len(t.tb.todos))
	for id, task := range t.tb.todos {
		copy := task
		out[id] = orgTask{&copy}
	}
	return out
}
func (t orgTree) ParseLeaderRef(ref string) (string, string, bool) { return parseLeaderRef(ref) }
func (t orgTree) LeaderAgent(task organization.Task) ([2]string, bool) {
	org := unwrapOrgTask(task)
	if org == nil {
		return [2]string{}, false
	}
	at, ok := t.tb.leaderOf(org.t.Todo)
	return at.agent, ok
}
func unwrapOrgTask(task organization.Task) *orgTask {
	switch v := task.(type) {
	case orgTask:
		return &v
	case *orgTask:
		return v
	}
	return nil
}

type orgBriefLink struct{ link taskBriefLink }

func (l orgBriefLink) Brief() string     { return l.link.Brief }
func (l orgBriefLink) Continues() string { return l.link.Continues }
func (l orgBriefLink) At() time.Time     { return l.link.At }

type orgAcceptance struct{ round awaitingAccept }

func (a orgAcceptance) Todo() string       { return a.round.todo }
func (a orgAcceptance) Machine() string    { return a.round.machine }
func (a orgAcceptance) Session() string    { return a.round.session }
func (a orgAcceptance) AskedAt() time.Time { return a.round.ask.AskedAt }
func (a orgAcceptance) P0() bool {
	return decideAsk(&a.round.ask) && decisionPushLevel(a.round.ask.WhyOwner) == "P0"
}

type orgHost struct {
	s      *Service
	ctx    context.Context
	now    time.Time
	cfg    Settings
	tb     *treeBuild
	names  map[string]string
	titles map[string]shownTitle
	briefs briefLinks
}

func (h *orgHost) Config() (string, string, string) {
	return h.cfg.Main, h.cfg.MainMachineID, h.cfg.MachineID
}
func (h *orgHost) OwnerName() string        { return h.s.owner(h.ctx) }
func (h *orgHost) Location() *time.Location { return h.s.location(h.ctx) }
func (h *orgHost) WebBase() string          { return h.s.webBase(h.ctx) }
func (h *orgHost) Conversation(id string) (string, string) {
	title := h.titles[id]
	return title.title, title.machine
}
func (h *orgHost) DirectionNames() map[string]string { return h.names }
func (h *orgHost) BriefLinks() (map[string]string, map[string]map[string]organization.BriefLink) {
	on := make(map[string]map[string]organization.BriefLink, len(h.briefs.On))
	for brief, links := range h.briefs.On { // the root DTO exposes these fields to its tests
		on[brief] = make(map[string]organization.BriefLink, len(links))
		for id, link := range links {
			on[brief][id] = orgBriefLink{link}
		}
	}
	return h.briefs.Of, on
}
func (h *orgHost) Sessions() map[[2]string]proto.Session {
	out := map[[2]string]proto.Session{}
	for key, session := range h.tb.sessions {
		key[0] = h.s.canonical(key[0])
		out[key] = session
	}
	return out
}
func (h *orgHost) InitialLists() map[string][]proto.Session {
	out := map[string][]proto.Session{}
	for machine, list := range h.tb.lists {
		out[h.s.canonical(machine)] = list
	}
	return out
}
func (h *orgHost) InitialListErrors() map[string]error {
	out := map[string]error{}
	for _, todo := range h.tb.todos {
		for _, agent := range todo.Agents {
			if !agent.active() {
				continue
			}
			machine := h.s.canonical(agent.MachineID)
			if _, done := out[machine]; done {
				continue
			}
			if !h.tb.listed[agent.MachineID] {
				out[machine] = errors.New("session list unavailable")
			}
		}
	}
	return out
}
func (h *orgHost) Initial() (map[[2]string]proto.Session, map[string][]proto.Session, map[string]error) {
	return h.Sessions(), h.InitialLists(), h.InitialListErrors()
}
func (h *orgHost) Tree() organization.Tree { return orgTree{h.tb} }
func (h *orgHost) Tasks() map[string]organization.Task {
	out := make(map[string]organization.Task, len(h.tb.todos))
	for id, task := range h.tb.todos {
		copy := task
		out[id] = orgTask{&copy}
	}
	return out
}
func (h *orgHost) Leads() []string                 { return h.tb.leads }
func (h *orgHost) Canonical(machine string) string { return h.s.canonical(machine) }
func (h *orgHost) SupervisorSeats() ([]supervisionstore.Record, map[string]string) {
	seats, _ := h.s.supervisors(h.ctx).ActiveSupervisors(h.ctx)
	private := map[string]string{}
	for _, seat := range seats {
		if seat.IsSpace() && h.s.privateSupervisor(h.ctx, seat.Space) {
			private[seat.Space] = h.s.privateSpaceName(h.ctx)
		}
	}
	return seats, private
}

func (h *orgHost) ResolveTaskScope(task organization.Task) (scope, raw, status, reason, source string) {
	t := unwrapOrgTask(task)
	mainID := orgMainNodeID(h.cfg)
	if t == nil {
		return mainID, h.cfg.Main, orgUnknown, "task_unavailable", "supervision_supervisor"
	}
	todo := t.t.Todo
	if todo.Supervision == nil || todo.Supervision.Supervisor == "" {
		return mainID, h.cfg.Main, orgAvailable, "", "direction_tree_secretary_fallback"
	}
	supervisor := todo.Supervision.Supervisor
	if supervisor == h.cfg.Main {
		return mainID, supervisor, orgAvailable, "", "supervision_supervisor"
	}
	if seat, _ := h.s.activeSupervisor(h.ctx, supervisor); seat.IsSpace() {
		return orgDirectionNodeID(supervisor), supervisor, orgAvailable, "", "supervision_supervisor"
	}
	if lead, _, ok := h.s.directionForTodo(h.ctx, todo); ok {
		return orgDirectionNodeID(lead), lead, orgAvailable, "", "supervision_supervisor"
	}
	if h.s.agentSupervised(todo) {
		if _, ok := h.s.uniqueLeaderSupervisorAbove(todo); !ok {
			return "", supervisor, orgUnknown, "ambiguous_or_missing_task_leader", "supervision_supervisor"
		}
	}
	return mainID, supervisor, orgUnknown, "direction_unresolved_secretary_fallback", "direction_tree_secretary_fallback"
}

func (h *orgHost) Direction(id string) (current bool, machine, project string, at time.Time) {
	current = (*organizationBuild)(h).currentDirection(id)
	if d := h.s.directionOf(id); d != nil {
		return current, d.MachineID, d.Project, d.At
	}
	return current, "", "", time.Time{}
}
func (h *orgHost) ReadMachine(machine string) ([]proto.Session, error) {
	return h.s.sessions(h.ctx, machine)
}
func (h *orgHost) ListDevices() ([]assistantwire.Device, error) {
	var listed struct {
		Devices []Device `json:"devices"`
	}
	err := h.s.call(h.ctx, DeviceAll, DeviceDevicesList, map[string]any{}, &listed)
	return listed.Devices, err
}
func (h *orgHost) ListInteractions() ([]proto.Interaction, error) {
	var pending struct {
		Interactions []proto.Interaction `json:"interactions"`
	}
	err := h.s.call(h.ctx, DeviceAll, DeviceInteractionsList, map[string]any{}, &pending)
	return pending.Interactions, err
}
func (h *orgHost) Admission() (assistantwire.AdmissionSettings, map[string]int, map[string]int, bool) {
	cfg := h.s.admissionSettings(h.ctx)
	h.s.accept.mu.Lock()
	loaded := h.s.accept.loaded
	h.s.accept.mu.Unlock()
	h.s.admission.mu.Lock()
	defer h.s.admission.mu.Unlock()
	machines := make(map[string]int, len(h.s.admission.machineClaims))
	for machine, count := range h.s.admission.machineClaims {
		if count != 0 {
			machines[h.s.canonical(machine)] = count
		}
	}
	directions := make(map[string]int, len(h.s.admission.directionClaims))
	for direction, count := range h.s.admission.directionClaims {
		directions[direction] = count
	}
	return cfg, machines, directions, loaded
}
func (h *orgHost) MachineFreshness(machine string, device assistantwire.Device, now time.Time) (fleet bool, shownUntil, previousConnection, connectedAt time.Time, sample *proto.MetricSample, silent bool) {
	if h.s.devs == nil {
		return false, time.Time{}, time.Time{}, time.Time{}, nil, false
	}
	fleet = h.s.fleetOn()
	if shown, found := h.s.devs.Shown(machine); fleet && found {
		shownUntil = shown.Until
	}
	previousConnection = h.s.fleetPreviousConn(machine)
	connectedAt = h.s.devs.ConnectedAt(machine)
	_, sample, _ = h.s.devs.MachineResources(machine)
	silent, _ = h.s.silentNode(device, sample, now)
	return fleet, shownUntil, previousConnection, connectedAt, sample, silent
}
func (h *orgHost) DirectionRunning(direction string) int { return h.s.directionCountLocked(direction) }
func (h *orgHost) DirectionCap(direction, project string, cfg AdmissionSettings) int {
	return h.s.directionCap(h.ctx, direction, project, cfg)
}
func (h *orgHost) WorkingSessions(machine string) (int, bool) { return h.s.workingSessions(machine) }
func (h *orgHost) MachineLimit(machine string, cfg AdmissionSettings) int {
	return h.s.limitsFor(h.ctx, machine, "", "", cfg).MaxProcs()
}
func (h *orgHost) RemoteSessionListComplete() bool { return h.s.devs == nil }
func (h *orgHost) BriefCriteria(id string) ([]string, bool) {
	brief, ok := h.s.briefOfTodo(id)
	return brief.Criteria, ok
}
func (h *orgHost) StorePlanPresets(ctx context.Context, ids []string) map[string]string {
	out := map[string]string{}
	store := h.s.store()
	if store == nil {
		return out
	}
	rows, err := store.TaskPlansByID(ctx, ids)
	if err != nil {
		return out
	}
	for _, row := range rows {
		var tasks []PlanTask
		if json.Unmarshal(row.Tasks, &tasks) != nil {
			continue
		}
		for _, task := range tasks {
			if task.Tier == "" {
				continue
			}
			if task.TodoID != "" {
				out[task.TodoID] = task.Tier
			}
			if task.ReservedTodoID != "" {
				out[task.ReservedTodoID] = task.Tier
			}
		}
	}
	return out
}
func (h *orgHost) Transcript(ctx context.Context, machine, session string, before int) ([]proto.Item, bool, bool, *bool, error) {
	params := map[string]any{"session_id": session, "limit": 500, "lazy_images": true}
	if before > 0 {
		params["before_seq"] = before
	}
	var page historyPage
	var err error
	if h.s.devs != nil {
		err = h.s.nodeCall(ctx, machine, DeviceSessionItems, params, &page)
	} else {
		err = h.s.call(ctx, machine, DeviceSessionItems, params, &page)
	}
	return page.Items, page.Partial, page.More, page.HasMore, err
}
func (h *orgHost) SessionState(session proto.Session) string        { return triageStateOf(session) }
func (h *orgHost) ParseLeaderRef(ref string) (string, string, bool) { return parseLeaderRef(ref) }
func (h *orgHost) DayStart(at time.Time) time.Time                  { return dayStart(at) }
func (h *orgHost) AwaitingAcceptance(ctx context.Context) []organization.Acceptance {
	rounds := h.s.awaitingAcceptance(ctx)
	out := make([]organization.Acceptance, len(rounds))
	for i := range rounds {
		out[i] = orgAcceptance{rounds[i]}
	}
	return out
}
