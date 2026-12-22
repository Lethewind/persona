// Package app is the persona extension's program: five assistant tools (personacards_get, personacards_scan, personacards_preview,
// personacards_save, personacards_proposals), the weekly job that turns new evidence into proposals, and a read-only page with
// the current cards, bindings and versions.
//
// The extension only drafts. The hub's tone cards (style.*) store the cards and bindings, resolve which card speaks
// where and wrap it in the core guardrail; every change the extension asks for (a save, a binding, a rollback, an
// accepted proposal) is a style.propose that the owner allows or declines on the phone.
package app

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona-extensions/extensions/persona-cards/internal/i18n"
	"github.com/nwverse/persona-extensions/extensions/persona-cards/internal/store"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// The extension's contributions.
const (
	ExtensionID = "persona-cards"

	ToolGet       = "personacards_get"
	ToolScan      = "personacards_scan"
	ToolPreview   = "personacards_preview"
	ToolSave      = "personacards_save"
	ToolProposals = "personacards_proposals"

	WeeklyJob = "weekly"
	Page      = "cards"
)

// Config is the settings form. The hub fills the defaults it declares.
type Config struct {
	Months       int      `json:"months"`
	ReadChats    *bool    `json:"read_chats"`
	MaxChats     int      `json:"max_chats"`
	MaxBatches   int      `json:"max_batches"`
	CheapModels  []string `json:"cheap_models"`
	StrongModels []string `json:"strong_models"`
	// InternalSources are the channel families (lark, wechat, mail, …) whose chats the owner says stay inside their
	// organisation: only those are passed to style.resolve as reach internal, the one reach that can be familiar.
	InternalSources []string `json:"internal_sources"`
}

func parseConfig(raw json.RawMessage) Config {
	var c Config
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &c)
	}
	if c.Months < 1 || c.Months > 6 {
		c.Months = 3
	}
	if c.MaxChats < 5 || c.MaxChats > 200 {
		c.MaxChats = 40
	}
	if c.MaxBatches < 1 || c.MaxBatches > 100 {
		c.MaxBatches = 30
	}
	c.CheapModels = models(c.CheapModels)
	c.StrongModels = models(c.StrongModels)
	var internal []string
	for _, src := range c.InternalSources {
		if ch := channelOf(src); ch != "" && !slices.Contains(internal, ch) {
			internal = append(internal, ch)
		}
	}
	c.InternalSources = internal
	return c
}

func models(in []string) []string {
	var out []string
	for _, m := range in {
		if m = strings.TrimSpace(m); m != "" && !slices.Contains(out, m) {
			out = append(out, m)
		}
	}
	return out
}

// readChats says whether "my voice" may read the owner's chat lines.
func (c Config) readChats() bool { return c.ReadChats == nil || *c.ReadChats }

// caller is the hub as the program calls it (ext.Hub; a stand-in in tests).
type caller interface {
	Call(ctx context.Context, method string, params, out any) error
}

// Plugin is one run of the extension.
type Plugin struct {
	logger *log.Logger
	now    func() time.Time

	mu      sync.Mutex
	ctx     context.Context // the program's life: background scans run in it
	hub     caller
	st      *store.Store
	lang    i18n.Lang
	tz      *time.Location
	cfg     Config
	granted map[string]bool
	styleOK bool
	job     *scanJob
	refresh *scanJob // a running proposals refresh

	pendingMu sync.Mutex // one follower of the pending saves at a time
}

// New is a run with nothing set yet: initialize sets it up.
func New(logger *log.Logger) *Plugin {
	if logger == nil {
		logger = log.New(os.Stderr, "", 0)
	}
	return &Plugin{logger: logger, now: time.Now, lang: i18n.Default, tz: time.UTC, ctx: context.Background(), granted: map[string]bool{}}
}

func (p *Plugin) logf(format string, args ...any) { p.logger.Printf(format, args...) }

// Program is the extension program run by pl.
func Program(version string, manifest json.RawMessage, pl *Plugin) ext.Program {
	return ext.Program{
		ID: ExtensionID, Version: version, Manifest: manifest,
		Init: func(ctx context.Context, init *ext.Init, hub *ext.Hub) (map[string]any, error) {
			dir := init.Info().DataDir
			if dir == "" {
				dir = ext.Env().Data
			}
			return nil, pl.start(ctx, init, hub, dir)
		},
		Namespaces: map[string]ext.Handler{ext.MCPToolsNamespace: pl.mcpTools},
		Schedules:  map[string]ext.ScheduleRunner{WeeklyJob: pl.weekly},
		UI:         map[string]ext.Page{Page: {Render: pl.renderPage}},
	}
}

// start takes initialize's settings, language, time zone, grants and data directory.
func (p *Plugin) start(ctx context.Context, init *ext.Init, hub caller, dir string) error {
	st, err := store.Open(dir)
	if err != nil {
		return err
	}
	tz := time.UTC
	if loc, err := time.LoadLocation(init.Hub.Timezone); err == nil && init.Hub.Timezone != "" {
		tz = loc
	}
	granted := map[string]bool{}
	for _, s := range init.Granted.Hub {
		granted[s] = true
	}
	if init.Granted.HubAPI && len(init.Granted.Hub) == 0 {
		// The legacy full-hub grant: style.read (style.current) and style.write are granted by name only.
		for _, s := range []string{"assistant.read", "kb.read", "sent.read", "assistant.memory.read", "models"} {
			granted[s] = true
		}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.ctx, p.hub, p.st, p.tz, p.granted = ctx, hub, st, tz, granted
	p.cfg = parseConfig(init.InitializeParams.Config)
	if l := i18n.Resolve(init.Hub.Locale); l != "" {
		p.lang = l
	}
	p.styleOK = slices.Contains(init.Hub.Capabilities, wire.HubCapabilityStyleCards)
	if !p.styleOK {
		p.logf("this hub does not answer style.*: cards can be drafted and previewed but not saved")
	}
	return nil
}

// Run is the program the hub starts from the package.
func Run(ctx context.Context, version string, manifest json.RawMessage) error {
	ext.Main(Program(version, manifest, New(log.New(os.Stderr, "", 0))))
	return nil
}

// state is what a call needs, read once under the lock.
type state struct {
	ctx     context.Context
	hub     caller
	st      *store.Store
	lang    i18n.Lang
	tz      *time.Location
	cfg     Config
	granted map[string]bool
	styleOK bool
}

func (p *Plugin) state() (state, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.st == nil || p.hub == nil {
		return state{}, errors.New("not started")
	}
	return state{ctx: p.ctx, hub: p.hub, st: p.st, lang: p.lang, tz: p.tz, cfg: p.cfg, granted: p.granted, styleOK: p.styleOK}, nil
}

// t is a text in the owner's language.
func (s state) t(key string, args ...i18n.Args) string { return i18n.T(s.lang, key, args...) }

// day is t's date in the owner's time zone.
func (s state) day(t time.Time) string { return t.In(s.tz).Format(time.DateOnly) }

// coded is an error the model acts on: a stable code and one sentence in the owner's language.
func coded(code, message string) *ext.Error { return &ext.Error{Code: code, Message: message} }

// errCode is an RPC error's code, "" for another error.
func errCode(err error) string {
	var e *ext.Error
	if errors.As(err, &e) {
		return e.Code
	}
	return ""
}
