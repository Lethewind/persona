package schedule

import (
	"strings"
	"testing"
	"time"
)

func TestRadarObservationsCarryOwnerTimeReasonAndLinks(t *testing.T) {
	at := time.Date(2030, 1, 2, 4, 0, 0, 0, time.UTC)
	failures := []RadarFailure{{TaskID: "routine", TodoID: "todo_review", Title: "Scheduled review",
		Owner: "conv_creator", Reason: "upstream_502", At: at, Count: 5}}
	todo := func(string) (RadarTodo, bool) {
		return RadarTodo{ID: "todo_review", Title: "Review the release", Origin: "conv_origin", Supervisor: "conv_lead"}, true
	}
	links := RadarLinks{
		Todo:         func(id string) string { return "https://hub.example/todos/" + id },
		Conversation: func(_, id string) string { return "https://hub.example/persona/" + id },
		Name:         func(id string) string { return "Platform direction" },
	}
	got := RadarObservations(failures, todo, links)
	if len(got) != 1 {
		t.Fatalf("%+v", got)
	}
	row := got[0]
	if row.Kind != "job" || row.State != "failed" || row.Title != "Review the release" ||
		row.Owner != "conv_lead" || row.Origin != "conv_origin" || !row.Since.Equal(at) {
		t.Fatalf("row=%+v", row)
	}
	for _, want := range []string{"upstream_502", "failed_at=2030-01-02T04:00:00Z", "Platform direction",
		"occurrences=5", "task=routine", "alert_id=failure:1893556800", "link=https://hub.example/todos/todo_review"} {
		if !strings.Contains(row.Reason, want) {
			t.Errorf("missing %q in %q", want, row.Reason)
		}
	}

	followed := at.Add(time.Hour)
	takenOver := func(id string) (RadarTodo, bool) {
		view, _ := todo(id)
		view.FollowedUpAt = &followed
		return view, true
	}
	if got := RadarObservations(failures, takenOver, links); len(got) != 0 {
		t.Fatalf("manual takeover must clear: %+v", got)
	}

	terminal := func(id string) (RadarTodo, bool) {
		view, _ := todo(id)
		view.Done = true // completed or cancelled; the assistant maps both to Done
		return view, true
	}
	if got := RadarObservations(failures, terminal, links); len(got) != 0 {
		t.Fatalf("terminal linked to-do must clear: %+v", got)
	}
}
