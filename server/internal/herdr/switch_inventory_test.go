package herdr

import (
	"context"
	"errors"
	"testing"
)

func TestSwitchRosterRequiresAnExplicitInventory(t *testing.T) {
	for _, raw := range []string{
		`{}`, `{"sessions":null}`, `{"sessions":[null]}`,
		`{"sessions":[{"default":false,"name":"dev"}]}`,
		`{"sessions":[{"default":false,"name":"dev","running":null}]}`,
		`{"sessions":[{"name":"dev","running":false}]}`,
		`{"sessions":[{"name":"dev","default":true,"running":false}]}`,
		`{"sessions":[{"name":"dev","default":false,"running":true}]}`,
		`{"sessions":[{"name":"dev","default":false,"running":false},{"name":"dev","default":false,"running":false}]}`,
	} {
		if _, err := switchRoster([]byte(raw)); err == nil {
			t.Errorf("accepted %s", raw)
		}
	}
	for _, raw := range []string{`{"sessions":[]}`, `{"sessions":[{"name":"dev","default":false,"running":false}]}`} {
		if _, err := switchRoster([]byte(raw)); err != nil {
			t.Fatal(err)
		}
	}
}

func TestSwitchSnapshotRequiresAnAtomicReply(t *testing.T) {
	ctx := context.Background()
	for _, reply := range []string{
		`{"snapshot":{}}`,
		`{"snapshot":{"panes":[]}}`,
		`{"snapshot":{"panes":null,"agents":[]}}`,
		`{"snapshot":{"panes":[],"agents":null}}`,
	} {
		c := &Client{Socket: fakeServer(t, func(string, map[string]any) string { return `"result":` + reply })}
		if _, err := c.Snapshot(ctx); err != nil {
			t.Fatalf("display snapshot: %v", err)
		}
		if _, err := c.SnapshotForSwitch(ctx); err == nil {
			t.Errorf("accepted %s", reply)
		}
	}
	want := snapshotFixture()
	c := &Client{Socket: fakeServerLimited(t, 8192, func(method string, params map[string]any) string {
		return snapshotReply(want, method, params)
	})}
	if _, err := c.SnapshotForSwitch(ctx); !errors.Is(err, ErrTruncated) {
		t.Fatalf("truncated switch reply: %v", err)
	}
	if _, err := c.Snapshot(ctx); err != nil {
		t.Fatalf("display rebuild: %v", err)
	}
}

func TestSwitchRequiresMatchingPanes(t *testing.T) {
	a := Agent{PaneID: "p", Agent: "claude", AgentStatus: "working"}
	for _, tc := range []struct {
		panes, agents []Agent
		ok            bool
	}{
		{[]Agent{}, []Agent{}, true},
		{[]Agent{a}, []Agent{a}, true},
		{[]Agent{a}, []Agent{}, false},
		{[]Agent{}, []Agent{a}, false},
		{[]Agent{a, a}, []Agent{a}, false},
		{[]Agent{a}, []Agent{a, a}, false},
		{[]Agent{{}}, []Agent{}, false},
		{[]Agent{a}, []Agent{{}}, false},
		{[]Agent{{PaneID: "p", LaunchPending: true}}, []Agent{}, false},
		{[]Agent{a}, []Agent{{PaneID: "p", Agent: "claude", AgentStatus: "working", LaunchPending: true}}, false},
		{[]Agent{a}, []Agent{{PaneID: "p", Agent: "claude", AgentStatus: "idle"}}, false},
		{[]Agent{a}, []Agent{{PaneID: "p", Agent: "claude", AgentStatus: "working", AgentSession: &AgentSession{Value: "other"}}}, false},
	} {
		if (&Snapshot{Panes: tc.panes, Agents: tc.agents}).completeForSwitch() != tc.ok {
			t.Errorf("panes %+v agents %+v", tc.panes, tc.agents)
		}
	}
}
