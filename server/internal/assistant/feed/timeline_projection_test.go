package feed

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/timelinewire"
)

type timelineTestPlanTask struct {
	TodoID             string `json:"todo_id,omitempty"`
	Skipped            bool   `json:"skipped,omitempty"`
	PermissionDeferred bool   `json:"permission_deferred,omitempty"`
	Error              string `json:"error,omitempty"`
}

type timelineTestPlan struct {
	State string                 `json:"state"`
	Tasks []timelineTestPlanTask `json:"tasks"`
}

func timelineTaskCard(todoID, planID string, index int, state string) assistantwire.TaskCard {
	return assistantwire.TaskCard{ID: "card:" + todoID + planID, TodoID: todoID, PlanID: planID, Index: &index, State: state}
}

func timelineProject(t *testing.T, item assistantwire.FeedItem, plans map[string]timelineTestPlan,
	cards []assistantwire.TaskCard) timelinewire.TimelineEntryMeta {
	t.Helper()
	entries := TimelineEntries([]assistantwire.FeedItem{item}, plans, cards)
	if len(entries) != 1 {
		t.Fatalf("got %d entries, want one", len(entries))
	}
	return entries[0]
}

func TestTimelineEntryStableIdentityAndAnchor(t *testing.T) {
	at := time.Date(2026, 12, 22, 9, 30, 0, 0, time.UTC)
	items := []assistantwire.FeedItem{
		card("item-a", feedReceipt, "todo-a", at, map[string]any{"state": "done"}),
		card("", feedReceipt, "todo-empty", at, map[string]any{"state": "done"}),
		card("item-a", feedReceipt, "todo-a", at, map[string]any{"state": "done"}),
		card("item-b", feedReport, "todo-b", time.Time{}, map[string]any{"kind": "done", "text": "done"}),
	}
	entries := TimelineEntries(items, map[string]timelineTestPlan{}, nil)
	if len(entries) != 2 {
		t.Fatalf("got %d entries, want 2: %+v", len(entries), entries)
	}
	got := entries[0]
	if string(got.ID) != "feed:item-a" || got.ClassID != timelinewire.TimelineEntryClassTaskDoneNotice {
		t.Fatalf("first identity/class = %q/%q", got.ID, got.ClassID)
	}
	if got.Anchor.SourceKind != timelinewire.TimelineSourceKindFeed || string(got.Anchor.ItemID) != "item-a" ||
		got.Anchor.SourceRank != 20 || !got.Anchor.At.Equal(at) {
		t.Fatalf("anchor = %+v", got.Anchor)
	}
	if entries[1].Eligibility != timelinewire.TimelineEligibilityLockedOutside ||
		entries[1].LockReason != timelinewire.TimelineLockReasonUnknown {
		t.Fatalf("zero-time entry = %+v, want unknown lock", entries[1])
	}
}

func TestTimelineDispatchAndPlanEvidenceFailsClosed(t *testing.T) {
	at := time.Date(2026, 12, 22, 9, 30, 0, 0, time.UTC)
	plans := func(state string, tasks ...timelineTestPlanTask) map[string]timelineTestPlan {
		return map[string]timelineTestPlan{"plan-1": {State: state, Tasks: tasks}}
	}
	planItem := card("plan-item", feedPlan, "plan-1", at, nil)
	taskItem := card("task-item", feedTask, "todo-1", at, nil)

	tests := []struct {
		name      string
		item      assistantwire.FeedItem
		plans     map[string]timelineTestPlan
		cards     []assistantwire.TaskCard
		wantClass timelinewire.TimelineEntryClass
		wantElig  timelinewire.TimelineEligibility
		wantLock  timelinewire.TimelineLockReason
	}{
		{
			name: "settled task", item: taskItem, cards: []assistantwire.TaskCard{{TodoID: "todo-1", State: "done"}},
			wantClass: timelinewire.TimelineEntryClassSettledDispatch, wantElig: timelinewire.TimelineEligibilityMovable,
		},
		{
			name: "working task", item: taskItem, cards: []assistantwire.TaskCard{{TodoID: "todo-1", State: "working"}},
			wantClass: timelinewire.TimelineEntryClassActiveTaskCard, wantElig: timelinewire.TimelineEligibilityLockedOutside, wantLock: timelinewire.TimelineLockReasonPending,
		},
		{
			name: "needs owner task", item: taskItem, cards: []assistantwire.TaskCard{{TodoID: "todo-1", State: "needs_you"}},
			wantClass: timelinewire.TimelineEntryClassActiveTaskCard, wantElig: timelinewire.TimelineEligibilityLockedOutside, wantLock: timelinewire.TimelineLockReasonPending,
		},
		{
			name: "failed task", item: taskItem, cards: []assistantwire.TaskCard{{TodoID: "todo-1", State: "failed"}},
			wantClass: timelinewire.TimelineEntryClassActiveTaskCard, wantElig: timelinewire.TimelineEligibilityLockedOutside, wantLock: timelinewire.TimelineLockReasonFailureOrAlert,
		},
		{
			name: "missing task card", item: taskItem,
			wantClass: timelinewire.TimelineEntryClassActiveTaskCard, wantElig: timelinewire.TimelineEligibilityLockedOutside, wantLock: timelinewire.TimelineLockReasonUnknown,
		},
		{
			name: "settled started plan", item: planItem,
			plans: plans("started", timelineTestPlanTask{}, timelineTestPlanTask{}),
			cards: []assistantwire.TaskCard{
				timelineTaskCard("", "plan-1", 0, "done"), timelineTaskCard("", "plan-1", 1, "accepted"),
			},
			wantClass: timelinewire.TimelineEntryClassSettledDispatch, wantElig: timelinewire.TimelineEligibilityMovable,
		},
		{
			name: "mixed plan stays outside", item: planItem,
			plans: plans("started", timelineTestPlanTask{}, timelineTestPlanTask{}),
			cards: []assistantwire.TaskCard{
				timelineTaskCard("", "plan-1", 0, "done"), timelineTaskCard("", "plan-1", 1, "needs_you"),
			},
			wantClass: timelinewire.TimelineEntryClassActiveTaskCard, wantElig: timelinewire.TimelineEligibilityLockedOutside, wantLock: timelinewire.TimelineLockReasonPending,
		},
		{
			name: "open plan awaits start", item: planItem, plans: plans("open", timelineTestPlanTask{}),
			wantClass: timelinewire.TimelineEntryClassActiveTaskCard, wantElig: timelinewire.TimelineEligibilityLockedOutside, wantLock: timelinewire.TimelineLockReasonPending,
		},
		{
			name: "dismissed plan needs every card", item: planItem, plans: plans("dismissed", timelineTestPlanTask{}),
			wantClass: timelinewire.TimelineEntryClassActiveTaskCard, wantElig: timelinewire.TimelineEligibilityLockedOutside, wantLock: timelinewire.TimelineLockReasonUnknown,
		},
		{
			name: "future plan state", item: planItem, plans: plans("future", timelineTestPlanTask{}),
			cards:     []assistantwire.TaskCard{timelineTaskCard("", "plan-1", 0, "cancelled")},
			wantClass: timelinewire.TimelineEntryClassActiveTaskCard, wantElig: timelinewire.TimelineEligibilityLockedOutside, wantLock: timelinewire.TimelineLockReasonUnknown,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := timelineProject(t, tc.item, tc.plans, tc.cards)
			if got.ClassID != tc.wantClass || got.Eligibility != tc.wantElig || got.LockReason != tc.wantLock {
				t.Fatalf("got class/eligibility/reason %q/%q/%q, want %q/%q/%q",
					got.ClassID, got.Eligibility, got.LockReason, tc.wantClass, tc.wantElig, tc.wantLock)
			}
		})
	}
}

func TestTimelineEvidenceKinds(t *testing.T) {
	at := time.Date(2026, 12, 22, 9, 30, 0, 0, time.UTC)
	noPlans := map[string]timelineTestPlan{}
	tests := []struct {
		name      string
		item      assistantwire.FeedItem
		wantClass timelinewire.TimelineEntryClass
		wantElig  timelinewire.TimelineEligibility
		wantLock  timelinewire.TimelineLockReason
	}{
		{
			name: "complete receipt", item: card("receipt", feedReceipt, "todo", at, map[string]any{"state": "done", "summary": "Published"}),
			wantClass: timelinewire.TimelineEntryClassTaskDoneNotice, wantElig: timelinewire.TimelineEligibilityMovable,
		},
		{
			name: "failed receipt", item: card("receipt", feedReceipt, "todo", at, map[string]any{"state": "failed"}),
			wantClass: timelinewire.TimelineEntryClassTaskDoneNotice, wantElig: timelinewire.TimelineEligibilityLockedOutside, wantLock: timelinewire.TimelineLockReasonFailureOrAlert,
		},
		{
			name: "answered receipt", item: card("answered", timelineFeedAnswered, "todo", at,
				map[string]any{"question": "Which file?", "answer": "The first one"}),
			wantClass: timelinewire.TimelineEntryClassAnsweredReceipt, wantElig: timelinewire.TimelineEligibilityMovable,
		},
		{
			name: "answer without evidence", item: card("answered", timelineFeedAnswered, "todo", at,
				map[string]any{"question": "Which file?"}),
			wantClass: timelinewire.TimelineEntryClassAnsweredReceipt, wantElig: timelinewire.TimelineEligibilityLockedOutside, wantLock: timelinewire.TimelineLockReasonUnconfirmed,
		},
		{
			name: "accepted review", item: card("review", feedReview, "todo", at, map[string]any{"verdict": "accepted"}),
			wantClass: timelinewire.TimelineEntryClassSettledApproval, wantElig: timelinewire.TimelineEligibilityMovable,
		},
		{
			name: "review needs owner", item: card("review", feedReview, "todo", at, map[string]any{"verdict": "needs_user"}),
			wantClass: timelinewire.TimelineEntryClassSettledApproval, wantElig: timelinewire.TimelineEligibilityLockedOutside, wantLock: timelinewire.TimelineLockReasonPending,
		},
		{
			name: "complete report", item: card("report", feedReport, "todo", at, map[string]any{"kind": "done", "text": "Migrated"}),
			wantClass: timelinewire.TimelineEntryClassDynamicViewReport, wantElig: timelinewire.TimelineEligibilityMovable,
		},
		{
			name: "report question", item: card("report", feedReport, "todo", at, map[string]any{"kind": "question", "text": "Which database?"}),
			wantClass: timelinewire.TimelineEntryClassDynamicViewReport, wantElig: timelinewire.TimelineEligibilityLockedOutside, wantLock: timelinewire.TimelineLockReasonPending,
		},
		{
			name: "confirmed forward", item: card("forward", feedRouted, "todo", at,
				map[string]any{"inbox_item": "inbox-1", "todo_forward_status": "forwarded"}),
			wantClass: timelinewire.TimelineEntryClassInboxAutoForward, wantElig: timelinewire.TimelineEligibilityMovable,
		},
		{
			name: "failed forward", item: card("forward", feedRouted, "todo", at,
				map[string]any{"inbox_item": "inbox-1", "todo_forward_status": "failed"}),
			wantClass: timelinewire.TimelineEntryClassInboxAutoForward, wantElig: timelinewire.TimelineEligibilityLockedOutside, wantLock: timelinewire.TimelineLockReasonFailureOrAlert,
		},
		{
			name: "unconfirmed forward", item: card("forward", feedRouted, "todo", at,
				map[string]any{"inbox_item": "inbox-1", "todo_forward_status": "fallback"}),
			wantClass: timelinewire.TimelineEntryClassInboxAutoForward, wantElig: timelinewire.TimelineEligibilityLockedOutside, wantLock: timelinewire.TimelineLockReasonUnconfirmed,
		},
		{
			name: "optional draft", item: card("draft", feedMessage, "inbox", at, map[string]any{"draft": "Thanks"}),
			wantClass: timelinewire.TimelineEntryClassDraftSuggestion, wantElig: timelinewire.TimelineEligibilityMovable,
		},
		{
			name: "approval card", item: card("draft", feedMessage, "inbox", at,
				map[string]any{"draft": "Thanks", "card": map[string]any{"card_class": "approve"}}),
			wantClass: timelinewire.TimelineEntryClassDraftSuggestion, wantElig: timelinewire.TimelineEligibilityLockedOutside, wantLock: timelinewire.TimelineLockReasonPending,
		},
		{
			name: "completed handoff", item: card("handoff", assistantwire.MachineHandoffFeedKind, "", at, map[string]any{
				"state": "finished", "total": 1, "moved": 1, "failed": 0, "unconfirmed": 0,
				"items": []map[string]any{{"state": "moved"}},
			}),
			wantClass: timelinewire.TimelineEntryClassDeviceHandoff, wantElig: timelinewire.TimelineEligibilityMovable,
		},
		{
			name: "unconfirmed handoff", item: card("handoff", assistantwire.MachineHandoffFeedKind, "", at, map[string]any{
				"state": "finished", "total": 1, "moved": 0, "unconfirmed": 1,
				"items": []map[string]any{{"state": "unconfirmed"}},
			}),
			wantClass: timelinewire.TimelineEntryClassDeviceHandoff, wantElig: timelinewire.TimelineEligibilityLockedOutside, wantLock: timelinewire.TimelineLockReasonUnconfirmed,
		},
		{
			name: "clean today", item: card("today", feedToday, "2026-12-22", at,
				map[string]any{"date": "2026-12-22", "done_total": 2}),
			wantClass: timelinewire.TimelineEntryClassTodayBriefing, wantElig: timelinewire.TimelineEligibilityMovable,
		},
		{
			name: "today alert", item: card("today", feedToday, "2026-12-22", at,
				map[string]any{"date": "2026-12-22", "failed_total": 1}),
			wantClass: timelinewire.TimelineEntryClassTodayBriefing, wantElig: timelinewire.TimelineEligibilityLockedOutside, wantLock: timelinewire.TimelineLockReasonFailureOrAlert,
		},
		{
			name: "mixed today stays outside", item: card("today", feedToday, "2026-12-22", at, map[string]any{
				"date": "2026-12-22", "done_total": 3, "failed_total": 1, "waiting": []map[string]any{{"title": "Owner"}},
			}),
			wantClass: timelinewire.TimelineEntryClassTodayBriefing, wantElig: timelinewire.TimelineEligibilityLockedOutside, wantLock: timelinewire.TimelineLockReasonPending,
		},
		{
			name: "partial brief", item: card("brief", modapi.FeedKindBrief, "", at,
				map[string]any{"title": "Brief", "north_star": map[string]any{"partial": true}}),
			wantClass: timelinewire.TimelineEntryClassTodayBriefing, wantElig: timelinewire.TimelineEligibilityLockedOutside, wantLock: timelinewire.TimelineLockReasonUnknown,
		},
		{
			name: "all brief acceptance rows handled", item: card("brief-handled", modapi.FeedKindBrief, "", at,
				map[string]any{"title": "Brief", "accept": []map[string]any{
					{"id": "todo-1", "asked_at": "2026-12-22T08:00:00Z", "handled": true},
					{"id": "todo-2", "asked_at": "2026-12-22T08:05:00Z", "handled": true},
				}}),
			wantClass: timelinewire.TimelineEntryClassTodayBriefing, wantElig: timelinewire.TimelineEligibilityMovable,
		},
		{
			name: "any unhandled brief acceptance row stays pending", item: card("brief-unhandled", modapi.FeedKindBrief, "", at,
				map[string]any{"title": "Brief", "accept": []map[string]any{
					{"id": "todo-1", "asked_at": "2026-12-22T08:00:00Z", "handled": true},
					{"id": "todo-2", "asked_at": "2026-12-22T08:05:00Z"},
				}}),
			wantClass: timelinewire.TimelineEntryClassTodayBriefing, wantElig: timelinewire.TimelineEligibilityLockedOutside, wantLock: timelinewire.TimelineLockReasonPending,
		},
		{
			name: "informational view", item: card("view", assistantwire.FeedView, "view-1", at,
				map[string]any{"view": map[string]any{"title": "Usage", "rows": []map[string]any{{"text": "10"}}}}),
			wantClass: timelinewire.TimelineEntryClassDynamicViewReport, wantElig: timelinewire.TimelineEligibilityMovable,
		},
		{
			name: "interactive view", item: card("view", assistantwire.FeedView, "view-1", at,
				map[string]any{"view": map[string]any{"actions": []map[string]any{{"label": "Retry"}}}}),
			wantClass: timelinewire.TimelineEntryClassDynamicViewReport, wantElig: timelinewire.TimelineEligibilityLockedOutside, wantLock: timelinewire.TimelineLockReasonPending,
		},
		{
			name: "owner quote nested in receipt", item: card("receipt", feedReceipt, "todo", at, map[string]any{
				"state": "done", "message_source": map[string]any{"owner_quoted": true},
			}),
			wantClass: timelinewire.TimelineEntryClassTaskDoneNotice, wantElig: timelinewire.TimelineEligibilityLockedOutside, wantLock: timelinewire.TimelineLockReasonOwnerContent,
		},
		{
			name: "unknown future kind", item: card("future", "future_kind", "", at, map[string]any{}),
			wantClass: timelinewire.TimelineEntryClassUnknown, wantElig: timelinewire.TimelineEligibilityLockedOutside, wantLock: timelinewire.TimelineLockReasonUnknown,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := timelineProject(t, tc.item, noPlans, nil)
			if got.ClassID != tc.wantClass || got.Eligibility != tc.wantElig || got.LockReason != tc.wantLock {
				t.Fatalf("got class/eligibility/reason %q/%q/%q, want %q/%q/%q",
					got.ClassID, got.Eligibility, got.LockReason, tc.wantClass, tc.wantElig, tc.wantLock)
			}
		})
	}
}

func TestTimelineBriefMalformedAcceptanceFailsClosed(t *testing.T) {
	at := time.Date(2026, 12, 22, 9, 30, 0, 0, time.UTC)
	tests := []struct {
		name     string
		body     string
		wantLock timelinewire.TimelineLockReason
	}{
		{name: "invalid JSON", body: `{"title":"Brief","accept":[`, wantLock: timelinewire.TimelineLockReasonUnknown},
		{name: "wrong handled type", body: `{"title":"Brief","accept":[{"id":"todo-1","handled":"yes"}]}`, wantLock: timelinewire.TimelineLockReasonUnknown},
		{name: "null row is not handled", body: `{"title":"Brief","accept":[null]}`, wantLock: timelinewire.TimelineLockReasonPending},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			item := card("brief-malformed", modapi.FeedKindBrief, "", at, nil)
			item.Body = []byte(tc.body)
			got := timelineProject(t, item, map[string]timelineTestPlan{}, nil)
			if got.Eligibility != timelinewire.TimelineEligibilityLockedOutside || got.LockReason != tc.wantLock {
				t.Fatalf("malformed acceptance = %q/%q, want locked %q", got.Eligibility, got.LockReason, tc.wantLock)
			}
		})
	}
}

func TestTimelineRoutedOwnerWordsStayProtected(t *testing.T) {
	at := time.Date(2026, 12, 22, 9, 30, 0, 0, time.UTC)
	item := card("routed", feedRouted, "todo", at, map[string]any{"text": "yes, do it this way"})
	got := timelineProject(t, item, map[string]timelineTestPlan{}, []assistantwire.TaskCard{{TodoID: "todo", State: "done"}})
	if got.ClassID != timelinewire.TimelineEntryClassProtected || got.LockReason != timelinewire.TimelineLockReasonOwnerContent {
		t.Fatalf("owner routed words = %+v", got)
	}
}

func TestTimelineTraySummariesKeepReceiptAndReportDedupIDs(t *testing.T) {
	at := time.Date(2026, 12, 22, 9, 30, 0, 0, time.UTC)
	items := []assistantwire.FeedItem{
		card("receipt-dedup-1", feedReceipt, "todo-1", at, map[string]any{"state": "done", "summary": "Done"}),
		card("report-dedup-1", feedReport, "todo-1", at, map[string]any{"kind": "done", "text": "Report"}),
	}
	cards := []assistantwire.TaskCard{
		{TodoID: "todo-1", ReceiptID: "receipt-dedup-1", ReportID: "report-dedup-1"},
		{TodoID: "todo-1", ReceiptID: "receipt-dedup-1", ReportID: "report-dedup-1"},
		{TodoID: "todo-2", ReportID: "report-missing-2"},
	}
	entries := TrayTimelineEntries(cards, items)
	if len(entries) != 3 {
		t.Fatalf("got %d tray summaries, want 3: %+v", len(entries), entries)
	}
	for i, wantID := range []string{"receipt-dedup-1", "report-dedup-1", "report-missing-2"} {
		got := entries[i]
		if string(got.ID) != "feed:"+wantID || string(got.Anchor.ItemID) != wantID {
			t.Errorf("entry %d id/anchor = %q/%q, want %q", i, got.ID, got.Anchor.ItemID, wantID)
		}
	}
	if entries[0].Eligibility != timelinewire.TimelineEligibilityMovable ||
		entries[1].Eligibility != timelinewire.TimelineEligibilityMovable {
		t.Fatalf("settled tray summaries not movable: %+v", entries[:2])
	}
	if entries[2].Eligibility != timelinewire.TimelineEligibilityLockedOutside ||
		entries[2].LockReason != timelinewire.TimelineLockReasonUnknown ||
		entries[2].ClassID != timelinewire.TimelineEntryClassDynamicViewReport {
		t.Fatalf("missing tray report = %+v, want locatable unknown report", entries[2])
	}
	if len(items) != 2 {
		t.Fatalf("tray helper mutated feed items: %d", len(items))
	}
}

func TestTimelineEntriesOmitExtensionHiddenItemsAndCards(t *testing.T) {
	h := memoryHost(t)
	h.hiddenTodos = map[string]bool{"shown": false, "hidden": true}
	at := time.Date(2026, 12, 22, 9, 30, 0, 0, time.UTC)
	items := []assistantwire.FeedItem{
		card("visible-item", feedTask, "shown", at, nil),
		card("hidden-item", feedTask, "hidden", at, nil),
	}
	plans := map[string]*testPlan{}
	filtered, shownPlans, cardShown := ExtensionFeed(New(h), context.Background(), items, plans, planTasks)
	cards := []assistantwire.TaskCard{{TodoID: "shown", State: "done"}, {TodoID: "hidden", State: "done"}}
	cards = slices.DeleteFunc(cards, func(c assistantwire.TaskCard) bool { return !cardShown(c) })
	entries := TimelineEntries(filtered, shownPlans, cards)
	if len(entries) != 1 || string(entries[0].ID) != "feed:visible-item" {
		t.Fatalf("entries after extension filtering = %+v, want only visible-item", entries)
	}
}
