package timelinewire

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// The shared samples cover every closed class and keep the optional reason exactly where the schema allows it.
func TestAssistantTimelineFixtures(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "spec", "fixtures", "assistant-timeline", "cases.json"))
	if err != nil {
		t.Fatal(err)
	}
	var file struct {
		Cases []struct {
			Name  string `json:"name"`
			Input struct {
				Meta TimelineEntryMeta `json:"meta"`
			} `json:"input"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatal(err)
	}
	if len(file.Cases) == 0 {
		t.Fatal("no timeline cases")
	}
	seen := map[TimelineEntryClass]bool{}
	for _, c := range file.Cases {
		m := c.Input.Meta
		if m.ID == "" || !m.ClassID.Valid() || !m.Eligibility.Valid() || !m.Anchor.SourceKind.Valid() {
			t.Errorf("%s: incomplete meta %+v", c.Name, m)
		}
		seen[m.ClassID] = true
		switch m.Eligibility {
		case TimelineEligibilityMovable:
			if m.LockReason != "" {
				t.Errorf("%s: movable entry has lock reason %q", c.Name, m.LockReason)
			}
		case TimelineEligibilityLockedOutside:
			if !m.LockReason.Valid() {
				t.Errorf("%s: locked entry has invalid reason %q", c.Name, m.LockReason)
			}
		}
	}
	for _, class := range TimelineEntryClasses {
		if !seen[class] {
			t.Errorf("fixtures do not cover class %q", class)
		}
	}
}
