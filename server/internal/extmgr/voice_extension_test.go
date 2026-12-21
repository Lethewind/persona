package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/builtinext"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extension/host"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/moduleswitch"
)

// voiceTestStore is what the built-in voice extension's tests run on: the hub's store with the extensions' tables.
type voiceTestStore interface {
	Store
	extension.Store
}

// onVoiceStores runs f on the in-memory store, and on Postgres when PERSONA_TEST_DATABASE_URL is set
// (scripts/test/test-server.sh): the rows and the sealed key of the extensions ids, cleared before and after.
func onVoiceStores(t *testing.T, ids []string, f func(t *testing.T, store voiceTestStore)) {
	t.Run("memory", func(t *testing.T) { f(t, newExtensionStore()) })
	t.Run("postgres", func(t *testing.T) {
		url := os.Getenv("PERSONA_TEST_DATABASE_URL")
		if url == "" {
			t.Skip("PERSONA_TEST_DATABASE_URL not set (scripts/test/test-server.sh runs this on the hub machine)")
		}
		database, err := db.Open(context.Background(), url, db.ManagerSet)
		if err != nil {
			t.Fatal(err)
		}
		clear := func() {
			for _, id := range ids {
				if err := database.DeleteExtension(context.Background(), id); err != nil {
					t.Error(err)
				}
			}
		}
		clear()
		t.Cleanup(func() {
			clear()
			database.Close()
		})
		f(t, database)
	})
}

// voiceEntry is hub.json's entry of `personad voice`, as written before the built-in took it over.
func voiceEntry(id string) ExtensionConfig {
	return ExtensionConfig{ID: id, Name: "语音", Kind: "voice", Command: "personad", Args: []string{"voice"},
		Env: map[string]string{"VOICE_TEST_ENV": "from-hub-json"},
		Config: json.RawMessage(`{"providers":[{"id":"rt","name":"实时服务","url":"wss://rt.example.com/v1/live","models":["m1"],` +
			`"key_command":"printf hub-json-credential"}],"owner":"hub owner"}`)}
}

// needsVoiceModule is the voice extension its module provides, or skips the test in a build without the module
// (persona_without_voice, persona_core_only); TestNoVoiceWithoutItsModule covers that build.
func needsVoiceModule(t *testing.T) builtinext.Voice {
	t.Helper()
	v, ok := builtinext.VoiceExtension(moduleswitch.Set{})
	if !ok {
		t.Skip("the voice module is not in this build")
	}
	return v
}

// Without its module, or with it switched off in the `modules` setting the manager started with, there is no built-in
// voice extension: none is registered, a hub.json entry running `personad voice` stays hub.json's own (whose program
// this build does not have, or the host does not start), and no meeting transcription is the built-in one.
func TestNoVoiceWithoutItsModule(t *testing.T) {
	h := newTestManager(t)
	_, built := builtinext.VoiceExtension(moduleswitch.Set{})
	if built { // built in: switched off at run time, absent the same way
		h.SyncModules(moduleswitch.Off("voice"))
	}
	h.store = newExtensionStore()
	startTestExtensions(t, h, voiceEntry("talk"))
	if p := h.extensions.reg.Get(voiceExtensionID); p != nil {
		t.Fatalf("%+v", p.Record)
	}
	if p := h.extensions.reg.Get("talk"); p == nil || p.Record.Source == extension.SourceBuiltin {
		t.Fatalf("hub.json's entry: %+v", p)
	}
	row := capabilityExtensionAt(t, h, "talk")
	if row.Origin != "configured_extension" || !row.ReadOnly || (row.Provider.Module == "voice") != built {
		t.Fatalf("stopped configured voice lost its registration: %+v", row)
	}
	if h.extensions.voiceID != "" || takesOverVoice(h.modules(), voiceEntry("talk")) {
		t.Fatal("the built-in voice extension is named without its module")
	}
	if _, _, ok := h.extensions.transcriptionRef(""); ok {
		t.Fatal("the built-in transcription is there without the module")
	}
	if built { // the host does not start the switched-off module's program for hub.json's entry
		p := h.extensions.reg.Get("talk")
		if _, err := h.extensions.specOf(context.Background(), p, &hubExtension{}); err == nil || !strings.Contains(err.Error(), "voice") {
			t.Fatalf("hub.json's personad voice with voice switched off: %v, want it refused", err)
		}
	}
}

// The manager's HTTP surface treats an unavailable built-in voice extension as any other absent extension: its
// detail, settings, secret and proxy routes all return 404 instead of colliding with hub.json's separate entry.
func TestVoiceExtensionRoutesAre404WithoutItsModule(t *testing.T) {
	h := newTestManager(t)
	_, built := builtinext.VoiceExtension(moduleswitch.Set{})
	if built {
		h.SyncModules(moduleswitch.Off("voice"))
	}
	h.store = newExtensionStore()
	startTestExtensions(t, h, voiceEntry("talk"))
	requests := []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodGet, "/api/v1/extensions/voice/-/", ""},
		{http.MethodPut, "/api/v1/extensions/voice/-/enabled", `{"enabled":true}`},
		{http.MethodPut, "/api/v1/extensions/voice/-/config", `{"config":{"url":"wss://live.example.com/v1/live"}}`},
		{http.MethodPut, "/api/v1/extensions/voice/-/secrets/key", `{"value":"secret"}`},
		{http.MethodGet, "/api/v1/extensions/voice/echo", ""},
		{http.MethodGet, "/api/v1/plugins/voice/echo", ""},
	}
	for _, rq := range requests {
		t.Run(rq.method+" "+rq.path, func(t *testing.T) {
			if code, out := call(t, h.routes(), rq.method, rq.path, h.cfg.Token, rq.body); code != http.StatusNotFound {
				t.Fatalf("%s %s = %d %v, want 404", rq.method, rq.path, code, out)
			}
		})
	}
	code, out := call(t, h.routes(), http.MethodGet, "/api/v1/extensions", h.cfg.Token, "")
	if code != http.StatusOK {
		t.Fatalf("generic extension list = %d %v, want 200", code, out)
	}
	var voiceListed, talkListed bool
	items, ok := out["extensions"].([]any)
	if !ok {
		t.Fatalf("generic extension list payload = %v", out)
	}
	for _, item := range items {
		entry, _ := item.(map[string]any)
		switch entry["id"] {
		case voiceExtensionID:
			voiceListed = true
		case "talk":
			talkListed = true
		}
	}
	if voiceListed || !talkListed {
		t.Fatalf("generic extension list = %v: voice absent and separate hub.json entry retained", out["extensions"])
	}
}

func voiceHub(t *testing.T, store voiceTestStore, cfgs ...ExtensionConfig) *Manager {
	needsVoiceModule(t)
	h := newTestManager(t)
	h.store = store
	startTestExtensions(t, h, cfgs...)
	return h
}

// envOf is the environment the hub starts extension id with.
func envOf(t *testing.T, h *Manager, id string) map[string]string {
	t.Helper()
	p := h.extensions.reg.Get(id)
	s, err := h.extensions.spec(context.Background(), p, &hubExtension{id: id})
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, kv := range s.Env {
		k, v, _ := strings.Cut(kv, "=")
		out[k] = v
	}
	return out
}

func viewOf(h *Manager, id string) ExtensionView {
	return h.extensions.view(context.Background(), h.extensions.reg.Get(id))
}

func waitVoiceStatus(t *testing.T, h *Manager, id, status string) ExtensionView {
	t.Helper()
	var v ExtensionView
	waitLong(t, id+" "+status, func() bool {
		v = viewOf(h, id)
		return v.Status == status
	})
	return v
}

func secretSet(out map[string]any, name string) bool {
	secrets, _ := out["secrets"].([]any)
	for _, s := range secrets {
		if m := s.(map[string]any); m["name"] == name {
			return m["set"] == true
		}
	}
	return false
}

// The manifest is one an installed extension could have: it validates, its form is in the subset, the key is a
// secret, and what runs commands or reaches other machines is hub.json's only.
func TestVoiceManifest(t *testing.T) {
	v := needsVoiceModule(t)
	h := newTestManager(t)
	h.version = "1.2.3"
	m := voiceManifest(h, v, "voice", "")
	raw, _ := json.Marshal(m)
	parsed, err := extension.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Kind() != "voice" || parsed.Name != i18n.T(i18n.En, "hub-voice_extension.manifest_name") || !parsed.Permissions.FullHub() || !slices.Equal(parsed.Activation(), []string{extension.OnStartup}) {
		t.Fatalf("%+v", parsed)
	}
	if every := extension.EveryScope(); !slices.Contains(every, extension.ScopeAgentsRead) || !slices.Contains(every, extension.ScopeAgentsControl) {
		t.Fatalf("a relayed manager's token of every scope for the voice extension lacks its event socket or call report scopes: %v", every)
	}
	wantSecrets := append([]string{voiceSecretKey, voiceSTTSecretKey, voiceTTSSecretKey}, voiceAvatarSecrets...)
	if len(parsed.Secrets) != len(wantSecrets) {
		t.Fatalf("the keys are optional secrets: %+v", parsed.Secrets)
	}
	for i, name := range wantSecrets {
		if parsed.Secrets[i].Name != name || parsed.Secrets[i].Required {
			t.Fatalf("the keys are optional secrets: %+v", parsed.Secrets)
		}
	}
	schema, err := extension.ParseSchema(parsed.Configuration)
	if err != nil {
		t.Fatal(err)
	}
	for _, ok := range []string{`{}`, `{"url":"wss://live.example.com/v1/live","dialect":"codex","models":["gpt-live-1"],"input_rate":24000,"owner":"me"}`,
		`{"url":"ws://gateway.example.com:8080/v1/live"}`,
		`{"url":"http://127.0.0.1:11434/v1","dialect":"pipeline","stt_url":"http://127.0.0.1:8000/v1","stt_model":"Systran/faster-whisper-small","tts_url":"http://127.0.0.1:8880"}`,
		`{"url":"https://llm.example.com/v1/chat/completions","dialect":"pipeline","stt_url":"https://stt.example.com/v1/audio/transcriptions"}`,
		`{"tts_url":"https://tts.example.com","tts_model":"default","tts_default_voice":"af_heart","tts_sample_rate":24000,"tts_send_language":false}`,
		`{"stt_url":"http://127.0.0.1:8000/v1","stt_format":"deepseek","tts_url":"http://127.0.0.1:8880/v1/tools/tts","tts_format":"deepseek"}`,
		`{"tts_url":"http://127.0.0.1:8880/prefix/v1/audio/speech","tts_model":"org/model-v1","tts_sample_rate":8000,"tts_send_language":true}`,
		`{"tts_url":"http://[::1]:8880","tts_sample_rate":48000}`,
		`{"avatar_url":"https://avatar.example.com/launch","avatar_dialect":"generic","avatar_id":"anna","avatar_room_url":"wss://rooms.example.com","avatar_video":"720@25"}`,
		`{"avatar_video":"448x768@25"}`,
		`{"avatar_url":"http://127.0.0.1:8790/launch","avatar_room_url":"ws://127.0.0.1:7880"}`,
		`{"avatar_listen":true,"avatar_listen_models":["m1","custom/live-1.5"]}`, `{"avatar_listen":false,"avatar_listen_models":[]}`} {
		if err := schema.Check(json.RawMessage(ok)); err != nil {
			t.Errorf("%s: %v", ok, err)
		}
	}
	for _, bad := range []string{`{"url":"ftp://live.example.com"}`, `{"url":"wss://"}`, `{"url":"http://"}`, `{"dialect":"fake"}`, `{"input_rate":8000}`,
		`{"models":["has space"]}`, `{"key_command":"cat ~/.ssh/id_rsa"}`, `{"ssh":"elsewhere"}`, `{"key_file":"/etc/shadow"}`,
		`{"tools":true}`, `{"providers":[]}`, `{"key":"in the config"}`, `{"stt_key":"in the config"}`, `{"tts_key":"in the config"}`,
		`{"stt_url":"wss://stt.example.com"}`, `{"stt_url":"https://"}`, `{"stt_url":"https://user:pass@stt.example.com"}`,
		`{"stt_url":"https://stt.example.com?k=1"}`, `{"stt_model":"has space"}`,
		`{"tts_url":"wss://tts.example.com"}`, `{"tts_url":"https://"}`, `{"tts_url":"https://user:pass@tts.example.com"}`,
		`{"tts_url":"https://tts.example.com?k=1"}`, `{"tts_model":"has space"}`,
		`{"tts_default_voice":"has space"}`, `{"tts_sample_rate":7999}`, `{"tts_sample_rate":48001}`, `{"tts_send_language":"no"}`,
		`{"stt_format":"bogus"}`, `{"tts_format":"bogus"}`,
		`{"avatar_url":"wss://avatar.example.com"}`, `{"avatar_url":"https://user:pass@avatar.example.com"}`,
		`{"avatar_dialect":"acme"}`, `{"avatar_id":"has space"}`, `{"avatar_room_url":"https://rooms.example.com"}`,
		`{"avatar_video":"720p"}`, `{"avatar_video":"448x768"}`, `{"avatar_video":"448*768@25"}`, `{"avatar_key":"in the config"}`, `{"avatar_room_api_secret":"in the config"}`,
		`{"avatar_listen":"yes"}`, `{"avatar_listen_models":"m1"}`, `{"avatar_listen_models":["has space"]}`, `{"avatar_listen_models":["m1","m1"]}`} {
		if err := schema.Check(json.RawMessage(bad)); err == nil {
			t.Errorf("%s: taken", bad)
		}
	}
	ts := voiceTranslations()
	for _, l := range []i18n.Lang{i18n.ZhHans, i18n.Ja} {
		if got := ts.Secret(l, parsed.Secrets[1]); got.Title != i18n.T(l, "hub-voice_extension.manifest_stt_key_title") {
			t.Errorf("%s stt_key title = %q", l, got.Title)
		}
		if got := ts.Secret(l, parsed.Secrets[2]); got.Title != i18n.T(l, "hub-voice_extension.manifest_tts_key_title") {
			t.Errorf("%s tts_key title = %q", l, got.Title)
		}
		for i, name := range voiceAvatarSecrets {
			if got := ts.Secret(l, parsed.Secrets[3+i]); got.Title != i18n.T(l, "hub-voice_extension.manifest_"+name+"_title") {
				t.Errorf("%s %s title = %q", l, name, got.Title)
			}
		}
		loc := ts.Schema(l, schema)
		var foundSTTURL, foundSTTModel, foundSTTFormat, foundPipelineChoice, foundTTSURL, foundTTSFormat, foundTTSSendLanguage, foundAvatarURL, foundListen, foundListenModels bool
		for _, f := range loc.Fields {
			switch f.Name {
			case "dialect":
				for _, ch := range f.Enum {
					if string(ch.Value) == `"pipeline"` && ch.Title == i18n.T(l, "hub-voice_extension.cfg_dialect_choice_pipeline") {
						foundPipelineChoice = true
					}
				}
			case "stt_url":
				foundSTTURL = f.Title == i18n.T(l, "hub-voice_extension.manifest_stt_url_title")
			case "stt_model":
				foundSTTModel = f.Title == i18n.T(l, "hub-voice_extension.manifest_stt_model_title")
			case "stt_format":
				foundSTTFormat = f.Title == i18n.T(l, "hub-voice_extension.manifest_stt_format_title") &&
					f.Description == i18n.T(l, "hub-voice_extension.manifest_stt_format_description") &&
					f.Section == extension.SectionAdvanced
			case "tts_url":
				foundTTSURL = f.Title == i18n.T(l, "hub-voice_extension.manifest_tts_url_title")
			case "tts_format":
				foundTTSFormat = f.Title == i18n.T(l, "hub-voice_extension.manifest_tts_format_title") &&
					f.Description == i18n.T(l, "hub-voice_extension.manifest_tts_format_description") &&
					f.Section == extension.SectionAdvanced
			case "tts_send_language":
				foundTTSSendLanguage = f.Title == i18n.T(l, "hub-voice_extension.manifest_tts_send_language_title")
			case "avatar_url":
				foundAvatarURL = f.Title == i18n.T(l, "hub-voice_extension.manifest_avatar_url_title")
			case "avatar_listen":
				foundListen = f.Title == i18n.T(l, "hub-voice_extension.manifest_avatar_listen_title") &&
					f.Description == i18n.T(l, "hub-voice_extension.manifest_avatar_listen_description")
			case "avatar_listen_models":
				foundListenModels = f.Title == i18n.T(l, "hub-voice_extension.manifest_avatar_listen_models_title")
			}
		}
		if !foundSTTURL || !foundSTTModel || !foundSTTFormat || !foundPipelineChoice || !foundTTSURL || !foundTTSFormat || !foundTTSSendLanguage || !foundAvatarURL || !foundListen || !foundListenModels {
			t.Errorf("%s field translation missing: stt_url=%v stt_model=%v stt_format=%v pipeline=%v tts_url=%v tts_format=%v tts_send_language=%v avatar_url=%v avatar_listen=%v avatar_listen_models=%v",
				l, foundSTTURL, foundSTTModel, foundSTTFormat, foundPipelineChoice, foundTTSURL, foundTTSFormat, foundTTSSendLanguage, foundAvatarURL, foundListen, foundListenModels)
		}
	}
	if m := voiceManifest(h, v, "talk", "语音"); m.ID != "talk" || m.Name != "语音" || m.Items("voice")[0] != "talk" {
		t.Fatalf("%+v", m)
	}
}

// hub.json's `personad voice` entry becomes the built-in under its own id (its model choices, plugin.<id>, stay): its
// config reaches the program as PERSONA_VOICE_HUB_CONFIG with its env, the form's settings and key as any extension's;
// the config never goes out of the hub. Upgrading a hub with the entry and no row: on, as it was.
func TestVoiceTakesOverTheHubJSONEntry(t *testing.T) {
	onVoiceStores(t, []string{"talk", "node-voice"}, func(t *testing.T, store voiceTestStore) {
		node := ExtensionConfig{ID: "node-voice", Kind: "voice", Command: "/usr/bin/node", Args: []string{"main.mjs"}, Disabled: true}
		second := voiceEntry("talk2")
		h := voiceHub(t, store, voiceEntry("talk"), second, node)
		reg := h.extensions.reg
		p := reg.Get("talk")
		if p == nil || p.Record.Source != extension.SourceBuiltin || !p.Record.Enabled || p.Manifest.Kind() != "voice" || p.Full.Name != "语音" {
			t.Fatalf("taken over: %+v", p)
		}
		if reg.Get(voiceExtensionID) != nil {
			t.Fatal("the entry is the built-in: no second one")
		}
		if q := reg.Get("talk2"); q == nil || q.Record.Source != extension.SourceHubJSON {
			t.Fatal("only the first entry is taken over")
		}
		if q := reg.Get("node-voice"); q == nil || q.Record.Source != extension.SourceHubJSON {
			t.Fatal("another program stays hub.json's")
		}

		if row := capabilityExtensionAt(t, h, "talk"); row.Origin != "builtin_extension" || row.Provider.Module != "voice" {
			t.Fatalf("catalog did not use the configured voice id: %+v", row)
		}
		if row := capabilityExtensionAt(t, h, "talk2"); row.Origin != "configured_extension" || row.Provider.Module != "" {
			t.Fatalf("catalog gave the module to a second voice extension: %+v", row)
		}
		if channel, ok := h.voiceChannel(t.Context()); !ok || channel.Plugin != "talk" {
			t.Fatalf("voice channel has no registered configuration owner: %+v", channel)
		}

		env := envOf(t, h, "talk")
		if env["PERSONA_VOICE_HUB_CONFIG"] != string(voiceEntry("talk").Config) || env["VOICE_TEST_ENV"] != "from-hub-json" ||
			env["PERSONA_EXTENSION_SECRETS"] != "{}" || env["PERSONA_HUB_TOKEN"] != h.cfg.Token || env["PERSONA_EXTENSION_ID"] != "talk" ||
			env["PERSONA_EXTENSION_SOCKET"] != filepath.Join(h.extensions.root, "talk.sock") {
			t.Fatalf("env %v", env)
		}
		var form map[string]any
		if err := json.Unmarshal([]byte(env["PERSONA_EXTENSION_CONFIG"]), &form); err != nil || form["name"] != "GPT-Live" || form["dialect"] != "live" || form["providers"] != nil {
			t.Fatalf("the form's settings with their defaults: %v %v", env["PERSONA_EXTENSION_CONFIG"], err)
		}

		// It runs (the test binary as `personad voice`), hub.json's upstream serving: no setup needed.
		v := waitVoiceStatus(t, h, "talk", host.StateRunning)
		if v.Kind != "voice" || v.Source != extension.SourceBuiltin || !v.Enabled || len(v.NeedsSetup) != 0 {
			t.Fatalf("%+v", v)
		}
		mux := h.routes()
		code, models := call(t, mux, "GET", "/api/v1/extensions/talk/models", h.cfg.Token, "")
		if code != 200 || models["default"] != "rt/m1" {
			t.Fatalf("models %d %v", code, models)
		}
		code, info := call(t, mux, "GET", "/api/v1/extensions/talk/info", h.cfg.Token, "")
		if code != 200 || info["setup"] != nil || info["protocol"] == nil {
			t.Fatalf("info %d %v", code, info)
		}
		code, detail := call(t, mux, "GET", "/api/v1/extensions/talk/-/", h.cfg.Token, "")
		raw, _ := json.Marshal(detail)
		if code != 200 || detail["read_only"] == true || detail["form"] == nil || secretSet(detail, voiceSecretKey) ||
			strings.Contains(string(raw), "hub-json-credential") || strings.Contains(string(raw), "rt.example.com") {
			t.Fatalf("detail %d %s", code, raw)
		}
		if choices, err := h.extensionModelChoices(context.Background(), "plugin.talk"); err != nil || choices.Default != "rt/m1" {
			t.Fatalf("plugin.talk keeps its model choices: %+v %v", choices, err)
		}
	})
}

// hub.json's disabled: always off, whatever the row says; switching it on says why. The hold never reaches the row:
// settings and a key set meanwhile keep the row's switch (or write the default, on, when there was none), so the
// entry runs again once hub.json drops disabled; only switching it off is the owner's choice and kept.
func TestVoiceDisabledInHubJSON(t *testing.T) {
	onVoiceStores(t, []string{"talk", "talk-new", "talk-off"}, func(t *testing.T, store voiceTestStore) {
		ctx := context.Background()
		if err := store.PutExtension(ctx, extension.Record{ID: "talk", Source: extension.SourceBuiltin, Version: "test",
			Manifest: json.RawMessage(`{}`), Enabled: true, InstalledAt: time.Now(), UpdatedAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
		held := func(id string) ExtensionConfig {
			entry := voiceEntry(id)
			entry.Disabled = true
			return entry
		}
		h := voiceHub(t, store, held("talk"))
		if p := h.extensions.reg.Get("talk"); p == nil || p.Record.Source != extension.SourceBuiltin || p.Record.Enabled {
			t.Fatalf("%+v", p)
		}
		if v := viewOf(h, "talk"); v.Status != extensionDisabled {
			t.Fatalf("%+v", v)
		}
		mux := h.routes()
		code, out := call(t, mux, "PUT", "/api/v1/extensions/talk/-/enabled", h.cfg.Token, `{"enabled": true}`)
		if code != 409 || out["error"] != i18n.T(i18n.Default, "hub-voice_extension.disabled_in_hub_json") {
			t.Fatalf("%d %v", code, out)
		}
		// Its settings and key stay editable for when hub.json lets it run, and leave the row's switch as it was.
		if code, out = putTestExtensionConfig(t, mux, "/api/v1/extensions/talk/-/config", h.cfg.Token, `{"config": {"owner": "me", "url": "wss://live.example.com/v1/live"}}`); code != 200 {
			t.Fatalf("%d %v", code, out)
		}
		if code, out = call(t, mux, "PUT", "/api/v1/extensions/talk/-/secrets/key", h.cfg.Token, `{"value": "sk-test-voice"}`); code != 200 {
			t.Fatalf("%d %v", code, out)
		}
		rowOn := func(id string) bool {
			t.Helper()
			rows, err := store.Extensions(ctx)
			if err != nil {
				t.Fatal(err)
			}
			for _, r := range rows {
				if r.ID == id {
					return r.Enabled
				}
			}
			t.Fatalf("no row for %s", id)
			return false
		}
		if !rowOn("talk") {
			t.Fatal("the hold reached the row")
		}

		// No row yet: editing writes the default (on), not the hold.
		h2 := voiceHub(t, store, held("talk-new"))
		if code, out = putTestExtensionConfig(t, h2.routes(), "/api/v1/extensions/talk-new/-/config", h2.cfg.Token, `{"config": {"owner": "me"}}`); code != 200 {
			t.Fatalf("%d %v", code, out)
		}
		if !rowOn("talk-new") {
			t.Fatal("the hold reached the new row")
		}
		// Switched off while held: that is the owner's choice, kept.
		h3 := voiceHub(t, store, held("talk-off"))
		if code, out = call(t, h3.routes(), "PUT", "/api/v1/extensions/talk-off/-/enabled", h3.cfg.Token, `{"enabled": false}`); code != 200 {
			t.Fatalf("%d %v", code, out)
		}
		if code, out = putTestExtensionConfig(t, h3.routes(), "/api/v1/extensions/talk-off/-/config", h3.cfg.Token, `{"config": {"owner": "me"}}`); code != 200 || rowOn("talk-off") {
			t.Fatalf("%d %v", code, out)
		}

		// hub.json drops disabled: on as the rows say, with what was set meanwhile.
		for id, on := range map[string]bool{"talk": true, "talk-new": true, "talk-off": false} {
			again := voiceHub(t, store, voiceEntry(id))
			p := again.extensions.reg.Get(id)
			if p == nil || p.Record.Enabled != on {
				t.Fatalf("%s: %+v", id, p)
			}
			if id == "talk" && (formURL(p.Record.Config) == "" || !again.extensions.reg.SecretsSet(ctx, p)[voiceSecretKey]) {
				t.Fatalf("the settings and key set while held: %+v", p.Record)
			}
		}
	})
}

// Without a hub.json entry the built-in is there as "voice", off; with another program's voice entry, it is not.
func TestVoiceWithoutAHubJSONEntry(t *testing.T) {
	onVoiceStores(t, []string{voiceExtensionID}, func(t *testing.T, store voiceTestStore) {
		h := voiceHub(t, store)
		p := h.extensions.reg.Get(voiceExtensionID)
		if p == nil || p.Record.Source != extension.SourceBuiltin || p.Record.Enabled || p.Full.Name != i18n.T(i18n.En, "hub-voice_extension.manifest_name") {
			t.Fatalf("%+v", p)
		}
		if v := viewOf(h, voiceExtensionID); v.Status != extensionDisabled || v.Kind != "voice" {
			t.Fatalf("%+v", v)
		} else if v.Name != i18n.T(i18n.ZhHans, "hub-voice_extension.manifest_name") {
			// The test hub's default language is zh-Hans: the list view projects the localized default, not the English manifest.
			t.Fatalf("localized voice view name = %q", v.Name)
		}
		if ch, ok := h.voiceChannel(context.Background()); !ok || ch.State != "disabled" {
			t.Fatalf("%+v", ch)
		}
		raw, _, err := h.modelsAppCall(context.Background(), assistantwire.AppCall{AppID: assistantwire.AppPlugins, Method: assistantwire.PluginsVoice})
		if err != nil || string(raw) != `{"plugins":[]}` {
			t.Fatalf("a switched-off voice offers no models to pick: %s %v", raw, err)
		}
	})
	h := voiceHub(t, newExtensionStore(), ExtensionConfig{ID: "voice", Kind: "voice", Command: "/usr/bin/node", Args: []string{"main.mjs"}, Disabled: true})
	if p := h.extensions.reg.Get(voiceExtensionID); p == nil || p.Record.Source != extension.SourceHubJSON {
		t.Fatalf("hub.json's own voice program keeps its id: %+v", p)
	}
}

// bearerService is a fake service on this machine: it notes the Authorization header of every GET of path and
// answers it with body. Other requests (a local port prober's GET / among them) get 404; heard covers them too.
type bearerService struct {
	*httptest.Server
	mu   sync.Mutex
	seen []string // GETs of path
	all  []string // every request
}

func newBearerService(t *testing.T, path, body string) *bearerService {
	t.Helper()
	s := &bearerService{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.all = append(s.all, r.Header.Get("Authorization"))
		s.mu.Unlock()
		if r.Method != http.MethodGet || r.URL.Path != path {
			http.NotFound(w, r)
			return
		}
		s.mu.Lock()
		s.seen = append(s.seen, r.Header.Get("Authorization"))
		s.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(s.Close)
	return s
}

// got says whether a request brought authorization as its Authorization header.
func (s *bearerService) got(authorization string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Contains(s.seen, authorization)
}

// heard says whether any request at all, to any path, brought authorization as its Authorization header.
func (s *bearerService) heard(authorization string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Contains(s.all, authorization)
}

// liveURL is the realtime address of a bearerService serving /v1/live/models.
func (s *bearerService) liveURL() string {
	return "ws://" + strings.TrimPrefix(s.URL, "http://") + "/v1/live"
}

// formURL is the url field of a saved settings form ("" none).
func formURL(config json.RawMessage) string {
	var f struct {
		URL string `json:"url"`
	}
	_ = json.Unmarshal(config, &f)
	return f.URL
}

// Switched on without a service it runs but needs setting up (its /info says what is missing); a key can be saved
// before an address; the key is sealed, never sent back, handed to the program only; moving the address to another
// origin or clearing it keeps the key, which the program then sends to the new address, and a refused configuration
// changes nothing (#28946).
func TestVoiceSetupAndTheKeyOutlivesItsAddress(t *testing.T) {
	onVoiceStores(t, []string{voiceExtensionID}, func(t *testing.T, store voiceTestStore) {
		h := voiceHub(t, store)
		mux := h.routes()
		tok := h.cfg.Token
		l := i18n.Default
		base := "/api/v1/extensions/voice/-/"
		const models = `{"models": [{"id": "gpt-live-1"}]}`
		first, second, third := newBearerService(t, "/v1/live/models", models), newBearerService(t, "/v1/live/models", models), newBearerService(t, "/v1/live/models", models)
		keyStored := func() bool {
			sealed, _ := store.ExtensionSecrets(context.Background(), voiceExtensionID)
			return sealed[voiceSecretKey] != ""
		}
		// sentTo waits for the program to send the key to service: it asks for the models, which the program reads
		// from the service with the key (models left empty in the form).
		sentTo := func(service *bearerService) {
			t.Helper()
			waitLong(t, "the key at "+service.liveURL(), func() bool {
				call(t, mux, "GET", "/api/v1/extensions/voice/models", tok, "")
				return service.got("Bearer sk-test-voice")
			})
		}

		if code, out := call(t, mux, "PUT", base+"enabled", tok, `{"enabled": true}`); code != 200 {
			t.Fatalf("%d %v", code, out)
		}
		v := waitVoiceStatus(t, h, voiceExtensionID, extensionNeedsSetup)
		if !slices.Contains(v.NeedsSetup, i18n.T(l, "hub-voice_extension.setup_url_and_key")) {
			t.Fatalf("%+v", v)
		}
		waitLong(t, "the program to run", func() bool {
			hp := h.extensions.get(voiceExtensionID)
			return hp != nil && hp.proc != nil && hp.healthy(context.Background())
		})
		if code, info := call(t, mux, "GET", "/api/v1/extensions/voice/info", tok, ""); code != 200 || info["setup"] != "url_and_key" {
			t.Fatalf("info %d %v", code, info)
		}
		if ch, _ := h.voiceChannel(context.Background()); ch.State != "not_connected" {
			t.Fatalf("channel %+v", ch)
		}

		// A key before an address: kept, unused until there is one.
		code, out := call(t, mux, "PUT", base+"secrets/key", tok, `{"value": "sk-test-voice"}`)
		raw, _ := json.Marshal(out)
		if code != 200 || !secretSet(out, voiceSecretKey) || strings.Contains(string(raw), "sk-test-voice") {
			t.Fatalf("a key before an address: %d %s", code, raw)
		}
		sealed, _ := store.ExtensionSecrets(context.Background(), voiceExtensionID)
		if sealed[voiceSecretKey] == "" || strings.Contains(sealed[voiceSecretKey], "sk-test-voice") {
			t.Fatalf("kept sealed: %v", sealed)
		}
		if env := envOf(t, h, voiceExtensionID); env["PERSONA_EXTENSION_SECRETS"] != `{"key":"sk-test-voice"}` {
			t.Fatalf("handed to the program: %v", env["PERSONA_EXTENSION_SECRETS"])
		}
		waitLong(t, "the address asked for", func() bool {
			return slices.Contains(viewOf(h, voiceExtensionID).NeedsSetup, i18n.T(l, "hub-voice_extension.setup_url"))
		})

		code, out = putTestExtensionConfig(t, mux, base+"config", tok, `{"config": {"url": "`+first.liveURL()+`"}}`)
		if code != 200 || !secretSet(out, voiceSecretKey) || out["secrets_cleared"] != nil {
			t.Fatalf("%d %v", code, out)
		}
		v = waitVoiceStatus(t, h, voiceExtensionID, host.StateRunning)
		if len(v.NeedsSetup) != 0 {
			t.Fatalf("%+v", v)
		}
		sentTo(first)
		waitLong(t, "the restarted program", func() bool {
			code, models := call(t, mux, "GET", "/api/v1/extensions/voice/models", tok, "")
			return code == 200 && models["default"] == "custom/gpt-live-1"
		})

		// A refused configuration (held to the schema) changes nothing, the key included.
		code, out = putTestExtensionConfig(t, mux, base+"config", tok, `{"config": {"url": "ftp://elsewhere.example.com/v1/live"}}`)
		if code != 400 || out["code"] != "invalid_config" || !keyStored() {
			t.Fatalf("%d %v", code, out)
		}
		if code, _ = putTestExtensionConfig(t, mux, base+"config", tok, `{}`); code == 200 || !keyStored() {
			t.Fatalf("no configuration at all: %d, and the key must stay", code)
		}
		// Another origin: the key stays, and goes to the new address.
		code, out = putTestExtensionConfig(t, mux, base+"config", tok, `{"config": {"url": "`+second.liveURL()+`"}}`)
		if code != 200 || !secretSet(out, voiceSecretKey) || out["secrets_cleared"] != nil || !keyStored() {
			t.Fatalf("another origin: %d %v", code, out)
		}
		sentTo(second)
		// Clearing the address keeps it too: the extension asks for an address again, and the key goes to the next.
		code, out = putTestExtensionConfig(t, mux, base+"config", tok, `{"config": {}}`)
		if code != 200 || !secretSet(out, voiceSecretKey) || out["secrets_cleared"] != nil || !keyStored() {
			t.Fatalf("address cleared: %d %v", code, out)
		}
		waitLong(t, "the address asked for again", func() bool {
			return slices.Contains(viewOf(h, voiceExtensionID).NeedsSetup, i18n.T(l, "hub-voice_extension.setup_url"))
		})
		if code, out = putTestExtensionConfig(t, mux, base+"config", tok, `{"config": {"url": "`+third.liveURL()+`"}}`); code != 200 || !secretSet(out, voiceSecretKey) {
			t.Fatalf("a new address: %d %v", code, out)
		}
		sentTo(third)
		if es, ok := store.(*extensionStore); ok {
			if audit := strings.Join(es.audit, "\n"); strings.Contains(audit, "voice secret_delete") {
				t.Fatalf("a key was deleted:\n%s", audit)
			}
		}
	})
}

// flakyStore fails reading the extensions' secrets or deleting one, on demand (a connection reset, a statement
// timeout).
type flakyStore struct {
	*extensionStore
	failRead, failDelete atomic.Bool
}

func (s *flakyStore) ExtensionSecrets(ctx context.Context, id string) (map[string]string, error) {
	if s.failRead.Load() {
		return nil, errors.New("statement timeout")
	}
	return s.extensionStore.ExtensionSecrets(ctx, id)
}

func (s *flakyStore) DeleteExtensionSecret(ctx context.Context, id, name string) error {
	if s.failDelete.Load() {
		return errors.New("connection reset")
	}
	return s.extensionStore.DeleteExtensionSecret(ctx, id, name)
}

// Whoever saves the settings (the route, the assistant, any caller of SetConfig), neither key is deleted when its
// address moves to another host or is cleared: a store that can neither read nor delete secrets saves them all the
// same, since nothing is to be deleted. Either key can be set with no address (#28946).
func TestVoiceKeysStayWhoeverSavesTheSettings(t *testing.T) {
	store := &flakyStore{extensionStore: newExtensionStore()}
	h := voiceHub(t, store)
	mux, tok, ctx := h.routes(), h.cfg.Token, context.Background()
	base := "/api/v1/extensions/voice/-/"
	reg := h.extensions.reg
	stored := func() bool {
		sealed, _ := store.extensionStore.ExtensionSecrets(ctx, voiceExtensionID)
		return sealed[voiceSecretKey] != "" && sealed[voiceTTSSecretKey] != ""
	}

	// No address: both keys are taken, by the route and by the registry's other callers.
	if code, out := call(t, mux, "PUT", base+"secrets/key", tok, `{"value": "sk-test-voice"}`); code != 200 || !secretSet(out, voiceSecretKey) {
		t.Fatalf("a key with no address: %d %v", code, out)
	}
	if err := reg.SetSecret(ctx, voiceExtensionID, voiceTTSSecretKey, "sk-tts-voice", "assistant"); err != nil || !stored() {
		t.Fatalf("a TTS key with no address: %v, stored %v", err, stored())
	}

	store.failRead.Store(true)
	store.failDelete.Store(true)
	defer store.failRead.Store(false)
	defer store.failDelete.Store(false)
	for _, config := range []string{
		`{"url": "wss://a.example.com/v1/live", "tts_url": "https://tts-a.example.com"}`,
		`{"url": "wss://b.example.com/v1/live", "tts_url": "https://tts-b.example.com"}`,
		`{"url": "wss://b.example.com/v1/live"}`,
		`{"tts_url": "https://tts-c.example.com"}`,
		`{}`,
	} {
		if code, out := putTestExtensionConfig(t, mux, base+"config", tok, `{"config": `+config+`}`); code != 200 || out["secrets_cleared"] != nil || !stored() {
			t.Fatalf("route, %s: %d %v (stored %v)", config, code, out, stored())
		}
		if saved := reg.Config(reg.Get(voiceExtensionID)); formURL(saved) != formURL(json.RawMessage(config)) {
			t.Fatalf("route, %s: saved %s", config, saved)
		}
	}
	for _, config := range []string{
		`{"url": "wss://c.example.com/v1/live", "tts_url": "https://tts-d.example.com"}`,
		`{}`,
	} {
		if err := reg.SetConfig(ctx, voiceExtensionID, json.RawMessage(config), "assistant"); err != nil || !stored() {
			t.Fatalf("SetConfig %s: %v (stored %v)", config, err, stored())
		}
	}
	store.failRead.Store(false)
	store.failDelete.Store(false)
	for _, name := range []string{voiceSecretKey, voiceTTSSecretKey} {
		if err := reg.SetSecret(ctx, voiceExtensionID, name, "sk-again", "assistant"); err != nil {
			t.Fatalf("%s with no address: %v", name, err)
		}
	}
}

// The built-in voice extension keeps its id: a package of the same id installed later is refused (so no other
// program is handed the key set on it); one installed before the built-in existed keeps the id instead.
func TestVoiceIDIsNotYielded(t *testing.T) {
	onVoiceStores(t, []string{voiceExtensionID}, func(t *testing.T, store voiceTestStore) {
		ctx := context.Background()
		h := voiceHub(t, store)
		mux, tok := h.routes(), h.cfg.Token
		base := "/api/v1/extensions/voice/-/"
		putTestExtensionConfig(t, mux, base+"config", tok, `{"config": {"url": "wss://live.example.com/v1/live"}}`)
		if code, out := call(t, mux, "PUT", base+"secrets/key", tok, `{"value": "sk-test-voice"}`); code != 200 {
			t.Fatalf("%d %v", code, out)
		}
		_, err := h.extensions.reg.Preview(ctx, bundleGraphPackage(t, voiceExtensionID, "1.0.0"), "")
		if err == nil || !strings.Contains(err.Error(), "已经有一个叫 voice 的扩展") {
			t.Fatalf("a package taking the built-in's id: %v", err)
		}
		if p := h.extensions.reg.Get(voiceExtensionID); p == nil || p.Record.Source != extension.SourceBuiltin ||
			!h.extensions.reg.SecretsSet(ctx, p)[voiceSecretKey] {
			t.Fatalf("%+v", p)
		}
	})

	store := newExtensionStore()
	manifest := `{"manifest_version":1,"id":"voice","name":"Other voice","version":"1.0.0","contributes":{"providers":[{"id":"voice-provider","name":"v","base_url":"https://provider.example.com"}]}}`
	if err := store.PutExtension(context.Background(), extension.Record{ID: voiceExtensionID, Source: extension.SourceInstalled, Version: "1.0.0",
		Manifest: json.RawMessage(manifest), InstalledAt: time.Now(), UpdatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	h := voiceHub(t, store)
	if p := h.extensions.reg.Get(voiceExtensionID); p == nil || p.Record.Source != extension.SourceInstalled || h.extensions.voiceID != "" {
		t.Fatalf("installed before: %+v", p)
	}
}

// Rolling back to a personad before the built-in: it reads hub.json's entry as it always did and leaves the built-in's
// row alone (Load takes a built-in row only for a built-in); upgrading again finds the settings and the key there.
func TestVoiceUpgradeRollbackUpgrade(t *testing.T) {
	onVoiceStores(t, []string{"talk"}, func(t *testing.T, store voiceTestStore) {
		h := voiceHub(t, store, voiceEntry("talk"))
		mux := h.routes()
		base := "/api/v1/extensions/talk/-/"
		if code, out := putTestExtensionConfig(t, mux, base+"config", h.cfg.Token, `{"config": {"url": "wss://live.example.com/v1/live", "owner": "form owner"}}`); code != 200 {
			t.Fatalf("%d %v", code, out)
		}
		if code, out := call(t, mux, "PUT", base+"secrets/key", h.cfg.Token, `{"value": "sk-test-voice"}`); code != 200 {
			t.Fatalf("%d %v", code, out)
		}

		// The personad before: hub.json's entry as a hub.json extension (newExtensions and Load as they were).
		old := extension.NewRegistry(t.TempDir(), store, hubSealer{h}, 0)
		entry := voiceEntry("talk")
		entry.Name = "语音"
		if err := old.AddHubJSON(legacyManifest(entry), entry, true); err != nil {
			t.Fatal(err)
		}
		if err := old.Load(context.Background()); err != nil {
			t.Fatal(err)
		}
		if p := old.Get("talk"); p == nil || p.Record.Source != extension.SourceHubJSON || !p.Record.Enabled || len(p.Record.Config) != 0 {
			t.Fatalf("rolled back: %+v", p)
		}

		// And the new one again: the same settings, the same key.
		again := voiceHub(t, store, voiceEntry("talk"))
		p := again.extensions.reg.Get("talk")
		if p == nil || p.Record.Source != extension.SourceBuiltin || !p.Record.Enabled || formURL(p.Record.Config) != "wss://live.example.com/v1/live" ||
			!again.extensions.reg.SecretsSet(context.Background(), p)[voiceSecretKey] {
			t.Fatalf("upgraded again: %+v", p)
		}
		// Both upstreams are taken (hub.json's rt, the form's under its own id) and the form's owner kept.
		setup, warnings, err := needsVoiceModule(t).State(builtinext.VoiceSources{Form: again.extensions.reg.Config(p), Key: "sk", HubJSON: again.extensions.voiceHubJSON()})
		if err != nil || setup != "" || len(warnings) != 0 || !strings.Contains(string(again.extensions.reg.Config(p)), "form owner") ||
			!strings.Contains(string(again.extensions.voiceHubJSON()), `"id":"rt"`) {
			t.Fatalf("%q %v %v", setup, warnings, err)
		}
	})
}

func toStrings(v any) []string {
	list, _ := v.([]any)
	var out []string
	for _, x := range list {
		s, _ := x.(string)
		out = append(out, s)
	}
	return out
}

// When a quota gateway extension is configured with gateway_url (https or loopback http) and an API key, the built-in
// voice extension automatically receives PERSONA_VOICE_GATEWAY_CONFIG and runs without needing separate voice setup.
func TestVoiceLinksQuotaGatewayConfig(t *testing.T) {
	store := newExtensionStore()
	h := voiceHub(t, store)
	ctx := context.Background()
	reg := h.extensions.reg

	gwManifest := `{"manifest_version":1,"id":"quota-relay","name":"Relay","version":"2.3.0",` +
		`"contributes":{"quota":[{"id":"relay","name":"Relay"}]},` +
		`"configuration":{"type":"object","properties":{"gateway_url":{"type":"string","format":"uri"},"key_kind":{"type":"string","default":"management"}}},` +
		`"permissions":{"network":["config:gateway_url"],"launcher_keys":true},"secrets":[{"name":"gateway_key","title":"Key"}]}`
	if err := store.PutExtension(ctx, extension.Record{
		ID:          "quota-relay",
		Source:      extension.SourceInstalled,
		Version:     "2.3.0",
		Manifest:    json.RawMessage(gwManifest),
		Config:      json.RawMessage(`{"gateway_url":"http://127.0.0.1:8080","key_kind":"api"}`),
		Enabled:     true,
		InstalledAt: time.Now(),
		UpdatedAt:   time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	if err := reg.Load(ctx); err != nil {
		t.Fatal(err)
	}
	if err := reg.SetSecret(ctx, "quota-relay", gatewaySecretKey, "gw-api-key-123456", "test"); err != nil {
		t.Fatal(err)
	}

	vp := reg.Get(voiceExtensionID)
	if setup, warns := h.extensions.voiceState(ctx, vp); setup != "" || len(warns) != 0 {
		t.Fatalf("voiceState with quota gateway api key: setup=%q warns=%v", setup, warns)
	}
	env := envOf(t, h, voiceExtensionID)
	var gwProv struct{ ID, Name, URL, Dialect, Key string }
	if err := json.Unmarshal([]byte(env["PERSONA_VOICE_GATEWAY_CONFIG"]), &gwProv); err != nil {
		t.Fatalf("PERSONA_VOICE_GATEWAY_CONFIG: %q (%v)", env["PERSONA_VOICE_GATEWAY_CONFIG"], err)
	}
	if gwProv.ID != "gateway" || gwProv.Name != "Relay" || gwProv.URL != "ws://127.0.0.1:8080/v1/live" || gwProv.Dialect != "codex" || gwProv.Key != "gw-api-key-123456" {
		t.Fatalf("gwProv: %+v", gwProv)
	}
}

// tts_key can be saved before tts_url, stays sealed and reaches the extension via PERSONA_EXTENSION_SECRETS; moving
// tts_url to another origin or clearing it keeps tts_key, which the program then sends to the new tts_url only, and
// the realtime url and its key change independently of both. Neither key ever reaches the other's service (#28946).
func TestVoiceTTSKeyOutlivesTTSURL(t *testing.T) {
	onVoiceStores(t, []string{voiceExtensionID}, func(t *testing.T, store voiceTestStore) {
		h := voiceHub(t, store)
		mux, tok := h.routes(), h.cfg.Token
		base := "/api/v1/extensions/voice/-/"
		const voices = `{"voices": ["af_heart"]}`
		const models = `{"models": [{"id": "gpt-live-1"}]}`
		first, second, third := newBearerService(t, "/v1/audio/voices", voices), newBearerService(t, "/v1/audio/voices", voices), newBearerService(t, "/v1/audio/voices", voices)
		live, live2 := newBearerService(t, "/v1/live/models", models), newBearerService(t, "/v1/live/models", models)
		stored := func(name string) bool {
			sealed, _ := store.ExtensionSecrets(context.Background(), voiceExtensionID)
			return sealed[name] != ""
		}
		// sentTo waits for the program to send tts_key to service: it asks for the voices, which the program reads
		// from the TTS endpoint with tts_key.
		sentTo := func(service *bearerService) {
			t.Helper()
			waitLong(t, "tts_key at "+service.URL, func() bool {
				call(t, mux, "GET", "/api/v1/extensions/voice/voices", tok, "")
				return service.got("Bearer sk-tts-secret")
			})
		}
		// keyTo waits for the program to send the realtime key to service: it asks for the models, which the program
		// reads from the realtime service with its key (models left empty in the form).
		keyTo := func(service *bearerService) {
			t.Helper()
			waitLong(t, "key at "+service.liveURL(), func() bool {
				call(t, mux, "GET", "/api/v1/extensions/voice/models", tok, "")
				return service.got("Bearer sk-live-voice")
			})
		}

		if code, out := call(t, mux, "PUT", base+"enabled", tok, `{"enabled": true}`); code != 200 {
			t.Fatalf("%d %v", code, out)
		}
		// tts_key before tts_url (and before any address): kept, unused until there is one.
		code, out := call(t, mux, "PUT", base+"secrets/tts_key", tok, `{"value": "sk-tts-secret"}`)
		raw, _ := json.Marshal(out)
		if code != 200 || !secretSet(out, voiceTTSSecretKey) || strings.Contains(string(raw), "sk-tts-secret") {
			t.Fatalf("tts_key before tts_url: %d %s", code, raw)
		}
		sealed, _ := store.ExtensionSecrets(context.Background(), voiceExtensionID)
		if sealed[voiceTTSSecretKey] == "" || strings.Contains(sealed[voiceTTSSecretKey], "sk-tts-secret") {
			t.Fatalf("tts_key not sealed: %v", sealed)
		}

		// Save tts_url + optional TTS fields, and the realtime service with its key.
		code, out = putTestExtensionConfig(t, mux, base+"config", tok, `{"config": {"url": "`+live.liveURL()+`", "tts_url": "`+first.URL+`", "tts_model": "kokoro", "tts_sample_rate": 24000}}`)
		if code != 200 || out["secrets_cleared"] != nil || !secretSet(out, voiceTTSSecretKey) {
			t.Fatalf("save tts config: %d %v", code, out)
		}
		if code, out = call(t, mux, "PUT", base+"secrets/key", tok, `{"value": "sk-live-voice"}`); code != 200 {
			t.Fatalf("%d %v", code, out)
		}
		env := envOf(t, h, voiceExtensionID)
		var envSecrets map[string]string
		if err := json.Unmarshal([]byte(env["PERSONA_EXTENSION_SECRETS"]), &envSecrets); err != nil ||
			envSecrets[voiceSecretKey] != "sk-live-voice" || envSecrets[voiceTTSSecretKey] != "sk-tts-secret" {
			t.Fatalf("PERSONA_EXTENSION_SECRETS = %q (%v)", env["PERSONA_EXTENSION_SECRETS"], err)
		}
		sentTo(first)
		keyTo(live)

		// Invalid config changes nothing.
		code, out = putTestExtensionConfig(t, mux, base+"config", tok, `{"config": {"url": "`+live.liveURL()+`", "tts_url": "wss://bad.example.com"}}`)
		if code != 400 || out["code"] != "invalid_config" || !stored(voiceTTSSecretKey) {
			t.Fatalf("invalid config: %d %v", code, out)
		}

		// Another realtime host keeps both keys.
		code, out = putTestExtensionConfig(t, mux, base+"config", tok, `{"config": {"url": "`+live2.liveURL()+`", "tts_url": "`+first.URL+`"}}`)
		if code != 200 || !secretSet(out, voiceSecretKey) || !secretSet(out, voiceTTSSecretKey) || out["secrets_cleared"] != nil {
			t.Fatalf("another realtime host: %d %v", code, out)
		}
		keyTo(live2)

		// Another TTS origin keeps both keys, and tts_key goes to the new endpoint.
		code, out = putTestExtensionConfig(t, mux, base+"config", tok, `{"config": {"url": "`+live2.liveURL()+`", "tts_url": "`+second.URL+`/v1/audio/speech"}}`)
		if code != 200 || !secretSet(out, voiceTTSSecretKey) || !secretSet(out, voiceSecretKey) || out["secrets_cleared"] != nil {
			t.Fatalf("another tts origin: %d %v", code, out)
		}
		sentTo(second)

		// Clearing tts_url (the realtime service's own voice) keeps tts_key for when it is set again.
		code, out = putTestExtensionConfig(t, mux, base+"config", tok, `{"config": {"url": "`+live2.liveURL()+`"}}`)
		if code != 200 || !secretSet(out, voiceTTSSecretKey) || !secretSet(out, voiceSecretKey) || out["secrets_cleared"] != nil || !stored(voiceTTSSecretKey) {
			t.Fatalf("clearing tts_url: %d %v", code, out)
		}
		code, out = putTestExtensionConfig(t, mux, base+"config", tok, `{"config": {"url": "`+live2.liveURL()+`", "tts_url": "`+third.URL+`"}}`)
		if code != 200 || !secretSet(out, voiceTTSSecretKey) || out["secrets_cleared"] != nil {
			t.Fatalf("tts_url set again: %d %v", code, out)
		}
		sentTo(third)
		keyTo(live2)

		// Each key went to its own kind of endpoint only.
		for _, service := range []*bearerService{live, live2} {
			if service.heard("Bearer sk-tts-secret") {
				t.Errorf("the realtime service %s was sent tts_key", service.URL)
			}
		}
		for _, service := range []*bearerService{first, second, third} {
			if service.heard("Bearer sk-live-voice") {
				t.Errorf("the TTS endpoint %s was sent the realtime key", service.URL)
			}
		}
	})
}

// Bad TTS settings in hub.json disable TTS with localized warnings while leaving the extension running.
func TestVoiceHubJSONTTSWarnings(t *testing.T) {
	entry := voiceEntry("talk")
	entry.Config = json.RawMessage(`{"providers":[{"id":"rt","url":"wss://rt.example.com/v1/live","models":["m1"],"stt_format":"bogus","tts_format":"bogus","chat_headers":{"Authorization":"Bearer x"},"chat_extra":["bad"]}],"tts_url":"ftp://bad.example.com","tts_sample_rate":4000}`)
	h := voiceHub(t, newExtensionStore(), entry)
	v := waitVoiceStatus(t, h, "talk", host.StateRunning)
	l := i18n.Default
	for _, key := range []string{
		"hub-voice_extension.warn_tts_url", "hub-voice_extension.warn_tts_sample_rate",
		"hub-voice_extension.warn_stt_format", "hub-voice_extension.warn_tts_format",
		"hub-voice_extension.warn_chat_headers", "hub-voice_extension.warn_chat_extra",
	} {
		if !slices.Contains(v.Warnings, i18n.T(l, key)) {
			t.Errorf("view warnings missing %s: %v", key, v.Warnings)
		}
	}
}

// The form schema leaves stt_format and tts_format out when the form does not set them, so the filled-in form does
// not override a hub.json deepseek format with openai; an explicit form value is kept (#34189 review).
func TestReview34216VoiceConfigSchemaFormatDefaults(t *testing.T) {
	schema, err := extension.ParseSchema(voiceConfigSchema())
	if err != nil {
		t.Fatal(err)
	}
	check := func(raw string) {
		t.Helper()
		if err := schema.Check(json.RawMessage(raw)); err != nil {
			t.Fatalf("schema.Check(%s): %v", raw, err)
		}
	}
	check(`{}`)
	check(`{"stt_format":"openai"}`)
	check(`{"stt_format":"deepseek","tts_format":"deepseek"}`)

	var effective map[string]json.RawMessage
	raw := schema.Effective(json.RawMessage(`{"url":"http://127.0.0.1:11434/v1","dialect":"pipeline"}`))
	if err := json.Unmarshal(raw, &effective); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"stt_format", "tts_format"} {
		if v, ok := effective[name]; ok {
			t.Fatalf("Effective form filled %s=%s, want absent so hub.json's format stays", name, v)
		}
	}
	effective = nil
	if err := json.Unmarshal(schema.Effective(json.RawMessage(`{"stt_format":"openai","tts_format":"openai"}`)), &effective); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"stt_format", "tts_format"} {
		if v, ok := effective[name]; !ok || string(v) != `"openai"` {
			t.Fatalf("explicit form %s = %s (present=%v), want openai", name, v, ok)
		}
	}
}

// Non-string chat_headers entries in hub.json no longer stop the built-in voice extension from running: it starts
// and shows the chat_headers warning (#34189 review).
func TestReview34216ChatHeaders(t *testing.T) {
	entry := voiceEntry("talk")
	entry.Config = json.RawMessage(`{"providers":[{"id":"rt","url":"wss://rt.example.com/v1/live","models":["m1"],` +
		`"chat_headers":{"x-session":123,"x-ok":"yes"}}]}`)
	h := voiceHub(t, newExtensionStore(), entry)
	v := waitVoiceStatus(t, h, "talk", host.StateRunning)
	if !slices.Contains(v.Warnings, i18n.T(i18n.Default, "hub-voice_extension.warn_chat_headers")) {
		t.Fatalf("view warnings missing chat_headers: %v", v.Warnings)
	}
	setup, warnings, err := needsVoiceModule(t).State(builtinext.VoiceSources{Form: h.extensions.reg.Config(h.extensions.reg.Get("talk")), HubJSON: h.extensions.voiceHubJSON()})
	if err != nil || setup != "" || !slices.Contains(warnings, "chat_headers") {
		t.Fatalf("State = %q %v %v, want chat_headers warning", setup, warnings, err)
	}
}

func TestVoiceDialDisabledAndEnabled(t *testing.T) {
	// Disabled / absent voice extension returns ErrNoVoice.
	hOff := newTestManager(t)
	hOff.store = newExtensionStore()
	if _, _, err := hOff.VoiceDial(t.Context()); !errors.Is(err, ErrNoVoice) {
		t.Fatalf("VoiceDial without running voice = %v, want ErrNoVoice", err)
	}

	// Enabled built-in voice extension accepts WebSocket dial on /ws.
	entry := voiceEntry("talk")
	h := voiceHub(t, newExtensionStore(), entry)
	waitVoiceStatus(t, h, "talk", host.StateRunning)

	conn, release, err := h.VoiceDial(t.Context())
	if err != nil {
		t.Fatalf("VoiceDial failed: %v", err)
	}
	_ = conn.CloseNow()
	release()
}

// Pipeline dialect setup/needs_setup transitions, stt_key secret delivery, and keyless local endpoint activation (#32085).
func TestVoicePipelineDialectAndKeylessLocalConfig(t *testing.T) {
	store := newExtensionStore()
	h := voiceHub(t, store)
	mux, tok := h.routes(), h.cfg.Token
	l := i18n.Default
	base := "/api/v1/extensions/voice/-/"

	chatSrv := newBearerService(t, "/v1/models", `{"object":"list","data":[{"id":"qwen2.5:7b"}]}`)
	ttsSrv := newBearerService(t, "/v1/audio/voices", `{"voices":["af_heart"]}`)
	liveSrv := newBearerService(t, "/v1/live/models", `{"models":[{"id":"local-live"}]}`)

	if code, out := call(t, mux, "PUT", base+"enabled", tok, `{"enabled": true}`); code != 200 {
		t.Fatalf("enable: %d %v", code, out)
	}

	// Pipeline without stt_url or tts_url surfaces setup_pipeline_stt_and_tts.
	if code, out := putTestExtensionConfig(t, mux, base+"config", tok,
		`{"config": {"dialect": "pipeline", "url": "`+chatSrv.URL+`/v1"}}`); code != 200 {
		t.Fatalf("pipeline missing stt/tts: %d %v", code, out)
	}
	waitLong(t, "pipeline missing stt and tts", func() bool {
		return slices.Contains(viewOf(h, voiceExtensionID).NeedsSetup, i18n.T(l, "hub-voice_extension.setup_pipeline_stt_and_tts"))
	})

	// Adding stt_url without tts_url surfaces setup_pipeline_tts.
	if code, out := putTestExtensionConfig(t, mux, base+"config", tok,
		`{"config": {"dialect": "pipeline", "url": "`+chatSrv.URL+`/v1", "stt_url": "http://127.0.0.1:8000/v1"}}`); code != 200 {
		t.Fatalf("pipeline missing tts: %d %v", code, out)
	}
	waitLong(t, "pipeline missing tts", func() bool {
		return slices.Contains(viewOf(h, voiceExtensionID).NeedsSetup, i18n.T(l, "hub-voice_extension.setup_pipeline_tts"))
	})

	// Saving optional stt_key seals it and delivers it in PERSONA_EXTENSION_SECRETS.
	if code, out := call(t, mux, "PUT", base+"secrets/stt_key", tok, `{"value": "sk-stt-secret"}`); code != 200 || !secretSet(out, voiceSTTSecretKey) {
		t.Fatalf("stt_key: %d %v", code, out)
	}

	// Completing stt_url + tts_url activates pipeline with NO API key and discovers models from /v1/models.
	if code, out := putTestExtensionConfig(t, mux, base+"config", tok,
		`{"config": {"dialect": "pipeline", "url": "`+chatSrv.URL+`/v1", "stt_url": "http://127.0.0.1:8000/v1", "stt_model": "whisper-1", "tts_url": "`+ttsSrv.URL+`"}}`); code != 200 {
		t.Fatalf("pipeline full config: %d %v", code, out)
	}
	v := waitVoiceStatus(t, h, voiceExtensionID, host.StateRunning)
	if len(v.NeedsSetup) != 0 || len(v.Warnings) != 0 {
		t.Fatalf("pipeline running view = %+v", v)
	}
	env := envOf(t, h, voiceExtensionID)
	var envSecrets map[string]string
	if err := json.Unmarshal([]byte(env["PERSONA_EXTENSION_SECRETS"]), &envSecrets); err != nil || envSecrets[voiceSTTSecretKey] != "sk-stt-secret" {
		t.Fatalf("PERSONA_EXTENSION_SECRETS = %q (%v)", env["PERSONA_EXTENSION_SECRETS"], err)
	}
	waitLong(t, "pipeline models discovered", func() bool {
		code, models := call(t, mux, "GET", "/api/v1/extensions/voice/models", tok, "")
		return code == 200 && models["default"] == "custom/qwen2.5:7b"
	})

	// Keyless loopback ws:// endpoint also activates without an API key.
	if code, out := putTestExtensionConfig(t, mux, base+"config", tok,
		`{"config": {"url": "`+liveSrv.liveURL()+`"}}`); code != 200 {
		t.Fatalf("keyless loopback ws: %d %v", code, out)
	}
	v = waitVoiceStatus(t, h, voiceExtensionID, host.StateRunning)
	if len(v.NeedsSetup) != 0 {
		t.Fatalf("keyless loopback view = %+v", v)
	}
	waitLong(t, "keyless loopback live models", func() bool {
		code, models := call(t, mux, "GET", "/api/v1/extensions/voice/models", tok, "")
		return code == 200 && models["default"] == "custom/local-live"
	})
}
