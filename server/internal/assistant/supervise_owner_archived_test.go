//go:build !assistant_shard || assistant_supervise

package assistant

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/conversation/cardbook/cardbooktest"
	"github.com/nwverse/persona/server/internal/assistant/logicalhistory"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func reviewOwnerDelivery(t *testing.T, s *Service, todo Todo, field string) error {
	t.Helper()
	_, err := s.runTool(t.Context(), "server", todo.Origin, "task_review", reviewRaw(t, todo.ID, map[string]any{
		"verdict": reviewAccepted, field: investigationAnswer,
	}))
	return err
}

func archivedOwnerAliasRow(agent TodoAgent, session string) proto.Session {
	row := proto.Session{
		MachineID: agent.MachineID, SessionID: session, Agent: "agy", PaneID: session + "-pane",
		Status: proto.StatusWorking, State: proto.StateWorking, Starting: true,
	}
	row.SetAliases([]string{agent.SessionID})
	return row
}

func TestOwnerResultArchivedAgent(t *testing.T) {
	t.Run("closed transcript accepts in cardless original supervision round", func(t *testing.T) {
		s, _, _, todo, at := archivedOwnerDeliveryTask(t, true)
		if err := reviewOwnerDelivery(t, s, todo, "note"); err != nil {
			t.Fatalf("the independently proven archived result must accept: %v", err)
		}
		assertOwnerResultClosed(t, s, todo.ID, assistantwire.TodoPhaseDone)
		assertOwnerResultNotice(t, s, todo, at)
	})

	t.Run("closed transcript after compaction accepts", func(t *testing.T) {
		devs := newOwnerDeliveryDevs()
		s, f, todo, at := ownerDeliveryTaskWithDevs(t, nil, devs)
		installCompactTailPoison(t, s, f, todo, at, compactMetaTail(at)...)
		archiveOwnerDeliveryWorker(devs, true)
		ownerDeliveryHistory(f, todo.Origin, ownerDeliveryInput(at.Add(time.Nanosecond), true))

		if err := reviewOwnerDelivery(t, s, todo, "reason"); err != nil {
			t.Fatalf("an archived worker with only a compaction tail must accept: %v", err)
		}
		assertOwnerResultClosed(t, s, todo.ID, assistantwire.TodoPhaseDone)
		assertOwnerResultNotice(t, s, todo, at)
	})

	t.Run("alias-only live worker is not archived", func(t *testing.T) {
		s, _, devs, todo, _ := archivedOwnerDeliveryTask(t, true)
		agent := todo.Agents[0]
		devs.setSessions(agent.MachineID, []proto.Session{archivedOwnerAliasRow(agent, "pane-alias-live")})
		failSupervisionIf(t, logicalhistory.PhysicalSessionUnlisted(devs, agent.MachineID, agent.SessionID), "an alias-only live row must not count as an unlisted archived session")
		assertOwnerResultRefused(t, s, todo.ID, reviewOwnerDelivery(t, s, todo, "note"))
	})

	t.Run("live probe rediscovering alias refuses", func(t *testing.T) {
		s, _, devs, todo, _ := archivedOwnerDeliveryTask(t, true)
		agent := todo.Agents[0]
		row := archivedOwnerAliasRow(agent, "pane-alias-probe")
		devs.mu.Lock()
		devs.machines[agent.MachineID].call = func(method string, _ json.RawMessage) (any, error) {
			if method == DeviceSessionsList {
				return map[string]any{"sessions": []proto.Session{row}}, nil
			}
			return map[string]any{}, nil
		}
		devs.mu.Unlock()
		assertOwnerResultRefused(t, s, todo.ID, reviewOwnerDelivery(t, s, todo, "note"))
	})

	t.Run("alias fork refuses", func(t *testing.T) {
		s, _, devs, todo, _ := archivedOwnerDeliveryTask(t, true)
		agent := todo.Agents[0]
		rows := []proto.Session{
			archivedOwnerAliasRow(agent, "pane-alias-fork-a"),
			archivedOwnerAliasRow(agent, "pane-alias-fork-b"),
		}
		devs.setSessions(agent.MachineID, rows)
		devs.mu.Lock()
		devs.machines[agent.MachineID].call = func(method string, _ json.RawMessage) (any, error) {
			if method == DeviceSessionsList {
				return map[string]any{"sessions": rows}, nil
			}
			return map[string]any{}, nil
		}
		devs.mu.Unlock()
		assertOwnerResultRefused(t, s, todo.ID, reviewOwnerDelivery(t, s, todo, "note"))
	})

	t.Run("alias reappearing before commit refuses final guard", func(t *testing.T) {
		s, _, devs, todo, _ := archivedOwnerDeliveryTask(t, true)
		delivery := s.ownerResultDelivery(t.Context(), todo.Origin, todo, conclusionInput{Note: investigationAnswer})
		failSupervisionIf(t, delivery == nil || delivery.messageID() == "", "the archived worker must establish its delivery proof before the final guard")
		agent := todo.Agents[0]
		devs.setSessions(agent.MachineID, []proto.Session{archivedOwnerAliasRow(agent, "pane-alias-commit")})
		failSupervisionIf(t, delivery.current(s, todoNow(s, todo.ID)), "the final guard accepted after a live pane reappeared through its alias")
	})

	t.Run("live probe rediscovering session refuses", func(t *testing.T) {
		s, _, devs, todo, _ := archivedOwnerDeliveryTask(t, true)
		agent := todo.Agents[0]
		devs.mu.Lock()
		devs.machines[agent.MachineID].call = func(method string, _ json.RawMessage) (any, error) {
			if method == DeviceSessionsList {
				return map[string]any{"sessions": []proto.Session{{
					MachineID: agent.MachineID, SessionID: agent.SessionID, Agent: "claude",
					Status: proto.StatusWorking, State: proto.StateWorking,
				}}}, nil
			}
			return map[string]any{}, nil
		}
		devs.mu.Unlock()
		assertOwnerResultRefused(t, s, todo.ID, reviewOwnerDelivery(t, s, todo, "note"))
	})

	t.Run("offline machine refuses", func(t *testing.T) {
		s, _, _, todo, _ := archivedOwnerDeliveryTask(t, false)
		assertOwnerResultRefused(t, s, todo.ID, reviewOwnerDelivery(t, s, todo, "note"))
	})

	t.Run("open transcript refuses", func(t *testing.T) {
		s, f, _, todo, _ := archivedOwnerDeliveryTask(t, true)
		agent := todo.Agents[0]
		f.mu.Lock()
		items := slices.Clone(f.sentItems[agent.SessionID])
		f.mu.Unlock()
		failSupervisionIf(t, len(items) < 3, "worker fixture has no complete result turn: %+v", items)
		ownerDeliveryHistory(f, agent.SessionID, items[:len(items)-1]...)
		assertOwnerResultRefused(t, s, todo.ID, reviewOwnerDelivery(t, s, todo, "note"))
	})

	t.Run("pending interaction refuses", func(t *testing.T) {
		s, _, _, todo, _ := archivedOwnerDeliveryTask(t, true)
		agent := todo.Agents[0]
		pendCard(s, cardbooktest.Card{Ix: proto.Interaction{
			ID: "archived-worker-pending", MachineID: agent.MachineID, SessionID: agent.SessionID,
			Kind: proto.IxPermission, ToolName: "Read", CreatedAt: time.Now().UTC(),
		}})
		assertOwnerResultRefused(t, s, todo.ID, reviewOwnerDelivery(t, s, todo, "note"))
	})

	t.Run("session reappearing before commit refuses final guard", func(t *testing.T) {
		s, _, devs, todo, _ := archivedOwnerDeliveryTask(t, true)
		delivery := s.ownerResultDelivery(t.Context(), todo.Origin, todo, conclusionInput{Note: investigationAnswer})
		failSupervisionIf(t, delivery == nil || delivery.messageID() == "", "the archived worker must establish its delivery proof before the final guard")
		agent := todo.Agents[0]
		devs.setSessions(agent.MachineID, []proto.Session{{
			MachineID: agent.MachineID, SessionID: agent.SessionID, Agent: "claude",
			Status: proto.StatusWorking, State: proto.StateWorking, Starting: true,
		}})
		failSupervisionIf(t, delivery.current(s, todoNow(s, todo.ID)), "the final guard accepted after the archived session reappeared and started")
	})

	t.Run("machine disconnecting before commit refuses final guard", func(t *testing.T) {
		s, _, devs, todo, _ := archivedOwnerDeliveryTask(t, true)
		delivery := s.ownerResultDelivery(t.Context(), todo.Origin, todo, conclusionInput{Note: investigationAnswer})
		failSupervisionIf(t, delivery == nil || delivery.messageID() == "", "the archived worker must establish its delivery proof before the final guard")
		devs.mu.Lock()
		devs.machines[todo.Agents[0].MachineID].away = true
		devs.mu.Unlock()
		failSupervisionIf(t, delivery.current(s, todoNow(s, todo.ID)), "the final guard accepted after the archived worker's machine disconnected")
	})
}
