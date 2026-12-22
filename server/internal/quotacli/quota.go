// Package quotacli implements personad's read-only `quota` command for inspecting
// subscription usage windows and launcher health/cooldown states.
//
//persona:layer application
package quotacli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/nwverse/persona/server/internal/clitext"
	"github.com/nwverse/persona/server/internal/hubclient"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/managerconf"
	"github.com/nwverse/persona/server/internal/proto"
)

// Usage is the one-line summary shown in personad's top-level usage text.
const Usage = "  personad quota [status|check|details]  inspect subscription usage windows and launcher health (personad quota -h)"

// ErrUnavailable indicates that `personad quota check` printed its report and
// none of the requested targets are currently usable (exit code 2).
var ErrUnavailable = errors.New("all requested quota targets unavailable")

const (
	usageWindowsPath    = "/api/v1/usage/windows"
	usageDetailsPath    = "/api/v1/usage/windows/details"
	launchersHealthPath = "/api/v1/launchers/health"

	defaultLowThreshold = 15.0
	defaultStaleWindow  = 30 * time.Minute
	maxResponseBytes    = 8 << 20
	maxCacheFileBytes   = 8 << 20
	maxHubConfigBytes   = 1 << 20
	requestTimeout      = 15 * time.Second
)

type runDeps struct {
	now       func() time.Time
	homeDir   func() string
	getenv    func(string) string
	cachePath string
}

func defaultDeps() runDeps {
	return runDeps{
		now:     time.Now,
		homeDir: identity.HomeDir,
		getenv:  os.Getenv,
	}
}

type commonOptions struct {
	hub          string
	tokenFile    string
	provider     string
	launcher     string
	modelGroup   string
	lowThreshold float64
	showEmail    bool
	offline      bool
	asJSON       bool
}

type hubResponse struct {
	Accounts        []usageAccountWire `json:"accounts"`
	CheckedAt       *time.Time         `json:"checked_at,omitempty"`
	CanRefresh      *bool              `json:"can_refresh,omitempty"`
	HiddenProviders []string           `json:"hidden_providers,omitempty"`
	Details         []usageAccountWire `json:"details,omitempty"`
	CachePath       string             `json:"cache_path,omitempty"`
}

type usageAccountWire struct {
	ID                string              `json:"id,omitempty"`
	Provider          string              `json:"provider"`
	Name              string              `json:"name"`
	Plan              string              `json:"plan,omitempty"`
	AccountLabel      string              `json:"account_label,omitempty"`
	Headline          string              `json:"headline,omitempty"`
	Notice            string              `json:"notice,omitempty"`
	Windows           []proto.UsageWindow `json:"windows"`
	Balance           *proto.UsageBalance `json:"balance,omitempty"`
	HasAccountDetails bool                `json:"has_account_details,omitempty"`
	SampledAt         *time.Time          `json:"sampled_at,omitempty"`
	Stale             bool                `json:"stale,omitempty"`
	StaleAt           *time.Time          `json:"stale_at,omitempty"`
	Local             bool                `json:"local,omitempty"`
	Sources           []string            `json:"sources,omitempty"`
	Machines          []string            `json:"machines,omitempty"`
	MachineLaunchers  map[string][]string `json:"machine_launchers,omitempty"`
	Launchers         []string            `json:"launchers,omitempty"`
	AccountKey        string              `json:"account_key,omitempty"`
	Problem           string              `json:"problem,omitempty"`
}

type healthResponse struct {
	Records []launcherHealthWire `json:"records"`
}

type launcherHealthWire struct {
	Machine       string               `json:"machine"`
	Launcher      string               `json:"launcher"`
	Channel       string               `json:"channel,omitempty"`
	Agent         string               `json:"agent,omitempty"`
	State         string               `json:"state"`
	Kind          string               `json:"kind,omitempty"`
	Error         string               `json:"error,omitempty"`
	BlockedReason string               `json:"blocked_reason,omitempty"`
	Model         string               `json:"model,omitempty"`
	CheckedAt     *time.Time           `json:"checked_at,omitempty"`
	ResetsAt      *time.Time           `json:"resets_at,omitempty"`
	LimitModels   []string             `json:"limit_models,omitempty"`
	LimitResets   map[string]time.Time `json:"limit_resets,omitempty"`
}

type snapshot struct {
	source          string
	offline         bool
	usage           hubResponse
	healthRecords   []launcherHealthWire
	healthAvailable bool
	detailsFallback bool
	notices         []string
	now             time.Time
}

// Run executes `personad quota [status|check|details]` and writes its output to stdout.
func Run(ctx context.Context, args []string, stdout io.Writer) error {
	return runWithDeps(ctx, args, stdout, defaultDeps())
}

func runWithDeps(ctx context.Context, args []string, stdout io.Writer, deps runDeps) error {
	usage := quotaUsageText()

	if len(args) > 0 && isHelpToken(args[0]) {
		if len(args) > 1 {
			return clitext.UsageError(usage)
		}
		_, err := fmt.Fprintln(stdout, usage)
		return err
	}

	subcmd, rest, ok := splitSubcommand(args)
	if !ok {
		return clitext.UsageError(usage)
	}

	if len(rest) == 1 && isHelpToken(rest[0]) {
		_, err := fmt.Fprintln(stdout, subcommandUsageText(subcmd))
		return err
	}
	if len(rest) > 1 && rest[0] == "help" {
		return clitext.UsageError(subcommandUsageText(subcmd))
	}

	opts, targets, helpRequested, err := parseSubcommandFlags(subcmd, rest)
	if helpRequested {
		_, err = fmt.Fprintln(stdout, subcommandUsageText(subcmd))
		return err
	}
	if err != nil {
		return clitext.UsageError(subcommandUsageText(subcmd))
	}

	if opts.hub != "" {
		if _, err := hubclient.BaseURL(opts.hub); err != nil {
			return clitext.UsageError(fmt.Sprintf("invalid --hub URL: %v\n%s", err, subcommandUsageText(subcmd)))
		}
	}

	now := deps.now()
	var client *hubclient.Client
	var tokenForScrub string
	var configErr error
	allowLocalFallback := true

	if !opts.offline {
		client, tokenForScrub, allowLocalFallback, configErr = resolveHubClient(opts, deps)
		if configErr != nil {
			// Explicit hub/token configuration (flags or env) and non-loopback targets
			// must fail directly instead of silently hiding misconfiguration.
			explicitConfig := opts.tokenFile != "" || opts.hub != "" ||
				strings.TrimSpace(deps.getenv("PERSONA_HUB_URL")) != "" ||
				strings.TrimSpace(deps.getenv("PERSONA_QUOTA_TOKEN")) != "" ||
				strings.TrimSpace(deps.getenv("PERSONA_HUB_TOKEN")) != ""
			if explicitConfig || !allowLocalFallback {
				return errors.New(scrubToken(configErr.Error(), tokenForScrub))
			}
		}
	}

	endpoint := usageWindowsPath
	if subcmd == "details" {
		endpoint = usageDetailsPath
	}

	snap, err := fetchSnapshot(ctx, client, tokenForScrub, configErr, allowLocalFallback, opts, deps, now, endpoint)
	if err != nil {
		return errors.New(scrubToken(err.Error(), tokenForScrub))
	}

	switch subcmd {
	case "status":
		accounts, _, _ := buildEnrichedAccounts(snap, opts)
		if opts.asJSON {
			return writeStatusJSON(stdout, snap, accounts)
		}
		_, err = io.WriteString(stdout, renderStatusText(snap, accounts, "Persona Quota Status")+"\n")
		return err
	case "details":
		accounts, _, _ := buildEnrichedAccounts(snap, opts)
		if opts.asJSON {
			return writeDetailsJSON(stdout, snap, accounts, opts.showEmail)
		}
		_, err = io.WriteString(stdout, renderDetailsText(snap, accounts)+"\n")
		return err
	case "check":
		checkOpts := opts
		checkOpts.provider = ""
		checkOpts.launcher = ""
		checkOpts.modelGroup = ""
		accounts, byLauncher, byAgent := buildEnrichedAccounts(snap, checkOpts)
		results := evaluateCheckTargets(snap, accounts, byLauncher, byAgent, targets, opts.modelGroup, opts.lowThreshold)
		anyUsable := false
		for _, r := range results {
			if r.Usable {
				anyUsable = true
				break
			}
		}
		exitCode := 0
		if !anyUsable {
			exitCode = 2
		}
		if opts.asJSON {
			if err := writeCheckJSON(stdout, snap, results, anyUsable, exitCode, opts.lowThreshold); err != nil {
				return err
			}
		} else {
			if _, err := io.WriteString(stdout, renderCheckText(snap, results)+"\n"); err != nil {
				return err
			}
		}
		if !anyUsable {
			return ErrUnavailable
		}
		return nil
	default:
		return clitext.UsageError(usage)
	}
}

func isHelpToken(tok string) bool {
	return clitext.IsHelpArg(tok) || tok == "-help" || tok == "help"
}

func isKnownSubcommand(s string) bool {
	return s == "status" || s == "check" || s == "details"
}

// splitSubcommand allows `personad quota` (defaults to status), `personad quota <subcmd> ...`,
// and leading common flags before a subcommand (e.g. `personad quota --json check agy`).
func splitSubcommand(args []string) (string, []string, bool) {
	if len(args) == 0 {
		return "status", nil, true
	}
	if isKnownSubcommand(args[0]) {
		return args[0], args[1:], true
	}
	if !strings.HasPrefix(args[0], "-") {
		return "", nil, false
	}

	// Scan leading flags to see if a known subcommand follows them.
	boolFlags := map[string]bool{
		"--json": true, "-json": true,
		"--offline": true, "-offline": true,
		"--show-email": true, "-show-email": true,
	}
	valueFlags := map[string]bool{
		"--hub": true, "-hub": true,
		"--token-file": true, "-token-file": true,
		"--provider": true, "-provider": true,
		"--launcher": true, "-launcher": true,
		"--model-group": true, "-model-group": true,
		"--low-threshold": true, "-low-threshold": true,
	}

	var leading []string
	i := 0
	for i < len(args) {
		tok := args[i]
		if tok == "--" {
			break
		}
		if isHelpToken(tok) {
			return "status", args, true
		}
		if boolFlags[tok] {
			leading = append(leading, tok)
			i++
			continue
		}
		if name, _, hasEq := strings.Cut(tok, "="); hasEq {
			if boolFlags[name] || valueFlags[name] {
				leading = append(leading, tok)
				i++
				continue
			}
			break
		}
		if valueFlags[tok] && i+1 < len(args) {
			leading = append(leading, tok, args[i+1])
			i += 2
			continue
		}
		break
	}

	if i < len(args) && isKnownSubcommand(args[i]) {
		cmd := args[i]
		rest := make([]string, 0, len(leading)+len(args)-i-1)
		rest = append(rest, leading...)
		rest = append(rest, args[i+1:]...)
		return cmd, rest, true
	}

	return "status", args, true
}

func parseSubcommandFlags(subcmd string, args []string) (commonOptions, []string, bool, error) {
	opts := commonOptions{lowThreshold: defaultLowThreshold}
	fs := flag.NewFlagSet(subcmd, flag.ContinueOnError)
	fs.SetOutput(io.Discard)

	fs.StringVar(&opts.hub, "hub", "", "")
	fs.StringVar(&opts.tokenFile, "token-file", "", "")
	fs.BoolVar(&opts.showEmail, "show-email", false, "")
	fs.BoolVar(&opts.offline, "offline", false, "")
	fs.BoolVar(&opts.asJSON, "json", false, "")

	switch subcmd {
	case "status":
		fs.StringVar(&opts.provider, "provider", "", "")
		fs.StringVar(&opts.launcher, "launcher", "", "")
		fs.StringVar(&opts.modelGroup, "model-group", "", "")
	case "details":
		fs.StringVar(&opts.provider, "provider", "", "")
		fs.StringVar(&opts.launcher, "launcher", "", "")
	case "check":
		fs.StringVar(&opts.modelGroup, "model-group", "", "")
		fs.Float64Var(&opts.lowThreshold, "low-threshold", defaultLowThreshold, "")
	}

	parseArgs := args
	var extraPositionals []string
	if subcmd == "check" {
		// Allow flags after positional target names (e.g. `personad quota check agy codex --json`).
		parseArgs, extraPositionals = reorderInterleavedFlags(fs, args)
	}

	err := fs.Parse(parseArgs)
	if errors.Is(err, flag.ErrHelp) {
		return opts, nil, true, nil
	}
	if err != nil {
		return opts, nil, false, err
	}

	positionals := append(extraPositionals, fs.Args()...)
	if subcmd != "check" && len(positionals) > 0 {
		return opts, nil, false, errors.New("unexpected positional arguments")
	}
	if subcmd == "check" && (opts.lowThreshold < 0 || opts.lowThreshold > 100) {
		return opts, nil, false, errors.New("invalid --low-threshold")
	}
	return opts, positionals, false, nil
}

// reorderInterleavedFlags moves known flags ahead of positional arguments so
// `personad quota check <target> --json` behaves identically to `--json <target>`,
// while preserving `--` and letting unknown flags fail cleanly in fs.Parse.
func reorderInterleavedFlags(fs *flag.FlagSet, args []string) (flagArgs []string, posArgs []string) {
	for i := 0; i < len(args); i++ {
		tok := args[i]
		if tok == "--" {
			posArgs = append(posArgs, args[i+1:]...)
			break
		}
		if !strings.HasPrefix(tok, "-") || tok == "-" {
			posArgs = append(posArgs, tok)
			continue
		}
		trimmed := strings.TrimLeft(tok, "-")
		name, _, hasEq := strings.Cut(trimmed, "=")
		f := fs.Lookup(name)
		if f == nil {
			// Keep unknown flags in flagArgs so fs.Parse rejects them.
			flagArgs = append(flagArgs, tok)
			continue
		}
		flagArgs = append(flagArgs, tok)
		if hasEq {
			continue
		}
		if bf, ok := f.Value.(interface{ IsBoolFlag() bool }); ok && bf.IsBoolFlag() {
			continue
		}
		if i+1 < len(args) {
			i++
			flagArgs = append(flagArgs, args[i])
		}
	}
	return flagArgs, posArgs
}

func quotaUsageText() string {
	return clitext.Named(`usage:
  personad quota [status] [--provider NAME] [--launcher NAME] [--model-group NAME] [--show-email] [--offline] [--json] [--hub URL] [--token-file PATH]
  personad quota check [target ...] [--model-group NAME] [--low-threshold PCT] [--show-email] [--offline] [--json] [--hub URL] [--token-file PATH]
  personad quota details [--provider NAME] [--launcher NAME] [--show-email] [--offline] [--json] [--hub URL] [--token-file PATH]`)
}

func subcommandUsageText(subcmd string) string {
	switch subcmd {
	case "status":
		return clitext.Named("usage: personad quota [status] [--provider NAME] [--launcher NAME] [--model-group NAME] [--show-email] [--offline] [--json] [--hub URL] [--token-file PATH]")
	case "check":
		return clitext.Named("usage: personad quota check [target ...] [--model-group NAME] [--low-threshold PCT] [--show-email] [--offline] [--json] [--hub URL] [--token-file PATH]")
	case "details":
		return clitext.Named("usage: personad quota details [--provider NAME] [--launcher NAME] [--show-email] [--offline] [--json] [--hub URL] [--token-file PATH]")
	default:
		return quotaUsageText()
	}
}

func resolveHubClient(opts commonOptions, deps runDeps) (*hubclient.Client, string, bool, error) {
	rawHub := strings.TrimSpace(opts.hub)
	if rawHub == "" {
		rawHub = strings.TrimSpace(deps.getenv("PERSONA_HUB_URL"))
	}

	var base *url.URL
	var err error
	if rawHub != "" {
		base, err = hubclient.BaseURL(rawHub)
		if err != nil {
			return nil, "", false, fmt.Errorf("invalid hub URL: %w", err)
		}
	}

	var token string
	if opts.tokenFile != "" {
		token, err = hubclient.Token(opts.tokenFile, "")
		if err != nil {
			return nil, "", false, errors.New("cannot read the hub token file")
		}
	} else {
		for _, envName := range []string{"PERSONA_QUOTA_TOKEN", "PERSONA_HUB_TOKEN"} {
			if strings.TrimSpace(deps.getenv(envName)) != "" {
				token, err = parseBoundedToken(deps.getenv(envName))
				if err != nil {
					return nil, "", false, fmt.Errorf("invalid token in %s", envName)
				}
				break
			}
		}
	}

	// Only read local hub.json or fall back to the local cache when URL is unset or points
	// to loopback, so a remote --hub never borrows local credentials or local cached quota.
	allowLocalConfig := base == nil || isLoopbackURL(base)
	if (base == nil || token == "") && allowLocalConfig {
		cfg, cfgErr := readLocalHubConfig(deps.homeDir())
		if cfgErr != nil {
			return nil, token, allowLocalConfig, cfgErr
		}
		if base == nil {
			base, err = resolveLocalHubURL(cfg.Listen)
			if err != nil {
				return nil, token, allowLocalConfig, err
			}
		}
		if token == "" {
			token, err = parseBoundedToken(cfg.Token)
			if err != nil {
				return nil, "", allowLocalConfig, errors.New("local hub.json has no valid token")
			}
		}
	}

	if base == nil {
		return nil, token, allowLocalConfig, errors.New("missing hub URL (pass --hub or configure ~/.persona/hub.json)")
	}
	if token == "" {
		return nil, "", allowLocalConfig, errors.New("missing hub token (pass --token-file or set PERSONA_QUOTA_TOKEN)")
	}

	return hubclient.New(base, token, i18n.Terminal(), requestTimeout), token, allowLocalConfig, nil
}

type localHubConfig struct {
	Listen string `json:"listen"`
	Token  string `json:"token"`
}

func readLocalHubConfig(homeDir string) (localHubConfig, error) {
	path := filepath.Join(homeDir, "hub.json")
	f, err := os.Open(path)
	if err != nil {
		return localHubConfig{}, fmt.Errorf("local hub config unavailable (%s): %w", path, err)
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxHubConfigBytes+1))
	if err != nil || int64(len(data)) > maxHubConfigBytes {
		return localHubConfig{}, fmt.Errorf("cannot read local hub config (%s)", path)
	}
	var cfg localHubConfig
	if err := json.Unmarshal(data, &cfg); err != nil {
		return localHubConfig{}, fmt.Errorf("invalid local hub config (%s)", path)
	}
	return cfg, nil
}

func resolveLocalHubURL(listen string) (*url.URL, error) {
	candidate := managerconf.CLIHubURL(listen)
	if u, err := hubclient.BaseURL(candidate); err == nil {
		return u, nil
	}
	// If listen named a non-loopback local interface address, dial loopback on the same port
	// so hubclient.BaseURL's loopback/HTTPS invariant holds.
	if _, port, err := net.SplitHostPort(strings.TrimSpace(listen)); err == nil && port != "" {
		if u, err := hubclient.BaseURL("http://" + net.JoinHostPort("127.0.0.1", port)); err == nil {
			return u, nil
		}
	}
	return hubclient.BaseURL("http://127.0.0.1:18660")
}

func isLoopbackURL(u *url.URL) bool {
	if u == nil {
		return false
	}
	host := u.Hostname()
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func parseBoundedToken(raw string) (string, error) {
	const maxTokenBytes = 4096
	tok := strings.TrimSpace(raw)
	if len(raw) > maxTokenBytes || tok == "" ||
		strings.ContainsFunc(tok, func(r rune) bool { return unicode.IsControl(r) || unicode.IsSpace(r) }) {
		return "", errors.New("invalid token")
	}
	return tok, nil
}

func scrubToken(text, token string) string {
	if token == "" {
		return text
	}
	return strings.ReplaceAll(text, token, "[redacted]")
}

func fetchSnapshot(
	ctx context.Context,
	client *hubclient.Client,
	token string,
	configErr error,
	allowLocalFallback bool,
	opts commonOptions,
	deps runDeps,
	now time.Time,
	endpoint string,
) (snapshot, error) {
	snap := snapshot{
		source: "hub",
		now:    now,
	}

	if opts.offline {
		usage, err := loadOfflineUsageCache(deps, now)
		if err != nil {
			return snap, err
		}
		snap.source = "offline_cache"
		snap.offline = true
		snap.usage = usage
		snap.notices = append(snap.notices, "offline mode: reading local cache; live launcher health unavailable")
		return snap, nil
	}

	if client == nil {
		if !allowLocalFallback {
			if configErr != nil {
				return snap, errors.New(scrubToken(configErr.Error(), token))
			}
			return snap, errors.New("hub client unavailable")
		}
		usage, cacheErr := loadOfflineUsageCache(deps, now)
		if cacheErr != nil {
			if configErr != nil {
				return snap, fmt.Errorf("%s; offline cache also unavailable: %v", scrubToken(configErr.Error(), token), cacheErr)
			}
			return snap, cacheErr
		}
		snap.source = "offline_cache"
		snap.offline = true
		snap.usage = usage
		snap.notices = append(snap.notices, "local hub config unavailable; fell back to local cache")
		return snap, nil
	}

	var usage hubResponse
	_, err := client.JSON(ctx, http.MethodGet, endpoint, nil, maxResponseBytes, &usage)
	if err != nil {
		var httpErr *hubclient.HTTPError
		switch {
		case errors.Is(err, hubclient.ErrTransport):
			if !allowLocalFallback {
				return snap, formatHubError(endpoint, err, token)
			}
			fallback, cacheErr := loadOfflineUsageCache(deps, now)
			if cacheErr != nil {
				return snap, fmt.Errorf("hub unreachable (%v); offline cache unavailable (%v)", err, cacheErr)
			}
			snap.source = "offline_cache"
			snap.offline = true
			snap.usage = fallback
			snap.notices = append(snap.notices, "hub unreachable; fell back to local cache")
			return snap, nil

		case endpoint != usageWindowsPath && errors.As(err, &httpErr) &&
			(httpErr.Status == http.StatusForbidden || httpErr.Status == http.StatusNotFound):
			snap.detailsFallback = true
			detail := clitext.Inert(scrubToken(httpErr.Detail, token))
			snap.notices = append(snap.notices, fmt.Sprintf(
				"%s unavailable (HTTP %d: %s); falling back to %s",
				endpoint, httpErr.Status, detail, usageWindowsPath,
			))
			var fallbackUsage hubResponse
			_, fbErr := client.JSON(ctx, http.MethodGet, usageWindowsPath, nil, maxResponseBytes, &fallbackUsage)
			if fbErr != nil {
				if errors.Is(fbErr, hubclient.ErrTransport) {
					if !allowLocalFallback {
						return snap, formatHubError(usageWindowsPath, fbErr, token)
					}
					offlineUsage, cacheErr := loadOfflineUsageCache(deps, now)
					if cacheErr != nil {
						return snap, fmt.Errorf("hub unreachable (%v); offline cache unavailable (%v)", fbErr, cacheErr)
					}
					snap.source = "offline_cache"
					snap.offline = true
					snap.usage = offlineUsage
					snap.notices = append(snap.notices, "hub unreachable; fell back to local cache")
					return snap, nil
				}
				return snap, formatHubError(usageWindowsPath, fbErr, token)
			}
			usage = fallbackUsage

		default:
			return snap, formatHubError(endpoint, err, token)
		}
	}

	if len(usage.Accounts) == 0 && allowLocalFallback {
		if fallback, cacheErr := loadOfflineUsageCache(deps, now); cacheErr == nil && len(fallback.Accounts) > 0 {
			usage = fallback
			snap.source = "offline_cache"
			snap.notices = append(snap.notices, "hub returned no quota accounts yet; showing local cache")
		}
	}

	snap.usage = usage

	var health healthResponse
	if _, hErr := client.JSON(ctx, http.MethodGet, launchersHealthPath, nil, maxResponseBytes, &health); hErr != nil {
		snap.notices = append(snap.notices, fmt.Sprintf(
			"failed to read %s (%s); showing quota windows only",
			launchersHealthPath, formatHubError(launchersHealthPath, hErr, token).Error(),
		))
	} else {
		snap.healthRecords = health.Records
		snap.healthAvailable = true
	}

	return snap, nil
}

func formatHubError(path string, err error, token string) error {
	var httpErr *hubclient.HTTPError
	if errors.As(err, &httpErr) {
		detail := clitext.Inert(scrubToken(httpErr.Detail, token))
		return fmt.Errorf("GET %s failed (HTTP %d: %s)", path, httpErr.Status, detail)
	}
	return fmt.Errorf("GET %s failed: %s", path, clitext.Inert(scrubToken(err.Error(), token)))
}

func resolveCachePath(deps runDeps) string {
	if deps.cachePath != "" {
		return deps.cachePath
	}
	if envPath := strings.TrimSpace(deps.getenv("PERSONA_USAGE_CACHE")); envPath != "" {
		return envPath
	}
	return filepath.Join(deps.homeDir(), "usage", "windows.json")
}

func loadOfflineUsageCache(deps runDeps, now time.Time) (hubResponse, error) {
	path := resolveCachePath(deps)
	f, err := os.Open(path)
	if err != nil {
		return hubResponse{}, fmt.Errorf("local offline cache not found (%s): %w", path, err)
	}
	defer f.Close()

	info, statErr := f.Stat()
	data, err := io.ReadAll(io.LimitReader(f, maxCacheFileBytes+1))
	if err != nil || int64(len(data)) > maxCacheFileBytes {
		return hubResponse{}, fmt.Errorf("failed to read local offline cache (%s)", path)
	}

	// Format 1: Hub API response shape {"accounts": [...]}.
	var probe struct {
		Accounts json.RawMessage `json:"accounts"`
	}
	if json.Unmarshal(data, &probe) == nil && len(probe.Accounts) > 0 && probe.Accounts[0] == '[' {
		var resp hubResponse
		if err := json.Unmarshal(data, &resp); err != nil {
			return hubResponse{}, fmt.Errorf("invalid offline cache JSON (%s): %w", path, err)
		}
		canRefresh := false
		if resp.CanRefresh == nil {
			resp.CanRefresh = &canRefresh
		}
		if resp.CachePath == "" {
			resp.CachePath = path
		}
		resp.Accounts = dropResetWindows(resp.Accounts, now)
		resp.Details = dropResetWindows(resp.Details, now)
		return resp, nil
	}

	// Format 2: Node persisted map shape { source_key: UsageNodeAccount }.
	var nodeMap map[string]usageAccountWire
	if err := json.Unmarshal(data, &nodeMap); err != nil {
		return hubResponse{}, fmt.Errorf("invalid offline cache format (%s): %w", path, err)
	}

	sourceKeys := make([]string, 0, len(nodeMap))
	for k := range nodeMap {
		sourceKeys = append(sourceKeys, k)
	}
	slices.Sort(sourceKeys)

	grouped := make(map[string]*usageAccountWire, len(sourceKeys))
	for _, sourceKey := range sourceKeys {
		entry := nodeMap[sourceKey]
		prov := canonicalProvider(entry.Provider)
		if prov == "" {
			prov = "unknown"
		}
		acctKey := strings.TrimSpace(entry.AccountKey)
		groupKey := prov + ":" + sourceKey
		if acctKey != "" {
			groupKey = prov + ":" + acctKey
		}

		launchers := extractLaunchers(entry)
		existing, found := grouped[groupKey]
		if !found {
			item := entry
			if item.ID == "" {
				suffix := sourceKey
				if acctKey != "" {
					suffix = acctKey
				}
				if len(suffix) > 8 {
					suffix = suffix[:8]
				}
				item.ID = prov + "-" + suffix
			}
			item.Provider = prov
			if len(launchers) > 0 {
				item.Launchers = launchers
			}
			if item.StaleAt == nil && item.SampledAt != nil && !item.SampledAt.IsZero() {
				staleAt := item.SampledAt.Add(defaultStaleWindow)
				item.StaleAt = &staleAt
			}
			grouped[groupKey] = &item
			continue
		}

		mergedLaunchers := extractLaunchers(*existing)
		for _, l := range launchers {
			if !slices.Contains(mergedLaunchers, l) {
				mergedLaunchers = append(mergedLaunchers, l)
			}
		}
		if entry.SampledAt != nil && !entry.SampledAt.IsZero() &&
			(existing.SampledAt == nil || entry.SampledAt.After(*existing.SampledAt)) {
			keepID := existing.ID
			*existing = entry
			existing.ID = keepID
			existing.Provider = prov
			staleAt := entry.SampledAt.Add(defaultStaleWindow)
			existing.StaleAt = &staleAt
		}
		if len(mergedLaunchers) > 0 {
			existing.Launchers = mergedLaunchers
		}
	}

	accounts := make([]usageAccountWire, 0, len(grouped))
	for _, a := range grouped {
		accounts = append(accounts, *a)
	}
	slices.SortFunc(accounts, func(a, b usageAccountWire) int {
		if c := strings.Compare(canonicalProvider(a.Provider), canonicalProvider(b.Provider)); c != 0 {
			return c
		}
		if c := strings.Compare(a.Name, b.Name); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
	accounts = dropResetWindows(accounts, now)

	checkedAt := now.UTC()
	if statErr == nil && info != nil {
		checkedAt = info.ModTime().UTC()
	}
	canRefresh := false
	return hubResponse{
		Accounts:   accounts,
		CanRefresh: &canRefresh,
		CheckedAt:  &checkedAt,
		CachePath:  path,
	}, nil
}

// dropResetWindows drops the windows whose reset time is at or before now, then the accounts left with none, by
// the hub's rule (devices.mergeUsageAccounts; the node's liveWindows likewise). The cache keeps samples for days, and a
// window that has reset since says nothing about the new one, so a full one must not keep its account EXHAUSTED. A
// 0%-used window stamped with the Unix epoch or earlier has no known reset and stays, without a reset time. As on the
// hub, an account with a balance stays when its windows are gone. An account cached with no window at all is left as
// it was. It filters accounts in place.
func dropResetWindows(accounts []usageAccountWire, now time.Time) []usageAccountWire {
	out := accounts[:0]
	for _, acct := range accounts {
		if len(acct.Windows) == 0 {
			out = append(out, acct)
			continue
		}
		live := make([]proto.UsageWindow, 0, len(acct.Windows))
		for _, w := range acct.Windows {
			if w.ResetsAt != nil && w.UsedPercent == 0 && w.ResetsAt.Unix() <= 0 {
				w.ResetsAt = nil
			}
			if w.ResetsAt != nil && !w.ResetsAt.After(now) {
				continue
			}
			live = append(live, w)
		}
		if len(live) == 0 && acct.Balance == nil {
			continue
		}
		acct.Windows = live
		out = append(out, acct)
	}
	return out
}
