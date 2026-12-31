package conversationhistory

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// assistant.conversations reports the authoritative space/project geometry:
// main and direction leaders have no space, a space conversation carries its
// slug, and a leader carries its bound KB project slug. Resolution is one
// batch for the whole page, and the new fields are omitted when empty.
func TestRunAddsConversationSpaceAndProject(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	list := []proto.Session{
		{SessionID: "conv-main", UpdatedAt: now, Space: "stale-main-space"},
		{SessionID: "conv-space", UpdatedAt: now, Space: "stale-space"},
		{SessionID: "conv-leader", UpdatedAt: now, Space: "should-be-blank"},
		{SessionID: "conv-plain", UpdatedAt: now},
		{SessionID: "conv-page-1", UpdatedAt: now.Add(-30 * time.Minute)},
		{SessionID: "conv-page-2", UpdatedAt: now.Add(-31 * time.Minute)},
		{SessionID: "conv-before-since", UpdatedAt: now.Add(-2 * time.Hour)},
	}
	o := pageOptions(now.Add(-time.Hour), time.Time{}, 4, 0)
	o.main = "conv-main"
	var asked []string
	o = o.Places(func(_ context.Context, ids []string) (map[string]string, map[string]string) {
		asked = append([]string(nil), ids...)
		spaces := map[string]string{
			"conv-main":   "",
			"conv-space":  "qa-space",
			"conv-leader": "",
			"conv-plain":  "",
		}
		leaders := map[string]string{"conv-leader": "proj-alpha"}
		return spaces, leaders
	})

	res := Run(t.Context(), o, list)
	if res.Total != 6 || len(res.Items) != 4 {
		t.Fatalf("items = %d total %d, want first page of 4 from 6 in-window conversations", len(res.Items), res.Total)
	}
	wantFirst := map[string]bool{"conv-main": true, "conv-space": true, "conv-leader": true, "conv-plain": true}
	if len(asked) != 4 {
		t.Fatalf("place facts asked for %v, want only the four returned ids", asked)
	}
	for _, id := range asked {
		if !wantFirst[id] {
			t.Errorf("place facts asked for %q, which was filtered out or paged out: %v", id, asked)
		}
	}
	byID := map[string]int{}
	for i, item := range res.Items {
		byID[item.ID] = i
	}
	cases := map[string][2]string{
		"conv-main":   {"", ""},
		"conv-space":  {"qa-space", ""},
		"conv-leader": {"", "proj-alpha"},
		"conv-plain":  {"", ""},
	}
	for id, want := range cases {
		item := res.Items[byID[id]]
		if item.Space != want[0] || item.Project != want[1] {
			t.Errorf("%s space/project = %q/%q, want %q/%q", id, item.Space, item.Project, want[0], want[1])
		}
	}

	raw, err := json.Marshal(res.Items[byID["conv-main"]])
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	if _, ok := fields["space"]; ok {
		t.Errorf("empty space must be omitted for main: %s", raw)
	}
	if _, ok := fields["project"]; ok {
		t.Errorf("empty project must be omitted for main: %s", raw)
	}
	leaderRaw, err := json.Marshal(res.Items[byID["conv-leader"]])
	if err != nil {
		t.Fatal(err)
	}
	var leaderFields map[string]json.RawMessage
	if err := json.Unmarshal(leaderRaw, &leaderFields); err != nil {
		t.Fatal(err)
	}
	if _, ok := leaderFields["space"]; ok {
		t.Errorf("leader space must be omitted: %s", leaderRaw)
	}
	if string(leaderFields["project"]) != `"proj-alpha"` {
		t.Errorf("leader project missing: %s", leaderRaw)
	}

	// The offset page asks only for its own two ids, never the first page or
	// the conversation excluded by since.
	asked = nil
	o.offset = 4
	second := Run(t.Context(), o, list)
	if second.Total != 6 || len(second.Items) != 2 {
		t.Fatalf("second page items = %d total %d, want 2 of 6", len(second.Items), second.Total)
	}
	if len(asked) != 2 {
		t.Fatalf("offset page place facts asked for %v, want exactly its two items", asked)
	}
	for _, id := range asked {
		if id != "conv-page-1" && id != "conv-page-2" {
			t.Errorf("offset page asked for non-returned id %q: %v", id, asked)
		}
	}
}

func TestResolvedSpaceDomain(t *testing.T) {
	cases := []struct {
		name       string
		space      string
		configured string
		want       string
	}{
		{name: "main empty omitted", space: "", configured: "", want: ""},
		{name: "main with configured ignored", space: "", configured: "work", want: ""},
		{name: "builtin health unset returns health", space: "health", configured: "", want: "health"},
		{name: "builtin health uppercase returns health", space: " HEALTH ", configured: "", want: "health"},
		{name: "builtin health overrides non-health config", space: "health", configured: "work", want: "health"},
		{name: "unset named work-like space defaults work", space: "team-ops", configured: "", want: "work"},
		{name: "unset life slug defaults work", space: "life", configured: "", want: "work"},
		{name: "unset life-space slug defaults work", space: "life-space", configured: "", want: "work"},
		{name: "explicit work returned", space: "team-ops", configured: "work", want: "work"},
		{name: "explicit life returned", space: "family-hub", configured: "life", want: "life"},
		{name: "explicit work on life-space returned", space: "life-space", configured: "work", want: "work"},
		{name: "explicit general returned", space: "shared-room", configured: "general", want: "general"},
		{name: "explicit health returned", space: "clinic-notes", configured: "health", want: "health"},
		{name: "unrecognized non-empty domain omitted", space: "team-ops", configured: "custom", want: ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ResolvedSpaceDomain(tc.space, tc.configured); got != tc.want {
				t.Fatalf("ResolvedSpaceDomain(%q, %q) = %q, want %q", tc.space, tc.configured, got, tc.want)
			}
		})
	}
}

func TestExplicitSpaceDomain(t *testing.T) {
	cases := []struct {
		name       string
		space      string
		configured string
		want       string
	}{
		{name: "main empty omitted", space: "", configured: "", want: ""},
		{name: "main with configured ignored", space: "", configured: "work", want: ""},
		{name: "builtin health unset returns health", space: "health", configured: "", want: "health"},
		{name: "builtin health uppercase returns health", space: " HEALTH ", configured: "", want: "health"},
		{name: "builtin health overrides non-health config", space: "health", configured: "work", want: "health"},
		{name: "unset named work-like space omitted", space: "team-ops", configured: "", want: ""},
		{name: "unset life slug omitted", space: "life", configured: "", want: ""},
		{name: "unset life-space slug omitted", space: "life-space", configured: "", want: ""},
		{name: "explicit work returned", space: "team-ops", configured: "work", want: "work"},
		{name: "explicit life returned", space: "family-hub", configured: "life", want: "life"},
		{name: "explicit work on life-space returned", space: "life-space", configured: "work", want: "work"},
		{name: "explicit general returned", space: "shared-room", configured: "general", want: "general"},
		{name: "explicit health returned", space: "clinic-notes", configured: "health", want: "health"},
		{name: "unrecognized domain omitted", space: "team-ops", configured: "custom", want: ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ExplicitSpaceDomain(tc.space, tc.configured); got != tc.want {
				t.Fatalf("ExplicitSpaceDomain(%q, %q) = %q, want %q", tc.space, tc.configured, got, tc.want)
			}
		})
	}
}

func TestRunAndSessionPlacesEmitHubResolvedSpaceDomain(t *testing.T) {
	now := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	list := []proto.Session{
		{SessionID: "conv-main", UpdatedAt: now},
		{SessionID: "conv-unset-work", UpdatedAt: now},
		{SessionID: "conv-unset-life", UpdatedAt: now},
		{SessionID: "conv-unset-life-space", UpdatedAt: now},
		{SessionID: "conv-explicit-work", UpdatedAt: now},
		{SessionID: "conv-explicit-life", UpdatedAt: now},
		{SessionID: "conv-health", UpdatedAt: now},
		{SessionID: "conv-leader", UpdatedAt: now},
	}
	// Simulates raw explicit TrackKindConfig.Domain values (unset spaces have "").
	explicitDomainBySpace := map[string]string{
		"team-unset":    "",
		"life":          "",
		"life-space":    "",
		"team-explicit": "work",
		"family-hub":    "life",
		"health":        "",
	}
	o := pageOptions(now.Add(-time.Hour), time.Time{}, 20, 0)
	o.main = "conv-main"
	o = o.Places(func(_ context.Context, _ []string) (map[string]string, map[string]string) {
		return map[string]string{
			"conv-main":             "",
			"conv-unset-work":       "team-unset",
			"conv-unset-life":       "life",
			"conv-unset-life-space": "life-space",
			"conv-explicit-work":    "team-explicit",
			"conv-explicit-life":    "family-hub",
			"conv-health":           "health",
			"conv-leader":           "",
		}, map[string]string{"conv-leader": "proj-alpha"}
	}).SpaceDomain(func(_ context.Context, space string) string {
		return explicitDomainBySpace[space]
	})

	res := Run(t.Context(), o, list)
	want := map[string]string{
		"conv-main":             "",
		"conv-unset-work":       "work",
		"conv-unset-life":       "work",
		"conv-unset-life-space": "work",
		"conv-explicit-work":    "work",
		"conv-explicit-life":    "life",
		"conv-health":           "health",
		"conv-leader":           "",
	}
	for _, it := range res.Items {
		if it.SpaceDomain != want[it.ID] {
			t.Errorf("Run %s: space_domain = %q, want %q", it.ID, it.SpaceDomain, want[it.ID])
		}
		raw, err := json.Marshal(it)
		if err != nil {
			t.Fatalf("marshal %s: %v", it.ID, err)
		}
		var obj map[string]any
		if err := json.Unmarshal(raw, &obj); err != nil {
			t.Fatalf("unmarshal %s: %v", it.ID, err)
		}
		_, hasField := obj["space_domain"]
		if (want[it.ID] != "") != hasField {
			t.Errorf("Run %s: JSON space_domain present=%v, want %v (json=%s)", it.ID, hasField, want[it.ID] != "", string(raw))
		}
	}

	// Next-turn explicit domain update takes effect immediately on SessionPlaces.
	explicitDomainBySpace["life-space"] = "life"
	places, err := o.SessionPlaces(t.Context(), sessionIDs(
		"conv-main", "conv-unset-work", "conv-unset-life", "conv-unset-life-space", "conv-explicit-life", "conv-health", "conv-leader",
	))
	if err != nil {
		t.Fatal(err)
	}
	wantPlaces := map[string]string{
		"conv-main":             "",
		"conv-unset-work":       "work",
		"conv-unset-life":       "work",
		"conv-unset-life-space": "life",
		"conv-explicit-life":    "life",
		"conv-health":           "health",
		"conv-leader":           "",
	}
	for _, it := range places.Items {
		id := it.ID.String()
		if it.SpaceDomain != wantPlaces[id] {
			t.Errorf("SessionPlaces %s: space_domain = %q, want %q", id, it.SpaceDomain, wantPlaces[id])
		}
		raw, err := json.Marshal(it)
		if err != nil {
			t.Fatalf("marshal place %s: %v", id, err)
		}
		var obj map[string]any
		if err := json.Unmarshal(raw, &obj); err != nil {
			t.Fatalf("unmarshal place %s: %v", id, err)
		}
		_, hasField := obj["space_domain"]
		if (wantPlaces[id] != "") != hasField {
			t.Errorf("SessionPlaces %s: JSON space_domain present=%v, want %v (json=%s)", id, hasField, wantPlaces[id] != "", string(raw))
		}
	}
}
