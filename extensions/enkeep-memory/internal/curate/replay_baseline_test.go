package curate

// Legacy daily/20 replay byte-baseline test. Under a fixed clock it replays
// one synthetic daily/20 answer carrying:
//   1. one scope-less Interaction Observation;
//   2. one WorldKinds Fact (exercising worldGateWithOptions and worldEntry);
//   3. one graph Assertion (exercising ingestGraph and relationEntry).
//
// The golden snapshot of all produced entries pins byte-for-byte compatibility
// for legacy daily/20 replays. Synthetic English data, offline, zero model calls.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/schema"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/triage"
)

func e2Replay20Fixture() (*Unit, triage.Decision, *known, string) {
	u := &Unit{
		Ref:    "chats/persona-synth-replay20",
		Entity: "chats",
		Day:    "2026-12-06",
		Meta: kbsrc.Meta{
			ID:    "persona-synth-replay20",
			Kind:  "assistant",
			Name:  "Synth Replay20 Chat",
			Space: "synth-space",
			Tags:  []string{"workspace:synth-ws"},
		},
		Lines: []norm.Line{
			{N: 1, Speaker: norm.Me, Body: "Before merging, show me the rollback plan first."},
			{N: 2, Speaker: norm.Me, Body: "ProjectAlpha is in staging freeze until Friday."},
			{N: 3, Speaker: norm.Me, Body: "ProjectAlpha depends on ServiceBeta for nightly builds."},
		},
		Who: map[int]string{1: entry.WhoSelf, 2: entry.WhoSelf, 3: entry.WhoSelf},
	}
	d := triage.Decision{Chat: u.Ref, Shown: map[int]bool{1: true, 2: true, 3: true}, Tier: triage.TierOwn}
	k := &known{
		projects: map[string]string{"px": "ProjectAlpha", "py": "ServiceBeta"},
		byName: map[string][]string{
			norm.Q("ProjectAlpha"): {"projects/px"},
			norm.Q("ServiceBeta"):  {"projects/py"},
		},
	}
	// Raw daily/20 JSON matching daily.schema.json strictly (no legacy knowledge/practices keys).
	const answer = `{
  "summary": [],
  "facts": [
    {
      "claim": "ProjectAlpha is in staging freeze until Friday.",
      "about": "projects/px",
      "kind": "status",
      "moment": "report",
      "impact": "Mention the ProjectAlpha staging freeze when reporting release status",
      "domain": "work",
      "confidence": "high",
      "evidence": [
        {"n": 2, "quote": "ProjectAlpha is in staging freeze until Friday."}
      ]
    }
  ],
  "mentions": [
    {"surface": "ProjectAlpha", "type": "project", "n": 2},
    {"surface": "ServiceBeta", "type": "project", "n": 3}
  ],
  "assertions": [
    {
      "s": "projects/px",
      "p": "depends_on",
      "o": "projects/py",
      "confidence": "high",
      "evidence": [
        {"n": 3, "quote": "ProjectAlpha depends on ServiceBeta for nightly builds."}
      ]
    }
  ],
  "observations": [
    {
      "facet": "interaction",
      "text": "Before merging a change, the assistant must show the rollback plan first.",
      "situation": "A change is ready to merge",
      "choice": "Show the rollback plan and wait for approval before merging",
      "domain": "work",
      "confidence": "high",
      "evidence": [
        {"n": 1, "quote": "show me the rollback plan first"}
      ],
      "impact": {
        "moment": "every_turn",
        "action": "Show the rollback plan before merging"
      }
    }
  ]
}`
	return u, d, k, answer
}

func TestReplay20BaselineGolden(t *testing.T) {
	c, _ := newCurator(t, nil, "shadow")
	c.Cfg.Language = "en"
	c.Cfg.Graph = true
	fixedNow := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
	c.Now = func() time.Time { return fixedNow }

	u, d, k, answer := e2Replay20Fixture()
	owner := []string{"Synth Owner"}
	b := c.builder(u.Day, owner)
	done := &store.Done{Key: "e2-replay20-baseline", Step: "daily", Prompt: "daily/20", Ruleset: schema.Ruleset, Day: u.Day}
	run := &store.Run{ID: "e2-replay20-baseline", Kind: "daily", Counts: map[string]int{}}

	c.ingest(b, u, d, owner, k, answer, done, run, nil)

	if len(c.St.S.Rejections) != 0 {
		t.Fatalf("unexpected rejections on daily/20 replay: %+v", c.St.S.Rejections)
	}
	ids := make([]string, 0, len(c.St.S.Entries))
	for id := range c.St.S.Entries {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	entries := make([]*entry.Entry, 0, len(ids))
	var hasObs, hasWorldFact, hasRelation bool
	for _, id := range ids {
		e := c.St.S.Entries[id]
		entries = append(entries, e)
		if e.OriginVersion != "daily/20@"+schema.Ruleset {
			t.Fatalf("entry %s OriginVersion = %q, want daily/20@%s", e.ID, e.OriginVersion, schema.Ruleset)
		}
		switch {
		case e.Facet == entry.Interaction && e.Grain == entry.Action:
			hasObs = true
		case e.Facet == entry.World && e.Grain == entry.Action && e.Type == "status":
			hasWorldFact = true
		case e.Facet == entry.World && e.Grain == entry.Class && e.Predicate == "depends_on":
			hasRelation = true
		}
	}
	if !hasObs || !hasWorldFact || !hasRelation || len(entries) != 3 {
		t.Fatalf("expected 3 entries (obs=%v, worldFact=%v, relation=%v), got %d (counts=%+v)",
			hasObs, hasWorldFact, hasRelation, len(entries), run.Counts)
	}
	if len(c.St.S.Items) != 1 {
		t.Fatalf("expected 1 stored fact item, got %d", len(c.St.S.Items))
	}
	for _, it := range c.St.S.Items {
		if it.Prompt != "daily/20" {
			t.Fatalf("stored Item.Prompt = %q, want daily/20", it.Prompt)
		}
	}
	if len(c.St.S.Graph.Assertions) != 1 {
		t.Fatalf("expected 1 graph assertion, got %d", len(c.St.S.Graph.Assertions))
	}
	for _, a := range c.St.S.Graph.Assertions {
		if a.Prompt != "daily/20" {
			t.Fatalf("graph Assertion.Prompt = %q, want daily/20", a.Prompt)
		}
	}

	// Strip the additive Claims field before byte-comparing against the
	// unchanged pre-claims golden snapshot; verify the written pre21 claims
	// separately with hand-written expectations below.
	stripped := make([]*entry.Entry, len(entries))
	for i, e := range entries {
		cp := e.Clone()
		cp.Claims = nil
		stripped[i] = cp
	}
	got, err := json.MarshalIndent(stripped, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	got = append(got, '\n')
	goldenPath := filepath.Join("testdata", "e2_replay20_baseline.json")
	want, err := os.ReadFile(goldenPath)
	if err != nil {
		t.Fatalf("missing golden: %v", err)
	}
	if string(want) != string(got) {
		t.Fatalf("daily/20 replay baseline mismatch (got %d bytes, want %d bytes)", len(got), len(want))
	}

	wantCoord := []entry.ClaimCoord{{
		S:   entry.SrcAssistant,
		RK:  "chats",
		Sp:  "synth-space",
		Ws:  "synth-ws",
		Cls: string(entry.SessionDirectHuman),
		Au:  string(entry.AuthDirectSelfStatement),
		Ro:  "user",
	}}
	wantUnits := []entry.ClaimUnit{{
		R: "chats/persona-synth-replay20",
		X: []entry.ClaimUnitCoord{{I: 0, D: "2026-12-06:0"}},
	}}
	wantByID := map[string]struct {
		key entry.ClaimKey
		sit string
	}{
		"i-5ce0fce3d2": {
			key: entry.ClaimKey{
				Sc: []entry.ClaimScope{{K: entry.ScopeGlobal}},
				Ss: entry.ClaimPre21,
				D:  true,
				C:  entry.ClaimCond("A change is ready to merge", ""),
			},
			sit: "A change is ready to merge",
		},
		"w-ec7a949690": {
			key: entry.ClaimKey{
				Sc: []entry.ClaimScope{{K: entry.ScopeGlobal}},
				Ss: entry.ClaimPre21,
				D:  true,
			},
		},
		"w-faa61ee096": {
			key: entry.ClaimKey{
				Sc: []entry.ClaimScope{{K: entry.ScopeGlobal}},
				Ss: entry.ClaimPre21,
				D:  true,
			},
		},
	}
	for _, e := range entries {
		exp, ok := wantByID[e.ID]
		if !ok {
			t.Fatalf("unexpected entry id %q in daily/20 replay", e.ID)
		}
		if e.Claims == nil {
			t.Fatalf("entry %s missing Claims on daily/20 replay", e.ID)
		}
		if readable, why := e.Claims.ReadableFor(e.Evidence); !readable {
			t.Fatalf("entry %s Claims not readable: %s", e.ID, why)
		}
		if len(e.Claims.G) != 1 {
			t.Fatalf("entry %s Claims group count = %d, want 1", e.ID, len(e.Claims.G))
		}
		g := e.Claims.G[0]
		if !reflect.DeepEqual(g.K, exp.key) {
			t.Fatalf("entry %s group key mismatch:\ngot =%+v\nwant=%+v", e.ID, g.K, exp.key)
		}
		if g.ID != entry.ClaimGroupID(exp.key) {
			t.Fatalf("entry %s group id = %q, want %q", e.ID, g.ID, entry.ClaimGroupID(exp.key))
		}
		if g.Sit != exp.sit || g.Exc != "" {
			t.Fatalf("entry %s opening text = (%q, %q), want (%q, %q)", e.ID, g.Sit, g.Exc, exp.sit, "")
		}
		if !reflect.DeepEqual(g.P, wantCoord) {
			t.Fatalf("entry %s coords = %+v, want %+v", e.ID, g.P, wantCoord)
		}
		if !reflect.DeepEqual(g.U, wantUnits) {
			t.Fatalf("entry %s units = %+v, want %+v", e.ID, g.U, wantUnits)
		}
	}
}
