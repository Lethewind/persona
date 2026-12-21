package assistant

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistant/supervisionrole"
	"github.com/nwverse/persona/server/internal/assistant/task/supervisionpolicy"
	"github.com/nwverse/persona/server/internal/assistant/tonecards"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// The policy a supervising conversation's process starts with, which sends carry it and which runtimes take one, moved
// to internal/assistant/task/supervisionpolicy (#7891; the move plan on #19908). This file is the root's side: the
// start's context key and the forwarders under the names the rest of the package calls, the settings row the policy
// reads and the Host adapter.

// supervisionStartup marks a manager-authorized start before its conversation id exists (supervisionpolicy.Startup):
// profile.go, start.go and supervise_background.go put the start's role under it.
type supervisionStartup = supervisionpolicy.Startup

// supervisionPolicyOf is the policy on s. It holds no state, so the root makes one on each use.
func (s *Service) supervisionPolicyOf() *supervisionpolicy.Component {
	return supervisionpolicy.New(&supervisionPolicyHost{s})
}

// runtimeSessionLacksSupervisionPolicy is supervisionpolicy.RuntimeLacks.
func runtimeSessionLacksSupervisionPolicy(c proto.Session) bool {
	return supervisionpolicy.RuntimeLacks(c)
}

func (s *Service) runtimeWithSupervisionPolicy(ctx context.Context, machine, id string) bool {
	return s.supervisionPolicyOf().RuntimeWith(ctx, machine, id)
}

func (s *Service) runtimeWithoutSupervisionPolicy(ctx context.Context, machine, id string) bool {
	return s.supervisionPolicyOf().RuntimeWithout(ctx, machine, id)
}

func (s *Service) supervisionInstructions(ctx context.Context, machine, id string) (string, error) {
	return s.supervisionPolicyOf().Instructions(ctx, machine, id)
}

func (s *Service) putSupervisionInstructions(ctx context.Context, machine, id string, p map[string]any) error {
	return s.supervisionPolicyOf().PutInstructions(ctx, machine, id, p)
}

func (s *Service) toneSessionBlock(ctx context.Context, machine, id string, p map[string]any, placed bool) (block, owner string, carries bool) {
	return s.supervisionPolicyOf().ToneSessionBlock(ctx, machine, id, p, placed)
}

// supervisionSettingsRow is one snapshot of the settings as the policy reads it (supervisionpolicy.Settings).
type supervisionSettingsRow struct{ v Settings }

func (r *supervisionSettingsRow) Main() string              { return r.v.Main }
func (r *supervisionSettingsRow) MainMachine() string       { return r.v.mainRouteMachine() }
func (r *supervisionSettingsRow) Machine() string           { return r.v.MachineID }
func (r *supervisionSettingsRow) Background() string        { return r.v.BackgroundSupervisor }
func (r *supervisionSettingsRow) BackgroundMachine() string { return r.v.BackgroundSupervisorMachineID }
func (r *supervisionSettingsRow) PolicyFor(role supervisionrole.Role) string {
	return r.v.supervisionPolicyFor(role)
}

// supervisionPolicyHost is the policy's Host: the Service it forwards to, held in a field so that the compiler writes
// the adapter no wrapper for each of the Service's methods.
type supervisionPolicyHost struct{ s *Service }

var _ supervisionpolicy.Host = (*supervisionPolicyHost)(nil)

// snapshot is the settings cfg holds. cfg is the row Settings answered, so a decision reads one snapshot; any other
// value (the policy never makes one) reads the settings as they are now.
func (h *supervisionPolicyHost) snapshot(ctx context.Context, cfg supervisionpolicy.Settings) Settings {
	if row, ok := cfg.(*supervisionSettingsRow); ok {
		return row.v
	}
	return h.s.settings(ctx)
}

func (h *supervisionPolicyHost) Session(ctx context.Context, machine, id string) (proto.Session, bool) {
	return h.s.session(ctx, machine, id)
}

func (h *supervisionPolicyHost) Settings(ctx context.Context) supervisionpolicy.Settings {
	return &supervisionSettingsRow{v: h.s.settings(ctx)}
}

func (h *supervisionPolicyHost) SupervisionRoleOf(ctx context.Context, id string) supervisionrole.Role {
	return h.s.supervisionRoleOf(ctx, id)
}

func (h *supervisionPolicyHost) SameMachine(a, b string) bool { return h.s.sameMachine(a, b) }

func (h *supervisionPolicyHost) DirectionMachine(ctx context.Context, cfg supervisionpolicy.Settings, id string) string {
	return h.s.directionMachine(ctx, h.snapshot(ctx, cfg), id)
}

func (h *supervisionPolicyHost) IsBackgroundCallerOn(ctx context.Context, machine, session string) bool {
	return h.s.isBackgroundCallerOn(ctx, machine, session)
}

func (h *supervisionPolicyHost) IsBackgroundSession(ctx context.Context, id string) bool {
	return h.s.isBackgroundSession(ctx, id)
}

// OwnsOpenSupervision reads the to-do book under its read lock, so todos.go is not edited.
func (h *supervisionPolicyHost) OwnsOpenSupervision(ctx context.Context, id string) (bool, error) {
	s := h.s
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return false, err
	}
	s.todos.mu.RLock()
	defer s.todos.mu.RUnlock()
	for _, todo := range s.todos.todos {
		if todo.DoneAt == nil && todo.Supervision != nil && todo.Supervision.Supervisor == id {
			return true, nil
		}
	}
	return false, nil
}

func (h *supervisionPolicyHost) GuestOf(ctx context.Context, machine, session string) (bool, error) {
	_, guest, err := h.s.guestOf(ctx, machine, session)
	return guest, err
}

func (h *supervisionPolicyHost) LeadIdle(c proto.Session, known bool) bool { return leadIdle(c, known) }

func (h *supervisionPolicyHost) RecordSupervisionRole(ctx context.Context, machine, id string, role supervisionrole.Role) error {
	return h.s.recordSupervisionRole(ctx, machine, id, role)
}

func (h *supervisionPolicyHost) WorkingSupervisionRole(ctx context.Context, machine, id string) (supervisionrole.Role, bool) {
	return h.s.workingSupervisionRole(ctx, machine, id)
}

// LeaderPolicy hands leaderPolicy the snapshot cfg holds, so direction_notes.go is not edited.
func (h *supervisionPolicyHost) LeaderPolicy(ctx context.Context, id, policy string, idle bool, role supervisionrole.Role, cfg supervisionpolicy.Settings) (string, error) {
	return h.s.leaderPolicy(ctx, id, policy, idle, role, h.snapshot(ctx, cfg))
}

func (h *supervisionPolicyHost) LeaderDirectOn(ctx context.Context, id string) bool {
	return h.s.leaderDirectOn(ctx, id)
}

// NodeAnnounced asks the physical devices, not the logical ones, which do not promote nodeAnnouncer
// (TestOptionalDeviceCapabilitiesAreAskedOfThePhysicalDevices).
func (h *supervisionPolicyHost) NodeAnnounced(machine, capability string) bool {
	nodes, ok := h.s.logicalHistory().PhysicalDevices().(nodeAnnouncer)
	return ok && nodes.NodeAnnounced(machine, capability)
}

func (h *supervisionPolicyHost) ConversationOriginOf(ctx context.Context, machine, id string) (origin, ref, ext string, found bool, err error) {
	origin, ref, ext, _, found, err = h.s.conversationOriginOf(ctx, machine, id)
	return origin, ref, ext, found, err
}

func (h *supervisionPolicyHost) RunsScheduledTask(ctx context.Context, session string) bool {
	return h.s.runsScheduledTask(ctx, session)
}

func (h *supervisionPolicyHost) TwinPlace(sessionID string, twin bool) (assistantwire.TonePlace, proto.ToneCardRef, bool, bool) {
	return h.s.twinPlace(sessionID, twin)
}

func (h *supervisionPolicyHost) ToneRevision(ctx context.Context) assistantwire.ToneRevision {
	return h.s.tonecards().Revision(ctx)
}

func (h *supervisionPolicyHost) ToneBlock(ctx context.Context, v tonecards.Session) (block, owner string, carries bool) {
	return h.s.tonecards().SessionBlock(ctx, v)
}
