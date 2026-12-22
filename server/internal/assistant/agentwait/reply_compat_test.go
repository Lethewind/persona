package agentwait

import (
	"encoding/json"
	"testing"
	"time"
)

func TestShouldRetireMergedReplyWakeOnlyAcrossPolicies(t *testing.T) {
	cases := []struct {
		name            string
		cur, next       ReplyWakeMode
		curKey, nextKey string
		want            bool
	}{
		{"same deferred", ReplyWakeDeferred, ReplyWakeDeferred, "old", "new", false},
		{"same immediate", ReplyWakeImmediate, ReplyWakeImmediate, "old", "new", false},
		{"cross policy", ReplyWakeDeferred, ReplyWakeImmediate, "old", "new", true},
		{"empty old key", ReplyWakeDeferred, ReplyWakeNone, "", "new", false},
		{"same key", ReplyWakeDeferred, ReplyWakeNone, "same", "same", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ShouldRetireMergedReplyWake(tc.cur, tc.next, tc.curKey, tc.nextKey); got != tc.want {
				t.Fatalf("retire decision = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestLegacyReplyWakeID(t *testing.T) {
	for _, suffix := range []string{"deferred", "none"} {
		id := "todo-1|agent_send_replies@conv-1:" + suffix
		if got, ok := LegacyReplyWakeID(id); !ok || got != "todo-1|agent_send_replies@conv-1" {
			t.Fatalf("legacy ID %q did not normalize: got %q ok=%v", id, got, ok)
		}
	}
	for _, id := range []string{"todo-1|agent_send_replies@conv-1", "todo-1|review@conv-1:deferred", "todo-1|agent_send_replies@conv-1:other"} {
		if got, ok := LegacyReplyWakeID(id); ok || got != id {
			t.Fatalf("unrelated ID %q was migrated: got %q ok=%v", id, got, ok)
		}
	}
}

func TestMigrateLegacyReplyWakeIDsMergesAndRekeys(t *testing.T) {
	type record struct{ id, key, policy string }
	pending := map[string]record{
		"todo|agent_send_replies@conv:deferred": {id: "todo|agent_send_replies@conv", key: "old", policy: "deferred"},
		"todo|agent_send_replies@conv":          {id: "todo|agent_send_replies@conv", key: "canonical", policy: "immediate"},
	}
	keys := MigrateLegacyReplyWakeIDs(pending, func(g record) (string, string, string) { return g.id, g.key, g.policy }, func(legacy, canonical record) record {
		canonical.key = canonical.key + "+" + legacy.key
		return canonical
	})
	if _, exists := pending["todo|agent_send_replies@conv:deferred"]; exists {
		t.Fatal("old suffix key was not deleted")
	}
	if got := pending["todo|agent_send_replies@conv"].key; got != "canonical+old" {
		t.Fatalf("canonical merge lost policy data: %q", got)
	}
	if keys["old"] != "old" {
		t.Fatalf("legacy wake key was not observed: %+v", keys)
	}
}

func TestMigrateLegacyReplyWakeIDsRejectsSuffixAndPolicyMismatch(t *testing.T) {
	type record struct{ id, key, policy string }
	cases := []struct {
		name, storageID string
		record          record
	}{
		{"natural suffix in conversation", "todo|agent_send_replies@conv:deferred", record{id: "todo|agent_send_replies@conv:deferred", key: "old", policy: "deferred"}},
		{"suffix disagrees with policy", "todo|agent_send_replies@conv:deferred", record{id: "todo|agent_send_replies@conv", key: "old", policy: "none"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pending := map[string]record{tc.storageID: tc.record}
			keys := MigrateLegacyReplyWakeIDs(pending, func(g record) (string, string, string) { return g.id, g.key, g.policy }, func(legacy, canonical record) record {
				t.Fatal("a non-legacy record was merged")
				return canonical
			})
			if len(keys) != 0 || pending[tc.storageID] != tc.record {
				t.Fatalf("a natural suffix or policy mismatch was migrated: keys=%v pending=%+v", keys, pending)
			}
		})
	}
}

func TestReplyWakeHandoverLegacyMirrorRoundTrip(t *testing.T) {
	start := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	for _, mode := range []ReplyWakeMode{ReplyWakeDeferred, ReplyWakeNone} {
		t.Run(mode.String(), func(t *testing.T) {
			target := NewReplyWakeHandoverTarget(start, start, start, "input-1", "Worker", "replied", 1, false, true, "wake-1")
			batch := NewReplyWakeHandoverBatch(map[string]ReplyWakeHandoverTarget{"m\x00s": target}, start, 4, "wake-1", mode, 15*time.Minute, start.Add(15*time.Minute))
			var combined ReplyWakeHandoverBatch
			combined = combined.WithPolicyBatch(batch)
			if !combined.LegacyMirror() || combined.WakeKey() != "wake-1" || len(combined.Targets()) != 1 {
				t.Fatalf("legacy mirror is missing active state: %+v", combined)
			}
			raw, err := json.Marshal(combined)
			if err != nil {
				t.Fatal(err)
			}
			var legacy struct {
				Targets           map[string]ReplyWakeHandoverTarget
				WakeKey           string
				ReplyWake         ReplyWakeMode
				ReplyWakeInterval time.Duration
				ReplyWakeDue      time.Time
			}
			if err := json.Unmarshal(raw, &legacy); err != nil {
				t.Fatal(err)
			}
			if legacy.WakeKey != "wake-1" || len(legacy.Targets) != 1 {
				t.Fatalf("old reader lost the mirrored batch: %+v", legacy)
			}
			if legacy.ReplyWake != mode || legacy.ReplyWakeInterval != 15*time.Minute || !legacy.ReplyWakeDue.Equal(start.Add(15*time.Minute)) {
				t.Fatalf("middle reader lost the original policy or deadline: %+v", legacy)
			}
			var restored ReplyWakeHandoverBatch
			if err := json.Unmarshal(raw, &restored); err != nil {
				t.Fatal(err)
			}
			batches := restored.AllBatches()
			if len(batches) != 1 || batches[0].ReplyWake() != mode || batches[0].ReplyWakeInterval() != 15*time.Minute || batches[0].Epoch() != 4 {
				t.Fatalf("new reader restored a duplicate or wrong policy: %+v", batches)
			}
		})
	}
}

func TestReplyWakeHandoverLegacyMirrorPrefersDeferred(t *testing.T) {
	start := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	none := NewReplyWakeHandoverBatch(map[string]ReplyWakeHandoverTarget{"m\x00none": {}}, start, 1, "wake-none", ReplyWakeNone, 0, time.Time{})
	deferred := NewReplyWakeHandoverBatch(map[string]ReplyWakeHandoverTarget{"m\x00deferred": {}}, start, 2, "wake-deferred", ReplyWakeDeferred, 15*time.Minute, start.Add(15*time.Minute))
	var combined ReplyWakeHandoverBatch
	combined = combined.WithPolicyBatch(none).WithPolicyBatch(deferred)
	if combined.ReplyWake() != ReplyWakeDeferred || combined.ReplyWakeInterval() != 15*time.Minute || !combined.ReplyWakeDue().Equal(start.Add(15*time.Minute)) {
		t.Fatalf("mixed mirror did not prefer the deferred policy: %+v", combined)
	}
	if len(combined.Targets()) != 2 || len(combined.AllBatches()) != 2 {
		t.Fatalf("mixed mirror lost targets or duplicated policies: %+v", combined)
	}
}
