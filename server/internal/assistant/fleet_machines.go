package assistant

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/nwverse/persona/server/internal/assistant/fleetinventory"
	"github.com/nwverse/persona/server/internal/assistant/logicalhistory"
	"github.com/nwverse/persona/server/internal/assistant/sessionauth"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/proto"
)

// ---- the machines, as the devices have them ----

// fleetMachine is one machine as the moved code needs it; manager is the manager this assistant is (Service.id).
type fleetMachine struct {
	ID, Name, Home, DataDir string
	HomeReal                string // Home with its links followed, when another path (proto.NodeInfo.HomeReal)
	manager                 string
}

// assistantCwd is this manager's assistant directory on the machine, or "" while it has not reported its home.
func (m fleetMachine) assistantCwd() string {
	return stateDirOn(m.Home, m.DataDir, identity.AssistantDirName(m.manager))
}

// isAssistant: sess is one of this manager's assistant's conversations on the machine (isAssistantSession).
func (m fleetMachine) isAssistant(sess proto.Session) bool {
	return isAssistantSession(&sess, m.assistantCwd(), m.manager)
}

// fleetMachines enumerates machines for fleet publication and live display.
func (s *Service) fleetMachines() []fleetMachine { return s.listFleetMachines(true) }

// strictFleetMachines enumerates machines for callers that use their identities or reach their nodes.
func (s *Service) strictFleetMachines() []fleetMachine { return s.listFleetMachines(false) }

func (s *Service) listFleetMachines(useLastGood bool) []fleetMachine {
	if s.devs == nil {
		return nil
	}
	var list []devices.Summary
	if d, ok := s.devs.(*logicalhistory.LogicalDevices); ok && useLastGood {
		list = d.ListMachines(true)
	} else {
		list = s.devs.List()
	}
	var out []fleetMachine
	for _, d := range list {
		out = append(out, fleetMachine{ID: d.ID, Name: d.Name, Home: d.Home, HomeReal: d.HomeReal, DataDir: d.DataDir, manager: s.id})
	}
	return out
}

// fleetMachine is the machine id names (an id another one absorbed: that one); false when there is none. The devices
// are asked for that one machine: every list a node sends asks several times, and building every machine's summary
// to pick one read each machine's trust and connection for nothing.
func (s *Service) fleetMachine(id string) (fleetMachine, bool) {
	return s.fleetMachineByID(id, false)
}

func (s *Service) fleetMachineByID(id string, useLastGood bool) (fleetMachine, bool) {
	if s.devs == nil || id == "" {
		return fleetMachine{}, false
	}
	var d devices.Summary
	var ok bool
	if logical, wrapped := s.devs.(*logicalhistory.LogicalDevices); wrapped && useLastGood {
		d, ok = logical.MachineSummary(id, true)
	} else {
		d, ok = s.devs.Summary(id)
	}
	if !ok {
		return fleetMachine{}, false
	}
	return fleetMachine{ID: d.ID, Name: d.Name, Home: d.Home, HomeReal: d.HomeReal, DataDir: d.DataDir, manager: s.id}, true
}

// machineName is the machine's name, its id when there is none.
func (s *Service) machineName(id string) string {
	if m, ok := s.fleetMachine(id); ok && m.Name != "" {
		return m.Name
	}
	return id
}

// nodeCall calls a machine's node directly (the devices).
func (s *Service) nodeCall(ctx context.Context, machine, method string, params, out any) error {
	if s.devs == nil {
		return ErrNoDevice
	}
	raw, err := json.Marshal(params)
	if err != nil {
		return err
	}
	if method == DeviceSessionModes && devicewire.ModeActorOf(ctx) == nil {
		ctx = devicewire.WithModeActor(ctx, devicewire.AssistantModeActor())
	}
	res, err := s.devs.CallNode(ctx, machine, method, raw)
	if err != nil || out == nil || len(res) == 0 {
		return err
	}
	return json.Unmarshal(res, out)
}

// nodeSession is one of a machine's sessions as its node listed it.
func (s *Service) nodeSession(machine, id string) (proto.Session, bool) {
	row, found, err := s.readNodeSession(machine, id)
	return row, found && err == nil
}

// readNodeSession returns an error when the logical conversation index cannot be read.
func (s *Service) readNodeSession(machine, id string) (proto.Session, bool, error) {
	if s.devs == nil {
		return proto.Session{}, false, nil
	}
	if d, ok := s.devs.(*logicalhistory.LogicalDevices); ok {
		return d.ReadSession(machine, id, false)
	}
	row, ok := s.devs.Session(machine, id)
	return row, ok, nil
}

// assistantCwdConversation: machine's node lists session in this manager's assistant directory (isAssistant). The
// availability metrics ask so of a conversation they have not seen an input for (availability/availability.go);
// listedAssistant takes the hub's own mark on a decorated row as well.
func (s *Service) assistantCwdConversation(machine, session string) bool {
	m, ok := s.fleetMachine(machine)
	if !ok {
		return false
	}
	c, ok := s.nodeSession(machine, session)
	return ok && (m.isAssistant(c) || s.isStartedAssistant(context.Background(), machine, m, &c))
}

// listedAssistant says whether machine's node lists session as one of this manager's assistant conversations: a node
// never marks its rows, the manager tells them by their directory (isAssistant) or persisted start origin.
func (s *Service) listedAssistant(machine, session string) bool {
	row, listed := s.nodeSession(machine, session)
	m, ok := s.fleetMachine(machine)
	return listed && (row.Assistant || ok && m.isAssistant(row) || s.isStartedAssistant(context.Background(), machine, m, &row))
}

var errUnknownSessionList = errors.New("machine session list unavailable")

// nodeSessions copies a machine's whole list, reusing buf's array when supplied. The result is
// known when the read succeeded, including when it confirmed the machine is absent.
func (s *Service) nodeSessions(machine string, buf []proto.Session, useLastGood bool) ([]proto.Session, bool) {
	list, known, _ := nodeSessionsSnapshot(s, machine, buf, useLastGood)
	return list, known
}

func nodeSessionsSnapshot(s *Service, machine string, buf []proto.Session, useLastGood bool) ([]proto.Session, bool, bool) {
	if s.devs == nil {
		return buf[:0], true, true
	}
	if d, ok := s.devs.(*logicalhistory.LogicalDevices); ok {
		list, found, complete, err := d.ReadSessionsSnapshot(buf[:0], machine, useLastGood)
		if err != nil {
			return buf[:0], false, false
		}
		return list, found || !d.Devices.Has(machine), complete
	}
	var dst []proto.Session
	if buf != nil {
		dst = buf[:0]
	}
	list, found, complete := fleetinventory.SnapshotDeviceSessions(s.devs, dst, machine)
	return list, found || !s.devs.Has(machine), complete
}

// nodeSessionsWhere are those of a machine's sessions keep accepts, copied out without the rest (Devices.SessionsWhere:
// keep reads each in place, under the devices' lock), and how many its node listed.
func (s *Service) nodeSessionsWhere(machine string, keep func(*proto.Session) bool) (kept []proto.Session, listed int) {
	if s.devs == nil {
		return nil, 0
	}
	kept, _ = s.devs.SessionsWhere(machine, func(sess *proto.Session) bool {
		listed++
		return keep(sess)
	})
	return kept, listed
}

// assistantSessions are this manager's assistant's conversations on machine m, copied out of its node's
// list without the rest: a machine can list thousands of coding sessions beside them. Keep logical
// placeholders whose authoritative space is known and background-supervisor matches in parity with
// decorateInventory so GET /api/v1/assistant lists every unarchived conversation that belongs in the
// requested space while failing closed when a placeholder's space cannot be determined.
func (s *Service) assistantSessions(ctx context.Context, m fleetMachine) []proto.Session {
	if s.devs == nil {
		return nil
	}
	dir := m.assistantCwd()
	bgMatch := s.backgroundMatcher(ctx, m.ID)
	startedMatch := s.startedAssistantMatcher(ctx, m)
	list, _ := s.devs.SessionsWhere(m.ID, func(sess *proto.Session) bool {
		return (sess.LogicalPlaceholder && sess.Assistant) || isAssistantSession(sess, dir, m.manager) || bgMatch.matches(sess) || startedMatch.Matches(sess)
	})
	known := make([]bool, len(list))
	s.logicalHistory().ResolvePlaceholderSpaces(ctx, m.ID, list, nil, known)
	out := list[:0]
	for i := range list {
		if list[i].LogicalPlaceholder && !known[i] {
			continue
		}
		out = append(out, list[i])
	}
	return out
}

// placeCard places a card of one of this manager's headless conversations in the conversation's directory, where
// it started (its row), rather than where the hook ran: Claude Code gives a hook the shell's directory after the
// model's `cd`, and a health conversation's card from health/reports or /tmp went to the lock screen and the channels
// in full (#2368). Every node lists a running headless conversation in its start directory, so this holds for older
// nodes too. A hook directory inside a space stays (identity.CardCwd): a mix-up can only hide more. A card
// with no listed row, or an agent's, keeps its own.
func (s *Service) placeCard(ix *proto.Interaction) {
	if ix.SessionID == "" {
		return
	}
	row, ok := s.nodeSession(ix.MachineID, ix.SessionID)
	if !ok || row.PaneID != "" || row.Cwd == "" {
		return
	}
	if m, ok := s.fleetMachine(ix.MachineID); ok && m.isAssistant(row) {
		ix.Cwd = identity.CardCwd(row.Cwd, ix.Cwd)
	}
}

// startedAssistantMatcher precomputes a lock-free matcher for headless non-guest custom-cwd conversations
// started by this manager on m (originByStart), safe to evaluate inside SessionsWhere and decorateInventory.
func (s *Service) startedAssistantMatcher(ctx context.Context, m fleetMachine) sessionauth.StartedMatcher {
	if m.ID == "" {
		return sessionauth.StartedMatcher{}
	}
	s.origins.mu.Lock()
	var ids map[string]struct{}
	if s.originsLocked(ctx) {
		for id, o := range s.origins.m {
			if o != nil && o.By == originByStart && s.sameMachine(m.ID, o.MachineID) {
				if ids == nil {
					ids = map[string]struct{}{}
				}
				ids[id] = struct{}{}
			}
		}
	}
	s.origins.mu.Unlock()
	if len(ids) == 0 {
		return sessionauth.StartedMatcher{}
	}
	for id := range ids {
		isGuest, err := s.meetingSession().GuestExists(ctx, id)
		if err != nil {
			return sessionauth.StartedMatcher{}
		}
		if isGuest {
			delete(ids, id)
		}
	}
	return sessionauth.NewStartedMatcher(ids, s.id, m.Home, m.DataDir)
}

func (s *Service) isStartedAssistant(ctx context.Context, machine string, m fleetMachine, sess *proto.Session) bool {
	if sess == nil || sess.SessionID == "" || sess.PaneID != "" || sess.Cwd == "" || sess.IsAgentIntroduced() {
		return false
	}
	if !s.startedAssistantOn(ctx, machine, sess.SessionID) {
		return false
	}
	_, guest, err := s.guestOf(ctx, machine, sess.SessionID)
	return err == nil && sessionauth.IsStartedAssistantSession(sess, s.id, m.Home, m.DataDir, true, guest)
}

func isMeetingRoomCwd(cwd string) bool { return sessionauth.IsMeetingRoomCwd(cwd) }

func isAssistantSession(sess *proto.Session, dir, manager string) bool {
	return sessionauth.IsAssistantSession(sess, dir, manager)
}
