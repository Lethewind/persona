package captures

import (
	"context"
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

// briefStore keeps captures and their categories, as the store does for the briefing's reads.
type briefStore struct {
	platform.Store
	caps []captureswire.Capture
	tags map[string][]db.InfoCategory
}

func (st *briefStore) InsertCapture(context.Context, captureswire.Capture) (captureswire.Capture, bool, error) {
	panic("not read by the briefing")
}

func (st *briefStore) Captures(_ context.Context, f captureswire.Filter) ([]captureswire.Capture, error) {
	var out []captureswire.Capture
	for _, c := range st.caps {
		if slices.Contains(f.Statuses, c.Status) && !c.UpdatedAt.Before(f.UpdatedSince) {
			out = append(out, c)
		}
	}
	return out, nil
}

func (st *briefStore) CapturesToSort(context.Context, int, int) ([]captureswire.Capture, error) {
	panic("not read by the briefing")
}

func (st *briefStore) SetCaptureResult(context.Context, captureswire.CaptureID, assistantwire.CaptureStatus, []byte, []byte, string, bool) (bool, error) {
	panic("not written by the briefing")
}

func (st *briefStore) AddInfoCategories(context.Context, string, string, []string, string, string) error {
	panic("not written by the briefing")
}

func (st *briefStore) RemoveInfoCategories(context.Context, string, string, []string) error {
	panic("not written by the briefing")
}

func (st *briefStore) InfoCategories(_ context.Context, kind string, refs []string) (map[string][]db.InfoCategory, error) {
	out := map[string][]db.InfoCategory{}
	for _, ref := range refs {
		if tags, ok := st.tags[ref]; ok && kind == db.InfoCategoryCapture {
			out[ref] = tags
		}
	}
	return out, nil
}

// briefHost is a Host with a store, one registered track (qa-plain, "QA plain") and the manager's categories.
type briefHost struct {
	sortHost
	st *briefStore
}

func (h briefHost) Store() platform.Store { return h.st }

func (h briefHost) Track(_ context.Context, slug string) (Track, bool) {
	if slug != "qa-plain" {
		return nil, false
	}
	return titledTrack{slugTrack{slug: slug}, "QA plain"}, true
}

// titledTrack is a track that has a slug and a title.
type titledTrack struct {
	slugTrack
	title string
}

func (t titledTrack) Title() string { return t.title }

// The briefing's lines (#13502): how many wait, then each filed capture by its title and its track's title, or its
// slug when the registry no longer has the track; a sensitive one (a category, or never tagged) only counted.
func TestBriefLinesNameTheTrackOrItsSlug(t *testing.T) {
	ctx := context.Background()
	since := time.Now().Add(-time.Hour)
	filed := func(id, track, title string) captureswire.Capture {
		return captureswire.Capture{ID: captureswire.CaptureID(id), Status: assistantwire.CaptureFiled, UpdatedAt: time.Now(),
			Sort: []byte(`{"title":"` + title + `"}`), FiledTo: []byte(`{"kind":"space_file","track":"` + track + `","ref":"inbox/x.md"}`)}
	}
	none := []db.InfoCategory{{Category: infotag.NoneTagged}} // tagged with none
	st := &briefStore{caps: []captureswire.Capture{
		{ID: captureswire.CaptureID("cap_new"), Status: assistantwire.CaptureNew, UpdatedAt: time.Now()},
		filed("cap_plain", "qa-plain", "Reading list"),
		filed("cap_gone", "qa-gone", "Old note"),
		filed("cap_money", "qa-plain", "Budget"),
		filed("cap_untagged", "qa-plain", "Untagged"),
	}, tags: map[string][]db.InfoCategory{
		"cap_plain": none, "cap_gone": none, "cap_money": {{Category: "finance"}},
	}}
	l := i18n.En
	lines := New(briefHost{st: st}).BriefLines(ctx, l, since)
	want := []string{
		i18n.T(l, "assistant-captures.waiting", i18n.Args{"count": 1}),
		i18n.T(l, "assistant-captures.filed", i18n.Args{"track": "QA plain", "title": "Reading list"}),
		i18n.T(l, "assistant-captures.filed", i18n.Args{"track": "qa-gone", "title": "Old note"}),
		i18n.T(l, "assistant-captures.count", i18n.Args{"count": 2}),
	}
	if !slices.Equal(lines, want) {
		t.Errorf("briefing lines = %q, want %q", lines, want)
	}
}
