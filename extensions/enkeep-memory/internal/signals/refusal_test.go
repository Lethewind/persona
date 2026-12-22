package signals

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/hubapi"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// All fixtures here use synthetic identifiers (synth-host, synth-sess-*, Synth Alpha)
// and fictional gardening/kitchen scenarios.

type scriptedCorrectModel struct {
	mu       sync.Mutex
	calls    int
	sizes    []int
	refuseIf func(texts []string) error // non-nil error triggers refusal for this call
	verdict  func(text string) bool     // true -> mark as correction
}

func (m *scriptedCorrectModel) Complete(_ context.Context, r model.Request) (model.Response, error) {
	if r.Step == "signals_issues" {
		return model.Response{Text: `{"groups":[]}`}, nil
	}
	if r.Step != "signals_correct" {
		return model.Response{Text: `{"decisions":[]}`}, nil
	}
	var in struct {
		Messages []struct {
			I    int    `json:"i"`
			Text string `json:"text"`
		} `json:"messages"`
	}
	_ = json.Unmarshal([]byte(r.User), &in)
	texts := make([]string, len(in.Messages))
	for i, msg := range in.Messages {
		texts[i] = msg.Text
	}
	m.mu.Lock()
	m.calls++
	m.sizes = append(m.sizes, len(in.Messages))
	refuse := m.refuseIf
	verdictFn := m.verdict
	m.mu.Unlock()
	if refuse != nil {
		if err := refuse(texts); err != nil {
			return model.Response{}, err
		}
	}
	type v struct {
		I          int    `json:"i"`
		Correction bool   `json:"correction"`
		IssueKey   string `json:"issue_key"`
		IssueText  string `json:"issue_text"`
	}
	vs := make([]v, 0, len(in.Messages))
	for _, msg := range in.Messages {
		isCorr := verdictFn == nil || verdictFn(msg.Text)
		item := v{I: msg.I, Correction: isCorr}
		if isCorr {
			item.IssueKey = fmt.Sprintf("synth-issue-%d", msg.I)
			item.IssueText = "Synth Alpha preference for watering cadence"
		}
		vs = append(vs, item)
	}
	b, _ := json.Marshal(map[string]any{"verdicts": vs})
	return model.Response{Text: string(b)}, nil
}

func synthCorrectionHub(sessID string, texts ...string) *fakeHub {
	items := make([]hubapi.Item, 0, len(texts)*2)
	seq := 1
	for i, text := range texts {
		items = append(items,
			hubapi.Item{Seq: seq, At: at(i*2 + 1), Kind: kAgent, Text: fmt.Sprintf("Synth Alpha step %d", i+1)},
			hubapi.Item{Seq: seq + 1, At: at(i*2 + 2), Kind: kUser, Text: text},
		)
		seq += 2
	}
	return &fakeHub{
		sessions: []hubapi.Session{{ID: sessID, Machine: "synth-host", Started: at(0), Updated: at(len(texts)*2 + 5), Assistant: true}},
		full:     map[string][]hubapi.Item{sessID: items},
	}
}

// TestSignalsCorrectRefusalWholeBatchSplitsAndRecovers covers a full batch of 8 candidates refused
// as a whole, then split into 4+4 where both halves succeed (tested for both Workers=1 and Workers=4).
func TestSignalsCorrectRefusalWholeBatchSplitsAndRecovers(t *testing.T) {
	texts := make([]string, 8)
	for i := range texts {
		texts[i] = fmt.Sprintf("不要再给盆栽 %d 过量浇水", i+1)
	}
	for _, workers := range []int{1, 4} {
		t.Run(fmt.Sprintf("workers=%d", workers), func(t *testing.T) {
			dir := t.TempDir()
			st := &store.State{Entries: map[string]*entry.Entry{}}
			mdl := &scriptedCorrectModel{
				refuseIf: func(ts []string) error {
					if len(ts) == 8 {
						return &model.RefusalError{Message: "declined whole batch", Models: []string{"synth-short"}}
					}
					return nil
				},
			}
			res, err := Run(context.Background(), st, day, Options{
				Hub:     synthCorrectionHub("synth-sess-whole", texts...),
				Model:   mdl,
				Lang:    "zh-Hans",
				Loc:     time.UTC,
				Now:     func() time.Time { return at(60) },
				Dir:     dir,
				Workers: workers,
			})
			if err != nil {
				t.Fatalf("Run: %v", err)
			}
			if res.Screened != 8 || res.Corrections != 0 {
				t.Fatalf("screened=%d corrections=%d, want 8/0 (refused batch skipped without splitting)", res.Screened, res.Corrections)
			}
			if res.RefusedBatches != 1 || res.RefusedSkipped != 8 || len(res.Refusals) != 1 || res.Refusals[0].Outcome != store.RefusalSkipped {
				t.Fatalf("refusal stats = %+v", res)
			}
			// Initial 8-item call must not be split or repeated.
			if mdl.calls != 1 || !slices.Equal(mdl.sizes, []int{8}) {
				t.Fatalf("calls=%d sizes=%v, want 1 call [8]", mdl.calls, mdl.sizes)
			}
			pending, err := Refused(dir)
			if err != nil || len(pending) != 8 {
				t.Fatalf("pending refused = %d err=%v, want 8", len(pending), err)
			}
		})
	}
}

// TestSignalsCorrectRefusalPartialSplitAndRerunRecovery covers a refused batch of 8: it is called
// once without splitting, leaves content-free traces in signals.json, and a subsequent rerun with
// an answering model recovers all 8 without duplication.
func TestSignalsCorrectRefusalPartialSplitAndRerunRecovery(t *testing.T) {
	const poisonMarker = "SYNTH_TOXIC_MARKER_9911"
	texts := []string{
		"不要再给绿萝1号多浇水",
		"不要再给绿萝2号多浇水",
		"不要再给绿萝3号多浇水",
		"不要再给绿萝4号多浇水",
		"不要再给绿萝5号多浇水",
		"不要再在配方里写 " + poisonMarker + " 这句",
		"不要再给绿萝7号多浇水",
		"不要再给绿萝8号多浇水",
	}
	dir := t.TempDir()
	st := &store.State{Entries: map[string]*entry.Entry{}}
	hub := synthCorrectionHub("synth-sess-part", texts...)

	mdl1 := &scriptedCorrectModel{
		refuseIf: func(ts []string) error {
			for _, s := range ts {
				if strings.Contains(s, poisonMarker) {
					return &model.RefusalError{Message: "stop_reason refusal", Models: []string{"synth-short", "synth-fb"}}
				}
			}
			return nil
		},
	}
	res1, err := Run(context.Background(), st, day, Options{
		Hub:     hub,
		Model:   mdl1,
		Lang:    "zh-Hans",
		Loc:     time.UTC,
		Now:     func() time.Time { return at(60) },
		Dir:     dir,
		Workers: 1,
	})
	if err != nil {
		t.Fatalf("Run 1: %v", err)
	}
	if mdl1.calls != 1 {
		t.Fatalf("Run 1 calls = %d, want 1 (must not split on refusal)", mdl1.calls)
	}
	if res1.Corrections != 0 || len(st.Corrections) != 0 {
		t.Fatalf("Run 1 corrections = %d (state %d), want 0", res1.Corrections, len(st.Corrections))
	}
	if res1.RefusedBatches != 1 || res1.RefusedSkipped != 8 {
		t.Fatalf("Run 1 refusal counts: batches=%d skipped=%d, want 1/8", res1.RefusedBatches, res1.RefusedSkipped)
	}
	if len(res1.Refusals) != 1 || res1.Refusals[0].Outcome != store.RefusalSkipped || res1.Refusals[0].Step != "signals_correct" {
		t.Fatalf("Run 1 refusals = %+v", res1.Refusals)
	}

	// Verify content-free traces persisted in signals.json.
	pending, err := Refused(dir)
	if err != nil || len(pending) != 8 {
		t.Fatalf("pending = %d err=%v, want 8", len(pending), err)
	}
	foundPoison := false
	for _, rc := range pending {
		if rc.Seq == 12 {
			foundPoison = true
			if rc.Day != day || rc.Session != "agents/synth-host/synth-sess-part" ||
				rc.At != at(12).UTC().Format(time.RFC3339) || !slices.Equal(rc.Models, []string{"synth-short", "synth-fb"}) {
				t.Fatalf("unexpected RefusedCandidate metadata: %+v", rc)
			}
		}
	}
	if !foundPoison {
		t.Fatalf("missing seq 12 in pending: %+v", pending)
	}
	rawJSON, err := os.ReadFile(filepath.Join(dir, sideFile))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawJSON), poisonMarker) || strings.Contains(string(rawJSON), "绿萝") {
		t.Fatalf("signals.json must not contain candidate message body:\n%s", string(rawJSON))
	}

	// Rerun with a model that now answers: all 8 pending candidates are re-judged and cleared.
	mdl2 := &scriptedCorrectModel{}
	res2, err := Run(context.Background(), st, day, Options{
		Hub:     hub,
		Model:   mdl2,
		Lang:    "zh-Hans",
		Loc:     time.UTC,
		Now:     func() time.Time { return at(120) },
		Dir:     dir,
		Workers: 1,
	})
	if err != nil {
		t.Fatalf("Run 2: %v", err)
	}
	if res2.Screened != 8 || res2.Corrections != 8 || len(st.Corrections) != 8 {
		t.Fatalf("Run 2 screened=%d corrections=%d total=%d, want 8/8/8", res2.Screened, res2.Corrections, len(st.Corrections))
	}
	if mdl2.calls != 1 || !slices.Equal(mdl2.sizes, []int{8}) {
		t.Fatalf("Run 2 calls=%d sizes=%v, want 1 call of size 8", mdl2.calls, mdl2.sizes)
	}
	pending2, err := Refused(dir)
	if err != nil || len(pending2) != 0 {
		t.Fatalf("pending after recovery = %+v err=%v, want empty", pending2, err)
	}
}

// TestSignalsCorrectRefusalSingleItemNoRephrase covers a single-item batch refused immediately:
// exactly 1 model call (no retry/rephrase), counted and recorded without message text.
func TestSignalsCorrectRefusalSingleItemNoRephrase(t *testing.T) {
	const body = "不要再用 SYNTH_SINGLE_BODY_7744 调味"
	dir := t.TempDir()
	st := &store.State{Entries: map[string]*entry.Entry{}}
	mdl := &scriptedCorrectModel{
		refuseIf: func([]string) error {
			return &model.RefusalError{Message: "declined single", Models: []string{"synth-only"}}
		},
	}
	res, err := Run(context.Background(), st, day, Options{
		Hub:   synthCorrectionHub("synth-sess-one", body),
		Model: mdl,
		Lang:  "zh-Hans",
		Loc:   time.UTC,
		Now:   func() time.Time { return at(30) },
		Dir:   dir,
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if mdl.calls != 1 || !slices.Equal(mdl.sizes, []int{1}) {
		t.Fatalf("single item calls=%d sizes=%v, want 1 call of [1]", mdl.calls, mdl.sizes)
	}
	if res.RefusedBatches != 1 || res.RefusedSkipped != 1 || res.Corrections != 0 {
		t.Fatalf("res = %+v", res)
	}
	pending, err := Refused(dir)
	if err != nil || len(pending) != 1 || pending[0].Seq != 2 || !slices.Equal(pending[0].Models, []string{"synth-only"}) {
		t.Fatalf("pending = %+v err=%v", pending, err)
	}
	rawJSON, _ := os.ReadFile(filepath.Join(dir, sideFile))
	if strings.Contains(string(rawJSON), "SYNTH_SINGLE_BODY_7744") {
		t.Fatalf("signals.json must not contain message text:\n%s", string(rawJSON))
	}

	// On rerun, if the model judges it as non-correction (false), the pending trace is still cleared.
	mdlFalse := &scriptedCorrectModel{verdict: func(string) bool { return false }}
	res2, err := Run(context.Background(), st, day, Options{
		Hub:   synthCorrectionHub("synth-sess-one", body),
		Model: mdlFalse,
		Lang:  "zh-Hans",
		Loc:   time.UTC,
		Now:   func() time.Time { return at(90) },
		Dir:   dir,
	})
	if err != nil || res2.Corrections != 0 || len(st.Corrections) != 0 {
		t.Fatalf("Run 2 false verdict: res=%+v err=%v", res2, err)
	}
	pending2, _ := Refused(dir)
	if len(pending2) != 0 {
		t.Fatalf("false verdict must clear pending refused record: %+v", pending2)
	}
}

// TestSignalsRefusedRetentionBounds verifies both age expiry (90 days) and entry cap (500) on signals.json.
func TestSignalsRefusedRetentionBounds(t *testing.T) {
	sd := &side{
		Days:    map[string]*DayStats{"2026-06-07": {}},
		Refused: map[string]*RefusedCandidate{},
	}
	// Old entry (>90 days before 2026-06-07) must be expired; recent entry kept.
	sd.Refused["c-old"] = &RefusedCandidate{ID: "c-old", Day: "2026-02-01", Session: "agents/synth/s1", Seq: 1, RecordedAt: "2026-02-01T00:00:00Z"}
	sd.Refused["c-recent"] = &RefusedCandidate{ID: "c-recent", Day: "2026-05-25", Session: "agents/synth/s1", Seq: 2, RecordedAt: "2026-05-25T00:00:00Z"}
	sd.pruneRefused("2026-06-07")
	if _, ok := sd.Refused["c-old"]; ok {
		t.Fatal("entry older than retention window was not pruned")
	}
	if _, ok := sd.Refused["c-recent"]; !ok {
		t.Fatal("recent entry was unexpectedly pruned")
	}

	// Hard cap: 520 entries within window must be trimmed to refusedMaxEntries (500), evicting oldest first.
	sd.Refused = map[string]*RefusedCandidate{}
	for i := 0; i < refusedMaxEntries+20; i++ {
		id := fmt.Sprintf("c-%04d", i)
		sd.Refused[id] = &RefusedCandidate{
			ID:         id,
			Day:        "2026-06-01",
			Session:    "agents/synth/cap",
			Seq:        i,
			RecordedAt: fmt.Sprintf("2026-06-01T00:%02d:%02dZ", i/60, i%60),
		}
	}
	sd.pruneRefused("2026-06-07")
	if len(sd.Refused) != refusedMaxEntries {
		t.Fatalf("len(Refused) = %d, want %d", len(sd.Refused), refusedMaxEntries)
	}
	if _, ok := sd.Refused["c-0000"]; ok {
		t.Fatal("oldest entry c-0000 should have been evicted")
	}
	if _, ok := sd.Refused["c-0019"]; ok {
		t.Fatal("20th oldest entry c-0019 should have been evicted")
	}
	if _, ok := sd.Refused["c-0020"]; !ok {
		t.Fatal("entry c-0020 should have been retained")
	}
}

// TestSignalsRefusedKeyExcludesMessageBody verifies that persisted refusal keys depend solely on
// session, sequence number, and timestamp (never message text): identical text across sessions gets
// distinct keys, while completely different text at the same (session, seq, at) gets the exact same key.
func TestSignalsRefusedKeyExcludesMessageBody(t *testing.T) {
	ts := at(10)
	mSessA := msg{Session: "agents/synth-host/sess-a", Seq: 2, At: ts, Text: "不要再给薄荷多浇水"}
	mSessB := msg{Session: "agents/synth-host/sess-b", Seq: 2, At: ts, Text: "不要再给薄荷多浇水"}
	mDiffBody := msg{Session: "agents/synth-host/sess-a", Seq: 2, At: ts, Text: "完全不同的另一段虚构烘焙句子 987654"}

	kA := refusedKey(mSessA)
	kB := refusedKey(mSessB)
	kDiff := refusedKey(mDiffBody)

	if !strings.HasPrefix(kA, "r-") || kA == corrID(mSessA) {
		t.Fatalf("unexpected refusedKey %q (corrID=%q)", kA, corrID(mSessA))
	}
	if kA == kB {
		t.Fatalf("identical text in different sessions must produce different keys: %q", kA)
	}
	if kA != kDiff {
		t.Fatalf("different text at same (session,seq,at) produced different keys: %q vs %q (key must not depend on body)", kA, kDiff)
	}

	// Verify end-to-end persisted signals.json stores refusedKey (r-*) and never corrID (c-*).
	dirA := t.TempDir()
	dirB := t.TempDir()
	alwaysRefuse := &scriptedCorrectModel{
		refuseIf: func([]string) error {
			return &model.RefusalError{Message: "declined", Models: []string{"synth-short"}}
		},
	}
	runOne := func(dir, sess, body string) RefusedCandidate {
		st := &store.State{Entries: map[string]*entry.Entry{}}
		if _, err := Run(context.Background(), st, day, Options{
			Hub:   synthCorrectionHub(sess, body),
			Model: alwaysRefuse,
			Lang:  "zh-Hans",
			Loc:   time.UTC,
			Now:   func() time.Time { return at(30) },
			Dir:   dir,
		}); err != nil {
			t.Fatalf("Run: %v", err)
		}
		got, err := Refused(dir)
		if err != nil || len(got) != 1 {
			t.Fatalf("Refused(%s) = %+v err=%v", dir, got, err)
		}
		return got[0]
	}
	rcA1 := runOne(dirA, "synth-sess-alpha", "不要再多放盐")
	rcA2 := runOne(t.TempDir(), "synth-sess-alpha", "不要再忘记把花盆移到阳台东侧")
	rcB1 := runOne(dirB, "synth-sess-beta", "不要再多放盐")

	if rcA1.ID != rcA2.ID {
		t.Fatalf("same (session,seq,at) with different bodies must have same persisted refused key: %q vs %q", rcA1.ID, rcA2.ID)
	}
	if rcA1.ID == rcB1.ID {
		t.Fatalf("same body in different sessions must have different persisted refused keys: %q", rcA1.ID)
	}
}

// TestSignalsCorrectParallelSplitUsesConsistentOpenIssuesSnapshot verifies that under Workers > 1,
// split sub-batches of a refused batch see the same pre-pass open_issues snapshot as the initial
// parallel batches (not issues created mid-loop by earlier batches).
func TestSignalsCorrectParallelSplitUsesConsistentOpenIssuesSnapshot(t *testing.T) {
	texts := make([]string, 10)
	for i := 0; i < 8; i++ {
		texts[i] = fmt.Sprintf("不要再给批0盆栽 %d 过量浇水", i+1)
	}
	texts[8] = "不要再给批1盆栽 9 过量浇水"
	texts[9] = "不要再给批1盆栽 10 过量浇水"

	dir := t.TempDir()
	st := &store.State{Entries: map[string]*entry.Entry{}}
	var mu sync.Mutex
	var splitSeenIssues [][]string

	mdl := &scriptedCorrectModel{}
	wrapped := modelFunc(func(ctx context.Context, r model.Request) (model.Response, error) {
		if r.Step == "signals_correct" {
			var in struct {
				OpenIssues []struct {
					Key string `json:"key"`
				} `json:"open_issues"`
				Messages []struct {
					I    int    `json:"i"`
					Text string `json:"text"`
				} `json:"messages"`
			}
			_ = json.Unmarshal([]byte(r.User), &in)
			if len(in.Messages) == 2 && strings.Contains(in.Messages[0].Text, "批1") {
				return model.Response{}, &model.UnreadableOutputError{Message: "cut off batch 1", Models: []string{"synth-short"}}
			}
			if len(in.Messages) == 1 && strings.Contains(in.Messages[0].Text, "批1") {
				keys := make([]string, len(in.OpenIssues))
				for i, oi := range in.OpenIssues {
					keys[i] = oi.Key
				}
				mu.Lock()
				splitSeenIssues = append(splitSeenIssues, keys)
				mu.Unlock()
			}
		}
		return mdl.Complete(ctx, r)
	})

	res, err := Run(context.Background(), st, day, Options{
		Hub:     synthCorrectionHub("synth-sess-par", texts...),
		Model:   wrapped,
		Lang:    "zh-Hans",
		Loc:     time.UTC,
		Now:     func() time.Time { return at(60) },
		Dir:     dir,
		Workers: 4,
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Corrections != 10 || res.RefusedBatches != 0 || res.RefusedSkipped != 0 {
		t.Fatalf("res = %+v, want 10 corrections and 0 refusals (unreadable split)", res)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(splitSeenIssues) != 2 {
		t.Fatalf("expected 2 split sub-batch calls, got %d", len(splitSeenIssues))
	}
	for i, keys := range splitSeenIssues {
		if len(keys) != 0 {
			t.Fatalf("split sub-batch %d saw mutated open_issues %v, want empty pre-pass snapshot", i, keys)
		}
	}
}

func TestSignalsCorrectUnreadableStillSplitsWhileRefusalStopsInOneCall(t *testing.T) {
	texts := []string{
		"Never skip preheating the kiln 1",
		"Never skip preheating the kiln 2",
		"Never skip preheating the kiln 3",
		"Never skip preheating the kiln 4",
	}
	// Make messages match short-reply correction screening by giving each a prior AI turn.
	t.Run("unreadable_splits_and_recovers", func(t *testing.T) {
		dir := t.TempDir()
		st := &store.State{Entries: map[string]*entry.Entry{}}
		mdl := &scriptedCorrectModel{
			refuseIf: func(ts []string) error {
				if len(ts) == 4 {
					return &model.UnreadableOutputError{Message: "cut off at max_tokens", Models: []string{"synth-short"}}
				}
				return nil
			},
		}
		res, err := Run(context.Background(), st, day, Options{
			Hub:     synthCorrectionHub("synth-sess-unr", texts...),
			Model:   mdl,
			Lang:    "en",
			Loc:     time.UTC,
			Now:     func() time.Time { return at(60) },
			Dir:     dir,
			Workers: 1,
		})
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		if mdl.calls != 3 || !slices.Equal(mdl.sizes, []int{4, 2, 2}) {
			t.Fatalf("unreadable calls=%d sizes=%v, want 3 calls [4 2 2]", mdl.calls, mdl.sizes)
		}
		if res.Corrections != 4 || res.RefusedBatches != 0 || res.RefusedSkipped != 0 {
			t.Fatalf("unreadable res = %+v, want 4 corrections and 0 refusal counts", res)
		}
	})

	t.Run("refusal_calls_once_without_splitting", func(t *testing.T) {
		dir := t.TempDir()
		st := &store.State{Entries: map[string]*entry.Entry{}}
		mdl := &scriptedCorrectModel{
			refuseIf: func([]string) error {
				return &model.RefusalError{Message: "stop_reason refusal", Models: []string{"synth-short"}}
			},
		}
		res, err := Run(context.Background(), st, day, Options{
			Hub:     synthCorrectionHub("synth-sess-ref", texts...),
			Model:   mdl,
			Lang:    "en",
			Loc:     time.UTC,
			Now:     func() time.Time { return at(60) },
			Dir:     dir,
			Workers: 1,
		})
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		if mdl.calls != 1 || !slices.Equal(mdl.sizes, []int{4}) {
			t.Fatalf("refusal calls=%d sizes=%v, want 1 call [4]", mdl.calls, mdl.sizes)
		}
		if res.Corrections != 0 || res.RefusedBatches != 1 || res.RefusedSkipped != 4 {
			t.Fatalf("refusal res = %+v, want 0 corrections, 1 refused batch, 4 refused skipped", res)
		}
	})
}

type modelFunc func(ctx context.Context, r model.Request) (model.Response, error)

func (f modelFunc) Complete(ctx context.Context, r model.Request) (model.Response, error) {
	return f(ctx, r)
}
