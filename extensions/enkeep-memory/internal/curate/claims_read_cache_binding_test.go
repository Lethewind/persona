package curate

import (
	"sync"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/exitline"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// TestClaimsSourceKnownProjectsSliceReplacementInvalidatesCachedSet verifies
// that replacing src.KnownProjects after BuildClaimsSource (as compileExits
// does with the knowledge-base project list) immediately recognizes
// newly added projects without using a stale cached set, including same-length
// replacement and concurrent reads.
func TestClaimsSourceKnownProjectsSliceReplacementInvalidatesCachedSet(t *testing.T) {
	evs := []entry.Evidence{{
		Day:          "2026-12-01",
		Source:       entry.SrcAssistant,
		Ref:          "chats/synth-kp-replace",
		Space:        "main",
		SessionClass: entry.SessionDirectHuman,
		Role:         "user",
	}}
	e := synthClaimsEntry(t, "synth-kp-replace", "Synthetic orchard scope rule.", evs, []struct {
		key  entry.ClaimKey
		unit string
		day  string
		rows []entry.ClaimCoord
	}{{
		key:  entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeProject, N: "project-orchard"}}, Ss: entry.ClaimStated},
		unit: "chats/synth-kp-replace",
		day:  "2026-12-01",
		rows: []entry.ClaimCoord{{S: entry.SrcAssistant, Sp: "main", Cls: string(entry.SessionDirectHuman), Ro: "user"}},
	}})
	st := &store.State{
		Entries: map[string]*entry.Entry{e.ID: e},
		Exits: &entry.Exits{
			Projects: []entry.KBProject{{ID: "project-greenhouse", Name: "Greenhouse"}},
		},
	}

	src := BuildClaimsSource(st, ClaimsReadOn, nil, nil, true, nil, nil)
	before := exitline.ReadingFromEntriesResolved(src, e.ID, []*entry.Entry{e}, settle.ClaimsContext{})
	if len(before.Reading.Groups) != 1 || before.Reading.Groups[0].App.Place.Value != settle.TriUnstated {
		t.Fatalf("before replacement: want TriUnstated for unknown project, got groups=%d val=%v",
			len(before.Reading.Groups), before.Reading.Groups[0].App.Place.Value)
	}

	// Case 1: replace slice with a longer slice containing a newly added KB project.
	src.KnownProjects = []string{"project-greenhouse", "Greenhouse", "project-orchard"}
	assertRecognized := func(label string, s *exitline.ClaimsSource) {
		rr := exitline.ReadingFromEntriesResolved(s, e.ID, []*entry.Entry{e}, settle.ClaimsContext{})
		if len(rr.Reading.Groups) != 1 {
			t.Fatalf("%s: expected 1 group, got %d", label, len(rr.Reading.Groups))
		}
		pl := rr.Reading.Groups[0].App.Place
		if pl.Value != settle.TriLimited || len(pl.LimitedTo) == 0 || pl.LimitedTo[0].Project != "project-orchard" {
			t.Fatalf("%s: replaced KnownProjects not recognized: value=%v limitedTo=%+v basis=%v",
				label, pl.Value, pl.LimitedTo, pl.Basis)
		}
	}
	assertRecognized("longer_slice", src)

	// Case 2: concurrent readers sharing src after slice replacement must stay race-free.
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			assertRecognized("concurrent", src)
		}()
	}
	wg.Wait()

	// Case 3: replace slice with a different backing array of the exact SAME length.
	srcSameLen := BuildClaimsSource(st, ClaimsReadOn, nil, nil, true, nil, nil)
	if len(srcSameLen.KnownProjects) != 2 {
		t.Fatalf("expected initial KnownProjects len=2, got %d", len(srcSameLen.KnownProjects))
	}
	srcSameLen.KnownProjects = []string{"project-orchard", "Orchard"}
	assertRecognized("same_length_slice", srcSameLen)
}

// TestClaimsSourceMainSpaceNamesSliceReplacementInvalidatesCachedSet verifies
// that replacing src.MainSpaceNames after BuildClaimsSource immediately updates
// main-conversation space recognition without using a stale cached set.
func TestClaimsSourceMainSpaceNamesSliceReplacementInvalidatesCachedSet(t *testing.T) {
	evs := []entry.Evidence{{
		Day:          "2026-12-01",
		Source:       entry.SrcAssistant,
		Ref:          "chats/synth-ms-replace",
		Space:        "hq-lobby",
		SessionClass: entry.SessionDirectHuman,
		Role:         "user",
	}}
	e := synthClaimsEntry(t, "synth-ms-replace", "Synthetic lobby origin rule.", evs, []struct {
		key  entry.ClaimKey
		unit string
		day  string
		rows []entry.ClaimCoord
	}{{
		key:  entry.ClaimKey{Ss: entry.ClaimStated},
		unit: "chats/synth-ms-replace",
		day:  "2026-12-01",
		rows: []entry.ClaimCoord{{S: entry.SrcAssistant, Sp: "hq-lobby", Cls: string(entry.SessionDirectHuman), Ro: "user"}},
	}})
	st := &store.State{Entries: map[string]*entry.Entry{e.ID: e}}

	src := BuildClaimsSource(st, ClaimsReadOn, nil, nil, true, []string{"main"}, nil)
	before := exitline.ReadingFromEntriesResolved(src, e.ID, []*entry.Entry{e}, settle.ClaimsContext{})
	if len(before.Reading.Groups) != 1 || len(before.Reading.Groups[0].App.Place.UsedAt) != 1 || before.Reading.Groups[0].App.Place.UsedAt[0].Space != "hq-lobby" {
		t.Fatalf("before replacement: want UsedAt space=hq-lobby, got %+v", before.Reading.Groups)
	}

	assertMainRoot := func(label string, s *exitline.ClaimsSource) {
		rr := exitline.ReadingFromEntriesResolved(s, e.ID, []*entry.Entry{e}, settle.ClaimsContext{})
		if len(rr.Reading.Groups) != 1 || len(rr.Reading.Groups[0].App.Place.UsedAt) != 1 {
			t.Fatalf("%s: unexpected reading groups=%+v", label, rr.Reading.Groups)
		}
		used := rr.Reading.Groups[0].App.Place.UsedAt[0]
		if used.Space != "" {
			t.Fatalf("%s: replaced MainSpaceNames not recognized as main root: UsedAt=%+v", label, used)
		}
		m := settle.MatchClaims(rr.Reading, settle.SessionFacts{
			Place:            settle.Place{System: settle.SystemPersona},
			MainConversation: true,
			Actor:            settle.ActorMain,
			Now:              "2026-12-08",
		})
		if !m.Shown || m.Cite {
			t.Fatalf("%s: expected main-conversation match without tail after replacement, got %+v", label, m)
		}
	}

	// Case 1: replace with longer slice including hq-lobby.
	src.MainSpaceNames = []string{"main", "hq-lobby"}
	assertMainRoot("longer_slice", src)

	// Case 2: concurrent readers sharing src after slice replacement must stay race-free.
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			assertMainRoot("concurrent", src)
		}()
	}
	wg.Wait()

	// Case 3: replace with different backing array of exact SAME length (len=1).
	srcSameLen := BuildClaimsSource(st, ClaimsReadOn, nil, nil, true, []string{"main"}, nil)
	srcSameLen.MainSpaceNames = []string{"hq-lobby"}
	assertMainRoot("same_length_slice", srcSameLen)
}
