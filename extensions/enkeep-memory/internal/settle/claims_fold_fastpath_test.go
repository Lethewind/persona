package settle

import (
	"fmt"
	"math/rand"
	"reflect"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

func synthFoldGroup(
	id string,
	placeVal TriState,
	limitedTo []Place,
	usedAt []Place,
	mainRoots []string,
	notApp []Place,
	widened []Place,
	sysUnknown bool,
	actorVal TriState,
	actorLimited []ActorRole,
	actorExcluded []ActorRole,
	timeVal TriState,
	vt *entry.ValidTime,
	direct bool,
	changeDay string,
) ClaimGroupReading {
	k := entry.ClaimKey{
		Ss: entry.ClaimStated,
		D:  direct,
	}
	g := entry.ClaimGroup{
		ID: id,
		K:  k,
		U: []entry.ClaimUnit{{
			R: "chats/synth-" + id,
			X: []entry.ClaimUnitCoord{{I: 0, D: "2026-12-01:0"}},
			C: changeDay,
		}},
		P: []entry.ClaimCoord{{S: entry.SrcAssistant, Cls: string(entry.SessionDirectHuman)}},
	}
	var cits []Citation
	for _, u := range usedAt {
		cits = append(cits, Citation{System: normCoord(u.System), Place: u, Day: "2026-12-01", Source: entry.SrcAssistant})
	}
	return ClaimGroupReading{
		Group: g,
		Input: ApplicabilityInput{
			ID:             "synth#" + id,
			MainSpaceNames: []string{"main"},
		},
		App: Applicability{
			ID: "synth#" + id,
			Place: PlaceApplicability{
				Value:           placeVal,
				LimitedTo:       limitedTo,
				UsedAt:          usedAt,
				MainRootSystems: mainRoots,
				NotApplicableAt: notApp,
				WidenedTo:       widened,
				SystemUnknown:   sysUnknown,
			},
			Actor: ActorApplicability{
				Value:     actorVal,
				LimitedTo: actorLimited,
				Excluded:  actorExcluded,
			},
			Time: TimeApplicability{
				Value: timeVal,
				Vt:    vt,
			},
			Citations: cits,
		},
	}
}

func TestFoldForWireMultiGroupFastPathDifferentialParity(t *testing.T) {
	const now = "2026-12-14"
	pRoot := Place{System: SystemPersona}
	pSpaceA := Place{System: SystemPersona, Space: "orchard"}
	pSpaceB := Place{System: SystemPersona, Space: "library"}
	pProjA := Place{System: SystemPersona, Project: "greenhouse"}
	pProjB := Place{System: SystemPersona, Project: "bakery"}
	pTaskA := Place{System: SystemPersona, Task: "chats/synth-task-1"}
	pTaskB := Place{System: SystemPersona, Task: "chats/synth-task-2"}
	pCrossSpaceProj := Place{System: SystemPersona, Space: "orchard", Project: "greenhouse"}
	pCrossSpaceProj2 := Place{System: SystemPersona, Space: "library", Project: "greenhouse"}
	pExt := Place{System: "external-tool", Project: "shed"}
	pExtRoot := Place{System: "external-tool"}
	pUnknown := Place{Project: "greenhouse"}

	type testCase struct {
		name           string
		reading        ClaimsReading
		corrections    []ClaimsCorrection
		hubReincluded  bool
		expectFastPath bool
	}

	cases := []testCase{
		{
			name: "single_limited_project",
			reading: ClaimsReading{
				ID: "c1",
				Groups: []ClaimGroupReading{
					synthFoldGroup("g1", TriLimited, []Place{pProjA}, []Place{pProjA}, nil, nil, nil, false, TriUnstated, nil, nil, TriUnstated, nil, true, ""),
				},
			},
			expectFastPath: true,
		},
		{
			name: "multi_same_limited_space_actor_uniform",
			reading: ClaimsReading{
				ID: "c2",
				Groups: []ClaimGroupReading{
					synthFoldGroup("g1", TriLimited, []Place{pSpaceA}, []Place{pSpaceA}, nil, nil, nil, false, TriLimited, []ActorRole{ActorMain, ActorWorker}, nil, TriUnstated, nil, true, ""),
					synthFoldGroup("g2", TriLimited, []Place{pSpaceA}, []Place{pSpaceA}, nil, nil, nil, false, TriLimited, []ActorRole{ActorWorker, ActorMain}, nil, TriUnstated, nil, false, ""),
				},
			},
			expectFastPath: true,
		},
		{
			name: "multi_distinct_simple_limited_places",
			reading: ClaimsReading{
				ID: "c3",
				Groups: []ClaimGroupReading{
					synthFoldGroup("g1", TriLimited, []Place{pSpaceA}, []Place{pSpaceA}, nil, nil, nil, false, TriUnstated, nil, nil, TriUnstated, nil, true, ""),
					synthFoldGroup("g2", TriLimited, []Place{pProjA, pProjB}, []Place{pProjA}, nil, nil, nil, false, TriUnstated, nil, nil, TriUnstated, nil, true, ""),
					synthFoldGroup("g3", TriLimited, []Place{pTaskA}, []Place{pTaskA}, nil, nil, nil, false, TriUnstated, nil, nil, TriUnstated, nil, false, ""),
				},
			},
			expectFastPath: true,
		},
		{
			name: "multi_all_unstated_simple_usedat",
			reading: ClaimsReading{
				ID: "c4",
				Groups: []ClaimGroupReading{
					synthFoldGroup("g1", TriUnstated, nil, []Place{pSpaceA, pProjA}, nil, nil, nil, false, TriUnstated, nil, nil, TriUnstated, nil, false, ""),
					synthFoldGroup("g2", TriUnstated, nil, []Place{pSpaceB, pTaskB}, nil, nil, nil, false, TriUnstated, nil, nil, TriUnstated, nil, false, ""),
				},
			},
			expectFastPath: true,
		},
		{
			name: "multi_all_unstated_citation_free",
			reading: ClaimsReading{
				ID: "c5",
				Groups: []ClaimGroupReading{
					synthFoldGroup("g1", TriUnstated, nil, nil, nil, nil, nil, false, TriUnstated, nil, nil, TriUnstated, nil, false, ""),
					synthFoldGroup("g2", TriUnstated, nil, nil, nil, nil, nil, false, TriUnstated, nil, nil, TriUnstated, nil, false, ""),
				},
			},
			expectFastPath: true,
		},
		{
			name: "multi_all_unlimited_uniform_actor",
			reading: ClaimsReading{
				ID: "c6",
				Groups: []ClaimGroupReading{
					synthFoldGroup("g1", TriUnlimited, nil, []Place{pProjA}, nil, nil, nil, false, TriLimited, []ActorRole{ActorMain}, nil, TriUnstated, nil, true, ""),
					synthFoldGroup("g2", TriUnlimited, nil, []Place{pSpaceB}, nil, nil, nil, false, TriLimited, []ActorRole{ActorMain}, nil, TriUnstated, nil, true, ""),
				},
			},
			expectFastPath: true,
		},
		{
			name: "multi_unlimited_plus_unstated_guarantor_with_supersede_on",
			reading: ClaimsReading{
				ID:        "c7",
				supersede: true,
				Groups: []ClaimGroupReading{
					synthFoldGroup("g1", TriUnlimited, nil, []Place{pRoot}, []string{SystemPersona}, nil, nil, false, TriUnstated, nil, nil, TriUnstated, nil, true, ""),
					synthFoldGroup("g2", TriUnstated, nil, []Place{pProjA}, nil, nil, nil, false, TriLimited, []ActorRole{ActorWorker}, nil, TriUnstated, nil, false, ""),
				},
			},
			expectFastPath: true,
		},
		{
			name: "multi_unstated_mixed_citation_and_citation_free_must_selfcheck",
			reading: ClaimsReading{
				ID: "c8",
				Groups: []ClaimGroupReading{
					synthFoldGroup("g1", TriUnstated, nil, nil, nil, nil, nil, false, TriUnstated, nil, nil, TriUnstated, nil, false, ""),
					synthFoldGroup("g2", TriUnstated, nil, []Place{pProjA}, nil, nil, nil, false, TriUnstated, nil, nil, TriUnstated, nil, false, ""),
				},
			},
			expectFastPath: false,
		},
		{
			name: "multi_actor_cross_product_must_selfcheck",
			reading: ClaimsReading{
				ID: "c9",
				Groups: []ClaimGroupReading{
					synthFoldGroup("g1", TriLimited, []Place{pProjA}, []Place{pProjA}, nil, nil, nil, false, TriLimited, []ActorRole{ActorMain}, nil, TriUnstated, nil, true, ""),
					synthFoldGroup("g2", TriLimited, []Place{pProjB}, []Place{pProjB}, nil, nil, nil, false, TriLimited, []ActorRole{ActorWorker}, nil, TriUnstated, nil, true, ""),
				},
			},
			expectFastPath: false,
		},
		{
			name: "cross_space_same_name_project_must_selfcheck",
			reading: ClaimsReading{
				ID: "c10",
				Groups: []ClaimGroupReading{
					synthFoldGroup("g1", TriLimited, []Place{pCrossSpaceProj}, []Place{pCrossSpaceProj}, nil, nil, nil, false, TriUnstated, nil, nil, TriUnstated, nil, true, ""),
					synthFoldGroup("g2", TriLimited, []Place{pCrossSpaceProj2}, []Place{pCrossSpaceProj2}, nil, nil, nil, false, TriUnstated, nil, nil, TriUnstated, nil, true, ""),
				},
			},
			expectFastPath: false,
		},
		{
			name: "bare_non_main_persona_usedat_must_selfcheck",
			reading: ClaimsReading{
				ID: "c11",
				Groups: []ClaimGroupReading{
					synthFoldGroup("g1", TriUnstated, nil, []Place{pRoot}, nil, nil, nil, false, TriUnstated, nil, nil, TriUnstated, nil, false, ""),
					synthFoldGroup("g2", TriUnstated, nil, []Place{pProjA}, nil, nil, nil, false, TriUnstated, nil, nil, TriUnstated, nil, false, ""),
				},
			},
			expectFastPath: false,
		},
		{
			name: "mixed_limited_and_unstated_must_selfcheck",
			reading: ClaimsReading{
				ID: "c12",
				Groups: []ClaimGroupReading{
					synthFoldGroup("g1", TriLimited, []Place{pProjA}, []Place{pProjA}, nil, nil, nil, false, TriUnstated, nil, nil, TriUnstated, nil, true, ""),
					synthFoldGroup("g2", TriUnstated, nil, []Place{pProjB}, nil, nil, nil, false, TriUnstated, nil, nil, TriUnstated, nil, false, ""),
				},
			},
			expectFastPath: false,
		},
		{
			name: "system_unknown_must_selfcheck",
			reading: ClaimsReading{
				ID: "c13",
				Groups: []ClaimGroupReading{
					synthFoldGroup("g1", TriLimited, []Place{pUnknown}, []Place{pUnknown}, nil, nil, nil, true, TriUnstated, nil, nil, TriUnstated, nil, true, ""),
					synthFoldGroup("g2", TriUnstated, nil, []Place{pProjA}, nil, nil, nil, false, TriUnstated, nil, nil, TriUnstated, nil, false, ""),
				},
			},
			expectFastPath: false,
		},
		{
			name: "external_system_must_selfcheck",
			reading: ClaimsReading{
				ID: "c14",
				Groups: []ClaimGroupReading{
					synthFoldGroup("g1", TriLimited, []Place{pExt}, []Place{pExt}, nil, nil, nil, false, TriUnstated, nil, nil, TriUnstated, nil, true, ""),
					synthFoldGroup("g2", TriLimited, []Place{pExtRoot}, []Place{pExtRoot}, nil, nil, nil, false, TriUnstated, nil, nil, TriUnstated, nil, true, ""),
				},
			},
			expectFastPath: false,
		},
		{
			name: "exclusion_and_reinclusion_must_selfcheck",
			reading: ClaimsReading{
				ID: "c15",
				Groups: []ClaimGroupReading{
					synthFoldGroup("g1", TriUnstated, nil, []Place{pRoot}, []string{SystemPersona}, []Place{pSpaceA}, []Place{pCrossSpaceProj}, false, TriUnstated, nil, nil, TriUnstated, nil, true, ""),
				},
			},
			corrections: []ClaimsCorrection{
				{Event: ApplicabilityCorrection{ID: "e1", At: "2026-12-02", Type: ApplicabilityNotHere, Dimension: CorrectionDimensionPlace, Place: &pSpaceA}},
				{Event: ApplicabilityCorrection{ID: "e2", At: "2026-12-03", Type: ApplicabilityHereToo, Dimension: CorrectionDimensionPlace, Place: &pCrossSpaceProj}},
			},
			hubReincluded:  true,
			expectFastPath: false,
		},
		{
			name: "time_limited_boundary_group_must_selfcheck",
			reading: ClaimsReading{
				ID: "c16",
				Groups: []ClaimGroupReading{
					synthFoldGroup("g1", TriLimited, []Place{pProjA}, []Place{pProjA}, nil, nil, nil, false, TriUnstated, nil, nil, TriLimited, &entry.ValidTime{F: "2026-12-01", T: "2026-12-31"}, true, ""),
					synthFoldGroup("g2", TriLimited, []Place{pProjB}, []Place{pProjB}, nil, nil, nil, false, TriUnstated, nil, nil, TriUnstated, nil, true, ""),
				},
			},
			expectFastPath: false,
		},
		{
			name: "supersede_unlimited_and_limited_change_must_selfcheck",
			reading: ClaimsReading{
				ID:        "c17",
				supersede: true,
				Groups: []ClaimGroupReading{
					synthFoldGroup("g1", TriUnlimited, nil, []Place{pRoot}, []string{SystemPersona}, nil, nil, false, TriUnstated, nil, nil, TriUnstated, nil, true, ""),
					synthFoldGroup("g2", TriLimited, []Place{pProjA}, []Place{pProjA}, nil, nil, nil, false, TriUnstated, nil, nil, TriUnstated, nil, true, "2026-12-05:0"),
				},
			},
			expectFastPath: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var probes atomic.Int64
			prev := claimCountingCounter.Swap(&probes)
			got := FoldForWire(tc.reading, tc.corrections, now, tc.hubReincluded)
			claimCountingCounter.Store(prev)

			want := FoldForWireWithFullSelfCheck(tc.reading, tc.corrections, now, tc.hubReincluded)
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("FoldForWire != FoldForWireWithFullSelfCheck\ngot:  %+v\nwant: %+v", got, want)
			}
			if tc.expectFastPath && probes.Load() != 0 {
				t.Fatalf("expected zero self-check session probes on fast path, got %d", probes.Load())
			}
		})
	}

	// Randomized differential fuzz sweep over 300 multi-group readings.
	rng := rand.New(rand.NewSource(20261214))
	placePool := []Place{
		pRoot, pSpaceA, pSpaceB, pProjA, pProjB, pTaskA, pTaskB,
		pCrossSpaceProj, pCrossSpaceProj2, pExt, pExtRoot, pUnknown,
	}
	placeVals := []TriState{TriUnstated, TriLimited, TriUnlimited}
	actorPool := [][]ActorRole{
		nil,
		{ActorMain},
		{ActorWorker},
		{ActorMain, ActorWorker},
		{ActorBackground},
	}

	fastHits := 0
	for i := 0; i < 300; i++ {
		nGroups := 1 + rng.Intn(4)
		r := ClaimsReading{
			ID:        fmt.Sprintf("rand-%d", i),
			supersede: rng.Intn(2) == 1,
			Groups:    make([]ClaimGroupReading, 0, nGroups),
		}
		uniformPlace := rng.Intn(2) == 1
		sharedPlaceVal := placeVals[rng.Intn(len(placeVals))]
		uniformActor := rng.Intn(2) == 1
		sharedActors := actorPool[rng.Intn(len(actorPool))]

		for g := 0; g < nGroups; g++ {
			pv := placeVals[rng.Intn(len(placeVals))]
			if uniformPlace {
				pv = sharedPlaceVal
			}
			var lim, used []Place
			var mainRoots []string
			sysUnknown := false
			if pv == TriLimited {
				k := 1 + rng.Intn(2)
				for j := 0; j < k; j++ {
					p := placePool[rng.Intn(len(placePool))]
					if normCoord(p.System) == "" {
						sysUnknown = true
					}
					lim = append(lim, p)
				}
				used = append(used, lim[0])
			} else {
				k := rng.Intn(3)
				for j := 0; j < k; j++ {
					p := placePool[rng.Intn(len(placePool))]
					if normCoord(p.System) == "" {
						sysUnknown = true
					}
					used = append(used, p)
				}
			}
			if rng.Intn(2) == 1 {
				mainRoots = []string{SystemPersona}
			}
			actors := actorPool[rng.Intn(len(actorPool))]
			if uniformActor {
				actors = sharedActors
			}
			av := TriUnstated
			if len(actors) > 0 {
				av = TriLimited
			}
			tv := TriUnstated
			var vt *entry.ValidTime
			if rng.Intn(5) == 0 {
				tv = TriLimited
				vt = &entry.ValidTime{F: "2026-12-01", T: "2026-12-31"}
			}
			chg := ""
			if rng.Intn(4) == 0 {
				chg = "2026-12-05:0"
			}
			r.Groups = append(r.Groups, synthFoldGroup(
				fmt.Sprintf("g%d", g),
				pv, lim, used, mainRoots, nil, nil, sysUnknown,
				av, actors, nil, tv, vt, rng.Intn(2) == 1, chg,
			))
		}

		hubReinc := rng.Intn(2) == 1
		var probes atomic.Int64
		prev := claimCountingCounter.Swap(&probes)
		got := FoldForWire(r, nil, now, hubReinc)
		claimCountingCounter.Store(prev)
		if probes.Load() == 0 {
			fastHits++
		}
		want := FoldForWireWithFullSelfCheck(r, nil, now, hubReinc)
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("rand case %d mismatch:\ngot:  %+v\nwant: %+v", i, got, want)
		}
	}
	if fastHits == 0 {
		t.Fatal("expected randomized sweep to exercise multi-group fast paths at least once")
	}
}
