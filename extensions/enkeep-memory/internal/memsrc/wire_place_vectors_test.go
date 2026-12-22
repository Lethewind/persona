package memsrc

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
)

type sharedMemoryApplicabilityVectors struct {
	Authority []struct {
		Kind    string `json:"kind"`
		Context string `json:"context"`
		ID      string `json:"id"`
	} `json:"authority"`
	Normalize []struct {
		ID   string `json:"id"`
		Want string `json:"want"`
	} `json:"normalize"`
	Sessions map[string]struct {
		Place [4]string `json:"place"`
		Main  bool      `json:"main"`
	} `json:"sessions"`
	Provenance []struct {
		Name    string             `json:"name"`
		Session string             `json:"session"`
		Places  []settle.WirePlace `json:"places"`
		Empty   bool               `json:"empty"`
	} `json:"provenance"`
	Coverage []struct {
		Name       string             `json:"name"`
		Session    string             `json:"session"`
		Mode       string             `json:"mode"`
		Places     []settle.WirePlace `json:"places"`
		Excluded   []settle.WirePlace `json:"excluded"`
		Reincluded []settle.WirePlace `json:"reincluded"`
		Allow      bool               `json:"allow"`
	} `json:"coverage"`
}

func repoRootForWireVectorTests(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	// extensions/enkeep-memory/internal/memsrc -> repo root
	return filepath.Clean(filepath.Join(filepath.Dir(file), "..", "..", "..", ".."))
}

func loadSharedMemoryApplicabilityVectors(t *testing.T) sharedMemoryApplicabilityVectors {
	t.Helper()
	p := filepath.Join(repoRootForWireVectorTests(t), "schema", "extension", "testdata", "memory_applicability_vectors.json")
	raw, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("read shared vectors %s: %v", p, err)
	}
	var out sharedMemoryApplicabilityVectors
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("unmarshal shared vectors %s: %v", p, err)
	}
	if len(out.Authority) == 0 || len(out.Normalize) == 0 || len(out.Sessions) == 0 || len(out.Provenance) == 0 || len(out.Coverage) == 0 {
		t.Fatalf("shared vectors file %s missing expected sections: %+v", p, out)
	}
	return out
}

func loadSyncedMemoryPlaceIDSchema(t *testing.T) (*regexp.Regexp, int, int) {
	t.Helper()
	p := filepath.Join(repoRootForWireVectorTests(t), "sdk", "go", "wire", "schema", "memory.schema.json")
	raw, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("read synced memory.schema.json %s: %v", p, err)
	}
	var doc struct {
		Defs struct {
			MemoryPlaceID struct {
				MinLength int    `json:"minLength"`
				MaxLength int    `json:"maxLength"`
				Pattern   string `json:"pattern"`
			} `json:"MemoryPlaceID"`
		} `json:"$defs"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("unmarshal %s: %v", p, err)
	}
	idDef := doc.Defs.MemoryPlaceID
	if idDef.Pattern == "" || idDef.MinLength <= 0 || idDef.MaxLength <= 0 {
		t.Fatalf("memory.schema.json missing MemoryPlaceID constraints: %+v", idDef)
	}
	re, err := regexp.Compile(idDef.Pattern)
	if err != nil {
		t.Fatalf("MemoryPlaceID.pattern %q is not valid RE2: %v", idDef.Pattern, err)
	}
	return re, idDef.MinLength, idDef.MaxLength
}

func extensionInternalPlaceForVector(p settle.WirePlace) settle.WirePlace {
	if p.Kind != settle.WirePlaceTask {
		return p
	}
	out := p
	if strings.HasPrefix(p.ID, "todo-") {
		out.ID = "todos/" + p.ID
	} else {
		out.ID = "chats/persona-" + p.ID
	}
	return out
}

func extensionInternalPlacesForVectors(in []settle.WirePlace) []settle.WirePlace {
	if len(in) == 0 {
		return nil
	}
	out := make([]settle.WirePlace, len(in))
	for i, p := range in {
		out[i] = extensionInternalPlaceForVector(p)
	}
	return out
}

// TestSharedMemoryApplicabilityVectorsParity verifies extension-side place-ID
// pre-check, normalization, alignment, provenance geometry, and coverage
// against the shared repository corpus (schema/extension/testdata/memory_applicability_vectors.json)
// and the synced sdk/go/wire/schema/memory.schema.json MemoryPlaceID rule.
func TestSharedMemoryApplicabilityVectorsParity(t *testing.T) {
	vec := loadSharedMemoryApplicabilityVectors(t)
	placeIDRe, minLen, maxLen := loadSyncedMemoryPlaceIDSchema(t)
	const now = "2026-08-15"

	schemaValid := func(s string) bool {
		n := utf8.RuneCountInString(s)
		return utf8.ValidString(s) && n >= minLen && n <= maxLen && placeIDRe.MatchString(s)
	}

	// Build a WirePlaceIndex from the shared sessions, authority, and project
	// names referenced by coverage vectors without hardcoding vector expectations.
	projSeen := map[string]bool{}
	var projects []entry.KBProject
	addProj := func(id string) {
		if id == "" || projSeen[id] {
			return
		}
		projSeen[id] = true
		projects = append(projects, entry.KBProject{ID: id, Name: id})
	}
	convs := map[string]WireConversationPlace{}
	for _, a := range vec.Authority {
		if a.Kind == settle.WirePlaceProject {
			addProj(a.ID)
		}
	}
	for _, s := range vec.Sessions {
		if s.Place[2] != "" {
			addProj(s.Place[2])
		}
		if s.Place[3] != "" {
			convs[s.Place[3]] = WireConversationPlace{
				Space:   s.Place[1],
				Project: s.Place[2],
			}
		}
	}
	for _, c := range vec.Coverage {
		for _, grp := range [][]settle.WirePlace{c.Places, c.Excluded, c.Reincluded} {
			for _, p := range grp {
				if p.Kind == settle.WirePlaceProject && strings.TrimSpace(p.ID) == p.ID {
					// Add any distinct authoritative project slugs referenced by coverage vectors
					// (skipping whitespace/case-variant probes that normalize to an existing session project).
					norm := normalizeWirePlaceID(p.ID)
					dup := false
					for existing := range projSeen {
						if normalizeWirePlaceID(existing) == norm {
							dup = true
							break
						}
					}
					if !dup {
						addProj(p.ID)
					}
				}
			}
		}
	}
	sharedIdx := BuildWirePlaceIndex(projects, nil, nil, convs)

	t.Run("authority", func(t *testing.T) {
		for _, a := range vec.Authority {
			if !validWirePlaceKind(a.Kind) {
				t.Errorf("authority %+v: validWirePlaceKind = false", a)
			}
			if !validWirePlaceID(a.ID) || !schemaValid(a.ID) {
				t.Errorf("authority %+v: validWirePlaceID=%v schemaValid=%v, want both true", a, validWirePlaceID(a.ID), schemaValid(a.ID))
			}
			in := extensionInternalPlaceForVector(settle.WirePlace{Kind: a.Kind, ID: a.ID})
			aligned, coarsenReason, ok, reason, _ := alignWirePlaceNode(nil, in, nil, sharedIdx)
			if !ok || coarsenReason != "" || reason != "" || aligned.Kind != a.Kind || aligned.ID != a.ID {
				t.Errorf("authority %+v: align(%+v) = (%+v, coarsen=%q, ok=%v, reason=%q), want exact %+v",
					a, in, aligned, coarsenReason, ok, reason, a)
			}
		}
	})

	t.Run("normalize_and_verbatim_emission", func(t *testing.T) {
		for _, n := range vec.Normalize {
			if !validWirePlaceID(n.ID) || !schemaValid(n.ID) {
				t.Errorf("normalize %q: validWirePlaceID=%v schemaValid=%v, want both true", n.ID, validWirePlaceID(n.ID), schemaValid(n.ID))
			}
			if got := normalizeWirePlaceID(n.ID); got != n.Want {
				t.Errorf("normalizeWirePlaceID(%q) = %q, want %q", n.ID, got, n.Want)
			}
			// Must emit verbatim through the wire boundary without trimming,
			// lowercasing, or collapsing whitespace.
			singleIdx := BuildWirePlaceIndex([]entry.KBProject{{ID: n.ID, Name: n.ID}}, nil, nil, nil)
			var audit WireApplicabilityAudit
			res := finalizeAlignedWire("e-vec-norm", settle.WireApplicability{
				Where: settle.WireWhere{
					Mode: settle.WireModeLimited,
					Places: []settle.WirePlace{
						{Kind: settle.WirePlaceSpace, ID: n.ID},
						{Kind: settle.WirePlaceProject, ID: n.ID},
					},
				},
				Who:  settle.WireWho{Mode: settle.WireModeUnstated},
				When: settle.WireWhen{Mode: settle.WireModeUnstated},
			}, nil, false, WireFoldOptions{Now: now, PlaceIndex: singleIdx}, &audit)
			if res.NoSend || res.Degraded || res.Where == nil || len(res.Where.Places) != 2 {
				t.Fatalf("normalize %q: expected verbatim pass, got res=%+v audit=%+v", n.ID, res, audit)
			}
			if res.Where.Places[0].ID != n.ID || res.Where.Places[1].ID != n.ID {
				t.Errorf("normalize %q: emitted IDs = [%q, %q], want both verbatim %q",
					n.ID, res.Where.Places[0].ID, res.Where.Places[1].ID, n.ID)
			}
		}
	})

	t.Run("memory_schema_place_id_boundary_parity", func(t *testing.T) {
		// Verify validWirePlaceID agrees with synced memory.schema.json
		// MemoryPlaceID constraints across both valid boundaries and invalid edges.
		candidates := []string{
			"",
			" ",
			"   \t\n  ",
			"a\x00b",
			"a\nb",
			"a\x7fb",
			"  " + strings.Repeat("x", maxLen-4) + "  ",
			"  " + strings.Repeat("x", maxLen-3) + "  ",
			strings.Repeat("例", maxLen),
			strings.Repeat("例", maxLen+1),
		}
		for _, a := range vec.Authority {
			candidates = append(candidates, a.ID)
		}
		for _, n := range vec.Normalize {
			candidates = append(candidates, n.ID)
		}
		for _, p := range vec.Provenance {
			for _, pl := range p.Places {
				candidates = append(candidates, pl.ID)
			}
		}
		for _, c := range vec.Coverage {
			for _, grp := range [][]settle.WirePlace{c.Places, c.Excluded, c.Reincluded} {
				for _, pl := range grp {
					candidates = append(candidates, pl.ID)
				}
			}
		}
		for _, id := range candidates {
			got := validWirePlaceID(id)
			want := schemaValid(id)
			if got != want {
				t.Errorf("validWirePlaceID(%q) = %v, synced memory.schema.json says %v", id, got, want)
			}
		}
	})

	sessionFacts := func(t *testing.T, name string) settle.SessionFacts {
		t.Helper()
		s, ok := vec.Sessions[name]
		if !ok {
			t.Fatalf("unknown session %q in shared vectors", name)
		}
		return settle.SessionFacts{
			Place: settle.Place{
				System:  s.Place[0],
				Space:   s.Place[1],
				Project: s.Place[2],
				Task:    s.Place[3],
			},
			MainConversation: s.Main,
			Now:              now,
		}
	}

	t.Run("provenance", func(t *testing.T) {
		for _, pv := range vec.Provenance {
			t.Run(pv.Name, func(t *testing.T) {
				facts := sessionFacts(t, pv.Session)
				var audit WireApplicabilityAudit
				res := finalizeAlignedWire("e-vec-prov", settle.WireApplicability{
					Where: settle.WireWhere{
						Mode:   settle.WireModeUnstated,
						Places: extensionInternalPlacesForVectors(pv.Places),
					},
					Who:  settle.WireWho{Mode: settle.WireModeUnstated},
					When: settle.WireWhen{Mode: settle.WireModeUnstated},
				}, nil, false, WireFoldOptions{Now: now, HubReincluded: true, PlaceIndex: sharedIdx}, &audit)
				if res.NoSend || res.Degraded || res.Where == nil {
					t.Fatalf("provenance vector %q failed wire alignment: res=%+v audit=%+v", pv.Name, res, audit)
				}
				if len(res.Where.Places) != len(pv.Places) {
					t.Fatalf("provenance vector %q emitted places=%+v, want %+v", pv.Name, res.Where.Places, pv.Places)
				}
				for i, wantP := range pv.Places {
					if res.Where.Places[i].Kind != wantP.Kind || res.Where.Places[i].ID != wantP.ID {
						t.Errorf("place[%d] = %+v, want %+v", i, res.Where.Places[i], wantP)
					}
				}
				gotCite := settle.WireCite(settle.WireApplicability{
					Where: *res.Where,
					Who:   *res.Who,
					When:  *res.When,
				}, facts)
				wantCite := !pv.Empty
				if gotCite != wantCite {
					t.Errorf("WireCite(%q at %s) = %v, want %v (empty=%v)", pv.Name, pv.Session, gotCite, wantCite, pv.Empty)
				}
			})
		}
	})

	t.Run("coverage", func(t *testing.T) {
		for _, cv := range vec.Coverage {
			t.Run(cv.Name, func(t *testing.T) {
				facts := sessionFacts(t, cv.Session)
				inWhere := settle.WireWhere{
					Mode:       cv.Mode,
					Places:     extensionInternalPlacesForVectors(cv.Places),
					Excluded:   extensionInternalPlacesForVectors(cv.Excluded),
					Reincluded: extensionInternalPlacesForVectors(cv.Reincluded),
				}
				var audit WireApplicabilityAudit
				res := finalizeAlignedWire("e-vec-cov", settle.WireApplicability{
					Where: inWhere,
					Who:   settle.WireWho{Mode: settle.WireModeUnstated},
					When:  settle.WireWhen{Mode: settle.WireModeUnstated},
				}, nil, false, WireFoldOptions{Now: now, HubReincluded: true, PlaceIndex: sharedIdx}, &audit)

				// Detect exact equal-depth user x user cross-set collision (where
				// resolveWireWhereIssue omits whole so the excluded entry never leaks).
				hasCrossSetCollision := false
				for _, x := range cv.Excluded {
					for _, r := range cv.Reincluded {
						if x.Kind == r.Kind && normalizeWirePlaceID(x.ID) == normalizeWirePlaceID(r.ID) {
							hasCrossSetCollision = true
						}
					}
				}
				if hasCrossSetCollision {
					if !res.NoSend || audit.NoSendReasons[WireNoSendAlignCollisionUser] != 1 {
						t.Fatalf("coverage vector %q cross-set collision must NoSend, got res=%+v audit=%+v", cv.Name, res, audit)
					}
					if cv.Allow {
						t.Fatalf("unexpected allow=true on equal-depth collision vector %q", cv.Name)
					}
					return
				}

				if res.NoSend || res.Degraded || res.Where == nil {
					t.Fatalf("coverage vector %q failed wire alignment: res=%+v audit=%+v", cv.Name, res, audit)
				}
				if wErrs, whoErrs, whenErrs := ValidateWireTripleForHub(res.Where, res.Who, res.When); len(wErrs) > 0 || len(whoErrs) > 0 || len(whenErrs) > 0 {
					t.Fatalf("coverage vector %q emitted invalid wire triple: where=%v who=%v when=%v", cv.Name, wErrs, whoErrs, whenErrs)
				}
				gotAllow := settle.WireMatch(settle.WireApplicability{
					Where: *res.Where,
					Who:   *res.Who,
					When:  *res.When,
				}, facts)
				if gotAllow != cv.Allow {
					t.Errorf("WireMatch(%q at %s) = %v, want %v (emitted where=%+v)", cv.Name, cv.Session, gotAllow, cv.Allow, res.Where)
				}
			})
		}
	})
}
