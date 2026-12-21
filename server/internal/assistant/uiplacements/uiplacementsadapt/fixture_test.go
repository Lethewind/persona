package uiplacementsadapt_test

import (
	"bytes"
	"encoding/json"
	"os"
	"reflect"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/uiplacements/uiplacementsadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

func readFixture[T any](t *testing.T, name string) T {
	t.Helper()
	data, err := os.ReadFile("../../../../../spec/fixtures/ui-placements/" + name + ".json")
	if err != nil {
		t.Fatal(err)
	}
	var table T
	if err := json.Unmarshal(data, &table); err != nil {
		t.Fatal(err)
	}
	return table
}

func fixtures[T any](t *testing.T, name string) []T {
	t.Helper()
	table := readFixture[struct{ Cases []T }](t, name)
	if len(table.Cases) == 0 {
		t.Fatalf("%s has no cases", name)
	}
	return table.Cases
}

func TestWebEntryVariantsOnAcceptedBindings(t *testing.T) {
	fixture := readFixture[struct {
		Web struct {
			Scopes       []assistantwire.UIPlacementScope
			EntryChoices []assistantwire.UIPlacementEntryChoices `json:"entry_choices"`
		}
	}](t, "behavior")
	for _, choice := range fixture.Web.EntryChoices {
		entry := assistantwire.UIPlacementEntry{ID: choice.ID, Binding: &assistantwire.UIPlacementBinding{Hosts: []string{"web"}}, Visibility: "pinned"}
		baseline := []assistantwire.UIPlacementBucket{{Scope: "global", RegionID: choice.RegionID, Entries: []assistantwire.UIPlacementEntry{entry}}}
		row, err := uiplacementsadapt.Initialize(uiplacementsadapt.Record{}, presentationOwner(), "first", baseline)
		if err != nil {
			t.Fatal(err)
		}
		row.EntryPresentation = true
		for _, scope := range fixture.Web.Scopes {
			choice.Scope = scope
			rec := assistantwire.UIPlacementRecommendation{Digest: "preview", Baseline: baseline, EntryChoices: []assistantwire.UIPlacementEntryChoices{choice}}
			target := assistantwire.UIPlacementTarget{Scope: scope, RegionID: choice.RegionID, ID: choice.ID}
			for _, variant := range choice.Variants {
				edited := patchLayout(t, row, rec, "second", assistantwire.UIPlacementOp{Op: "set_entry_variant", Target: &target, EntryVariant: &variant})
				for _, other := range fixture.Web.Scopes {
					want := entry
					if scope == other {
						want.Variant = variant
					}
					projectionFixture{Scope: other, Projection: []assistantwire.UIPlacementBucket{{
						Scope: other, RegionID: choice.RegionID, Entries: []assistantwire.UIPlacementEntry{want},
					}}}.check(t, edited, rec)
				}
				cleared := patchLayout(t, edited, rec, "third", assistantwire.UIPlacementOp{Op: "clear_override", Target: &target, Leaf: "entry_variant"})
				if !reflect.DeepEqual(cleared.Receipt.Layout.Baseline, baseline) {
					t.Fatalf("%s/%s: editing a variant changed the baseline: %s", scope, choice.ID, cleared.Stored)
				}
				projectionFixture{Scope: scope, Projection: []assistantwire.UIPlacementBucket{{
					Scope: scope, RegionID: choice.RegionID, Entries: []assistantwire.UIPlacementEntry{entry},
				}}}.check(t, cleared, rec)
			}
		}
	}
}

func TestComposerBehaviorAcrossAvailabilityChanges(t *testing.T) {
	type history struct {
		Name     string
		Baseline []assistantwire.UIPlacementBucket
		Before   []assistantwire.UIPlacementID
	}
	for _, sample := range fixtures[history](t, "behavior") {
		t.Run(sample.Name, func(t *testing.T) {
			row, err := uiplacementsadapt.Initialize(uiplacementsadapt.Record{}, presentationOwner(), "first", sample.Baseline)
			if err != nil {
				t.Fatal(err)
			}
			row.EntryPresentation = true
			catalog := assistantwire.UIPlacementRecommendation{Digest: "offline", Baseline: []assistantwire.UIPlacementBucket{}}
			offline, err := uiplacementsadapt.Read(row, catalog)
			if err != nil {
				t.Fatal(err)
			}
			for _, bucket := range offline.Effective {
				if len(bucket.Entries) != 0 {
					t.Fatalf("unavailable entries still rendered: %+v", bucket)
				}
			}
			catalog.Digest, catalog.Baseline = "available", uiplacementsadapt.ComposerBaseline(sample.Baseline)
			online, err := uiplacementsadapt.Read(row, catalog)
			if err != nil {
				t.Fatal(err)
			}
			var entries []assistantwire.UIPlacementEntry
			for _, bucket := range sample.Baseline {
				entries = append(entries, bucket.Entries...)
			}
			want := []assistantwire.UIPlacementBucket{}
			if len(entries) != 0 {
				want = append(want, assistantwire.UIPlacementBucket{Scope: "global", RegionID: "core/composer.actions", Entries: entries, Order: sample.Before})
			}
			if !reflect.DeepEqual(offline.Layout, online.Layout) || !reflect.DeepEqual(online.Layout.Baseline, want) {
				t.Fatalf("availability changed accepted intent: offline %+v, online %+v, want %+v", offline.Layout, online.Layout, want)
			}
			var ids []assistantwire.UIPlacementID
			for _, bucket := range online.Effective {
				if bucket.Scope == "global" {
					for _, entry := range bucket.Entries {
						ids = append(ids, entry.ID)
					}
				}
			}
			if !slices.Equal(ids, sample.Before) {
				t.Fatalf("reactivated order = %v, want %v", ids, sample.Before)
			}
		})
	}
}

func withoutStoredProtectedUndo(t *testing.T, raw json.RawMessage) json.RawMessage {
	t.Helper()
	var row map[string]json.RawMessage
	if err := json.Unmarshal(raw, &row); err != nil {
		t.Fatal(err)
	}
	delete(row, "protected_undo")
	out, err := json.Marshal(row)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func matchJSON(t *testing.T, got, want json.RawMessage) {
	t.Helper()
	decode := func(raw json.RawMessage) any {
		t.Helper()
		d := json.NewDecoder(bytes.NewReader(raw))
		d.UseNumber()
		var v any
		if err := d.Decode(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	if !reflect.DeepEqual(decode(got), decode(want)) {
		t.Fatalf("JSON differs\ngot  %s\nwant %s", got, want)
	}
}

type wireCase struct {
	Name  string
	Input struct {
		Layout         json.RawMessage
		Patch          assistantwire.UIPlacementPatch
		Recommendation assistantwire.UIPlacementRecommendation
	}
	Expected struct {
		Receipt assistantwire.UIPlacementReceipt
	}
}

func TestWireFixtureAppliesEveryNamedOperation(t *testing.T) {
	for _, c := range fixtures[wireCase](t, "wire") {
		t.Run(c.Name, func(t *testing.T) {
			receipt := c.Expected.Receipt
			got, err := uiplacementsadapt.Patch(uiplacementsadapt.Record{Stored: c.Input.Layout}, c.Input.Recommendation, c.Input.Patch, receipt.Layout.Revision)
			if err != nil || got.Rejection != nil {
				t.Fatalf("patch returned rejection %v, error %v", got.Rejection, err)
			}
			if !reflect.DeepEqual(got.Receipt, &receipt) {
				t.Errorf("receipt = %+v, want %+v", got.Receipt, receipt)
			}
			want, err := json.Marshal(receipt.Layout)
			if err != nil {
				t.Fatal(err)
			}
			// The stored row additionally carries the server-private protected-undo record (pre-image), which is
			// never part of the wire layout. Compare the layout envelope after removing that internal member.
			matchJSON(t, withoutStoredProtectedUndo(t, got.Stored), want)
		})
	}
}

type writeCase struct {
	Name  string
	Input struct {
		Layout         json.RawMessage
		Recommendation *assistantwire.UIPlacementRecommendation
		Steps          []struct {
			Request      assistantwire.UIPlacementPatch
			NextRevision assistantwire.UIPlacementRevision `json:"next_revision"`
			Rejection    *assistantwire.UIPlacementRejection
		}
	}
	Expected struct {
		Layout json.RawMessage
		Views  []projectionFixture
	}
}

func TestNamedWriteFixturesPreserveTheSettingOrRejectTheWholeBatch(t *testing.T) {
	canonical := fixtures[wireCase](t, "wire")[0].Input
	for _, c := range fixtures[writeCase](t, "writes") {
		t.Run(c.Name, func(t *testing.T) {
			initial := c.Input.Layout
			if initial == nil {
				initial = canonical.Layout
			}
			recommendation := canonical.Recommendation
			if c.Input.Recommendation != nil {
				recommendation = *c.Input.Recommendation
			}
			current := uiplacementsadapt.Record{Stored: initial}
			for i, step := range c.Input.Steps {
				got, err := uiplacementsadapt.Patch(current, recommendation, step.Request, step.NextRevision)
				if err != nil || !reflect.DeepEqual(got.Rejection, step.Rejection) {
					t.Fatalf("step %d: rejection %v, error %v, want rejection %v", i, got.Rejection, err, step.Rejection)
				}
				if step.Rejection != nil {
					if got.Stored != nil || got.Receipt != nil {
						t.Fatalf("step %d: refused batch returned a write or receipt", i)
					}
				} else {
					if got.Receipt == nil || got.Receipt.Layout.Revision != step.NextRevision {
						t.Fatalf("step %d: receipt = %+v, want revision %s", i, got.Receipt, step.NextRevision)
					}
					current = got
				}
			}
			want := c.Expected.Layout
			if want == nil {
				want = initial
			}
			matchJSON(t, current.Stored, want)
			for _, view := range c.Expected.Views {
				view.check(t, current, recommendation)
			}
		})
	}
}

type projectionFixture struct {
	Scope      assistantwire.UIPlacementScope
	Projection []assistantwire.UIPlacementBucket
}

func (view projectionFixture) check(t *testing.T, current uiplacementsadapt.Record, rec assistantwire.UIPlacementRecommendation) []assistantwire.UIPlacementBucket {
	t.Helper()
	got, err := uiplacementsadapt.Project(current, rec, view.Scope)
	if err != nil || !reflect.DeepEqual(got, view.Projection) {
		t.Fatalf("%s at %s: projection = %+v, error %v, want %+v", view.Scope, rec.Digest, got, err, view.Projection)
	}
	return got
}

type visibleEntry struct {
	Region     assistantwire.UIPlacementRegionID `json:"region_id"`
	ID         assistantwire.UIPlacementID
	Visibility assistantwire.UIPlacementVisibility
	Group      string
	Variant    assistantwire.UIPlacementVariantID
}

type upgradeCase struct {
	Name  string
	Input struct {
		Layout json.RawMessage
		Before assistantwire.UIPlacementRecommendation
		After  assistantwire.UIPlacementRecommendation
	}
	Expected struct {
		Views []struct {
			projectionFixture
			Host    string
			Visible []visibleEntry
		}
	}
}

func TestUpgradeFixturesFreezeTheVisibleLayout(t *testing.T) {
	for _, c := range fixtures[upgradeCase](t, "upgrades") {
		t.Run(c.Name, func(t *testing.T) {
			current := uiplacementsadapt.Record{Stored: c.Input.Layout}
			for _, view := range c.Expected.Views {
				for _, rec := range []assistantwire.UIPlacementRecommendation{c.Input.Before, c.Input.After} {
					got := view.check(t, current, rec)
					var visible []visibleEntry
					for _, bucket := range got {
						for _, entry := range bucket.Entries {
							if entry.Binding != nil && slices.Contains(entry.Binding.Hosts, view.Host) &&
								entry.Visibility != assistantwire.UIPlacementVisibilityHidden {
								visible = append(visible, visibleEntry{bucket.RegionID, entry.ID, entry.Visibility, entry.Binding.Group, bucket.Variant})
							}
						}
					}
					if !slices.Equal(visible, view.Visible) {
						t.Errorf("%s at %s: visible = %+v, want %+v", view.Host, rec.Digest, visible, view.Visible)
					}
				}
			}
		})
	}
}

type activationCase struct {
	Name  string
	Input struct {
		FirstInitial  assistantwire.UIPlacementLayout  `json:"first_initial"`
		SecondInitial *assistantwire.UIPlacementLayout `json:"second_initial"`
	}
	Expected struct {
		FirstRead  json.RawMessage `json:"first_read"`
		SecondRead json.RawMessage `json:"second_read"`
	}
}

func initialize(raw json.RawMessage, initial assistantwire.UIPlacementLayout) (json.RawMessage, error) {
	got, err := uiplacementsadapt.Initialize(uiplacementsadapt.Record{Stored: raw}, initial.Owner, initial.Revision, initial.Baseline)
	return got.Stored, err
}

func TestActivationFixturesKeepTheFirstBaseline(t *testing.T) {
	for _, c := range fixtures[activationCase](t, "activation") {
		t.Run(c.Name, func(t *testing.T) {
			got, err := initialize(nil, c.Input.FirstInitial)
			if err != nil {
				t.Fatal(err)
			}
			matchJSON(t, got, c.Expected.FirstRead)
			if c.Input.SecondInitial != nil {
				got, err = initialize(got, *c.Input.SecondInitial)
				if err != nil {
					t.Fatal(err)
				}
				matchJSON(t, got, c.Expected.SecondRead)
			}
		})
	}
}
