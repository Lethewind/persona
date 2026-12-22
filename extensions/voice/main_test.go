package main

import (
	"encoding/json"
	"io"
	"log"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/voice/internal/voice"
	"github.com/nwverse/persona/sdk/go/exttest"
)

// schema is the part of a JSON Schema the settings form uses.
type schema struct {
	Type       string                `json:"type"`
	Format     string                `json:"format"`
	Default    any                   `json:"default"`
	Pattern    string                `json:"pattern"`
	Enum       []any                 `json:"enum"`
	Minimum    *float64              `json:"minimum"`
	Maximum    *float64              `json:"maximum"`
	MaxLength  *int                  `json:"maxLength"`
	Unique     bool                  `json:"uniqueItems"`
	Required   json.RawMessage       `json:"required"`
	OneOf      []struct{ Const any } `json:"oneOf"`
	Items      *schema               `json:"items"`
	Properties map[string]*schema    `json:"properties"`
}

func readSchema(t *testing.T, raw []byte) *schema {
	t.Helper()
	var s schema
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatal(err)
	}
	return &s
}

func consts(s *schema) []any {
	var out []any
	for _, o := range s.OneOf {
		out = append(out, o.Const)
	}
	return out
}

func authorManifestOf(t *testing.T) map[string]json.RawMessage {
	t.Helper()
	var m map[string]json.RawMessage
	if err := json.Unmarshal(authorManifest, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

// The package's settings are the built-in voice extension's (a frozen copy of the hub's voiceConfigSchema at the
// persona revision port.json names, in its canonical English, testdata/builtin-config.schema.json): every key of
// it and no other, the same types, choices, defaults, patterns and bounds. A hub that rolls the package back to its
// built-in checks the saved settings against the built-in's form (CheckSaved), and a handoff keeps the built-in's
// saved settings as they are, so neither side may have a key the other lacks. The only addition is "format": "uri"
// on the addresses the program reaches (networkFields), which permissions.network's config: entries need
// (extension.Parse refuses them otherwise); every address those patterns allow is a URI with a host. No setting is
// required: CheckSaved would refuse an old row without it. Keep the copy frozen until the built-in is retired.
// networkFields are the settings whose address the program reaches: the service, the TTS endpoint, the avatar service
// and the avatar's LiveKit server (permissions.network's config:<field>:http, ws:// and http:// allowed).
var networkFields = []string{"url", "tts_url", "avatar_url", "avatar_room_url"}

func TestConfigWithinBuiltinSchema(t *testing.T) {
	frozen, err := os.ReadFile("testdata/builtin-config.schema.json")
	if err != nil {
		t.Fatal(err)
	}
	builtin := readSchema(t, frozen)
	pkg := readSchema(t, authorManifestOf(t)["configuration"])
	if len(pkg.Required) > 0 {
		t.Errorf("configuration.required %s: no setting is required", pkg.Required)
	}
	var keys, builtinKeys []string
	for k := range pkg.Properties {
		keys = append(keys, k)
	}
	for k := range builtin.Properties {
		builtinKeys = append(builtinKeys, k)
	}
	slices.Sort(keys)
	slices.Sort(builtinKeys)
	if !slices.Equal(keys, builtinKeys) {
		t.Fatalf("settings %v, the built-in's %v", keys, builtinKeys)
	}
	var same func(at string, p, b *schema)
	same = func(at string, p, b *schema) {
		if p.Type != b.Type {
			t.Errorf("%s: type %q, the built-in's is %q", at, p.Type, b.Type)
		}
		wantFormat := b.Format
		if slices.Contains(networkFields, at) {
			wantFormat = "uri"
		}
		if p.Format != wantFormat {
			t.Errorf("%s: format %q, want %q", at, p.Format, wantFormat)
		}
		if !reflect.DeepEqual(p.Default, b.Default) || p.Pattern != b.Pattern || !reflect.DeepEqual(p.Enum, b.Enum) ||
			!reflect.DeepEqual(consts(p), consts(b)) || !reflect.DeepEqual(p.Minimum, b.Minimum) ||
			!reflect.DeepEqual(p.Maximum, b.Maximum) || !reflect.DeepEqual(p.MaxLength, b.MaxLength) || p.Unique != b.Unique {
			t.Errorf("%s: %+v, the built-in's %+v", at, p, b)
		}
		if len(p.Required) > 0 {
			t.Errorf("%s: required", at)
		}
		if (p.Items == nil) != (b.Items == nil) {
			t.Errorf("%s: items differ", at)
		} else if p.Items != nil {
			same(at+"[]", p.Items, b.Items)
		}
	}
	for k, p := range pkg.Properties {
		same(k, p, builtin.Properties[k])
	}
}

// The manifest keeps the built-in's contract (extmgr's voiceManifest: the id, both contributions' ids, the secrets'
// names: key, tts_key and the avatar's three) and asks for scoped permissions only: the five hub scopes of #17851
// (TestVoiceRoutesNeedOnlyTheVoiceScopes in the hub) and style.read for the tone card a call speaks with (tone.go, GET
// /api/v1/style/resolve), never hub_api; outbound access to the addresses the owner writes in url, tts_url,
// avatar_url and avatar_room_url (http and ws allowed too); the agent.changed event in place of the apps' socket.
// engines.persona is the first build with the style.read scope (nwverse/persona#28422, merged at 2026-12-10T12:04:13Z,
// after the three host changes S1 #17859, M3 #17856 and S1b #17894): a hub refuses a manifest naming a scope it does
// not know. Build numbers are UTC YYYYMMDDHHMM build times.
func TestManifestMatchesBuiltinContract(t *testing.T) {
	var m struct {
		ID      string `json:"id"`
		Version string `json:"version"`
		Engines struct {
			Protocol int    `json:"extension_protocol"`
			Persona  string `json:"persona"`
		} `json:"engines"`
		Runtime struct {
			HTTP    bool              `json:"http"`
			RPC     string            `json:"rpc"`
			Command map[string]string `json:"command"`
		} `json:"runtime"`
		Activation  []string `json:"activation_events"`
		Permissions struct {
			HubAPI  *bool    `json:"hub_api"`
			Hub     []string `json:"hub"`
			Network []string `json:"network"`
		} `json:"permissions"`
		Contributes map[string][]struct {
			ID        string   `json:"id"`
			Subscribe []string `json:"subscribe"`
		} `json:"contributes"`
		Secrets []struct {
			Name     string `json:"name"`
			Required bool   `json:"required"`
		} `json:"secrets"`
	}
	if err := json.Unmarshal(authorManifest, &m); err != nil {
		t.Fatal(err)
	}
	if m.ID != voice.ExtensionID || m.Version != "1.1.7" || m.Engines.Protocol != 1 {
		t.Fatalf("id %q version %q protocol %d", m.ID, m.Version, m.Engines.Protocol)
	}
	build, ok := strings.CutPrefix(m.Engines.Persona, ">=")
	if n, err := strconv.ParseInt(build, 10, 64); !ok || err != nil || n < 202612101205 {
		t.Errorf("engines.persona %q: the first build with style.read is 202612101205", m.Engines.Persona)
	}
	if !m.Runtime.HTTP || m.Runtime.RPC == "none" || len(m.Runtime.Command) != 4 || !slices.Equal(m.Activation, []string{"on_startup"}) {
		t.Errorf("runtime %+v, activation %v: the protocol (events need it) and the API on the hub's socket", m.Runtime, m.Activation)
	}
	for _, p := range []string{"linux-amd64", "linux-arm64", "darwin-amd64", "darwin-arm64"} {
		if m.Runtime.Command[p] != "bin/voice-"+p {
			t.Errorf("runtime.command[%s] = %q", p, m.Runtime.Command[p])
		}
	}
	if m.Permissions.HubAPI != nil {
		t.Error("permissions.hub_api: the package runs on named scopes only")
	}
	if want := []string{"kb.read", "agents.read", "agents.control", "machines.read", "assistant.ask", "style.read"}; !slices.Equal(m.Permissions.Hub, want) {
		t.Errorf("permissions.hub %v, want %v", m.Permissions.Hub, want)
	}
	var want []string
	for _, f := range networkFields {
		want = append(want, "config:"+f+":http")
	}
	if !slices.Equal(m.Permissions.Network, want) {
		t.Errorf("permissions.network %v, want %v", m.Permissions.Network, want)
	}
	ids := func(point string) []string {
		var out []string
		for _, it := range m.Contributes[point] {
			out = append(out, it.ID)
		}
		return out
	}
	if !slices.Equal(ids("voice"), []string{"voice"}) || !slices.Equal(ids("transcription"), []string{voice.TranscriptionContribution}) {
		t.Errorf("contributions voice %v transcription %v: the built-in's ids", ids("voice"), ids("transcription"))
	}
	if ev := m.Contributes["events"]; len(ev) != 1 || ev[0].ID != "runs" || !slices.Equal(ev[0].Subscribe, []string{"agent.changed"}) {
		t.Errorf("contributes.events %+v", ev)
	}
	if len(m.Contributes) != 3 {
		t.Errorf("contributes %v: voice, transcription and events only", m.Contributes)
	}
	var names []string
	for i, s := range m.Secrets {
		names = append(names, s.Name)
		if s.Required != (i == 0) {
			t.Errorf("secrets %+v: only key is required", m.Secrets)
		}
	}
	if want := []string{"key", "tts_key", "avatar_key", "avatar_room_api_key", "avatar_room_api_secret"}; !slices.Equal(names, want) {
		t.Errorf("secrets %v, the built-in's names in its order %v", names, want)
	}
}

// The translations name only settings, choices and secrets the manifest has, and translate every one of them into
// English and Japanese (the manifest's own text is the Simplified Chinese, which the hub shows for zh-Hans): a title
// for each, a description where the manifest has one, every choice of a field with choices.
func TestTranslationsNameTheManifestsFields(t *testing.T) {
	var m struct {
		Configuration struct {
			Properties map[string]struct {
				Description string `json:"description"`
				OneOf       []struct {
					Const string `json:"const"`
				} `json:"oneOf"`
			} `json:"properties"`
		} `json:"configuration"`
		Secrets []struct {
			Name        string `json:"name"`
			Description string `json:"description"`
		} `json:"secrets"`
	}
	if err := json.Unmarshal(authorManifest, &m); err != nil {
		t.Fatal(err)
	}
	type text struct {
		Title, Description string
		Choices            map[string]string
	}
	for _, lang := range []string{"en", "ja"} {
		raw, err := os.ReadFile("l10n/" + lang + ".json")
		if err != nil {
			t.Fatal(err)
		}
		var tr struct {
			Name, Description string
			Configuration     map[string]text `json:"configuration"`
			Secrets           map[string]text `json:"secrets"`
		}
		if err := json.Unmarshal(raw, &tr); err != nil {
			t.Fatal(err)
		}
		if tr.Name == "" || tr.Description == "" {
			t.Errorf("%s: name %q description %q", lang, tr.Name, tr.Description)
		}
		for k := range tr.Configuration {
			if _, ok := m.Configuration.Properties[k]; !ok {
				t.Errorf("%s: configuration.%s is not a setting", lang, k)
			}
		}
		for k, p := range m.Configuration.Properties {
			v := tr.Configuration[k]
			if v.Title == "" || (p.Description != "") != (v.Description != "") {
				t.Errorf("%s: configuration.%s %+v", lang, k, v)
			}
			var want, got []string
			for _, c := range p.OneOf {
				want = append(want, c.Const)
			}
			for c, label := range v.Choices {
				if label != "" {
					got = append(got, c)
				}
			}
			slices.Sort(want)
			slices.Sort(got)
			if !slices.Equal(want, got) {
				t.Errorf("%s: configuration.%s choices %v, the manifest's %v", lang, k, got, want)
			}
		}
		var names []string
		for _, s := range m.Secrets {
			names = append(names, s.Name)
			if v := tr.Secrets[s.Name]; v.Title == "" || (s.Description != "") != (v.Description != "") {
				t.Errorf("%s: secrets.%s %+v", lang, s.Name, v)
			}
		}
		for k := range tr.Secrets {
			if !slices.Contains(names, k) {
				t.Errorf("%s: secrets.%s is not a secret", lang, k)
			}
		}
	}
}

// The program speaks the process protocol as the SDK's checks hold it to.
func TestProtocol(t *testing.T) {
	exttest.Check(t, authorManifest, exttest.Serve(t, voice.Program(version, manifest, log.New(io.Discard, "", 0))))
}
