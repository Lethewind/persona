package models

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

func triageWriteRequest(host *serviceHost, method, path, body string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	host.ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader(body)))
	return w
}

func requireTriageWriteRefusal(t *testing.T, res *httptest.ResponseRecorder, status int) {
	t.Helper()
	if res.Code != status {
		t.Fatalf("triage write = %d, want %d: %s", res.Code, status, res.Body)
	}
	if status == http.StatusUnprocessableEntity {
		var reason struct {
			Code    string
			Plugins []string
		}
		if err := json.Unmarshal(res.Body.Bytes(), &reason); err != nil || reason.Code != "triage_model_in_use" ||
			!slices.Equal(reason.Plugins, []string{"Screening plugin"}) {
			t.Fatalf("triage refusal = %s, %v", res.Body, err)
		}
	}
}

func TestBackgroundWriteProtectsEffectiveTriage(t *testing.T) {
	s, host, st := modelServiceL3(t)
	s.host = &needTriageHostL3{serviceHost: host, names: []string{"Screening plugin"}}
	dependencies := s.host.(*needTriageHostL3)
	host.hello.Models.AI = ai.Config{API: "responses", BaseURL: "https://unkeyed.example.invalid", Model: "unkeyed"}
	putLaunchers(t, s, apiProviderL3(t, s, "screening", "responses"))
	const provider = "launcher.screening"
	setModel(t, s, "kb", assistantwire.ModelBinding{Provider: provider, Model: "kb-model", Effort: "high"})
	const brokenKB = `{"revision":1,"provider":"legacy.ai"}`
	const kbPath = "/api/v1/model-config/purposes/kb"
	const triagePath = "/api/v1/model-config/purposes/inbox.triage"
	before, puts := profileStoreSnapshot(st)
	requireTriageWriteRefusal(t, triageWriteRequest(host, http.MethodPatch, kbPath, brokenKB), http.StatusUnprocessableEntity)
	requireTriageWriteRefusal(t, triageWriteRequest(host, http.MethodPatch, triagePath,
		`{"revision":0,"provider":"legacy.ai"}`), http.StatusUnprocessableEntity)
	dependencies.err = errors.New("plugin inventory unavailable")
	requireTriageWriteRefusal(t, triageWriteRequest(host, http.MethodPut, kbPath, brokenKB), http.StatusServiceUnavailable)
	requireProfileStoreUnchanged(t, st, before, puts)

	// An explicit screening binding uses the connection's default, even while KB chooses the same provider.
	if res := triageWriteRequest(host, http.MethodPatch, triagePath, `{"revision":0,"provider":"launcher.screening"}`); res.Code != http.StatusOK {
		t.Fatalf("pin working screening connection: %d %s", res.Code, res.Body)
	}
	beforeCall, err := s.ResolveModel(t.Context(), "inbox.triage")
	if err != nil || beforeCall.Model != "" || beforeCall.Effort != "off" {
		t.Fatalf("independent triage inherited KB fields: %+v, %v", beforeCall, err)
	}
	if res := triageWriteRequest(host, http.MethodPatch, kbPath, brokenKB); res.Code != http.StatusOK {
		t.Fatalf("an independent screening binding did not protect the KB edit: %d %s", res.Code, res.Body)
	}
	after, err := s.ResolveModel(t.Context(), "inbox.triage")
	if err != nil || after != beforeCall {
		t.Fatalf("independent screening changed: %+v to %+v, %v", beforeCall, after, err)
	}
	usable, err := s.purposeModelUsability(t.Context(), assistantwire.ModelsUsableParams{Purpose: "inbox.triage"})
	if err != nil || !usable.Usable || usable.Model != "screening-model" {
		t.Fatalf("models.usable returned %+v, %v", usable, err)
	}
	requireTriageWriteRefusal(t, triageWriteRequest(host, http.MethodPatch, triagePath,
		`{"revision":1,"provider":null}`), http.StatusServiceUnavailable)

	// An independently saved but already unavailable connection also leaves this KB repair outside the guard.
	setModel(t, s, "inbox.triage", assistantwire.ModelBinding{Provider: "legacy.ai"})
	if res := triageWriteRequest(host, http.MethodPatch, kbPath, `{"revision":2,"provider":"launcher.screening"}`); res.Code != http.StatusOK {
		t.Fatalf("unrelated KB repair depended on the plugin inventory: %d %s", res.Code, res.Body)
	}
}

func TestTriageWriteRechecksCurrentConnection(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(StoredLauncher) []StoredLauncher
	}{
		{name: "deleted", change: func(StoredLauncher) []StoredLauncher { return nil }},
		{name: "key removed", change: func(l StoredLauncher) []StoredLauncher {
			l.KeySealed = ""
			return []StoredLauncher{l}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, host, st := modelServiceL3(t)
			s.host = &needTriageHostL3{serviceHost: host, names: []string{"Screening plugin"}}
			launcher := apiProviderL3(t, s, "screening", "responses")
			putLaunchers(t, s, launcher)
			setModel(t, s, "inbox.triage", assistantwire.ModelBinding{Provider: "launcher.screening"})
			if got := s.StoredLaunchers(t.Context()); len(got) != 1 {
				t.Fatalf("warm managed snapshot = %+v, want one connection", got)
			}
			// Simulate another writer changing the connection after this component's cache is warm.
			if err := st.PutSetting(t.Context(), LaunchersManagedKey, tc.change(launcher)); err != nil {
				t.Fatal(err)
			}
			body := fmt.Sprintf(`{"revision":%d,"model":"another-model"}`, modelRecordOf(t, s, "inbox.triage").Revision)
			res := triageWriteRequest(host, http.MethodPatch, "/api/v1/model-config/purposes/inbox.triage", body)
			requireTriageWriteRefusal(t, res, http.StatusUnprocessableEntity)
		})
	}
}

func TestProfileLauncherOverlayChecksTriageOnTheSameProvider(t *testing.T) {
	s, host, st := modelServiceL3(t)
	s.host = &needTriageHostL3{serviceHost: host, names: []string{"Screening plugin"}}
	launcher := apiProviderL3(t, s, "screening", "chat")
	launcher.Model, launcher.HaikuModel = "haiku", "available-model"
	putLaunchers(t, s, launcher)
	setModel(t, s, "kb", assistantwire.ModelBinding{Provider: "launcher.screening"})
	storeProfiles(t, st, ModelProfile{ID: "without-alias", Name: "Without alias",
		Launchers: map[string]LauncherModels{"screening": {HaikuModel: ProfileValue("")}},
	})
	before, puts := profileStoreSnapshot(st)
	res := triageWriteRequest(host, http.MethodPost, "/api/v1/model-profiles/without-alias/apply", "")
	requireTriageWriteRefusal(t, res, http.StatusUnprocessableEntity)
	requireProfileStoreUnchanged(t, st, before, puts)
}

func TestProfileApplyAndRollbackProtectEffectiveTriage(t *testing.T) {
	s, host, st := modelServiceL3(t)
	dependencies := &needTriageHostL3{serviceHost: host, names: []string{"Screening plugin"}}
	s.host = dependencies
	host.hello.Models.AI = ai.Config{API: "responses", BaseURL: "https://unkeyed.example.invalid", Model: "unkeyed"}
	putLaunchers(t, s, apiProviderL3(t, s, "screening", "responses"))
	working := assistantwire.ModelBinding{Provider: "launcher.screening"}
	unusable := assistantwire.ModelBinding{Provider: "legacy.ai"}
	setModel(t, s, "kb", unusable)
	storeProfiles(t, st,
		ModelProfile{ID: "repair", Name: "Repair", Purposes: map[string]assistantwire.ModelBinding{"kb": working}},
		ModelProfile{ID: "break", Name: "Break", Purposes: map[string]assistantwire.ModelBinding{"kb": unusable}},
		ModelProfile{ID: "standalone", Name: "Standalone", Purposes: map[string]assistantwire.ModelBinding{"kb": unusable, "inbox.triage": working}},
	)
	post := func(path string) *httptest.ResponseRecorder {
		return triageWriteRequest(host, http.MethodPost, "/api/v1/model-profiles/"+path, "")
	}
	if res := post("repair/apply"); res.Code != http.StatusOK {
		t.Fatalf("working profile: %d %s", res.Code, res.Body)
	}
	before, puts := profileStoreSnapshot(st)
	for _, path := range []string{"break/apply", "rollback"} {
		requireTriageWriteRefusal(t, post(path), http.StatusUnprocessableEntity)
	}
	dependencies.err = errors.New("plugin inventory unavailable")
	for _, path := range []string{"break/apply", "rollback"} {
		requireTriageWriteRefusal(t, post(path), http.StatusServiceUnavailable)
	}
	requireProfileStoreUnchanged(t, st, before, puts)
	if res := post("standalone/apply"); res.Code != http.StatusOK {
		t.Fatalf("final overlay with independent working triage: %d %s", res.Code, res.Body)
	}
}
