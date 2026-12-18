package hub

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/managerconf"
	"github.com/nwverse/persona/server/internal/update"

	"github.com/mdp/qrterminal/v3"

	"github.com/nwverse/persona/server/internal/proto"
)

type MachineConfig struct {
	// OwnerRequired prevents a dedicated local entry from falling back to the
	// carrier when its separately persisted ownership is missing or unavailable.
	OwnerRequired bool   `json:"owner_required,omitempty"`
	ID            string `json:"id"`
	Name          string `json:"name"`
	// Trust is a retired legacy hub.json field ("personal" / "work"); kept so existing configs keep loading and are
	// treated as ordinary personal computers.
	Trust string `json:"trust,omitempty"`
	// Kind: local | service (the hub dials the computer's connector, service.go) | link (the computer's persona-link
	// dials the hub, link.go) | ssh | tailcat (tailcat only, no ssh). ssh and tailcat are kept for hub.json files that
	// have them (docs/archive/operations/plan-hub-center.md 4).
	Kind    string `json:"kind"`
	SSHHost string `json:"ssh_host,omitempty"`
	// Address is a service computer's connector, host:port (its pin and credential are in Postgres); Proxy an optional
	// socks5://host:port the hub dials it through (a computer reachable only from behind another machine).
	Address string `json:"address,omitempty"`
	Proxy   string `json:"proxy,omitempty"`
	// TailcatAddr is the machine's tailcat address (`personad node tailcat init` there): the way in when ssh does not
	// work, e.g. a computer behind NAT (tailcat.go, docs/server/server.md "tailcat hole punching"). A secret, like the token.
	TailcatAddr string `json:"tailcat_addr,omitempty"`
	Icon        string `json:"icon,omitempty"`
	// RemoteBin is the personad path on the remote machine (default ~/.persona/bin/personad).
	RemoteBin string `json:"remote_bin,omitempty"`
	// ClaudeConfigDirs are Claude Code config directories (CLAUDE_CONFIG_DIR of launchers) besides ~/.claude to look
	// in for sessions; those of running claudes are found by themselves. "~/" is the remote home.
	ClaudeConfigDirs []string            `json:"claude_config_dirs,omitempty"`
	CodexDiscovery   *bool               `json:"codex_discovery,omitempty"`
	CodexHomes       []string            `json:"codex_homes,omitempty"`
	CodexServers     []proto.CodexServer `json:"codex_servers,omitempty"`
	// Launchers adds configured wrappers or overrides the type reported by the node.
	Launchers []assistantwire.ConfiguredLauncher `json:"launchers,omitempty"`
	// LauncherRecovery bounds rediscovery of a missing Assistant launcher and names its only permitted substitutes.
	LauncherRecovery *assistantwire.LauncherRecovery `json:"launcher_recovery,omitempty"`
	// Botmux false: the machine's node does not list botmux's sessions and never runs botmux (docs/integrations/engines.md "botmux");
	// unset lists them, as before.
	Botmux *bool `json:"botmux,omitempty"`
	// PersonaStartedSessionsOnly limits Agents listings to sessions started by Persona on this computer.
	PersonaStartedSessionsOnly bool `json:"persona_started_sessions_only,omitempty"`
	// HerdrAutostart false: the machine's node never starts herdr's server itself when it is not running
	// (docs/integrations/engines.md "When herdr is not running"); unset starts it when needed.
	HerdrAutostart *bool `json:"herdr_autostart,omitempty"`
	// HerdrAutoinstall true: when the machine has no herdr, the node's own starts (at node start, before a start or
	// resume) install the pinned herdr first (docs/integrations/engines.md "When herdr is not installed"); unset only the Agents list's "Start" does.
	HerdrAutoinstall bool `json:"herdr_autoinstall,omitempty"`
	// ClaudeGlobalHooks true: the machine's node puts report-only hooks into its default claude config directory's
	// settings.json, so the sessions Persona did not start report their turns and cards too (docs/integrations/claude-integration.md
	// "Global report-only hooks"). Off unless set; false (or removing the key) takes them out again.
	ClaudeGlobalHooks bool `json:"claude_global_hooks,omitempty"`
	// UsageWindows false: the machine's node does not read the agents' subscription rate-limit windows (Codex's
	// rollouts, a Claude Code status line drop) and the manager does not ask it (docs/server/usage-windows.md, #2432); unset
	// reads them. hub.json's usage section (the account-pool gateways) is the manager's: it reads and writes it itself.
	UsageWindows *bool `json:"usage_windows,omitempty"`

	// ClaudeStartDir is the CLAUDE_CONFIG_DIR the agents Persona starts with plain claude use on this machine, for a
	// computer whose claude is logged in under a profile directory rather than ~/.claude (#1459); "~/" is the remote
	// home. Unset, claude uses its default. Launchers (a ~/.zshrc alias, a managed one) keep their own.
	ClaudeStartDir string `json:"claude_start_dir,omitempty"`
	// InboxDir is where files sent to this machine to keep land (dest=inbox, phone to computer and computer to
	// computer, docs/protocol/file-transfer.md): "~/" is the remote home, or an absolute folder in it. Unset,
	// proto.DefaultInboxDir. The node refuses a folder the phone may not write to.
	InboxDir string `json:"inbox_dir,omitempty"`
	// ExtraPath are directories the machine's node puts in front of its PATH, for the tools a service's PATH lacks
	// (#10127): "~/" is the remote home, or absolute. The node adds mise's and asdf's shims by itself.
	ExtraPath []string `json:"extra_path,omitempty"`
}

// NodePackagesConfig is where the manager fetches the node builds for the computers that the hub has none of its own
// for (docs/operations/node-update.md "Node packages", docs/operations/docker.md "Node builds"): URL is a release's dl/ (a mirror of the
// publisher's), "" the hub build's own update URL, "off" never; Proxy an http://[user:pass@]host:port proxy for it
// (internal/netproxy; "" direct, the environment's proxies are not used).
type NodePackagesConfig struct {
	URL   string `json:"url,omitempty"`
	Proxy string `json:"proxy,omitempty"`
}

// UpdateConfig is where the hub looks for its own releases (docs/operations/hub-update.md "Update source"): URL a
// release's download directory (latest.json and the files it lists, e.g. a GitHub repository's
// releases/latest/download) in place of the one the build was made with; "" that one. Proxy an
// http://[user:pass@]host:port proxy for the update's checks and downloads only (internal/netproxy); "" the
// environment's, as before.
type UpdateConfig struct {
	URL         string                    `json:"url,omitempty"`
	Proxy       string                    `json:"proxy,omitempty"`
	Development *update.DevelopmentConfig `json:"development,omitempty"`
}

// TailcatConfig: DERPMapURL is a DERP map of your own relays (a derper) instead of Tailscale's public ones; the nodes
// were set up with the same (`personad node tailcat init --derp-map-url`).
type TailcatConfig struct {
	DERPMapURL string `json:"derp_map_url,omitempty"`
}

// AssistantProfile is the hub's part of hub.json's assistant section; owner, notes, machine and launcher are the
// manager's, in its manager.json (internal/managerconf).
type AssistantProfile struct {
	// External: the assistant's process (personad assistant) runs elsewhere and connects with a token of its own
	// (personad hub assistant-token); the hub does not start one (assistant_process.go).
	External bool `json:"external,omitempty"`
	// Mode is how the built-in manager runs on this machine: "child" (or "", the default) the hub starts it beside
	// itself; "service" it is a service of its own (persona-manager assistant), bound to this hub once with a
	// one-time code (`persona-hub manager-code`, `persona-manager join --builtin`): the hub neither starts it nor gives
	// it a new token (docs/assistant/managers.md "The built-in manager as its own service").
	Mode string `json:"mode,omitempty"`
	// assistant.persona_view and assistant.html_views are no longer read: the assistant's cards, HTML ones included,
	// are always on (#5509, docs/assistant/assistant-views.md "Prompts"); sayRetiredKeys logs a hub.json that still has them.
}

// Built-in manager modes (AssistantProfile.Mode).
const (
	AssistantModeChild   = "child"
	AssistantModeService = "service"
)

// StartsBuiltin: the hub starts the built-in manager itself (and hands it a new token at every start), neither
// external nor a service of its own. A mode it does not know (one a later version added) starts none: never two.
func (p AssistantProfile) StartsBuiltin() bool {
	return !p.External && (p.Mode == "" || p.Mode == AssistantModeChild)
}

// ServiceBound: the built-in manager is a service of its own bound with a one-time code (assistant.mode service,
// not external): the only mode its code is made and traded in.
func (p AssistantProfile) ServiceBound() bool {
	return !p.External && p.Mode == AssistantModeService
}

type SharingConfig struct {
	PublicOrigin string `json:"public_origin,omitempty"`
	// IngressKey authenticates only loopback sharing-ingress peer IPs, never content or management access.
	IngressKey string `json:"ingress_key,omitempty"`
}

type Config struct {
	// AutoUpdateNodes explicitly opts into fleet upgrades after Hub updates and node reconnects.
	AutoUpdateNodes bool `json:"auto_update_nodes,omitempty"`
	// ScreenLinkOff: the hub never selects the live screen's session subprotocol (#6398, askScreenLink), so every live
	// screen stays on the plain relay whatever the apps and nodes support: a switch for the hub's operator, read at
	// start, for when direct routes misbehave and an app release would take too long.
	ScreenLinkOff bool `json:"screen_link_off,omitempty"`
	// Name is what people see this hub as (hubName); empty: its machine's host name.
	Name string `json:"name,omitempty"`
	// InitialLocale is the account-wide user language until a first full device seeds it or the explicit
	// account-language setting changes it (locale.go, locale_http.go, #5519): the language the installer ran in,
	// written by a new install's `personad hub setup`. Once Postgres user_locale exists it means nothing; empty, or a
	// language the hub does not know, is zh-Hans as before.
	InitialLocale i18n.Lang `json:"initial_locale,omitempty"`
	// ShutdownTimeoutSeconds bounds the entire shutdown, including pool closure (default 8; policy, not a latency measurement).
	ShutdownTimeoutSeconds int              `json:"shutdown_timeout_seconds,omitempty"`
	Listen                 string           `json:"listen"`
	Token                  string           `json:"token"`
	PublicURL              string           `json:"public_url"`
	Sharing                *SharingConfig   `json:"sharing,omitempty"`
	Artifacts              *ArtifactsConfig `json:"artifacts,omitempty"`
	// DatabaseURL points at the Postgres container (scripts/deploy/deploy.sh creates it and fills this in).
	DatabaseURL string `json:"database_url"`
	// The manager's own sections (managerconf.Moved: the connectors, extensions, bots, mail sign-ins, Lark, usage
	// sources, ai, inbox, kb, agents, hook_timeout_minutes and assistant.owner / notes / machine / launcher) are in
	// its manager.json now (docs/operations/config.md "manager.json"): the hub reads none of them, and an older hub.json's copies
	// stay as they were.
	Machines []MachineConfig `json:"machines"`
	// DevicesOwner carries machines that have no explicit manager. Empty uses the built-in Assistant identity.
	DevicesOwner string `json:"devices_owner,omitempty"`
	// UIPlacementsOwner carries this hub's public layout settings. Empty uses the built-in Assistant identity.
	UIPlacementsOwner string `json:"ui_placements_owner,omitempty"`
	// Assistant personalizes the chat tab's assistant (its CLAUDE.md): whose assistant it is and anything it should
	// know about them and their setup (where code lives, which skills reach work data, machines to stay out of).
	Assistant AssistantProfile `json:"assistant"`
	// Notify tunes when "finished" pushes go out (notify.go); which ones a device gets is its own setting.
	Notify NotifyConfig `json:"notify,omitempty"`
	// InterceptReaders lists the extension IDs whose tokens may read GET /api/v1/push/intercepts, on top of the
	// notify scope. Full credentials always may; an extension token not on this list is refused even with notify.
	InterceptReaders []string `json:"intercept_readers,omitempty"`
	// Public is how the hub is reached from outside its LAN: TLS, the addresses it hands out (config_public.go).
	Public PublicConfig `json:"public,omitempty"`
	// Preview configures optional isolated wildcard-subdomain origins for web dev-server previews (config_preview.go).
	Preview PreviewConfig `json:"preview,omitzero"`
	// SandboxOrigin optionally configures a strictly cross-origin Lane 2C proxy origin for third-party SEP-1865
	// MCP Apps on pure Web browsers (config_sandbox.go). Empty (default) keeps zero-config single-domain mode.
	SandboxOrigin string `json:"sandbox_origin,omitempty"`

	Security SecurityConfig `json:"security,omitempty"`
	// Admin is who may open the admin UI (docs/operations/admin.md).
	Admin AdminConfig `json:"admin,omitempty"`
	// Tailcat tunes reaching machines over tailcat (tailcat.go).
	Tailcat TailcatConfig `json:"tailcat,omitempty"`
	// NodePackages is where node builds the hub has none of come from.
	NodePackages NodePackagesConfig `json:"node_packages,omitzero"`
	// Update is where the hub's own releases come from, and through which proxy (selfupdate_source.go).
	Update UpdateConfig `json:"update,omitzero"`
	// Mesh tunes the links to other hubs (docs/server/mesh.md, config_mesh.go).
	Mesh MeshConfig `json:"mesh,omitempty"`
	// Link tunes the heartbeat with the computers' Persona Links (config_link.go, docs/operations/link.md "Heartbeat").
	Link LinkConfig `json:"link,omitzero"`
	// Telemetry holds OTEL_* settings by their names, under the environment's (telemetry.Start): off without an endpoint.
	Telemetry map[string]string `json:"telemetry,omitempty"`
	// Personas tunes the looks: whose level a tiered look shows (persona_tiers.go, docs/apple/persona.md).
	Personas PersonasConfig `json:"personas,omitempty"`

	dir string
}

func dataDir() string {
	home, _ := os.UserHomeDir()
	return identity.DataDir(home)
}

func defaultLocalMachine() MachineConfig {
	host, _ := os.Hostname()
	short := strings.Split(host, ".")[0]
	return MachineConfig{ID: short, Name: short, Kind: "local", Icon: "server"}
}

// defaultConfig is what a first run writes to ~/.persona/hub.json: this machine only, reachable by its host name.
// Other machines (ssh), the public URL and the assistant's notes are filled in there (docs/operations/config.md). With
// PERSONA_LOCAL_NODE=0 (the Docker image, docs/operations/docker.md) there is no machine at all: the hub's own has no herdr or
// claude to drive, every computer is added to hub.json.
func defaultConfig() *Config {
	host, _ := os.Hostname()
	machines := []MachineConfig{defaultLocalMachine()}
	if identity.Getenv("PERSONA_LOCAL_NODE") == "0" {
		machines = []MachineConfig{}
	}
	return &Config{
		Listen:    ":18660",
		Token:     randomHex(24),
		PublicURL: fmt.Sprintf("http://%s:18660", host),
		Machines:  machines,
	}
}

// envOverrides are settings the environment gives over hub.json's, e.g. a compose file's (docs/operations/docker.md): the
// database's address and the hub's own address and port. Never written back to the file.
var envOverrides = []struct {
	name string
	to   func(*Config) *string
}{
	{"PERSONA_DATABASE_URL", func(c *Config) *string { return &c.DatabaseURL }},
	{"PERSONA_PUBLIC_URL", func(c *Config) *string { return &c.PublicURL }},
	{"PERSONA_LISTEN", func(c *Config) *string { return &c.Listen }},
	{"PERSONA_NODE_PACKAGES", func(c *Config) *string { return &c.NodePackages.URL }}, // a compose file's mirror, or off
}

func (c *Config) applyEnv() {
	for _, e := range envOverrides {
		if v := identity.Getenv(e.name); v != "" {
			*e.to(c) = v
		}
	}
	if v := strings.TrimSpace(identity.Getenv("PERSONA_ALLOW_READONLY_SESSIONS")); v != "" {
		enabled, err := strconv.ParseBool(v)
		c.Security.AllowReadOnlySessions = err == nil && enabled
	}
}

// LoadConfig reads ~/.persona/hub.json for the hub's own start (and the programs that run beside it in its container). On
// the first run it creates the file with defaults and a fresh token; a file written before that run (scripts/deploy/db.sh
// puts only database_url in it) gets a token, or every start would make up a different one. Commands that only talk to a
// hub already running here use runningHubConfig, which never writes.
func LoadConfig() (*Config, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	dir, err := identity.PrepareHome(home)
	if err != nil {
		return nil, err
	}
	cfg, err := readConfigFile(dir)
	if errors.Is(err, errNoHubJSON) || errors.Is(err, errNoHubToken) {
		if err := initConfigFile(dir); err != nil {
			return nil, err
		}
		return readConfigFile(dir)
	}
	return cfg, err
}

// runningHubConfig is hub.json for the commands that only talk to the hub running on this machine (pair, peer,
// manager-code, assistant-token). It never writes, not even the state directory: a hub.json one of them made would make
// a later `persona-hub setup` take this machine for a hub that has already run (setup_config.go, config).
func runningHubConfig() (*Config, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	return readConfigFile(identity.DataDir(home))
}

var (
	errNoHubJSON  = errors.New("set this machine up as the hub first: persona-hub setup (or personad hub setup)")
	errNoHubToken = errors.New("the hub has not started with this hub.json yet: start it, or set this machine up as " +
		"the hub with persona-hub setup (or personad hub setup)")
)

// readConfigFile is <dir>/hub.json over the defaults, with the environment's overrides. It never writes content: a
// missing file is errNoHubJSON, one without a token errNoHubToken (LoadConfig fills both in). A file copied in by
// hand keeps cp's 0644, so on every read it is made the owner's only the way tunnel.readJSON does: the file holds the
// master token and the database password, and every load path (the hub's start and the commands that only talk to a
// running hub) goes through here. On Windows POSIX permission bits do not apply, so the mode checks in the callers'
// tests are gated on GOOS.
func readConfigFile(dir string) (*Config, error) {
	path := filepath.Join(dir, "hub.json")
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil, fmt.Errorf("no %s: %w", path, errNoHubJSON)
	}
	if err != nil {
		return nil, err
	}
	if fi, err := os.Stat(path); err == nil && fi.Mode().Perm()&0o077 != 0 {
		if err := os.Chmod(path, 0o600); err != nil {
			return nil, fmt.Errorf("%s is readable by others and cannot be made private: %w", path, err)
		}
	}
	cfg := defaultConfig()
	cfg.Token = "" // the file's, never one made up here
	if err := json.Unmarshal(b, cfg); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	raw, err := parseJSONObject(b)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	if _, ok := raw.Get("token"); !ok {
		return nil, fmt.Errorf("%s has no token: %w", path, errNoHubToken)
	}
	for i := range cfg.Machines {
		// Legacy machines[].trust entries ("work", "personal") load cleanly and are treated as personal computers.
		cfg.Machines[i].Trust = ""
	}
	cfg.applyEnv()
	if cfg.Token == "" {
		return nil, fmt.Errorf("%s: token is empty", path)
	}
	cfg.dir = dir
	return cfg, nil
}

// errHubJSONKept ends an edit of hub.json with nothing to change: editHubJSON then writes nothing.
var errHubJSONKept = errors.New("hub.json kept as it is")

// initConfigFile gives <dir>/hub.json what the hub's first run needs, as every other edit of it is made (editHubJSON:
// under the directory's lock, a temporary file renamed over the old one, mode 0600): none yet gets defaultConfig, one
// without a token (db.sh's, the only copy of the database password) gets a token and keeps everything else, so a key it
// leaves out (machines: the hub's default computer at every start) stays out. A token another process wrote in the
// meantime is kept.
func initConfigFile(dir string) error {
	err := editHubJSON(dir, func(o *jsonObject) error {
		if _, ok := o.Get("token"); ok {
			return errHubJSONKept
		}
		if _, err := os.Stat(filepath.Join(dir, "hub.json")); err == nil {
			return o.Set("token", randomHex(24)) // as defaultConfig makes it
		} else if !os.IsNotExist(err) {
			return err
		}
		out, err := marshalNoEscape(defaultConfig())
		if err != nil {
			return err
		}
		defaults, err := parseJSONObject(out)
		if err != nil {
			return err
		}
		return fillMissing(o, defaults)
	})
	if errors.Is(err, errHubJSONKept) {
		return nil
	}
	return err
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// PairURL is what the app's QR scanner understands.
func (c *Config) PairURL() string {
	return "persona://pair?" + url.Values{"url": {c.PublicURL}, "token": {c.Token}}.Encode()
}

// Pair prints a pairing QR code for the app (`personad hub pair`); ctx is the command's (Ctrl-C ends the wait for the hub).
func Pair(ctx context.Context, legacy bool, android ...bool) error {
	cfg, err := runningHubConfig()
	if err != nil {
		return err
	}
	return cfg.printPair(ctx, legacy, os.Stdout, android...)
}

func (c *Config) printPair(ctx context.Context, legacy bool, out io.Writer, android ...bool) error {
	l := i18n.Terminal()
	withAndroid := len(android) > 0 && android[0]
	if legacy && withAndroid {
		return errors.New(i18n.T(l, "hub-cli.pair_android_legacy_conflict"))
	}
	if legacy {
		writePair(out, c)
		return nil
	}
	p, err := c.requestPairCode(ctx)
	if err != nil {
		return err
	}
	fmt.Fprint(out, i18n.T(l, "hub-cli.pair_normal_intro", i18n.Args{"address": p.URL, "link": p.PairURL}))
	qrterminal.GenerateHalfBlock(p.PairURL, qrterminal.L, out)
	fmt.Fprint(out, i18n.T(l, "hub-cli.pair_normal_expires", i18n.Args{"expires": p.ExpiresAt.UTC().Format(time.RFC3339)}))
	if p.FP != "" {
		fmt.Fprint(out, i18n.T(l, "hub-cli.pair_normal_fingerprint", i18n.Args{"fingerprint": p.FP}))
	}
	if withAndroid {
		download := strings.TrimRight(c.PublicURL, "/") + "/api/v1/app/android/apk?" + url.Values{"token": {p.Token}}.Encode()
		fmt.Fprint(out, i18n.T(l, "hub-cli.pair_normal_android", i18n.Args{"url": download}))
	}
	return nil
}

// PairMachine prints a pairing link for one link machine's persona-link (docs/operations/link.md): the link alone on stdout,
// so it can be piped (`… | persona-link pair -`), what to do with it on stderr. add: hub.json gets the machine first
// when it has none of that id (named name; confirmed: the master token over loopback added it). ctx is the command's.
func PairMachine(ctx context.Context, machine string, add bool, name string) error {
	cfg, err := runningHubConfig()
	if err != nil {
		return err
	}
	return cfg.printLinkPair(ctx, machine, add, name, os.Stdout, os.Stderr)
}

func (c *Config) printLinkPair(ctx context.Context, machine string, add bool, name string, out, help io.Writer) error {
	l := i18n.Terminal()
	body := map[string]any{"machine": machine}
	if add {
		body = map[string]any{"add": map[string]string{"id": machine, "name": name}}
	}
	p, err := c.requestPairCodeWith(ctx, body)
	if err != nil {
		var e *pairRefusal
		if !add && errors.As(err, &e) && e.code == "unknown_machine" {
			return errors.New(i18n.T(l, "hub-cli.pair_unknown_machine", i18n.Args{"machine": machine}))
		}
		return err
	}
	// A hub that does not know "add" (an older binary still running) ignores it and makes an app's code, which trades
	// for a full device credential: never hand that out as a computer's link.
	if p.Machine != machine {
		return errors.New(i18n.T(l, "hub-cli.pair_wrong_machine", i18n.Args{"machine": machine}))
	}
	fmt.Fprintln(out, p.PairURL)
	shown := machine
	if p.Name != "" {
		shown = p.Name
	}
	if p.Added {
		fmt.Fprint(help, i18n.T(l, "hub-cli.pair_added", i18n.Args{"name": shown}))
	}
	fmt.Fprint(help, i18n.T(l, "hub-cli.pair_machine_help", i18n.Args{
		"name": shown, "count": max(1, int(time.Until(p.ExpiresAt).Round(time.Minute).Minutes())),
	}))
	return nil
}

// pairRefusal is the hub not making a computer's code: its status, code and words.
type pairRefusal struct {
	status    int
	code, msg string
	lang      i18n.Lang
}

func (e *pairRefusal) Error() string {
	return i18n.T(e.lang.Or(i18n.En), "hub-cli.pair_refusal", i18n.Args{"status": e.status, "error": e.msg})
}

func (c *Config) requestPairCode(ctx context.Context) (*pairCode, error) {
	return c.requestPairCodeLang(ctx, i18n.Terminal())
}

// requestPairCodeLang uses the language of the command embedding pair setup, which may differ from the terminal's.
func (c *Config) requestPairCodeLang(ctx context.Context, l i18n.Lang) (*pairCode, error) {
	p, err := c.requestPairCodeWithLang(ctx, nil, l)
	if err != nil {
		return nil, err
	}
	return p.pairCode, nil
}

// requestPairCodeWith asks the running hub for a pairing code from loopback (managerconf.CLIHubURL, CLIDial) with the
// master token: body nil for an app's, {"machine"} or {"add"} for a computer's.
func (c *Config) requestPairCodeWith(ctx context.Context, reqBody map[string]any) (*pairCodeReply, error) {
	return c.requestPairCodeWithLang(ctx, reqBody, i18n.Terminal())
}

func (c *Config) requestPairCodeWithLang(ctx context.Context, reqBody map[string]any, l i18n.Lang) (*pairCodeReply, error) {
	_, port, err := net.SplitHostPort(c.Listen)
	if n, parseErr := strconv.Atoi(port); err != nil || parseErr != nil || n <= 0 || n > 65535 {
		return nil, errors.New(i18n.T(l, "hub-cli.pair_listen_invalid"))
	}
	endpoint := managerconf.CLIHubURL(c.Listen) + "/api/v1/auth/pair-codes"
	var body io.Reader
	if reqBody != nil {
		b, _ := json.Marshal(reqBody)
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, body)
	if err != nil {
		return nil, err
	}
	req.Header = managerconf.CLIHubHeaders(req.URL.Path, c.Token)
	req.Header.Set("Accept-Language", string(l))
	transport := &http.Transport{Proxy: nil, DialContext: managerconf.CLIDial}
	defer transport.CloseIdleConnections()
	client := &http.Client{Timeout: 5 * time.Second, Transport: transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return nil, errors.New(i18n.T(l, "hub-cli.pair_hub_unreachable"))
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		if reqBody != nil {
			b, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
			var e struct {
				Code string `json:"code"`
			}
			_ = json.Unmarshal(b, &e)
			// With the cause the hub moved to detail (#5728).
			return nil, &pairRefusal{status: resp.StatusCode, code: e.Code, msg: apierr.Describe(b), lang: l}
		}
		return nil, errors.New(i18n.T(l, "hub-cli.pair_token_failed", i18n.Args{"status": resp.StatusCode}))
	}
	p := pairCodeReply{pairCode: &pairCode{}}
	err = json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&p)
	if err == nil && p.Token != "" && p.URL == "" && time.Now().Before(p.ExpiresAt) {
		// A hub that does not know its own address (a first Docker start leaves public_url empty: the container cannot
		// see the NAS's LAN address, docs/operations/docker.md): the code is fine, the address a phone would dial is missing.
		return nil, errors.New(i18n.T(l, "hub-cli.pair_no_public_url"))
	}
	if err != nil || p.Token == "" || p.URL == "" || !time.Now().Before(p.ExpiresAt) {
		return nil, errors.New(i18n.T(l, "hub-cli.pair_invalid_response"))
	}
	p.PairURL = p.pairURL()
	return &p, nil
}

// writePair prints the server, token, the pairing QR code for the iPhone and the same link for the Mac (no camera:
// it pastes the link into "Connect hub").
func writePair(w io.Writer, cfg *Config) {
	l := i18n.Terminal()
	fmt.Fprint(w, i18n.T(l, "hub-cli.pair_legacy_intro", i18n.Args{"server": cfg.PublicURL, "token": cfg.Token}))
	qrterminal.GenerateHalfBlock(cfg.PairURL(), qrterminal.L, w)
	fmt.Fprint(w, i18n.T(l, "hub-cli.pair_legacy_footer", i18n.Args{"link": cfg.PairURL()}))
}

// retiredAssistantKeys are hub.json's assistant keys this hub no longer reads (#5509): the assistant's cards, HTML
// ones included, are always on. A file that still has them works as before.
var retiredAssistantKeys = []string{"persona_view", "html_views"}

// sayRetiredKeys says once, as the hub starts, which retired keys hub.json still has, so an edit to one is not taken
// for a switch.
func (h *Hub) sayRetiredKeys() {
	if h.cfg == nil || h.cfg.dir == "" {
		return
	}
	b, err := os.ReadFile(filepath.Join(h.cfg.dir, "hub.json"))
	if err != nil {
		return
	}
	if found := retiredKeysIn(b); len(found) > 0 {
		h.logf("config: hub.json's %s are no longer read and can be removed: the assistant's cards are always on",
			strings.Join(found, ", "))
	}
}

// retiredKeysIn is each of retiredAssistantKeys hub.json b has, as "assistant.<key>".
func retiredKeysIn(b []byte) []string {
	var file struct {
		Assistant map[string]json.RawMessage `json:"assistant"`
	}
	if json.Unmarshal(b, &file) != nil {
		return nil
	}
	var found []string
	for _, k := range retiredAssistantKeys {
		if _, ok := file.Assistant[k]; ok {
			found = append(found, "assistant."+k)
		}
	}
	return found
}

// sayMovedSections says once, as the hub starts, which of the manager's sections hub.json still has: the hub reads
// none of them (the manager reads its manager.json, which took them over once), so an edit there does nothing.
func (h *Hub) sayMovedSections() {
	if h.cfg == nil || h.cfg.dir == "" {
		return
	}
	b, err := os.ReadFile(filepath.Join(h.cfg.dir, "hub.json"))
	if err != nil {
		return
	}
	moved := managerconf.In(b)
	if len(moved) == 0 {
		return
	}
	if !h.cfg.Assistant.External {
		h.logf("config: hub.json's %s are the manager's and not read here: the built-in manager takes them over into "+
			"its manager.json (%s) once and reads them there; change them there", strings.Join(moved, ", "),
			managerconf.DefaultFile(h.cfg.dir))
		return
	}
	// The built-in manager runs elsewhere: the hello's sections are handed to it at the handshake, the rest are its
	// machine's to have.
	var handed, rest []string
	for _, k := range moved {
		switch {
		case k == "inbox": // its models and the AI twin's machine are handed over, the rest is that machine's
			handed, rest = append(handed, "inbox's models"), append(rest, "the rest of inbox")
		case managerconf.InHello(k):
			handed = append(handed, k)
		default:
			rest = append(rest, k)
		}
	}
	if len(handed) > 0 {
		h.logf("config: hub.json's %s are the manager's: the hub hands them to the built-in manager at the handshake "+
			"(assistant.external), which takes them over into the manager.json on its machine once; change them there",
			strings.Join(handed, ", "))
	}
	if len(rest) > 0 {
		h.logf("config: hub.json's %s are the manager's and read by nothing here: set them in the manager.json on the "+
			"machine the built-in manager runs on (assistant.external)", strings.Join(rest, ", "))
	}
}
