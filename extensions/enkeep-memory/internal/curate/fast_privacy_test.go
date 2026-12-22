package curate

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/schema"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/stub"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/triage"
)

const (
	fastPrivacyDay = "2026-11-09"
	fastPrivacyRef = "chats/persona-synthetic-privacy"
)

type fastPrivacyLine struct {
	self    bool
	speaker string
	text    string
}

type fastPrivacyRecorder struct {
	stub.Model

	mu           sync.Mutex
	dailyInputs  []schema.DailyInput
	dailyRaw     []string
	triageInputs []schema.TriageInput
	triageRaw    []string
}

func (m *fastPrivacyRecorder) Complete(ctx context.Context, req model.Request) (model.Response, error) {
	switch req.Step {
	case "daily":
		var in schema.DailyInput
		if err := json.Unmarshal([]byte(req.User), &in); err != nil {
			return model.Response{}, fmt.Errorf("decode synthetic daily request: %w", err)
		}
		m.mu.Lock()
		m.dailyInputs = append(m.dailyInputs, in)
		m.dailyRaw = append(m.dailyRaw, req.User)
		m.mu.Unlock()
	case "triage":
		var in schema.TriageInput
		if err := json.Unmarshal([]byte(req.User), &in); err != nil {
			return model.Response{}, fmt.Errorf("decode synthetic triage request: %w", err)
		}
		m.mu.Lock()
		m.triageInputs = append(m.triageInputs, in)
		m.triageRaw = append(m.triageRaw, req.User)
		m.mu.Unlock()
	}
	return m.Model.Complete(ctx, req)
}

func (m *fastPrivacyRecorder) dailyRequests() []schema.DailyInput {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]schema.DailyInput(nil), m.dailyInputs...)
}

func (m *fastPrivacyRecorder) dailyLines() []schema.MsgLine {
	m.mu.Lock()
	defer m.mu.Unlock()
	var lines []schema.MsgLine
	for _, in := range m.dailyInputs {
		lines = append(lines, in.Lines...)
	}
	return lines
}

func (m *fastPrivacyRecorder) rawDailyRequests() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.dailyRaw...)
}

func (m *fastPrivacyRecorder) rawTriageRequests() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.triageRaw...)
}

func (m *fastPrivacyRecorder) triageChats() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	var chats []string
	for _, in := range m.triageInputs {
		chats = append(chats, in.Chat)
	}
	return chats
}

func newFastPrivacyCurator(t *testing.T, lines []fastPrivacyLine, private []string) (*Curator, *fastPrivacyRecorder) {
	t.Helper()
	return newFastPrivacyCuratorWithMeta(t, lines, private, "Synthetic Privacy Assistant", "")
}

func newFastPrivacyCuratorWithMeta(t *testing.T, lines []fastPrivacyLine, private []string, name, pinned string) (*Curator, *fastPrivacyRecorder) {
	t.Helper()

	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS("../../testdata/sample")); err != nil {
		t.Fatal(err)
	}
	conv := filepath.Join(dir, "chats", "persona-synthetic-privacy")
	if err := os.MkdirAll(filepath.Join(conv, "messages"), 0o755); err != nil {
		t.Fatal(err)
	}
	meta := fmt.Sprintf(`{"source":"persona","kind":"assistant","name":%q,"id":"persona-synthetic-privacy","pinned":%q}`, name, pinned)
	if err := os.WriteFile(filepath.Join(conv, "meta.json"), []byte(meta), 0o644); err != nil {
		t.Fatal(err)
	}

	var day strings.Builder
	fmt.Fprintf(&day, "# %s\n\n", fastPrivacyDay)
	for i, line := range lines {
		speaker := line.speaker
		if speaker == "" {
			speaker = "Synthetic Assistant"
			if line.self {
				speaker = "我"
			}
		}
		fmt.Fprintf(&day, "- 09:%02d %s: %s\n", i, speaker, line.text)
	}
	if err := os.WriteFile(filepath.Join(conv, "messages", fastPrivacyDay+".md"), []byte(day.String()), 0o644); err != nil {
		t.Fatal(err)
	}

	fx, err := kbsrc.LoadFixture(dir)
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	recorder := &fastPrivacyRecorder{}
	now := time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)
	cfg := Defaults()
	cfg.PrivateKeywords = append([]string(nil), private...)
	cfg.OwnerAliases = []string{"Synthetic Owner"}
	c := &Curator{
		Src: fx, Model: recorder, St: st, Cfg: cfg, Loc: time.UTC,
		Now: func() time.Time { return now },
	}
	return c, recorder
}

func requireFastCursor(t *testing.T, c *Curator, want int) {
	t.Helper()
	seen, _ := c.St.FastSeenOverlay()
	if got := seen[fastPrivacyRef+"@"+fastPrivacyDay]; got != want {
		t.Errorf("fast cursor for synthetic unit = %d, want %d (seen=%v)", got, want, seen)
	}
}

func requireFastReads(t *testing.T, c *Curator, want int) {
	t.Helper()
	seen, _ := c.St.FastSeenOverlay()
	if got := seen["@reads@"+fastPrivacyDay]; got != want {
		t.Errorf("fast reads = %d, want %d", got, want)
	}
}

func syntheticLastLineN(t *testing.T, c *Curator) int {
	t.Helper()
	u := loadSyntheticPrivacyUnit(t, c)
	last := 0
	for _, l := range u.Lines {
		if l.N > last {
			last = l.N
		}
	}
	if last == 0 {
		t.Fatal("synthetic unit has no numbered lines")
	}
	return last
}

func requireFastCursorToLastLine(t *testing.T, c *Curator) {
	t.Helper()
	requireFastCursor(t, c, syntheticLastLineN(t, c))
}

func requireFastSeenProgress(t *testing.T, c *Curator) {
	t.Helper()
	requireFastCursorToLastLine(t, c)
	requireFastReads(t, c, 0)
}

func requireNoFastObserve(t *testing.T, c *Curator) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(c.St.Dir, store.LiveDeltaFile))
	if err != nil && !os.IsNotExist(err) {
		t.Fatalf("read live delta: %v", err)
	}
	if strings.Contains(string(raw), string(store.LiveDeltaFastObserve)) {
		t.Fatalf("skipped unit produced a %s event", store.LiveDeltaFastObserve)
	}
}

func requireRawDailyRequestsClean(t *testing.T, recorder *fastPrivacyRecorder, forbidden []string) {
	t.Helper()
	raws := recorder.rawDailyRequests()
	if len(raws) == 0 {
		t.Fatal("no raw daily model request was recorded")
	}
	for _, raw := range raws {
		for _, text := range forbidden {
			if strings.Contains(raw, text) {
				t.Errorf("forbidden text %q remains in the raw daily request JSON", text)
			}
		}
	}
}

func loadSyntheticPrivacyUnit(t *testing.T, c *Curator) *Unit {
	t.Helper()
	units, _, err := c.unitsWhereForKindsWithStats(context.Background(), fastPrivacyDay, []string{"chats"}, func(kind, id string) bool {
		return kind == "chats" && id == "persona-synthetic-privacy"
	})
	if err != nil {
		t.Fatalf("load synthetic unit: %v", err)
	}
	if len(units) != 1 {
		t.Fatalf("loaded %d synthetic units, want 1", len(units))
	}
	return &units[0]
}

func countDailyDone(t *testing.T, c *Curator) int {
	t.Helper()
	n := 0
	if err := c.St.RangeDone(func(d *store.Done) error {
		if d.Step == "daily" {
			n++
		}
		return nil
	}); err != nil {
		t.Fatalf("range stored Done records: %v", err)
	}
	return n
}

func expectedFastVisibleLineNumbers(t *testing.T, c *Curator) map[int]bool {
	t.Helper()
	u := loadSyntheticPrivacyUnit(t, c)
	cfg := c.Config()
	want := map[int]bool{}
	for _, l := range u.Lines {
		if triage.PrivateLine(l.Body, cfg.PrivateKeywords) || triage.BlockedSender(l.Speaker, cfg.BlockSenders) {
			continue
		}
		want[l.N] = true
	}
	return want
}

func requireExactDailyLineNumbers(t *testing.T, recorder *fastPrivacyRecorder, want map[int]bool) {
	t.Helper()
	got := map[int]bool{}
	requests := recorder.dailyRequests()
	if len(requests) == 0 {
		t.Fatal("no daily request was recorded")
	}
	for _, in := range requests {
		for _, line := range in.Lines {
			got[line.N] = true
		}
	}
	if len(got) != len(want) {
		t.Fatalf("daily request line-number set = %v, want exactly %v", got, want)
	}
	for n := range want {
		if !got[n] {
			t.Errorf("daily request is missing admitted line %d (got %v, want %v)", n, got, want)
		}
	}
	for n := range got {
		if !want[n] {
			t.Errorf("daily request contains filtered line %d (got %v, want %v)", n, got, want)
		}
	}
}

func requireFastPrivacyTexts(t *testing.T, lines []schema.MsgLine, want, forbidden []string) {
	t.Helper()
	var input strings.Builder
	for _, line := range lines {
		input.WriteString(line.Text)
		input.WriteByte('\n')
	}
	got := input.String()
	for _, text := range want {
		if !strings.Contains(got, text) {
			t.Errorf("daily model input missing ordinary line %q; got %q", text, got)
		}
	}
	for _, text := range forbidden {
		if strings.Contains(got, text) {
			t.Errorf("private text %q leaked into daily model input; got %q", text, got)
		}
	}
}

// TestRunFastLinePrivacy exercises the fast path's raw-line admission. The
// fast path bypasses ordinary triage, so privacy matches must be excluded from
// cue matching, Shown, and the daily request even when every other line is
// admitted.
func TestRunFastLinePrivacy(t *testing.T) {
	private := []string{syntheticPrivacyMarker}

	t.Run("partially private unit hides matched lines and keeps ordinary lines", func(t *testing.T) {
		ordinaryContext := "synthetic ordinary context alpha for the watering routine"
		privateCue := "I already told you that " + syntheticPrivacyMarker + " must stay hidden"
		ordinaryCue := "I already told you to water the synthetic ferns at dusk"
		ordinaryClosing := "synthetic ordinary closing context omega"
		c, recorder := newFastPrivacyCurator(t, []fastPrivacyLine{
			{self: true, text: ordinaryContext},
			{self: true, text: privateCue},
			{self: true, text: ordinaryCue},
			{self: false, text: syntheticPrivacyMarker + " appears in this assistant note too"},
			{self: false, text: ordinaryClosing},
		}, private)

		doneBefore := countDailyDone(t, c)
		n, err := c.RunFast(context.Background())
		if err != nil {
			t.Fatalf("RunFast: %v", err)
		}
		if n != 1 {
			t.Fatalf("RunFast admitted %d unit(s), want 1", n)
		}
		lines := recorder.dailyLines()
		if len(lines) == 0 {
			t.Fatal("fast path made no daily model request")
		}
		requireFastPrivacyTexts(t, lines,
			[]string{ordinaryContext, ordinaryCue, ordinaryClosing},
			[]string{syntheticPrivacyMarker, privateCue},
		)
		requireRawDailyRequestsClean(t, recorder, []string{syntheticPrivacyMarker})
		requireExactDailyLineNumbers(t, recorder, expectedFastVisibleLineNumbers(t, c))
		if doneAfter := countDailyDone(t, c); doneAfter != doneBefore {
			t.Fatalf("RunFast persisted %d new daily Done record(s) in the primary store, want 0 (before=%d after=%d)", doneAfter-doneBefore, doneBefore, doneAfter)
		}
	})

	t.Run("cue on a private line cannot admit an otherwise quiet unit", func(t *testing.T) {
		c, recorder := newFastPrivacyCurator(t, []fastPrivacyLine{
			{self: true, text: "synthetic ordinary context before the private correction"},
			{self: true, text: "I already told you to hide " + syntheticPrivacyMarker + " from the model"},
			{self: false, text: "synthetic ordinary acknowledgement after the private correction"},
		}, private)

		n, err := c.RunFast(context.Background())
		if err != nil {
			t.Fatalf("RunFast: %v", err)
		}
		if n != 0 {
			t.Fatalf("private cue admitted %d unit(s), want 0", n)
		}
		if lines := recorder.dailyLines(); len(lines) != 0 {
			t.Fatalf("private-only cue triggered %d daily line(s): %+v", len(lines), lines)
		}
		requireNoFastObserve(t, c)
		requireFastSeenProgress(t, c)
	})

	t.Run("fully private unit is skipped without a model call", func(t *testing.T) {
		c, recorder := newFastPrivacyCurator(t, []fastPrivacyLine{
			{self: true, text: "I already told you this first line is " + syntheticPrivacyMarker},
			{self: false, text: "this second line also carries " + syntheticPrivacyMarker},
		}, private)

		n, err := c.RunFast(context.Background())
		if err != nil {
			t.Fatalf("RunFast: %v", err)
		}
		if n != 0 {
			t.Fatalf("fully private unit was read %d time(s), want 0", n)
		}
		if lines := recorder.dailyLines(); len(lines) != 0 {
			t.Fatalf("fully private unit reached the model with %d line(s): %+v", len(lines), lines)
		}
	})

	t.Run("ordinary unit is unchanged when privacy keywords are configured", func(t *testing.T) {
		ordinaryCue := "I already told you to label the synthetic seed trays"
		ordinaryReply := "synthetic assistant reply confirming the labels"
		c, recorder := newFastPrivacyCurator(t, []fastPrivacyLine{
			{self: true, text: ordinaryCue},
			{self: false, text: ordinaryReply},
		}, private)

		n, err := c.RunFast(context.Background())
		if err != nil {
			t.Fatalf("RunFast: %v", err)
		}
		if n != 1 {
			t.Fatalf("ordinary unit was read %d time(s), want 1", n)
		}
		requireFastPrivacyTexts(t, recorder.dailyLines(),
			[]string{ordinaryCue, ordinaryReply}, nil,
		)
	})

	t.Run("empty privacy list preserves existing admission verbatim", func(t *testing.T) {
		visibleMarkerLine := "I already told you that " + syntheticPrivacyMarker + " is ordinary when no keyword is configured"
		ordinaryReply := "synthetic assistant reply with the same " + syntheticPrivacyMarker
		c, recorder := newFastPrivacyCurator(t, []fastPrivacyLine{
			{self: true, text: visibleMarkerLine},
			{self: false, text: ordinaryReply},
		}, nil)

		n, err := c.RunFast(context.Background())
		if err != nil {
			t.Fatalf("RunFast: %v", err)
		}
		if n != 1 {
			t.Fatalf("empty-privacy unit was read %d time(s), want 1", n)
		}
		requireFastPrivacyTexts(t, recorder.dailyLines(),
			[]string{visibleMarkerLine, ordinaryReply}, nil,
		)
	})
}
