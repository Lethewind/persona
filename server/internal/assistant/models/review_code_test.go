package models

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/secretkey"
)

type reviewCodeHost struct {
	Host
	base     *platformtest.FakeBase
	mux      *http.ServeMux
	settings SettingsView
	onCall   func(ctx context.Context, device, method string, params, out any) error
}

// PhysicalDeviceLayer is absent from this lightweight test host.
func (reviewCodeHost) PhysicalDeviceLayer() DeviceLayer { return nil }

func newReviewCodeComponent(t *testing.T) (*Component, *reviewCodeHost) {
	t.Helper()
	h := &reviewCodeHost{
		base:     platformtest.NewBase(t),
		mux:      http.NewServeMux(),
		settings: NewSettingsView("server", "conv-main", "server", "claude", "", nil, false),
	}
	h.base.SetHello(assistantwire.Hello{Locale: string(i18n.En)})
	h.base.SetDevices(assistantwire.Device{ID: "server", Name: "Server", Online: true})
	c := New(h)
	c.SetModelsSecret(secretkey.New(filepath.Join(t.TempDir(), "key"))) // as the manager sets it: reading providers can open keys
	// Listing providers starts background catalog reads that can write the key file: wait for them before the
	// temporary directory above is removed (cleanups run last-registered first), as newComponentOn does.
	liveComponents.add(c)
	t.Cleanup(func() {
		waitGatewayRefreshes(c)
		liveComponents.remove(c)
	})
	c.discoveredAllowAll = true
	c.ModelConfigRoutes()
	return c, h
}

func (h *reviewCodeHost) Store() platform.Store                         { return h.base.Store() }
func (h *reviewCodeHost) Lang(ctx context.Context) i18n.Lang            { return h.base.Lang(ctx) }
func (h *reviewCodeHost) Location(ctx context.Context) *time.Location   { return h.base.Location(ctx) }
func (h *reviewCodeHost) Hello(ctx context.Context) assistantwire.Hello { return h.base.Hello(ctx) }
func (h *reviewCodeHost) DeviceList(ctx context.Context) []assistantwire.Device {
	return h.base.DeviceList(ctx)
}
func (h *reviewCodeHost) Device(ctx context.Context, id string) (assistantwire.Device, bool) {
	return h.base.Device(ctx, id)
}
func (h *reviewCodeHost) Call(ctx context.Context, device, method string, params, out any) error {
	if h.onCall != nil {
		return h.onCall(ctx, device, method, params, out)
	}
	return h.base.Call(ctx, device, method, params, out)
}
func (h *reviewCodeHost) AppCall(ctx context.Context, app, method string, params, out any) error {
	return h.base.AppCall(ctx, app, method, params, out)
}
func (h *reviewCodeHost) Logf(format string, args ...any)            { h.base.Logf(format, args...) }
func (h *reviewCodeHost) Settings(context.Context) SettingsView      { return h.settings }
func (h *reviewCodeHost) Handle(pattern string, fn http.HandlerFunc) { h.mux.HandleFunc(pattern, fn) }
func (h *reviewCodeHost) Standalone() bool                           { return false }
func (h *reviewCodeHost) WithRequestDeviceMemo(ctx context.Context) context.Context {
	return ctx
}
func (h *reviewCodeHost) WithoutRequestDeviceMemo(ctx context.Context) context.Context {
	return ctx
}

func (h *reviewCodeHost) do(method, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req = req.WithContext(i18n.With(req.Context(), i18n.En))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.mux.ServeHTTP(w, req)
	return w
}

func TestReviewCodePurposeRegistrationAndLocales(t *testing.T) {
	if slices.Contains(ModelCategoryIDs, PurposeReviewCode) {
		t.Fatalf("%s must not be in ModelCategoryIDs (profiles/defaults must not overwrite it)", PurposeReviewCode)
	}
	if !slices.Contains(ModelConfigIDs, PurposeReviewCode) {
		t.Fatalf("%s missing from ModelConfigIDs: %v", PurposeReviewCode, ModelConfigIDs)
	}
	var found *ModelPurpose
	for i := range ModelPurposes {
		if ModelPurposes[i].ID == PurposeReviewCode {
			found = &ModelPurposes[i]
			break
		}
	}
	if found == nil {
		t.Fatalf("%s not registered in ModelPurposes", PurposeReviewCode)
	}
	if found.Parent != "" || found.Group != "group_agents" || found.Kind != "launcher" || len(found.Uses) == 0 {
		t.Fatalf("unexpected purpose definition: %+v", *found)
	}
	if got := found.LaunchForm(); got != "engine" {
		t.Fatalf("LaunchForm() = %q, want engine", got)
	}
	if OwnModelRecord(PurposeReviewCode) {
		t.Fatalf("%s must not be in OwnModelRecord (it has no parent category)", PurposeReviewCode)
	}
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		loc := found.Localized(lang)
		if loc.Name == "" || strings.Contains(loc.Name, "name_review_code") {
			t.Errorf("%s: missing name_review_code: %q", lang, loc.Name)
		}
		if loc.Description == "" || strings.Contains(loc.Description, "desc_review_code") {
			t.Errorf("%s: missing desc_review_code: %q", lang, loc.Description)
		}
		if len(loc.Uses) == 0 || loc.Uses[0].Name == "" || strings.Contains(loc.Uses[0].Name, "use_review_code") {
			t.Errorf("%s: missing use_review_code: %+v", lang, loc.Uses)
		}
		if msg := Mc(lang, "err_permission_mode_review_code"); msg == "" || strings.Contains(msg, "err_permission_mode_review_code") {
			t.Errorf("%s: missing err_permission_mode_review_code: %q", lang, msg)
		}
	}
}

func TestReviewCodeEmptyBaselineAndPrecedence(t *testing.T) {
	c, h := newReviewCodeComponent(t)
	ctx := t.Context()
	c.models.Zshrc = map[string][]proto.Launcher{
		"server": {
			{Name: "codex", Agent: "codex", Source: "zshrc"},
		},
	}

	// Default: opt-in empty binding; status stays ModelUnverified (never "incompatible"), resolved/permission stay nil.
	providers := c.ModelProviders(ctx)
	p, err := c.ModelPurpose(ctx, PurposeReviewCode, providers)
	if err != nil {
		t.Fatal(err)
	}
	if p.MachineID != "" || p.Launch != "engine" {
		t.Fatalf("cross-machine engine purpose wrong: machine=%q launch=%q", p.MachineID, p.Launch)
	}
	if p.Effective != (assistantwire.ModelBinding{}) || p.Override != (assistantwire.ModelBinding{}) {
		t.Fatalf("empty review.code had non-empty binding: effective=%+v override=%+v", p.Effective, p.Override)
	}
	if p.Status != ModelUnverified {
		t.Fatalf("empty review.code status = %q, want %q", p.Status, ModelUnverified)
	}
	if p.EffectiveResolved != nil || p.EffectivePermission != nil {
		t.Fatalf("empty review.code resolved/permission should be nil: resolved=%+v perm=%+v", p.EffectiveResolved, p.EffectivePermission)
	}
	if slices.Contains(p.Fields, "permission_mode") {
		t.Fatalf("review.code must not expose permission_mode: %v", p.Fields)
	}
	if p.InheritedFrom != "" {
		t.Fatalf("empty review.code inherited_from = %q, want empty", p.InheritedFrom)
	}

	// Fallback to manager.json agents.review when configured.
	h.base.SetHello(assistantwire.Hello{
		Locale: string(i18n.En),
		Agents: assistantwire.AgentsConfig{
			Review: assistantwire.ReviewConfig{Launcher: "codex", Model: "gpt-5", Effort: "high"},
		},
	})
	p, err = c.ModelPurpose(ctx, PurposeReviewCode, c.ModelProviders(ctx))
	if err != nil {
		t.Fatal(err)
	}
	wantHub := assistantwire.ModelBinding{Provider: "launcher.codex", Model: "gpt-5", Effort: "high"}
	if p.Effective != wantHub {
		t.Fatalf("agents.review fallback = %+v, want %+v", p.Effective, wantHub)
	}
	if p.InheritedFrom != Mc(i18n.En, "source_hub_config") {
		t.Fatalf("agents.review source = %q, want %q", p.InheritedFrom, Mc(i18n.En, "source_hub_config"))
	}
	if p.EffectivePermission != nil {
		t.Fatalf("configured review.code must still have nil EffectivePermission: %+v", p.EffectivePermission)
	}

	// Explicit model_config.review.code override beats manager.json agents.review.
	if err := c.SaveModelRecord(ctx, PurposeReviewCode, 0, assistantwire.ModelBinding{
		Provider: "launcher.claude", Model: "claude-opus-5-5", Effort: "medium",
	}); err != nil {
		t.Fatal(err)
	}
	got, err := c.ResolveModel(ctx, PurposeReviewCode)
	if err != nil {
		t.Fatal(err)
	}
	wantOverride := assistantwire.ModelBinding{Provider: "launcher.claude", Model: "claude-opus-5-5", Effort: "medium"}
	if got != wantOverride {
		t.Fatalf("override binding = %+v, want %+v", got, wantOverride)
	}
}

func TestReviewCodeReadonlyProviderCompatibilityAndPermissionRefusal(t *testing.T) {
	c, h := newReviewCodeComponent(t)
	ctx := t.Context()
	c.models.Zshrc = map[string][]proto.Launcher{
		"server": {
			{Name: "codex", Agent: "codex", Source: "zshrc"},
			{Name: "agy-comp", Agent: "agy", Source: "agy", BuiltinCompanion: true, Assistant: true},
			{Name: "agy-term", Agent: "agy", Source: "path"},
			{Name: "traex", Agent: "traex", Source: "zshrc"},
			{Name: "omp", Agent: "omp", Source: "zshrc"},
			{Name: "pi", Agent: "pi", Source: "zshrc"},
			{Name: "cursor", Agent: "cursor", Source: "zshrc"},
			{Name: "other-rt", Agent: "paseo", Source: "paseo"},
		},
	}
	stored := []StoredLauncher{
		{ManagedLauncher: proto.ManagedLauncher{Kind: "api", API: "messages", Name: "managed-msg", BaseURL: "https://api.example.invalid", Model: "claude-opus-5-5"}},
		{ManagedLauncher: proto.ManagedLauncher{Kind: "api", API: "responses", Name: "managed-resp", BaseURL: "https://api.example.invalid", Model: "gpt-5"}},
		{ManagedLauncher: proto.ManagedLauncher{Kind: "launcher", Name: "managed-claude", Agent: "claude"}},
	}
	if err := h.Store().PutSetting(ctx, LaunchersManagedKey, stored); err != nil {
		t.Fatal(err)
	}
	providers := c.ModelProviders(ctx)
	providers = append(providers,
		ModelProvider{ID: "launcher.claude-desktop", Name: "Claude desktop", Kind: "launcher", Source: proto.SourceClaudeDesktop, Agent: "claude"},
		ModelProvider{ID: "launcher.codex-app", Name: "Codex app", Kind: "launcher", Source: proto.SourceCodexApp, Agent: "codex"},
	)

	p, err := c.ModelPurpose(ctx, PurposeReviewCode, providers)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"launcher.claude", "launcher.codex", "launcher.agy-comp", "launcher.managed-msg", "launcher.managed-claude"} {
		if !slices.Contains(p.ProviderIDs, want) {
			t.Errorf("expected read-only provider %s to be offered, got %v", want, p.ProviderIDs)
		}
	}
	for _, forbid := range []string{
		"launcher.traex", "launcher.omp", "launcher.pi", "launcher.cursor",
		"launcher.agy-term", "launcher.other-rt", "launcher.managed-resp",
		"launcher.claude-desktop", "launcher.codex-app",
	} {
		if slices.Contains(p.ProviderIDs, forbid) {
			t.Errorf("non-readonly provider %s must not be offered for review.code: %v", forbid, p.ProviderIDs)
		}
	}

	// HTTP PATCH refuses permission_mode and non-readonly providers; allows valid provider and reset to null.
	w := h.do(http.MethodPatch, "/api/v1/model-config/purposes/review.code", `{"revision":0,"permission_mode":"plan"}`)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), Mc(i18n.Default, "err_permission_mode_review_code")) && !strings.Contains(w.Body.String(), "read-only") {
		t.Fatalf("permission_mode patch: %d %s", w.Code, w.Body.String())
	}
	w = h.do(http.MethodPatch, "/api/v1/model-config/purposes/review.code", `{"revision":0,"provider":"launcher.omp"}`)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("non-readonly provider patch: %d %s", w.Code, w.Body.String())
	}
	w = h.do(http.MethodPatch, "/api/v1/model-config/purposes/review.code", `{"revision":0,"provider":"launcher.codex"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("valid codex patch: %d %s", w.Code, w.Body.String())
	}
	var resp struct {
		Purpose ModelPurpose `json:"purpose"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Purpose.Effective.Provider != "launcher.codex" || resp.Purpose.Revision != 1 {
		t.Fatalf("saved review.code = %+v", resp.Purpose)
	}
	// Clearing back to null succeeds and returns empty opt-in state.
	w = h.do(http.MethodPatch, "/api/v1/model-config/purposes/review.code", `{"revision":1,"provider":null}`)
	if w.Code != http.StatusOK {
		t.Fatalf("clear review.code: %d %s", w.Code, w.Body.String())
	}
	var cleared struct {
		Purpose ModelPurpose `json:"purpose"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &cleared); err != nil {
		t.Fatal(err)
	}
	if cleared.Purpose.Effective != (assistantwire.ModelBinding{}) || cleared.Purpose.Status != ModelUnverified || cleared.Purpose.EffectiveResolved != nil {
		t.Fatalf("cleared review.code = %+v", cleared.Purpose)
	}
}

func TestReviewCodeEdgeCasesAndModelCheckGuards(t *testing.T) {
	t.Run("agents.review pointing to nonexistent or incompatible launcher degrades without panic", func(t *testing.T) {
		c, h := newReviewCodeComponent(t)
		ctx := t.Context()
		c.models.Zshrc = map[string][]proto.Launcher{
			"server": {
				{Name: "codex", Agent: "codex", Source: "zshrc"},
				{Name: "omp", Agent: "omp", Source: "zshrc"},
			},
		}
		for _, bad := range []string{"missing-launcher", "omp"} {
			h.base.SetHello(assistantwire.Hello{
				Locale: string(i18n.En),
				Agents: assistantwire.AgentsConfig{
					Review: assistantwire.ReviewConfig{Launcher: bad, Model: "some-model"},
				},
			})
			p, err := c.ModelPurpose(ctx, PurposeReviewCode, c.ModelProviders(ctx))
			if err != nil {
				t.Fatalf("%s: unexpected error: %v", bad, err)
			}
			if p.Status != Mc(i18n.En, "status_provider_incompatible") {
				t.Errorf("%s: Status = %q, want %q", bad, p.Status, Mc(i18n.En, "status_provider_incompatible"))
			}
			if p.Effective.Provider != "launcher."+bad {
				t.Errorf("%s: effective = %+v", bad, p.Effective)
			}
			w := h.do(http.MethodGet, "/api/v1/model-config/purposes/review.code", "")
			if w.Code != http.StatusOK {
				t.Fatalf("%s: GET status = %d %s", bad, w.Code, w.Body.String())
			}
		}
	})

	t.Run("PermissionModes without plan and non-companion agy are refused", func(t *testing.T) {
		c, h := newReviewCodeComponent(t)
		ctx := t.Context()
		// Machine has only a third-party runtime paseo-agy (Assistant=true, BuiltinCompanion=false) and a no-plan codex.
		c.models.Zshrc = map[string][]proto.Launcher{
			"server": {
				{Name: "codex-no-plan", Agent: "codex", Source: "zshrc", PermissionModes: proto.PermissionModeSetOf("default", "bypassPermissions")},
				{Name: "paseo-agy", Agent: "agy", Source: "paseo", Assistant: true},
				{Name: "agy-no-plan", Agent: "agy", Source: proto.HostAgy, BuiltinCompanion: true, PermissionModes: proto.PermissionModeSetOf("default")},
			},
		}
		stored := []StoredLauncher{
			{ManagedLauncher: proto.ManagedLauncher{Kind: "launcher", Name: "managed-agy", Agent: "agy"}},
		}
		if err := h.Store().PutSetting(ctx, LaunchersManagedKey, stored); err != nil {
			t.Fatal(err)
		}
		providers := c.ModelProviders(ctx)
		p, err := c.ModelPurpose(ctx, PurposeReviewCode, providers)
		if err != nil {
			t.Fatal(err)
		}
		for _, forbid := range []string{"launcher.codex-no-plan", "launcher.paseo-agy", "launcher.agy-no-plan"} {
			if slices.Contains(p.ProviderIDs, forbid) {
				t.Errorf("%s must be refused for review.code: %v", forbid, p.ProviderIDs)
			}
		}
		// Managed agy on a machine with ONLY paseo-agy (no real companion) must be refused.
		c.models.Zshrc["server"] = []proto.Launcher{
			{Name: "paseo-agy", Agent: "agy", Source: "paseo", Assistant: true},
		}
		p, err = c.ModelPurpose(ctx, PurposeReviewCode, c.ModelProviders(ctx))
		if err != nil {
			t.Fatal(err)
		}
		if slices.Contains(p.ProviderIDs, "launcher.managed-agy") {
			t.Fatalf("managed-agy must not be offered when only third-party paseo-agy exists: %v", p.ProviderIDs)
		}
		// ModelLauncherCompatible also enforces PermissionModes and refuses non-companion agy.
		noPlan := assistantwire.ConfiguredLauncher{Launcher: proto.Launcher{
			Name: "codex-no-plan", Agent: "codex", Source: "zshrc",
			PermissionModes: proto.PermissionModeSetOf("default"),
		}}
		if c.ModelLauncherCompatible(p, noPlan, stored) {
			t.Fatalf("ModelLauncherCompatible must refuse launcher omitting ModePlan")
		}
		paseoAgy := assistantwire.ConfiguredLauncher{Launcher: proto.Launcher{
			Name: "paseo-agy", Agent: "agy", Source: "paseo", Assistant: true,
		}}
		if c.ModelLauncherCompatible(p, paseoAgy, stored) {
			t.Fatalf("ModelLauncherCompatible must refuse non-companion third-party agy")
		}
		// Once a genuine companion exists, managed-agy becomes offered.
		c.models.Zshrc["server"] = []proto.Launcher{
			{Name: "agy", Agent: "agy", Source: proto.HostAgy, BuiltinCompanion: true, Assistant: true},
		}
		p, err = c.ModelPurpose(ctx, PurposeReviewCode, c.ModelProviders(ctx))
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(p.ProviderIDs, "launcher.managed-agy") {
			t.Fatalf("managed-agy should be offered when genuine companion exists: %v", p.ProviderIDs)
		}
	})

	t.Run("custom shell alias returning agy via DeviceLaunchersModelCheck without companion is refused", func(t *testing.T) {
		c, h := newReviewCodeComponent(t)
		c.models.Zshrc = map[string][]proto.Launcher{
			"server": {
				{Name: "my-alias", Source: "zshrc"},
			},
		}
		h.onCall = func(_ context.Context, _ string, method string, _ any, out any) error {
			if method == assistantwire.DeviceLaunchersModelCheck {
				raw, _ := json.Marshal(map[string]any{"agent": "agy"})
				return json.Unmarshal(raw, out)
			}
			return nil
		}
		w := h.do(http.MethodPatch, "/api/v1/model-config/purposes/review.code", `{"revision":0,"provider":"launcher.my-alias","model":"gemini-2.5"}`)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 for non-companion agy shell alias via model check, got %d %s", w.Code, w.Body.String())
		}
	})

	t.Run("HTTP PATCH override over agents.review and null clear falls back to agents.review", func(t *testing.T) {
		c, h := newReviewCodeComponent(t)
		c.models.Zshrc = map[string][]proto.Launcher{
			"server": {
				{Name: "codex", Agent: "codex", Source: "zshrc"},
			},
		}
		h.base.SetHello(assistantwire.Hello{
			Locale: string(i18n.En),
			Agents: assistantwire.AgentsConfig{
				Review: assistantwire.ReviewConfig{Launcher: "codex", Model: "gpt-5", Effort: "high"},
			},
		})
		// Override with launcher.claude.
		w := h.do(http.MethodPatch, "/api/v1/model-config/purposes/review.code", `{"revision":0,"provider":"launcher.claude"}`)
		if w.Code != http.StatusOK {
			t.Fatalf("override patch: %d %s", w.Code, w.Body.String())
		}
		var saved struct {
			Purpose ModelPurpose `json:"purpose"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &saved); err != nil {
			t.Fatal(err)
		}
		if saved.Purpose.Effective.Provider != "launcher.claude" || saved.Purpose.Override.Provider != "launcher.claude" {
			t.Fatalf("override saved = %+v", saved.Purpose)
		}
		// Clear provider back to null -> falls back to manager.json agents.review (codex / gpt-5 / high).
		w = h.do(http.MethodPatch, "/api/v1/model-config/purposes/review.code", `{"revision":1,"provider":null}`)
		if w.Code != http.StatusOK {
			t.Fatalf("clear patch: %d %s", w.Code, w.Body.String())
		}
		var cleared struct {
			Purpose ModelPurpose `json:"purpose"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &cleared); err != nil {
			t.Fatal(err)
		}
		wantHub := assistantwire.ModelBinding{Provider: "launcher.codex", Model: "gpt-5", Effort: "high"}
		if cleared.Purpose.Effective != wantHub || cleared.Purpose.Override != (assistantwire.ModelBinding{}) {
			t.Fatalf("cleared fallback = effective:%+v override:%+v, want %+v", cleared.Purpose.Effective, cleared.Purpose.Override, wantHub)
		}
		if cleared.Purpose.InheritedFrom != Mc(i18n.En, "source_hub_config") {
			t.Fatalf("cleared inherited_from = %q, want %q", cleared.Purpose.InheritedFrom, Mc(i18n.En, "source_hub_config"))
		}
	})
}
