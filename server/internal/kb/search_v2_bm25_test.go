package kb

import (
	"math"
	"slices"

	"strings"
	"sync"
	"testing"
	"time"
)

func TestV2BM25Tokens(t *testing.T) {
	for _, tc := range []struct {
		text string
		want []string
	}{
		{"iOS北极星，API_v2.42", []string{"ios", "北极", "极星", "api", "v2", "42"}},
		{"周报周报，周 报", []string{"周报", "报周", "周报", "周", "报"}},
		{"Ｖ２ Release-release CAFÉ cafe\u0301", []string{"v2", "release", "release", "café", "café"}},
		{" \t。💡!!!\xff", nil},
	} {
		if got := v2Tokens(tc.text); !slices.Equal(got, tc.want) {
			t.Errorf("v2Tokens(%q) = %q, want %q", tc.text, got, tc.want)
		}
	}
}

func checkV2BM25(t *testing.T, lex *v2Lex, query string, ids ...int) []v2Rank {
	t.Helper()
	hits := lex.rank(query)
	if len(hits) != len(ids) {
		t.Fatalf("rank(%q) = %+v, want rows %v", query, hits, ids)
	}
	for i, hit := range hits {
		if hit.id != ids[i] || !(hit.score > 0) || math.IsInf(hit.score, 0) ||
			i > 0 && hits[i-1].score < hit.score {
			t.Fatalf("rank(%q) = %+v, want finite descending scores for rows %v", query, hits, ids)
		}
	}
	return hits
}

func TestV2BM25Bilingual(t *testing.T) {
	rows := []rankSample{
		{text: "iOS发布计划"},
		{text: "ios发布计划"},
		{text: "iOS roadmap"},
		{text: "发布"},
		{path: "docs/iOS", text: "biosecurity"},
		{text: "发，布"},
	}
	lex := newV2Lex(rows)
	checkV2BM25(t, lex, "发布", 3, 0, 1)
	checkV2BM25(t, lex, "发", 5, 3, 0, 1)
	checkV2BM25(t, lex, "IOS", 2, 0, 1)
	checkV2BM25(t, lex, "iOS发布", 0, 1, 2, 3)
	checkV2BM25(t, lex, "missing")
	checkV2BM25(t, lex, "   !?")
	checkV2BM25(t, newV2Lex(nil), "发布")
	checkV2BM25(t, newV2Lex([]rankSample{{}, {text: "   "}}), "ios")
}

func TestV2BM25Fields(t *testing.T) {
	lex := newV2Lex([]rankSample{
		{path: "docs/a.json", text: `"content": "orbit"`},
		{path: "docs/b.json", text: `  "summary": "orbit",`},
		{path: "docs/c.json", text: `"title": "orbit",`},
		{path: "docs/d.json", text: `{"title":"other","content":"orbit"}`},
		{path: "docs/e.md", text: "## Orbit"},
		{path: "docs/f/summary.md", text: "orbit"},
		{path: "docs/g.json", text: `{"name":"orbit","one_line":"orbit","note":"orbit"}`},
		{path: "docs/h.json", text: `{"name":"orb\u0069t","note":"` + strings.Repeat("other ", 100) + `"}`},
	})
	hits := checkV2BM25(t, lex, "orbit", 6, 2, 4, 7, 1, 5, 0, 3)
	if hits[1].score != hits[3].score || hits[6].score != hits[7].score {
		t.Fatalf("unrelated fields changed the contribution: %+v", hits)
	}
	checkV2BM25(t, lex, "title")
	checkV2BM25(t, newV2Lex([]rankSample{{path: "docs/a.json", text: `{"title": "unfinished`}}), "unfinished", 0)
}

func TestV2BM25FrequencyAndLength(t *testing.T) {
	lex := newV2Lex([]rankSample{
		{text: "orbit lake lake lake"},
		{text: "orbit orbit lake lake"},
		{text: "orbit orbit orbit lake"},
		{text: "orbit lake lake lake lake lake lake lake"},
	})
	hits := checkV2BM25(t, lex, "orbit", 2, 1, 0, 3)
	first, second, third := hits[2].score, hits[1].score, hits[0].score
	if third-second >= second-first || first <= hits[3].score {
		t.Fatalf("expected saturation and a length penalty: %+v", hits)
	}
	// Four rows with this term, mean length five, two occurrences in four words.
	tf := 2 / (1 - 0.65 + 0.65*4/5)
	want := math.Log1p(0.5/4.5) * 2.2 * tf / (1.2 + tf)
	if math.Abs(second-want) > 1e-12 {
		t.Fatalf("score = %.15g, want %.15g", second, want)
	}
}

func TestV2BM25CrossFieldFrequency(t *testing.T) {
	lex := newV2Lex([]rankSample{
		{path: "a.json", text: `{"title":"orbit","minutes":"orbit","content":"orbit orbit"}`},
		{path: "b.json", text: `{"title":"other","minutes":"other","content":"other other"}`},
	})
	hits := checkV2BM25(t, lex, "orbit", 0)
	// One matching row out of two. Normalize each field separately and
	// combine the weighted counts before applying saturation once.
	tf := 4.0 + 2.0 + 2*1.0
	want := math.Log(2) * 2.2 * tf / (1.2 + tf)
	if math.Abs(hits[0].score-want) > 1e-12 {
		t.Fatalf("combined score = %.15g, want %.15g", hits[0].score, want)
	}
}

func TestV2BM25RareAndRepeatedTerms(t *testing.T) {
	lex := newV2Lex([]rankSample{
		{text: "common common"},
		{text: "common one"},
		{text: "common two"},
		{text: "rare one"},
	})
	hits := checkV2BM25(t, lex, "common rare", 3, 0, 1, 2)
	if got := lex.rank("RARE rare common missing"); !slices.Equal(got, hits) {
		t.Fatalf("duplicate or missing query terms changed scores: %+v vs %+v", got, hits)
	}
}

func TestV2BM25SourceAndTime(t *testing.T) {
	now := time.Now()
	lex := newV2Lex([]rankSample{
		{path: "chats/a/messages/day.md", text: "orbit"},
		{path: "docs/a.json", text: "orbit"},
		{path: "docs/b.json", text: "orbit", at: now.Add(-365 * 24 * time.Hour)},
		{path: "docs/c.json", text: "orbit", at: now.Add(-24 * time.Hour)},
		{path: "chats/b/messages/day.md", text: "orbit", at: now.Add(time.Hour)},
		{path: "chats/c/messages/day.md", text: "orbit", at: now.Add(365 * 24 * time.Hour)},
	})
	hits := checkV2BM25(t, lex, "orbit", 3, 4, 5, 2, 1, 0)
	if hits[1].score != hits[2].score || hits[0].score > 1.3*hits[5].score {
		t.Fatalf("source or time boost exceeds its bounds: %+v", hits)
	}
}

func TestV2BM25ConcurrentReads(t *testing.T) {
	rows := []rankSample{{text: "orbit"}, {text: "orbit release"}, {text: "release"}}
	lex := newV2Lex(rows)
	clear(rows)
	var group sync.WaitGroup
	for range 8 {
		group.Go(func() {
			for range 25 {
				a := lex.rank("orbit")
				b := lex.rank("orbit release")
				if len(a) != 2 || a[0].id != 0 || len(b) != 3 || b[0].id != 1 {
					t.Errorf("unexpected results: %+v, %+v", a, b)
					return
				}
				a[0], b[0] = v2Rank{id: -1}, v2Rank{id: -1}
			}
		})
	}
	group.Wait()
}

type rankSample struct {
	path, text string
	at         time.Time
}

func sampleSnap(input []rankSample) *v2Snapshot {
	snap := &v2Snapshot{files: make([]v2File, len(input)), rows: make([]v2Row, len(input))}
	for id, r := range input {
		p := &v2Parsed{raw: r.text, lines: make([]v2Line, 1)}
		p.parse(r.path)
		snap.files[id] = v2File{rel: r.path, parsed: p, at: r.at, first: id, end: id + 1}
		snap.rows[id] = v2Row{fileIdx: uint16(id), lineIdx: 0}
	}
	return snap
}
func newV2Lex(input []rankSample) *v2Lex { return buildV2Lex(sampleSnap(input)) }
func newV2Graph(input []rankSample) *v2Graph {
	x := sampleSnap(input)
	x.build()
	return x.graph
}

func v2Tokens(s string) []string          { return v2LexTokens(nil, v2Normalize(s), false) }
func (lex *v2Lex) rank(s string) []v2Rank { return lex.scores(prepareV2Query(s).terms, 1) }
func (g *v2Graph) rank(s string) []v2Rank { return g.scores(prepareV2Query(s)) }

func TestHybridSubwordEvidence(t *testing.T) {
	e, dir := tierTestEngine(t)
	tierWrite(t, dir, "topics/library/summary.md", "借阅后按期归还\n借伞\n")
	got := e.SearchTieredText("借还书", true, 10, nil)
	if !strings.Contains(got, "借阅后按期归还") || strings.Contains(got, "借伞") {
		t.Fatal(got)
	}
}

func TestV2BM25MultiFieldOverflow(t *testing.T) {
	const totalRows = int(v2PostingMultiOverIdx) + 64
	var b strings.Builder
	for i := range totalRows {
		if i > 0 {
			b.WriteByte('\n')
		}
		if i == totalRows-1 {
			b.WriteString(`{"title":"orbit","summary":"orbit","content":"orbit orbit"}`)
		} else {
			b.WriteString(`{"title":"orbit","content":"orbit"}`)
		}
	}
	p := &v2Parsed{raw: b.String(), lines: make([]v2Line, totalRows)}
	if !p.parse("docs/overflow.json") {
		t.Fatal("parse failed")
	}
	snap := &v2Snapshot{
		files: []v2File{{rel: "docs/overflow.json", parsed: p, first: 0, end: totalRows}},
		rows:  make([]v2Row, totalRows),
	}
	for i := range snap.rows {
		snap.rows[i] = v2Row{fileIdx: 0, lineIdx: uint32(i)}
	}
	lex := buildV2Lex(snap)
	sh := &lex.shards[v2ShardHash("orbit")]
	if len(sh.multi) != int(v2PostingMultiOverIdx) || len(sh.multiOverflow) != 64 {
		t.Fatalf("multi=%d overflow=%d, want %d and 64", len(sh.multi), len(sh.multiOverflow), v2PostingMultiOverIdx)
	}
	hits := lex.rank("orbit")
	if len(hits) != totalRows || hits[0].id != totalRows-1 {
		t.Fatalf("got %d hits, top=%+v, want %d with top row %d", len(hits), hits[:min(3, len(hits))], totalRows, totalRows-1)
	}
}
