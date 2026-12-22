package settings

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/i18n"
)

func TestMemoryDreamLeadersSetting(t *testing.T) {
	ctx := context.Background()
	if MemoryDreamLeadersKey != "assistant.memory_dreaming_leaders" {
		t.Fatalf("key = %q", MemoryDreamLeadersKey)
	}
	if enabled, err := MemoryDreamLeaders(ctx, nil); err != nil || enabled {
		t.Fatalf("nil store: enabled=%v err=%v, want false", enabled, err)
	}
	store := &platformtest.MemStore{}
	get := MemoryDreamLeadersGet(func() platform.Store { return store })
	if got, err := get(ctx); err != nil || got != "false" {
		t.Fatalf("get before set = %q, %v; want false", got, err)
	}

	for _, raw := range []string{``, `null`, `1`, `"true"`, `{}`, `true false`} {
		if _, _, _, err := SetMemoryDreamLeaders(ctx, json.RawMessage(raw), store); err == nil {
			t.Fatalf("invalid JSON %q was accepted", raw)
		}
	}

	changes := 0
	summary, card, apply, err := SetMemoryDreamLeaders(ctx, json.RawMessage(`true`), store, func(context.Context) { changes++ })
	if err != nil || card == nil || apply == nil || summary != "" {
		t.Fatalf("prepare true: summary=%q card=%v apply=%v err=%v", summary, card != nil, apply != nil, err)
	}
	if text := card(i18n.En); !strings.Contains(text, "false") || !strings.Contains(text, "true") {
		t.Fatalf("approval card does not show the change: %q", text)
	}
	if _, err := apply(ctx); err != nil {
		t.Fatal(err)
	}
	if changes != 1 {
		t.Fatalf("onChanged calls = %d, want 1", changes)
	}
	if enabled, err := MemoryDreamLeaders(ctx, store); err != nil || !enabled {
		t.Fatalf("stored switch: %v %v", enabled, err)
	}
	if got, err := get(ctx); err != nil || got != "true" {
		t.Fatalf("get after set = %q, %v", got, err)
	}

	summary, card, apply, err = SetMemoryDreamLeaders(ctx, json.RawMessage(` true `), store)
	if err != nil || card != nil || apply != nil || !strings.Contains(summary, "unchanged") {
		t.Fatalf("same value: summary=%q card=%v apply=%v err=%v", summary, card != nil, apply != nil, err)
	}

	set := MemoryDreamLeadersSet(func() platform.Store { return store }, func(summary string, card func(i18n.Lang) string, apply func(context.Context) (string, error), err error) (string, error) {
		if err != nil || card == nil {
			return summary, err
		}
		return apply(ctx)
	})
	applied, err := set(ctx, json.RawMessage(`false`))
	if err != nil || !strings.Contains(applied, MemoryDreamLeadersKey) {
		t.Fatalf("generic set = %q, %v", applied, err)
	}
	if enabled, _ := MemoryDreamLeaders(ctx, store); enabled {
		t.Fatal("false was not stored")
	}
}

func TestMemoryDreamLeadersTitleInEveryLanguage(t *testing.T) {
	const titleKey = "assistant-settings_tool.title_memory_dreaming_leaders"
	const changeKey = "assistant-settings_tool.change_memory_dreaming_leaders"
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		if title := i18n.T(lang, titleKey); title == "" || title == titleKey {
			t.Errorf("%s: missing title %s", lang, titleKey)
		}
		text := i18n.T(lang, changeKey, i18n.Args{"before": "false", "after": "true"})
		if text == "" || text == changeKey || !strings.Contains(text, "false") || !strings.Contains(text, "true") {
			t.Errorf("%s: bad change text %q", lang, text)
		}
	}
}
