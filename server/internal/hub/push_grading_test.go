//go:build !hub_shard || hub_push

package hub

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// The device-focused test stores embed the Store interface without implementing its settings methods; newPusher now
// reads the ln-mode state at startup, so give them no-op settings rows (they never test settings).
func (s *forgetStore) Setting(context.Context, string, any) (bool, error) { return false, nil }
func (s *forgetStore) PutSetting(context.Context, string, any) error      { return nil }

func (s *stuckPrefsStore) Setting(context.Context, string, any) (bool, error) {
	return false, nil
}
func (s *stuckPrefsStore) PutSetting(context.Context, string, any) error { return nil }

// *Pusher → *atomic.Int64

// restartPusher is h's hub started again on store at h's moment: a new Pusher that reads h's clock and gets the store
// only then, so its startup load (the grading switch, the held pushes, the delivered pushes) runs on the fixture's
// clock, as gradingHub builds its own. newPusher(dir, store, …) loads on the wall clock, and held and delivered rows
// expire after heldPushMaxAge: rows stamped by gradingHub's fixed clock would all count as expired once the real
// date passes it by that much.
func restartPusher(t *testing.T, h *Hub, store Store) *Pusher {
	t.Helper()
	p := newPusher(t.TempDir(), nil, t.Logf)
	p.now = h.push.now
	p.store = store
	p.loadPushGradingState()
	return p
}

// The briefing's notify_user and its finished push (NotifyDone, no level) pass grading; other pushes are held as before.
func TestPushGradingScheduledBriefingDelivery(t *testing.T) {
	for _, tc := range []struct {
		name, from, kind, level, basis, held string
		asked, briefing, gradingOff          bool
	}{
		{name: "ordinary P1", from: assistantwire.AssistantID, kind: assistantwire.NotifyPush, level: assistantwire.LevelP1, held: interceptReasonP1, asked: true},
		{name: "scheduled briefing", from: assistantwire.AssistantID, kind: assistantwire.NotifyPush, level: assistantwire.LevelP1, basis: assistantwire.GradingBasisScheduledBriefing, asked: true, briefing: true},
		{name: "implicit push with briefing marker", from: assistantwire.AssistantID, kind: assistantwire.NotifyPush, level: assistantwire.LevelP1, held: interceptReasonP1, briefing: true},
		{name: "grading disabled", from: assistantwire.AssistantID, kind: assistantwire.NotifyPush, level: assistantwire.LevelP1, asked: true, briefing: true, gradingOff: true},
		{name: "briefing finished push", from: assistantwire.AssistantID, kind: assistantwire.NotifyDone, basis: assistantwire.GradingBasisScheduledBriefing, briefing: true},
		{name: "ordinary finished turn", from: assistantwire.AssistantID, kind: assistantwire.NotifyDone, held: interceptReasonP2},
		{name: "finished push marker from another manager", from: "devices", kind: assistantwire.NotifyDone, held: interceptReasonP2, briefing: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hub, apns := gradingHub(t)
			if err := hub.push.setPushGrading(t.Context(), !tc.gradingOff); err != nil {
				t.Fatal(err)
			}
			notification := gradingNotification(tc.level, "report", "Report")
			notification.GateClass = assistantwire.PushGateSubscribed
			notification.Kind, notification.Asked, notification.ScheduledBriefing = tc.kind, tc.asked, tc.briefing
			out, err := hub.deliverPushFrom(tc.from, notification)
			if err != nil {
				t.Fatal(err)
			}
			result := notifyAnswer(out)
			delivered := tc.held == ""
			if result.Held == delivered || result.Devices == nil || (*result.Devices > 0) != delivered {
				t.Fatalf("unexpected routing result: %+v", result)
			}
			if delivered {
				if result.GradingBasis != tc.basis || len(apns.calls(t, 1)) != 1 {
					t.Fatalf("missing briefing routing evidence: %+v", result)
				}
			} else if result.Reason != tc.held || result.GradingBasis != "" {
				t.Fatalf("unexpected hold: %+v", result)
			}
		})
	}
}

// With the switch off every push goes out, whatever level it carries: existing behavior is unchanged.
func TestPushGradingOffPushesEverything(t *testing.T) {
	h, f := gradingHub(t)
	if err := h.push.setPushGrading(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	attempts := gradingAttempts(h)
	for _, level := range []string{assistantwire.LevelP0, assistantwire.LevelP1, assistantwire.LevelP2} {
		if err := h.deliverPush(gradingNotification(level, "key-"+level, "card "+level)); err != nil {
			t.Fatal(err)
		}
	}
	if *attempts != 3 {
		t.Fatalf("got %d pushes with ln mode off, want 3", *attempts)
	}
	if calls := len(f.calls(t, 3)); calls != 3 {
		t.Fatalf("APNs got %d calls, want 3", calls)
	}
	if got := h.push.heldPushesView("", 0); len(got) != 0 {
		t.Fatalf("nothing may be intercepted with the switch off, got %d", len(got))
	}
}

// P0 always interrupts: the 12-hour check runs after the level, so no earlier push with the same key swallows what the
// owner must do or decide themself. Its key then keeps a lower-level push about the same thing quiet.
func TestQuietP0IsNeverSwallowedByTheSameKey(t *testing.T) {
	h, f := gradingHub(t)
	if err := h.push.setPushGrading(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	attempts := gradingAttempts(h)
	const pr = "https://example.test/pulls/12"
	for i := range 3 {
		if err := h.deliverPush(gradingNotification(assistantwire.LevelP0, pr, "decision "+string(rune('1'+i)))); err != nil {
			t.Fatal(err)
		}
	}
	if *attempts != 3 {
		t.Fatalf("got %d pushes for three P0 pushes with one key, want 3", *attempts)
	}
	if calls := len(f.calls(t, 3)); calls != 3 {
		t.Fatalf("APNs got %d calls, want 3", calls)
	}
	if view := h.push.heldPushesView("", 0); len(view) != 0 {
		t.Fatalf("P0 pushes were held: %+v", view)
	}
	if err := h.deliverPush(gradingNotification(assistantwire.LevelP2, pr, "background about the PR")); err != nil {
		t.Fatal(err)
	}
	view := h.push.heldPushesView("", 0)
	if *attempts != 3 || len(view) != 1 || view[0].Reason != interceptReasonDedup || view[0].RelatedKey != pr {
		t.Fatalf("after the P0: %d pushes, intercepts %+v; want the P2 held as a repeat", *attempts, view)
	}
}

// After the 12-hour window the same key may push again.
func TestPushGradingDedupWindowExpires(t *testing.T) {
	h, f := gradingHub(t)
	if err := h.push.setPushGrading(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	attempts := gradingAttempts(h)
	key := "todo:42"
	if err := h.deliverPush(gradingNotification(assistantwire.LevelP0, key, "first")); err != nil {
		t.Fatal(err)
	}
	base := h.push.now()
	moveGradingClock(h, base.Add(12*time.Hour+time.Minute))
	if err := h.deliverPush(gradingNotification(assistantwire.LevelP0, key, "second")); err != nil {
		t.Fatal(err)
	}
	if *attempts != 2 {
		t.Fatalf("got %d pushes across the 12-hour window, want 2", *attempts)
	}
	f.calls(t, 2) // let both APNs goroutines finish before the fake server closes
}

// P2 never alerts in ln mode; it is recorded as a silent intercept instead.
func TestPushGradingP2IsSilentAndRecorded(t *testing.T) {
	h, f := gradingHub(t)
	if err := h.push.setPushGrading(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	attempts := gradingAttempts(h)
	if err := h.deliverPush(gradingNotification(assistantwire.LevelP2, "subject-1", "background news")); err != nil {
		t.Fatal(err)
	}
	if *attempts != 0 {
		t.Fatalf("a P2 push alerted %d times in ln mode, want 0", *attempts)
	}
	if calls := len(f.calls(t, 0)); calls != 0 {
		t.Fatalf("APNs got %d calls for a P2 push, want 0", calls)
	}
	view := h.push.heldPushesView("", 0)
	if len(view) != 1 || view[0].Reason != interceptReasonP2 || view[0].Level != assistantwire.LevelP2 {
		t.Fatalf("intercepts = %+v, want one P2 silent entry", view)
	}
}

// P1 is held for the briefing, and several P1 conclusion pushes arriving in the same minute merge into one entry.
func TestPushGradingP1HeldAndMergedWithinMinute(t *testing.T) {
	h, _ := gradingHub(t)
	if err := h.push.setPushGrading(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	attempts := gradingAttempts(h)
	for _, title := range []string{"card one", "card two", "card three"} {
		if err := h.deliverPush(gradingNotification(assistantwire.LevelP1, "p1-"+title, title)); err != nil {
			t.Fatal(err)
		}
	}
	if *attempts != 0 {
		t.Fatalf("P1 alerted %d times in ln mode, want 0", *attempts)
	}
	view := h.push.heldPushesView("", 0)
	if len(view) != 1 {
		t.Fatalf("same-minute P1 cards made %d entries, want 1 merged", len(view))
	}
	if len(view[0].Also) != 2 || view[0].Reason != interceptReasonP1 {
		t.Fatalf("merged entry = %+v, want the first card plus two also titles", view[0])
	}
}

// A push without an explicit level is derived from its kind: cards and decisions P0, finished turns P2, other
// assistant alerts P1.
func TestPushGradingLevelDerivedFromKind(t *testing.T) {
	cases := map[string]string{
		assistantwire.NotifyInput:  assistantwire.LevelP0,
		assistantwire.NotifyDecide: assistantwire.LevelP0,
		assistantwire.NotifyReply:  assistantwire.LevelP0,
		assistantwire.NotifyDone:   assistantwire.LevelP2,
		assistantwire.NotifyPush:   assistantwire.LevelP1,
	}
	for kind, want := range cases {
		if got := levelFor(kind, ""); got != want {
			t.Errorf("levelFor(%q) = %q, want %q", kind, got, want)
		}
		if got := levelFor(kind, assistantwire.LevelP0); got != assistantwire.LevelP0 {
			t.Errorf("an explicit level was overridden for kind %q: %q", kind, got)
		}
	}
}

// The switch and the held-push list live in the settings store, so a restart keeps both.
func TestPushGradingSwitchAndInterceptsPersist(t *testing.T) {
	h, _ := gradingHub(t)
	store := h.push.store
	if err := h.push.setPushGrading(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	if err := h.deliverPush(gradingNotification(assistantwire.LevelP2, "persisted", "held")); err != nil {
		t.Fatal(err)
	}
	if !h.push.waitInterceptsSaved(2 * time.Second) {
		t.Fatal("the held pushes were not saved")
	}
	restarted := restartPusher(t, h, store)
	if !restarted.pushGradingOn() {
		t.Fatal("the ln mode switch did not survive a restart")
	}
	view := restarted.heldPushesView("", 0)
	if len(view) != 1 || view[0].RelatedKey != "persisted" {
		t.Fatalf("restored intercepts = %+v, want the held P2 entry", view)
	}
	// The held row lives heldPushMaxAge: a restart a second short of that still has it, one at the limit drops it.
	held := view[0].At
	moveGradingClock(h, held.Add(heldPushMaxAge-time.Second))
	if view := restartPusher(t, h, store).heldPushesView("", 0); len(view) != 1 {
		t.Fatalf("a restart inside heldPushMaxAge restored %+v, want the held P2 entry", view)
	}
	moveGradingClock(h, held.Add(heldPushMaxAge))
	if view := restartPusher(t, h, store).heldPushesView("", 0); len(view) != 0 {
		t.Fatalf("a restart heldPushMaxAge later restored %+v, want the expired row dropped", view)
	}
}

// The read-only intercepts view is newest first and its JSON shape is what extensions and the nightly review read.
func TestPushGradingInterceptsViewShape(t *testing.T) {
	h, _ := gradingHub(t)
	if err := h.push.setPushGrading(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	if err := h.deliverPush(gradingNotification(assistantwire.LevelP2, "k1", "first")); err != nil {
		t.Fatal(err)
	}
	if err := h.deliverPush(gradingNotification(assistantwire.LevelP1, "k2", "second")); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(map[string]any{"intercepts": h.push.heldPushesView("", 0)})
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Intercepts []heldPushRecord `json:"intercepts"`
	}
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Intercepts) != 2 || got.Intercepts[0].RelatedKey != "k2" {
		t.Fatalf("view = %s, want newest first with two entries", raw)
	}
}

// GET /api/v1/push/intercepts: a full credential reads every manager's held pushes, an extension token only its own
// manager's; PUT /api/v1/push/ln-mode is refused to an extension token.
func TestPushGradingInterceptsHeldToManager(t *testing.T) {
	h, _ := gradingHub(t)
	h.cfg = &Config{InterceptReaders: []string{"ext-held-reads"}}
	if err := h.push.setPushGrading(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	if _, err := h.deliverPushFrom("manager-a", gradingNotification(assistantwire.LevelP2, "a", "from a")); err != nil {
		t.Fatal(err)
	}
	h.push.recordIntercept(heldPushRecord{At: h.push.now().UTC(), Level: assistantwire.LevelP2, Reason: interceptReasonP2,
		Title: "from b", Manager: "manager-b"})
	mux := http.NewServeMux()
	h.pushGradingRoutes(mux)
	read := func(p *principal) []heldPushRecord {
		r := httptest.NewRequest("GET", "/api/v1/push/intercepts", nil)
		if p != nil {
			r = r.WithContext(context.WithValue(r.Context(), principalKey{}, *p))
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		var out struct {
			Intercepts []heldPushRecord `json:"intercepts"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatalf("%s: %v", w.Body.String(), err)
		}
		return out.Intercepts
	}
	if all := read(nil); len(all) != 2 {
		t.Fatalf("a full credential read %d entries, want 2", len(all))
	}
	ext := read(&principal{Role: roleExtension, Manager: "manager-b", Extension: "ext-held-reads"})
	if len(ext) != 1 || ext[0].Manager != "manager-b" {
		t.Fatalf("manager-b's extension read %+v, want only its own entry", ext)
	}
	r := httptest.NewRequest("PUT", "/api/v1/push/ln-mode", strings.NewReader(`{"enabled":false}`))
	r = r.WithContext(context.WithValue(r.Context(), principalKey{}, principal{Role: roleExtension, Manager: "manager-b"}))
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r)
	if w.Code != http.StatusForbidden || !h.push.pushGradingOn() {
		t.Fatalf("an extension token changed the switch: %d %s", w.Code, w.Body.String())
	}
}

// Review fix: with the switch off a payload without aps (an extension's push_localized may send one) goes out as
// before instead of panicking while the held-push text is read.
func TestPushGradingOffPayloadWithoutAPS(t *testing.T) {
	h, f := gradingHub(t)
	if err := h.push.setPushGrading(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	attempts := gradingAttempts(h)
	build := func(i18n.Lang) map[string]any { return map[string]any{"custom": "x"} }
	h.push.sendFrom("manager-a", build, "", nil, quietNone, nil)
	if *attempts != 1 {
		t.Fatalf("got %d pushes, want 1", *attempts)
	}
	if err := h.push.setPushGrading(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	h.push.sendFrom("manager-a", build, "", nil, quietNone, nil) // P1: held, no panic
	if *attempts != 1 || len(h.push.heldPushesView("", 0)) != 1 {
		t.Fatalf("pushes %d, intercepts %d; want 1 and 1", *attempts, len(h.push.heldPushesView("", 0)))
	}
	f.calls(t, 1) // the off-mode push's APNs goroutine must finish before the fake server closes
}

// Review fix: same-minute P1 entries merge only within one manager, so one extension never reads another's titles.
func TestPushGradingMergeStaysWithinManager(t *testing.T) {
	h, _ := gradingHub(t)
	if err := h.push.setPushGrading(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	for _, from := range []string{"manager-a", "manager-b"} {
		if _, err := h.deliverPushFrom(from, gradingNotification(assistantwire.LevelP1, "", "from "+from)); err != nil {
			t.Fatal(err)
		}
	}
	view := h.push.heldPushesView("", 0)
	if len(view) != 2 || len(view[0].Also) != 0 || len(view[1].Also) != 0 {
		t.Fatalf("view = %+v, want two separate entries", view)
	}
}

// Three P1 conclusion notices about one PR at different times are one held entry, not three.
func TestPushGradingSamePRP1IsOneEntry(t *testing.T) {
	h, _ := gradingHub(t)
	if err := h.push.setPushGrading(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	const pr = "https://example.test/pulls/12"
	base := h.push.now()
	for i := range 3 {
		moveGradingClock(h, base.Add(time.Duration(i)*10*time.Minute))
		if err := h.deliverPush(gradingNotification(assistantwire.LevelP1, pr, "accepted "+string(rune('1'+i)))); err != nil {
			t.Fatal(err)
		}
	}
	view := h.push.heldPushesView("", 0)
	if len(view) != 1 || len(view[0].Also) != 2 || view[0].RelatedKey != pr {
		t.Fatalf("view = %+v, want one entry for the PR with two merged titles", view)
	}
}

// A decision is P0: it rings every time it is pushed, the same round's reminder too, and a new round (asked again).
func TestPushGradingDecisionRoundsRingAgain(t *testing.T) {
	h, f := gradingHub(t)
	if err := h.push.setPushGrading(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	attempts := gradingAttempts(h)
	todo := assistantwire.NotifyTodo{ID: "todo_1", AskedAt: time.Date(2026, 11, 14, 9, 0, 0, 0, time.UTC), Recommend: "ok"}
	h.notifyDecide("", "", "", "", "decide", "body", todo)
	h.notifyDecide("", "", "", "", "decide", "body", todo)
	todo.AskedAt = todo.AskedAt.Add(time.Hour)
	h.notifyDecide("", "", "", "", "decide again", "body", todo)
	if *attempts != 3 {
		t.Fatalf("got %d decision pushes, want 3 (P0 is never held as a repeat)", *attempts)
	}
	f.calls(t, 2) // both decisions' APNs goroutines must finish before the fake server closes
}

// Concurrent pushes with one key: every P0 passes, and every lower-level one racing them is held, never alerted.
func TestPushGradingDedupIsAtomic(t *testing.T) {
	h, _ := gradingHub(t)
	if err := h.push.setPushGrading(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	var p0, low atomic.Int32
	for i := range 32 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			level := assistantwire.LevelP0
			if i%2 == 1 {
				level = assistantwire.LevelP2
			}
			if ok, _ := h.push.applyPushGrading(pushPolicy{level: level, relatedKey: "same"}); ok && level == assistantwire.LevelP0 {
				p0.Add(1)
			} else if ok {
				low.Add(1)
			}
		}()
	}
	wg.Wait()
	if p0.Load() != 16 || low.Load() != 0 {
		t.Fatalf("%d P0 and %d P2 passed, want 16 and 0", p0.Load(), low.Load())
	}
}

func TestSourceSyncP1HeldAndCriticalP0PassesNotifyRequest(t *testing.T) {
	h, apns := gradingHub(t)
	if err := h.push.setPushGrading(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
	health := connectorwire.SyncHealth{Subject: "account", State: connectorwire.SyncReconnect, FailureSince: at, Sustained: true}
	source := connectorwire.SyncIncident{Source: "mail", Category: connectorwire.SyncCategoryMail, Health: health, BlocksInbox: true}
	attempts := gradingAttempts(h)
	for _, alert := range connectorwire.SyncNotices([]connectorwire.SyncIncident{source}, at.Add(time.Hour), true) {
		n := assistantwire.Notification{ID: alert.ID(), Kind: assistantwire.NotifyPush, Level: string(alert.Level),
			RelatedKey: alert.RelatedKey(), Title: "Source sync", Body: "Reconnect mail in Settings"}
		res := gradingNotifyBusCall(t, h, n)
		if n.Level == assistantwire.LevelP1 && (res["held"] != true || res["reason"] != interceptReasonP1) {
			t.Errorf("P1 bypassed grading: %v", res)
		}
		if n.Level == assistantwire.LevelP0 && res["held"] == true {
			t.Errorf("critical P0 was held: %v", res)
		}
	}
	if *attempts != 1 || len(h.push.heldPushesView("", 0)) != 1 {
		t.Fatalf("got %d phone pushes and %d held, want one each", *attempts, len(h.push.heldPushesView("", 0)))
	}
	apns.calls(t, 1)
}

// Push grading defaults to ON when hub.ln_mode is absent in hub_settings, while explicit saved
// true/false rows are preserved without rewriting stored values. GET /api/v1/push/ln-mode,
// GET /api/v1/push/grading, wsHello.PushGrading, Hello.QuietPush, effectiveGradingFor, snapshots,
// and attention-mode restoration all stay consistent.
func TestPushGradingDefaultEnabledAndExplicitPreserved(t *testing.T) {
	ctx := context.Background()

	getRoute := func(t *testing.T, h *Hub, path string) bool {
		t.Helper()
		mux := http.NewServeMux()
		h.pushGradingRoutes(mux)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s: %d %s", path, rec.Code, rec.Body.String())
		}
		var out struct {
			Enabled bool `json:"enabled"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("GET %s decode: %v", path, err)
		}
		return out.Enabled
	}

	// 1. No hub.ln_mode row -> default ON (and must not fabricate a hub.ln_mode row).
	t.Run("no row defaults to on", func(t *testing.T) {
		store := newGradingStore()
		p := newPusher(t.TempDir(), store, t.Logf)
		h := &Hub{push: p}
		h.push.quiesce = &h.quiesce

		if !p.pushGradingOn() {
			t.Fatal("pushGradingOn() = false with absent hub.ln_mode row, want true")
		}
		for _, path := range []string{"/api/v1/push/ln-mode", "/api/v1/push/grading"} {
			if got := getRoute(t, h, path); !got {
				t.Fatalf("GET %s = %v with absent hub.ln_mode row, want true", path, got)
			}
		}
		if !h.hello().PushGrading {
			t.Fatal("wsHello.PushGrading = false with absent hub.ln_mode row, want true")
		}
		if hello, _ := (assistantLink{h}).Hello(ctx); !hello.QuietPush || hello.PushGradingCards == nil {
			t.Fatalf("manager Hello = {QuietPush:%v Cards:%+v}, want true with default cards", hello.QuietPush, hello.PushGradingCards)
		}
		cfg, baseCfg := p.effectiveGradingFor(ctx, assistantwire.AssistantID)
		if !cfg.Enabled || cfg.By["enabled"] != "default" || !baseCfg.Enabled || baseCfg.By["enabled"] != "default" {
			t.Fatalf("effectiveGradingFor absent row = cfg(%+v) base(%+v), want Enabled=true By=default", cfg, baseCfg)
		}
		if def := resolvePushGrading(nil, nil, ""); !def.Enabled || def.By["enabled"] != "default" {
			t.Fatalf("resolvePushGrading(nil,nil) = %+v, want Enabled=true By=default", def)
		}
		// Must not write hub.ln_mode merely by reading the default.
		store.mu.Lock()
		_, wrote := store.vals[gradingSwitchSettingKey]
		store.mu.Unlock()
		if wrote {
			t.Fatal("reading default push grading fabricated a hub.ln_mode row")
		}
	})

	// 2. Explicit false row -> stays OFF across startup/restart and overrides extension layers.
	t.Run("explicit false stays off", func(t *testing.T) {
		store := newGradingStore()
		if err := store.PutSetting(ctx, gradingSwitchSettingKey, false); err != nil {
			t.Fatal(err)
		}
		p := newPusher(t.TempDir(), store, t.Logf)
		h := &Hub{push: p}
		h.push.quiesce = &h.quiesce

		if p.pushGradingOn() {
			t.Fatal("pushGradingOn() = true with explicit hub.ln_mode=false, want false")
		}
		if got := getRoute(t, h, "/api/v1/push/ln-mode"); got {
			t.Fatal("GET /api/v1/push/ln-mode = true with explicit false, want false")
		}
		if h.hello().PushGrading {
			t.Fatal("wsHello.PushGrading = true with explicit false, want false")
		}
		if hello, _ := (assistantLink{h}).Hello(ctx); hello.QuietPush || hello.PushGradingCards != nil {
			t.Fatalf("manager Hello with explicit false = {QuietPush:%v Cards:%+v}, want false nil", hello.QuietPush, hello.PushGradingCards)
		}
		cfg, baseCfg := p.effectiveGradingFor(ctx, assistantwire.AssistantID)
		if cfg.Enabled || cfg.By["enabled"] != "base" || baseCfg.Enabled || baseCfg.By["enabled"] != "base" {
			t.Fatalf("effectiveGradingFor explicit false = cfg(%+v) base(%+v), want Enabled=false By=base", cfg, baseCfg)
		}
	})

	// 3. Explicit true row -> stays ON with base attribution.
	t.Run("explicit true stays on", func(t *testing.T) {
		store := newGradingStore()
		if err := store.PutSetting(ctx, gradingSwitchSettingKey, true); err != nil {
			t.Fatal(err)
		}
		p := newPusher(t.TempDir(), store, t.Logf)
		h := &Hub{push: p}
		h.push.quiesce = &h.quiesce

		if !p.pushGradingOn() {
			t.Fatal("pushGradingOn() = false with explicit hub.ln_mode=true, want true")
		}
		if got := getRoute(t, h, "/api/v1/push/ln-mode"); !got {
			t.Fatal("GET /api/v1/push/ln-mode = false with explicit true, want true")
		}
		cfg, _ := p.effectiveGradingFor(ctx, assistantwire.AssistantID)
		if !cfg.Enabled || cfg.By["enabled"] != "base" {
			t.Fatalf("effectiveGradingFor explicit true = %+v, want Enabled=true By=base", cfg)
		}
	})

	// 4. Attention mode ending with absent hub.ln_mode keeps default ON without mutating hub_settings.
	t.Run("attention mode end keeps default on without writing hub.ln_mode", func(t *testing.T) {
		h, _ := gradingHub(t)
		attempts := gradingAttempts(h)
		setAttention(h, assistantwire.AttentionImmersive, 10*time.Minute, nil)
		if err := h.deliverPush(gradingNotification(assistantwire.LevelP1, "", "during")); err != nil {
			t.Fatal(err)
		}
		moveGradingClock(h, h.push.now().Add(11*time.Minute))
		if err := h.deliverPush(gradingNotification(assistantwire.LevelP1, "", "after")); err != nil {
			t.Fatal(err)
		}
		if !h.push.pushGradingOn() {
			t.Fatal("pushGradingOn() = false after attention mode ended with absent row, want true")
		}
		if *attempts != 0 {
			t.Fatalf("P1 pushed after attention mode ended under default-on grading: attempts=%d, want 0", *attempts)
		}
		st := h.push.store.(*gradingStore)
		st.mu.Lock()
		_, wrote := st.vals[gradingSwitchSettingKey]
		st.mu.Unlock()
		if wrote {
			t.Fatal("attention mode wrote hub.ln_mode")
		}
	})
}
