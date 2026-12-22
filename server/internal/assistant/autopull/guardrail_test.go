package autopull

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

type quotaTestHost struct {
	models.Host
	store platform.Store
	layer models.DeviceLayer
}

func (h quotaTestHost) Store() platform.Store                        { return h.store }
func (h quotaTestHost) Settings(context.Context) models.SettingsView { return models.SettingsView{} }
func (h quotaTestHost) PhysicalDeviceLayer() models.DeviceLayer      { return h.layer }
func (quotaTestHost) Logf(string, ...any)                            {}
func (quotaTestHost) Lang(context.Context) i18n.Lang                 { return i18n.En }

type quotaTestLayer struct{ models.DeviceLayer }

func (quotaTestLayer) UsageQuotaDocuments() []devices.UsageQuotaDocument {
	doc := json.RawMessage(`{"schema":"quota/1","pools":[{"id":"first","provider":"example","pool_kind":"metered","launchers":["claude"],"guardrail":{"mode":"soft_tiered","level":"pause_background","paused_workloads":["background_routine"]}}]}`)
	return []devices.UsageQuotaDocument{devices.NewUsageQuotaDocument("first", "claude", doc, time.Now(), false)}
}

func TestCheckTaskGuardrailAndExhaustion(t *testing.T) {
	ctx := t.Context()
	h := quotaTestHost{store: &platformtest.MemStore{}, layer: quotaTestLayer{}}
	profile := models.ModelProfile{ID: "economy", Tiers: map[string]models.ModelTier{
		"pair":   {Candidates: []models.TierCandidate{{Launcher: "claude"}, {Launcher: "codex"}}},
		"single": {Launcher: "claude"},
	}}
	if err := h.store.PutSetting(ctx, models.ModelProfilesKey, models.ModelProfiles{Profiles: []models.ModelProfile{profile}}); err != nil {
		t.Fatal(err)
	}
	if err := h.store.PutSetting(ctx, models.ModelProfileStateKey, models.ModelProfileState{Active: "economy"}); err != nil {
		t.Fatal(err)
	}
	mc := models.New(h)
	now := time.Now()
	snap := NewQuotaSnapshot(now, nil)
	if blocked, detail := snap.CheckTask(ctx, mc, "box", "claude", "", "", "", models.ModelPick{}, ""); !blocked || detail == nil || detail.Launcher != "claude" {
		t.Fatalf("explicit: %v, %+v", blocked, detail)
	}
	if blocked, detail := snap.CheckTask(ctx, mc, "box", "", "single", "", "", models.ModelPick{}, ""); !blocked || detail == nil || detail.Launcher != "claude" {
		t.Fatalf("guardrail only: %v, %+v", blocked, detail)
	}
	if blocked, detail := snap.CheckTask(ctx, mc, "box", "", "pair", "", "", models.ModelPick{}, ""); blocked || detail != nil {
		t.Fatalf("available alternative: %v, %+v", blocked, detail)
	}
	for _, tc := range []struct {
		wait  time.Duration
		first string
	}{{time.Minute, "codex"}, {time.Hour, "claude"}} {
		snap := NewQuotaSnapshot(now, nil)
		snap.AddAccountLimit("box", "codex", "", "", "", "", "", false, now.Add(tc.wait), now, false)
		snap.CachedChannel("box", "codex", "", func() (string, proto.ChannelKind, bool) { return "", "", false })
		snap.CachedTarget("box", "codex", func() (string, string) { return "", "" })
		snap.CachedAliases("box", "codex", "", func() []string { return nil })
		blocked, detail := snap.CheckTask(ctx, mc, "box", "", "pair", "", "", models.ModelPick{}, "")
		if !blocked || detail == nil || detail.Launcher != tc.first || detail.ResetAt.Before(now.Add(min(tc.wait, 10*time.Minute))) || detail.ResetAt.After(time.Now().Add(min(tc.wait, 10*time.Minute))) {
			t.Fatalf("mixed with %v reset: %v, %+v", tc.wait, blocked, detail)
		}
	}
}
