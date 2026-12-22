package sessionlist

import (
	"reflect"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func ownScopeItem(machine, sid string, mut func(*Item)) Item {
	id := ListID(machine, sid)
	s := proto.Session{SessionID: sid, MachineID: machine}
	it := Item{
		ID:        id,
		Machine:   machine,
		State:     "working",
		Provider:  "claude",
		UpdatedAt: time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC),
		Full:      s,
		Summary:   s,
	}
	if mut != nil {
		mut(&it)
	}
	return it
}

func TestOwnPageFiltersAddedForForeignMachines(t *testing.T) {
	var idx Index
	idx.Replace("m1", []Item{ownScopeItem("m1", "s1-old", nil)})
	idx.Replace("m2", []Item{ownScopeItem("m2", "s2-old", nil)})
	baseline := idx.Revision()

	idx.Replace("m1", []Item{
		ownScopeItem("m1", "s1-old", nil),
		ownScopeItem("m1", "s1-new", nil),
	})
	idx.Replace("m2", []Item{
		ownScopeItem("m2", "s2-new", nil),
	})

	opts := Options{Since: baseline}
	rawPage, err := idx.Query(opts)
	if err != nil {
		t.Fatalf("Query failed: %v", err)
	}
	page, err := OwnPage(&idx, opts, []string{"m1"}, rawPage)
	if err != nil {
		t.Fatalf("OwnPage failed: %v", err)
	}
	wantAdded := []string{ListID("m1", "s1-new")}
	if !reflect.DeepEqual(page.Added, wantAdded) {
		t.Fatalf("OwnPage leaked foreign machine in Added: got %v, want %v", page.Added, wantAdded)
	}
	if len(page.Remove) != 0 {
		t.Fatalf("OwnPage leaked foreign machine in Remove: got %v", page.Remove)
	}
	if page.Total != 2 {
		t.Fatalf("OwnPage Total = %d, want 2", page.Total)
	}
}

func TestOwnPagePreservesAllActiveFiltersInTotal(t *testing.T) {
	var idx Index
	idx.Replace("m1", []Item{
		ownScopeItem("m1", "todo-match", func(it *Item) {
			it.State = "working"
			it.Provider = "codex"
			it.PaneSource = "terminal"
			it.BackgroundWaiting = true
			it.Fold = &Fold{Todo: "todo_1"}
		}),
		ownScopeItem("m1", "just-finished", func(it *Item) {
			it.State = "idle"
			it.Provider = "gemini"
			it.PaneSource = "feishu"
			it.JustFinished = true
		}),
		ownScopeItem("m1", "hidden-row", func(it *Item) {
			it.State = "idle"
			it.HiddenByDirectory = true
		}),
	})
	idx.Replace("m2", []Item{
		ownScopeItem("m2", "agent-unread", func(it *Item) {
			it.State = "unread"
			it.Provider = "claude"
			it.PaneSource = "desktop"
			it.AgentIntroduced = true
			it.Fold = &Fold{BackgroundUnread: true}
		}),
	})
	idx.Replace("m3", []Item{
		ownScopeItem("m3", "foreign-todo", func(it *Item) {
			it.State = "working"
			it.Provider = "codex"
			it.PaneSource = "terminal"
			it.BackgroundWaiting = true
			it.Fold = &Fold{Todo: "todo_1"}
		}),
	})

	own := []string{"m1", "m2"}
	cases := []struct {
		name string
		opts Options
		want int
	}{
		{"todo", Options{Todo: "todo_1"}, 1},
		{"waiting", Options{Waiting: "1"}, 1},
		{"just_finished", Options{JustFinished: "1"}, 1},
		{"agent_introduced", Options{AgentIntroduced: "1"}, 1},
		{"background_unread", Options{BackgroundUnread: "1"}, 1},
		{"exclude_pane_source", Options{ExcludePaneSource: "terminal"}, 2},
		{"include_hidden", Options{IncludeHidden: true}, 4},
		{"providers_or", Options{Providers: []string{"codex", "gemini"}}, 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rawPage, err := idx.Query(tc.opts)
			if err != nil {
				t.Fatalf("Query(%s): %v", tc.name, err)
			}
			page, err := OwnPage(&idx, tc.opts, own, rawPage)
			if err != nil {
				t.Fatalf("OwnPage(%s): %v", tc.name, err)
			}
			if len(page.Sessions) != tc.want {
				t.Fatalf("len(page.Sessions) = %d, want %d", len(page.Sessions), tc.want)
			}
			if page.Total != tc.want {
				t.Fatalf("OwnPage(%s) Total = %d, want %d", tc.name, page.Total, tc.want)
			}
		})
	}
}

func TestOwnCountsAggregatesAllCountFields(t *testing.T) {
	var idx Index
	idx.Replace("m1", []Item{
		ownScopeItem("m1", "s1", func(it *Item) {
			it.State = "working"
			it.PaneSource = "terminal"
			it.BackgroundWaiting = true
			it.Fold = &Fold{Todo: "todo_a"}
		}),
		ownScopeItem("m1", "s2", func(it *Item) {
			it.State = "idle"
			it.PaneSource = "feishu"
			it.JustFinished = true
		}),
	})
	idx.Replace("m2", []Item{
		ownScopeItem("m2", "s3", func(it *Item) {
			it.State = "unread"
			it.PaneSource = "terminal"
			it.AgentIntroduced = true
			it.Fold = &Fold{Todo: "todo_a", BackgroundUnread: true}
		}),
	})
	idx.Replace("m3", []Item{
		ownScopeItem("m3", "foreign", func(it *Item) {
			it.State = "unread"
			it.PaneSource = "desktop"
			it.BackgroundWaiting = true
			it.JustFinished = true
			it.AgentIntroduced = true
			it.Fold = &Fold{Todo: "todo_foreign", BackgroundUnread: true}
		}),
	})

	got, err := OwnCounts(&idx, Options{}, []string{"m1", "m2"})
	if err != nil {
		t.Fatalf("OwnCounts: %v", err)
	}
	if got.Total != 3 {
		t.Fatalf("Total = %d, want 3", got.Total)
	}
	wantPane := map[string]int{"terminal": 2, "feishu": 1}
	if !reflect.DeepEqual(got.PaneSource, wantPane) {
		t.Fatalf("PaneSource = %v, want %v", got.PaneSource, wantPane)
	}
	wantTodo := map[string]int{"todo_a": 2, "": 1}
	if !reflect.DeepEqual(got.Todo, wantTodo) {
		t.Fatalf("Todo = %v, want %v", got.Todo, wantTodo)
	}
	if got.BackgroundWaiting != 1 {
		t.Fatalf("BackgroundWaiting = %d, want 1", got.BackgroundWaiting)
	}
	if got.JustFinished != 1 {
		t.Fatalf("JustFinished = %d, want 1", got.JustFinished)
	}
	if got.BackgroundUnread != 1 {
		t.Fatalf("BackgroundUnread = %d, want 1", got.BackgroundUnread)
	}
	if got.AgentIntroducedUnread != 1 {
		t.Fatalf("AgentIntroducedUnread = %d, want 1", got.AgentIntroducedUnread)
	}
}
