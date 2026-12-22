package assistant

import (
	"cmp"
	"context"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/assistant/toolscope"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// Where an Agent the assistant starts opens (#13447). ResolveLaunch picks the connected Antigravity companion for
// non-interactive starts with a launcher it runs. If it disconnects before start, writable starts sent there by
// default retry on the default host while read-only starts fail with the node's reason.

// companionAway: err is the node's refusal of a start the hub sent to the companion by itself (chosen), because no
// companion is connected there now; the start then goes to the computer's default host without the host.
func companionAway(err error, chosen bool) bool {
	return chosen && refusedWith(err, proto.CodeAgyCompanionOffline)
}

type launchCustodyMeta struct {
	ParentKind, ParentMachine, ParentSession, Origin, A2ATaskID, TodoID string
	confirmed                                                           *PlanTask
}

// startFromKey is what a start came from, for when its caller does not say whose tree it is in (call): its to-do's
// origin, else the session that started it (machine/session).
type startFromKey struct{}

func (s *Service) startResolved(ctx context.Context, r assistantwire.ResolvedLaunchWire, params map[string]any, custody launchCustodyMeta) (proto.Session, error) {
	if t, _ := s.todoNow(custody.TodoID); t.Origin != "" || custody.ParentSession != "" {
		ctx = context.WithValue(ctx, startFromKey{}, cmp.Or(t.Origin, leaderRef(custody.ParentMachine, custody.ParentSession)))
	}
	s.models().ApplyResolvedToParams(ctx, r, params)
	if err := custody.confirmed.checkReplacementParams(params); err != nil {
		return proto.Session{}, err
	}
	if params["permission_mode"] == "plan" {
		s.setPlanThen(ctx, string(r.Machine), params, r.Capability)
	}
	mid, companion := string(r.Machine), r.Host == "companion"
	var res struct {
		Session proto.Session `json:"session"`
	}
	err := s.call(ctx, mid, DeviceSessionStart, params, &res)
	if custody.confirmed == nil && companionAway(err, companion) && params["permission_mode"] != "plan" && params["enforce_readonly"] != true {
		delete(params, "host")
		s.logf("startResolved: Antigravity companion offline on %s; retrying on default host", mid)
		err = s.call(ctx, mid, DeviceSessionStart, params, &res)
	}
	if err != nil {
		launcher, _ := params["launcher"].(string)
		s.models().RecordStartFailure(ctx, mid, cmp.Or(launcher, r.LegacyLauncher, r.Runtime), err)
	} else if res.Session.SessionID != "" {
		s.recordCustodyResolvedLaunch(ctx, mid, res.Session.SessionID, r, custody)
		err = s.checkStartedPermission(ctx, custody.confirmed, mid, res.Session, false)
	}
	return res.Session, err
}

// startResolvedFrom starts r with params as startResolved does, its custody naming only where the start came from.
func (s *Service) startResolvedFrom(ctx context.Context, r assistantwire.ResolvedLaunchWire, params map[string]any, origin string) (proto.Session, error) {
	return s.startResolved(ctx, r, params, launchCustodyMeta{Origin: origin})
}

func isSubagentOrigin(origin string) bool {
	return origin == proto.SubagentOriginA2A || origin == proto.SubagentOriginDispatch || origin == proto.SubagentOriginSpawned
}

func (s *Service) recordCustodyResolvedLaunch(ctx context.Context, machine, session string, r assistantwire.ResolvedLaunchWire, meta launchCustodyMeta) {
	if machine == "" || session == "" {
		return
	}
	toolscope.Bind(&r, meta.TodoID, meta.A2ATaskID)
	machine, cp := s.canonical(machine), r
	s.fleet.subagentsMu.Lock()
	if s.fleet.subagents == nil {
		s.fleet.subagents = map[[2]string]subagentLink{}
	}
	key := [2]string{machine, session}
	cur := s.fleet.subagents[key]
	cur.ResolvedLaunch, cur.Origin, cur.A2ATaskID = &cp, cmp.Or(cur.Origin, meta.Origin), cmp.Or(cur.A2ATaskID, meta.A2ATaskID)
	// Only genuine subagent origins (a2a, dispatch, spawned) fold under a parent in the
	// sidebar; top-level launches (assistant_start, task_plan, task_successor, review) keep
	// their custody row in DB without setting ParentSession on the subagent fold index.
	if isSubagentOrigin(meta.Origin) && cur.ParentSession == "" && meta.ParentSession != "" {
		cur.ParentMachine, cur.ParentSession = meta.ParentMachine, meta.ParentSession
	}
	s.fleet.subagents[key] = cur
	s.fleet.subagentsMu.Unlock()
	raw, err := json.Marshal(r)
	if meta.ParentSession == "" || err != nil {
		return
	}
	kind := cmp.Or(meta.ParentKind, db.CustodyParentConversation)
	if meta.ParentKind == "" && meta.ParentMachine != "" {
		kind = db.CustodyParentAgent
	}
	s.noteCustody(ctx, db.CustodyRow{
		ChildMachine: machine, ChildSession: session, ParentKind: kind, ParentMachine: meta.ParentMachine,
		ParentSession: meta.ParentSession, Origin: meta.Origin, A2ATaskID: meta.A2ATaskID, TodoID: meta.TodoID, ResolvedLaunch: raw,
	})
	if r.DelegatedReadScopes != nil {
		s.mcpChanges.Notify()
	}
}

func (s *Service) resolvedLaunchFor(ctx context.Context, machine, session string) (assistantwire.ResolvedLaunchWire, bool) {
	if machine == "" || session == "" {
		return assistantwire.ResolvedLaunchWire{}, false
	}
	machine = s.canonical(machine)
	if st, ok := s.store().(custodyStore); ok && st != nil {
		if row, err := st.Custody(ctx, machine, session); err == nil && row != nil && len(row.ResolvedLaunch) > 0 {
			var out assistantwire.ResolvedLaunchWire
			if json.Unmarshal(row.ResolvedLaunch, &out) == nil && out.Runtime != "" {
				return out, true
			}
		}
	}
	s.fleet.subagentsMu.RLock()
	link, ok := s.fleet.subagents[[2]string{machine, session}]
	s.fleet.subagentsMu.RUnlock()
	if ok && link.ResolvedLaunch != nil && link.ResolvedLaunch.Runtime != "" {
		return *link.ResolvedLaunch, true
	}
	return assistantwire.ResolvedLaunchWire{}, false
}
