//go:build !assistant_shard || assistant_fleet

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type sessionProbeDevices struct {
	fleetDevs *fleetDevs
	supported bool
	answer    func(context.Context, json.RawMessage) (json.RawMessage, error)
	calls     int
}

func (d *sessionProbeDevices) devs() *devsOver {
	o := overDevs(d.fleetDevs)
	o.nodeAnnounced, o.callNode = d.NodeAnnounced, d.CallNode
	return o
}

func (d *sessionProbeDevices) NodeAnnounced(_, capability string) bool {
	d.fleetDevs.mu.Lock()
	defer d.fleetDevs.mu.Unlock()
	return d.supported && capability == nodeproto.SessionExists
}

func (d *sessionProbeDevices) CallNode(ctx context.Context, id, method string, params json.RawMessage) (json.RawMessage, error) {
	if method == devicewire.MethodSessionsExists {
		d.fleetDevs.mu.Lock()
		answer := d.answer
		if answer != nil {
			d.calls++
		}
		d.fleetDevs.mu.Unlock()
		if answer != nil {
			return answer(ctx, params)
		}
	}
	return d.fleetDevs.CallNode(ctx, id, method, params)
}

func physicalSessionProbeFixture() (*Service, *fleetDevs, *fleetNode) {
	d := newFleetDevs()
	n := d.add("box", "Computer")
	n.connected = time.Now().UTC().Add(-time.Minute)
	d.setSessions("box", []proto.Session{})
	n.call = func(method string, _ json.RawMessage) (any, error) {
		if method == DeviceSessionsList {
			return map[string]any{"sessions": []proto.Session{}}, nil
		}
		return map[string]any{}, nil
	}
	return withKnowledge(&Service{devs: d}), d, n
}

func TestPhysicalSessionMissingSingleSessionProbe(t *testing.T) {
	for _, tc := range []struct {
		name string
		raw  json.RawMessage
		err  error
		want bool
	}{
		{name: "present", raw: json.RawMessage(`{"exists":true}`), want: false},
		{name: "confirmed absent", raw: json.RawMessage(`{"exists":false}`), want: true},
		{name: "rpc error", err: errors.New("synthetic RPC failure"), want: false},
		{name: "deadline", err: context.DeadlineExceeded, want: false},
		{name: "malformed", raw: json.RawMessage(`{"exists":`), want: false},
		{name: "missing field", raw: json.RawMessage(`{}`), want: false},
		{name: "null field", raw: json.RawMessage(`{"exists":null}`), want: false},
		{name: "wrong type", raw: json.RawMessage(`{"exists":"false"}`), want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, d, _ := physicalSessionProbeFixture()
			probe := &sessionProbeDevices{fleetDevs: d, supported: true}
			probe.answer = func(_ context.Context, params json.RawMessage) (json.RawMessage, error) {
				var p devicewire.SessionsExistsParams
				if err := json.Unmarshal(params, &p); err != nil || p.SessionID != "worker" {
					t.Fatalf("bad existence params %s: %v", params, err)
				}
				return tc.raw, tc.err
			}
			s.devs = probe.devs()
			if got := s.logicalHistory().PhysicalSessionMissing(t.Context(), "box", "worker"); got != tc.want {
				t.Fatalf("physicalSessionMissing = %v, want %v", got, tc.want)
			}
			if probe.calls != 1 {
				t.Fatalf("existence calls = %d, want 1", probe.calls)
			}
			if got := len(d.callsTo("box", DeviceSessionsList)); got != 0 {
				t.Fatalf("full-list fallback calls = %d, want 0", got)
			}
		})
	}
}

func TestPhysicalSessionMissingOldNodeFallback(t *testing.T) {
	aliasRows := []proto.Session{
		func() proto.Session {
			row := proto.Session{SessionID: "runtime-row", SourceKind: "runtime"}
			row.SetAliases([]string{"worker"})
			return row
		}(),
		func() proto.Session {
			row := proto.Session{SessionID: "host-row", PaneID: "host-pane"}
			row.SetAliases([]string{"worker"})
			return row
		}(),
	}
	for _, tc := range []struct {
		name      string
		supported bool
		err       error
		rows      []proto.Session
		listRaw   any
		want      bool
		probeWant int
	}{
		{name: "capability absent empty list", rows: nil, want: true},
		{name: "capability absent alias forks", rows: aliasRows, want: false},
		{name: "unknown method", supported: true, err: errors.New("unknown method sessions.exists"), rows: aliasRows, probeWant: 1},
		{name: "method not found code", supported: true, err: &rpc.Error{Code: "method_not_found"}, rows: nil, want: true, probeWant: 1},
		{name: "malformed fallback", supported: true, err: &rpc.Error{Code: "unknown_method"}, listRaw: map[string]any{"sessions": "bad"}, probeWant: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, d, n := physicalSessionProbeFixture()
			rows := tc.rows
			n.call = func(method string, _ json.RawMessage) (any, error) {
				if method == DeviceSessionsList {
					if tc.listRaw != nil {
						return tc.listRaw, nil
					}
					return map[string]any{"sessions": rows}, nil
				}
				return map[string]any{}, nil
			}
			probe := &sessionProbeDevices{fleetDevs: d, supported: tc.supported}
			probe.answer = func(context.Context, json.RawMessage) (json.RawMessage, error) {
				return nil, tc.err
			}
			s.devs = probe.devs()
			if got := s.logicalHistory().PhysicalSessionMissing(t.Context(), "box", "worker"); got != tc.want {
				t.Fatalf("physicalSessionMissing = %v, want %v", got, tc.want)
			}
			if probe.calls != tc.probeWant {
				t.Fatalf("existence calls = %d, want %d", probe.calls, tc.probeWant)
			}
			if got := len(d.callsTo("box", DeviceSessionsList)); got != 1 {
				t.Fatalf("full-list fallback calls = %d, want 1", got)
			}
		})
	}
}

func TestPhysicalSessionMissingCacheAndCancellationStayFailClosed(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*fleetNode)
	}{
		{name: "current connection has no list", mutate: func(n *fleetNode) { n.unlisted = true }},
		{name: "reconnect grace", mutate: func(n *fleetNode) { n.shownUntil = time.Now().Add(time.Minute) }},
		{name: "offline", mutate: func(n *fleetNode) { n.away = true }},
		{name: "cached exact row is live", mutate: func(n *fleetNode) {
			n.sessions = []proto.Session{{SessionID: "worker"}}
		}},
		{name: "cached alias row is live", mutate: func(n *fleetNode) {
			row := proto.Session{SessionID: "other"}
			row.SetAliases([]string{"worker"})
			n.sessions = []proto.Session{row}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, d, n := physicalSessionProbeFixture()
			tc.mutate(n)
			probe := &sessionProbeDevices{fleetDevs: d, supported: true}
			probe.answer = func(context.Context, json.RawMessage) (json.RawMessage, error) {
				return json.RawMessage(`{"exists":false}`), nil
			}
			s.devs = probe.devs()
			if s.logicalHistory().PhysicalSessionMissing(t.Context(), "box", "worker") {
				t.Fatal("display-cache-only or live-cache match declared the session missing")
			}
			if probe.calls != 0 || len(d.callsTo("box", DeviceSessionsList)) != 0 {
				t.Fatal("an already fail-closed cache state made an RPC")
			}
		})
	}

	t.Run("cancelled parent makes no probe", func(t *testing.T) {
		s, d, _ := physicalSessionProbeFixture()
		probe := &sessionProbeDevices{fleetDevs: d, supported: true}
		probe.answer = func(context.Context, json.RawMessage) (json.RawMessage, error) {
			return json.RawMessage(`{"exists":false}`), nil
		}
		s.devs = probe.devs()
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if s.logicalHistory().PhysicalSessionMissing(ctx, "box", "worker") {
			t.Fatal("cancelled probe declared the session missing")
		}
		if probe.calls != 0 || len(d.callsTo("box", DeviceSessionsList)) != 0 {
			t.Fatal("cancelled probe made an RPC")
		}
	})
}

func TestPhysicalSessionMissingBudgetAndParentDeadline(t *testing.T) {
	s, d, _ := physicalSessionProbeFixture()
	probe := &sessionProbeDevices{fleetDevs: d, supported: true}
	probe.answer = func(ctx context.Context, _ json.RawMessage) (json.RawMessage, error) {
		deadline, ok := ctx.Deadline()
		if !ok {
			t.Fatal("existence probe has no deadline")
		}
		remaining := time.Until(deadline)
		if remaining <= 3*time.Second || remaining > physicalSessionProbeBudget {
			t.Fatalf("probe budget = %v, want more than 3s and at most %v", remaining, physicalSessionProbeBudget)
		}
		return json.RawMessage(`{"exists":false}`), nil
	}
	s.devs = probe.devs()
	if !s.logicalHistory().PhysicalSessionMissing(t.Context(), "box", "worker") {
		t.Fatal("confirmed absence did not return true")
	}

	parent, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	probe.answer = func(ctx context.Context, _ json.RawMessage) (json.RawMessage, error) {
		if remaining := time.Until(mustDeadline(t, ctx)); remaining > time.Second {
			t.Fatalf("child deadline %v exceeds parent budget", remaining)
		}
		return nil, context.DeadlineExceeded
	}
	if s.logicalHistory().PhysicalSessionMissing(parent, "box", "worker") {
		t.Fatal("deadline error declared the session missing")
	}
}

func mustDeadline(t *testing.T, ctx context.Context) time.Time {
	t.Helper()
	deadline, ok := ctx.Deadline()
	if !ok {
		t.Fatal("context has no deadline")
	}
	return deadline
}

func TestOwnerResultArchivedFinalGuardAddsNoProbe(t *testing.T) {
	d := newOwnerDeliveryDevs()
	probe := &sessionProbeDevices{fleetDevs: d}
	s, f, todo, at := ownerDeliveryTaskWithDevs(t, nil, probe.devs())
	archiveOwnerDeliveryWorker(d, true)
	ownerDeliveryHistory(f, todo.Origin, ownerDeliveryInput(at.Add(time.Nanosecond), true))
	delivery := s.ownerResultDelivery(t.Context(), todo.Origin, todo, conclusionInput{Note: investigationAnswer})
	if delivery == nil || delivery.messageID() == "" {
		t.Fatal("archived worker did not establish its delivery proof")
	}
	d.mu.Lock()
	probe.supported = true
	probe.answer = func(context.Context, json.RawMessage) (json.RawMessage, error) {
		t.Fatal("final transaction guard made a sessions.exists RPC")
		return nil, nil
	}
	d.mu.Unlock()
	if !delivery.current(s, todoNow(s, todo.ID)) {
		t.Fatal("unchanged final guard did not accept")
	}
	d.mu.Lock()
	calls := probe.calls
	d.mu.Unlock()
	if calls != 0 {
		t.Fatalf("final guard made %d existence RPCs", calls)
	}
}
