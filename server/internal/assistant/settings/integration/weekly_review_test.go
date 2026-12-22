package integration_test

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/fleetview"
	"github.com/nwverse/persona/server/internal/assistant/reviews"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/builtinext"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/moduleswitch"
	"github.com/nwverse/persona/server/internal/proto"
)

func moduleSettingsStore(test *testing.T) *db.DB {
	test.Helper()
	if os.Getenv(dbtest.Env) == "" {
		test.Skip("requires a test database")
	}
	ctx := test.Context()
	store, err := db.Open(ctx, os.Getenv(dbtest.Env), db.ManagerSet)
	if err != nil {
		test.Fatal(err)
	}
	test.Cleanup(store.Close)
	if err := store.TruncateForTest(ctx); err != nil {
		test.Fatal(err)
	}
	lease, err := store.AcquireManagerWriterLease(ctx, "settings-test", time.Minute)
	if err != nil || lease == nil {
		test.Fatalf("writer lease: %v", err)
	}
	store.SetWriterLease(lease)
	return store
}

func startBuiltinSettings(test *testing.T, initial db.ModuleSwitch, aliases []string) (*assistant.Service, *batchTestHub, *db.DB, func()) {
	test.Helper()
	ctx := test.Context()
	store := moduleSettingsStore(test)
	if err := store.PutSetting(ctx, db.ModulesSettingKey, initial); err != nil {
		test.Fatal(err)
	}
	return runBuiltinSettings(test, store, aliases)
}

func runBuiltinSettings(test *testing.T, store *db.DB, aliases []string) (*assistant.Service, *batchTestHub, *db.DB, func()) {
	test.Helper()
	ctx := test.Context()
	hub := newBatchTestHub("en", false, assistant.Device{ID: "server", Online: true})
	service := newBatchService(test, hub, store)
	dir, err := os.MkdirTemp("", "settings-")
	if err != nil {
		test.Fatal(err)
	}
	test.Cleanup(func() { os.RemoveAll(dir) })
	market := extension.Official
	extension.Official = extension.OfficialMarket{}
	test.Cleanup(func() { extension.Official = market })
	bootstraps := settings.BuiltinBootstraps(reviews.WeeklyBootstrap(time.UTC))
	for id := range bootstraps {
		if !slices.Contains(aliases, id) {
			delete(bootstraps, id)
		}
	}
	host := extmgr.New(extmgr.Options{
		Dir: dir, Store: store, Config: &extmgr.Config{Listen: ":18660", Token: rand.Text(), PublicURL: "http://hub.example:18660"},
		Modules:              moduleswitch.Off(assistant.ReadModuleSwitch(ctx, store, test.Logf)...),
		BuiltinBootstraps:    bootstraps,
		BuiltinModuleAliases: aliases,
	})
	service.SetExtensions(host)
	run, cancel := context.WithCancel(ctx)
	stopped := make(chan error, 1)
	go func() { stopped <- host.Run(run) }()
	test.Cleanup(func() {
		cancel()
		if err := <-stopped; err != nil {
			test.Error(err)
		}
	})
	select {
	case <-host.Started():
	case <-time.After(15 * time.Second):
		test.Fatal("extension host did not start")
	}
	return service, hub, store, func() { cancel(); <-host.Stopped() }
}

func TestWeeklyReviewSettingThroughAssistant(test *testing.T) {
	if _, ok := builtinext.LookupProgram(reviews.WeeklyID); !ok {
		test.Skip("requires the weekly review program")
	}
	ctx := test.Context()
	service, hub, store, stop := startBuiltinSettings(test, db.ModuleSwitch{Disabled: []string{reviews.WeeklyID}}, []string{reviews.WeeklyID})
	request := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(ctx, method, path, strings.NewReader(body))
		req.Header.Set(assistant.RoleHeader, "full")
		req.Header.Set(assistantwire.ManagerHeader, assistantwire.AssistantID)
		response := httptest.NewRecorder()
		service.ServeHTTP(response, req)
		return response
	}
	checkSwitch := func(method, body string, enabled bool) {
		test.Helper()
		response := request(method, assistantwire.ModulesPath, body)
		var view assistantwire.ModuleSwitchView
		if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &view) != nil || !slices.Contains(view.HotReload, reviews.WeeklyID) ||
			slices.Contains(view.Disabled, reviews.WeeklyID) == enabled || slices.Contains(view.Loaded, reviews.WeeklyID) != enabled {
			test.Fatalf("module view: %d %s", response.Code, response.Body)
		}
	}
	get := func() proto.ToolResult {
		return callSettingsTool(ctx, service, "conversation", json.RawMessage(`{"action":"get","key":"assistant.weekly_review"}`))
	}
	checkSwitch("GET", "", false)
	readModules := func(key string) db.ModuleSwitch {
		test.Helper()
		result := callSettingsTool(ctx, service, "conversation", map[string]string{"action": "get", "key": key})
		var value db.ModuleSwitch
		if result.IsError || len(result.Content) != 1 || json.Unmarshal([]byte(result.Content[0].Text), &value) != nil {
			test.Fatalf("read %s: %+v", key, result)
		}
		return value
	}
	writeModules := func(value db.ModuleSwitch, beforeApproval func()) proto.ToolResult {
		return approveModules(test, service, hub, value, beforeApproval)
	}
	legacy := readModules("assistant.modules")
	if !slices.Contains(legacy.Disabled, reviews.WeeklyID) {
		test.Fatalf("lost legacy choice: %+v", legacy)
	}
	legacy.Disabled = append(legacy.Disabled, "glasses")
	if result := writeModules(legacy, nil); result.IsError {
		test.Fatalf("change another module: %+v", result)
	}
	if got := readModules("modules"); !slices.Equal(got.Disabled, []string{"glasses", reviews.WeeklyID}) {
		test.Fatalf("round trip: %+v", got)
	}
	var saved db.ModuleSwitch
	if _, err := store.Setting(ctx, db.ModulesSettingKey, &saved); err != nil || !slices.Equal(saved.Disabled, []string{"glasses", reviews.WeeklyID}) {
		test.Fatalf("lost the previous manager's producer fence: %+v, %v", saved, err)
	}
	projected := db.ModuleSwitch{Disabled: []string{"glasses"}}
	if !get().IsError || request("GET", "/api/v1/weekly-reviews", "").Code != http.StatusOK {
		test.Fatal("disabled review must expose only history")
	}
	if staleCardID := approveModulesCard(test, service, hub, db.ModuleSwitch{Disabled: []string{reviews.WeeklyID}}, func() {
		checkSwitch("PUT", `{"module":"weekly-review","state":"enabled"}`, true)
	}); staleCardID != "" {
		status, kept, err := store.InteractionOutcome(ctx, staleCardID)
		code, reason, _ := fleetview.EndedReasonMeta(status, kept)
		if err != nil || status != "cancelled" || code != "approval_stale" || reason != "stale" {
			test.Fatalf("stale module card outcome: status=%q code=%q reason=%q kept=%+v err=%v", status, code, reason, kept, err)
		}
	}
	if got := readModules("assistant.modules"); !slices.Equal(got.Disabled, projected.Disabled) {
		test.Fatalf("tool did not reflect HTTP change: %+v", got)
	}
	if result := writeModules(legacy, nil); result.IsError {
		test.Fatalf("disable alias: %+v", result)
	}
	checkSwitch("GET", "", false)
	if result := writeModules(projected, nil); result.IsError {
		test.Fatalf("enable alias: %+v", result)
	}
	checkSwitch("GET", "", true)
	if _, err := store.Setting(ctx, db.ModulesSettingKey, &saved); err != nil || !slices.Contains(saved.Disabled, reviews.WeeklyID) {
		test.Fatalf("enabling the installation also enabled the old producer: %+v, %v", saved, err)
	}
	checkSetting := func(want string) {
		test.Helper()
		result := get()
		var value assistantwire.WeeklyReviewSettings
		if result.IsError || len(result.Content) != 1 || json.Unmarshal([]byte(result.Content[0].Text), &value) != nil || value.Time != want {
			test.Fatalf("want %s, got %+v", want, result)
		}
	}
	const custom = `{"enabled":false,"weekday":2,"time":"14:30","call":"notify","sources":{"knowledge":false}}`
	for _, step := range []struct {
		value, before, after string
		allow                bool
	}{{custom, "17:00", "17:00", false}, {custom, "17:00", "14:30", true}, {"null", "14:30", "17:00", true}} {
		done := make(chan proto.ToolResult, 1)
		go func() {
			done <- callSettingsTool(ctx, service, "conversation", json.RawMessage(`{"action":"set","key":"assistant.weekly_review","value":`+step.value+`}`))
		}()
		card := awaitBatchCard(test, hub)
		if card.SessionID != "conversation" || !card.ExpiresAt.After(card.CreatedAt) || card.DecisionClass != proto.SettingDecisionClass(reviews.WeeklySetting, "set", false) ||
			card.ToolName != "persona_settings" || card.Kind != proto.IxPermission || !strings.Contains(string(card.ToolInput), reviews.WeeklySetting) || !strings.Contains(card.Summary, "14:30") {
			test.Fatalf("wrong approval card: %+v", card)
		}
		checkSetting(step.before)
		answerCard(test, ctx, service, card.ID, step.allow)
		if result := <-done; result.IsError && step.allow {
			test.Fatalf("approved write: %+v", result)
		}
		checkSetting(step.after)
	}
	stop()
	if !get().IsError || !callSettingsTool(ctx, service, "conversation", map[string]string{"action": "get", "key": "assistant.modules"}).IsError {
		test.Fatal("stopped host returned a weekly setting or a partial switch projection")
	}
	if response := request("GET", assistantwire.ModulesPath, ""); response.Code != http.StatusServiceUnavailable {
		test.Fatalf("projection failure presented as a module list: %d %s", response.Code, response.Body)
	}
}

func approveModules(test *testing.T, service *assistant.Service, hub *batchTestHub, value db.ModuleSwitch, beforeApproval func()) proto.ToolResult {
	test.Helper()
	result, _ := approveModulesWithID(test, service, hub, value, beforeApproval)
	return result
}

func approveModulesCard(test *testing.T, service *assistant.Service, hub *batchTestHub, value db.ModuleSwitch, beforeApproval func()) string {
	test.Helper()
	_, cardID := approveModulesWithID(test, service, hub, value, beforeApproval)
	return cardID
}

func approveModulesWithID(test *testing.T, service *assistant.Service, hub *batchTestHub, value db.ModuleSwitch, beforeApproval func()) (proto.ToolResult, string) {
	test.Helper()
	ctx := test.Context()
	done := make(chan proto.ToolResult, 1)
	go func() {
		done <- callSettingsTool(ctx, service, "conversation", map[string]any{"action": "set", "key": "assistant.modules", "value": value})
	}()
	var cardID string
	select {
	case result := <-done:
		test.Fatalf("expected approval, got %+v", result)
	case card := <-hub.cards:
		cardID = card.ID
		if beforeApproval != nil {
			// The concurrent change makes this Allow stale: it must end with the 410 approval_stale receipt and apply nothing.
			beforeApproval()
			answerCardExpectEnded(test, ctx, service, card.ID, true)
		} else {
			answerCard(test, ctx, service, card.ID, true)
		}
	case <-time.After(10 * time.Second):
		test.Fatal("no module approval card")
	}
	return <-done, cardID
}
