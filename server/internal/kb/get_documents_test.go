package kb

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestGetDocumentsLimitsAndCache(t *testing.T) {
	st := goldenEngine(t, nil).Store
	for id, body := range map[string]string{"small": "content", "large": strings.Repeat("x", 600<<10), "unused": "other", "escaped": strings.Repeat("<", 190<<10)} {
		if err := st.PutItem(&Item{ID: id, Kind: KindDoc, Title: id, Content: body, Revision: 2}); err != nil {
			t.Fatal(err)
		}
	}
	p := assistantwire.KBGetParams{Kind: KindDoc, IDs: []assistantwire.KBDocID{"large", "large", "escaped", "missing", "small"}}
	hide := func(s bool, c string) bool { return DocSensitive(s, c) }
	before, full := st.itemMeta.reads.Load(), st.itemFullReads.Load()
	for range 2 {
		got, err := st.GetDocuments(t.Context(), p, hide)
		if err != nil {
			t.Fatal(err)
		}
		if row := got.Documents[0]; row.Body != "" || row.Title != "large" || row.Revision != 2 {
			t.Fatalf("metadata %+v", row)
		}
		if reads := st.itemMeta.reads.Load() - before; reads != 3 || st.itemFullReads.Load() != full {
			t.Fatalf("metadata misses=%d full=%d", reads, st.itemFullReads.Load()-full)
		}
	}
	p.IncludeBody = true
	got, err := st.GetDocuments(t.Context(), p, hide)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(got)
	if err != nil || len(raw) > documentBatchBytes {
		t.Fatalf("bytes %d %v", len(raw), err)
	}
	for i, status := range []string{"ok", "too_large", "too_large", "not_found", "ok"} {
		row := got.Documents[i]
		if row.Status != status || row.ID != p.IDs[i] || status != "ok" && (row.Body != "" || row.Title != "") {
			t.Fatalf("row %d status %s", i, row.Status)
		}
	}
	if got.Documents[4].Body != "content" {
		t.Fatal("missing final body")
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	_, err = st.GetDocuments(ctx, p, func(bool, string) bool { cancel(); return false })
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel: %v", err)
	}
}
