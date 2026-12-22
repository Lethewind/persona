//go:build !hub_shard || hub_push

package hub

import (
	"context"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/hub/pushburst"
	"github.com/nwverse/persona/server/internal/proto"
)

// Urgent pushes always ring and ordinary ones do not flood (P6), with the settings a hub starts with: push grading as
// it is by default and a phone that never changed its notification settings. Every burst goes the way a manager sends
// it, notify.request on the bus (the hand-over record, deliverPushFrom, the default decision gate), and what rings is
// what reached APNs.
//
// Distinct ordinary pushes (P1/P2 alerts, subscribed/decision alerts at P1, level-less subscribed notify_user,
// long finished turns, water reminders) are bounded per subject and per manager in a sliding window, and repeated
// pushes for the same pending card are bounded per card; urgent P0, reply, decision, and distinct pending card pushes
// are never counted against the ordinary cap (#22315).

const burstSize = 20

// burstSample is one notification of each kind deliverPushFrom accepts, by the name of its kind's constant: the
// deliverable sample a burst repeats. urgent says it must ring every time (P0).
type burstSample struct {
	urgent bool
	make   func(h *Hub, i int) assistantwire.Notification
}

var burstSamples = map[string]burstSample{
	"NotifyPush": {make: func(_ *Hub, i int) assistantwire.Notification {
		return assistantwire.Notification{ID: fmt.Sprintf("ntf_push_%d", i), Kind: assistantwire.NotifyPush, Subtitle: "Persona",
			Title: "Report ready", Body: "The weekly report is ready.", RelatedKey: "report-1"}
	}},
	"NotifyDone": {make: func(_ *Hub, i int) assistantwire.Notification {
		return assistantwire.Notification{ID: fmt.Sprintf("ntf_done_%d", i), Kind: assistantwire.NotifyDone, DeviceID: "m1",
			SessionID: "s1", Title: "Refactor", Body: "Finished.", TookMS: 120_000, LongMS: 60_000}
	}},
	"NotifyReply": {urgent: true, make: func(_ *Hub, i int) assistantwire.Notification {
		return assistantwire.Notification{ID: fmt.Sprintf("ntf_reply_%d", i), Kind: assistantwire.NotifyReply, DeviceID: "m1",
			SessionID: "s1", Title: "Refactor", Body: fmt.Sprintf("Which branch, %d?", i)}
	}},
	"NotifyDecide": {urgent: true, make: func(_ *Hub, i int) assistantwire.Notification {
		return todoDecision(fmt.Sprintf("todo_%d", i), time.Date(2026, 11, 14, 9, 0, 0, 0, time.UTC), assistantwire.TodoPushDecide)
	}},
	"NotifyInput": {urgent: true, make: func(h *Hub, i int) assistantwire.Notification {
		ix := burstPendingCard(h, fmt.Sprintf("ix_%d", i))
		return assistantwire.Notification{ID: fmt.Sprintf("ntf_input_%d", i), Kind: assistantwire.NotifyInput, Interaction: &ix}
	}},
	"NotifyHealthWater": {make: func(_ *Hub, i int) assistantwire.Notification {
		return assistantwire.Notification{ID: fmt.Sprintf("ntf_water_%d", i), Kind: assistantwire.NotifyHealthWater,
			Level: assistantwire.LevelP1, Title: "Water", Body: "Time for a glass.", Health: &assistantwire.NotifyHealth{Reminder: fmt.Sprintf("r%d", i)}}
	}},
}

// burstPendingCard reports a pending card of the assistant's, as its snapshot does before the card's push.
func burstPendingCard(h *Hub, id string) proto.Interaction {
	ix := proto.Interaction{ID: id, MachineID: "m1", SessionID: "s1", Kind: proto.IxPermission, Summary: "git push",
		Manager: assistantwire.AssistantID}
	h.reported.mu.Lock()
	if h.reported.interactions == nil {
		h.reported.interactions = map[string]proto.Interaction{}
	}
	h.reported.interactions[id] = ix
	h.reported.mu.Unlock()
	return ix
}

// defaultBurstHub is a hub with grading as it starts and one phone with the preferences a device has before it
// changes any.
func defaultBurstHub(t *testing.T) (*Hub, *fakeAPNs) {
	t.Helper()
	h, f := gradingHub(t)
	if err := h.push.setPrefs("phone", devicePrefs(nil)); err != nil {
		t.Fatal(err)
	}
	return h, f
}

// notifyOverBus sends n as a manager does.
func notifyOverBus(t *testing.T, h *Hub, n assistantwire.Notification) {
	t.Helper()
	raw, err := json.Marshal(assistantwire.NotifyRequest{Notification: n})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := busMethods[assistantwire.MethodNotify](h, context.Background(), nil, raw); err != nil {
		t.Fatalf("notify.request %s %s: %v", n.Kind, n.ID, err)
	}
}

// rang is how many alerts reached APNs, once every send on its way has finished.
func rang(h *Hub, f *fakeAPNs) int {
	h.push.sends.Wait()
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.got)
}

// pushKinds are the names of the assistantwire.Notify* constants deliverPushFrom has a case for: the kinds of push a
// manager can ask the hub for.
func pushKinds(t *testing.T) []string {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), "fleet_link.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var kinds []string
	for _, d := range file.Decls {
		fn, ok := d.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "deliverPushFrom" {
			continue
		}
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			c, ok := n.(*ast.CaseClause)
			if !ok {
				return true
			}
			for _, e := range c.List {
				if sel, ok := e.(*ast.SelectorExpr); ok && strings.HasPrefix(sel.Sel.Name, "Notify") && !slices.Contains(kinds, sel.Sel.Name) {
					kinds = append(kinds, sel.Sel.Name)
				}
			}
			return true
		})
	}
	if len(kinds) < 4 {
		t.Fatalf("found only %v in deliverPushFrom (fleet_link.go): the walk lost it", kinds)
	}
	return kinds
}

// The same notification sent again, as a manager retries it or replays its outbox, rings once whatever its kind.
func TestDefaultBurstOfOneNotificationRingsOnce(t *testing.T) {
	for _, kind := range pushKinds(t) {
		sample, ok := burstSamples[kind]
		if !ok {
			t.Errorf("deliverPushFrom accepts assistantwire.%s: give it a sample in burstSamples (push_default_burst_test.go) "+
				"so its bursts are held to the rules", kind)
			continue
		}
		t.Run(kind, func(t *testing.T) {
			h, f := defaultBurstHub(t)
			n := sample.make(h, 0)
			for range burstSize {
				notifyOverBus(t, h, n)
			}
			got := rang(h, f)
			if got > 1 || sample.urgent && got != 1 {
				t.Fatalf("one %s notification sent %d times rang %d times, want once", kind, burstSize, got)
			}
		})
	}
}

// A burst of urgent notifications rings every one: distinct cards, reply reminders, decisions on distinct to-dos, P0
// notices whether the assistant or the model (notify_user) raised them.
func TestDefaultBurstOfUrgentNotificationsAllRing(t *testing.T) {
	bursts := map[string]func(h *Hub, i int) assistantwire.Notification{
		"P0 notices": func(_ *Hub, i int) assistantwire.Notification {
			n := gradingNotification(assistantwire.LevelP0, "incident-1", "Hub disk almost full")
			n.ID = fmt.Sprintf("ntf_p0_%d", i)
			return n
		},
		"P0 notices from notify_user": func(_ *Hub, i int) assistantwire.Notification {
			n := gradingNotification(assistantwire.LevelP0, "incident-1", "Deploy failed")
			n.ID, n.Asked = fmt.Sprintf("ntf_asked_p0_%d", i), true
			return n
		},
	}
	for kind, sample := range burstSamples {
		if sample.urgent {
			bursts[kind] = sample.make
		}
	}
	for name, next := range bursts {
		t.Run(name, func(t *testing.T) {
			h, f := defaultBurstHub(t)
			for i := range burstSize {
				notifyOverBus(t, h, next(h, i))
			}
			if got := rang(h, f); got != burstSize {
				t.Fatalf("%d urgent notifications rang %d times, want every one", burstSize, got)
			}
		})
	}
}

// An urgent notification in the middle of an ordinary burst about the same subject still rings.
func TestDefaultUrgentRingsInsideAnOrdinaryBurst(t *testing.T) {
	h, f := defaultBurstHub(t)
	const key = "https://example.test/pulls/12"
	for i := range burstSize {
		n := gradingNotification("", key, "Background about the PR")
		n.ID, n.Asked = fmt.Sprintf("ntf_quiet_%d", i), true // the model's own notice: held by default
		notifyOverBus(t, h, n)
	}
	urgent := gradingNotification(assistantwire.LevelP0, key, "The PR needs your decision")
	urgent.ID = "ntf_urgent"
	notifyOverBus(t, h, urgent)
	if got := rang(h, f); got != 1 {
		t.Fatalf("after %d ordinary notices, the urgent one about the same PR: %d rang, want exactly it", burstSize, got)
	}
}

// The ordinary bursts the hub keeps off the phone by default ring at most once: the model's own notices without P0
// (the default decision gate), notices the manager classed silent and turns shorter than a long one ring never, and one
// to-do's push about one reason, asked again and again, rings the first time only.
func TestDefaultOrdinaryBurstsAreBounded(t *testing.T) {
	asked := time.Date(2026, 11, 14, 9, 0, 0, 0, time.UTC)
	bursts := []struct {
		name string
		want int
		next func(i int) assistantwire.Notification
	}{
		{"notify_user notices without P0", 0, func(i int) assistantwire.Notification {
			n := gradingNotification("", "inbox:42", "Progress update")
			n.ID, n.Asked = fmt.Sprintf("ntf_%d", i), true
			return n
		}},
		{"notices classed silent", 0, func(i int) assistantwire.Notification {
			n := gradingNotification(assistantwire.LevelP1, "inbox:42", "Progress update")
			n.ID, n.GateClass = fmt.Sprintf("ntf_%d", i), assistantwire.PushGateSilent
			return n
		}},
		{"one to-do's needs-you push again", 1, func(i int) assistantwire.Notification {
			return todoNeedsUser("todo_1")
		}},
		{"one to-do's decision asked again", 1, func(i int) assistantwire.Notification {
			return todoDecision("todo_1", asked.Add(time.Duration(i)*15*time.Minute), assistantwire.TodoPushDecide)
		}},
		{"short turns finished", 0, func(i int) assistantwire.Notification {
			return assistantwire.Notification{ID: fmt.Sprintf("ntf_%d", i), Kind: assistantwire.NotifyDone, DeviceID: "m1",
				SessionID: "s1", Title: "Refactor", Body: "Finished.", TookMS: 5_000, LongMS: 60_000}
		}},
	}
	for _, b := range bursts {
		t.Run(b.name, func(t *testing.T) {
			h, f := defaultBurstHub(t)
			for i := range burstSize {
				notifyOverBus(t, h, b.next(i))
			}
			if got := rang(h, f); got != b.want {
				t.Fatalf("a burst of %d rang %d times, want %d", burstSize, got, b.want)
			}
		})
	}
}

// Distinct ordinary pushes and repeated pushes for the same pending card stay bounded under both default push grading
// and grading-off settings; urgent pushes still ring inside and after an ordinary burst (#22315).
func TestDefaultDistinctOrdinaryBurstsAreCapped(t *testing.T) {
	cases := []struct {
		name       string
		gradingOff bool
		want       int
		next       func(h *Hub, i int) assistantwire.Notification
	}{
		{"default subscribed notify_user same subject", false, pushburst.DefaultPerSubject, func(_ *Hub, i int) assistantwire.Notification {
			n := gradingNotification("", "watch:build", fmt.Sprintf("Check %d", i))
			n.ID, n.Asked, n.GateClass = fmt.Sprintf("ntf_sub_%d", i), true, assistantwire.PushGateSubscribed
			return n
		}},
		{"default subscribed notify_user distinct subjects", false, pushburst.DefaultPerManager, func(_ *Hub, i int) assistantwire.Notification {
			n := gradingNotification("", fmt.Sprintf("watch:%d", i), fmt.Sprintf("Check %d", i))
			n.ID, n.Asked, n.GateClass = fmt.Sprintf("ntf_subd_%d", i), true, assistantwire.PushGateSubscribed
			return n
		}},
		{"default same pending card repeated", false, pushburst.DefaultPerCard, func(h *Hub, i int) assistantwire.Notification {
			ix := burstPendingCard(h, "ix_same")
			return assistantwire.Notification{ID: fmt.Sprintf("ntf_card_%d", i), Kind: assistantwire.NotifyInput, Interaction: &ix}
		}},
		{"grading-off P1 alerts one subject", true, pushburst.DefaultPerSubject, func(_ *Hub, i int) assistantwire.Notification {
			n := gradingNotification(assistantwire.LevelP1, "pr-1", fmt.Sprintf("Update %d", i))
			n.ID = fmt.Sprintf("ntf_p1_%d", i)
			return n
		}},
		{"grading-off P2 alerts one subject", true, pushburst.DefaultPerSubject, func(_ *Hub, i int) assistantwire.Notification {
			n := gradingNotification(assistantwire.LevelP2, "pr-1", fmt.Sprintf("Note %d", i))
			n.ID = fmt.Sprintf("ntf_p2_%d", i)
			return n
		}},
		{"grading-off P1 alerts distinct subjects", true, pushburst.DefaultPerManager, func(_ *Hub, i int) assistantwire.Notification {
			n := gradingNotification(assistantwire.LevelP1, fmt.Sprintf("pr-%d", i), fmt.Sprintf("Update %d", i))
			n.ID = fmt.Sprintf("ntf_p1d_%d", i)
			return n
		}},
		{"grading-off subscribed P1 alerts", true, pushburst.DefaultPerSubject, func(_ *Hub, i int) assistantwire.Notification {
			n := gradingNotification(assistantwire.LevelP1, "sub-1", fmt.Sprintf("Sub %d", i))
			n.ID, n.GateClass = fmt.Sprintf("ntf_gp1_%d", i), assistantwire.PushGateSubscribed
			return n
		}},
		{"grading-off decision P1 alerts", true, pushburst.DefaultPerSubject, func(_ *Hub, i int) assistantwire.Notification {
			n := gradingNotification(assistantwire.LevelP1, "dec-1", fmt.Sprintf("Dec %d", i))
			n.ID, n.GateClass = fmt.Sprintf("ntf_dp1_%d", i), assistantwire.PushGateDecision
			return n
		}},
		{"grading-off long turns in one session", true, pushburst.DefaultPerSubject, func(_ *Hub, i int) assistantwire.Notification {
			return assistantwire.Notification{ID: fmt.Sprintf("ntf_long_%d", i), Kind: assistantwire.NotifyDone, DeviceID: "m1",
				SessionID: "s1", Title: "Refactor", Body: fmt.Sprintf("Done %d", i), TookMS: 120_000, LongMS: 60_000}
		}},
		{"grading-off water reminders", true, pushburst.DefaultPerSubject, func(_ *Hub, i int) assistantwire.Notification {
			return assistantwire.Notification{ID: fmt.Sprintf("ntf_water_%d", i), Kind: assistantwire.NotifyHealthWater,
				Level: assistantwire.LevelP1, Title: "Water", Body: "Drink water.", Health: &assistantwire.NotifyHealth{Reminder: fmt.Sprintf("r%d", i)}}
		}},
		{"grading-off same pending card repeated", true, pushburst.DefaultPerCard, func(h *Hub, i int) assistantwire.Notification {
			ix := burstPendingCard(h, "ix_same_off")
			return assistantwire.Notification{ID: fmt.Sprintf("ntf_cardoff_%d", i), Kind: assistantwire.NotifyInput, Interaction: &ix}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, f := defaultBurstHub(t)
			if tc.gradingOff {
				if err := h.push.setPushGrading(context.Background(), false); err != nil {
					t.Fatal(err)
				}
			}
			for i := range burstSize {
				notifyOverBus(t, h, tc.next(h, i))
			}
			if got := rang(h, f); got != tc.want {
				t.Fatalf("burst of %d rang %d times, want %d", burstSize, got, tc.want)
			}
			if !tc.gradingOff {
				// Excess pushes under grading on fold into Held pushes as burst_cap.
				view := h.push.heldPushesView("", 0)
				if len(view) != 1 || view[0].Reason != interceptReasonBurstCap {
					t.Fatalf("held intercepts = %+v, want 1 folded %q entry", view, interceptReasonBurstCap)
				}
			}
		})
	}
}

// Urgent P0 alerts, reply reminders, decisions, and new pending cards still ring after an ordinary burst hits its cap,
// and short turns that no device wants never spend the ordinary burst budget.
func TestDefaultUrgentRingsAfterOrdinaryBurstCap(t *testing.T) {
	for _, gradingOff := range []bool{false, true} {
		name := "grading-on"
		if gradingOff {
			name = "grading-off"
		}
		t.Run(name, func(t *testing.T) {
			h, f := defaultBurstHub(t)
			if gradingOff {
				if err := h.push.setPushGrading(context.Background(), false); err != nil {
					t.Fatal(err)
				}
				// Short turns filtered out by default prefs must not spend burst budget.
				for i := range burstSize {
					notifyOverBus(t, h, assistantwire.Notification{ID: fmt.Sprintf("ntf_short_%d", i), Kind: assistantwire.NotifyDone,
						DeviceID: "m1", SessionID: "s1", Title: "Quick", Body: "Done.", TookMS: 5_000, LongMS: 60_000})
				}
			}
			const key = "https://example.test/pulls/99"
			for i := range burstSize {
				n := gradingNotification(assistantwire.LevelP1, key, fmt.Sprintf("Ordinary %d", i))
				n.ID = fmt.Sprintf("ntf_ord_%d", i)
				if !gradingOff {
					n.Level, n.Asked, n.GateClass = "", true, assistantwire.PushGateSubscribed
				}
				notifyOverBus(t, h, n)
			}
			base := rang(h, f)
			if base != pushburst.DefaultPerSubject {
				t.Fatalf("ordinary burst rang %d times, want %d", base, pushburst.DefaultPerSubject)
			}
			p0 := gradingNotification(assistantwire.LevelP0, key, "Urgent on same subject")
			p0.ID, p0.Asked = "ntf_p0_after", true
			notifyOverBus(t, h, p0)
			notifyOverBus(t, h, burstSamples["NotifyReply"].make(h, 0))
			notifyOverBus(t, h, burstSamples["NotifyDecide"].make(h, 0))
			notifyOverBus(t, h, burstSamples["NotifyInput"].make(h, 0))
			if got := rang(h, f); got != base+4 {
				t.Fatalf("after capped ordinary burst, urgent pushes rang %d total, want %d", got, base+4)
			}
			// Advancing past the window restores the ordinary budget.
			moveGradingClock(h, h.push.now().Add(pushburst.DefaultWindow))
			after := gradingNotification(assistantwire.LevelP1, key, "Fresh after window")
			after.ID = "ntf_after_window"
			if !gradingOff {
				after.Level, after.Asked, after.GateClass = "", true, assistantwire.PushGateSubscribed
			}
			notifyOverBus(t, h, after)
			if got := rang(h, f); got != base+5 {
				t.Fatalf("ordinary push after window expiry rang %d total, want %d", got, base+5)
			}
		})
	}
}

func TestDefaultOrdinaryBurstConcurrentRace(t *testing.T) {
	h, f := defaultBurstHub(t)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := range 24 {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			n := gradingNotification("", "watch:race", fmt.Sprintf("Check %d", i))
			n.ID, n.Asked, n.GateClass = fmt.Sprintf("ntf_race_%d", i), true, assistantwire.PushGateSubscribed
			notifyOverBus(t, h, n)
		}(i)
	}
	close(start)
	wg.Wait()
	if got := rang(h, f); got != pushburst.DefaultPerSubject {
		t.Fatalf("concurrent ordinary burst rang %d times, want %d", got, pushburst.DefaultPerSubject)
	}
}
