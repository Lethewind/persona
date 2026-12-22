package curate

// Regression tests and benchmarks for the 0.7.7 daily prefetch build-path CPU fix.
// All fixtures are synthetic; synthetic chat only content or names are used.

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
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/schema"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/stub"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/triage"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/voice"
)

// oldKnownMatch is the exact pre-0.7.7 predicate that lived inline in digestRequest
// (daily.go before the 0.7.7 fix). It is kept here as the equivalence oracle.
func oldKnownMatch(name string, speakers map[string]bool, text string) bool {
	return speakers[norm.Q(name)] || (utf8.RuneCountInString(name) >= 2 && norm.Contains(text, name))
}

// knownMatchCase is one name/text/speaker configuration compared against the old predicate.
type knownMatchCase struct {
	name         string
	speakerRaws  []string // raw speaker names whose canonical forms populate the speakers set
	text         string
	wantIncluded bool
}

func TestDailyKnownPeopleMatchesOldPredicate077(t *testing.T) {
	cases := []knownMatchCase{
		{name: "王小明", speakerRaws: []string{"王小明"}, text: "今天的讨论纪要", wantIncluded: true},
		// Speaker match is canonical: spaces and case are ignored by norm.Q.
		{name: "王小明", speakerRaws: []string{"王 小明"}, text: "", wantIncluded: true},
		{name: "SynthPol", speakerRaws: []string{"synthpol"}, text: "", wantIncluded: true},
		// Body substring with Han characters, exact canonical form.
		{name: "王小明", text: "王小明今天把接口文档补齐了", wantIncluded: true},
		// NFKC: full-width Latin name in the member list matches half-width text.
		{name: "ＳｙｎｔｈＰｏｌ", text: "SynthPol 的方案通过了评审", wantIncluded: true},
		// Case folding both sides.
		{name: "Pulsar Fauxley", text: "pulsar fauxley 也看一下这份文档", wantIncluded: true},
		// Punctuation inside/around the name is stripped by canonicalization.
		{name: "王小明", text: "王·小明 补充了一点", wantIncluded: true},
		{name: "王·小明", text: "王小明补充了一点", wantIncluded: true},
		// Single raw rune names are excluded from body matching (the >=2 rune gate),
		// even when the single canonical rune occurs in the text.
		{name: "明", text: "明天记得开会", wantIncluded: false},
		{name: "A", text: "plan A is ready", wantIncluded: false},
		// A >=2-rune name that canonicalizes to empty (pure punctuation) never matches via body.
		{name: "。。", text: "。。", wantIncluded: false},
		// The same punctuation-only name DOES match when it is a shown speaker (speakers[""]).
		{name: "。。", speakerRaws: []string{"。。"}, text: "whatever", wantIncluded: true},
		// Misses and the longer-name-in-shorter-text direction.
		{name: "张三丰", text: "李四和王五在开会", wantIncluded: false},
		{name: "王小明同学", text: "王小明在", wantIncluded: false},
		{name: "Cygnus Mockby", text: "Kappa Samplo and Pulsar Fauxley joined", wantIncluded: false},
	}
	for _, tc := range cases {
		speakers := map[string]bool{}
		for _, s := range tc.speakerRaws {
			speakers[norm.Q(s)] = true
		}
		k := &known{people: map[string]string{"p1": tc.name}}
		got := dailyKnownPeople([]string{"p1"}, k, speakers, tc.text)
		old := oldKnownMatch(tc.name, speakers, tc.text)
		if old != tc.wantIncluded {
			t.Fatalf("oracle expectation wrong for name=%q text=%q: old predicate=%v wantIncluded=%v",
				tc.name, tc.text, old, tc.wantIncluded)
		}
		included := len(got) == 1 && got[0].ID == "people/p1" && got[0].Name == tc.name && got[0].Type == "person"
		if included != tc.wantIncluded {
			t.Errorf("name=%q speakers=%v text=%q: dailyKnownPeople included=%v entities=%+v, old predicate=%v",
				tc.name, tc.speakerRaws, tc.text, included, got, old)
		}
	}
}

// TestDailyKnownPeopleOrderAndOneAppendPerMember checks the output slice follows
// u.Meta.People order with at most one entity per member, including mixed speaker/body hits.
func TestDailyKnownPeopleOrderAndOneAppendPerMember077(t *testing.T) {
	ids := []string{"p0", "p1", "p2", "p3"}
	k := &known{people: map[string]string{
		"p0": "甲一", // speaker hit
		"p1": "乙二", // body hit
		"p2": "丙三", // miss
		"p3": "丁四", // speaker + body (still one append)
	}}
	speakers := map[string]bool{norm.Q("甲一"): true, norm.Q("丁四"): true}
	text := "乙二在正文里，丁四也在正文里提到乙二"
	got := dailyKnownPeople(ids, k, speakers, text)
	wantIDs := []string{"people/p0", "people/p1", "people/p3"}
	if len(got) != len(wantIDs) {
		t.Fatalf("got %+v, want ids %v", got, wantIDs)
	}
	for i, want := range wantIDs {
		if got[i].ID != want {
			t.Errorf("position %d: got %s, want %s (full: %+v)", i, got[i].ID, want, got)
		}
	}
}

// synthUnit077 builds a synthetic unit with parsed/relabelled lines and the given member ids.
func synthUnit077(ref, kind, day string, people []string, lines ...string) (*Unit, triage.Decision) {
	u := &Unit{
		Ref:    ref,
		Entity: "chats",
		Day:    day,
		Meta:   kbsrc.Meta{ID: strings.TrimPrefix(ref, "chats/"), Kind: kind, Name: "synthetic-" + kind, People: people},
	}
	d := triage.Decision{Chat: ref, Shown: map[int]bool{}, Tier: triage.TierOwn}
	for i, s := range lines {
		l := voice.Relabel(norm.Parse(i+1, s))
		u.Lines = append(u.Lines, l)
		d.Shown[l.N] = true
	}
	return u, d
}

// TestDigestRequestKnownNamesIntegration077 exercises the optimized path through digestRequest and
// the serialized request: speaker hits, NFKC body hits, the single-rune exclusion and misses.
func TestDigestRequestKnownNamesIntegration077(t *testing.T) {
	c, _ := newCurator(t, nil, "shadow")
	names := map[string]string{"p1": "王小明", "p2": "ＳｙｎｔｈＰｏｌ", "p3": "明", "p4": "路人乙"}
	people := []string{"p1", "p2", "p3", "p4"}
	u, d := synthUnit077("chats/synth-big-077", "group", "2026-12-05", people,
		"09:00 王小明: 我先说一下今天的安排",
		"09:01 我: ＳｙｎｔｈＰｏｌ 的方案通过评审了",
		"09:02 我: 明天记得带电脑",
		"09:03 我: 路人甲今天请假",
	)
	k := &known{people: names, byName: map[string][]string{}}
	req, key := c.digestRequest(c.builder(u.Day, nil), u, d, nil, k)
	if len(key) == 0 {
		t.Fatal("empty key")
	}
	var in schema.DailyInput
	if err := json.Unmarshal([]byte(req.User), &in); err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, e := range in.Known {
		if e.Type == "person" {
			got[e.Name] = true
		}
	}
	for _, want := range []string{"王小明", "ＳｙｎｔｈＰｏｌ"} {
		if !got[want] {
			t.Errorf("expected known person %q in request Known: %+v", want, in.Known)
		}
	}
	for _, unwanted := range []string{"明", "路人乙"} {
		if got[unwanted] {
			t.Errorf("person %q must not be injected (single-rune gate / miss): %+v", unwanted, in.Known)
		}
	}
}

// TestDailyKeyMatchesDigestRequestKey077 verifies the lightweight prefetch key is byte-identical
// to the key digestRequest returns (the key digestWithTrack uses), and that two digestRequest builds
// of the same part produce the same requestKey. Covers small units, NFKC names and a unit large
// enough to be split into overlapping parts.
func TestDailyKeyMatchesDigestRequestKey077(t *testing.T) {
	c, _ := newCurator(t, nil, "shadow")
	owner := []string{"我"}
	b := c.builder("2026-11-05", owner)

	type shape struct {
		u *Unit
		d triage.Decision
		k *known
	}
	u1, d1 := d8unit("chats/grp-key", "group",
		"09:00 Kappa Samplo: 接口文档我今晚补齐", "09:01 我: 好的，Pulsar Fauxley 也看一下")
	shapes := []shape{{u: u1, d: d1, k: d8known()}}

	// NFKC / punctuation shape with a custom known table.
	names := map[string]string{"p1": "王小明", "p2": "ＳｙｎｔｈＰｏｌ", "p3": "明"}
	u2, d2 := synthUnit077("chats/synth-key", "group", "2026-12-05", []string{"p1", "p2", "p3"},
		"09:00 王小明: 开始", "09:01 我: ＳｙｎｔｈＰｏｌ 和王·小明 都在", "09:02 我: 明天再说")
	shapes = append(shapes, shape{u: u2, d: d2, k: &known{people: names, byName: map[string][]string{}}})

	// Recording (speech-to-text) unit: the <=1 KiB lexicon injection path must keep the
	// lightweight key and the two full-build requestKeys identical as well.
	recU, recD := synthUnit077("recordings/synth-rec-077", "recording", "2026-12-05", []string{"p1"},
		"09:00 我: 这是一段合成录音转写，提到合成词表锚点")
	shapes = append(shapes, shape{u: recU, d: recD, k: &known{people: map[string]string{"p1": "合成词表锚点"}, byName: map[string][]string{}}})

	// Large unit that dailyParts splits into multiple overlapping parts.
	var bigLines []string
	filler := "今天的接口评审推迟到下午，大家记得提前看文档并把测试跑完再提交，不要在群里刷屏。"
	for i := 0; i < 420; i++ {
		speaker := "Kappa Samplo"
		if i%3 == 0 {
			speaker = "我"
		}
		bigLines = append(bigLines, fmt.Sprintf("%02d:%02d %s: %s #%d", (i/60)%24, i%60, speaker, filler, i))
	}
	u3, d3 := d8unit("chats/grp-big-key", "group", bigLines...)
	shapes = append(shapes, shape{u: u3, d: d3, k: d8known()})

	partsChecked := 0
	for _, sh := range shapes {
		for _, p := range dailyParts(sh.u, sh.d) {
			partsChecked++
			light := dailyDoneKeyWithLang(c.language(), sh.u, p.d, sh.k)
			req, fullKey := c.digestRequest(b, sh.u, p.d, owner, sh.k)
			if light != fullKey {
				t.Errorf("key drift for %s part=%q: lightweight=%s digestRequest=%s", sh.u.Ref, p.part, light, fullKey)
			}
			req2, fullKey2 := c.digestRequest(b, sh.u, p.d, owner, sh.k)
			if fullKey2 != fullKey {
				t.Errorf("digestRequest key unstable across builds for %s part=%q: %s vs %s", sh.u.Ref, p.part, fullKey, fullKey2)
			}
			if rk1, rk2 := requestKey(req), requestKey(req2); rk1 != rk2 {
				t.Errorf("requestKey unstable across builds for %s part=%q: %s vs %s", sh.u.Ref, p.part, rk1, rk2)
			}
		}
	}
	if partsChecked < 3 {
		t.Fatalf("expected several parts checked (including a split unit), got %d", partsChecked)
	}
}

// captureModel077 records every request it is asked and delegates answers to an inner model.
type captureModel077 struct {
	mu    sync.Mutex
	got   []model.Request
	inner model.Model
}

func (m *captureModel077) Complete(ctx context.Context, r model.Request) (model.Response, error) {
	m.mu.Lock()
	m.got = append(m.got, r)
	m.mu.Unlock()
	return m.inner.Complete(ctx, r)
}

func (m *captureModel077) keys() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]string, 0, len(m.got))
	for _, r := range m.got {
		out = append(out, requestKey(r))
	}
	return out
}

// runPrefetch077 drives the bounded-window prefetch with a metered sink over the store, consumes
// every undone part through Complete/Advance just like Stage 2, closes the window, and captures logs.
func runPrefetch077(t *testing.T, c *Curator, day string, admitted []triage.Decision, byRef map[string]*Unit, k *known) []string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var logs []string
	c.Logf = func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }
	metered := &model.Metered{Model: c.Model, Usage: c.St, Day: day}
	b := c.builder(day, nil)
	pw := c.newPrefetchWindow(ctx, day, metered, admitted, byRef, b, nil, k, nil, nil, nil, prefetchOpts{})
	if pw == nil {
		t.Fatal("newPrefetchWindow returned nil")
	}
	seq := 0
	for _, d := range admitted {
		u := byRef[d.Chat]
		for _, p := range dailyParts(u, d) {
			req, key := c.digestRequest(b, u, p.d, nil, k)
			done, err := c.St.DoneHas(key)
			if err != nil {
				t.Fatal(err)
			}
			if done {
				if err := pw.waitProducer(ctx); err != nil {
					t.Fatal(err)
				}
			} else {
				if _, err := pw.Complete(ctx, req); err != nil {
					t.Fatal(err)
				}
			}
			pw.Advance(seq)
			seq++
		}
	}
	if err := pw.waitProducer(ctx); err != nil {
		t.Fatal(err)
	}
	pw.Close()
	return logs
}

// TestPrefetchRequestKeysEqualSequentialBuild077 proves the request identities prefetch sends are
// byte-identical to the ones digestWithTrack builds via digestRequest (the prefetched cache lookup
// key), so the early key split cannot desynchronize the two passes.
func TestPrefetchRequestKeysEqualSequentialBuild077(t *testing.T) {
	c, _ := newCurator(t, &stub.Model{}, "shadow")
	c.Workers = 2
	cap := &captureModel077{inner: &stub.Model{}}
	c.Model = cap
	day := "2026-11-05"
	k := d8known()
	u1, d1 := d8unit("chats/pf-key-1", "group",
		"09:00 Kappa Samplo: 接口文档我今晚补齐", "09:01 我: 好的，Pulsar Fauxley 也看一下")
	u2, d2 := d8unit("chats/pf-key-2", "dm",
		"10:00 Pulsar Fauxley: 明天的会议改到三点", "10:01 我: 收到，Cygnus Mockby 那边我通知")
	admitted := []triage.Decision{d1, d2}
	byRef := map[string]*Unit{d1.Chat: u1, d2.Chat: u2}
	logs := runPrefetch077(t, c, day, admitted, byRef, k)

	captured := map[string]bool{}
	for _, rk := range cap.keys() {
		captured[rk] = true
	}
	if len(captured) != 2 {
		t.Fatalf("prefetch captured %d distinct request keys (%v), want 2", len(captured), cap.keys())
	}
	// Rebuild exactly what digestWithTrack builds for every part and compare identities.
	rebuilt := map[string]bool{}
	b := c.builder(day, nil)
	for _, pair := range []struct {
		u *Unit
		d triage.Decision
	}{{u1, d1}, {u2, d2}} {
		for _, p := range dailyParts(pair.u, pair.d) {
			req, key := c.digestRequest(b, pair.u, p.d, nil, k)
			if dailyDoneKeyWithLang(c.language(), pair.u, p.d, k) != key {
				t.Fatalf("lightweight key drift for %s", pair.u.Ref)
			}
			rebuilt[requestKey(req)] = true
		}
	}
	for rk := range rebuilt {
		if !captured[rk] {
			t.Errorf("sequential-built requestKey %s was not among prefetch requests", rk)
		}
	}
	for rk := range captured {
		if !rebuilt[rk] {
			t.Errorf("prefetch requestKey %s has no sequential-built counterpart", rk)
		}
	}
	joined := strings.Join(logs, "\n")
	if !strings.Contains(joined, "prefetched ") {
		t.Errorf("expected prefetched summary log, got:\n%s", joined)
	}
	if strings.Contains(joined, "prefetch-build done") {
		t.Errorf("batch prefetch-build done log must not be emitted by streaming window, got:\n%s", joined)
	}
}

// TestPrefetchEarlyDoneHasSkips077 verifies a part whose Done key already exists is skipped before
// digestRequest (no model request) and counted as skipped_done in the build log.
func TestPrefetchEarlyDoneHasSkips077(t *testing.T) {
	c, _ := newCurator(t, &stub.Model{}, "shadow")
	c.Workers = 2
	cap := &captureModel077{inner: &stub.Model{}}
	c.Model = cap
	day := "2026-11-05"
	k := d8known()
	u, d := d8unit("chats/pf-done-077", "group",
		"09:00 Kappa Samplo: 这条已经读过", "09:01 我: 好的")
	key := dailyDoneKeyWithLang(c.language(), u, d, k)
	c.St.PutDone(&store.Done{Key: key, Step: "daily", Chat: u.Ref, Day: u.Day})
	admitted := []triage.Decision{d}
	byRef := map[string]*Unit{d.Chat: u}
	logs := runPrefetch077(t, c, day, admitted, byRef, k)
	if len(cap.got) != 0 {
		t.Errorf("done unit must make zero prefetch model calls, got %d", len(cap.got))
	}
	joined := strings.Join(logs, "\n")
	if !strings.Contains(joined, "skipped_done=1") {
		t.Errorf("build log must report skipped_done=1, got:\n%s", joined)
	}
	// Control: the same unit without the Done record is built and called.
	c2, _ := newCurator(t, &stub.Model{}, "shadow")
	c2.Workers = 2
	cap2 := &captureModel077{inner: &stub.Model{}}
	c2.Model = cap2
	runPrefetch077(t, c2, day, admitted, byRef, k)
	if len(cap2.got) != 1 {
		t.Errorf("undone unit must make exactly 1 prefetch call, got %d", len(cap2.got))
	}
}

// TestLedgerDigestMemoEquivalence077 proves the mtime+size memo returns exactly the fresh-load
// Digest bytes, serves repeats from the cache, and reloads after the ledger file changes. It also
// checks digestRequest output stays byte-stable across repeated builds with a cached ledger.
func TestLedgerDigestMemoEquivalence077(t *testing.T) {
	c, _ := newCurator(t, &stub.Model{}, "shadow")
	dir := c.St.Dir

	if got := c.ledgerDigest(); got != "" {
		t.Fatalf("missing ledger file digest = %q, want empty", got)
	}
	rule := func(id, text string) *ledger.LedgerRule {
		return &ledger.LedgerRule{ID: id, Kind: ledger.KindRule, Status: ledger.StatusActive, Scope: "global", Text: text}
	}
	ls := ledger.NewState()
	ls.Rules = map[string]*ledger.LedgerRule{"lr-test-1": rule("lr-test-1", "部署前先跑冒烟测试")}
	if err := ledger.SaveState(dir, ls); err != nil {
		t.Fatal(err)
	}
	want1 := c.loadLedger().Digest(ledger.DefaultDigestMaxRules)
	got1 := c.ledgerDigest()
	if got1 != want1 || !strings.Contains(got1, "lr-test-1") {
		t.Fatalf("memo digest %q != fresh digest %q", got1, want1)
	}
	if got2 := c.ledgerDigest(); got2 != got1 {
		t.Fatal("second ledgerDigest call must serve the cached bytes")
	}

	// Replace the ledger with different content and force a distinct mtime (coarse filesystems /
	// fast writes must not make the memo serve stale bytes).
	ls2 := ledger.NewState()
	ls2.Rules = map[string]*ledger.LedgerRule{
		"lr-test-1": rule("lr-test-1", "部署前必须先跑全量测试"),
		"lr-test-2": rule("lr-test-2", "装罐前先检查果酱瓶口"),
	}
	if err := ledger.SaveState(dir, ls2); err != nil {
		t.Fatal(err)
	}
	future := time.Now().Add(2 * time.Hour)
	if err := os.Chtimes(filepath.Join(dir, ledger.File), future, future); err != nil {
		t.Fatal(err)
	}
	want2 := c.loadLedger().Digest(ledger.DefaultDigestMaxRules)
	got3 := c.ledgerDigest()
	if got3 != want2 {
		t.Fatalf("after change memo digest %q != fresh digest %q", got3, want2)
	}
	if got3 == got1 {
		t.Fatal("memo did not invalidate after ledger-state.json changed")
	}

	// digestRequest embeds the memoized digest and is byte-stable across builds.
	k := d8known()
	u, d := d8unit("chats/ledger-memo-077", "group",
		"09:00 Kappa Samplo: 部署流程", "09:01 我: 按规则来")
	b := c.builder(u.Day, nil)
	reqA, _ := c.digestRequest(b, u, d, nil, k)
	reqB, _ := c.digestRequest(b, u, d, nil, k)
	if reqA.User != reqB.User {
		t.Fatal("digestRequest User bytes differ across repeated builds with stable ledger")
	}
	if !strings.Contains(reqA.User, "lr-test-2") {
		t.Fatalf("request must inject the current cached ledger digest: %s", reqA.User)
	}
}

// buildBigGroup077 constructs the synthetic worst-case shape: nMembers distinct member names and a
// ~64 KiB assembled body whose filler does not name most members (the old code re-canonicalized the
// whole body per member). Two members are anchored as speakers in the returned speakers set and three
// more are embedded in the body, so the loops have anchored results.
func buildBigGroup077(nMembers, bodyBytes int) ([]string, *known, map[string]bool, string) {
	ids := make([]string, nMembers)
	people := make(map[string]string, nMembers)
	speakers := map[string]bool{}
	for i := 0; i < nMembers; i++ {
		id := fmt.Sprintf("p%04d", i)
		ids[i] = id
		name := fmt.Sprintf("群成员%03d", i)
		people[id] = name
		if i < 2 {
			speakers[norm.Q(name)] = true // two speakers
		}
	}
	filler := "今天的接口评审推迟到下午，大家记得提前看文档并把测试跑完再提交，不要在群里刷屏。"
	var b strings.Builder
	for b.Len() < bodyBytes {
		b.WriteString(filler)
	}
	// Anchor three body mentions (members 2..4) so the substring path has hits.
	b.WriteString(fmt.Sprintf(" 群成员%03d 负责跟进，群成员%03d 复核，群成员%03d 补充细节。", 2, 3, 4))
	text := b.String()
	k := &known{people: people, byName: map[string][]string{}}
	return ids, k, speakers, text
}

// TestBigGroupKnownPeopleScale077 is the functional scale guard for the optimized path: 500 members
// x ~64 KiB body must complete quickly and keep the five anchored matches in the pure helper.
// Timing is logged for PR evidence; the bound is deliberately generous for -race/CI machines.
func TestBigGroupKnownPeopleScale077(t *testing.T) {
	ids, k, speakers, text := buildBigGroup077(500, 64<<10)
	start := time.Now()
	got := dailyKnownPeople(ids, k, speakers, text)
	elapsed := time.Since(start)
	t.Logf("dailyKnownPeople 500 members x %d body bytes: %d entities in %s", len(text), len(got), elapsed)
	if len(got) != 5 {
		t.Fatalf("anchored matches = %d, want 5: %+v", len(got), got)
	}
	if elapsed > 10*time.Second {
		t.Fatalf("optimized big-group match took %s, above the 10s guard", elapsed)
	}

	// End-to-end through digestRequest on a unit carrying the same shape as one long shown line.
	// The request's speaker set comes from the line itself ("我"), so only the three body-anchored
	// members (2..4) are injected here; the two fixture speakers are not line speakers in this unit.
	c, _ := newCurator(t, &stub.Model{}, "shadow")
	longLine := voice.Relabel(norm.Parse(1, "09:00 我: "+text))
	u := &Unit{
		Ref:    "chats/big-group-077",
		Entity: "chats",
		Day:    "2026-12-05",
		Meta:   kbsrc.Meta{ID: "big-group-077", Kind: "group", Name: "synthetic-big-group", People: ids},
		Lines:  []norm.Line{longLine},
	}
	d := triage.Decision{Chat: u.Ref, Shown: map[int]bool{1: true}, Tier: triage.TierOwn}
	start = time.Now()
	req, key := c.digestRequest(c.builder(u.Day, nil), u, d, nil, k)
	elapsedReq := time.Since(start)
	t.Logf("digestRequest big group (500 members, %d body bytes) in %s, key=%s, user=%d bytes",
		len(text), elapsedReq, key[:8], len(req.User))
	if elapsedReq > 15*time.Second {
		t.Fatalf("digestRequest big group took %s, above the 15s guard", elapsedReq)
	}
	var in schema.DailyInput
	if err := json.Unmarshal([]byte(req.User), &in); err != nil {
		t.Fatal(err)
	}
	personCount := 0
	for _, e := range in.Known {
		if e.Type == "person" {
			personCount++
		}
	}
	if personCount != 3 {
		t.Errorf("digestRequest injected %d people, want 3 (body-anchored members 2..4)", personCount)
	}
}

// BenchmarkKnownPeopleOldLoop077 times the pre-0.7.7 per-member norm.Contains loop on the
// 500-member x ~64 KiB worst case. Run together with BenchmarkKnownPeopleNewLoop077 on a Linux
// amd64 CI runner to quantify the speedup; the measured comparison is recorded in the 0.7.7 PR.
func BenchmarkKnownPeopleOldLoop077(b *testing.B) {
	ids, k, speakers, text := buildBigGroup077(500, 64<<10)
	b.ReportAllocs()
	b.ResetTimer()
	sink := 0
	for i := 0; i < b.N; i++ {
		for _, pid := range ids {
			name := k.people[pid]
			if name != "" && (speakers[norm.Q(name)] || (utf8.RuneCountInString(name) >= 2 && norm.Contains(text, name))) {
				sink++
			}
		}
	}
	if sink == 0 {
		b.Fatal("no matches")
	}
}

// BenchmarkKnownPeopleNewLoop077 times the optimized dailyKnownPeople on the same fixture.
func BenchmarkKnownPeopleNewLoop077(b *testing.B) {
	ids, k, speakers, text := buildBigGroup077(500, 64<<10)
	b.ReportAllocs()
	b.ResetTimer()
	sink := 0
	for i := 0; i < b.N; i++ {
		sink += len(dailyKnownPeople(ids, k, speakers, text))
	}
	if sink == 0 {
		b.Fatal("no matches")
	}
}
