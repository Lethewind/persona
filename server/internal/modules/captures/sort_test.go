package captures

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/captureswire"
	"github.com/nwverse/persona/server/internal/capturetext"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
)

// knownCategories is the manager's five categories, as the root's normalizer keeps them.
var knownCategories = []string{"health", "finance", "relationships", "emotion", "legal_id"}

// normalizeCategories is the small known-category normalization the sort test needs (the root uses infotagcap).
func normalizeCategories(cats []string) []string {
	var out []string
	for _, c := range cats {
		c = strings.ToLower(strings.TrimSpace(c))
		if slices.Contains(knownCategories, c) && !slices.Contains(out, c) {
			out = append(out, c)
		}
	}
	return out
}

// sortHost is a Host that only normalizes categories. It embeds Host so the pure sort test needs no other method;
// sortCaptureWith calls only NormalCategories.
type sortHost struct{ Host }

func (sortHost) NormalCategories(cats []string) ([]string, bool) {
	return normalizeCategories(cats), true
}

// slugTrack is a track that has only its slug.
type slugTrack struct {
	Track
	slug string
}

func (t slugTrack) Slug() string { return t.slug }

// sortModel answers every call with answer, keeping what it was sent.
type sortModel struct {
	answer       string
	system, user []string
}

func (m *sortModel) JSON(_ context.Context, system, user string, out any) error {
	m.system, m.user = append(m.system, system), append(m.user, user)
	return json.Unmarshal([]byte(m.answer), out)
}

// A sorting call (#13502) sends the sorting prompt (the root's TestCaptureSortPrompt holds it byte for byte); the note
// goes as data in the user message, cut at 2,000 characters; an answer keeps only known categories, a known track and
// action, a confidence between 0 and 1.
func TestCaptureSortCall(t *testing.T) {
	ctx := context.Background()
	s := New(sortHost{})
	m := &sortModel{answer: `{"space":"qa-plain","confidence":1.7,"action":"later","title":"  A placeholder\ntitle ","deep":true,"categories":["Finance","someday"]}`}
	note := capturetext.Note(captureswire.Capture{Text: strings.Repeat("x", capturetext.NoteMax+10), URL: "https://example.com/qa"})
	if len([]rune(note)) != capturetext.NoteMax {
		t.Fatalf("note of %d characters", len([]rune(note)))
	}
	in := captureSortInput{Note: "qa: <a placeholder> & note", Source: assistantwire.CaptureSourceWatch,
		Spaces: []captureSpace{{Slug: "qa-plain", Title: "QA plain"}}}
	a, err := s.sortCaptureWith(ctx, m, in)
	if err != nil || !slices.Equal(a.Categories, []string{"finance"}) {
		t.Fatalf("answer %+v, %v", a, err)
	}
	if m.system[0] != prompts.RenderCaptureSort() {
		t.Error("the system prompt is not the template")
	}
	if want := `{"note":"qa: <a placeholder> & note","source":"watch","spaces":[{"slug":"qa-plain","title":"QA plain"}]}`; m.user[0] != want {
		t.Errorf("user message = %s, want %s", m.user[0], want)
	}
	targets := []Track{slugTrack{slug: "qa-plain"}, slugTrack{slug: "qa-finance"}}
	got := captureSortOf(a, targets, "")
	if got.Track != "qa-plain" || got.Confidence != 1 || got.Action != "keep" || got.Title != "A placeholder title" || !got.Deep || !got.AutoFile {
		t.Errorf("sorted = %+v", got)
	}
	unsure := "qa-plain"
	if got := captureSortOf(captureSortAnswer{Space: &unsure, Confidence: 0.79, Action: "research"}, targets, ""); got.AutoFile || got.Track != "qa-plain" || got.Action != "research" {
		t.Errorf("an unsure answer = %+v: sorted, left for the user", got)
	}
	other := "qa-elsewhere"
	if got := captureSortOf(captureSortAnswer{Space: &other, Confidence: 0.99}, targets, ""); got.Track != "" || got.AutoFile {
		t.Errorf("a track that takes no captures = %+v", got)
	}
	if got := captureSortOf(captureSortAnswer{Confidence: 0.1}, targets, "qa-finance"); got.Track != "qa-finance" || !got.AutoFile {
		t.Errorf("the user's choice = %+v: filed there", got)
	}
}

type roundStore struct {
	mu   sync.Mutex
	rows []captureswire.Capture
}

func (st *roundStore) InsertCapture(context.Context, captureswire.Capture) (captureswire.Capture, bool, error) {
	return captureswire.Capture{}, false, nil
}
func (st *roundStore) Captures(context.Context, captureswire.Filter) ([]captureswire.Capture, error) {
	return nil, nil
}
func (st *roundStore) CapturesToSort(_ context.Context, maxAttempts, limit int) ([]captureswire.Capture, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	var out []captureswire.Capture
	for _, c := range st.rows {
		var sorted assistantwire.CaptureSort
		_ = json.Unmarshal(c.Sort, &sorted)
		if c.Attempts < maxAttempts && (c.Status == assistantwire.CaptureNew || (c.Status == assistantwire.CaptureSorted && sorted.AutoFile)) {
			out = append(out, c)
			if len(out) == limit {
				break
			}
		}
	}
	return out, nil
}
func (st *roundStore) SetCaptureResult(_ context.Context, id captureswire.CaptureID, status assistantwire.CaptureStatus, sort, filedTo []byte, errText string, tried bool) (bool, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	for i := range st.rows {
		if st.rows[i].ID != id {
			continue
		}
		st.rows[i].Status = status
		st.rows[i].Error = captureswire.ErrorText(errText)
		if sort != nil {
			st.rows[i].Sort = sort
		}
		if filedTo != nil {
			st.rows[i].FiledTo = filedTo
		}
		if tried {
			st.rows[i].Attempts++
		}
		return true, nil
	}
	return false, nil
}
func (st *roundStore) get(id captureswire.CaptureID) captureswire.Capture {
	st.mu.Lock()
	defer st.mu.Unlock()
	for _, c := range st.rows {
		if c.ID == id {
			return c
		}
	}
	return captureswire.Capture{}
}

type roundTrack struct {
	slug, title, dir string
	captureTarget    bool
}

func (rt roundTrack) Slug() string                { return rt.slug }
func (rt roundTrack) Title() string               { return rt.title }
func (rt roundTrack) Description() string         { return "" }
func (rt roundTrack) DefaultCategories() []string { return nil }
func (rt roundTrack) CaptureTarget() bool         { return rt.captureTarget }
func (rt roundTrack) Dir() string                 { return rt.dir }

type roundJSONModel struct {
	mu    sync.Mutex
	calls int
	err   error
}

func (m *roundJSONModel) JSON(context.Context, string, string, any) error {
	m.mu.Lock()
	m.calls++
	err := m.err
	m.mu.Unlock()
	return err
}

type roundModelPort struct {
	usable bool
	model  *roundJSONModel
}

func (p roundModelPort) ResolveModel(context.Context, string) (assistantwire.ModelBinding, error) {
	return assistantwire.ModelBinding{Model: "fake"}, nil
}
func (p roundModelPort) ModelUsable(context.Context, assistantwire.ModelBinding) bool {
	return p.usable
}
func (p roundModelPort) PurposeModel(string) JSONModel { return p.model }

type roundHost struct {
	Host
	models  ModelPort
	track   roundTrack
	callFn  func(ctx context.Context, device, method string, params, out any) error
	mu      sync.Mutex
	written int
	pushed  int
}

func (h *roundHost) Logf(string, ...any)                     {}
func (h *roundHost) Lang(context.Context) i18n.Lang          { return i18n.En }
func (h *roundHost) Location(context.Context) *time.Location { return time.UTC }
func (h *roundHost) Categories() CategoryStore               { return nil }
func (h *roundHost) Models() ModelPort                       { return h.models }
func (h *roundHost) OwnMachine(context.Context) string       { return "mac-1" }
func (h *roundHost) TrackInboxNode(string) bool              { return true }
func (h *roundHost) SpaceTracks(context.Context) []string    { return []string{h.track.slug} }
func (h *roundHost) SpaceTrack(_ context.Context, slug string) (Track, bool) {
	if slug == h.track.slug {
		return h.track, true
	}
	return nil, false
}
func (h *roundHost) Track(ctx context.Context, slug string) (Track, bool) {
	return h.SpaceTrack(ctx, slug)
}
func (h *roundHost) Device(context.Context, string) (assistantwire.Device, bool) {
	return assistantwire.Device{ID: "mac-1", Online: true}, true
}
func (h *roundHost) NormalCategories(cats []string) ([]string, bool) {
	return normalizeCategories(cats), true
}
func (h *roundHost) PushCaptureSorted(context.Context, assistantwire.Notification) {
	h.mu.Lock()
	h.pushed++
	h.mu.Unlock()
}
func (h *roundHost) Call(ctx context.Context, device, method string, params, out any) error {
	if h.callFn != nil {
		return h.callFn(ctx, device, method, params, out)
	}
	h.mu.Lock()
	h.written++
	h.mu.Unlock()
	if res, ok := out.(*struct {
		Path string `json:"path"`
	}); ok {
		res.Path = "inbox/file.md"
	}
	return nil
}

type pausedSortError struct{}

func (pausedSortError) Error() string { return "model paused" }
func (pausedSortError) ModelPaused()  {}

func TestSortRoundFilesAlreadySortedWhenModelUnavailable(t *testing.T) {
	sortRaw, err := json.Marshal(assistantwire.CaptureSort{
		Track:    "work",
		Title:    "Pending note",
		AutoFile: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	model := &roundJSONModel{}
	h := &roundHost{
		models: roundModelPort{usable: false, model: model},
		track:  roundTrack{slug: "work", title: "Work", dir: "/tracks/work", captureTarget: true},
	}
	st := &roundStore{
		rows: []captureswire.Capture{
			{ID: "cap_sorted", Status: assistantwire.CaptureSorted, Sort: sortRaw, Text: "already sorted", CreatedAt: time.Now().UTC()},
			{ID: "cap_new", Status: assistantwire.CaptureNew, Text: "needs model", CreatedAt: time.Now().UTC()},
		},
	}
	s := New(h)
	full := s.SortRound(context.Background(), st)
	if full {
		t.Fatalf("full=true for a partial batch of 2 rows, want false")
	}
	if got := st.get("cap_sorted"); got.Status != assistantwire.CaptureFiled || h.written != 1 {
		t.Fatalf("already-sorted capture should be filed without model: status=%q written=%d", got.Status, h.written)
	}
	if got := st.get("cap_new"); got.Status != assistantwire.CaptureNew || got.Attempts != 0 {
		t.Fatalf("new capture should remain untouched while model unavailable: %+v", got)
	}
	if model.calls != 0 {
		t.Fatalf("model calls=%d, want 0 when capture.sort is unavailable", model.calls)
	}

	// A full batch of only new captures when model is unavailable must not spin.
	onlyNew := make([]captureswire.Capture, captureBatch)
	for i := range onlyNew {
		onlyNew[i] = captureswire.Capture{
			ID:        captureswire.CaptureID("cap_n_" + string(rune('a'+i))),
			Status:    assistantwire.CaptureNew,
			Text:      "waiting for model",
			CreatedAt: time.Now().UTC(),
		}
	}
	if s.SortRound(context.Background(), &roundStore{rows: onlyNew}) {
		t.Fatalf("SortRound returned full=true on skipped new captures while model is unavailable")
	}

	// A full batch of ready-to-file sorted captures should report full=true so backlog drains immediately.
	fullReady := make([]captureswire.Capture, captureBatch)
	for i := range fullReady {
		fullReady[i] = captureswire.Capture{
			ID:        captureswire.CaptureID("cap_s_" + string(rune('a'+i))),
			Status:    assistantwire.CaptureSorted,
			Sort:      sortRaw,
			Text:      "ready to file",
			CreatedAt: time.Now().UTC(),
		}
	}
	if !s.SortRound(context.Background(), &roundStore{rows: fullReady}) {
		t.Fatalf("SortRound returned full=false after filing a full batch of ready captures")
	}
}

func TestSortCapturePauseAndFileCancelDoNotCountAttempts(t *testing.T) {
	t.Run("paused model during sort does not increment attempts or fail capture", func(t *testing.T) {
		model := &roundJSONModel{err: pausedSortError{}}
		h := &roundHost{
			models: roundModelPort{usable: true, model: model},
			track:  roundTrack{slug: "work", title: "Work", dir: "/tracks/work", captureTarget: true},
		}
		st := &roundStore{
			rows: []captureswire.Capture{
				{
					ID:        "cap_paused",
					Status:    assistantwire.CaptureNew,
					Attempts:  captureMaxAttempts - 1,
					Text:      "note hit quota pause",
					CreatedAt: time.Now().UTC(),
				},
			},
		}
		s := New(h)
		s.SortRound(context.Background(), st)
		got := st.get("cap_paused")
		if got.Status != assistantwire.CaptureNew || got.Attempts != captureMaxAttempts-1 || got.Error != "" {
			t.Fatalf("paused model must not burn attempt or fail capture: %+v", got)
		}
	})

	t.Run("canceled context during file does not increment attempts or record error", func(t *testing.T) {
		sortRaw, err := json.Marshal(assistantwire.CaptureSort{
			Track:    "work",
			Title:    "Shutdown note",
			AutoFile: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		h := &roundHost{
			models: roundModelPort{usable: true, model: &roundJSONModel{}},
			track:  roundTrack{slug: "work", title: "Work", dir: "/tracks/work", captureTarget: true},
			callFn: func(context.Context, string, string, any, any) error {
				cancel()
				return context.Canceled
			},
		}
		st := &roundStore{
			rows: []captureswire.Capture{
				{
					ID:        "cap_cancel",
					Status:    assistantwire.CaptureSorted,
					Sort:      sortRaw,
					Attempts:  captureMaxAttempts - 1,
					Text:      "filing interrupted by shutdown",
					CreatedAt: time.Now().UTC(),
				},
			},
		}
		s := New(h)
		s.SortRound(ctx, st)
		got := st.get("cap_cancel")
		if got.Status != assistantwire.CaptureSorted || got.Attempts != captureMaxAttempts-1 || got.Error != "" {
			t.Fatalf("canceled file RPC must not burn attempt or record error: %+v", got)
		}
	})
}
