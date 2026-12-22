package memsrc

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func TestContract2SceneFilteringAndCursorSceneHash(t *testing.T) {
	st := &store.State{
		Entries: map[string]*entry.Entry{
			"e-gh-fact": {
				ID:      "e-gh-fact",
				Facet:   entry.World,
				Grain:   entry.Action,
				Type:    "decision",
				Text:    "Greenhouse misting runs every morning at six.",
				Status:  entry.Stable,
				Domain:  entry.Work,
				Object:  "greenhouse",
				Last:    "2026-12-10",
				Updated: "2026-12-10",
				Scopes:  []entry.Scope{{Kind: entry.ScopeProject, Name: "greenhouse"}},
				Evidence: []entry.Evidence{{
					Source: entry.SrcChat, Ref: "chats/gh-room", Day: "2026-12-10", N: 12,
					Speaker: "Owner", Who: entry.WhoSelf, Role: "user", Quote: "Run misting at six.",
				}},
			},
			"e-lib-rule": {
				ID:      "e-lib-rule",
				Facet:   entry.Tools,
				Grain:   entry.Action,
				Type:    "procedure",
				Text:    "Catalog library periodicals by ISBN before shelving.",
				Status:  entry.Stable,
				Domain:  entry.Work,
				Object:  "library",
				Last:    "2026-12-09",
				Updated: "2026-12-09",
				Scopes:  []entry.Scope{{Kind: entry.ScopeProject, Name: "library"}},
				Evidence: []entry.Evidence{{
					Source: entry.SrcChat, Ref: "chats/lib-room", Day: "2026-12-09", N: 7,
					Speaker: "Owner", Who: entry.WhoSelf, Role: "user", Quote: "Sort periodicals by ISBN.",
				}},
			},
			"e-kit-life": {
				ID:      "e-kit-life",
				Facet:   entry.World,
				Grain:   entry.Action,
				Type:    "decision",
				Text:    "Store kitchen sourdough starter on the top shelf.",
				Status:  entry.Stable,
				Domain:  entry.Life,
				Object:  "kitchen",
				Last:    "2026-12-08",
				Updated: "2026-12-08",
				Evidence: []entry.Evidence{{
					Source: entry.SrcChat, Ref: "chats/home-room", Day: "2026-12-08", N: 3,
					Speaker: "Owner", Who: entry.WhoSelf, Role: "user", Quote: "Keep starter on top shelf.",
				}},
			},
			"e-health-note": {
				ID:         "e-health-note",
				Facet:      entry.World,
				Grain:      entry.Action,
				Type:       "decision",
				Text:       "Schedule seasonal pollen allergy checkup in April.",
				Status:     entry.Stable,
				Domain:     entry.Life,
				Categories: []entry.Category{{Name: "health"}},
				Object:     "checkup",
				Last:       "2026-12-07",
				Updated:    "2026-12-07",
				Evidence: []entry.Evidence{{
					Source: entry.SrcChat, Ref: "chats/home-room", Day: "2026-12-07", N: 2,
					Speaker: "Owner", Who: entry.WhoSelf, Role: "user", Quote: "Book allergy checkup in April.",
				}},
			},
		},
	}

	// 1. Domain + Layer filtering: work + fact returns greenhouse fact only (not life/health fact, not interaction_rule).
	resWorkFact, _, err := HubPageWith(st, nil, nil, Params{
		Contribution: "memory",
		Limit:        50,
		AsOfDay:      "2026-12-10",
		Domain:       WireDomainWork,
		Layers:       []string{WireLayerFact},
	})
	if err != nil {
		t.Fatalf("work+fact query: %v", err)
	}
	if len(resWorkFact.Entries) != 1 || resWorkFact.Entries[0].ID != "e-gh-fact" {
		t.Fatalf("expected only e-gh-fact, got %+v", resWorkFact.Entries)
	}
	got := resWorkFact.Entries[0]
	if got.Layer != WireLayerFact || got.Domain != WireDomainWork || got.Topic != "greenhouse" {
		t.Fatalf("unexpected derived fields: %+v", got)
	}
	if got.SourceRef != "chats/gh-room@2026-12-10#n12" {
		t.Fatalf("SourceRef = %q, want chats/gh-room@2026-12-10#n12", got.SourceRef)
	}
	if got.UpdatedAt != "2026-12-10" {
		t.Fatalf("UpdatedAt = %q, want 2026-12-10", got.UpdatedAt)
	}
	if got.SpeakerVerified != nil {
		t.Fatalf("SpeakerVerified must remain nil by default, got %v", *got.SpeakerVerified)
	}

	// 2. Health domain derivation and filtering (4-value closed domain set: work|life|health|general).
	resHealth, _, err := HubPageWith(st, nil, nil, Params{
		Contribution: "memory",
		Limit:        50,
		AsOfDay:      "2026-12-10",
		Domain:       WireDomainHealth,
	})
	if err != nil {
		t.Fatalf("health query: %v", err)
	}
	if len(resHealth.Entries) != 1 || resHealth.Entries[0].ID != "e-health-note" || resHealth.Entries[0].Domain != WireDomainHealth {
		t.Fatalf("expected e-health-note with domain=health, got %+v", resHealth.Entries)
	}

	// 3. Projects + Query filtering (tools maps to interaction_rule in the 5-value closed layer set).
	resLib, _, err := HubPageWith(st, nil, nil, Params{
		Contribution: "memory",
		Limit:        50,
		AsOfDay:      "2026-12-10",
		Projects:     []string{"library"},
		Query:        "ISBN",
	})
	if err != nil {
		t.Fatalf("projects+query: %v", err)
	}
	if len(resLib.Entries) != 1 || resLib.Entries[0].ID != "e-lib-rule" || resLib.Entries[0].Layer != WireLayerInteractionRule {
		t.Fatalf("expected e-lib-rule interaction_rule, got %+v", resLib.Entries)
	}

	// 4. Forward-compatible unknown layer/domain returns 0 entries cleanly (never errors).
	resFuture, _, err := HubPageWith(st, nil, nil, Params{
		Contribution: "memory",
		Limit:        50,
		AsOfDay:      "2026-12-10",
		Layers:       []string{WireLayerStance},
	})
	if err != nil || len(resFuture.Entries) != 0 {
		t.Fatalf("stance layer with no stance entries should succeed with 0 entries, got len=%d err=%v", len(resFuture.Entries), err)
	}

	// 5. Pagination cursor SceneHash prevents cross-scene page bleeding.
	p1, _, err := HubPageWith(st, nil, nil, Params{
		Contribution: "memory",
		Limit:        1,
		AsOfDay:      "2026-12-10",
		Domain:       WireDomainWork,
	})
	if err != nil {
		t.Fatalf("scene page 1: %v", err)
	}
	if !p1.HasMore || p1.After == "" {
		t.Fatalf("expected HasMore with non-empty cursor on limit=1 work query")
	}
	// Continuing the SAME scene succeeds.
	p2, _, err := HubPageWith(st, nil, nil, Params{
		Contribution: "memory",
		Limit:        10,
		After:        p1.After,
		AsOfDay:      "2026-12-10",
		Domain:       WireDomainWork,
	})
	if err != nil || len(p2.Entries) == 0 {
		t.Fatalf("same-scene page 2 failed: len=%d err=%v", len(p2.Entries), err)
	}
	// Reusing work cursor on life scene MUST fail with ErrBadAfter.
	if _, _, err := HubPageWith(st, nil, nil, Params{
		Contribution: "memory",
		Limit:        10,
		After:        p1.After,
		AsOfDay:      "2026-12-10",
		Domain:       WireDomainLife,
	}); !errors.Is(err, ErrBadAfter) {
		t.Fatalf("cross-scene cursor reuse should return ErrBadAfter, got %v", err)
	}
	// Reusing work cursor on unfiltered call MUST fail with ErrBadAfter.
	if _, _, err := HubPageWith(st, nil, nil, Params{
		Contribution: "memory",
		Limit:        10,
		After:        p1.After,
		AsOfDay:      "2026-12-10",
	}); !errors.Is(err, ErrBadAfter) {
		t.Fatalf("scene cursor on unfiltered call should return ErrBadAfter, got %v", err)
	}
}

func TestContract2BoundedSceneScanPaginationZeroLoss(t *testing.T) {
	// Build 60 entries where only 4 match query="botanical_rare_key", then page
	// with a tight SceneScanCap=15 so pagination hits the scan cap multiple times
	// (including empty-result windows) and still collects all 4 matches with zero
	// loss and zero duplicates.
	st := &store.State{Entries: map[string]*entry.Entry{}}
	wantIDs := map[string]bool{}
	for i := 0; i < 60; i++ {
		id := fmt.Sprintf("e-scan-%03d", i)
		txt := fmt.Sprintf("Routine conservatory ledger entry %03d.", i)
		if i == 18 || i == 33 || i == 47 || i == 58 {
			txt = fmt.Sprintf("Conservatory note %03d carrying botanical_rare_key marker.", i)
			wantIDs[id] = true
		}
		st.Entries[id] = &entry.Entry{
			ID:     id,
			Facet:  entry.World,
			Grain:  entry.Action,
			Type:   "decision",
			Text:   txt,
			Status: entry.Stable,
			Domain: entry.Work,
			Last:   "2026-12-10",
			Evidence: []entry.Evidence{{
				Source: entry.SrcChat, Ref: "chats/gh-scan", Day: "2026-12-10", N: i + 1,
				Speaker: "Owner", Who: entry.WhoSelf, Role: "user", Quote: txt,
			}},
		}
	}

	gotIDs := map[string]bool{}
	after := ""
	pages := 0
	for {
		pages++
		if pages > 20 {
			t.Fatalf("pagination did not terminate after 20 pages; got=%v", gotIDs)
		}
		res, _, err := HubPageWith(st, nil, nil, Params{
			Contribution: "memory",
			Limit:        10,
			After:        after,
			AsOfDay:      "2026-12-10",
			Domain:       WireDomainWork,
			Query:        "botanical_rare_key",
			SceneScanCap: 15,
		})
		if err != nil {
			t.Fatalf("bounded scan page %d: %v", pages, err)
		}
		for _, e := range res.Entries {
			if gotIDs[e.ID] {
				t.Fatalf("duplicate entry %s emitted across bounded scan pages", e.ID)
			}
			gotIDs[e.ID] = true
		}
		if !res.HasMore {
			break
		}
		if res.After == "" {
			t.Fatalf("page %d had HasMore=true with empty After cursor", pages)
		}
		after = res.After
	}
	if pages < 3 {
		t.Fatalf("expected bounded scan cap to split pagination across >=3 pages, got %d", pages)
	}
	if len(gotIDs) != len(wantIDs) {
		t.Fatalf("got %d entries (%v), want %d (%v)", len(gotIDs), gotIDs, len(wantIDs), wantIDs)
	}
	for id := range wantIDs {
		if !gotIDs[id] {
			t.Fatalf("bounded scan pagination lost entry %s", id)
		}
	}
}

func TestContract2EntryTopicSpeakerVerifiedAndExactJSONLen(t *testing.T) {
	tr := true
	fa := false
	samples := []Entry{
		{
			ID:     "e-minimal",
			Text:   "Keep botanical records current.",
			Status: "active",
		},
		{
			ID:        "e-topic-no-speaker",
			Text:      "Check greenhouse vents before noon.",
			Facet:     "workflow",
			Status:    "active",
			Standing:  true,
			Rank:      990,
			Subjects:  []string{"track:work", "scope:project:greenhouse"},
			Layer:     WireLayerInteractionRule,
			Domain:    WireDomainGeneral,
			Topic:     "greenhouse",
			SourceRef: "chats/gh-1@2026-12-10#n4",
			UpdatedAt: "2026-12-10",
			Where:     &settle.WireWhere{Mode: settle.WireModeAny},
			Who:       &settle.WireWho{Mode: settle.WireModeLimited, Executors: []string{"main"}},
			When:      &settle.WireWhen{Mode: settle.WireModeAny},
		},
		{
			ID:              "e-speaker-true",
			Text:            "Never water cacti twice a day.",
			Status:          "active",
			Layer:           WireLayerStance,
			Domain:          WireDomainGeneral,
			Topic:           "cacti",
			SpeakerVerified: &tr,
		},
		{
			ID:              "e-speaker-false",
			Text:            "Draft proposal from external summary.",
			Status:          "active",
			Layer:           WireLayerFact,
			Domain:          WireDomainHealth,
			Topic:           "checkup",
			SpeakerVerified: &fa,
		},
	}

	for i, s := range samples {
		b, err := json.Marshal(s)
		if err != nil {
			t.Fatalf("sample %d marshal: %v", i, err)
		}
		if got := exactEntryJSONLen(s); got != len(b) {
			t.Fatalf("sample %d exactEntryJSONLen = %d, want %d\njson=%s", i, got, len(b), string(b))
		}
		if s.SpeakerVerified == nil && bytes.Contains(b, []byte(`"speaker_verified"`)) {
			t.Fatalf("sample %d with nil SpeakerVerified must omit speaker_verified: %s", i, string(b))
		}
		if s.SpeakerVerified != nil && *s.SpeakerVerified && !bytes.Contains(b, []byte(`"speaker_verified":true`)) {
			t.Fatalf("sample %d expected speaker_verified:true: %s", i, string(b))
		}
		if s.SpeakerVerified != nil && !*s.SpeakerVerified && !bytes.Contains(b, []byte(`"speaker_verified":false`)) {
			t.Fatalf("sample %d expected speaker_verified:false: %s", i, string(b))
		}
		if s.Topic == "" && bytes.Contains(b, []byte(`"topic"`)) {
			t.Fatalf("sample %d with empty Topic must omit topic: %s", i, string(b))
		}
		if s.Topic != "" && !bytes.Contains(b, []byte(`"topic":"`+s.Topic+`"`)) {
			t.Fatalf("sample %d expected topic %q: %s", i, s.Topic, string(b))
		}
	}

	// Verify deriveWireTopic skips pure meta-tag prefixes and strips project/scope prefixes.
	if got := deriveWireTopic(nil, Entry{Subjects: []string{"track:work", "space:main", "scope:project:orchard"}}); got != "orchard" {
		t.Fatalf("deriveWireTopic = %q, want orchard", got)
	}
	if got := deriveWireTopic(nil, Entry{Subjects: []string{"track:life", "space:home"}}); got != "" {
		t.Fatalf("deriveWireTopic on pure meta-tags = %q, want empty", got)
	}
}

func TestLegacyAndCore15ZeroRegressionWithoutSceneParams(t *testing.T) {
	st := &store.State{
		Entries: map[string]*entry.Entry{
			"e-legacy-1": {
				ID:     "e-legacy-1",
				Facet:  entry.World,
				Grain:  entry.Action,
				Type:   "decision",
				Text:   "Label seed packets with harvest year.",
				Status: entry.Stable,
				Domain: entry.Work,
				Last:   "2026-12-10",
				Evidence: []entry.Evidence{{
					Source: entry.SrcChat, Ref: "chats/seed-room", Day: "2026-12-10", N: 1,
					Speaker: "Owner", Who: entry.WhoSelf, Role: "user", Quote: "Label every seed packet.",
				}},
			},
		},
	}

	for _, prof := range []string{StandingProfileLegacy, StandingProfileCore15} {
		res, _, err := HubPageWith(st, nil, nil, Params{
			Contribution:    "memory",
			Limit:           50,
			AsOfDay:         "2026-12-10",
			StandingProfile: prof,
		})
		if err != nil {
			t.Fatalf("profile %s failed: %v", prof, err)
		}
		raw, _ := json.Marshal(res)
		for _, forbiddenKey := range []string{`"layer":`, `"domain":`, `"topic":`, `"source_ref":`, `"updated_at":`, `"speaker_verified":`} {
			if bytes.Contains(raw, []byte(forbiddenKey)) {
				t.Fatalf("profile %s without scene params must not emit %s: %s", prof, forbiddenKey, string(raw))
			}
		}
		if prof == StandingProfileLegacy && res.StandingBytes != 0 {
			t.Fatalf("legacy StandingBytes = %d, want 0", res.StandingBytes)
		}
		if prof == StandingProfileCore15 && res.StandingBytes != Core15TotalBudgetBytes {
			t.Fatalf("core15 StandingBytes = %d, want %d", res.StandingBytes, Core15TotalBudgetBytes)
		}
	}
}
