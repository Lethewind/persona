// Package volcvideo is the Volcengine Ark Seedance video extension: two assistant tools (generate a video, check a
// task), an API key check that spends no generation quota, and a status page listing the recent tasks.
package volcvideo

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona-extensions/extensions/volc-video/internal/ark"
	"github.com/nwverse/persona-extensions/extensions/volc-video/internal/i18n"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// ExtensionID is the extension's id. Each assistant tool's id starts with it without the dash ("volcvideo_"), as the
// manifest schema requires.
const (
	ExtensionID = "volc-video"

	// StatusPage is the ui contribution's id: the status and history page.
	StatusPage = "status"

	// SecretKey is the secret holding the Volcengine Ark API key.
	SecretKey = "ark_key"

	// ToolGenerate is the write tool that creates a video; ToolCheck is the read tool that reads one task.
	ToolGenerate = "volcvideo_generate_video"
	ToolCheck    = "volcvideo_check_task"

	// EnvService names a stand-in of the Ark API (http://host:port) for tests and local runs. The hub never sets it.
	EnvService = "PERSONA_VOLC_VIDEO_SERVICE"
)

// Bounds of a call (variables: tests shorten them).
var (
	checkMost      = 10 * time.Second // the key check
	createMost     = 30 * time.Second // one create request
	readMost       = 20 * time.Second // one task read
	pollInterval   = 2 * time.Second  // between two reads inside a tool call
	defaultWait    = 20               // seconds a generate call waits before it answers "still running"
	maxWait        = 25               // seconds the wait may be set to: under the hub's call timeout
	refreshMost    = 5                // tasks the page's refresh reads at once
	refreshTimeout = 15 * time.Second
)

// Config is the extension's configuration (the manifest's form). The hub fills the defaults it declares.
type Config struct {
	Model         string `json:"model"`
	Resolution    string `json:"resolution"`
	Ratio         string `json:"ratio"`
	Duration      int    `json:"duration"`
	GenerateAudio *bool  `json:"generate_audio"`
	ServiceURL    string `json:"service_url"`
	WaitSeconds   *int   `json:"wait_seconds"`
}

// parseConfig reads the settings and checks the values a task will carry. A zero duration means the default (the hub
// fills it from the form; a caller without one gets the default too).
func parseConfig(raw json.RawMessage) (Config, error) {
	var c Config
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &c); err != nil {
			return c, errors.New("the settings are not the form's JSON")
		}
	}
	c.Model = strings.TrimSpace(c.Model)
	c.Resolution = strings.TrimSpace(c.Resolution)
	c.Ratio = strings.TrimSpace(c.Ratio)
	c.ServiceURL = strings.TrimSpace(c.ServiceURL)
	if c.Model == "" {
		c.Model = ark.DefaultModel
	}
	if c.Resolution == "" {
		c.Resolution = ark.DefaultResolution
	}
	if c.Ratio == "" {
		c.Ratio = ark.DefaultRatio
	}
	if c.Duration == 0 {
		c.Duration = ark.DefaultDuration
	}
	if c.WaitSeconds == nil {
		w := defaultWait
		c.WaitSeconds = &w
	}
	if err := ark.ValidateSettings(c.Model, c.Resolution, c.Ratio, c.Duration, c.GenerateAudio); err != nil {
		return c, err
	}
	return c, nil
}

// wait is how long a generate call waits for its task, bounded by maxWait.
func (c Config) wait() int {
	if c.WaitSeconds == nil {
		return defaultWait
	}
	return min(max(*c.WaitSeconds, 0), maxWait)
}

// checkState is the last key check's outcome, kept for the page.
type checkState struct {
	At time.Time
	OK bool
}

// Plugin is one run of the extension: its settings and key (fixed for the run: the hub restarts it on a change).
type Plugin struct {
	logger *log.Logger
	lang   i18n.Lang
	cfg    Config
	cfgErr error // the settings cannot make a task (an unknown model, a duration out of its range, a bad service URL)
	base   string
	key    string
	http   *http.Client

	hist  history
	mu    sync.Mutex
	check *checkState
}

// New is a run with nothing set yet: initialize sets the settings.
func New(logger *log.Logger) *Plugin {
	if logger == nil {
		logger = log.New(os.Stderr, "", 0)
	}
	return &Plugin{logger: logger, lang: i18n.Default, http: &http.Client{Timeout: 20 * time.Second}}
}

func (p *Plugin) logf(format string, args ...any) { p.logger.Printf(format, args...) }

// service is the Ark base URL the settings name, or the environment's stand-in for this whole run.
func (p *Plugin) service(cfg Config) string {
	if fromEnv := strings.TrimSpace(os.Getenv(EnvService)); fromEnv != "" {
		return fromEnv
	}
	if cfg.ServiceURL != "" {
		return cfg.ServiceURL
	}
	return ark.DefaultBaseURL
}

// client is a client for the run's saved settings and key, or why there is none.
func (p *Plugin) client() (*ark.Client, error) {
	if p.key == "" {
		return nil, errNoKey
	}
	if p.cfgErr != nil {
		return nil, p.cfgErr
	}
	return ark.New(p.base, p.key, p.http)
}

var errNoKey = errors.New("no Volcengine Ark API key")

// Program is the extension program run by pl: initialize sets its settings and key, settings.check tries settings
// about to be saved, mcp_tools serves the two tools, and the status page draws and acts.
func Program(version string, manifest json.RawMessage, pl *Plugin) ext.Program {
	return ext.Program{
		ID: ExtensionID, Version: version, Manifest: manifest,
		Init: func(ctx context.Context, init *ext.Init, hub *ext.Hub) (map[string]any, error) {
			dir := init.Info().DataDir
			if dir == "" {
				dir = ext.Env().Data
			}
			pl.start(init, dir)
			return nil, nil
		},
		Namespaces: map[string]ext.Handler{
			"settings":            pl.settings,
			ext.MCPToolsNamespace: pl.mcpTools,
		},
		UI: map[string]ext.Page{StatusPage: {Render: pl.renderStatus, Action: pl.statusAction}},
	}
}

// start takes initialize's settings, key, language and data directory, and loads the kept tasks.
func (p *Plugin) start(init *ext.Init, dataDir string) {
	cfg, err := parseConfig(init.InitializeParams.Config)
	base := p.service(cfg)
	if _, baseErr := ark.ValidateBaseURL(base); err == nil && baseErr != nil {
		err = baseErr
	}
	if l := i18n.Resolve(init.Hub.Locale); l != "" {
		p.lang = l
	}
	p.cfg, p.cfgErr = cfg, err
	p.base = base
	p.key = strings.TrimSpace(init.Secrets[SecretKey])
	p.hist.load(dataDir)
	if fromEnv := strings.TrimSpace(os.Getenv(EnvService)); fromEnv != "" {
		p.logf("the service is %s", fromEnv)
	}
	switch {
	case p.cfgErr != nil:
		p.logf("the settings are invalid: %v", p.cfgErr)
	case p.key == "":
		p.logf("no API key yet: no video until one is saved")
	default:
		p.logf("ready: model %s, service %s, %d kept tasks", p.cfg.Model, hostOf(p.base), len(p.hist.list()))
	}
}

// hostOf is a service URL's host, for messages.
func hostOf(base string) string {
	if u, err := url.Parse(base); err == nil && u.Host != "" {
		return u.Host
	}
	return base
}

// settings answers settings.check: the key about to be saved, tried on the models endpoint, which spends no
// generation quota.
func (p *Plugin) settings(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	if method != "check" {
		return nil, ext.UnknownMethod("settings." + method)
	}
	var params wire.SettingsCheckParams
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, &ext.Error{Code: "invalid_params", Message: err.Error()}
	}
	key := strings.TrimSpace(params.Secrets[SecretKey])
	if key == "" {
		return wire.SettingsCheckResult{Ok: true}, nil // nothing to try: the secret is required, the hub sends one to save
	}
	cfg, err := parseConfig(params.Config)
	if err != nil {
		return wire.SettingsCheckResult{Ok: false, Error: i18n.T(p.lang, "config_invalid", i18n.Args{"why": p.why(err)})}, nil
	}
	base := p.service(cfg)
	client, err := ark.New(base, key, ext.SettingsCheckClient(params))
	if err != nil {
		return wire.SettingsCheckResult{Ok: false, Error: i18n.T(p.lang, "config_invalid", i18n.Args{"why": p.why(err)})}, nil
	}
	ctx, cancel := context.WithTimeout(ctx, checkMost)
	defer cancel()
	if err := client.CheckKey(ctx); err != nil {
		return wire.SettingsCheckResult{Ok: false, Error: p.serviceText(err, base)}, nil
	}
	return wire.SettingsCheckResult{Ok: true}, nil
}

// why is a parameter or settings error in the owner's words.
func (p *Plugin) why(err error) string {
	if v, ok := ark.AsValidation(err); ok {
		args := i18n.Args{"field": v.Field}
		for k, val := range v.Args {
			args[k] = val
		}
		return i18n.T(p.lang, "v_"+v.Code, args)
	}
	return err.Error()
}

// serviceText is a failed service call in the owner's words; every message is already redacted by the client.
func (p *Plugin) serviceText(err error, base string) string {
	var e *ark.Error
	switch {
	case errors.As(err, &e):
		switch e.Kind {
		case ark.KindAuth:
			return i18n.T(p.lang, "key_rejected")
		case ark.KindRateLimited:
			return i18n.T(p.lang, "rate_limited")
		case ark.KindServer:
			return i18n.T(p.lang, "service_error")
		case ark.KindNetwork:
			return i18n.T(p.lang, "network_error", i18n.Args{"host": hostOf(base)})
		case ark.KindTimeout:
			return i18n.T(p.lang, "timeout_error")
		case ark.KindMalformed:
			return i18n.T(p.lang, "bad_response")
		default:
			return i18n.T(p.lang, "request_error", i18n.Args{"why": e.Message})
		}
	default:
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
			return i18n.T(p.lang, "timeout_error")
		}
		return i18n.T(p.lang, "service_error")
	}
}

// Run is the program the hub starts from the package.
func Run(ctx context.Context, version string, manifest json.RawMessage) error {
	ext.Main(Program(version, manifest, New(log.New(os.Stderr, "", 0))))
	return nil
}
