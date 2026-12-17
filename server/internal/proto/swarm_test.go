package proto_test

import (
	"encoding/json"
	"net/url"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

func TestParseSwarmQuery(t *testing.T) {
	t.Run("defaults", func(t *testing.T) {
		q, err := proto.ParseSwarmQuery(url.Values{})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if q.SinceSeq != 0 || q.Limit != nil || q.Summary {
			t.Fatalf("got %+v, want zero defaults", q)
		}
	})

	t.Run("explicit values and clamping", func(t *testing.T) {
		q, err := proto.ParseSwarmQuery(url.Values{
			"since_seq": {"42"},
			"limit":     {"9999"},
			"summary":   {"true"},
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if q.SinceSeq != 42 || q.Limit == nil || *q.Limit != proto.SwarmMaxLimit || !q.Summary {
			t.Fatalf("got %+v, want since_seq=42 limit=%d summary=true", q, proto.SwarmMaxLimit)
		}
	})

	t.Run("limit zero and summary variants", func(t *testing.T) {
		for _, tc := range []struct {
			raw  string
			want bool
		}{
			{"1", true},
			{"true", true},
			{"0", false},
			{"false", false},
		} {
			q, err := proto.ParseSwarmQuery(url.Values{"limit": {"0"}, "summary": {tc.raw}})
			if err != nil {
				t.Fatalf("summary=%q: unexpected error: %v", tc.raw, err)
			}
			if q.Limit == nil || *q.Limit != 0 || q.Summary != tc.want {
				t.Fatalf("summary=%q: got %+v", tc.raw, q)
			}
		}
	})

	t.Run("invalid values", func(t *testing.T) {
		for _, vals := range []url.Values{
			{"since_seq": {"-1"}},
			{"since_seq": {"abc"}},
			{"limit": {"-5"}},
			{"limit": {"not-a-num"}},
			{"summary": {"yes"}},
			{"summary": {"2"}},
		} {
			if _, err := proto.ParseSwarmQuery(vals); err == nil {
				t.Fatalf("ParseSwarmQuery(%v) = nil error, want error", vals)
			}
		}
	})
}

func TestSwarmBoardStampMachineAndJSON(t *testing.T) {
	empty := proto.EmptySwarmBoard("agy2-abc")
	raw, err := json.Marshal(empty)
	if err != nil {
		t.Fatal(err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded["present"] != false || decoded["session_id"] != "agy2-abc" {
		t.Fatalf("unexpected empty board JSON: %s", raw)
	}
	if members, ok := decoded["members"].([]any); !ok || len(members) != 0 {
		t.Fatalf("expected non-null empty members array, got %s", raw)
	}
	if msgs, ok := decoded["messages"].([]any); !ok || len(msgs) != 0 {
		t.Fatalf("expected non-null empty messages array, got %s", raw)
	}

	board := proto.SwarmBoard{
		Present: true,
		Members: []proto.SwarmMember{
			{Name: "w1", SessionID: wireids.SessionID("agy2-w1")},
			{Name: "w2"},
			{Name: "w3", SessionID: wireids.SessionID("agy2-w3"), MachineID: wireids.MachineID("m-other")},
		},
	}
	board.StampMachine("m-dev", "agy2-coord")
	if board.MachineID != "m-dev" || board.SessionID != "agy2-coord" {
		t.Fatalf("unexpected stamped board: %+v", board)
	}
	if board.Members[0].MachineID != "m-dev" {
		t.Fatalf("member w1 machine_id = %q, want m-dev", board.Members[0].MachineID)
	}
	if board.Members[1].MachineID != "" {
		t.Fatalf("member w2 without session_id should not get machine_id, got %q", board.Members[1].MachineID)
	}
	if board.Members[2].MachineID != "m-other" {
		t.Fatalf("member w3 pre-stamped machine_id overwritten: %q", board.Members[2].MachineID)
	}
	if board.Messages == nil {
		t.Fatal("StampMachine must ensure non-nil Messages slice")
	}
}
