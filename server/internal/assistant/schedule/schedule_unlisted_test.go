package schedule

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func (h *modelsHostST) NodeSessionsWhere(string, func(*proto.Session) bool) ([]proto.Session, int) {
	return nil, 0
}

func scheduledCatalogFixture(t *testing.T, primaryCatalog, backupCatalog string) *Component {
	t.Helper()
	f := newFakeHubST().withMachine()
	f.launcherList = []proto.Launcher{
		{Name: "primary", Agent: "claude", Model: "primary-old"},
		{Name: "backup", Agent: "claude", Model: "backup-current"},
	}
	f.answerNode(assistantwire.DeviceLaunchersModels, func(string, json.RawMessage) (any, error) {
		return proto.LauncherModels{Agent: "claude", Models: []proto.AgentModel{
			{ID: "primary-old"}, {ID: "backup-current"},
		}}, nil
	})
	c := newTestServiceST(t, f)
	raw := `[
		{"name":"primary","agent":"claude","model":"primary-old","models":[{"id":"primary-old"}],
		 "gateway_catalog":{"models":[{"id":"` + primaryCatalog + `"}]}},
		{"name":"backup","agent":"claude","model":"backup-current","models":[{"id":"backup-current"}],
		 "gateway_catalog":{"models":[{"id":"` + backupCatalog + `"}]}}
	]`
	var stored []models.StoredLauncher
	if err := json.Unmarshal([]byte(raw), &stored); err != nil {
		t.Fatal(err)
	}
	putLaunchers(t, c, stored...)
	setModel(t, c, "assistant", assistantwire.ModelBinding{Provider: "launcher.primary"})
	putTierProfiles(t, c, "economy", map[string]models.ModelTier{
		"core": {CandidatePolicy: models.CandidatePolicyOrdered, Candidates: []models.TierCandidate{
			{Launcher: "primary", Model: "primary-old"},
			{Launcher: "backup", Model: "backup-current"},
		}},
	}, nil)
	return c
}

func TestScheduledModelsSkipUnlistedCandidates(t *testing.T) {
	c := scheduledCatalogFixture(t, "other", "backup-current")
	binding, err := c.ResolveTaskTier(context.Background(), "core", "server", true)
	if err != nil {
		t.Fatal(err)
	}
	if binding.Provider != "launcher.backup" || binding.Model != "backup-current" {
		t.Fatalf("scheduled tier binding = %+v, want backup / backup-current", binding)
	}

	inherited, err := c.recoverUnlistedTaskDefault(context.Background(), "server", assistantwire.ModelBinding{Provider: "launcher.primary"})
	if err != nil {
		t.Fatal(err)
	}
	if inherited.Provider != "launcher.backup" || inherited.Model != "backup-current" {
		t.Fatalf("scheduled inherited binding = %+v, want backup / backup-current", inherited)
	}
}

func TestScheduledDefaultRecoveryKeepsInheritedPermissionMode(t *testing.T) {
	c := scheduledCatalogFixture(t, "other", "backup-current")
	putTierProfiles(t, c, "economy", map[string]models.ModelTier{
		"core": {CandidatePolicy: models.CandidatePolicyOrdered, Candidates: []models.TierCandidate{
			{Launcher: "primary", Model: "primary-old"},
			{Launcher: "backup", Model: "backup-current", Effort: "high", PermissionMode: "bypassPermissions"},
		}},
	}, nil)
	got, err := c.recoverUnlistedTaskDefault(context.Background(), "server", assistantwire.ModelBinding{
		Provider: "launcher.primary", PermissionMode: "plan",
	})
	if err != nil {
		t.Fatal(err)
	}
	want := assistantwire.ModelBinding{
		Provider: "launcher.backup", Model: "backup-current", Effort: "high", PermissionMode: "plan",
	}
	if got != want {
		t.Fatalf("scheduled recovered binding = %+v, want %+v", got, want)
	}
}

func TestScheduledFallbackResolvesFamilyBeforeCatalogCheck(t *testing.T) {
	c := scheduledCatalogFixture(t, "other", "gpt-current")
	raw := `[
		{"name":"primary","agent":"claude","model":"primary-old","gateway_catalog":{"models":[{"id":"other"}]}},
		{"name":"backup","agent":"claude","model":"gpt-current","gateway_catalog":{"models":[{"id":"gpt-current"}]}}
	]`
	var stored []models.StoredLauncher
	if err := json.Unmarshal([]byte(raw), &stored); err != nil {
		t.Fatal(err)
	}
	putLaunchers(t, c, stored...)
	putTierProfiles(t, c, "economy", map[string]models.ModelTier{
		"core": {CandidatePolicy: models.CandidatePolicyOrdered, Candidates: []models.TierCandidate{
			{Launcher: "primary", Model: "primary-old"},
			{Launcher: "backup", Model: "gpt"},
		}},
	}, nil)
	got, err := c.recoverUnlistedTaskDefault(context.Background(), "server", assistantwire.ModelBinding{Provider: "launcher.primary"})
	if err != nil {
		t.Fatal(err)
	}
	if got.Provider != "launcher.backup" || got.Model != "gpt" {
		t.Fatalf("scheduled alias recovery = %+v, want backup / gpt", got)
	}
}

func TestScheduledDefaultKeepsAnExplicitModel(t *testing.T) {
	c := scheduledCatalogFixture(t, "other", "backup-current")
	explicit := assistantwire.ModelBinding{Provider: "launcher.primary", Model: "primary-old"}
	got, err := c.recoverUnlistedTaskDefault(context.Background(), "server", explicit)
	if err != nil {
		t.Fatal(err)
	}
	if got != explicit {
		t.Fatalf("explicit scheduled binding = %+v, want unchanged %+v", got, explicit)
	}
}

func TestScheduledModelsRefuseWhenEveryCandidateIsUnlisted(t *testing.T) {
	c := scheduledCatalogFixture(t, "other", "other")
	if _, err := c.ResolveTaskTier(context.Background(), "core", "server", true); err == nil || !strings.Contains(err.Error(), "primary-old") || !strings.Contains(err.Error(), "backup-current") {
		t.Fatalf("scheduled tier with every model unlisted: %v", err)
	}
	_, err := c.recoverUnlistedTaskDefault(context.Background(), "server", assistantwire.ModelBinding{Provider: "launcher.primary"})
	if err == nil || !strings.Contains(err.Error(), "primary-old") {
		t.Fatalf("scheduled default with every model unlisted: %v", err)
	}
}
