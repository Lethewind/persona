package book

import (
	"testing"
	"time"

	"pgregory.net/rapid"
)

func TestRecordAgentLinkRetainsRound(t *testing.T) {
	now := time.Now()
	task := Todo{Agents: []TodoAgent{{MachineID: "box", SessionID: "worker", LinkedAt: now, Title: "name"}}}
	before := task.RecordAgentLink(TodoAgent{MachineID: "box", SessionID: "worker", LinkedAt: now.Add(time.Minute)})
	if !before.Equal(now) || len(task.Agents) != 1 || task.Agents[0].Title != "name" {
		t.Fatalf("lost continuing link: %+v", task.Agents)
	}
}

func TestReleaseSessionRevision(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		active := rapid.Bool().Draw(rt, "another worker")
		local := rapid.Bool().Draw(rt, "local")
		waiting := rapid.Bool().Draw(rt, "waiting")
		task := Todo{StateRevision: 7, Agents: []TodoAgent{{MachineID: "box", SessionID: "a"}}}
		if active {
			task.Agents = append(task.Agents, TodoAgent{MachineID: "box", SessionID: "b"})
		}
		if waiting {
			task.Supervision = &Supervision{State: ReviewNeedsUser}
		}
		want := int64(7)
		if local && !active && !waiting {
			want++
		}
		now := time.Now()
		if !task.ReleaseSession("box", "a", now, now, local) || task.ReleaseSession("box", "a", now, now, local) {
			rt.Fatal("release must be idempotent")
		}
		ApplyLinkRevisions(map[string]*Todo{"work": &task}, map[string]int64{"work": 6})
		if task.StateRevision != want {
			rt.Fatalf("revision=%d want %d", task.StateRevision, want)
		}
	})
}
