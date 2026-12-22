package extension

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// A meetings section is a full-size section on the Meetings page (e.g. live ongoing meetings and calls reported by an
// extension): never a push target, shown before install as a new app surface in all three locales, strips internal
// assistant links, and enforces HTTPS-only URLs.
func TestMeetingsSectionSlot(t *testing.T) {
	base := mustParse(t)(with(t, func(m map[string]any) {
		m["contributes"] = map[string]any{"ui": []any{map[string]any{"id": "home", "title": "Home", "placement": "extension_page"}}}
	}))
	withMeetings := mustParse(t)(with(t, func(m map[string]any) {
		m["contributes"] = map[string]any{"ui": []any{
			map[string]any{"id": "home", "title": "Home", "placement": "extension_page"},
			map[string]any{"id": "ongoing", "title": "Ongoing meetings", "placement": "meetings_section"},
		}}
	}))

	slot, ok := Slot(wire.PlacementMeetingsSection)
	if !ok || slot.Name != "meetings_section" || slot.Size != SizeFull || !slot.Shown || slot.Badge || slot.Context != "" || slot.Since != 18 {
		t.Fatalf("meetings_section slot: %+v", slot)
	}
	if FullPage(slot.Name) || SidePanel(slot.Name) || StackPage(slot.Name) {
		t.Fatal("meetings_section is a section on the Meetings page, not a full page or side panel")
	}
	if !slices.Contains(withMeetings.Surfaces(), "meetings_section") || Digest(base) == Digest(withMeetings) {
		t.Fatal("meetings_section is a shown app surface and must require install/upgrade consent")
	}

	wantLocale := map[i18n.Lang]string{
		i18n.En:     "Section on the Meetings page",
		i18n.ZhHans: "会议页里的一节",
		i18n.Ja:     "会議ページのセクション",
	}
	for lang, want := range wantLocale {
		for label, lines := range map[string][]PermissionLine{
			"Explain": ExplainIn(lang, withMeetings),
			"Added":   AddedIn(lang, base, withMeetings),
		} {
			if !strings.Contains(fmt.Sprint(lines), want) {
				t.Fatalf("%s (%s): missing meetings_section explanation %q in %v", label, lang, want, lines)
			}
		}
	}

	// Ongoing meetings and calls: full-size sections with >2 sections, copy action for meeting number, and HTTPS join link.
	view := &View{
		Title:        "Ongoing now",
		RefreshAfter: 30,
		Sections: []Section{
			{
				Title: "Meetings",
				Items: []UIElem{
					{
						Type:     "row",
						Key:      "m-1",
						Icon:     "video",
						Title:    "Weekly Sync",
						Subtitle: "123 456 789 · Started 10:00",
						Badge:    &Badge{Text: "Meeting", Tone: "positive"},
						Actions: []wire.RowAction{
							{Title: "Copy ID", Action: UIAction{ID: "copy-1", Copy: &wire.CopyAction{Text: "123456789"}}},
						},
					},
					{Type: "link", Key: "m-1-link", Title: "Join meeting", URL: "https://meet.example.com/j/123456789"},
				},
			},
			{
				Title: "Calls",
				Items: []UIElem{
					{
						Type:     "row",
						Key:      "c-1",
						Icon:     "chat",
						Title:    "Design Check-in",
						Subtitle: "Started 10:15",
						Badge:    &Badge{Text: "Call", Tone: "caution"},
					},
				},
			},
			{
				Items: []UIElem{
					{Type: "row", Key: "m-2", Icon: "video", Title: "Triage", Subtitle: "987 654 321"},
				},
			},
		},
	}
	if _, err := Fit(view, slot, UIVersion); err != nil {
		t.Fatalf("valid meetings_section view rejected: %v", err)
	}

	// Empty view is valid so extensions can signal "no ongoing meetings" while keeping invalidation active.
	emptyView := &View{Sections: []Section{}}
	if _, err := Fit(emptyView, slot, UIVersion); err != nil {
		t.Fatalf("empty meetings_section view rejected: %v", err)
	}

	// Non-HTTPS links (javascript:, http:, data:) must be rejected.
	for name, badURL := range map[string]string{
		"javascript": "javascript:alert(1)",
		"http":       "http://meet.example.com/j/123",
		"data":       "data:text/html,<script>alert(1)</script>",
	} {
		bad := &View{Sections: []Section{{Items: []UIElem{{Type: "link", Title: "Join", URL: badURL}}}}}
		if _, err := Fit(bad, slot, UIVersion); err == nil {
			t.Errorf("%s URL %q was accepted in meetings_section", name, badURL)
		}
	}

	// Assistant-only internal navigation targets are stripped from non-page sections.
	nav := &View{Sections: []Section{{Items: []UIElem{
		{Type: "row", Title: "Internal", Action: &UIAction{ID: "open", Open: "persona://session/m1/s1"}},
	}}}}
	if _, err := Fit(nav, slot, UIVersion); err != nil {
		t.Fatalf("fit failed: %v", err)
	}
	if nav.Sections[0].Items[0].Action != nil {
		t.Fatal("meetings_section kept an internal assistant action")
	}
}

func TestMeetingsSectionPlacementAgreesWithSchema(t *testing.T) {
	raw := with(t, func(m map[string]any) {
		m["contributes"] = map[string]any{"ui": []any{map[string]any{"id": "ongoing", "title": "Ongoing", "placement": "meetings_section"}}}
	})
	if _, err := Parse(raw); err != nil {
		t.Fatal(err)
	}
	var manifest map[string]any
	if err := json.Unmarshal(raw, &manifest); err != nil {
		t.Fatal(err)
	}
	raw, _ = json.Marshal(manifest)
	if err := wire.ValidateJSON("Manifest", raw); err != nil {
		t.Fatal(err)
	}
}

func TestMeetingsSectionRefusesOtherSlotFields(t *testing.T) {
	for name, item := range map[string]map[string]any{
		"icon":       {"id": "m", "title": "Ongoing", "placement": "meetings_section", "icon": "video"},
		"icon_color": {"id": "m", "title": "Ongoing", "placement": "meetings_section", "icon_color": "blue"},
		"group":      {"id": "m", "title": "Ongoing", "placement": "meetings_section", "group": map[string]any{"id": "work", "title": "Work"}},
		"opens":      {"id": "m", "title": "Ongoing", "placement": "meetings_section", "opens": "home"},
		"hosts":      {"id": "m", "title": "Ongoing", "placement": "meetings_section", "hosts": []any{"example.com"}},
		"connector":  {"id": "m", "title": "Ongoing", "placement": "meetings_section", "connector": "mail"},
		"families":   {"id": "m", "title": "Ongoing", "placement": "meetings_section", "families": []any{"small"}},
		"web_bundle": {"id": "m", "title": "Ongoing", "placement": "meetings_section", "web_bundle": map[string]any{"tier": "static", "entry": "index.html", "files": []any{}}},
		"upload":     {"id": "m", "title": "Ongoing", "placement": "meetings_section", "upload": map[string]any{"accept": []any{".txt"}, "max_bytes": 1024}},
	} {
		raw := with(t, func(m map[string]any) {
			m["contributes"] = map[string]any{"ui": []any{
				map[string]any{"id": "home", "title": "Home", "placement": "extension_page"},
				item,
			}}
		})
		if _, err := Parse(raw); err == nil {
			t.Errorf("%s: meetings_section with disallowed field was accepted", name)
		}
	}
}
