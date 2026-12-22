package curate

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/schema"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/triage"
	"github.com/nwverse/persona/sdk/go/wire"
)

// The fixture below is entirely synthetic. Its identifiers, lines and marker
// exist only to exercise the replay privacy gate.
const (
	revalidatePrivacyDay        = "2026-06-15"
	revalidatePrivacyChatID     = "synthetic-revalidate-privacy"
	revalidatePrivacyUnit       = "chats/" + revalidatePrivacyChatID
	revalidatePrivacyDoneKey    = "synthetic-revalidate-privacy-done"
	revalidatePrivacyRawKey     = "synthetic-revalidate-privacy-raw"
	revalidatePrivacyOldRules   = "ruleset/synthetic-old"
	revalidatePrivacyMarker     = "synthetic-revalidate-private-token"
	revalidatePrivacyProject    = "synthetic-revalidate-project"
	revalidatePrivacyCleanOne   = "synthetic ordinary line alpha for labeling the seed trays"
	revalidatePrivacyCleanTwo   = "synthetic ordinary reply beta confirming the tray labels"
	revalidatePrivacyCleanThree = "synthetic ordinary closing gamma about the watering schedule"
	revalidatePrivacyPrivate    = "synthetic private line carrying " + revalidatePrivacyMarker + " away from replay"
)

type revalidatePrivacySource struct {
	entries []wire.KBEntry
	details map[string]wire.KBDetail
	days    map[string]wire.KBDayResult
}

func (s *revalidatePrivacySource) List(context.Context, string) ([]wire.KBEntry, error) {
	return nil, nil
}

func (s *revalidatePrivacySource) Get(_ context.Context, kind, id string) (wire.KBDetail, error) {
	if d, ok := s.details[kind+"/"+id]; ok {
		return d, nil
	}
	return wire.KBDetail{}, kbsrc.ErrNotFound
}

func (s *revalidatePrivacySource) Day(_ context.Context, chat, day string) (wire.KBDayResult, error) {
	if r, ok := s.days[chat+"@"+day]; ok {
		return r, nil
	}
	return wire.KBDayResult{Day: day}, nil
}

func (s *revalidatePrivacySource) Recent(context.Context, time.Time, time.Time) ([]wire.KBEntry, error) {
	return s.entries, nil
}

func (s *revalidatePrivacySource) Update(context.Context, wire.KBUpdateParams) (map[string]json.RawMessage, error) {
	return nil, nil
}

func (s *revalidatePrivacySource) Owner(context.Context) (wire.KBOwner, error) {
	return wire.KBOwner{Name: "Synthetic Owner"}, nil
}

type revalidatePrivacyFixture struct {
	c    *Curator
	st   *store.Store
	logs []string
}

func newRevalidatePrivacyFixture(t *testing.T, private []string, messages []wire.KBDayMessage) *revalidatePrivacyFixture {
	t.Helper()

	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if st.S.Items == nil {
		st.S.Items = map[string]*store.Item{}
	}
	if st.S.Entries == nil {
		st.S.Entries = map[string]*entry.Entry{}
	}
	if st.S.Digests == nil {
		st.S.Digests = map[string]*store.Digest{}
	}
	if st.S.Rejections == nil {
		st.S.Rejections = []store.Rejection{}
	}

	dayBase := time.Date(2026, 6, 15, 9, 0, 0, 0, time.UTC)
	meta, err := json.Marshal(map[string]any{
		"id":     revalidatePrivacyChatID,
		"source": "persona",
		"kind":   "assistant",
		"name":   "Synthetic Revalidate Privacy",
		"mine":   true,
	})
	if err != nil {
		t.Fatal(err)
	}
	kb := &revalidatePrivacySource{
		entries: []wire.KBEntry{{
			Kind: "chats", ID: revalidatePrivacyChatID, Name: "Synthetic Revalidate Privacy",
			Updated: dayBase, Source: "persona", Extra: "assistant",
		}},
		details: map[string]wire.KBDetail{
			"chats/" + revalidatePrivacyChatID: {Kind: "chats", ID: revalidatePrivacyChatID, Meta: meta},
		},
		days: map[string]wire.KBDayResult{
			revalidatePrivacyChatID + "@" + revalidatePrivacyDay: {Day: revalidatePrivacyDay, Messages: messages},
		},
	}

	cfg := Defaults()
	cfg.Mode = "shadow"
	cfg.Graph = false
	cfg.PrivateKeywords = append([]string(nil), private...)

	fx := &revalidatePrivacyFixture{st: st}
	now := time.Date(2026, 6, 16, 4, 0, 0, 0, time.UTC)
	fx.c = &Curator{
		Src: kb, St: st, Cfg: cfg, Loc: time.UTC,
		Now: func() time.Time { return now },
		Logf: func(format string, args ...any) {
			fx.logs = append(fx.logs, fmt.Sprintf(format, args...))
		},
	}
	fx.seedClaim(t)
	return fx
}

func revalidatePrivacyMessages(privateSecondLine bool) []wire.KBDayMessage {
	second := revalidatePrivacyCleanTwo
	if privateSecondLine {
		second = revalidatePrivacyPrivate
	}
	return []wire.KBDayMessage{
		{N: 1, Text: "09:00 Synthetic Owner: " + revalidatePrivacyCleanOne},
		{N: 2, Text: "09:01 Synthetic Owner: " + second},
		{N: 3, Text: "09:02 Synthetic Assistant: " + revalidatePrivacyCleanThree},
	}
}

func (f *revalidatePrivacyFixture) seedClaim(t *testing.T) {
	t.Helper()
	key := entry.ClaimKey{
		Sc: []entry.ClaimScope{{K: entry.ScopeProject, N: revalidatePrivacyProject}},
		Ss: entry.ClaimStated,
		D:  true,
	}
	obs, err := entry.NewClaimObs(key, "", "", revalidatePrivacyUnit, revalidatePrivacyDay, false, []entry.ClaimCoord{{
		S: entry.SrcAssistant, Cls: string(entry.SessionDirectHuman),
		Au: string(entry.AuthDirectSelfStatement), Ro: "user", Ws: revalidatePrivacyProject,
	}})
	if err != nil {
		t.Fatal(err)
	}
	claims := entry.NewClaims()
	if _, err := claims.Observe(obs); err != nil {
		t.Fatal(err)
	}
	f.st.S.Entries["e-synthetic-revalidate-claim"] = &entry.Entry{
		ID: "e-synthetic-revalidate-claim", Status: entry.Stable,
		Text: "synthetic existing claim for replay", Claims: claims,
	}
}

func revalidatePrivacyOutput(t *testing.T, withRejectedRecap bool) []byte {
	t.Helper()
	out := schema.DailyOutput{
		Summary: []schema.Point{{
			Text:     "synthetic accepted digest point",
			Evidence: []schema.Evidence{{N: 1, Quote: revalidatePrivacyCleanOne}},
		}},
		Facts:        []schema.Item{},
		Practices:    []schema.Item{},
		Knowledge:    []schema.Item{},
		Mentions:     []schema.Mention{},
		Assertions:   []schema.Assertion{},
		Observations: []schema.Observation{},
	}
	if withRejectedRecap {
		out.Summary = append(out.Summary, schema.Point{
			Text:     "synthetic raw recap repeating " + revalidatePrivacyMarker,
			Evidence: []schema.Evidence{{N: 1, Quote: "synthetic quote absent from every current line"}},
		})
	}
	raw, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func (f *revalidatePrivacyFixture) putDone(t *testing.T, shown []int, raw []byte, rawIsDirectory bool) {
	t.Helper()
	st := f.st
	st.Lock()
	defer st.Unlock()
	releaseDone, err := st.AcquireDone()
	if err != nil {
		t.Fatal(err)
	}
	defer releaseDone()

	rawName, err := st.PutRaw(revalidatePrivacyRawKey, raw)
	if err != nil {
		t.Fatal(err)
	}
	if rawIsDirectory {
		path := filepath.Join(st.Dir, "raw", rawName)
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(path, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	st.PutDone(&store.Done{
		Key: revalidatePrivacyDoneKey, Step: "daily", Chat: revalidatePrivacyUnit,
		Day: revalidatePrivacyDay, At: "2026-06-15T23:59:00Z", Raw: rawName,
		Prompt: "daily/7", Ruleset: revalidatePrivacyOldRules,
		Tier: triage.TierOwn, Shown: append([]int(nil), shown...),
	})
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}
}

func (f *revalidatePrivacyFixture) ruleset(t *testing.T) string {
	t.Helper()
	st := f.st
	st.Lock()
	defer st.Unlock()
	releaseDone, err := st.AcquireDone()
	if err != nil {
		t.Fatal(err)
	}
	defer releaseDone()
	d, ok, err := st.DoneGet(revalidatePrivacyDoneKey)
	if err != nil || !ok || d == nil {
		t.Fatalf("DoneGet(%s) = ok=%v err=%v", revalidatePrivacyDoneKey, ok, err)
	}
	return d.Ruleset
}

func revalidatePrivacyStateSnapshot(t *testing.T, st *store.Store) string {
	t.Helper()
	payload, err := json.Marshal(struct {
		Items      map[string]*store.Item   `json:"items"`
		Entries    map[string]*entry.Entry  `json:"entries"`
		Digests    map[string]*store.Digest `json:"digests"`
		Rejections []store.Rejection        `json:"rejections"`
	}{
		Items: st.S.Items, Entries: st.S.Entries,
		Digests: st.S.Digests, Rejections: st.S.Rejections,
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(payload)
}

func (f *revalidatePrivacyFixture) logText() string {
	return strings.Join(f.logs, "\n")
}

// TestRevalidatePrivacyFailClosed covers historical Done.Shown replay. With
// privacy keywords configured, empty authorizations, missing line numbers and
// private lines must skip the whole record before stored raw is read or
// ingest/claims/rejection work can run. Clean records and an empty keyword
// list retain the existing replay behavior.
func TestRevalidatePrivacyFailClosed(t *testing.T) {
	private := []string{revalidatePrivacyMarker}

	cases := []struct {
		name           string
		private        []string
		privateLine    bool
		shown          []int
		attackRaw      bool
		rawIsDirectory bool
		wantReplay     bool
		wantEmptySkips int
		wantTaintSkips int
	}{
		{
			name:    "private shown line skips the whole raw replay",
			private: private, privateLine: true, shown: []int{2}, attackRaw: true,
			wantEmptySkips: 0, wantTaintSkips: 1,
		},
		{
			name:    "partially private shown set still skips the whole record",
			private: private, privateLine: true, shown: []int{1, 2, 3}, attackRaw: true,
			wantEmptySkips: 0, wantTaintSkips: 1,
		},
		{
			name:    "empty shown set is not reconstructable",
			private: private, privateLine: false, shown: nil, attackRaw: true,
			wantEmptySkips: 1, wantTaintSkips: 0,
		},
		{
			name:    "shown number absent from the current unit fails closed",
			private: private, privateLine: false, shown: []int{1, 99}, attackRaw: true,
			wantEmptySkips: 0, wantTaintSkips: 1,
		},
		{
			name:    "privacy validation precedes an unreadable stored raw",
			private: private, privateLine: true, shown: []int{2}, attackRaw: true, rawIsDirectory: true,
			wantEmptySkips: 0, wantTaintSkips: 1,
		},
		{
			name:    "fully clean record replays and advances the ruleset",
			private: private, privateLine: false, shown: []int{1, 2, 3},
			wantReplay: true,
		},
		{
			name:    "empty privacy list preserves existing replay behavior",
			private: nil, privateLine: true, shown: []int{1, 2, 3},
			wantReplay: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newRevalidatePrivacyFixture(t, tc.private, revalidatePrivacyMessages(tc.privateLine))
			raw := revalidatePrivacyOutput(t, tc.attackRaw)
			f.putDone(t, tc.shown, raw, tc.rawIsDirectory)
			before := revalidatePrivacyStateSnapshot(t, f.st)

			replayed, err := f.c.Revalidate(context.Background())
			if err != nil {
				t.Fatalf("Revalidate: %v", err)
			}

			if tc.wantReplay {
				if replayed != 1 {
					t.Errorf("replayed = %d, want 1", replayed)
				}
				if got := f.ruleset(t); got != schema.Ruleset {
					t.Errorf("Ruleset = %q, want %q", got, schema.Ruleset)
				}
				if len(f.st.S.Digests) != 1 {
					t.Errorf("digests = %d, want 1 after a clean replay", len(f.st.S.Digests))
				}
				if strings.Contains(f.logText(), "revalidate privacy") {
					t.Errorf("unexpected privacy skip log on a replayed record: %s", f.logText())
				}
			} else {
				if replayed != 0 {
					t.Errorf("replayed = %d, want 0 for a skipped record", replayed)
				}
				if got := f.ruleset(t); got != revalidatePrivacyOldRules {
					t.Errorf("Ruleset = %q, want unchanged %q", got, revalidatePrivacyOldRules)
				}
				if after := revalidatePrivacyStateSnapshot(t, f.st); after != before {
					t.Errorf("derived state changed for a skipped record\nbefore: %s\nafter:  %s", before, after)
				}
				wantCount := fmt.Sprintf("empty_shown=%d, tainted=%d", tc.wantEmptySkips, tc.wantTaintSkips)
				if !strings.Contains(f.logText(), wantCount) {
					t.Errorf("privacy skip log missing %q; logs: %s", wantCount, f.logText())
				}
			}

			logs := f.logText()
			for _, forbidden := range []string{
				revalidatePrivacyMarker,
				revalidatePrivacyPrivate,
				revalidatePrivacyCleanOne,
				revalidatePrivacyCleanTwo,
				revalidatePrivacyCleanThree,
				"raw recap repeating",
			} {
				if strings.Contains(logs, forbidden) {
					t.Errorf("log output contains line content or a privacy keyword")
				}
			}
		})
	}
}
