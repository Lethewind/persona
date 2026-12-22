//go:build !hub_shard || hub_push

package hub

import (
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// Only a P0 card that holds an agent on an approval breaks through Focus (#18008): routine questions, plans and forms
// are active, a P1 escalation active, a P2 card passive.
func TestCardInterruptionByUrgency(t *testing.T) {
	cases := []struct {
		name  string
		level string
		ix    proto.Interaction
		want  string
	}{
		{"a permission, the card's own level", "", proto.Interaction{Kind: proto.IxPermission}, interruptionTimeSensitive},
		{"a permission at P0", assistantwire.LevelP0, proto.Interaction{Kind: proto.IxPermission}, interruptionTimeSensitive},
		{"a screen dialog at P0", assistantwire.LevelP0, proto.Interaction{Kind: proto.IxScreen}, interruptionTimeSensitive},
		{"a secret handoff", "", proto.Interaction{Kind: proto.IxPermission, ToolName: proto.SecretHandoffTool}, interruptionTimeSensitive},
		{"a question", "", proto.Interaction{Kind: proto.IxQuestion}, interruptionActive},
		{"the assistant asks", assistantwire.LevelP0, proto.Interaction{Kind: proto.IxQuestion, ToolName: "ask_user"}, interruptionActive},
		{"a plan", assistantwire.LevelP0, proto.Interaction{Kind: proto.IxPlan}, interruptionActive},
		{"an MCP form", "", proto.Interaction{Kind: proto.IxElicitation}, interruptionActive},
		{"the manager decides for an agent", "", proto.Interaction{Kind: proto.IxPermission, ToolName: workCardTool}, interruptionActive},
		{"a P1 escalated permission", assistantwire.LevelP1, proto.Interaction{Kind: proto.IxPermission}, interruptionActive},
		{"a P1 question", assistantwire.LevelP1, proto.Interaction{Kind: proto.IxQuestion}, interruptionActive},
		{"a P2 permission", assistantwire.LevelP2, proto.Interaction{Kind: proto.IxPermission}, interruptionPassive},
		{"a P2 question", assistantwire.LevelP2, proto.Interaction{Kind: proto.IxQuestion}, interruptionPassive},
	}
	for _, c := range cases {
		if got := cardInterruption(c.level, c.ix); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

// With default settings (a card's own level, no grading), a question, a plan and a decision are active and only a
// permission is time-sensitive, in every language (Principle 1, defaults first).
func TestInteractionPayloadDefaultInterruption(t *testing.T) {
	for _, l := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		for kind, want := range map[string]string{
			proto.IxQuestion: interruptionActive, proto.IxPlan: interruptionActive, proto.IxElicitation: interruptionActive,
			proto.IxPermission: interruptionTimeSensitive, proto.IxScreen: interruptionTimeSensitive,
		} {
			ix := proto.Interaction{ID: "ix_" + kind, MachineID: "m", SessionID: "s", Kind: kind, Summary: "x"}
			aps := interactionPayloadIn(l, ix, "box")["aps"].(map[string]any)
			if aps["interruption-level"] != want || aps["sound"] != "default" {
				t.Errorf("%s %s: aps %v, want %s", l, kind, aps, want)
			}
		}
		// The card's own level counts when nothing else names one.
		ix := proto.Interaction{ID: "ix_p2", Kind: proto.IxPermission, PushLevel: assistantwire.LevelP2}
		if got := interactionPayloadIn(l, ix, "box")["aps"].(map[string]any)["interruption-level"]; got != interruptionPassive {
			t.Errorf("%s: a P2 card's own level gave %v", l, got)
		}
	}
	n := decideNotification(t)
	if got := decidePayloadIn(assistantwire.AssistantID, "m", "Persona", "conv1", n.Title, n.Body, *n.Todo)["aps"].(map[string]any)["interruption-level"]; got != interruptionActive {
		t.Fatalf("a decision: %v", got)
	}
}

// What reaches APNs: the manager's push level picks the card's interruption level, and quiet hours still hush every
// one of them to passive without a sound (the existing downgrade is kept).
func TestCardPushInterruptionOnAPNs(t *testing.T) {
	h, f := testLive(t)
	disablePushGradingForTest(t, h.push)
	day := time.Date(2026, 11, 6, 14, 0, 0, 0, time.UTC)
	var clock atomic.Int64
	clock.Store(day.UnixNano())
	h.push.now = func() time.Time { return time.Unix(0, clock.Load()).UTC() }
	if err := h.push.setPrefs("phone", NotifyPrefs{Input: true, Done: DoneOff,
		Quiet: QuietHours{Enabled: true, Start: "23:00", End: "07:00", TZ: "UTC"}}); err != nil {
		t.Fatal(err)
	}
	send := []struct {
		ix    proto.Interaction
		level string
		want  string
	}{
		{proto.Interaction{ID: "ix_perm", MachineID: "m", SessionID: "s", Kind: proto.IxPermission, Summary: "run rm"}, "", interruptionTimeSensitive},
		{proto.Interaction{ID: "ix_q", MachineID: "m", SessionID: "s", Kind: proto.IxQuestion, Summary: "pick one"}, "", interruptionActive},
		{proto.Interaction{ID: "ix_plan", MachineID: "m", SessionID: "s", Kind: proto.IxPlan, Summary: "plan"}, assistantwire.LevelP0, interruptionActive},
		{proto.Interaction{ID: "ix_esc", MachineID: "m", SessionID: "s", Kind: proto.IxPermission, Summary: "escalated"}, assistantwire.LevelP1, interruptionActive},
		{proto.Interaction{ID: "ix_bg", MachineID: "m", SessionID: "s", Kind: proto.IxQuestion, Summary: "fyi"}, assistantwire.LevelP2, interruptionPassive},
	}
	for i, s := range send {
		h.notifyInteractionAt(assistantwire.AssistantID, s.ix, "box", false, s.level, "")
		a := apsOf(t, f.calls(t, i+1)[i])
		if a["interruption-level"] != s.want || a["sound"] != "default" {
			t.Fatalf("%s by day: %v, want %s", s.ix.ID, a, s.want)
		}
	}
	// Inside the window even a blocking approval arrives passive and silent.
	clock.Store(day.Add(12 * time.Hour).UnixNano())
	h.notifyInteraction(assistantwire.AssistantID, proto.Interaction{ID: "ix_night", MachineID: "m", SessionID: "s", Kind: proto.IxPermission, Summary: "run rm"}, "box", false)
	if a := apsOf(t, f.calls(t, len(send)+1)[len(send)]); a["interruption-level"] != interruptionPassive || a["sound"] != nil {
		t.Fatalf("a permission inside quiet hours: %v", a)
	}
}

// An assistant push the manager marked P2 itself (an informational summary) is passive; one whose level the hub
// derived, or a P0 / P1 one, names no level and stays active as before.
func TestSummaryPushInterruption(t *testing.T) {
	h, f := gradingHub(t)
	disablePushGradingForTest(t, h.push)
	send := []struct {
		level string
		want  any
	}{
		{assistantwire.LevelP2, interruptionPassive},
		{"", nil},
		{assistantwire.LevelP1, nil},
		{assistantwire.LevelP0, nil},
	}
	for i, s := range send {
		if err := h.deliverPush(gradingNotification(s.level, "key-"+s.level, "summary "+s.level)); err != nil {
			t.Fatal(err)
		}
		if a := apsOf(t, f.calls(t, i+1)[i]); a["interruption-level"] != s.want || a["sound"] != "default" {
			t.Fatalf("an assistant push at %q: %v, want %v", s.level, a, s.want)
		}
	}
}

func TestWithInterruption(t *testing.T) {
	in := map[string]any{"aps": map[string]any{"sound": "default"}, "x": 1}
	out := withInterruption(in, interruptionPassive)
	if out["aps"].(map[string]any)["interruption-level"] != interruptionPassive || in["aps"].(map[string]any)["interruption-level"] != nil {
		t.Fatalf("out %v, in %v", out, in)
	}
	if got := withInterruption(in, ""); got["aps"].(map[string]any)["interruption-level"] != nil {
		t.Fatalf("no level: %v", got)
	}
	if got := withInterruption(map[string]any{"x": 1}, interruptionActive); got["aps"] != nil {
		t.Fatalf("no aps: %v", got)
	}
}
