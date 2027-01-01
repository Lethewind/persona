package curate

import (
	"bytes"
	"fmt"
	"log"
	"maps"
	"math/rand"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// refQuoteEventKey, refOverlapTwin and refPrimaryDomains are the original full-sort implementations.
func refQuoteEventKey(day, ref, quote string) string {
	d := strings.TrimSpace(day)
	if len(d) >= 10 {
		d = d[:10]
	}
	r := strings.TrimSpace(ref)
	q := norm.Q(quote)
	if d == "" || r == "" || q == "" {
		return ""
	}
	return d + "\x00" + r + "\x00" + q
}

func refOverlapTwin(s *store.State, pool map[string]*entry.Entry, e *entry.Entry) *entry.Entry {
	if e == nil || e.Grain != entry.Action || s.EntryEvidenceCount(e) == 0 || len(pool) == 0 {
		return nil
	}
	type at struct {
		ref, day string
		n        int
	}
	lines := map[at]bool{}
	quotes := map[string]bool{}
	for _, x := range s.EntryEvidence(e) {
		if x.N > 0 {
			lines[at{x.Ref, x.Day, x.N}] = true
		}
		if k := refQuoteEventKey(x.Day, x.Ref, s.QuoteOf(x)); k != "" {
			quotes[k] = true
		}
	}
	if len(lines) == 0 && len(quotes) == 0 {
		return nil
	}
	for _, id := range sortedKeys(pool) {
		o := pool[id]
		if o == nil || o.Grain != entry.Action || o.Facet != e.Facet || o.Person != e.Person || o.Deleted || !o.Live() {
			continue
		}
		oEv := s.EntryEvidence(o)
		sameLine := slices.ContainsFunc(oEv, func(x entry.Evidence) bool { return lines[at{x.Ref, x.Day, x.N}] })
		sameQuote := len(quotes) > 0 && slices.ContainsFunc(oEv, func(x entry.Evidence) bool {
			return quotes[refQuoteEventKey(x.Day, x.Ref, s.QuoteOf(x))]
		})
		if (!sameLine && !sameQuote) || entry.ToolErrorKey(o) != "" {
			continue
		}
		if norm.Jaccard(o.Text, e.Text) >= overlapSame || (sameQuote && norm.Q(o.Choice) != "" && norm.Q(o.Choice) == norm.Q(e.Choice)) {
			return o
		}
	}
	return nil
}

func refPrimaryDomains(st *store.State, day, ref string) map[string]string {
	out := map[string]string{}
	if st == nil || day == "" || ref == "" {
		return out
	}
	d := day
	if len(d) >= 10 {
		d = d[:10]
	}
	for _, id := range sortedKeys(st.Entries) {
		e := st.Entries[id]
		if e == nil || !e.Live() || (e.Domain != entry.Work && e.Domain != entry.Life) {
			continue
		}
		if e.First != "" && d < e.First {
			continue
		}
		if e.Last != "" && d > e.Last {
			continue
		}
		for _, ev := range st.EntryEvidence(e) {
			evDay := strings.TrimSpace(ev.Day)
			if len(evDay) >= 10 {
				evDay = evDay[:10]
			}
			if evDay != d || strings.TrimSpace(ev.Ref) != ref {
				continue
			}
			if k := refQuoteEventKey(evDay, ev.Ref, st.QuoteOf(ev)); k != "" {
				if prev, exists := out[k]; !exists || (prev != entry.Work && e.Domain == entry.Work) {
					out[k] = e.Domain
				}
			}
		}
	}
	return out
}

// denseTwinEntry draws from tiny value sets so lines, quotes, texts and choices collide often, with untidy days and refs.
func denseTwinEntry(r *rand.Rand) *entry.Entry {
	pick := func(xs ...string) string { return xs[r.Intn(len(xs))] }
	e := &entry.Entry{
		ID: fmt.Sprintf("e-%07d", r.Intn(10_000_000)), Grain: entry.Action, Status: entry.Candidate, Origin: entry.Behavior,
		Facet:  []entry.Facet{entry.Judgement, entry.Judgement, entry.Tools}[r.Intn(3)],
		Text:   pick("run the regression tests first", "Run the regression TESTS first!", "run regression tests before release", "check the rollback script", ""),
		Choice: pick("", "run tests", "Run  tests.", "check"), Domain: pick(entry.Work, entry.Life, entry.Life, ""),
	}
	for j := r.Intn(5); j > 0; j-- {
		e.Evidence = append(e.Evidence, entry.Evidence{Source: entry.SrcChat, N: r.Intn(4),
			Ref:   pick("chats/chat-1", "chats/chat-1", "chats/chat-2", " chats/chat-1 ", "", "c\x00chats/chat-1"),
			Day:   pick("2026-12-06", "2026-12-06", "2026-12-05", " 2026-12-06", "2026-12-06T09:00", "2026", "", "2026\x00c"),
			Quote: pick("tests first", "Tests, first.", "ROLLBACK", "rollback", "", "...")})
	}
	if r.Intn(3) == 0 {
		e.First, e.Last = pick("2026-12-05", "2026-12-06", ""), pick("2026-12-05", "2026-12-06", "")
	}
	switch r.Intn(20) {
	case 0:
		e.Deleted = true
	case 1:
		e.Status = entry.Retired
	case 2:
		e.MergedInto = "e-other"
	case 3:
		e.Grain = entry.Class
	case 4:
		e.Person = "person:user-1"
	case 5, 6:
		e.Flags = []string{entry.ToolErrorFlagPrefix + "exit-128"}
	}
	return e
}

func denseTwinLibrary(r *rand.Rand, n int) map[string]*entry.Entry {
	pool := map[string]*entry.Entry{}
	for range n {
		e := denseTwinEntry(r)
		pool[e.ID] = e
	}
	return pool
}

func TestOverlapTwinMatchesFullSort(t *testing.T) {
	r := rand.New(rand.NewSource(3))
	found, several := 0, 0
	for round := range 4000 {
		s := &store.State{Entries: denseTwinLibrary(r, r.Intn(40))}
		if r.Intn(5) == 0 {
			s.Entries["a-nil"] = nil
		}
		for range 4 {
			e := denseTwinEntry(r)
			want, got := refOverlapTwin(s, s.Entries, e), overlapTwinInMap(s, s.Entries, e)
			if want != got {
				t.Fatalf("round %d: want %+v, got %+v for %+v", round, want, got, e)
			}
			if want != nil {
				found++
				rest := maps.Clone(s.Entries)
				delete(rest, want.ID)
				if refOverlapTwin(s, rest, e) != nil {
					several++
				}
			}
		}
	}
	if found < 1000 || several < 500 {
		t.Fatalf("weak inputs: %d twins, %d with several matches", found, several)
	}
}

func TestPrimaryDomainsMatchFullSort(t *testing.T) {
	r := rand.New(rand.NewSource(4))
	keys := 0
	for round := range 3000 {
		s := &store.State{Entries: denseTwinLibrary(r, r.Intn(40))}
		if r.Intn(5) == 0 {
			s.Entries["a-nil"] = nil
		}
		for _, day := range []string{"2026-12-06", "2026-12-05", "2026-12-06T10:00", "2026", ""} {
			for _, ref := range []string{"chats/chat-1", "chats/chat-2", ""} {
				want, got := refPrimaryDomains(s, day, ref), existingPrimaryDomainsForUnit(s, day, ref)
				if !maps.Equal(want, got) {
					t.Fatalf("round %d, %q %q: want %v, got %v", round, day, ref, want, got)
				}
				keys += len(want)
			}
		}
	}
	if keys < 1000 {
		t.Fatalf("weak inputs: %d keys", keys)
	}
}

// splitLibrary saves entries to a split store, whose evidence can be loaded lazily, and returns its directory.
func splitLibrary(t *testing.T, entries map[string]*entry.Entry) string {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	st.Lock()
	maps.Copy(st.S.Entries, entries)
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}
	if _, err := st.MigrateToSplit(store.SplitMigrateOptions{}); err != nil {
		t.Fatal(err)
	}
	st.Unlock()
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	return dir
}

// TestScansReadNoMoreEvidence counts sidecar reads of lazily loaded entries, each scan on a freshly opened store so no
// read is answered from the cache.
func TestScansReadNoMoreEvidence(t *testing.T) {
	r := rand.New(rand.NewSource(5))
	stoppedEarly, domainReads := 0, int64(0)
	for lib := range 5 {
		dir := splitLibrary(t, denseTwinLibrary(r, 60))
		count := func(scan func(s *store.State) string) (string, int64) {
			st, err := store.OpenWithOptions(dir, store.OpenOptions{LazyEvidence: true})
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			before := st.EvidenceReadCount()
			out := scan(st.S)
			return out, st.EvidenceReadCount() - before
		}
		twin := func(find func(*store.State, map[string]*entry.Entry, *entry.Entry) *entry.Entry, e *entry.Entry) func(*store.State) string {
			return func(s *store.State) string {
				if o := find(s, s.Entries, e); o != nil {
					return o.ID
				}
				return ""
			}
		}
		for range 5 {
			e := denseTwinEntry(r)
			want, wantReads := count(twin(refOverlapTwin, e))
			got, gotReads := count(twin(overlapTwinInMap, e))
			if got != want || gotReads > wantReads {
				t.Fatalf("library %d: twin %q with %d reads, want %q with at most %d", lib, got, gotReads, want, wantReads)
			}
			if want != "" && wantReads > 0 {
				stoppedEarly++
			}
		}
		domains := func(find func(*store.State, string, string) map[string]string) func(*store.State) string {
			return func(s *store.State) string { return fmt.Sprintf("%q", find(s, "2026-12-06", "chats/chat-1")) }
		}
		want, wantReads := count(domains(refPrimaryDomains))
		got, gotReads := count(domains(existingPrimaryDomainsForUnit))
		if got != want || gotReads > wantReads {
			t.Fatalf("library %d: domains %s with %d reads, want %s with at most %d", lib, got, gotReads, want, wantReads)
		}
		domainReads += wantReads
	}
	if stoppedEarly < 10 || domainReads == 0 {
		t.Fatalf("weak inputs: %d twins found after a read, %d domain reads", stoppedEarly, domainReads)
	}
}

// TestDomainScanReadsEvidenceInIDOrder truncates the evidence sidecar of an open store, so every read fails and is
// logged with its entry. The read cache is bounded: reading the same entries in another order could evict evidence
// before it is used and read it again.
func TestDomainScanReadsEvidenceInIDOrder(t *testing.T) {
	previous := log.Writer()
	t.Cleanup(func() { log.SetOutput(previous) })
	reads := func(scan func(*store.State, string, string) map[string]string) []string {
		dir := splitLibrary(t, denseTwinLibrary(rand.New(rand.NewSource(11)), 300))
		st, err := store.OpenWithOptions(dir, store.OpenOptions{LazyEvidence: true})
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		files, err := filepath.Glob(filepath.Join(dir, store.EvidenceDirName, "*.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range files {
			if err := os.Truncate(f, 0); err != nil {
				t.Fatal(err)
			}
		}
		var buf bytes.Buffer
		log.SetOutput(&buf)
		scan(st.S, "2026-12-06", "chats/chat-1")
		return regexp.MustCompile(`lookup \S+ failed`).FindAllString(buf.String(), -1)
	}
	got, want := reads(existingPrimaryDomainsForUnit), reads(refPrimaryDomains)
	if len(want) < 50 {
		t.Fatalf("weak input: %d reads", len(want))
	}
	if !slices.Equal(got, want) {
		t.Fatalf("read order %q, want %q", got, want)
	}
}

// twinBenchLibrary has n live actions over facets and 400 chats, with 1 to 6 quoted evidence rows each.
func twinBenchLibrary(n int, facets []entry.Facet) *store.State {
	r := rand.New(rand.NewSource(7))
	s := &store.State{Entries: map[string]*entry.Entry{}}
	for i := range n {
		e := &entry.Entry{ID: fmt.Sprintf("e-%08x-%d", r.Uint32(), i), Facet: facets[r.Intn(len(facets))], Grain: entry.Action, Status: entry.Candidate,
			Domain: entry.Work, Text: fmt.Sprintf("before release %d, run the regression tests and page the logs", i), First: "2026-06-01", Last: "2026-12-06"}
		for j := range 1 + r.Intn(6) {
			e.Evidence = append(e.Evidence, entry.Evidence{Source: entry.SrcChat, Ref: fmt.Sprintf("chats/chat-%d", r.Intn(400)),
				Day: fmt.Sprintf("2026-%02d-%02d", 6+r.Intn(7), 1+r.Intn(28)), N: 1 + r.Intn(80), Quote: fmt.Sprintf("%s, note %d", e.Text, j)})
		}
		s.Entries[e.ID] = e
	}
	return s
}

func BenchmarkOverlapTwin(b *testing.B) {
	all := []entry.Facet{entry.Judgement, entry.Workflow, entry.Persona, entry.Interaction, entry.Tools, entry.People, entry.World}
	probe := &entry.Entry{Facet: entry.Judgement, Grain: entry.Action, Text: "check the rollback script twice",
		Evidence: []entry.Evidence{{Source: entry.SrcChat, Ref: "chats/chat-7", Day: "2026-12-06", N: 4, Quote: "check the rollback script twice"}}}
	for _, bc := range []struct {
		name   string
		n      int
		facets []entry.Facet
	}{{"library-8000", 8000, all}, {"one-facet-8000", 8000, all[:1]}, {"batch-20", 20, all}} {
		b.Run(bc.name, func(b *testing.B) {
			s := twinBenchLibrary(bc.n, bc.facets)
			b.ReportAllocs()
			for b.Loop() {
				overlapTwinInMap(s, s.Entries, probe)
			}
		})
	}
	// The smallest id is the twin, so both versions stop after one evidence check.
	b.Run("first-id-8000", func(b *testing.B) {
		s := twinBenchLibrary(8000, all)
		twin := *probe
		twin.ID, twin.Status = "a-twin", entry.Candidate
		s.Entries[twin.ID] = &twin
		b.ReportAllocs()
		for b.Loop() {
			overlapTwinInMap(s, s.Entries, probe)
		}
	})
}

func BenchmarkPrimaryDomains(b *testing.B) {
	for _, c := range []struct {
		name     string
		n        int
		oneMonth bool // every entry was seen within one month; otherwise all were seen over the whole half year
	}{{"library-20", 20, false}, {"library-8000", 8000, false}, {"one-month-8000", 8000, true}} {
		b.Run(c.name, func(b *testing.B) {
			s := twinBenchLibrary(c.n, []entry.Facet{entry.Judgement})
			if c.oneMonth {
				for _, e := range s.Entries {
					month := e.Evidence[0].Day[:8]
					e.First, e.Last = month+"01", month+"28"
					for j := range e.Evidence {
						e.Evidence[j].Day = month + e.Evidence[j].Day[8:]
					}
				}
			}
			b.ReportAllocs()
			for b.Loop() {
				existingPrimaryDomainsForUnit(s, "2026-12-06", "chats/chat-7")
			}
		})
	}
}
