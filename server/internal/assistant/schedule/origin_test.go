package schedule

import "testing"

func TestOriginSessionsGroupsByRef(t *testing.T) {
	runs := []ScheduleRun{
		{RefID: "t1", OriginSessionID: "lead"},
		{RefID: "t1", OriginSessionID: "lead"},
		{RefID: "t2", OriginSessionID: "fresh-9"},
		{RefID: "t3"},
	}
	got := OriginSessions(runs)
	if len(got["t1"]) != 2 || got["t1"][0] != "lead" {
		t.Fatalf("t1 origins = %v", got["t1"])
	}
	if len(got["t2"]) != 1 || got["t2"][0] != "fresh-9" {
		t.Fatalf("t2 origins = %v", got["t2"])
	}
	if _, ok := got["t3"]; ok {
		t.Fatalf("empty origin must be omitted: %v", got["t3"])
	}
}
