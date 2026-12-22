package taskapp

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestProbeSessionStop(t *testing.T) {
	notFound := func(data string) error { return &rpc.Error{Code: proto.CodeNotFound, Data: json.RawMessage(data)} }
	const proof = `{"session_id":"worker","confirmed_stopped":true}`
	const history = `{"session_id":"worker","confirmed_stopped":true,"stopped_history":{"session_id":"worker","agent":"codex","source_kind":"codex_history","status":"offline","rev":54,"updated_at":"2025-01-01T01:00:00Z","capabilities":{"read":true}}}`
	for _, tc := range []struct {
		name, reply         string
		err                 error
		park, read, missing bool
	}{
		{"retained launch", proof, nil, true, false, false},
		{"archived", history, nil, true, true, false},
		{"old info", `{"session_id":"worker","stop_cause":"task_completed","transcript_path":"archived_sessions/rollout-old.jsonl"}`, nil, false, false, false},
		{"old unavailable", `{"session_id":"worker","history_unavailable":true}`, nil, false, false, false},
		{"old no transcript", "", notFound(`{"reason":"no_transcript"}`), false, false, false},
		{"no transcript with extra data", "", notFound(`{"reason":"no_transcript","confirmed_stopped":true}`), false, false, false},
		{"unknown", "", notFound(`{"reason":"unknown_session"}`), true, false, true},
		{"confirmed missing", "", notFound(`{"confirmed_missing":true}`), true, false, true},
		{"retryable missing", "", notFound(`{"confirmed_missing":true,"retryable":true}`), false, false, false},
		{"ambiguous reason", "", notFound(`{"reason":"unknown_session","confirmed_missing":false}`), false, false, false},
		{"pending input", strings.Replace(history, `"rev":54`, `"rev":54,"starting":true`, 1), nil, false, false, false},
		{"no read access", strings.Replace(history, `"read":true`, `"read":false`, 1), nil, false, false, false},
		{"uncoded", "", errors.New("session not found"), false, false, false},
		{"runtime away", "", &rpc.Error{Code: "runtime_away", Data: json.RawMessage(proof)}, false, false, false},
		{"timeout", proof, context.DeadlineExceeded, false, false, false},
		{"mismatched", `{"session_id":"other","confirmed_stopped":true}`, nil, false, false, false},
		{"mismatched history", `{"session_id":"worker","confirmed_stopped":true,"stopped_history":{"session_id":"other","status":"offline","capabilities":{"read":true}}}`, nil, false, false, false},
		{"contradiction", `{"session_id":"worker","confirmed_stopped":true,"stopped_history":{"session_id":"worker","status":"working","capabilities":{"read":true}}}`, nil, false, false, false},
		{"malformed", `{"session_id":"worker","confirmed_stopped":"yes"}`, nil, false, false, false},
		{"reconnect", proof, nil, false, false, false},
		{"stale", proof, nil, false, false, false},
		{"cancelled", proof, nil, false, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var generation uint64
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			call := func(_ context.Context, machine, method string, params, out any) error {
				args := params.(map[string]any)
				if method != "session.info" || machine != "box" || args["session_id"] != "worker" || args["check_stopped"] != true {
					t.Fatalf("unexpected probe %s %s %v", machine, method, args)
				}
				if tc.name == "stale" {
					t.Fatal("called a stale node")
				}
				if tc.name == "reconnect" {
					generation++
				}
				if tc.name == "cancelled" {
					cancel()
				}
				if tc.err != nil {
					return tc.err
				}
				return json.Unmarshal([]byte(tc.reply), out)
			}
			row, ok := ProbeSessionStop(ctx, "box", "worker", call, func(string) bool { return tc.name != "stale" }, func(string) (uint64, time.Time) { return generation, time.Time{} })
			if ok != tc.park || (row != nil) != tc.read || row != nil && (row.MachineID != "box" || !ProvenStoppedRow(*row)) {
				t.Fatalf("got row=%+v stopped=%v", row, ok)
			}
			if SessionConfirmedMissing(tc.err) != tc.missing || inboxreconcile.SessionInfoConfirmedMissing(tc.err) != tc.missing {
				t.Fatal("proof of a stop changed missing-session semantics")
			}
		})
	}
}

func TestParkPresenceChecksAllAliases(t *testing.T) {
	idle := proto.Session{SessionID: "worker", Status: proto.StatusIdle}
	offline := proto.Session{SessionID: "worker", Status: proto.StatusOffline, Archived: true}
	for _, c := range []proto.Session{{Status: proto.StatusWorking, Archived: true}, {Starting: true}, {BackgroundWorking: true}, {QueuedRelayed: 1}, {Archived: true, PaneID: "live"}} {
		c.SessionID = "terminal"
		c.SetAliases([]string{"worker"})
		for _, rows := range [][]proto.Session{{idle, c}, {c, offline}, {offline, idle, c}} {
			if listed, executing := ParkPresence(rows, "worker", nil); !listed || !executing {
				t.Fatalf("missed busy alias %+v", c)
			}
		}
	}
	if listed, executing := ParkPresence([]proto.Session{idle}, "worker", nil); !listed || executing {
		t.Fatal("idle Agent blocked")
	}
	if listed, _ := ParkPresence([]proto.Session{idle}, "other", nil); listed {
		t.Fatal("another Agent matched")
	}
}

func TestStoppedHistoryIsOnlyAReadAddress(t *testing.T) {
	links := [][2]string{{"box", "present"}, {"box", "alias"}, {"box", "old"}, {"box", "released"}, {"box", "missing"}, {"box", "archived"}}
	gone := map[[2]string]bool{{"box", "old"}: true}
	rows := []proto.Session{{MachineID: "box", SessionID: "present", Status: proto.StatusWorking}}
	rows[0].SetAliases([]string{"alias"})
	got := WithStoppedHistory(t.Context(), rows, gone, len(links), func(i int) (string, string, bool) { return links[i][0], links[i][1], i != 3 },
		func(_ context.Context, machine, id string) *proto.Session {
			if id == "missing" {
				return nil
			}
			if id != "archived" {
				t.Fatalf("unnecessary probe of %q", id)
			}
			return &proto.Session{MachineID: machine, SessionID: id, Status: proto.StatusOffline, SourceKind: "codex_history", Agent: "codex"}
		})
	if len(got) != 2 || got[0].Status != proto.StatusWorking || got[1].Status != proto.StatusOffline || !ProvenStoppedRow(got[1]) {
		t.Fatalf("rows %+v", got)
	}
	if _, ok := AllStoppedSince(got[1], time.Now()); ok {
		t.Fatal("stop alone was taken as turn closure")
	}
}

func TestParkConnectionsKeepTheFirstObservation(t *testing.T) {
	var generation uint64
	epoch := func(machine string) (uint64, time.Time) {
		if machine == "first" {
			return generation, time.Time{}
		}
		return 0, time.Time{}
	}
	checks := ParkConnections{}
	fresh := func(string) bool { return true }
	checks.Observe("first", epoch)
	checks.Observe("second", epoch)
	if !checks.Current(fresh, epoch) || checks.Current(func(machine string) bool { return machine != "first" }, epoch) {
		t.Fatal("incorrect reachability")
	}
	generation++
	checks.Observe("first", epoch)
	if checks.Current(fresh, epoch) {
		t.Fatal("a reconnect between Agent reads invalidated the first proof")
	}
}

func TestParkPresenceKeepsNewWorkAfterReport(t *testing.T) {
	at := time.Now()
	report := func(c proto.Session) (time.Time, bool) { return at, c.SessionID == "worker" }
	row := proto.Session{SessionID: "worker", Status: proto.StatusDone, State: proto.StateWorking, BackgroundWorking: true,
		Background: []proto.BackgroundTask{{ID: "shell", Kind: "shell", MovedFromForeground: true, StartedAt: at.Add(-time.Minute)}}}
	for _, tc := range []struct {
		status string
		start  time.Time
		busy   bool
	}{
		{proto.StatusWorking, at.Add(-time.Minute), true},
		{proto.StatusDone, at.Add(time.Second), true},
		{proto.StatusDone, at.Add(-time.Minute), false},
	} {
		row.Status, row.Background[0].StartedAt = tc.status, tc.start
		if _, busy := ParkPresence([]proto.Session{row}, row.SessionID, report); busy != tc.busy {
			t.Errorf("%+v: busy=%v", tc, busy)
		}
	}
}
