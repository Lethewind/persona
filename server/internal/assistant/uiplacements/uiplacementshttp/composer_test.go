package uiplacementshttp

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

const (
	legacyPath       = assistantwire.UIPlacementsPath
	presentationPath = legacyPath + "?view=ui_placements_entry_presentation_v1"
	actionsRegion    = "core/composer.actions"
	statusRegion     = "core/composer.status-bar"
	meterID          = "core/composer.context-meter"
	modelID          = "core/composer.model"
	sourceID         = "core/composer.status-source"
	quotaID          = "core/composer.status-quota"
	workspaceID      = "core/composer.status-workspace"
)

type composerClient struct {
	mux    *http.ServeMux
	store  *platformtest.MemStore
	owner  assistantwire.UIPlacementOwnerRef
	events []assistantwire.UIPlacementInvalidation
}

func composerFixture(t *testing.T, buckets ...assistantwire.UIPlacementBucket) *composerClient {
	t.Helper()
	client := &composerClient{mux: http.NewServeMux(), store: &platformtest.MemStore{}, owner: assistantwire.UIPlacementOwnerRef{
		Kind: "hub_public", HubScope: "example-hub", ManagerID: "carrier",
	}}
	Routes(muxBinder(client.mux), "carrier", func() Store { return client.store }, func(_ context.Context, event assistantwire.UIPlacementInvalidation) {
		client.events = append(client.events, event)
	}, nil)
	if buckets != nil {
		client.store.SetRaw(settingKey(client.owner), encode(t, assistantwire.UIPlacementLayout{
			Owner: client.owner, Revision: "first", Baseline: buckets, Overrides: []assistantwire.UIPlacementBucket{},
		}))
	}
	return client
}

func (client *composerClient) get(t *testing.T, path string) assistantwire.UIPlacementState {
	t.Helper()
	return response[assistantwire.UIPlacementState](t, uiPlacementRequest(client.mux, http.MethodGet, path, client.owner.HubScope, "full", nil), http.StatusOK)
}

func (client *composerClient) patch(t *testing.T, path string, revision assistantwire.UIPlacementRevision, status int, operations ...assistantwire.UIPlacementOp) assistantwire.UIPlacementLayout {
	t.Helper()
	body := encode(t, assistantwire.UIPlacementPatch{Owner: client.owner, Revision: revision, Operations: operations})
	result := uiPlacementRequest(client.mux, http.MethodPatch, path, client.owner.HubScope, "full", body)
	if status != http.StatusOK {
		response[assistantwire.UIPlacementRejection](t, result, status)
		return assistantwire.UIPlacementLayout{}
	}
	layout := response[assistantwire.UIPlacementReceipt](t, result, status).Layout
	if got := client.get(t, path).Layout; !reflect.DeepEqual(layout, got) {
		t.Fatalf("receipt differs from GET: %s vs %s", encode(t, layout), encode(t, got))
	}
	return layout
}

func composerBucket(buckets []assistantwire.UIPlacementBucket, scope assistantwire.UIPlacementScope, region assistantwire.UIPlacementRegionID) assistantwire.UIPlacementBucket {
	for _, bucket := range buckets {
		if bucket.Scope == scope && bucket.RegionID == region {
			return bucket
		}
	}
	return assistantwire.UIPlacementBucket{}
}

func composerEntry(bucket assistantwire.UIPlacementBucket, id assistantwire.UIPlacementID) assistantwire.UIPlacementEntry {
	for _, entry := range bucket.Entries {
		if entry.ID == id {
			return entry
		}
	}
	return assistantwire.UIPlacementEntry{}
}

type composerBehavior struct {
	View         string
	Visibilities []assistantwire.UIPlacementVisibility
	Web          struct {
		Scopes  []assistantwire.UIPlacementScope
		Slots   []assistantwire.UIPlacementSlotID
		Choices []struct {
			ID       assistantwire.UIPlacementID
			Slot     assistantwire.UIPlacementSlotID
			Variants []assistantwire.UIPlacementEntryVariantID
		}
		EntryChoices []assistantwire.UIPlacementEntryChoices `json:"entry_choices"`
	}
	HeaderUpgrade struct {
		Previous, Override, Addition assistantwire.UIPlacementBucket
		Expected                     struct {
			Pinned, More, Hidden []assistantwire.UIPlacementID
		}
	} `json:"header_upgrade"`
	Model  assistantwire.UIPlacementEntry
	Mobile struct {
		Scopes         []assistantwire.UIPlacementScope
		Variants       []assistantwire.UIPlacementEntryVariantID
		InvalidVariant assistantwire.UIPlacementEntryVariantID `json:"invalid_variant"`
	}
	Unsupported []assistantwire.UIPlacementScope
	Edit        assistantwire.UIPlacementEntry
	Cases       []struct {
		Name          string
		Baseline      []assistantwire.UIPlacementBucket
		Before, After []assistantwire.UIPlacementID
	}
	Mixed struct {
		Entry      assistantwire.UIPlacementEntry
		LegacyMove struct {
			ID       assistantwire.UIPlacementID
			BeforeID assistantwire.UIPlacementID `json:"before_id"`
		} `json:"legacy_move"`
		After []assistantwire.UIPlacementID
		Steps []struct {
			Visibility, Legacy assistantwire.UIPlacementVisibility
		}
	}
}

func readComposerBehavior(t *testing.T) composerBehavior {
	t.Helper()
	data, err := os.ReadFile("../../../../../spec/fixtures/ui-placements/behavior.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture composerBehavior
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	if legacyPath+"?view="+fixture.View != presentationPath || len(fixture.Web.Scopes) != 2 || len(fixture.Web.Choices) != 6 ||
		len(fixture.Mobile.Scopes) != 6 || len(fixture.Mobile.Variants) != 2 || len(fixture.Cases) != 4 || len(fixture.Mixed.Steps) != 3 {
		t.Fatal("incomplete Composer behavior matrix")
	}
	return fixture
}

func TestNegotiatedPresentationCatalog(t *testing.T) {
	client := composerFixture(t)
	state := client.get(t, presentationPath)
	legacy := client.get(t, legacyPath)
	if state.Layout.Revision != legacy.Layout.Revision || !reflect.DeepEqual(legacy.Recommendation, publicRecommendation()) || !reflect.DeepEqual(legacy.Layout.Baseline, legacy.Recommendation.Baseline) {
		t.Fatal("a negotiated first GET changed the legacy initialization or recommendation")
	}
	for _, sheet := range [][]assistantwire.UIPlacementBucket{state.Layout.Baseline, state.Recommendation.Baseline, state.Effective} {
		for _, bucket := range sheet {
			if bucket.RegionID == statusRegion {
				t.Fatal("negotiated view duplicated the status region")
			}
		}
		for _, id := range []assistantwire.UIPlacementID{sourceID, workspaceID, quotaID, meterID, modelID} {
			if composerEntry(composerBucket(sheet, "global", actionsRegion), id).Binding == nil {
				t.Errorf("missing %s", id)
			}
		}
	}
	rec := state.Recommendation
	digest := rec.Digest
	rec.Digest = ""
	if digest == legacy.Recommendation.Digest || digest != fmt.Sprintf("%x", sha256.Sum256(encode(t, rec))) {
		t.Fatal("digest does not cover the returned view")
	}
	fixture := readComposerBehavior(t)
	if got := composerEntry(composerBucket(rec.Baseline, "global", actionsRegion), modelID); !reflect.DeepEqual(got, fixture.Model) {
		t.Fatalf("model binding = %+v, want %+v", got, fixture.Model)
	}
	if legacy.Recommendation.EntryChoices != nil {
		t.Fatal("V1 advertised presentation choices")
	}
	// The negotiated matrix contributes the per-scope choices; the global core/message.background-activity
	// two-state choice (#36137) is the one additional global entry choice.
	if want := len(fixture.Web.Scopes)*(len(fixture.Web.Choices)+len(fixture.Web.EntryChoices)) + len(fixture.Mobile.Scopes) + 1; len(rec.EntryChoices) != want {
		t.Fatalf("got %d scoped choices, want %d", len(rec.EntryChoices), want)
	}
	checkChoice := func(want assistantwire.UIPlacementEntryChoices) {
		t.Helper()
		if !slices.ContainsFunc(rec.EntryChoices, func(choice assistantwire.UIPlacementEntryChoices) bool { return reflect.DeepEqual(choice, want) }) {
			t.Errorf("missing choice: %+v", want)
		}
	}
	checkChoice(backgroundActivityChoice())
	for _, scope := range fixture.Web.Scopes {
		for _, choice := range fixture.Web.Choices {
			checkChoice(assistantwire.UIPlacementEntryChoices{Scope: scope, RegionID: actionsRegion, ID: choice.ID,
				Slots: fixture.Web.Slots, Variants: choice.Variants, Visibilities: fixture.Visibilities})
			want := assistantwire.UIPlacementEntry{ID: choice.ID, Slot: choice.Slot, Variant: choice.Variants[0]}
			if got := composerEntry(composerBucket(rec.Baseline, scope, actionsRegion), choice.ID); !reflect.DeepEqual(got, want) {
				t.Errorf("%s default = %+v, want %+v", scope, got, want)
			}
		}
		for _, choice := range fixture.Web.EntryChoices {
			choice.Scope = scope
			checkChoice(choice)
			want := assistantwire.UIPlacementEntry{ID: choice.ID, Variant: choice.Variants[0]}
			if got := composerEntry(composerBucket(rec.Baseline, scope, choice.RegionID), choice.ID); !reflect.DeepEqual(got, want) {
				t.Errorf("%s default = %+v, want %+v", scope, got, want)
			}
		}
	}
	for _, scope := range fixture.Mobile.Scopes {
		checkChoice(assistantwire.UIPlacementEntryChoices{Scope: scope, RegionID: actionsRegion, ID: modelID,
			Variants: fixture.Mobile.Variants, Visibilities: fixture.Visibilities})
		if entry := composerEntry(composerBucket(rec.Baseline, scope, actionsRegion), modelID); entry.ID != "" {
			t.Errorf("%s gained a model default: %+v", scope, entry)
		}
	}
	for _, choice := range rec.EntryChoices {
		if slices.Contains(fixture.Unsupported, choice.Scope) {
			t.Errorf("unsupported scope advertised %+v", choice)
		}
	}
}

func TestWebVariantAdoptsOnlyItsBinding(t *testing.T) {
	fixture := readComposerBehavior(t)
	for _, scope := range fixture.Web.Scopes {
		for _, choice := range fixture.Web.EntryChoices {
			t.Run(scope.String()+"/"+choice.ID.String(), func(t *testing.T) {
				client := composerFixture(t, []assistantwire.UIPlacementBucket{}...)
				before := client.get(t, presentationPath)
				target := assistantwire.UIPlacementTarget{Scope: scope, RegionID: choice.RegionID, ID: choice.ID}
				adopt := assistantwire.UIPlacementOp{Op: "adopt_recommendation", Revision: before.Layout.Revision, RecommendationDigest: before.Recommendation.Digest,
					Confirmed: []assistantwire.UIPlacementConfirmation{{Target: target, Leaf: "binding"}}}
				variant := choice.Variants[len(choice.Variants)-1]
				set := assistantwire.UIPlacementOp{Op: "set_entry_variant", Target: &target, EntryVariant: &variant}
				edited := client.patch(t, presentationPath, before.Layout.Revision, http.StatusOK, adopt, set)
				want := []assistantwire.UIPlacementBucket{{Scope: scope, RegionID: choice.RegionID, Entries: []assistantwire.UIPlacementEntry{{ID: choice.ID, Variant: variant}}}}
				if !reflect.DeepEqual(edited.Overrides, want) || len(edited.Baseline) != 1 || len(edited.Baseline[0].Entries) != 1 {
					t.Fatalf("non-minimal edit: %s", encode(t, edited))
				}
				binding := composerEntry(composerBucket(edited.Baseline, scope, choice.RegionID), choice.ID)
				if binding.Binding == nil || binding.Slot != "" || binding.Variant != "" {
					t.Fatalf("unexpected adoption: %+v", binding)
				}
				client.patch(t, legacyPath, edited.Revision, http.StatusBadRequest, set)
				client.patch(t, presentationPath, edited.Revision, http.StatusBadRequest, assistantwire.UIPlacementOp{Op: "set_slot", Target: &target, Slot: "bottom-bar"})
				if !slices.Contains(choice.Visibilities, more) {
					client.patch(t, presentationPath, edited.Revision, http.StatusBadRequest, assistantwire.UIPlacementOp{Op: "set_visibility", Target: &target, Visibility: more})
				}
				legacy := client.get(t, legacyPath)
				for _, sheet := range [][]assistantwire.UIPlacementBucket{legacy.Layout.Overrides, legacy.Effective} {
					if entry := composerEntry(composerBucket(sheet, scope, choice.RegionID), choice.ID); entry.Variant != "" {
						t.Fatalf("V1 exposed the negotiated variant: %+v", entry)
					}
				}
				old := client.patch(t, legacyPath, edited.Revision, http.StatusOK, assistantwire.UIPlacementOp{Op: "set_visibility", Target: &target, Visibility: hidden})
				if entry := composerEntry(composerBucket(client.get(t, presentationPath).Effective, scope, choice.RegionID), choice.ID); entry.Variant != variant || entry.Visibility != hidden {
					t.Fatalf("V1 write lost the presentation: %+v", entry)
				}
				cleared := client.patch(t, presentationPath, old.Revision, http.StatusOK, assistantwire.UIPlacementOp{Op: "clear_override", Target: &target, Leaf: "entry_variant"})
				if !reflect.DeepEqual(cleared.Baseline, edited.Baseline) || !reflect.DeepEqual(cleared.Overrides, old.Overrides) {
					t.Fatalf("clearing the variant changed another leaf: %s", encode(t, cleared))
				}
			})
		}
	}
}

func TestComposerMobileModelEdits(t *testing.T) {
	fixture := readComposerBehavior(t)
	full, compact := fixture.Mobile.Variants[0], fixture.Mobile.Variants[1]
	for _, scope := range fixture.Mobile.Scopes {
		t.Run(scope.String(), func(t *testing.T) {
			client := composerFixture(t)
			revision := client.get(t, presentationPath).Layout.Revision
			target := assistantwire.UIPlacementTarget{Scope: scope, RegionID: actionsRegion, ID: modelID}
			set := func(variant assistantwire.UIPlacementEntryVariantID) assistantwire.UIPlacementOp {
				return assistantwire.UIPlacementOp{Op: "set_entry_variant", Target: &target, EntryVariant: &variant}
			}
			key := settingKey(client.owner)
			writes, raw := client.store.PutsAndRaw(key)
			client.patch(t, legacyPath, revision, http.StatusBadRequest, set(compact))
			client.patch(t, presentationPath, revision, http.StatusBadRequest, set(fixture.Mobile.InvalidVariant))
			for _, slot := range fixture.Web.Slots {
				client.patch(t, presentationPath, revision, http.StatusBadRequest, set(compact), assistantwire.UIPlacementOp{Op: "set_slot", Target: &target, Slot: slot})
			}
			if puts, after := client.store.PutsAndRaw(key); puts != writes || !bytes.Equal(raw, after) || len(client.events) != 0 {
				t.Fatal("rejected edit wrote or published a partial change")
			}

			check := func(want assistantwire.UIPlacementEntryVariantID, ops ...assistantwire.UIPlacementOp) {
				t.Helper()
				puts, events := client.store.Puts(), len(client.events)
				layout := client.patch(t, presentationPath, revision, http.StatusOK, ops...)
				if client.store.Puts() != puts+1 || len(client.events) != events+1 || client.events[events].Revision != layout.Revision {
					t.Fatal("expected one write and invalidation for the accepted batch")
				}
				entry := composerEntry(composerBucket(layout.Overrides, scope, actionsRegion), modelID)
				if entry.Variant != want || entry.Visibility != more || entry.Slot != "" {
					t.Fatalf("want variant %q with unchanged visibility and no slot, got %+v", want, entry)
				}
				effective := client.get(t, presentationPath).Effective
				for _, device := range fixture.Mobile.Scopes {
					model := fixture.Model
					if device == scope {
						model.Visibility, model.Variant = more, want
					}
					if got := composerEntry(composerBucket(effective, device, actionsRegion), modelID); !reflect.DeepEqual(got, model) {
						t.Fatalf("%s saved model = %+v, want %+v", device, got, model)
					}
				}
				revision = layout.Revision
			}
			check(full, assistantwire.UIPlacementOp{Op: "set_visibility", Target: &target, Visibility: more}, set(full))
			check(compact, set(compact))
			legacy := client.get(t, legacyPath)
			if got := composerEntry(composerBucket(legacy.Layout.Overrides, scope, actionsRegion), modelID); got.Variant != "" || got.Visibility != more {
				t.Fatalf("unexpected V1 override: %+v", got)
			}
			check("", assistantwire.UIPlacementOp{Op: "clear_override", Target: &target, Leaf: "entry_variant"})
		})
	}
}

func TestComposerHistoryAndMinimalAdoption(t *testing.T) {
	fixture := readComposerBehavior(t)
	for _, scope := range fixture.Web.Scopes {
		for _, test := range fixture.Cases {
			t.Run(scope.String()+"/"+test.Name, func(t *testing.T) {
				client := composerFixture(t, test.Baseline...)
				key := settingKey(client.owner)
				writes, raw := client.store.PutsAndRaw(key)
				legacy := client.get(t, legacyPath)
				before := client.get(t, presentationPath)
				if puts, after := client.store.PutsAndRaw(key); puts != writes || !bytes.Equal(raw, after) || before.Layout.Revision != "first" {
					t.Fatal("reading a historical layout rewrote it")
				}
				check := func(got []assistantwire.UIPlacementEntry, ids []assistantwire.UIPlacementID, edited bool) {
					t.Helper()
					var want []assistantwire.UIPlacementEntry
					for _, id := range ids {
						entry := web(id, pinned)
						if edited && id == fixture.Edit.ID {
							entry.Variant = fixture.Edit.Variant
						}
						want = append(want, entry)
					}
					if !reflect.DeepEqual(got, want) {
						t.Fatalf("effective entries = %s, want %s", encode(t, got), encode(t, want))
					}
				}
				factor := assistantwire.UIPlacementScope(strings.TrimPrefix(scope.String(), "web:"))
				check(slices.Concat(composerBucket(legacy.Effective, factor, statusRegion).Entries, composerBucket(legacy.Effective, factor, actionsRegion).Entries), test.Before, false)
				check(composerBucket(before.Effective, scope, actionsRegion).Entries, test.Before, false)
				target := assistantwire.UIPlacementTarget{Scope: scope, RegionID: actionsRegion, ID: fixture.Edit.ID}
				baseline := slices.Clone(test.Baseline)
				var operations []assistantwire.UIPlacementOp
				if !slices.Contains(test.Before, target.ID) {
					operations = append(operations, assistantwire.UIPlacementOp{Op: "adopt_recommendation", Revision: "first", RecommendationDigest: before.Recommendation.Digest,
						Confirmed: []assistantwire.UIPlacementConfirmation{{Target: target, Leaf: "binding"}}})
					baseline = append(baseline, assistantwire.UIPlacementBucket{Scope: scope, RegionID: actionsRegion, Entries: []assistantwire.UIPlacementEntry{web(target.ID, pinned)}})
				}
				operations = append(operations, assistantwire.UIPlacementOp{Op: "set_entry_variant", Target: &target, EntryVariant: &fixture.Edit.Variant})
				client.patch(t, presentationPath, "first", http.StatusOK, operations...)
				after := client.get(t, presentationPath)
				check(composerBucket(after.Effective, scope, actionsRegion).Entries, test.After, true)
				want := []assistantwire.UIPlacementBucket{{Scope: scope, RegionID: actionsRegion, Entries: []assistantwire.UIPlacementEntry{fixture.Edit}}}
				if !reflect.DeepEqual(after.Layout.Overrides, want) {
					t.Fatalf("expected a single variant override, got %s", encode(t, after.Layout.Overrides))
				}
				for _, other := range publicScopes {
					if other != scope && !reflect.DeepEqual(composerBucket(before.Effective, other, actionsRegion), composerBucket(after.Effective, other, actionsRegion)) {
						t.Fatalf("%s edit changed %s", scope, other)
					}
				}
				v1 := client.get(t, legacyPath)
				if !reflect.DeepEqual(v1.Layout.Baseline, baseline) {
					t.Fatalf("unexpected legacy adoption: %+v", v1.Layout.Baseline)
				}
			})
		}
	}
}

func TestComposerBehaviorMixedViews(t *testing.T) {
	fixture := readComposerBehavior(t)
	mixed := fixture.Mixed
	var baseline []assistantwire.UIPlacementBucket
	for _, sample := range fixture.Cases {
		if sample.Name == "both" {
			baseline = sample.Baseline
		}
	}
	for _, scope := range fixture.Web.Scopes {
		for _, slot := range fixture.Web.Slots {
			t.Run(scope.String()+"/"+string(slot), func(t *testing.T) {
				client := composerFixture(t, baseline...)
				revision := client.get(t, presentationPath).Layout.Revision
				for index, step := range mixed.Steps {
					var ops []assistantwire.UIPlacementOp
					want := make(map[assistantwire.UIPlacementID]assistantwire.UIPlacementEntry)
					for _, choice := range fixture.Web.Choices {
						target := assistantwire.UIPlacementTarget{Scope: scope, RegionID: actionsRegion, ID: choice.ID}
						entry := web(choice.ID, step.Visibility)
						entry.Slot, entry.Variant = slot, choice.Variants[len(choice.Variants)-1]
						want[choice.ID] = entry
						if index == 0 {
							ops = append(ops, assistantwire.UIPlacementOp{Op: "set_slot", Target: &target, Slot: slot},
								assistantwire.UIPlacementOp{Op: "set_entry_variant", Target: &target, EntryVariant: &entry.Variant})
						}
						ops = append(ops, assistantwire.UIPlacementOp{Op: "set_visibility", Target: &target, Visibility: step.Visibility})
					}
					revision = client.patch(t, presentationPath, revision, http.StatusOK, ops...).Revision
					legacy := client.get(t, legacyPath)
					if got := composerEntry(composerBucket(legacy.Effective, scope, statusRegion), mixed.Entry.ID); !reflect.DeepEqual(got, web(mixed.Entry.ID, step.Legacy)) {
						t.Fatalf("V1 projected %s as %+v", step.Visibility, got)
					}
					if index == 0 {
						oldTarget := assistantwire.UIPlacementTarget{Scope: scope, RegionID: statusRegion, ID: mixed.LegacyMove.ID}
						move := assistantwire.UIPlacementOp{Op: "move_before", Target: &oldTarget, BeforeID: mixed.LegacyMove.BeforeID}
						revision = client.patch(t, legacyPath, revision, http.StatusOK, move).Revision
					}
					got := composerBucket(client.get(t, presentationPath).Effective, scope, actionsRegion).Entries
					var ordered []assistantwire.UIPlacementEntry
					for _, id := range mixed.After {
						ordered = append(ordered, want[id])
					}
					if !reflect.DeepEqual(got, ordered) {
						t.Fatalf("%s after V1 reorder: %s, want %s", step.Visibility, encode(t, got), encode(t, ordered))
					}
				}
			})
		}
	}
}

func TestComposerAlternatingWriters(t *testing.T) {
	client := composerFixture(t)
	key := settingKey(client.owner)
	client.store.SetRaw(key, json.RawMessage(`{
		"owner":{"kind":"hub_public","hub_scope":"example-hub","manager_id":"carrier"},"revision":"first","future":17,
		"baseline":[
			{"scope":"global","region_id":"core/composer.actions","entries":[
				{"id":"core/composer.model","binding":{"hosts":["web"]},"visibility":"pinned"},
				{"id":"core/composer.context-meter","binding":{"hosts":["web"]},"visibility":"pinned"}]},
			{"scope":"global","region_id":"core/composer.status-bar","future_bucket":18,"limit":3,"entries":[
				{"id":"core/composer.status-source","binding":{"hosts":["web"],"future_binding":19},"visibility":"pinned"},
				{"id":"core/composer.status-quota","binding":{"hosts":["web"]},"visibility":"pinned"},
				{"id":"core/composer.status-workspace","binding":{"hosts":["web"]},"visibility":"pinned"},
				{"id":"future/status","future_entry":20}]}],
		"overrides":[]}`))
	const scope = "web:regular"
	source := assistantwire.UIPlacementTarget{Scope: scope, RegionID: actionsRegion, ID: sourceID}
	meter := assistantwire.UIPlacementTarget{Scope: scope, RegionID: actionsRegion, ID: meterID}
	variant := assistantwire.UIPlacementEntryVariantID("icon")
	first := client.patch(t, presentationPath, "first", http.StatusOK,
		assistantwire.UIPlacementOp{Op: "set_slot", Target: &source, Slot: "in-composer"},
		assistantwire.UIPlacementOp{Op: "set_entry_variant", Target: &source, EntryVariant: &variant},
		assistantwire.UIPlacementOp{Op: "set_visibility", Target: &source, Visibility: more},
		assistantwire.UIPlacementOp{Op: "move_before", Target: &meter, BeforeID: quotaID})
	legacy := client.get(t, legacyPath)
	old := composerEntry(composerBucket(legacy.Layout.Overrides, scope, statusRegion), sourceID)
	if old.Visibility != pinned || old.Slot != "" || old.Variant != "" || legacy.Layout.Revision != first.Revision || composerEntry(composerBucket(legacy.Effective, scope, statusRegion), sourceID).Visibility != pinned {
		t.Fatalf("old reader cannot use status fallback: %+v", old)
	}
	check := func(visibility assistantwire.UIPlacementVisibility, want ...string) {
		t.Helper()
		state := client.get(t, presentationPath)
		entry := composerEntry(composerBucket(state.Effective, scope, actionsRegion), sourceID)
		if entry.Slot != "in-composer" || entry.Variant != variant || entry.Visibility != visibility {
			t.Fatalf("unrelated intent lost: %+v", entry)
		}
		if got := placementsOn(state.Effective, scope, actionsRegion, "web"); !slices.Equal(got, want) {
			t.Fatalf("order %v, want %v", got, want)
		}
	}
	check(more, sourceID+"=more", meterID+"=pinned", quotaID+"=pinned", workspaceID+"=pinned", modelID+"=pinned")
	oldSource := assistantwire.UIPlacementTarget{Scope: scope, RegionID: statusRegion, ID: sourceID}
	oldWorkspace := assistantwire.UIPlacementTarget{Scope: scope, RegionID: statusRegion, ID: workspaceID}
	move := assistantwire.UIPlacementOp{Op: "move_before", Target: &oldWorkspace, BeforeID: quotaID}
	client.patch(t, legacyPath, "first", http.StatusConflict, move)
	second := client.patch(t, legacyPath, first.Revision, http.StatusOK, move)
	check(more, sourceID+"=more", meterID+"=pinned", workspaceID+"=pinned", quotaID+"=pinned", modelID+"=pinned")
	third := client.patch(t, legacyPath, second.Revision, http.StatusOK, assistantwire.UIPlacementOp{Op: "set_visibility", Target: &oldSource, Visibility: hidden})
	check(hidden, sourceID+"=hidden", meterID+"=pinned", workspaceID+"=pinned", quotaID+"=pinned", modelID+"=pinned")
	if composerEntry(composerBucket(third.Overrides, scope, statusRegion), sourceID).Visibility != hidden {
		t.Fatal("explicitly hidden status was pinned")
	}
	fourth := client.patch(t, presentationPath, third.Revision, http.StatusOK, assistantwire.UIPlacementOp{Op: "clear_override", Target: &source, Leaf: "slot"})
	if got := composerEntry(composerBucket(fourth.Overrides, scope, actionsRegion), sourceID); got.Slot != "" || got.Visibility != hidden || got.Variant != variant {
		t.Fatalf("clear touched other leaves: %+v", got)
	}
	puts, raw := client.store.PutsAndRaw(key)
	if puts != 4 || len(client.events) != 4 || client.events[3].Revision != fourth.Revision {
		t.Fatalf("expected one write and event per batch: %d, %+v", puts, client.events)
	}
	for _, fragment := range []string{`"future":17`, `"future_bucket":18`, `"future_binding":19`, `"future_entry":20`, `"limit":3`} {
		if !bytes.Contains(raw, []byte(fragment)) {
			t.Errorf("lost %s in %s", fragment, raw)
		}
	}
}

func TestComposerRejectsUnnegotiatedAndOutOfScopeEdits(t *testing.T) {
	client := composerFixture(t)
	state := client.get(t, presentationPath)
	legacy := client.get(t, legacyPath)
	key := settingKey(client.owner)
	writes, raw := client.store.PutsAndRaw(key)
	model := assistantwire.UIPlacementTarget{Scope: "web:compact", RegionID: actionsRegion, ID: modelID}
	adopt := assistantwire.UIPlacementOp{Op: "adopt_recommendation", Revision: state.Layout.Revision, RecommendationDigest: legacy.Recommendation.Digest,
		Confirmed: []assistantwire.UIPlacementConfirmation{{Target: model, Leaf: "slot"}}}
	client.patch(t, presentationPath, state.Layout.Revision, http.StatusConflict, adopt)
	slot := assistantwire.UIPlacementOp{Op: "set_slot", Target: &model, Slot: "bottom-bar"}
	client.patch(t, legacyPath, state.Layout.Revision, http.StatusBadRequest, slot)
	compact := assistantwire.UIPlacementEntryVariantID("compact")
	client.patch(t, presentationPath, state.Layout.Revision, http.StatusBadRequest, assistantwire.UIPlacementOp{
		Op: "set_entry_variant", EntryVariant: &compact, Target: &assistantwire.UIPlacementTarget{Scope: "macos:regular", RegionID: actionsRegion, ID: modelID},
	})
	for _, target := range []assistantwire.UIPlacementTarget{
		{Scope: "ios:compact", RegionID: actionsRegion, ID: modelID},
		{Scope: "global", RegionID: actionsRegion, ID: modelID},
		{Scope: "web:compact", RegionID: actionsRegion, ID: "core/composer.attach-local"},
		{Scope: "web:compact", RegionID: statusRegion, ID: quotaID},
	} {
		client.patch(t, presentationPath, state.Layout.Revision, http.StatusBadRequest, slot, assistantwire.UIPlacementOp{Op: "set_slot", Target: &target, Slot: "bottom-bar"})
	}
	for _, path := range []string{legacyPath + "?view=unknown", presentationPath + "&view=other", "/api/v1/managers/carrier/navigation/placements?view=ui_placements_entry_presentation_v1"} {
		response[assistantwire.UIPlacementRejection](t, uiPlacementRequest(client.mux, http.MethodGet, path, client.owner.HubScope, "full", nil), http.StatusBadRequest)
	}
	if puts, record := client.store.PutsAndRaw(key); writes != puts || !bytes.Equal(raw, record) || len(client.events) != 0 {
		t.Fatal("rejected batch wrote or published a partial change")
	}
	adopt.RecommendationDigest = state.Recommendation.Digest
	next := client.patch(t, presentationPath, state.Layout.Revision, http.StatusOK, adopt)
	if entry := composerEntry(composerBucket(next.Baseline, model.Scope, actionsRegion), model.ID); entry.Slot != "in-composer" || entry.Variant != "" || entry.Binding != nil {
		t.Fatalf("adoption did not isolate the confirmed Web default: %+v", entry)
	}
}

func TestComposerScopedStatusFollowsInheritedBindings(t *testing.T) {
	client := composerFixture(t,
		assistantwire.UIPlacementBucket{Scope: "global", RegionID: actionsRegion, Entries: []assistantwire.UIPlacementEntry{web(meterID, pinned), web(modelID, pinned)}},
		assistantwire.UIPlacementBucket{Scope: "web:regular", RegionID: statusRegion, Entries: []assistantwire.UIPlacementEntry{web(quotaID, pinned), web(sourceID, pinned)}},
	)
	check := func() {
		t.Helper()
		state := client.get(t, presentationPath)
		if got := placementsOn(state.Effective, "web:regular", actionsRegion, "web"); !slices.Equal(got, []string{quotaID + "=pinned", sourceID + "=pinned", meterID + "=pinned", modelID + "=pinned"}) {
			t.Fatalf("narrow status preceded by inherited meter: %v", got)
		}
		if got := placementsOn(state.Effective, "web:compact", actionsRegion, "web"); !slices.Equal(got, []string{meterID + "=pinned", modelID + "=pinned"}) {
			t.Fatalf("narrow status leaked to compact: %v", got)
		}
	}
	check()
	variant := assistantwire.UIPlacementEntryVariantID("percent")
	edited := client.patch(t, presentationPath, "first", http.StatusOK, assistantwire.UIPlacementOp{Op: "set_entry_variant", EntryVariant: &variant,
		Target: &assistantwire.UIPlacementTarget{Scope: "web:regular", RegionID: actionsRegion, ID: meterID}})
	check()
	client.patch(t, presentationPath, edited.Revision, http.StatusOK, assistantwire.UIPlacementOp{Op: "move_before", BeforeID: sourceID,
		Target: &assistantwire.UIPlacementTarget{Scope: "web:regular", RegionID: actionsRegion, ID: modelID}})
	want := []string{quotaID + "=pinned", modelID + "=pinned", sourceID + "=pinned", meterID + "=pinned"}
	if got := placementsOn(client.get(t, presentationPath).Effective, "web:regular", actionsRegion, "web"); !slices.Equal(got, want) {
		t.Fatalf("first drag changed the relative order of unmoved entries: %v, want %v", got, want)
	}
}

// Reduced from a row edited by the pre-presentation Manager (59ba047e70). It changed visibility and
// status order without knowing the entry leaves or the cross-region positions on the actions bucket.
func TestComposerAfterManagerRollback(t *testing.T) {
	client := composerFixture(t)
	client.store.SetRaw(settingKey(client.owner), json.RawMessage(`{
		"owner":{"kind":"hub_public","hub_scope":"example-hub","manager_id":"carrier"},"revision":"rollback",
		"baseline":[
			{"scope":"global","region_id":"core/composer.actions","entries":[{"id":"core/composer.context-meter","binding":{"hosts":["web"]},"visibility":"pinned"}]},
			{"scope":"global","region_id":"core/composer.status-bar","entries":[
				{"id":"core/composer.status-source","binding":{"hosts":["web"]},"visibility":"pinned"},
				{"id":"core/composer.status-workspace","binding":{"hosts":["web"]},"visibility":"pinned"},
				{"id":"core/composer.status-quota","binding":{"hosts":["web"]},"visibility":"pinned"}]}],
		"overrides":[
			{"scope":"web:regular","region_id":"core/composer.actions","composer_status_positions":[0,2,3],"order":["core/composer.context-meter"]},
			{"scope":"web:regular","region_id":"core/composer.status-bar","entries":[{"id":"core/composer.status-source","slot":"in-composer","variant":"icon","visibility":"hidden"}],
			 "order":["core/composer.status-source","core/composer.status-quota","core/composer.status-workspace"]}]}`))
	state := client.get(t, presentationPath)
	want := []string{sourceID + "=hidden", meterID + "=pinned", quotaID + "=pinned", workspaceID + "=pinned"}
	if got := placementsOn(state.Effective, "web:regular", actionsRegion, "web"); !slices.Equal(got, want) {
		t.Fatalf("rollback order %v, want %v", got, want)
	}
	source := composerEntry(composerBucket(state.Effective, "web:regular", actionsRegion), sourceID)
	if source.Slot != "in-composer" || source.Variant != "icon" {
		t.Fatalf("could not recover the new leaves: %+v", source)
	}
}
