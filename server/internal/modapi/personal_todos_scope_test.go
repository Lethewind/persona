package modapi

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestPersonalTodoVisibilityClosedSet(t *testing.T) {
	// The assistant adapter maps its private verdict set through an explicit switch; this pins the
	// contract values the switch targets so a renumber cannot silently change the wire meaning.
	if PersonalTodoShown != 0 || PersonalTodoUntold != 1 || PersonalTodoHidden != 2 {
		t.Fatalf("visibility values changed: shown=%d untold=%d hidden=%d",
			PersonalTodoShown, PersonalTodoUntold, PersonalTodoHidden)
	}
}

func TestPersonalTodoExtensionScopeMarker(t *testing.T) {
	if PersonalTodoExtensionScope(context.Background()) {
		t.Fatal("plain context must not be extension-scoped")
	}
	ctx := WithPersonalTodoExtensionScope(context.Background())
	if !PersonalTodoExtensionScope(ctx) {
		t.Fatal("marked context must be extension-scoped")
	}
	if !PersonalTodoExtensionScope(WithPersonalTodoExtensionScope(ctx)) {
		t.Fatal("double marking must stay scoped")
	}
}

func TestPersonalTodoIDs(t *testing.T) {
	got := PersonalTodoIDs([]PersonalTodo{{ID: "a"}, {ID: "b"}, {ID: "c"}})
	if want := []string{"a", "b", "c"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("ids = %v, want %v", got, want)
	}
	if got := PersonalTodoIDs(nil); len(got) != 0 {
		t.Fatalf("nil items gave %v", got)
	}
}

func TestPersonalTodoHandoffRef(t *testing.T) {
	ref, ok := NewPersonalTodoHandoffRef("server", "h0")
	if !ok {
		t.Fatal("a complete ref must build")
	}
	if ref.MachineID() != "server" || ref.SessionID() != "h0" || ref.String() != "server/h0" {
		t.Fatalf("ref = %+v, want server/h0", ref)
	}
	for _, pair := range [][2]string{{"", "h0"}, {"server", ""}, {"", ""}} {
		if _, ok := NewPersonalTodoHandoffRef(pair[0], pair[1]); ok {
			t.Fatalf("empty half %q/%q must not build a ref", pair[0], pair[1])
		}
	}
	// The typed value is comparable and keys maps, and two same halves compare equal.
	other, _ := NewPersonalTodoHandoffRef("server", "h0")
	set := map[PersonalTodoHandoffRef]bool{ref: true}
	if !set[other] || ref != other {
		t.Fatal("equal refs must share a map key")
	}
}

func TestFilterPersonalTodosForExtension(t *testing.T) {
	item := func(id string) PersonalTodo { return PersonalTodo{ID: PersonalTodoID(id), Title: id} }

	t.Run("keeps only shown and omits hidden", func(t *testing.T) {
		verdicts := map[string]PersonalTodoVisibility{
			"shown":  PersonalTodoShown,
			"hidden": PersonalTodoHidden,
		}
		got, err := FilterPersonalTodosForExtension(
			[]PersonalTodo{item("shown"), item("hidden")}, verdicts, nil)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(got) != 1 || got[0].ID != "shown" {
			t.Fatalf("got %v, want only the shown item", got)
		}
	})

	t.Run("untold fails closed", func(t *testing.T) {
		verdicts := map[string]PersonalTodoVisibility{
			"shown":  PersonalTodoShown,
			"untold": PersonalTodoUntold,
		}
		got, err := FilterPersonalTodosForExtension(
			[]PersonalTodo{item("shown"), item("untold")}, verdicts, nil)
		if !errors.Is(err, ErrPersonalTodoUnavailable) {
			t.Fatalf("err=%v, want ErrPersonalTodoUnavailable for todoUntold", err)
		}
		if got != nil {
			t.Fatalf("got items %v, want nil on fail-closed verdict", got)
		}
	})

	t.Run("undecided id fails closed", func(t *testing.T) {
		verdicts := map[string]PersonalTodoVisibility{"shown": PersonalTodoShown}
		_, err := FilterPersonalTodosForExtension(
			[]PersonalTodo{item("shown"), item("missing")}, verdicts, nil)
		if !errors.Is(err, ErrPersonalTodoUnavailable) {
			t.Fatalf("err=%v, want ErrPersonalTodoUnavailable for an undecided id", err)
		}
	})

	t.Run("unknown visibility fails closed", func(t *testing.T) {
		verdicts := map[string]PersonalTodoVisibility{"weird": PersonalTodoVisibility(99)}
		_, err := FilterPersonalTodosForExtension([]PersonalTodo{item("weird")}, verdicts, nil)
		if !errors.Is(err, ErrPersonalTodoUnavailable) {
			t.Fatalf("err=%v, want ErrPersonalTodoUnavailable for an unknown verdict", err)
		}
	})

	t.Run("store error fails closed and preserves the cause", func(t *testing.T) {
		storeErr := errors.New("this store cannot tell the conversations of a to-do's history")
		got, err := FilterPersonalTodosForExtension(
			[]PersonalTodo{item("shown")},
			map[string]PersonalTodoVisibility{"shown": PersonalTodoShown},
			storeErr,
		)
		if !errors.Is(err, ErrPersonalTodoUnavailable) {
			t.Fatalf("err=%v, want wrapped ErrPersonalTodoUnavailable", err)
		}
		if !errors.Is(err, storeErr) {
			t.Fatalf("err=%v, want the underlying store error preserved", err)
		}
		if got != nil {
			t.Fatalf("got items %v, want nil on fail-closed store error", got)
		}
	})

	t.Run("all shown keeps every item", func(t *testing.T) {
		all := []PersonalTodo{item("a"), item("b"), item("c")}
		verdicts := map[string]PersonalTodoVisibility{
			"a": PersonalTodoShown, "b": PersonalTodoShown, "c": PersonalTodoShown,
		}
		got, err := FilterPersonalTodosForExtension(all, verdicts, nil)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(got) != len(all) {
			t.Fatalf("got %d items, want %d", len(got), len(all))
		}
	})

	t.Run("schedule-only rows skip verdict and are omitted", func(t *testing.T) {
		// P2: the list route drops ScheduleOnly rows anyway. An untold ScheduleOnly row must not
		// turn the whole extension collection into 503, and it must never be returned.
		rows := []PersonalTodo{
			item("shown"),
			{ID: "schedule", ScheduleOnly: true},
		}
		verdicts := map[string]PersonalTodoVisibility{"shown": PersonalTodoShown}
		got, err := FilterPersonalTodosForExtension(rows, verdicts, nil)
		if err != nil {
			t.Fatalf("schedule-only untold row must not fail the read: %v", err)
		}
		if len(got) != 1 || got[0].ID != "shown" {
			t.Fatalf("got %v, want only the shown non-schedule item", got)
		}
	})

	t.Run("empty list is empty without verdicts", func(t *testing.T) {
		got, err := FilterPersonalTodosForExtension(nil, nil, nil)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(got) != 0 {
			t.Fatalf("got %d items, want 0", len(got))
		}
	})
}

func TestFilterLinkedTasksForExtension(t *testing.T) {
	task := func(id, title string) PersonalTodoLinkedTask {
		return PersonalTodoLinkedTask{ID: assistantwire.TaskID(id), Title: assistantwire.TaskTitle(title)}
	}

	t.Run("keeps shown and drops hidden", func(t *testing.T) {
		tasks := []PersonalTodoLinkedTask{task("t1", "Visible"), task("t2", "Hidden")}
		verdicts := map[string]PersonalTodoVisibility{
			"t1": PersonalTodoShown, "t2": PersonalTodoHidden,
		}
		got, err := FilterLinkedTasksForExtension(tasks, verdicts, nil)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(got) != 1 || string(got[0].ID) != "t1" {
			t.Fatalf("got %+v, want only t1", got)
		}
	})

	t.Run("untold fails closed", func(t *testing.T) {
		tasks := []PersonalTodoLinkedTask{task("t1", "Visible"), task("t2", "Untold")}
		_, err := FilterLinkedTasksForExtension(tasks, map[string]PersonalTodoVisibility{
			"t1": PersonalTodoShown, "t2": PersonalTodoUntold,
		}, nil)
		if !errors.Is(err, ErrPersonalTodoUnavailable) {
			t.Fatalf("err=%v, want ErrPersonalTodoUnavailable", err)
		}
	})

	t.Run("missing verdict fails closed", func(t *testing.T) {
		_, err := FilterLinkedTasksForExtension([]PersonalTodoLinkedTask{task("t9", "No verdict")}, nil, nil)
		if !errors.Is(err, ErrPersonalTodoUnavailable) {
			t.Fatalf("err=%v, want ErrPersonalTodoUnavailable", err)
		}
	})

	t.Run("store error fails closed", func(t *testing.T) {
		storeErr := errors.New("feed unreadable")
		_, err := FilterLinkedTasksForExtension(
			[]PersonalTodoLinkedTask{task("t1", "Visible")},
			map[string]PersonalTodoVisibility{"t1": PersonalTodoShown}, storeErr)
		if !errors.Is(err, ErrPersonalTodoUnavailable) || !errors.Is(err, storeErr) {
			t.Fatalf("err=%v, want wrapped unavailable and store cause", err)
		}
	})
}

func TestFilterPersonalTodoHandoffs(t *testing.T) {
	handoff := func(machine, sid, title string) PersonalTodoHandoff {
		return PersonalTodoHandoff{
			SessionRef: assistantwire.SessionRef{MachineID: machine, SessionID: sid},
			Kind:       PersonalTodoHandoffConversation,
			Title:      title,
		}
	}
	hiddenTitle, visibleTitle := "Health chart handoff", "Passport office"
	handoffs := []PersonalTodoHandoff{
		handoff("server", "h0", hiddenTitle),
		handoff("server", "conv1", visibleTitle),
		handoff("studio", "ghost", "Never listed"),
		handoff("", "main", "No machine"),
	}
	conv1, _ := NewPersonalTodoHandoffRef("server", "conv1")
	visible := map[PersonalTodoHandoffRef]bool{conv1: true}

	got := FilterPersonalTodoHandoffs(handoffs, visible)
	if len(got) != 1 {
		t.Fatalf("got %d handoffs %+v, want only the proven-visible conv1", len(got), got)
	}
	if got[0].Title != visibleTitle || got[0].SessionID != "conv1" {
		t.Fatalf("kept handoff = %+v, want conv1 %q", got[0], visibleTitle)
	}
	for _, h := range got {
		if h.Title == hiddenTitle || h.SessionID == "h0" || h.SessionID == "ghost" {
			t.Fatalf("hidden/undecidable handoff leaked: %+v", h)
		}
	}

	if got := FilterPersonalTodoHandoffs(handoffs, nil); len(got) != 0 {
		t.Fatalf("no visible proof must strip every handoff, got %+v", got)
	}
}

// TestPersonalTodoHandoffsUseMachineSessionIdentity pins the P1 fix: a session id is unique only on
// one computer, so the visibility map is keyed by the machine/session composite. A visible session
// "shared" on server must not prove the same-named hidden session on box visible.
func TestPersonalTodoHandoffsUseMachineSessionIdentity(t *testing.T) {
	handoff := func(machine, sid, title string) PersonalTodoHandoff {
		return PersonalTodoHandoff{
			SessionRef: assistantwire.SessionRef{MachineID: machine, SessionID: sid},
			Kind:       PersonalTodoHandoffConversation, Title: title,
		}
	}
	items := []PersonalTodo{{Handoffs: []PersonalTodoHandoff{
		handoff("server", "shared", "Server visible chat"),
		handoff("box", "shared", "Box hidden health chat"),
		handoff("box", "unknown", "Box undecidable chat"),
		handoff("", "main", "No machine identity"),
	}}}

	refs := PersonalTodoHandoffRefs(items)
	wantRefs := map[PersonalTodoHandoffRef]bool{}
	for _, pair := range [][2]string{{"server", "shared"}, {"box", "shared"}, {"box", "unknown"}} {
		r, _ := NewPersonalTodoHandoffRef(pair[0], pair[1])
		wantRefs[r] = true
	}
	if len(refs) != len(wantRefs) {
		t.Fatalf("refs=%v, want typed composite refs %v", refs, wantRefs)
	}
	for _, key := range refs {
		if !wantRefs[key] {
			t.Fatalf("unexpected ref %+v in %v", key, refs)
		}
	}

	// box/shared is known hidden (true); box/unknown is undecidable (false); server/shared is absent
	// and therefore proven visible. The typed ref can never be confused with a bare "shared" key.
	blocked := map[PersonalTodoHandoffRef]bool{}
	for _, pair := range []struct {
		machine, session string
		hidden           bool
	}{{"box", "shared", true}, {"box", "unknown", false}} {
		r, _ := NewPersonalTodoHandoffRef(pair.machine, pair.session)
		blocked[r] = pair.hidden
	}
	visible := VisiblePersonalTodoHandoffRefs(items, blocked)
	kept := FilterPersonalTodoHandoffs(items[0].Handoffs, visible)
	if len(kept) != 1 {
		t.Fatalf("kept %d handoffs %+v, want only server/shared", len(kept), kept)
	}
	if kept[0].MachineID != "server" || kept[0].SessionID != "shared" {
		t.Fatalf("kept handoff = %+v, want server/shared", kept[0])
	}
}

// TestFilterExtensionListComposition pins the end-to-end extension boundary the assistant port
// applies in one pass: hidden parents vanish, hidden linked tasks are dropped, untold linked tasks
// fail closed, and hand-off receipts to hidden/undecidable conversations are stripped.
func TestFilterExtensionListComposition(t *testing.T) {
	task := func(id string) PersonalTodoLinkedTask {
		return PersonalTodoLinkedTask{ID: assistantwire.TaskID(id), Title: assistantwire.TaskTitle("task-" + id)}
	}
	handoff := func(sid, title string) PersonalTodoHandoff {
		return PersonalTodoHandoff{
			SessionRef: assistantwire.SessionRef{MachineID: "server", SessionID: sid},
			Kind:       PersonalTodoHandoffConversation, Title: title,
		}
	}
	items := []PersonalTodo{
		{
			ID: "visible", Title: "Visible note",
			LinkedTasks: []PersonalTodoLinkedTask{task("t-show"), task("t-hide")},
			Handoffs: []PersonalTodoHandoff{
				handoff("conv1", "Open chat"), handoff("h0", "Health chat"), handoff("ghost", "Unknown space"),
			},
		},
		{ID: "hidden", Title: "Hidden note", LinkedTasks: []PersonalTodoLinkedTask{task("t-hidden-parent")}},
	}
	verdicts := map[string]PersonalTodoVisibility{
		"visible": PersonalTodoShown, "hidden": PersonalTodoHidden,
		"t-show": PersonalTodoShown, "t-hide": PersonalTodoHidden,
		"t-hidden-parent": PersonalTodoHidden,
	}
	// h0 is known hidden (true); ghost is undecidable (false) and must be blocked by key presence;
	// conv1 is absent -> proven visible. Keys are the typed machine/session composite.
	blocked := map[PersonalTodoHandoffRef]bool{}
	for _, pair := range []struct {
		sid    string
		hidden bool
	}{{"h0", true}, {"ghost", false}} {
		r, _ := NewPersonalTodoHandoffRef("server", pair.sid)
		blocked[r] = pair.hidden
	}

	got, err := FilterExtensionList(items, verdicts, nil, blocked)
	if err != nil {
		t.Fatalf("FilterExtensionList: %v", err)
	}
	if len(got) != 1 || got[0].ID != "visible" {
		t.Fatalf("got %+v, want only the visible parent", got)
	}
	if len(got[0].LinkedTasks) != 1 || string(got[0].LinkedTasks[0].ID) != "t-show" {
		t.Fatalf("linked tasks = %+v, want only t-show", got[0].LinkedTasks)
	}
	if len(got[0].Handoffs) != 1 || got[0].Handoffs[0].SessionID != "conv1" {
		t.Fatalf("handoffs = %+v, want only conv1 (hidden and undecidable targets stripped)", got[0].Handoffs)
	}
}

func TestFilterExtensionListLinkedUntoldFailsClosed(t *testing.T) {
	items := []PersonalTodo{{
		ID:          "visible",
		LinkedTasks: []PersonalTodoLinkedTask{{ID: assistantwire.TaskID("t-untold"), Title: "Unlisted"}},
	}}
	verdicts := map[string]PersonalTodoVisibility{"visible": PersonalTodoShown, "t-untold": PersonalTodoUntold}
	got, err := FilterExtensionList(items, verdicts, nil, nil)
	if !errors.Is(err, ErrPersonalTodoUnavailable) {
		t.Fatalf("err=%v, want ErrPersonalTodoUnavailable for an untold linked task", err)
	}
	if got != nil {
		t.Fatalf("got %v, want nil on fail-closed", got)
	}
}

func TestPersonalTodoVerdictIDsSkipsScheduleOnlyAssociations(t *testing.T) {
	items := []PersonalTodo{
		{ID: "real", LinkedTasks: []PersonalTodoLinkedTask{{ID: assistantwire.TaskID("t1")}}},
		{ID: "sched", ScheduleOnly: true, LinkedTasks: []PersonalTodoLinkedTask{{ID: assistantwire.TaskID("t2")}}},
	}
	got := PersonalTodoVerdictIDs(items)
	if want := []string{"real", "t1"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("ids = %v, want %v (ScheduleOnly row and its tasks excluded)", got, want)
	}
}

func TestPersonalTodoLinkedTaskIDSet(t *testing.T) {
	got := PersonalTodoLinkedTaskIDSet(map[string][]string{"a": {"t1", "t2"}, "b": {"t2", "t3"}})
	want := map[string]bool{"t1": true, "t2": true, "t3": true}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("set = %v, want %v", got, want)
	}
}

func TestTodoDateInputRawJSON(t *testing.T) {
	var omitted TodoDateInput
	if raw := omitted.RawJSON(); raw != nil {
		t.Fatalf("omitted RawJSON = %v, want nil", raw)
	}
	var supplied TodoDateInput
	if err := supplied.UnmarshalJSON([]byte(`null`)); err != nil {
		t.Fatal(err)
	}
	if raw := string(supplied.RawJSON()); raw != "null" {
		t.Fatalf("null input RawJSON = %q, want null", raw)
	}
}

func TestPersonalTodoCompletionDoneFlag(t *testing.T) {
	if got := PersonalTodoComplete.DoneFlag(); got == nil || !*got {
		t.Fatalf("Complete flag = %v, want pointer to true", got)
	}
	if got := PersonalTodoReopen.DoneFlag(); got == nil || *got {
		t.Fatalf("Reopen flag = %v, want pointer to false", got)
	}
	if got := PersonalTodoCompletionUnchanged.DoneFlag(); got != nil {
		t.Fatalf("Unchanged flag = %v, want nil", got)
	}
}
