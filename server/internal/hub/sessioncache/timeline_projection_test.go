package sessioncache

import (
	"encoding/json"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/timelinewire"
)

func TestTimelinePageJSONRoundTripAndLegacyOmission(t *testing.T) {
	at := time.Date(2026, 12, 22, 8, 0, 0, 0, time.UTC)
	entry := timelinewire.Meta("transcript:round:u10", timelinewire.TimelineEntryClassPatrolFollowup,
		timelinewire.TimelineAnchor{SourceKind: timelinewire.TimelineSourceKindTranscript, Seq: 10, ThroughSeq: 12, At: at},
		timelinewire.SafetyFacts{})
	raw, err := json.Marshal(Page{timelineEntries: []timelinewire.TimelineEntryMeta{entry}})
	if err != nil {
		t.Fatal(err)
	}
	var decoded Page
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if len(decoded.timelineEntries) != 1 || decoded.timelineEntries[0].ID != entry.ID ||
		decoded.timelineEntries[0].Anchor.ThroughSeq != 12 {
		t.Fatalf("decoded entries = %+v", decoded.timelineEntries)
	}
	legacy, err := json.Marshal(Page{})
	if err != nil {
		t.Fatal(err)
	}
	if string(legacy) == "" || strings.Contains(string(legacy), "timeline_entries") {
		t.Fatalf("legacy page gained timeline field: %s", legacy)
	}
}

func TestTimelineQueriesAreNeverCachedOrMixedWithLegacyShapes(t *testing.T) {
	for _, values := range []url.Values{
		{timelinewire.MetaQuery: {"1"}},
		{timelinewire.FoldClassesQuery: {"patrol_followup"}},
		{timelinewire.MetaQuery: {"1"}, timelinewire.FoldClassesQuery: {"patrol_followup"}},
	} {
		q := QueryFrom(values)
		if q.cacheable() {
			t.Errorf("timeline query cacheable: %+v", values)
		}
		if q.Kind() != "timeline" {
			t.Errorf("Kind = %q, want timeline", q.Kind())
		}
	}
	if !(Query{}).cacheable() {
		t.Fatal("ordinary query became noncacheable")
	}
}
