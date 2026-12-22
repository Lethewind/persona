package uiplacementsadapt_test

import (
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/uiplacements"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/domainkit/outcome"
	"github.com/nwverse/persona/server/internal/timelinewire"
)

// TestTimelineClassIDsMatchConfigurableTimelineWire keeps the placement write vocabulary exactly aligned with the
// timeline projection contract. protected and unknown are deliberately absent and must remain rejected by parsing.
func TestTimelineClassIDsMatchConfigurableTimelineWire(t *testing.T) {
	want := make([]assistantwire.UIPlacementTimelineClassID, 0, len(timelinewire.TimelineEntryClasses))
	for _, class := range timelinewire.TimelineEntryClasses {
		if class == timelinewire.TimelineEntryClassProtected || class == timelinewire.TimelineEntryClassUnknown {
			continue
		}
		want = append(want, assistantwire.UIPlacementTimelineClassID(class))
	}
	if !slices.Equal(assistantwire.UIPlacementTimelineClassIDs, want) {
		t.Fatalf("placement classes drift from timeline classes:\n got %v\nwant %v", assistantwire.UIPlacementTimelineClassIDs, want)
	}
	for _, class := range want {
		if _, failure := outcome.Unpack(uiplacements.ParseTimelineClass(string(class))); failure != nil {
			t.Fatalf("registered class %s rejected by the domain: %v", class, failure)
		}
	}
	for _, class := range []timelinewire.TimelineEntryClass{
		timelinewire.TimelineEntryClassProtected, timelinewire.TimelineEntryClassUnknown, "future_unregistered",
	} {
		if _, failure := outcome.Unpack(uiplacements.ParseTimelineClass(string(class))); failure == nil {
			t.Fatalf("hard-locked or unregistered class %q was accepted", class)
		}
	}
}
