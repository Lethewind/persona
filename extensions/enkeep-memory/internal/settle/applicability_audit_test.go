package settle

import "testing"

func TestPlaceCoversOmittedSpace(t *testing.T) {
	alpha := Place{System: SystemPersona, Project: "garden-beds"}
	deep := Place{System: SystemPersona, Space: "shed", Project: "garden-beds", Task: "t1"}
	root := Place{System: SystemPersona}
	for _, c := range []struct {
		a, b Place
		want bool
	}{
		{alpha, alpha, true},
		{alpha, deep, true},
		{root, alpha, true},
		{alpha, root, false},
		{deep, alpha, false},
		{Place{System: SystemPersona, Project: "library-shelves"}, alpha, false},
		{Place{System: "other", Project: "garden-beds"}, alpha, false},
	} {
		if got := PlaceCovers(c.a, c.b); got != c.want {
			t.Errorf("PlaceCovers(%+v, %+v) = %v, want %v", c.a, c.b, got, c.want)
		}
	}
}

func TestPlaceSameLine(t *testing.T) {
	alpha := Place{System: SystemPersona, Project: "garden-beds"}
	root := Place{System: SystemPersona}
	if !PlaceSameLine(alpha, root) || !PlaceSameLine(root, alpha) || PlaceSameLine(alpha, Place{System: SystemPersona, Project: "library-shelves"}) {
		t.Fatal("same line")
	}
}

func TestApplicabilityLogDimension(t *testing.T) {
	for _, c := range []struct {
		ev   ApplicabilityLogEvent
		want CorrectionDimension
		ok   bool
	}{
		{ApplicabilityLogEvent{Dimension: "PLACE"}, CorrectionDimensionPlace, true},
		{ApplicabilityLogEvent{Dimension: "actor"}, CorrectionDimensionActor, true},
		{ApplicabilityLogEvent{Actor: ActorWorker}, CorrectionDimensionActor, true},
		{ApplicabilityLogEvent{}, CorrectionDimensionPlace, true},
		{ApplicabilityLogEvent{Dimension: "weather"}, "", false},
	} {
		got, ok := ApplicabilityLogDimension(c.ev)
		if got != c.want || ok != c.ok {
			t.Errorf("%+v: got %q %v, want %q %v", c.ev, got, ok, c.want, c.ok)
		}
	}
}

func TestApplicabilityLogRevoked(t *testing.T) {
	evs := []ApplicabilityLogEvent{
		{ID: "a", Type: ApplicabilityNotHere},
		{ID: "b", Type: ApplicabilityRevoke, Revokes: "a"},
		{ID: "c", Type: ApplicabilityRevoke, Revokes: "b"},
		{ID: "d", Type: ApplicabilityHereToo},
		{ID: "e", Type: " Revoke_Applicability ", Revokes: "d"},
	}
	got := ApplicabilityLogRevoked(evs)
	if got[0] || !got[1] || got[2] || !got[3] || got[4] || len(got) != 2 {
		t.Fatalf("revoked: %v", got)
	}
}
