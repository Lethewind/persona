package settings

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strconv"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/i18n"
)

// MemoryDreamLeadersKey is the opt-in switch that lets memory dreaming read explicit corrections from active
// direction-leader conversations. It is one independent settings-table row (like RecordingDayAudioUploadKey), not a
// field of the assistant profile: the memorydream component reads the same row through its Store. Default is false.
// The value must stay byte-identical to memorydream.LeadersSwitchKey.
const MemoryDreamLeadersKey = "assistant.memory_dreaming_leaders"

// MemoryDreamLeaders reads the switch. A missing row and a nil store both mean false.
func MemoryDreamLeaders(ctx context.Context, st platform.Store) (bool, error) {
	if st == nil {
		return false, nil
	}
	var enabled bool
	if _, err := st.Setting(ctx, MemoryDreamLeadersKey, &enabled); err != nil {
		return false, err
	}
	return enabled, nil
}

// SetMemoryDreamLeaders prepares a change to the switch. raw must be exactly a JSON boolean. onChanged runs after a
// changed row is saved; the root uses it to publish assistant_settings_changed.
func SetMemoryDreamLeaders(ctx context.Context, raw json.RawMessage, st platform.Store, onChanged ...func(context.Context)) (summary string, cardText func(i18n.Lang) string, apply func(context.Context) (string, error), err error) {
	trimmed := bytes.TrimSpace(raw)
	if !bytes.Equal(trimmed, []byte("true")) && !bytes.Equal(trimmed, []byte("false")) {
		return "", nil, nil, errors.New("memory_dreaming_leaders must be true or false")
	}
	next, _ := strconv.ParseBool(string(trimmed))
	before, err := MemoryDreamLeaders(ctx, st)
	if err != nil {
		return "", nil, nil, err
	}
	if before == next {
		return MemoryDreamLeadersKey + " is unchanged", nil, nil, nil
	}
	if st == nil {
		return "", nil, nil, errors.New("no database on this hub")
	}
	cardText = func(lang i18n.Lang) string {
		return i18n.T(lang, "assistant-settings_tool.change_memory_dreaming_leaders", i18n.Args{
			"before": strconv.FormatBool(before), "after": strconv.FormatBool(next),
		})
	}
	apply = func(ctx context.Context) (string, error) {
		if err := st.PutSetting(ctx, MemoryDreamLeadersKey, next); err != nil {
			return "", err
		}
		for _, changed := range onChanged {
			if changed != nil {
				changed(ctx)
				break
			}
		}
		return MemoryDreamLeadersKey + " saved.", nil
	}
	return "", cardText, apply, nil
}

// MemoryDreamLeadersGet is persona_settings' get over the store the root returns.
func MemoryDreamLeadersGet(store func() platform.Store) func(context.Context) (string, error) {
	return func(ctx context.Context) (string, error) {
		enabled, err := MemoryDreamLeaders(ctx, store())
		return strconv.FormatBool(enabled), err
	}
}

// MemoryDreamLeadersSet is persona_settings' set over the store the root returns, adapted by the root.
func MemoryDreamLeadersSet[C any](store func() platform.Store, adapt func(string, func(i18n.Lang) string, func(context.Context) (string, error), error) (C, error), onChanged ...func(context.Context)) func(context.Context, json.RawMessage) (C, error) {
	return func(ctx context.Context, raw json.RawMessage) (C, error) {
		return adapt(SetMemoryDreamLeaders(ctx, raw, store(), onChanged...))
	}
}
