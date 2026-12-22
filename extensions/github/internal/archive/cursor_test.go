package archive

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestLegacyCursorQueuesEachStateRecheckOnce(t *testing.T) {
	raw := []byte(`{"since":"2026-11-02T10:00:00Z","threads":{
		"example-org/example-repo#12":"2026-11-02T10:00:00Z",
		"example-org/example-repo#7":"2026-11-01T09:00:00Z"}}`)
	var cur ArchiveCursor
	if err := json.Unmarshal(raw, &cur); err != nil {
		t.Fatal(err)
	}
	archiveRecheckQueue(&cur)
	want := []string{"example-org/example-repo#12", "example-org/example-repo#7"}
	if !cur.Rechecked || !reflect.DeepEqual(cur.Recheck, want) {
		t.Fatalf("queued %v, rechecked %v", cur.Recheck, cur.Rechecked)
	}
	archiveRecheckQueue(&cur)
	if !reflect.DeepEqual(cur.Recheck, want) {
		t.Fatalf("the second call duplicated the queue: %v", cur.Recheck)
	}
}
