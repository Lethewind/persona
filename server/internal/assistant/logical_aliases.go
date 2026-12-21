package assistant

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	"github.com/nwverse/persona/server/internal/assistant/logicalhistory"
	"github.com/nwverse/persona/server/internal/assistant/logicalrow"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

func (s *Service) physicalSameMachine(a, b string) bool {
	return conversationhistory.SamePhysicalMachine(s.logicalHistory().PhysicalDevices(), a, b)
}

func (s *Service) physicalAliases(machine string) []string {
	return conversationhistory.PhysicalAliases(s.logicalHistory().PhysicalDevices(), machine)
}

func (s *Service) physicalLogicalConversation(ctx context.Context, st logicalhistory.LogicalConversationStore, machine, session string) (*db.LogicalConversation, error) {
	return conversationhistory.PhysicalConversation(ctx, st.LogicalConversation, s.physicalAliases(machine), session)
}

func (s *Service) physicalLogicalIndex(index map[[2]string]*db.LogicalConversation, machine, session string) (*db.LogicalConversation, error) {
	return conversationhistory.IndexLookup(index, s.physicalAliases)(machine, session)
}

// logicalSessionRoot maps a physical segment to its public root for memory matching; ordinary or unreadable ids stay as-is.
func (s *Service) logicalSessionRoot(ctx context.Context, session string) string {
	_, index, err := s.logicalHistory().ReadLogicalIndex(false)
	if err == nil {
		c, err := conversationhistory.ResolveLogicalRoot(conversationhistory.IndexLookup(index, s.physicalAliases), s.physicalSameMachine, s.assistantMachines(ctx, s.settings(ctx)), session)
		if err == nil && c != nil {
			return c.SessionID
		}
	}
	return session
}

func (s *Service) explicitAssistantOwner(cfg Settings, sid string) string {
	var dirMachine string
	if d := s.directionOf(sid); d != nil && d.Outside == nil {
		dirMachine = d.MachineID
	}
	return logicalrow.ExplicitOwner(sid, cfg.Main, cfg.mainRouteMachine(), cfg.BackgroundSupervisor, cfg.BackgroundSupervisorMachineID, cfg.MachineID, dirMachine)
}

func (s *Service) listsAssistantSession(machine, sid string) bool {
	if machine == "" || sid == "" || s.devs == nil {
		return false
	}
	m, ok := s.fleetMachine(machine)
	if !ok {
		return false
	}
	sess, listed := s.nodeSession(machine, sid)
	return listed && (sess.Assistant || m.isAssistant(sess))
}

func (s *Service) dedupeAssistantConversations(cfg Settings, rows []proto.Session) []proto.Session {
	logical, _, _ := s.logicalHistory().ReadLogicalIndex(false)
	return logicalrow.DedupeConversations(rows, cfg.MachineID, func(id string) string { return s.explicitAssistantOwner(cfg, id) }, s.sameMachine, logical)
}

func (s *Service) isShadowedAssistant(cfg Settings, machine, sid string) bool {
	logical, _, _ := s.logicalHistory().ReadLogicalIndex(false)
	return logicalrow.IsShadowedAssistant(machine, sid, cfg.MachineID, func(id string) string { return s.explicitAssistantOwner(cfg, id) }, s.sameMachine, logical, s.listsAssistantSession)
}

func (s *Service) shadowedAssistantKeys(cfg Settings, machine string, rows []proto.Session) map[[2]string]bool {
	logical, _, _ := s.logicalHistory().ReadLogicalIndex(true, true)
	return logicalrow.ShadowedAssistantKeys(machine, rows, cfg.MachineID, func(id string) string { return s.explicitAssistantOwner(cfg, id) }, s.sameMachine, logical, s.listsAssistantSession)
}
