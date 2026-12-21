package captures

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/infotag"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/captureswire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
)

// readerOnlyStore is the read plane alone: it answers Captures and the category reads, and deliberately has none of
// the captureswire.Writer methods (InsertCapture, CapturesToSort, SetCaptureResult). It embeds platform.Store only to
// satisfy Host.Store's broad return type; the read paths never call a platform method. It is the compile- and
// test-time guard for PR-C3: with the write/sort module off, Core's GET list and briefing lines must still work.
type readerOnlyStore struct {
	platform.Store
	caps []captureswire.Capture
	tags map[string][]db.InfoCategory
}

var (
	_ captureswire.Reader   = (*readerOnlyStore)(nil)
	_ infotag.CategoryStore = (*readerOnlyStore)(nil)
)

// Captures is the one capture-plane read the list and briefing use.
func (st *readerOnlyStore) Captures(_ context.Context, f captureswire.Filter) ([]captureswire.Capture, error) {
	var out []captureswire.Capture
	for _, c := range st.caps {
		if len(f.Statuses) > 0 && !slices.Contains(f.Statuses, c.Status) {
			continue
		}
		if !f.UpdatedSince.IsZero() && c.UpdatedAt.Before(f.UpdatedSince) {
			continue
		}
		out = append(out, c)
	}
	return out, nil
}

// InfoCategories is the category read the sensitivity projection uses.
func (st *readerOnlyStore) InfoCategories(_ context.Context, kind string, refs []string) (map[string][]db.InfoCategory, error) {
	out := map[string][]db.InfoCategory{}
	for _, ref := range refs {
		if tags, ok := st.tags[ref]; ok && kind == db.InfoCategoryCapture {
			out[ref] = tags
		}
	}
	return out, nil
}

// The CategoryStore write methods are not part of the read plane; they exist only because the interface bundles them,
// and no read path may reach them.
func (st *readerOnlyStore) AddInfoCategories(context.Context, string, string, []string, string, string) error {
	panic("the reader-only store never writes categories")
}

func (st *readerOnlyStore) RemoveInfoCategories(context.Context, string, string, []string) error {
	panic("the reader-only store never removes categories")
}

// readerOnlyHost is a Host over the reader-only store: full-access for the GET handler, the manager's category
// normalizer and one registered track for the briefing's track title.
type readerOnlyHost struct {
	sortHost
	st *readerOnlyStore
}

func (h readerOnlyHost) Store() platform.Store { return h.st }

func (h readerOnlyHost) UserOnly(http.ResponseWriter, *http.Request) bool { return true }

func (h readerOnlyHost) Track(_ context.Context, slug string) (Track, bool) {
	if slug != "qa-plain" {
		return nil, false
	}
	return titledTrack{slugTrack{slug: slug}, "QA plain"}, true
}

// The guard fake really is writer-free: it satisfies captureswire.Reader but not captureswire.Writer, so the tests
// below inject the read plane with zero write implementation.
func TestReaderOnlyStoreHasNoWriter(t *testing.T) {
	st := &readerOnlyStore{}
	if _, ok := any(st).(captureswire.Writer); ok {
		t.Fatal("readerOnlyStore must not implement captureswire.Writer")
	}
	var r captureswire.Reader = st
	if r == nil {
		t.Fatal("readerOnlyStore must implement captureswire.Reader")
	}
}

// GET /api/v1/assistant/captures projects every row from the reader alone: a tagged plain capture, a category-bearing
// sensitive one and an untagged one all come back with their categories and tagged flags, without any writer method.
func TestReaderOnlyListProjection(t *testing.T) {
	now := time.Now()
	st := &readerOnlyStore{caps: []captureswire.Capture{
		{ID: "cap_plain", Status: assistantwire.CaptureSorted, Text: "Reading list", UpdatedAt: now,
			Sort: []byte(`{"title":"Reading list"}`)},
		{ID: "cap_money", Status: assistantwire.CaptureFiled, Text: "Budget", UpdatedAt: now,
			FiledTo: []byte(`{"kind":"space_file","track":"qa-plain","ref":"inbox/budget.md"}`)},
		{ID: "cap_untagged", Status: assistantwire.CaptureNew, Text: "Untagged", UpdatedAt: now},
	}, tags: map[string][]db.InfoCategory{
		"cap_plain": {{Category: infotag.NoneTagged}},
		"cap_money": {{Category: "finance"}},
	}}
	s := New(readerOnlyHost{st: st})

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/assistant/captures", nil)
	s.captureList(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("GET list with a reader-only store: %d %s", rec.Code, rec.Body.String())
	}
	var list assistantwire.Captures
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatalf("decode list: %v", err)
	}
	if len(list.Captures) != 3 {
		t.Fatalf("list length = %d, want 3: %s", len(list.Captures), rec.Body.String())
	}
	byID := map[string]assistantwire.Capture{}
	for _, c := range list.Captures {
		byID[string(c.ID)] = c
	}
	plain := byID["cap_plain"]
	if !plain.Tagged || len(plain.Categories) != 0 {
		t.Errorf("plain tagged capture: tagged=%v categories=%v, want tagged with empty categories", plain.Tagged, plain.Categories)
	}
	if plain.Sort == nil || plain.Sort.Title != "Reading list" {
		t.Errorf("plain capture sort projection = %+v", plain.Sort)
	}
	money := byID["cap_money"]
	if !money.Tagged || !slices.Equal(money.Categories, []string{"finance"}) {
		t.Errorf("category capture: tagged=%v categories=%v, want [finance]", money.Tagged, money.Categories)
	}
	if money.FiledTo == nil || money.FiledTo.Ref != "inbox/budget.md" {
		t.Errorf("category capture filed_to projection = %+v", money.FiledTo)
	}
	untagged := byID["cap_untagged"]
	if untagged.Tagged || untagged.Categories == nil || len(untagged.Categories) != 0 {
		t.Errorf("untagged capture: tagged=%v categories=%v, want false and []", untagged.Tagged, untagged.Categories)
	}
}

// BriefLines read from the reader alone and keeps the sensitivity redaction byte-for-byte: a category-bearing or an
// untagged filed capture is only counted as "1 capture", never named; a tagged plain one is named by track and title.
func TestReaderOnlyBriefLinesRedaction(t *testing.T) {
	ctx := context.Background()
	since := time.Now().Add(-time.Hour)
	filed := func(id, title string) captureswire.Capture {
		return captureswire.Capture{ID: captureswire.CaptureID(id), Status: assistantwire.CaptureFiled, UpdatedAt: time.Now(),
			Sort:    []byte(`{"title":"` + title + `"}`),
			FiledTo: []byte(`{"kind":"space_file","track":"qa-plain","ref":"inbox/x.md"}`)}
	}

	t.Run("category capture is one capture", func(t *testing.T) {
		st := &readerOnlyStore{caps: []captureswire.Capture{filed("cap_money", "Budget")},
			tags: map[string][]db.InfoCategory{"cap_money": {{Category: "finance"}}}}
		lines := New(readerOnlyHost{st: st}).BriefLines(ctx, i18n.En, since)
		want := []string{"1 capture"}
		if !slices.Equal(lines, want) {
			t.Fatalf("category brief lines = %q, want %q", lines, want)
		}
	})

	t.Run("untagged capture is one capture", func(t *testing.T) {
		st := &readerOnlyStore{caps: []captureswire.Capture{filed("cap_untagged", "Mystery")}}
		lines := New(readerOnlyHost{st: st}).BriefLines(ctx, i18n.En, since)
		want := []string{"1 capture"}
		if !slices.Equal(lines, want) {
			t.Fatalf("untagged brief lines = %q, want %q", lines, want)
		}
	})

	t.Run("plain capture is named and sensitive ones counted", func(t *testing.T) {
		st := &readerOnlyStore{caps: []captureswire.Capture{
			filed("cap_plain", "Reading list"),
			filed("cap_money", "Budget"),
			filed("cap_untagged", "Mystery"),
		}, tags: map[string][]db.InfoCategory{
			"cap_plain": {{Category: infotag.NoneTagged}},
			"cap_money": {{Category: "finance"}},
		}}
		lines := New(readerOnlyHost{st: st}).BriefLines(ctx, i18n.En, since)
		want := []string{
			i18n.T(i18n.En, "assistant-captures.filed", i18n.Args{"track": "QA plain", "title": "Reading list"}),
			i18n.T(i18n.En, "assistant-captures.count", i18n.Args{"count": 2}),
		}
		if !slices.Equal(lines, want) {
			t.Fatalf("mixed brief lines = %q, want %q", lines, want)
		}
	})
}
