package models

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/proto"
)

type inheritanceTestHost struct {
	*serviceHost
	manager string
	voice   []assistantwire.VoicePlugin
}

func (h *inheritanceTestHost) AssistantID() string { return h.manager }

func (h *inheritanceTestHost) TaskModelOn(_ context.Context, _ string, b assistantwire.ModelBinding) (assistantwire.ModelBinding, error) {
	return b, nil // The fixture tasks run on the Assistant's computer.
}

func (h *inheritanceTestHost) AppCall(ctx context.Context, app, method string, params, out any) error {
	if app != assistantwire.AppPlugins || method != assistantwire.PluginsVoice {
		return h.serviceHost.AppCall(ctx, app, method, params, out)
	}
	raw, err := json.Marshal(map[string]any{"plugins": h.voice})
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, out)
}

func newInheritanceTestHost(t *testing.T) (*Component, *inheritanceTestHost, *usageStoreL3) {
	t.Helper()
	f := newFakeHub().withMachine()
	f.ownModels = true
	f.devices = []assistantwire.Device{
		{ID: "server", Online: true, ClaudeVersion: "2.1.0"},
		{ID: "inbox", Online: true},
	}
	f.sessions["inbox"] = nil
	f.hello.Assistant.Machines = []string{"server", "inbox"}
	f.hello.Models.InboxAgentMachine = "inbox"
	f.modelExts = []assistantwire.ModelExtension{{ID: "example", StorageID: "stored-example", Name: "Example extension"}}
	f.zshrc = map[string][]proto.Launcher{
		"server": {{Name: "shared", Agent: "agy", Source: "path"}},
		"inbox":  {{Name: "shared", Agent: "agy", Source: proto.HostAgy, BuiltinCompanion: true, Assistant: true, InboxPolicy: true, GuestIsolation: true}},
	}
	st := &usageStoreL3{memStoreL3: &memStoreL3{MemStore: &platformtest.MemStore{}}}
	c := newServiceOn(t, f, st)
	h := &inheritanceTestHost{serviceHost: f, manager: "fixture-manager",
		voice: []assistantwire.VoicePlugin{
			{ID: "fixture-voice", Name: "Fixture voice", Default: "speech-default", Models: []assistantwire.ModelChoice{{ID: "speech-default"}, {ID: "speech-custom"}}},
			{ID: "other-voice", Name: "Other voice", Default: "speech-default", Models: []assistantwire.ModelChoice{{ID: "speech-default"}}},
		}}
	c.host = h
	putInheritanceSetting(t, st, LaunchersZshrcKey, f.zshrc)
	key, err := c.SealKey("example-fixture-key")
	if err != nil {
		t.Fatal(err)
	}
	putInheritanceSetting(t, st, LaunchersManagedKey, []StoredLauncher{{KeySealed: key, ManagedLauncher: proto.ManagedLauncher{
		Name: "screening", Kind: "api", API: "messages", BaseURL: "https://models.example.invalid",
		Model: "claude-sonnet-5-5", HaikuModel: "claude-haiku-custom",
	}}})
	records := map[string]ModelRecord{
		"assistant": {Revision: 2, Binding: assistantwire.ModelBinding{
			Provider: "launcher.shared", Model: "gemini-pro-orchestrator",
			Orchestrator: proto.OrchestratorConfig{Planner: "gemini-planner", Executor: "gemini-executor"},
		}},
		"agent.new":              {Revision: 2, Binding: assistantwire.ModelBinding{Provider: "launcher.unseen", PermissionMode: "acceptEdits"}},
		"kb":                     {Revision: 2, Binding: assistantwire.ModelBinding{Provider: "launcher.screening"}},
		PurposeMain:              {Revision: 3, Binding: assistantwire.ModelBinding{Model: "gemini-pro-orchestrator"}},
		PurposeAgent:             {Revision: 3, Binding: assistantwire.ModelBinding{Provider: "launcher.claude"}},
		PurposeLarkAgent:         {Revision: 3, Binding: assistantwire.ModelBinding{Model: "gemini-lark"}},
		PurposeSupervise:         {Revision: 3, Role: &supervisionRole{DisplayName: "Supervision", Prompt: "Role wording"}},
		kb.PurposeMeetingRoom:    {Revision: 3, Binding: assistantwire.ModelBinding{Provider: "launcher.claude"}},
		kb.PurposeMeetingMinutes: {Revision: 3, Binding: assistantwire.ModelBinding{Model: "claude-minutes"}},
		"inbox.triage":           {Revision: 3, Binding: assistantwire.ModelBinding{Provider: "launcher.screening"}},
		"agent.delegate":         {Revision: 3, Binding: assistantwire.ModelBinding{Effort: "high"}},
		PurposeTranslate:         {Revision: 3, Binding: assistantwire.ModelBinding{Model: "claude-sonnet-5-5"}},
		PurposeReviewCode:        {Revision: 3, Binding: assistantwire.ModelBinding{Provider: "launcher.claude"}},
		"kb.compress":            {Revision: 3, Binding: assistantwire.ModelBinding{Model: "retired"}},
		"task.morning":           {Revision: 3, Binding: assistantwire.ModelBinding{Model: "gemini-morning"}},
		"task.evening":           {Revision: 3, Binding: assistantwire.ModelBinding{PermissionMode: "acceptEdits"}},
		"task.retired":           {Revision: 3, Binding: assistantwire.ModelBinding{Model: "gemini-retired"}},
		"plugin.fixture-voice":   {Revision: 3, Binding: assistantwire.ModelBinding{Model: "speech-custom"}},
		"extension.stored-example": {Revision: 3, Candidates: &CandidateSetting{
			Mode: CandidatesCustom, Custom: []assistantwire.ModelBinding{{Provider: "launcher.screening", Model: "claude-sonnet-5-5"}},
		}},
		assistantwire.PurposeOwnerWordsTriage:   {Revision: 3, Binding: assistantwire.ModelBinding{Effort: "high"}},
		assistantwire.PurposeOwnerWordsProgress: {Revision: 3, Binding: assistantwire.ModelBinding{Orchestrator: proto.OrchestratorConfig{Planner: "gemini-other"}}},
	}
	for id, r := range records {
		putInheritanceSetting(t, st, ModelRecordKey(id), r)
	}
	return c, h, st
}

func putInheritanceSetting(t *testing.T, st *usageStoreL3, key string, value any) {
	t.Helper()
	if err := st.PutSetting(t.Context(), key, value); err != nil {
		t.Fatal(err)
	}
}

func inheritanceTestGet(t *testing.T, h *inheritanceTestHost, lang, path string) []byte {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/model-config"+path, nil)
	req.Header.Set("Accept-Language", lang)
	res := httptest.NewRecorder()
	h.ServeHTTP(res, withRequestLang(req))
	if res.Code != http.StatusOK {
		t.Fatalf("GET %s = %d %s", path, res.Code, res.Body)
	}
	return res.Body.Bytes()
}

func inheritanceTestCatalog(t *testing.T, h *inheritanceTestHost, lang string) inheritanceCatalog {
	t.Helper()
	var catalog inheritanceCatalog
	if err := json.Unmarshal(inheritanceTestGet(t, h, lang, "?view=inheritance"), &catalog); err != nil {
		t.Fatal(err)
	}
	return catalog
}

func inheritanceTestRow(t *testing.T, catalog inheritanceCatalog, id string) ModelPurpose {
	t.Helper()
	for _, p := range catalog.Purposes {
		if p.ID == id {
			return p
		}
	}
	t.Fatalf("catalog has no %s", id)
	return ModelPurpose{}
}

func TestModelInheritanceCatalog(t *testing.T) {
	_, h, st := newInheritanceTestHost(t)
	before, puts := profileStoreSnapshot(st.MemStore)
	catalog := inheritanceTestCatalog(t, h, "en")
	wantCounts := assistantwire.ModelInheritanceCounts{Total: 11, ByRoot: map[string]int{"assistant": 5, "agent.new": 1, "kb": 5}, Plugins: 1}
	if catalog.LayoutVersion != 1 || len(catalog.OverridesRevision) != 64 || !reflect.DeepEqual(catalog.Counts, wantCounts) {
		t.Fatalf("unexpected catalog metadata: %+v", catalog.ModelInheritanceCatalog)
	}
	for _, tc := range []struct {
		id, root, parent string
	}{
		{PurposeLarkAgent, "assistant", "assistant"},
		{PurposeAgent, "agent.new", "agent.new"},
		{kb.PurposeMeetingMinutes, "kb", "kb"},
		{"extension.stored-example", "kb", "kb"},
		{"inbox.triage", "kb", "kb"},
		{"agent.delegate", "kb", "inbox.triage"},
		{PurposeTranslate, "kb", "inbox.triage"},
		{assistantwire.PurposeOwnerWordsTriage, "kb", "inbox.triage"},
		{assistantwire.PurposeOwnerWordsProgress, "assistant", "assistant"},
		{"task.morning", "assistant", "assistant"},
	} {
		row := inheritanceTestRow(t, catalog, tc.id)
		if view := row.Inheritance; view == nil || view.Kind != "child" || string(view.RootID) != tc.root || view.ParentID.String() != tc.parent {
			t.Errorf("%s: %+v", row.ID, view)
		}
	}
	for _, root := range assistantwire.ModelInheritanceRoots {
		if view := inheritanceTestRow(t, catalog, string(root)).Inheritance; view.Kind != "root" || view.RootID != root || view.Reset != nil {
			t.Errorf("%s: %+v", root, view)
		}
	}
	for _, id := range []string{PurposeReviewCode, PurposeReviewPlan, "plugin.fixture-voice", "plugin.other-voice"} {
		if view := inheritanceTestRow(t, catalog, id).Inheritance; view.Kind != "independent" || view.RootID != "" {
			t.Errorf("%s: %+v", id, view)
		}
	}
	for _, id := range []string{"schedule", "inbox.judge", "kb.compress"} {
		p := inheritanceTestRow(t, catalog, id)
		if p.Inheritance.Kind != "read_only" || p.Inheritance.ModelState != "inherited" || len(p.Inheritance.OverriddenFields) != 0 || p.Inheritance.Reset != nil {
			t.Errorf("%s: %+v", id, p.Inheritance)
		}
	}
	for _, id := range []string{PurposeSupervise, "extension.stored-example", "plugin.other-voice"} {
		p := inheritanceTestRow(t, catalog, id)
		if len(p.Inheritance.OverriddenFields) != 0 || p.Inheritance.Reset != nil {
			t.Errorf("%s has no model override: %+v", id, p.Inheritance)
		}
	}
	if p := inheritanceTestRow(t, catalog, PurposeMain); p.Override.Model != inheritanceTestRow(t, catalog, "assistant").Effective.Model ||
		!slices.Equal(p.Inheritance.OverriddenFields, []assistantwire.ModelOverrideField{"model"}) {
		t.Fatalf("an explicit choice equal to the parent must count: %+v", p)
	}
	lark := inheritanceTestRow(t, catalog, PurposeLarkAgent)
	if PermissionParent(lark) != "agent.new" || lark.EffectivePermission == nil || lark.EffectivePermission.SourcePurposeID != "agent.new" {
		t.Fatalf("Lark permission must follow Agents: %+v", lark.EffectivePermission)
	}
	ids := map[string]bool{}
	for _, p := range catalog.Purposes {
		if ids[p.ID] || p.Inheritance == nil || p.Inheritance.OverriddenFields == nil {
			t.Errorf("duplicate or incomplete row: %s %+v", p.ID, p.Inheritance)
		}
		ids[p.ID] = true
	}
	for _, id := range []string{"task.evening", "task.retired", "role.supervise"} {
		if ids[id] {
			t.Errorf("unexpected row %s", id)
		}
	}
	for _, id := range []string{PurposeTranslate, "agent.delegate", "schedule", "plugin.fixture-voice", "task.morning", PurposeLarkAgent} {
		var detail struct{ Purpose ModelPurpose }
		if err := json.Unmarshal(inheritanceTestGet(t, h, "en", "/purposes/"+id+"?view=inheritance"), &detail); err != nil {
			t.Fatal(err)
		}
		if want := inheritanceTestRow(t, catalog, id).Inheritance; !reflect.DeepEqual(detail.Purpose.Inheritance, want) {
			t.Errorf("%s detail = %+v, catalog = %+v", id, detail.Purpose.Inheritance, want)
		}
	}
	requireProfileStoreUnchanged(t, st.MemStore, before, puts)
	if len(h.calls) != 0 {
		t.Fatalf("catalog and details made node calls: %v", h.calls)
	}
}

func TestModelInheritanceResetChecksTheTargetComputer(t *testing.T) {
	c, h, st := newInheritanceTestHost(t)
	read := func(id string) *assistantwire.ModelInheritanceReset {
		t.Helper()
		reset := inheritanceTestRow(t, inheritanceTestCatalog(t, h, "en"), id).Inheritance.Reset
		if reset == nil {
			t.Fatalf("no reset for %s", id)
		}
		return reset
	}
	check := func(id, provider string, compatible assistantwire.ModelResetCompatibility, reason assistantwire.ModelResetReason) {
		t.Helper()
		r := read(id)
		if r.EffectiveResolved.Provider != provider || r.Compatible != compatible || r.ReasonCode != reason ||
			(reason != "" && (r.Reason == "" || r.Reason == "assistant-models.reset_"+string(reason))) {
			t.Errorf("%s reset: %+v, want %s %v %s", id, r, provider, compatible, reason)
		}
	}
	const (
		yes     = assistantwire.ModelResetCompatibilityTrue
		no      = assistantwire.ModelResetCompatibilityFalse
		unknown = assistantwire.ModelResetCompatibilityDefault
	)
	check(kb.PurposeMeetingRoom, "launcher.shared", no, "meeting_guest_isolation_required")
	check(PurposeLarkAgent, "launcher.shared", no, "lark_launcher_unsupported")
	check(PurposeAgent, "launcher.unseen", unknown, "capability_unknown")
	setModel(t, c, "agent.new", assistantwire.ModelBinding{Provider: "launcher.shared"})
	check(PurposeAgent, "launcher.shared", yes, "")
	withoutInboxPolicy := h.zshrc["inbox"][0]
	withoutInboxPolicy.InboxPolicy = false
	c.models.ZshrcMu.Lock()
	c.models.Zshrc["inbox"] = []proto.Launcher{withoutInboxPolicy}
	c.models.ZshrcMu.Unlock()
	check(PurposeAgent, "launcher.shared", no, "inbox_launcher_unsupported")
	guestWithoutAssistant := h.zshrc["inbox"][0]
	guestWithoutAssistant.Assistant = false
	c.models.ZshrcMu.Lock()
	c.models.Zshrc["server"] = []proto.Launcher{guestWithoutAssistant}
	c.models.ZshrcMu.Unlock()
	check(kb.PurposeMeetingRoom, "launcher.shared", no, "meeting_guest_isolation_required")
	// The same alias is now known to have the right caps on the assistant's computer, too.
	c.models.ZshrcMu.Lock()
	c.models.Zshrc["server"] = slices.Clone(h.zshrc["inbox"])
	c.models.ZshrcMu.Unlock()
	check(kb.PurposeMeetingRoom, "launcher.shared", yes, "")
	check(PurposeLarkAgent, "launcher.shared", yes, "")
	setModel(t, c, "assistant", assistantwire.ModelBinding{Provider: "launcher.claude"})
	check(kb.PurposeMeetingRoom, "launcher.claude", yes, "")
	// In-room chat also accepts direct Messages.
	setModel(t, c, "assistant", assistantwire.ModelBinding{Provider: "launcher.screening"})
	check(kb.PurposeMeetingRoom, "launcher.screening", yes, "")
	setModel(t, c, "agent.new", assistantwire.ModelBinding{Provider: "launcher.claude-desktop"})
	check(PurposeAgent, "launcher.claude", unknown, "desktop_fallback_unknown")
	h.devices[1].ClaudeVersion = "2.1.0"
	check(PurposeAgent, "launcher.claude", yes, "desktop_fallback")
	// A known unsupported approval mode blocks a reset even when the launcher can start.
	setModel(t, c, PurposeAgent, assistantwire.ModelBinding{Provider: "launcher.claude", PermissionMode: proto.ModePlan})
	check(PurposeAgent, "launcher.claude", no, "permission_mode_unsupported")
	putInheritanceSetting(t, st, ModelRecordKey(PurposeSupervise), ModelRecord{
		Revision: 4, Binding: assistantwire.ModelBinding{Model: "claude-supervision"},
		Role: &supervisionRole{DisplayName: "Supervision", Speed: "fast", Fallbacks: []TierCandidate{{Launcher: "claude"}}},
	})
	check(PurposeSupervise, "launcher.screening", yes, "supervision_defaults")
	if len(h.calls) != 0 {
		t.Fatalf("reset previews made node calls: %v", h.calls)
	}
}

func TestModelInheritanceRevisionTracksSettingsAndMembership(t *testing.T) {
	c, h, st := newInheritanceTestHost(t)
	before := inheritanceTestCatalog(t, h, "en")
	for _, lang := range []i18n.Lang{"zh-Hans", "ja"} {
		translated := inheritanceTestCatalog(t, h, string(lang))
		room := inheritanceTestRow(t, translated, kb.PurposeMeetingRoom)
		if translated.OverridesRevision != before.OverridesRevision || room.Inheritance.Reset.Reason != Mc(lang, "reset_meeting_guest_isolation_required") ||
			room.Inheritance.Reset.Reason == inheritanceTestRow(t, before, kb.PurposeMeetingRoom).Inheritance.Reset.Reason {
			t.Fatalf("%s changed the revision or lost localization: %+v", lang, room.Inheritance)
		}
	}
	if err := st.AddModelCall(t.Context(), time.Now(), db.ModelCall{Purpose: PurposeTranslate, InputTokens: 10}); err != nil {
		t.Fatal(err)
	}
	h.voice[0].Error = "Temporary failure"
	h.devices[0].Online = false
	after := inheritanceTestCatalog(t, h, "en")
	if after.OverridesRevision != before.OverridesRevision || inheritanceTestRow(t, after, PurposeTranslate).Usage == nil ||
		inheritanceTestRow(t, after, "plugin.fixture-voice").Status != "Temporary failure" {
		t.Fatal("usage or health affected the revision")
	}
	// A change to an inherited provider default changes the token without saving a purpose row.
	providers := c.StoredLaunchers(t.Context())
	providers[0].HaikuModel = "claude-haiku-updated"
	if err := c.PutSetting(t.Context(), LaunchersManagedKey, providers); err != nil {
		t.Fatal(err)
	}
	after = inheritanceTestCatalog(t, h, "en")
	if after.OverridesRevision == before.OverridesRevision || inheritanceTestRow(t, after, PurposeTranslate).Inheritance.Reset.EffectiveResolved.Model != "claude-haiku-updated" {
		t.Fatal("revision missed a change to the translation default")
	}
	previous := after.OverridesRevision
	record, err := c.ModelRecord(t.Context(), PurposeSupervise)
	if err != nil {
		t.Fatal(err)
	}
	record.Revision++
	record.Role.Prompt = "Updated role wording"
	putInheritanceSetting(t, st, ModelRecordKey(PurposeSupervise), record)
	after = inheritanceTestCatalog(t, h, "en")
	if after.OverridesRevision == previous || !reflect.DeepEqual(after.Counts, before.Counts) {
		t.Fatal("role metadata should change its record revision without adding an override")
	}
	previous = after.OverridesRevision
	h.voice = h.voice[:1]
	after = inheritanceTestCatalog(t, h, "en")
	if after.OverridesRevision == previous || !reflect.DeepEqual(after.Counts, before.Counts) {
		t.Fatal("revision missed a catalog membership change")
	}
	previous = after.OverridesRevision
	h.manager = "other-manager"
	if inheritanceTestCatalog(t, h, "en").OverridesRevision == previous {
		t.Fatal("different Managers published the same opaque revision")
	}
}

func TestModelInheritanceResetUsesSavedRoutedCredential(t *testing.T) {
	c, h, st := newInheritanceTestHost(t)
	stored := c.StoredLaunchers(t.Context())
	sealed := stored[0].KeySealed
	stored[0].KeySealed, stored[0].ViaMachine = "", "inbox"
	if err := c.PutSetting(t.Context(), LaunchersManagedKey, stored); err != nil {
		t.Fatal(err)
	}
	putInheritanceSetting(t, st, LaunchersMachineKeysKey, []MachineKey{{Launcher: "screening", Machine: "inbox", KeySealed: sealed}})
	row := inheritanceTestRow(t, inheritanceTestCatalog(t, h, "en"), PurposeTranslate)
	reset := row.Inheritance.Reset
	if reset == nil || reset.Compatible != assistantwire.ModelResetCompatibilityTrue || reset.EffectiveResolved.Model != "claude-haiku-custom" || len(h.calls) != 0 {
		t.Fatalf("routed reset must use saved configuration: %+v, node calls: %v", reset, h.calls)
	}
}

func TestModelInheritanceDetailUsesTheCatalogBaseline(t *testing.T) {
	c, h, _ := newInheritanceTestHost(t)
	providers := c.StoredLaunchers(t.Context())
	providers[0].KeySealed = "corrupted-fixture-value"
	if err := c.PutSetting(t.Context(), LaunchersManagedKey, providers); err != nil {
		t.Fatal(err)
	}
	catalog := inheritanceTestCatalog(t, h, "en")
	reset := inheritanceTestRow(t, catalog, PurposeTranslate).Inheritance.Reset
	var detail struct{ Purpose ModelPurpose }
	if err := json.Unmarshal(inheritanceTestGet(t, h, "en", "/purposes/translate"), &detail); err != nil {
		t.Fatal(err)
	}
	if reset == nil || reset.EffectiveResolved.Model != "claude-haiku-custom" || !reflect.DeepEqual(detail.Purpose.Inheritance.Reset, reset) {
		t.Fatalf("detail preview = %+v, catalog preview = %+v", detail.Purpose.Inheritance.Reset, reset)
	}
}

func TestModelInheritanceSharedCatalogFixture(t *testing.T) {
	_, h, _ := newInheritanceTestHost(t)
	data, err := os.ReadFile("../../../../spec/fixtures/model-inheritance/catalogs.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixtures struct {
		Legacy      json.RawMessage
		Inheritance json.RawMessage
		Detail      json.RawMessage
	}
	if err := json.Unmarshal(data, &fixtures); err != nil {
		t.Fatal(err)
	}
	// Compare the stable fields as JSON so null, omission and [] remain distinguishable.
	for _, tc := range []struct {
		path string
		want json.RawMessage
	}{
		{"", fixtures.Legacy},
		{"?view=inheritance", fixtures.Inheritance},
		{"/purposes/inbox.judge", fixtures.Detail},
	} {
		if got, want := modelCatalogFixtureValue(t, inheritanceTestGet(t, h, "en", tc.path)), modelCatalogFixtureValue(t, tc.want); !reflect.DeepEqual(got, want) {
			t.Errorf("%s does not match the shared fixture", tc.path)
		}
	}
}

func modelCatalogFixtureValue(t *testing.T, data []byte) map[string]any {
	t.Helper()
	var value map[string]any
	if err := json.Unmarshal(data, &value); err != nil {
		t.Fatal(err)
	}
	if _, ok := value["overrides_revision"]; ok {
		value["overrides_revision"] = "fixture-revision"
	}
	normalizePurpose := func(row map[string]any) {
		for _, key := range []string{"status", "limit", "circuit", "usage", "api_warning", "effective_resolved", "effective_permission", "inherited_from", "description", "candidates", "provider_incompatible"} {
			delete(row, key)
		}
	}
	if rows, ok := value["purposes"].([]any); ok {
		for _, row := range rows {
			normalizePurpose(row.(map[string]any))
		}
	} else {
		normalizePurpose(value["purpose"].(map[string]any))
	}
	for _, raw := range value["providers"].([]any) {
		row := raw.(map[string]any)
		delete(row, "status")
		delete(row, "model_sync")
	}
	return value
}
