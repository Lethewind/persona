// Package voice is the voice extension's program: full-duplex voice conversations in the app over a realtime service
// that speaks the GPT-Live wire. It is the Persona hub's former built-in voice program (`personad voice`,
// server/internal/modules/voice), ported as the official marketplace package: the hub starts it as any extension and
// relays /api/v1/extensions/voice/… to the HTTP server it serves on PERSONA_EXTENSION_SOCKET.
//
// Its upstream is the settings form's (provider custom): a /v1/live endpoint, its dialect, its key. The built-in also
// took hub.json's upstreams and a quota gateway's; those stay with the built-in. The rest of the program still works
// with a list of providers (models of all of them make one list, and the model the app picks decides which upstream a
// conversation goes to), so the ported code is the built-in's.
package voice

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/voice/internal/lazyre"
)

// Dialects of the GPT-Live wire.
const (
	// DialectLive: the public GPT-Live API (session.start, session.input_audio.append, session.delegation.created +
	// response.event{function_call}, session.commentary.append), also served by deployments that speak it for their
	// own models. Function tools are declared in the session.
	DialectLive = "live"
	// DialectCodex: what Codex speaks to gpt-live-1-codex (codex-rs "frameless bidi", OpenAI-Alpha: quicksilver=v2):
	// session.update, input_audio.append, delegation.created{item} and delegation.context.append. No function tools:
	// the model hands work over as delegations.
	DialectCodex = "codex"
	// DialectRealtime: the OpenAI Realtime v2 WebSocket wire (/v1/realtime, gpt-realtime / gpt-realtime-mini):
	// session.update, input_audio_buffer.append, response.audio.delta / response.output_audio.delta,
	// conversation.item.create and response.create.
	DialectRealtime = "realtime"
	// DialectVolc: Volcengine's realtime dialogue, Seeduplex (volc_wire.go, #1229): session.create, the key as
	// X-Api-Key, input_audio_buffer.append, conversation.item.create, response.function_call_arguments.done. Its upstream
	// comes from the Volcengine Speech extension's key, which the hub gives the built-in only: the settings form never
	// names it, so the package has the dialect's code but no upstream of it.
	DialectVolc = "volc"
)

// Config is the extension's configuration, made of its settings form and its secrets (Merge, docs/assistant/voice.md
// "Configurable GPT-Live upstream").
type Config struct {
	Providers []Provider `json:"providers"`
	// Default is the model a conversation uses when the app names none ("<provider>/<model>"); empty: the first
	// provider's default. Only hub.json set it for the built-in: the form has none, so here it is always empty.
	Default string `json:"default,omitempty"`
	// Owner is how the voice model calls the user; Notes is appended to its instructions.
	Owner string `json:"owner,omitempty"`
	Notes string `json:"notes,omitempty"`
	// ArchiveMachine, ArchiveDir are the built-in's call archive settings (#13249), kept so they survive an upgrade
	// and a rollback. This version writes no archive (the built-in's archive.go is not ported): that needs the hub's
	// file delivery, version 1.1.0.
	ArchiveMachine string `json:"archive_machine,omitempty"`
	ArchiveDir     string `json:"archive_dir,omitempty"`
	// Streaming TTS endpoint settings (#17843, tts_config.go): empty TTSURL leaves calls on the upstream's own audio.
	// TTSKey comes only from extension secrets (never JSON).
	TTSURL          string `json:"tts_url,omitempty"`
	TTSModel        string `json:"tts_model,omitempty"`
	TTSDefaultVoice string `json:"tts_default_voice,omitempty"`
	TTSSampleRate   int    `json:"tts_sample_rate,omitempty"`
	TTSKey          string `json:"-"`
	// The avatar stage's settings (#29340, avatar_config.go): empty AvatarURL leaves calls without an avatar. The
	// service's key and the room's API key and secret come only from extension secrets (never JSON).
	AvatarURL           string `json:"avatar_url,omitempty"`
	AvatarDialect       string `json:"avatar_dialect,omitempty"`
	AvatarID            string `json:"avatar_id,omitempty"`
	AvatarRoomURL       string `json:"avatar_room_url,omitempty"`
	AvatarVideo         string `json:"avatar_video,omitempty"`
	AvatarKey           string `json:"-"`
	AvatarRoomAPIKey    string `json:"-"`
	AvatarRoomAPISecret string `json:"-"`

	// Setup is what is missing before a conversation can start when no upstream is usable (SetupURLAndKey, SetupKey,
	// SetupURL); "" when one is. The plugin runs either way.
	Setup string `json:"-"`
	// Warnings are settings that were not taken (WarnArchiveDir, WarnTTSURL, WarnTTSModel, WarnTTSDefaultVoice,
	// WarnTTSSampleRate, and the avatar's WarnAvatar…).
	Warnings []string `json:"-"`

	tts    TTSEndpoint
	avatar AvatarEndpoint
}

// What a configuration without a usable upstream lacks (Config.Setup).
const (
	SetupURLAndKey = "url_and_key" // the form has neither the service's address nor its key
	SetupKey       = "key"         // the form has the address, not its key
	SetupURL       = "url"         // the form has a key but no address
)

// Settings that were not taken (Config.Warnings).
const (
	WarnArchiveDir = "archive_dir" // archive_dir is neither ~/… nor absolute: calls are not archived
)

// FormProvider is the id of the settings form's upstream: its models are "custom/<model>".
const FormProvider = "custom"

// Form is the extension's settings form (its manifest's configuration, the built-in's: extmgr/voice_extension.go in the
// hub): one upstream and how the model talks; the upstream's key is the extension's secret "key".
type Form struct {
	URL          string   `json:"url"`
	Name         string   `json:"name"`
	Dialect      string   `json:"dialect"`
	Models       []string `json:"models"`
	DefaultModel string   `json:"default_model"`
	InputRate    int      `json:"input_rate"`
	Owner        string   `json:"owner"`
	Notes        string   `json:"notes"`
	// ArchiveMachine, ArchiveDir: Config's (no archive is written: version 1.1.0).
	ArchiveMachine string `json:"archive_machine"`
	ArchiveDir     string `json:"archive_dir"`
	// Streaming TTS endpoint settings (#17843, tts_config.go).
	TTSURL          string `json:"tts_url"`
	TTSModel        string `json:"tts_model"`
	TTSDefaultVoice string `json:"tts_default_voice"`
	TTSSampleRate   int    `json:"tts_sample_rate"`
	// The avatar stage's settings (#29340, avatar_config.go).
	AvatarURL     string `json:"avatar_url"`
	AvatarDialect string `json:"avatar_dialect"`
	AvatarID      string `json:"avatar_id"`
	AvatarRoomURL string `json:"avatar_room_url"`
	AvatarVideo   string `json:"avatar_video"`
}

// Sources are where the extension's settings come from: its settings form, and Key, TTSKey and the avatar's its
// secrets, as initialize hands them over (docs/assistant/voice.md "How the extension receives config"). The built-in
// has three more, hub.json's entry, a quota gateway's upstream and Volcengine Speech's; they stay with the built-in.
type Sources struct {
	Form   json.RawMessage
	Key    string
	TTSKey string
	// The avatar's secrets (#29340): the service's key and the room's API key and secret.
	AvatarKey, AvatarRoomAPIKey, AvatarRoomAPISecret string
}

// Merge makes one configuration of the sources: the form's upstream (id custom) once it has an address and a key. No
// usable upstream is not an error: Setup says what is missing.
func Merge(s Sources) (Config, error) {
	var c Config
	var f Form
	if form := bytes.TrimSpace(s.Form); len(form) > 0 {
		if err := json.Unmarshal(form, &f); err != nil {
			return Config{}, fmt.Errorf("config: %w", err)
		}
	}
	c.Owner, c.Notes = f.Owner, f.Notes
	c.ArchiveMachine, c.ArchiveDir = strings.TrimSpace(f.ArchiveMachine), strings.TrimSpace(f.ArchiveDir)
	if err := c.validateArchive(); err != nil {
		return Config{}, err
	}
	c.TTSURL = strings.TrimSpace(f.TTSURL)
	c.TTSModel = strings.TrimSpace(f.TTSModel)
	c.TTSDefaultVoice = strings.TrimSpace(f.TTSDefaultVoice)
	c.TTSSampleRate = f.TTSSampleRate
	// The tts_key secret is bound to the settings form's tts_url origin; only attach it when the form supplies tts_url.
	if c.TTSURL != "" {
		c.TTSKey = strings.TrimSpace(s.TTSKey)
	}
	c.validateTTS()
	// The avatar is the form's only: its secrets are the extension's.
	c.AvatarURL, c.AvatarDialect, c.AvatarID, c.AvatarRoomURL, c.AvatarVideo = f.AvatarURL, f.AvatarDialect, f.AvatarID, f.AvatarRoomURL, f.AvatarVideo
	c.AvatarKey, c.AvatarRoomAPIKey, c.AvatarRoomAPISecret = s.AvatarKey, s.AvatarRoomAPIKey, s.AvatarRoomAPISecret
	c.validateAvatar()
	if f.URL != "" && s.Key != "" {
		p := Provider{ID: FormProvider, Name: f.Name, URL: f.URL, Dialect: f.Dialect, Key: s.Key, Models: f.Models,
			DefaultModel: f.DefaultModel, InputRate: f.InputRate}
		if err := p.validate(); err != nil {
			return Config{}, fmt.Errorf("settings form: %w", err)
		}
		c.Providers = append(c.Providers, p)
	}
	if len(c.Providers) == 0 {
		switch {
		case f.URL == "" && s.Key != "":
			c.Setup = SetupURL
		case f.URL != "":
			c.Setup = SetupKey
		default:
			c.Setup = SetupURLAndKey
		}
	}
	return c, nil
}

// FromSettings is the configuration of the settings and secrets initialize hands over (Init.Config, Init.Secrets).
func FromSettings(form json.RawMessage, secrets map[string]string) (Config, error) {
	return Merge(Sources{Form: form, Key: secrets["key"], TTSKey: secrets["tts_key"],
		AvatarKey: secrets["avatar_key"], AvatarRoomAPIKey: secrets["avatar_room_api_key"],
		AvatarRoomAPISecret: secrets["avatar_room_api_secret"]})
}

// Provider is one upstream realtime service.
type Provider struct {
	ID      string `json:"id"`             // a-z0-9_-, the prefix of its model ids
	Name    string `json:"name,omitempty"` // shown after the model's name when there are several providers
	URL     string `json:"url"`            // the session socket: wss://<host>/v1/live
	Dialect string `json:"dialect,omitempty"`
	// The credential, sent as Authorization: Bearer: the extension's secret "key". (The built-in's key_file,
	// key_command and ssh were hub.json's only.)
	Key string `json:"key,omitempty"`
	// Models offered; empty lists the service's own (live: GET <url>/models) or the dialect's default.
	Models       []string `json:"models,omitempty"`
	DefaultModel string   `json:"default_model,omitempty"`
	// Tools (live dialect): declare Persona's function tools in session.start. Some services hand work over only
	// through a declared function (docs/lessons/voice.md "Other behavior"); the public GPT-Live API refuses
	// session.tools, and without them the model's client delegations go to the Persona main conversation, as with the
	// codex dialect. Unset (the settings form's upstream, #1420) is auto: declared, and a service that refuses them as
	// it starts the session gets the session again without them, which the plugin then remembers for that provider.
	// true or false (hub.json's, for the built-in; tests here) decides it, with no fallback.
	Tools *bool `json:"tools,omitempty"`
	// InputRate is the microphone's sample rate (16000 or 24000); 0 is the dialect's (live 16000, codex 24000).
	InputRate int `json:"input_rate,omitempty"`
}

var (
	providerIDPattern = lazyre.New(`^[a-z0-9][a-z0-9_-]{0,31}$`)
	modelPattern      = lazyre.New(`^[A-Za-z0-9][A-Za-z0-9_.:-]{0,127}$`)
	voicePattern      = lazyre.New(`^[A-Za-z0-9][A-Za-z0-9_.:-]{0,127}$`)
)

// cleanArchiveDir normalizes a non-empty archive_dir (~, ~/…, or /…) for remote file writes.
// It returns "", false when d is relative or contains any ".." path segment.
func cleanArchiveDir(d string) (string, bool) {
	d = strings.TrimSpace(d)
	var root, rest string
	switch {
	case d == "~":
		return "~", true
	case strings.HasPrefix(d, "~/"):
		root, rest = "~", d[2:]
	case strings.HasPrefix(d, "/"):
		root, rest = "/", d[1:]
	default:
		return "", false
	}
	var parts []string
	for _, seg := range strings.Split(rest, "/") {
		switch seg {
		case "", ".":
			continue
		case "..":
			return "", false
		default:
			parts = append(parts, seg)
		}
	}
	if len(parts) == 0 {
		return root, true
	}
	if root == "/" {
		return "/" + strings.Join(parts, "/"), true
	}
	return "~/" + strings.Join(parts, "/"), true
}

// validateArchive: the archive's folder is in the home (~ or ~/…) or absolute, with no ".." segments, as the
// computer's file writes take it; any other turns the archive off (WarnArchiveDir) and leaves the rest of the
// configuration as it is.
func (c *Config) validateArchive() error {
	c.ArchiveMachine, c.ArchiveDir = strings.TrimSpace(c.ArchiveMachine), strings.TrimSpace(c.ArchiveDir)
	if c.ArchiveDir == "" {
		return nil
	}
	clean, ok := cleanArchiveDir(c.ArchiveDir)
	if !ok {
		c.ArchiveMachine, c.ArchiveDir = "", ""
		c.Warnings = append(c.Warnings, WarnArchiveDir)
		return nil
	}
	c.ArchiveDir = clean
	return nil
}

// validate checks one upstream and fills in its dialect.
func (p *Provider) validate() error {
	if !providerIDPattern.MatchString(p.ID) {
		return fmt.Errorf("config: provider id %q: a-z0-9_-, at most 32", p.ID)
	}
	if p.Dialect == "" {
		if u, err := url.Parse(p.URL); err == nil && strings.HasSuffix(strings.TrimRight(u.Path, "/"), "/realtime") {
			p.Dialect = DialectRealtime
		} else {
			p.Dialect = DialectLive
		}
	}
	if p.Dialect != DialectLive && p.Dialect != DialectCodex && p.Dialect != DialectRealtime && p.Dialect != DialectVolc {
		return fmt.Errorf("config: provider %s: dialect %q (live, codex, realtime or volc)", p.ID, p.Dialect)
	}
	if !strings.HasPrefix(p.URL, "wss://") && !strings.HasPrefix(p.URL, "ws://") {
		return fmt.Errorf("config: provider %s: url must be ws:// or wss://", p.ID)
	}
	if p.InputRate != 0 && p.InputRate != 16000 && p.InputRate != 24000 {
		return fmt.Errorf("config: provider %s: input_rate is 16000 or 24000", p.ID)
	}
	for _, m := range append(slices.Clone(p.Models), p.DefaultModel) {
		if m != "" && !modelPattern.MatchString(m) {
			return fmt.Errorf("config: provider %s: model %q", p.ID, m)
		}
	}
	return nil
}

func (p *Provider) name() string {
	if p.Name != "" {
		return p.Name
	}
	return p.ID
}

// toolsMode is whether the provider's sessions declare Persona's function tools, and whether that is auto (Tools
// unset): only then does a session the service refuses them on start again without them (connect).
func (p *Provider) toolsMode() (declare, auto bool) {
	switch {
	case p.Dialect != DialectLive && p.Dialect != DialectRealtime && p.Dialect != DialectVolc:
		return false, false
	case p.Tools == nil:
		return true, true
	}
	return *p.Tools, false
}

func (p *Provider) inputRate() int {
	switch {
	case p.InputRate != 0:
		return p.InputRate
	case p.Dialect == DialectCodex || p.Dialect == DialectRealtime:
		return 24000
	default:
		return 16000
	}
}

// defaultModel is the provider's own default: configured, else the first configured, else the dialect's.
func (p *Provider) defaultModel() string {
	switch {
	case p.DefaultModel != "":
		return p.DefaultModel
	case len(p.Models) > 0:
		return p.Models[0]
	case p.Dialect == DialectCodex:
		return "gpt-live-1-codex"
	case p.Dialect == DialectRealtime:
		return "gpt-realtime"
	case p.Dialect == DialectVolc:
		return volcModel
	}
	return ""
}

// splitModel parses "<provider>/<model>".
func splitModel(id string) (provider, model string, ok bool) {
	provider, model, ok = strings.Cut(id, "/")
	return provider, model, ok && providerIDPattern.MatchString(provider) && modelPattern.MatchString(model)
}
