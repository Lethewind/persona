package store

import (
	"os"
	"path/filepath"
	"testing"
)

func TestMeetingConfigValidationAndDefaults(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	// Default bot keeps meeting Q&A disabled with default 10s cooldown.
	saved, err := st.UpsertBot(BotConfig{
		ID:   "default-bot",
		Name: "Default Bot",
	})
	if err != nil {
		t.Fatalf("UpsertBot default failed: %v", err)
	}
	if saved.Meeting.QAEnabled {
		t.Fatal("expected meeting Q&A to default to disabled")
	}
	if got := saved.Meeting.EffectiveQACooldown(); got != DefaultMeetingQACooldownSec {
		t.Fatalf("EffectiveQACooldown() = %d, want %d", got, DefaultMeetingQACooldownSec)
	}

	// Valid full meeting Q&A config normalizes keywords and "off" -> "none".
	savedQA, err := st.UpsertBot(BotConfig{
		ID:   "qa-bot",
		Name: "QA Bot",
		Meeting: MeetingConfig{
			QAEnabled:     true,
			WakeKeywords:  []string{"  Helper ", "helper", "", "小助"},
			QACooldownSec: 15,
			Space:         "meetings",
			Launcher:      "fast-launcher",
			Model:         "gpt-5-mini",
			Effort:        "OFF",
		},
	})
	if err != nil {
		t.Fatalf("UpsertBot QA failed: %v", err)
	}
	if len(savedQA.Meeting.WakeKeywords) != 2 || savedQA.Meeting.WakeKeywords[0] != "Helper" || savedQA.Meeting.WakeKeywords[1] != "小助" {
		t.Fatalf("unexpected normalized wake keywords: %+v", savedQA.Meeting.WakeKeywords)
	}
	if savedQA.Meeting.Effort != "none" {
		t.Fatalf("expected effort 'off' to normalize to 'none', got %q", savedQA.Meeting.Effort)
	}
	if savedQA.Meeting.EffectiveQACooldown() != 15 {
		t.Fatalf("expected cooldown 15, got %d", savedQA.Meeting.EffectiveQACooldown())
	}

	// "default" clears meeting effort override back to empty.
	savedQA.Meeting.Effort = "DEFAULT"
	savedDefault, err := st.UpsertBot(savedQA)
	if err != nil {
		t.Fatalf("UpsertBot default effort failed: %v", err)
	}
	if savedDefault.Meeting.Effort != "" {
		t.Fatalf("expected effort 'default' to normalize to empty, got %q", savedDefault.Meeting.Effort)
	}

	// Invalid configurations must be rejected.
	badCases := []struct {
		name string
		cfg  MeetingConfig
	}{
		{"negative cooldown", MeetingConfig{QACooldownSec: -1}},
		{"excessive cooldown", MeetingConfig{QACooldownSec: MaxMeetingQACooldownSec + 1}},
		{"invalid effort", MeetingConfig{Effort: "turbo"}},
		{"model with whitespace", MeetingConfig{Model: "bad model"}},
		{"space with control char", MeetingConfig{Space: "bad\nspace"}},
		{"launcher with control char", MeetingConfig{Launcher: "bad\tlauncher"}},
	}
	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := st.UpsertBot(BotConfig{ID: "bad-bot", Meeting: tc.cfg}); err == nil {
				t.Fatalf("expected validation error for %s", tc.name)
			}
		})
	}
}

func TestStoreLoadsLegacyMeetingStateWithoutQAFields(t *testing.T) {
	dir := t.TempDir()
	legacy := `{
		"bots": {
			"legacy": {
				"id": "legacy",
				"name": "Legacy Bot",
				"enabled": true,
				"domain": "feishu",
				"route_mode": "per_thread",
				"permit_mode": "ask_owner",
				"meeting": {
					"auto_join": true,
					"title_keywords": ["Weekly"]
				}
			}
		},
		"sessions": {}
	}`
	if err := os.WriteFile(filepath.Join(dir, "state.json"), []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := Open(dir)
	if err != nil {
		t.Fatalf("Open legacy state failed: %v", err)
	}
	b, ok := st.GetBot("legacy")
	if !ok {
		t.Fatal("expected legacy bot to load")
	}
	if !b.Meeting.AutoJoin || b.Meeting.QAEnabled || b.Meeting.EffectiveQACooldown() != DefaultMeetingQACooldownSec {
		t.Fatalf("unexpected legacy meeting config: %+v", b.Meeting)
	}
}
