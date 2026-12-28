package record

import (
	"encoding/json"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// legacyPreChangeSameReplySuggestion mirrors unmodified pre-fix SameReplySuggestion (without
// clearing PublishedByExtension/PublishedByExtensionName or knowing the private caller fields)
// to verify rollback reads of newly persisted on-demand extension drafts still match physical replies.
func legacyPreChangeSameReplySuggestion(a, b *InboxSuggestion, ignoreDraftingProvenance bool) bool {
	if a == nil || b == nil || a.Kind != SuggestReply || b.Kind != SuggestReply || a.Handback || b.Handback {
		return false
	}
	x, y := *a, *b
	x.Note, y.Note, x.Due, y.Due, x.Cwd, y.Cwd, x.MachineID, y.MachineID = "", "", "", "", "", "", "", ""
	if ignoreDraftingProvenance {
		x.Conversation, y.Conversation, x.Owner, y.Owner = nil, nil, nil, nil
	}
	x.ReplyCategory, y.ReplyCategory, x.ReplyMode, y.ReplyMode = "", "", "", ""
	x.ReplyClassifiedOf, y.ReplyClassifiedOf, x.ReplyPolicyRev, y.ReplyPolicyRev = "", "", "", ""
	x.ReplyReviewed, y.ReplyReviewed = false, false
	x.ReplyInstruction, y.ReplyInstruction = "", ""
	x.ReplyPublicationFailed, y.ReplyPublicationFailed = false, false
	x.OnDemand, y.OnDemand = false, false
	x.ReplyPublicationPending, y.ReplyPublicationPending = false, false
	if !slices.Equal(x.Changes, y.Changes) || !slices.Equal(x.Mentions, y.Mentions) {
		return false
	}
	x.Changes, y.Changes = nil, nil
	x.Mentions, y.Mentions = nil, nil
	x.Links, y.Links = nil, nil
	x.ReplyPolicy, y.ReplyPolicy = nil, nil
	x.LintReport, y.LintReport, x.TelemetryLintReport, y.TelemetryLintReport, x.ComposeAnnotated, y.ComposeAnnotated = nil, nil, nil, nil, false, false
	x.Version, y.Version, x.At, y.At, x.ToneCard, x.DraftSeq, y.DraftSeq, x.DraftSeqKnown, y.DraftSeqKnown = 0, 0, time.Time{}, time.Time{}, y.ToneCard, 0, 0, false, false
	return reflect.DeepEqual(x, y)
}

func TestSameReplySuggestionOnDemandExtensionProvenance(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	base := func() *InboxSuggestion {
		return &InboxSuggestion{
			Version:  1,
			Kind:     SuggestReply,
			Text:     "I will review this afternoon.",
			SourceOf: "target-hash-1",
			At:       now,
		}
	}

	t.Run("SetDraftAttribution separates on-demand mirrors from explicit publishes", func(t *testing.T) {
		onDemandExt := base()
		onDemandExt.SetDraftAttribution(false, "ext-alpha", "Extension Alpha")
		if !onDemandExt.OnDemand || onDemandExt.PublishedByExtension != "" || onDemandExt.PublishedByExtensionName != "" ||
			onDemandExt.onDemandExtension != "ext-alpha" || onDemandExt.onDemandExtensionName != "Extension Alpha" {
			t.Fatalf("on-demand ext suggestion = %+v", onDemandExt)
		}

		explicitExt := base()
		explicitExt.SetDraftAttribution(true, "ext-alpha", "Extension Alpha")
		if explicitExt.OnDemand || explicitExt.PublishedByExtension != "ext-alpha" || explicitExt.PublishedByExtensionName != "Extension Alpha" ||
			explicitExt.onDemandExtension != "" || explicitExt.onDemandExtensionName != "" {
			t.Fatalf("explicit ext suggestion = %+v", explicitExt)
		}

		ownerDraft := base()
		ownerDraft.SetDraftAttribution(false, "", "")
		if !ownerDraft.OnDemand || ownerDraft.PublishedByExtension != "" || ownerDraft.onDemandExtension != "" {
			t.Fatalf("owner on-demand suggestion = %+v", ownerDraft)
		}
	})

	t.Run("on-demand extension draft matches twin and handoff suggestions", func(t *testing.T) {
		twin := base()
		extOnDemand := base()
		extOnDemand.Version = 2
		extOnDemand.SetDraftAttribution(false, "ext-alpha", "Extension Alpha")

		if !SameReplySuggestion(twin, extOnDemand, false) {
			t.Fatal("SameReplySuggestion(twin, extOnDemand, false) = false, want true")
		}
		if !SameReplySuggestion(extOnDemand, twin, false) {
			t.Fatal("SameReplySuggestion(extOnDemand, twin, false) = false, want true")
		}

		handoff := base()
		handoff.Conversation = &assistantwire.SessionRef{MachineID: "m1", SessionID: "s1"}
		handoff.Owner = &assistantwire.SessionRef{MachineID: "m1", SessionID: "s1"}
		if SameReplySuggestion(handoff, extOnDemand, false) {
			t.Fatal("SameReplySuggestion(handoff, extOnDemand, false) = true, want false when drafting provenance is not ignored")
		}
		if !SameReplySuggestion(handoff, extOnDemand, true) {
			t.Fatal("SameReplySuggestion(handoff, extOnDemand, true) = false, want true when projecting uncertain send onto on-demand draft")
		}
	})

	t.Run("cross-extension and legacy on-demand drafts normalize to same physical reply", func(t *testing.T) {
		extA := base()
		extA.SetDraftAttribution(false, "ext-alpha", "Extension Alpha")

		extB := base()
		extB.Version = 2
		extB.SetDraftAttribution(false, "ext-beta", "Extension Beta")

		legacyOnDemand := base()
		legacyOnDemand.Version = 3
		legacyOnDemand.OnDemand = true

		for _, ignore := range []bool{false, true} {
			if !SameReplySuggestion(extA, extB, ignore) {
				t.Fatalf("SameReplySuggestion(extA, extB, %v) = false, want true", ignore)
			}
			if !SameReplySuggestion(extA, legacyOnDemand, ignore) {
				t.Fatalf("SameReplySuggestion(extA, legacyOnDemand, %v) = false, want true", ignore)
			}
		}
	})

	t.Run("explicit extension publishes keep distinct extension provenance", func(t *testing.T) {
		twin := base()
		pubA := base()
		pubA.SetDraftAttribution(true, "ext-alpha", "Extension Alpha")

		pubA2 := base()
		pubA2.Version = 2
		pubA2.SetDraftAttribution(true, "ext-alpha", "Extension Alpha")

		pubB := base()
		pubB.Version = 3
		pubB.SetDraftAttribution(true, "ext-beta", "Extension Beta")

		onDemandA := base()
		onDemandA.Version = 4
		onDemandA.SetDraftAttribution(false, "ext-alpha", "Extension Alpha")

		for _, ignore := range []bool{false, true} {
			if !SameReplySuggestion(pubA, pubA2, ignore) {
				t.Fatalf("SameReplySuggestion(pubA, pubA2, %v) = false, want true", ignore)
			}
			if SameReplySuggestion(pubA, twin, ignore) {
				t.Fatalf("SameReplySuggestion(pubA, twin, %v) = true, want false", ignore)
			}
			if SameReplySuggestion(pubA, pubB, ignore) {
				t.Fatalf("SameReplySuggestion(pubA, pubB, %v) = true, want false", ignore)
			}
			if SameReplySuggestion(pubA, onDemandA, ignore) {
				t.Fatalf("SameReplySuggestion(pubA, onDemandA, %v) = true, want false", ignore)
			}
		}
	})

	t.Run("stored JSON round-trip, rollback decode, and Listed projection", func(t *testing.T) {
		// Pre-fix stored record: on_demand=true with no extension keys.
		legacyRaw := `{"version":1,"kind":"reply","text":"On it.","at":"2026-12-28T12:00:00Z","source_of":"target-hash-1","on_demand":true}`
		var legacy InboxSuggestion
		if err := json.Unmarshal([]byte(legacyRaw), &legacy); err != nil {
			t.Fatalf("unmarshal legacy record: %v", err)
		}
		if !legacy.OnDemand || legacy.PublishedByExtension != "" || legacy.onDemandExtension != "" {
			t.Fatalf("legacy decoded = %+v", legacy)
		}

		// Attributed on-demand record written by this fix keeps stored published_by_extension empty
		// and stores caller provenance in on_demand_extension/on_demand_extension_name.
		attributed := &InboxSuggestion{
			Version:  2,
			Kind:     SuggestReply,
			Text:     "On it.",
			At:       now,
			SourceOf: "target-hash-1",
		}
		attributed.SetDraftAttribution(false, "ext-alpha", "Extension Alpha")
		raw, err := json.Marshal(attributed)
		if err != nil {
			t.Fatalf("marshal attributed: %v", err)
		}
		var wireMap map[string]any
		if err := json.Unmarshal(raw, &wireMap); err != nil {
			t.Fatalf("unmarshal wire map: %v", err)
		}
		if _, hasPub := wireMap["published_by_extension"]; hasPub {
			t.Fatalf("stored on-demand JSON unexpectedly populated published_by_extension: %s", raw)
		}
		if wireMap["on_demand_extension"] != "ext-alpha" || wireMap["on_demand_extension_name"] != "Extension Alpha" {
			t.Fatalf("stored on-demand JSON missing on_demand_extension fields: %s", raw)
		}

		var roundTripped InboxSuggestion
		if err := json.Unmarshal(raw, &roundTripped); err != nil {
			t.Fatalf("unmarshal attributed: %v", err)
		}
		if !SameReplySuggestion(&legacy, &roundTripped, false) {
			t.Fatal("legacy unattributed on-demand record and attributed on-demand record should match")
		}

		// Simulate an unmodified pre-fix binary decoding the new storage row: Go's json.Unmarshal
		// ignores unknown fields (on_demand_extension/on_demand_extension_name).
		preChangeDecoded := roundTripped
		preChangeDecoded.onDemandExtension = ""
		preChangeDecoded.onDemandExtensionName = ""
		if !legacyPreChangeSameReplySuggestion(&preChangeDecoded, &legacy, false) {
			t.Fatal("pre-change SameReplySuggestion failed to match rollback-decoded on-demand extension record against replacement card")
		}

		// Listed() projects the stored caller onto published_by_extension and strips internal keys.
		it := &InboxItem{
			ID:         "example:compat",
			Source:     "example",
			Kind:       "dm",
			Account:    "example",
			StartedAt:  now,
			UpdatedAt:  now,
			Suggestion: &roundTripped,
		}
		listed := it.Listed()
		if listed.Suggestion == nil || listed.Suggestion.OnDemand ||
			listed.Suggestion.PublishedByExtension != "ext-alpha" ||
			listed.Suggestion.PublishedByExtensionName != "Extension Alpha" ||
			listed.Suggestion.onDemandExtension != "" ||
			listed.Suggestion.onDemandExtensionName != "" {
			t.Fatalf("Listed suggestion = %+v, want projected published_by_extension with internal fields stripped", listed.Suggestion)
		}
	})
}
