//go:build !hub_shard || hub_push

package hub

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// These tests pin NotifyPush's session mutes and keyless notify_user cooldown. Every time read uses
// the pusher's injected clock; none waits on the wall clock.

func keylessNotify(machine, session, title, body string) assistantwire.Notification {
	return assistantwire.Notification{
		ID: "ntf_" + randomHex(8), Kind: assistantwire.NotifyPush, Subtitle: "Persona",
		DeviceID: machine, SessionID: session, Title: title, Body: body, Asked: true,
		GateClass: assistantwire.PushGateSubscribed,
	}
}

func notifyDropOf(out *pushOutcome) string {
	if out == nil {
		return ""
	}
	return out.dropped
}

// A muted push is a delivery drop, not a grading intercept. Unmuting releases no explicit state:
// the muted attempt never reserved the cooldown, so the identical alert can go out immediately.
func TestNotifyPushHonorsSessionMuteWithoutSpendingCooldown(t *testing.T) {
	h, f := gradingHub(t)
	attempts := gradingAttempts(h)
	h.mutes = &Pins{Sessions: []string{"m1/quiet"}}

	out, err := h.deliverPushFrom(assistantwire.AssistantID, keylessNotify("m1", "quiet", "Done", "all green"))
	if err != nil {
		t.Fatal(err)
	}
	if notifyDropOf(out) != interceptReasonMuted || heldOf(out) != "" || out.devices != 0 {
		t.Fatalf("muted NotifyPush = %+v, want dropped %q without held", out, interceptReasonMuted)
	}
	answer := notifyAnswer(out)
	if answer.Held || answer.Reason != interceptReasonMuted || answer.Devices == nil || *answer.Devices != 0 {
		t.Fatalf("muted notifyAnswer = %+v, want held=false, reason=muted, devices=0", answer)
	}
	if *attempts != 0 || len(h.push.heldPushesView("", 0)) != 0 {
		t.Fatalf("muted push made %d APNs attempts and %d intercepts, want zero", *attempts, len(h.push.heldPushesView("", 0)))
	}

	h.mutes = &Pins{}
	out, err = h.deliverPushFrom(assistantwire.AssistantID, keylessNotify("m1", "quiet", "Done", "all green"))
	if err != nil || heldOf(out) != "" || notifyDropOf(out) != "" || out.devices == 0 {
		t.Fatalf("first alert after unmute = %+v, err=%v, want delivered", out, err)
	}
	f.calls(t, 1)
}

// A legal session-only reference resolves the real machine before applying the exact same session,
// space and Allowed rules as a complete machine/session reference.
func TestNotifyPushSessionOnlyReferenceHonorsMutes(t *testing.T) {
	for _, tc := range []struct {
		name  string
		mutes Pins
		muted bool
	}{
		{name: "session mute", mutes: Pins{Sessions: []string{"m1/s1"}}, muted: true},
		{name: "space mute", mutes: Pins{Spaces: []string{"m1/team"}}, muted: true},
		{name: "allowed inside muted space", mutes: Pins{Spaces: []string{"m1/team"}, Allowed: []string{"m1/s1"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, f := gradingHub(t)
			h.mutes = &tc.mutes
			m := newMachine(h, MachineConfig{ID: "m1", Name: "m1"})
			m.mu.Lock()
			m.sessions = []proto.Session{{MachineID: "m1", SessionID: "s1", SpaceName: "team"}}
			m.mu.Unlock()
			h.fleet.mu.Lock()
			h.machines = []*Machine{m}
			h.byID = map[string]*Machine{"m1": m}
			h.fleet.mu.Unlock()

			for _, machine := range []string{"m1", ""} {
				out, err := h.deliverPushFrom(assistantwire.AssistantID, keylessNotify(machine, "s1", "Done", machine))
				if err != nil {
					t.Fatalf("machine %q: %v", machine, err)
				}
				if tc.muted {
					if notifyDropOf(out) != interceptReasonMuted || heldOf(out) != "" || out.devices != 0 {
						t.Fatalf("machine %q: outcome = %+v, want muted drop", machine, out)
					}
					if answer := notifyAnswer(out); answer.Held || answer.Reason != interceptReasonMuted {
						t.Fatalf("machine %q: answer = %+v, want non-held muted reason", machine, answer)
					}
				} else if heldOf(out) != "" || notifyDropOf(out) != "" || out.devices == 0 {
					t.Fatalf("machine %q: Allowed outcome = %+v, want delivered", machine, out)
				}
			}
			wantAttempts := 2
			if tc.muted {
				wantAttempts = 0
			}
			f.calls(t, wantAttempts)
			if got := len(h.push.heldPushesView("", 0)); got != 0 {
				t.Fatalf("mute gate recorded %d grading intercepts, want 0", got)
			}
		})
	}
}

// The first keyless P1 is held by grading and reaches no route. Its reservation must be released:
// the first identical explicit P0 rings, and only the repeat after that successful P0 cools down.
func TestKeylessNotifyHeldDoesNotSpendCooldown(t *testing.T) {
	h, f := gradingHub(t)
	if err := h.push.setPushGrading(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	attempts := gradingAttempts(h)
	n := keylessNotify("m1", "s1", "Build blocked", "Needs action")
	n.Level = assistantwire.LevelP1
	out, err := h.deliverPushFrom(assistantwire.AssistantID, n)
	if err != nil || heldOf(out) != interceptReasonP1 || out.devices != 0 {
		t.Fatalf("keyless P1 = %+v, err=%v, want grading hold", out, err)
	}
	if *attempts != 0 {
		t.Fatalf("held P1 made %d APNs attempts, want 0", *attempts)
	}

	p0 := keylessNotify("m1", "s1", "Build blocked", "Needs action")
	p0.Level = assistantwire.LevelP0
	out, err = h.deliverPushFrom(assistantwire.AssistantID, p0)
	if err != nil || heldOf(out) != "" || notifyDropOf(out) != "" || out.devices != 1 {
		t.Fatalf("first identical P0 after held P1 = %+v, err=%v, want one device route", out, err)
	}
	if *attempts != 1 {
		t.Fatalf("first P0 made %d total APNs attempts, want 1", *attempts)
	}

	repeat := keylessNotify("m1", "s1", "Build blocked", "Needs action")
	repeat.Level = assistantwire.LevelP0
	out, err = h.deliverPushFrom(assistantwire.AssistantID, repeat)
	if err != nil || heldOf(out) != "" || notifyDropOf(out) != interceptReasonNotifyCooldown || out.devices != 0 {
		t.Fatalf("repeat P0 = %+v, err=%v, want non-held cooldown drop", out, err)
	}
	if answer := notifyAnswer(out); answer.Held || answer.Reason != interceptReasonNotifyCooldown {
		t.Fatalf("cooldown notifyAnswer = %+v, want held=false with cooldown reason", answer)
	}
	if *attempts != 1 {
		t.Fatalf("repeat P0 made %d total APNs attempts, want 1", *attempts)
	}
	f.calls(t, 1)
	if got := len(h.push.heldPushesView("", 0)); got != 1 {
		t.Fatalf("intercepts = %d, want only the grading-held P1", got)
	}
}

// No selected device route and an all-filtered route both release the reservation. Restoring a
// usable device makes the identical first alert deliverable; only its next repeat is suppressed.
func TestKeylessNotifyUndeliveredCanRetry(t *testing.T) {
	for _, tc := range []struct {
		name       string
		prepare    func(*Hub) string
		restore    func(*Hub)
		wantReason string
	}{
		{
			name: "no device",
			prepare: func(h *Hub) string {
				h.push.mu.Lock()
				delete(h.push.devices, "phone")
				h.push.mu.Unlock()
				return "no_device"
			},
			restore: func(h *Hub) {
				if err := h.push.register(Device{DeviceID: "phone", Name: "phone", APNSToken: "tok-phone", Topic: "app.example"}); err != nil {
					t.Errorf("restore device: %v", err)
				}
			},
		},
		{
			name: "all filtered",
			prepare: func(h *Hub) string {
				if err := h.push.setPrefs("phone", NotifyPrefs{Input: true, Done: DoneAlways, MutedManagers: []string{assistantwire.AssistantID}}); err != nil {
					t.Errorf("mute manager: %v", err)
				}
				return "filtered"
			},
			restore: func(h *Hub) {
				if err := h.push.setPrefs("phone", NotifyPrefs{Input: true, Done: DoneAlways}); err != nil {
					t.Errorf("unmute manager: %v", err)
				}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, f := gradingHub(t)
			attempts := gradingAttempts(h)
			wantReason := tc.prepare(h)
			n := keylessNotify("m1", "s1", "Done", "all green")
			n.Level = assistantwire.LevelP0
			out, err := h.deliverPushFrom(assistantwire.AssistantID, n)
			if err != nil || heldOf(out) != "" || notifyDropOf(out) != "" || out.devices != 0 || out.reason() != wantReason {
				t.Fatalf("undelivered first alert = %+v, reason=%q, err=%v, want %q", out, out.reason(), err, wantReason)
			}
			if *attempts != 0 && tc.name == "no device" {
				t.Fatalf("no-device alert made %d APNs attempts, want 0", *attempts)
			}

			tc.restore(h)
			retry := keylessNotify("m1", "s1", "Done", "all green")
			retry.Level = assistantwire.LevelP0
			out, err = h.deliverPushFrom(assistantwire.AssistantID, retry)
			if err != nil || heldOf(out) != "" || notifyDropOf(out) != "" || out.devices == 0 {
				t.Fatalf("retry after restoring delivery = %+v, err=%v, want delivered", out, err)
			}
			repeat := keylessNotify("m1", "s1", "Done", "all green")
			repeat.Level = assistantwire.LevelP0
			out, err = h.deliverPushFrom(assistantwire.AssistantID, repeat)
			if err != nil || notifyDropOf(out) != interceptReasonNotifyCooldown {
				t.Fatalf("repeat after delivered retry = %+v, err=%v, want cooldown", out, err)
			}
			f.calls(t, 1)
		})
	}
}

// Identical delivered keyless wording cools down for ten minutes. Identity and content variations
// remain independent, and the injected clock controls the boundary exactly.
func TestKeylessNotifyCooldownDedup(t *testing.T) {
	h, f := gradingHub(t)
	attempts := gradingAttempts(h)
	first := keylessNotify("m1", "s1", "Done", "all green")
	if out, err := h.deliverPushFrom(assistantwire.AssistantID, first); err != nil || notifyDropOf(out) != "" {
		t.Fatalf("first keyless alert = %+v, err=%v, want delivered", out, err)
	}
	out, err := h.deliverPushFrom(assistantwire.AssistantID, keylessNotify("m1", "s1", "Done", "all green"))
	if err != nil || notifyDropOf(out) != interceptReasonNotifyCooldown || heldOf(out) != "" {
		t.Fatalf("repeat keyless alert = %+v, err=%v, want cooldown drop", out, err)
	}
	for i, n := range []assistantwire.Notification{
		keylessNotify("m1", "s1", "Done", "all red"),
		keylessNotify("m1", "s1", "Heads up", "all green"),
		keylessNotify("m1", "s2", "Done", "all green"),
		keylessNotify("m2", "s1", "Done", "all green"),
	} {
		if out, err := h.deliverPushFrom(assistantwire.AssistantID, n); err != nil || notifyDropOf(out) != "" {
			t.Fatalf("independent alert %d = %+v, err=%v, want delivered", i, out, err)
		}
	}
	if *attempts != 5 {
		t.Fatalf("%d APNs attempts after independent alerts, want 5", *attempts)
	}

	moveGradingClock(h, h.push.now().Add(9*time.Minute))
	if out, err := h.deliverPushFrom(assistantwire.AssistantID, keylessNotify("m1", "s1", "Done", "all green")); err != nil || notifyDropOf(out) != interceptReasonNotifyCooldown {
		t.Fatalf("repeat at nine minutes = %+v, err=%v, want cooldown", out, err)
	}
	moveGradingClock(h, h.push.now().Add(time.Minute))
	if out, err := h.deliverPushFrom(assistantwire.AssistantID, keylessNotify("m1", "s1", "Done", "all green")); err != nil || notifyDropOf(out) != "" {
		t.Fatalf("repeat at ten minutes = %+v, err=%v, want delivered", out, err)
	}
	f.calls(t, 6)
}

// Explicit related keys and non-Asked pushes skip only the new keyless claim. A whitespace-only
// related key is empty after trimming and therefore uses it.
func TestExplicitKeyAndNonAskedBypassKeylessCooldown(t *testing.T) {
	h, f := gradingHub(t)
	if err := h.push.setPushGrading(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	attempts := gradingAttempts(h)
	for range 2 {
		n := keylessNotify("m1", "s1", "Done", "all green")
		n.RelatedKey = "pr-42"
		if out, err := h.deliverPushFrom(assistantwire.AssistantID, n); err != nil || notifyDropOf(out) != "" {
			t.Fatalf("explicit-key alert = %+v, err=%v, want prior behavior", out, err)
		}
	}
	for range 2 {
		n := keylessNotify("m1", "s1", "Done", "all green")
		n.Asked = false
		if out, err := h.deliverPushFrom(assistantwire.AssistantID, n); err != nil || notifyDropOf(out) != "" {
			t.Fatalf("non-Asked alert = %+v, err=%v, want prior behavior", out, err)
		}
	}
	if *attempts != 4 {
		t.Fatalf("%d APNs attempts across bypass cases, want 4", *attempts)
	}

	blank := keylessNotify("m1", "s3", "Done", "all green")
	blank.RelatedKey = "   "
	if out, err := h.deliverPushFrom(assistantwire.AssistantID, blank); err != nil || notifyDropOf(out) != "" {
		t.Fatalf("first whitespace-key alert = %+v, err=%v, want delivered", out, err)
	}
	repeat := blank
	repeat.ID = "ntf_" + randomHex(8)
	if out, err := h.deliverPushFrom(assistantwire.AssistantID, repeat); err != nil || notifyDropOf(out) != interceptReasonNotifyCooldown {
		t.Fatalf("whitespace-key repeat = %+v, err=%v, want cooldown", out, err)
	}
	f.calls(t, 5)
}
