package feed

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/healthhost"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

// memoryHost is a fakeHost without a database: the feed it keeps is the one it reads.
func memoryHost(t *testing.T) *fakeHost {
	base := platformtest.NewBase(t)
	base.SetStore(nil)
	return &fakeHost{FakeBase: base}
}

func card(id, kind, ref string, at time.Time, body any) assistantwire.FeedItem {
	raw, _ := json.Marshal(body)
	return assistantwire.FeedItem{ID: id, Conversation: "conv", At: at, Kind: kind, Ref: ref, Body: raw}
}

// A page without a database is the kept cards that changed in (since, now]: by their own time, a plan card by its
// plan's last change, a message card by its reply going out or its dismissal changing; in (at, id) order, as the apps
// read them.
func TestPageReadsTheKeptFeedInItsWindow(t *testing.T) {
	h := memoryHost(t)
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	since, old := now.Add(-time.Hour), now.Add(-3*time.Hour)
	h.kept = []assistantwire.FeedItem{
		card("before", feedNotice, "", now.Add(-2*time.Hour), map[string]string{"text": "before the window"}),
		card("task", feedTask, "todo1", now.Add(-30*time.Minute), nil),
		card("plan-changed", feedPlan, "planA", old, nil),
		card("plan-still", feedPlan, "planB", old, nil),
		card("sent", feedMessage, "item1", old, map[string]time.Time{"sent_at": now.Add(-5 * time.Minute)}),
		card("dismissed", feedMessage, "item2", old, map[string]time.Time{"dismissal_updated_at": now.Add(-20 * time.Minute)}),
		card("quiet", feedMessage, "item3", old, map[string]string{"draft": "unchanged"}),
		card("later", feedNotice, "", now.Add(time.Minute), nil),
		{ID: "elsewhere", Conversation: "other", At: now.Add(-time.Minute), Kind: feedNotice},
	}
	h.plans = map[string]keptPlan{"planA": {at: now.Add(-10 * time.Minute)}, "planB": {at: old}}
	items, next, err := New(h).Page(context.Background(), "conv", since, "", now, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"dismissed", "plan-changed", "sent", "task"}; !slices.Equal(ids(items), want) || next != "" {
		t.Fatalf("page %v (next %q), want %v and no next page", ids(items), next, want)
	}
	if !slices.Equal(h.shown, []string{"conv"}) {
		t.Fatalf("Shown asked for %v, want the page's conversation once", h.shown)
	}

	// Read before the clear floor, the window ends at the floor: what changed after it is left out.
	floor := now.Add(-25 * time.Minute)
	items, _, err = New(h).Page(context.Background(), "conv", since, "", now, &floor, true)
	if err != nil || !slices.Equal(ids(items), []string{"task"}) {
		t.Fatalf("page before the floor: %v, %v; want [task]", ids(items), err)
	}
}

// A bounded read adds the kept cards from (floor, before] that still ask something of the owner: an open plan's, an
// open to-do's, a message without a reply; the page's own cards are not repeated.
func TestOpenFeedAddsTheKeptCardsThatStillAsk(t *testing.T) {
	h := memoryHost(t)
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	before, at := now.Add(-time.Hour), now.Add(-2*time.Hour)
	h.kept = []assistantwire.FeedItem{
		card("open-task", feedTask, "todo-open", at, nil),
		card("done-task", feedTask, "todo-done", at, nil),
		card("open-plan", feedPlan, "planOpen", at, nil),
		card("closed-plan", feedPlan, "planClosed", at, nil),
		card("asks", feedMessage, "item1", at, map[string]string{"draft": "a reply"}),
		card("answered", feedMessage, "item2", at, map[string]time.Time{"sent_at": at}),
		card("notice", feedNotice, "", at, nil),
		card("too-old", feedTask, "todo-open", now.Add(-4*time.Hour), nil),
		card("in-window", feedTask, "todo-open", now.Add(-10*time.Minute), nil),
	}
	h.openTodos = map[string]bool{"todo-open": true}
	h.plans = map[string]keptPlan{"planOpen": {at: at, open: true}, "planClosed": {at: at}}
	floor := now.Add(-3 * time.Hour)
	page := []assistantwire.FeedItem{h.kept[8]}
	items, err := New(h).OpenFeed(context.Background(), "conv", before, &floor, page)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"asks", "open-plan", "open-task", "in-window"}; !slices.Equal(ids(items), want) {
		t.Fatalf("bounded read %v, want %v", ids(items), want)
	}
}

// testPlan is a plan as a caller keeps it, read by planTasks.
type testPlan struct {
	Tasks []struct {
		TodoID string `json:"todo_id"`
		Cwd    string `json:"cwd"`
	} `json:"tasks"`
}

func planTasks(p *testPlan) (todos, dirs []string, ok bool) {
	if p == nil {
		return nil, nil, false
	}
	for _, t := range p.Tasks {
		todos, dirs = append(todos, t.TodoID), append(dirs, t.Cwd)
	}
	return todos, dirs, true
}

func plan(tasks ...[2]string) *testPlan {
	p := &testPlan{}
	for _, t := range tasks {
		p.Tasks = append(p.Tasks, struct {
			TodoID string `json:"todo_id"`
			Cwd    string `json:"cwd"`
		}{t[0], t[1]})
	}
	return p
}

// A line the manager writes about no one to-do goes with the to-dos it tells of: it may list what each waits for.
func TestExtensionFeedLeavesOutALineAboutATodoItIsNotShown(t *testing.T) {
	h := &fakeHost{FakeBase: platformtest.NewBase(t), hiddenTodos: map[string]bool{"kept": true, "shown": false, "todo_0000000000000aaa": true},
		titles: map[string]string{"kept": "Quarterly blood results", "shown": "Renew the passport", "todo_0000000000000aaa": "The name it has"}}
	at := time.Now()
	line := func(id, text string) assistantwire.FeedItem {
		return card(id, feedNotice, "", at, map[string]any{"text": text})
	}
	items := []assistantwire.FeedItem{
		line("own", "The computer is on again"),
		line("of-shown", "Waiting for you:\n• Renew the passport — which form"),
		line("of-both", "Waiting for you:\n• Renew the passport — which form\n• Quarterly blood results — which clinic"),
		line("cut", "Didn’t start: Quarterly bl…"),
		line("feed_start_1f2e_todo_0000000000000aaa", "Didn’t start: the name it had"),
		line("feed_start_1f2e_todo_0000000000000bbb", "Didn’t start: one deleted since"),
	}
	out, _, _ := ExtensionFeed(New(h), context.Background(), items, map[string]*testPlan{}, planTasks, h.said)
	if want := []string{"own", "of-shown", "feed_start_1f2e_todo_0000000000000bbb"}; !slices.Equal(ids(out), want) {
		t.Errorf("lines %v, want %v", ids(out), want)
	}
}

// An extension's token is shown a feed's items, plans and task cards only for what it may see, failing closed: a
// to-do judged hidden or not judged at all, a plan with a hidden to-do or a task in a hidden space, a health card,
// a routine's provider digest are left out; the conversation's own notices are kept.
func TestExtensionFeedFailsClosed(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PERSONA_HOME", "")
	healthDir := filepath.Join(home, ".persona", identity.SpaceHealth, "reports")
	if identity.SpaceAt(healthDir) != identity.SpaceHealth {
		t.Fatalf("%s is not in the health space", healthDir)
	}
	h := memoryHost(t)
	h.hiddenSpaces = map[string]bool{identity.SpaceHealth: true}
	h.hiddenTodos = map[string]bool{"shown": false, "hidden": true}
	at := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	items := []assistantwire.FeedItem{
		card("i-shown", feedTask, "shown", at, nil),
		card("i-hidden", feedReceipt, "hidden", at, nil),
		card("i-unjudged", feedRouted, "unjudged", at, nil),
		card("i-notice", feedNotice, "", at, map[string]string{"text": "the conversation's own"}),
		card(OwnerNoticePrefix+"1", feedNotice, "", at, map[string]string{"text": "owner only"}),
		card(routineContributionNoticePrefix+"1", feedNotice, "", at, nil),
		card("i-message", feedMessage, "item1", at, map[string]string{"todo_id": "shown"}),
		card("i-message-hidden", feedMessage, "item2", at, map[string]string{"todo_id": "hidden"}),
		card("i-plan", feedPlan, "planA", at, map[string]any{"plan": plan([2]string{"shown", "/work/a"})}),
		card("i-plan-hidden", feedPlan, "planB", at, map[string]any{"plan": plan([2]string{"hidden", ""})}),
		card("i-plan-gone", feedPlan, "planGone", at, map[string]any{"plan": nil}),
		card("i-view", assistantwire.FeedView, "card1", at, nil),
		card("i-view-health", assistantwire.FeedView, healthhost.CardPrefix+"x", at, nil),
	}
	plans := map[string]*testPlan{
		"planA": plan([2]string{"shown", "/work/a"}),
		"planB": plan([2]string{"hidden", ""}),
		"planC": plan([2]string{"shown", healthDir}),
	}
	out, shownPlans, cardShown := ExtensionFeed(New(h), context.Background(), items, plans, planTasks, h.said)
	if want := []string{"i-shown", "i-notice", "i-message", "i-plan", "i-view"}; !slices.Equal(ids(out), want) {
		t.Fatalf("items %v, want %v", ids(out), want)
	}
	if len(shownPlans) != 1 || shownPlans["planA"] != plans["planA"] {
		t.Fatalf("plans %v, want only planA", shownPlans)
	}
	for c, want := range map[assistantwire.TaskCard]bool{
		{TodoID: "shown"}: true, {TodoID: "hidden"}: false, {TodoID: "unjudged"}: false,
		{PlanID: "planA"}: true, {PlanID: "planB"}: false, {PlanID: "planC"}: false,
	} {
		if got := cardShown(c); got != want {
			t.Errorf("task card %+v shown %v, want %v", c, got, want)
		}
	}
}

// An extension's token may read a conversation's feed only when it can tell the conversation's space and may see it:
// one noted in a hidden space is hidden whatever its computer lists; one its computer lists as the assistant's
// in a space it may see is shown; one whose space nothing tells is hidden. The conversations it is shown leave out
// those in a hidden space or of a hidden category.
func TestHiddenFromExtensionFailsClosed(t *testing.T) {
	h := memoryHost(t)
	h.hiddenSpaces = map[string]bool{identity.SpaceHealth: true, "category:sorted-out": true}
	h.noted = map[string]string{"noted-health": identity.SpaceHealth}
	h.machines = map[string]string{"listed": "mac", "noted-health": "mac"}
	h.assistantRows = map[string]bool{"listed": true, "noted-health": true}
	h.SetSessions("mac", proto.Session{SessionID: "listed"}, proto.Session{SessionID: "noted-health"})
	h.spaces = map[string]string{"told": "", "m1/leader": ""}
	c, ctx := New(h), context.Background()
	for id, want := range map[string]bool{
		"noted-health": true, "listed": false, "told": false, "m1/leader": false, "unknown": true,
	} {
		if got := c.HiddenFromExtension(ctx, id); got != want {
			t.Errorf("HiddenFromExtension(%q) = %v, want %v", id, got, want)
		}
	}
	list := []proto.Session{
		{SessionID: "plain"}, {SessionID: "health", Space: identity.SpaceHealth}, {SessionID: "sorted-out"},
	}
	var got []string
	for _, s := range c.ExtensionViewConversations(ctx, list) {
		got = append(got, s.SessionID)
	}
	if !slices.Equal(got, []string{"plain"}) {
		t.Fatalf("conversations shown %v, want [plain]", got)
	}
}

// A missing-reply exhaustion notice is the conversation's own line whether the owner id is only in Ref (older hubs and
// old web readers), only in the body, or in both. The filter must not read that Ref as a to-do id and hide the notice
// when the id is not a known to-do (#34938).
func TestExtensionFeedKeepsEmptyNudgeExhaustedNoticeWithAnyOwnerIDSource(t *testing.T) {
	h := memoryHost(t)
	at := time.Now()
	markerBody, _ := json.Marshal(assistantwire.FeedNoticeBody{
		Text:                "The Assistant did not give an answer. Try sending your message again.",
		EmptyNudgeExhausted: true,
	})
	bodyWithOwner, _ := json.Marshal(assistantwire.FeedNoticeBody{
		Text:                "The Assistant did not give an answer. Try sending your message again.",
		EmptyNudgeExhausted: true,
		OwnerItemID:         "u1#0",
	})
	items := []assistantwire.FeedItem{
		{ID: "exhausted-ref-only", Conversation: "conv", At: at, Kind: feedNotice, Ref: "u1#0", Body: markerBody},
		{ID: "exhausted-body-only", Conversation: "conv", At: at, Kind: feedNotice, Body: bodyWithOwner},
		{ID: "exhausted-both", Conversation: "conv", At: at, Kind: feedNotice, Ref: "u1#0", Body: bodyWithOwner},
	}
	out, _, _ := ExtensionFeed(New(h), context.Background(), items, map[string]*testPlan{}, planTasks, h.said)
	if want := []string{"exhausted-ref-only", "exhausted-body-only", "exhausted-both"}; !slices.Equal(ids(out), want) {
		t.Fatalf("items %v, want %v (exhaustion notices are conversation notices, not to-do refs)", ids(out), want)
	}
	var hiddenIDs []string
	for _, call := range h.hiddenCalls {
		hiddenIDs = append(hiddenIDs, call...)
	}
	if slices.Contains(hiddenIDs, "u1#0") {
		t.Fatalf("TodosHidden received owner item id %q: %v", "u1#0", hiddenIDs)
	}
}

func TestExtensionFeedBriefFailsClosedWhenScheduleUnavailable(t *testing.T) {
	h := memoryHost(t)
	h.hiddenSpaces = map[string]bool{identity.SpaceHealth: true}
	h.scheduleFailed = true
	at := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)

	items := []assistantwire.FeedItem{
		card("b-routine", modapi.FeedKindBrief, "routine_health", at, ExtBriefBody{
			Title:  "Health routine brief title",
			Notice: "Private health summary",
		}),
		card("b-noref", modapi.FeedKindBrief, "", at.Add(time.Second), ExtBriefBody{
			Title: "General brief",
		}),
	}

	out, _, _ := ExtensionFeed(New(h), context.Background(), items, map[string]*testPlan{}, planTasks, h.said)
	if want := []string{"b-noref"}; !slices.Equal(ids(out), want) {
		t.Fatalf("briefs shown when schedule read failed = %v, want %v (routine-scoped briefs must fail closed)", ids(out), want)
	}
}

func TestExtensionFeedBriefAdjustsConfirmationTotalsForHiddenSources(t *testing.T) {
	h := memoryHost(t)
	h.hiddenSpaces = map[string]bool{identity.SpaceHealth: true}
	h.hiddenTodos = map[string]bool{"todo-shown": false, "todo-hidden": true}
	h.SetSessions("mac",
		proto.Session{MachineID: "mac", SessionID: "s-shown"},
		proto.Session{MachineID: "mac", SessionID: "s-health", Space: identity.SpaceHealth},
	)
	at := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)

	brief := ExtBriefBody{
		Title: "Morning brief",
		At:    at,
		Confirmations: modapi.BriefConfirmations{
			Since:          at,
			UserNotified:   5,
			AutoAuthorized: 4,
			Sources: []modapi.BriefConfirmationCount{
				{MachineID: "mac", SessionID: "s-shown", TodoID: "todo-shown", Kind: "permission", UserNotified: 1, AutoAuthorized: 1},
				{MachineID: "mac", SessionID: "s-shown", TodoID: "todo-hidden", Kind: "permission", UserNotified: 2, AutoAuthorized: 1},
				{MachineID: "mac", SessionID: "s-health", Kind: "permission", UserNotified: 2, AutoAuthorized: 2},
			},
		},
	}
	items := []assistantwire.FeedItem{card("b-1", modapi.FeedKindBrief, "", at, brief)}

	out, _, _ := ExtensionFeed(New(h), context.Background(), items, map[string]*testPlan{}, planTasks, h.said)
	if len(out) != 1 {
		t.Fatalf("items = %v, want 1 brief", ids(out))
	}
	var got ExtBriefBody
	if err := json.Unmarshal(out[0].Body, &got); err != nil {
		t.Fatalf("unmarshal brief: %v", err)
	}
	if len(got.Confirmations.Sources) != 1 || got.Confirmations.Sources[0].TodoID != "todo-shown" {
		t.Fatalf("Confirmations.Sources = %+v, want only todo-shown", got.Confirmations.Sources)
	}
	if got.Confirmations.UserNotified != 1 || got.Confirmations.AutoAuthorized != 1 {
		t.Fatalf("Confirmations totals = (UserNotified=%d, AutoAuthorized=%d), want (1, 1)", got.Confirmations.UserNotified, got.Confirmations.AutoAuthorized)
	}
}

func TestExtensionFeedBriefFailClosedAndTotalsProperty(t *testing.T) {
	at := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	rapid.Check(t, func(rt *rapid.T) {
		scheduleFailed := rapid.Bool().Draw(rt, "scheduleFailed")
		routineHidden := rapid.Bool().Draw(rt, "routineHidden")
		hasRef := rapid.Bool().Draw(rt, "hasRef")
		nSources := rapid.IntRange(0, 6).Draw(rt, "nSources")

		h := memoryHost(t)
		h.hiddenSpaces = map[string]bool{identity.SpaceHealth: true}
		h.scheduleFailed = scheduleFailed
		h.hiddenTodos = map[string]bool{"todo-shown": false, "todo-hidden": true}
		h.spaces = map[string]string{"conv-shown": "", "conv-hidden": identity.SpaceHealth}
		if routineHidden {
			h.routineSessions = map[string]string{"routine-1": "conv-hidden"}
		} else {
			h.routineSessions = map[string]string{"routine-1": "conv-shown"}
		}
		h.SetSessions("mac",
			proto.Session{MachineID: "mac", SessionID: "s-shown"},
			proto.Session{MachineID: "mac", SessionID: "s-health", Space: identity.SpaceHealth},
		)

		sources := make([]modapi.BriefConfirmationCount, 0, nSources)
		var totalUser, totalAuto, wantUser, wantAuto, wantKept int
		for i := range nSources {
			hiddenSess := rapid.Bool().Draw(rt, fmt.Sprintf("hiddenSess_%d", i))
			todoMode := rapid.IntRange(0, 2).Draw(rt, fmt.Sprintf("todoMode_%d", i)) // 0: none, 1: shown, 2: hidden
			u := rapid.IntRange(0, 5).Draw(rt, fmt.Sprintf("u_%d", i))
			a := rapid.IntRange(0, 5).Draw(rt, fmt.Sprintf("a_%d", i))
			src := modapi.BriefConfirmationCount{
				MachineID:      "mac",
				SessionID:      "s-shown",
				Kind:           "permission",
				UserNotified:   u,
				AutoAuthorized: a,
			}
			if hiddenSess {
				src.SessionID = "s-health"
			}
			switch todoMode {
			case 1:
				src.TodoID = "todo-shown"
			case 2:
				src.TodoID = "todo-hidden"
			}
			sources = append(sources, src)
			totalUser += u
			totalAuto += a
			if !hiddenSess && todoMode != 2 {
				wantKept++
				wantUser += u
				wantAuto += a
			}
		}

		ref := ""
		if hasRef {
			ref = "routine-1"
		}
		brief := ExtBriefBody{
			Title: "Daily brief",
			At:    at,
			Confirmations: modapi.BriefConfirmations{
				Since:          at,
				UserNotified:   totalUser,
				AutoAuthorized: totalAuto,
				Sources:        sources,
			},
		}
		items := []assistantwire.FeedItem{card("b-prop", modapi.FeedKindBrief, ref, at, brief)}
		out, _, _ := ExtensionFeed(New(h), context.Background(), items, map[string]*testPlan{}, planTasks, h.said)

		expectHidden := hasRef && (scheduleFailed || routineHidden)
		if expectHidden {
			if len(out) != 0 {
				rt.Fatalf("expected brief to be hidden (hasRef=%v scheduleFailed=%v routineHidden=%v), got %d items", hasRef, scheduleFailed, routineHidden, len(out))
			}
			return
		}
		if len(out) != 1 {
			rt.Fatalf("expected 1 brief, got %d", len(out))
		}
		var got ExtBriefBody
		if err := json.Unmarshal(out[0].Body, &got); err != nil {
			rt.Fatalf("unmarshal brief: %v", err)
		}
		if len(got.Confirmations.Sources) != wantKept {
			rt.Fatalf("kept sources = %d, want %d", len(got.Confirmations.Sources), wantKept)
		}
		for _, src := range got.Confirmations.Sources {
			if src.SessionID == "s-health" || src.TodoID == "todo-hidden" {
				rt.Fatalf("leaked hidden confirmation source: %+v", src)
			}
		}
		if got.Confirmations.UserNotified != wantUser || got.Confirmations.AutoAuthorized != wantAuto {
			rt.Fatalf("totals = (%d, %d), want (%d, %d)", got.Confirmations.UserNotified, got.Confirmations.AutoAuthorized, wantUser, wantAuto)
		}
	})
}
