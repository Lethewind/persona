package readonlyreport

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/nodeclient"
)

// RestorePorts supplies the node/OS seams for Herdr Codex pane restore.
// All fields are unexported so this library adds no exported record type.
type RestorePorts struct {
	goos           string
	hookActive     bool
	onRemote       func([]string) bool
	pane           string
	reissue        func(session, pane string) (token, binary string, err error)
	fallbackBinary func() string
	note           func(format string, args ...any)
}

// NewRestorePorts constructs RestorePorts for ApplyHerdrRestore.
func NewRestorePorts(
	goos string,
	hookActive bool,
	onRemote func([]string) bool,
	pane string,
	reissue func(session, pane string) (token, binary string, err error),
	fallbackBinary func() string,
	note func(format string, args ...any),
) RestorePorts {
	return RestorePorts{
		goos:           goos,
		hookActive:     hookActive,
		onRemote:       onRemote,
		pane:           pane,
		reissue:        reissue,
		fallbackBinary: fallbackBinary,
		note:           note,
	}
}

// ApplyHerdrRestore re-issues a read-only reporting grant and injects
// readonlyreport.Args before "resume" / "--" when Herdr restores a read-only
// Codex pane on Linux/macOS. Fails closed on unsupported platforms, active
// launch hooks, explicit --remote launchers, missing session IDs, or reissue
// refusal (never injecting persona_reports without a valid token).
func ApplyHerdrRestore(args []string, readonlyReports bool, p RestorePorts) ([]string, string) {
	if !readonlyReports || !SupportedPlatform(p.goos) || p.hookActive {
		return args, ""
	}
	if p.onRemote != nil && p.onRemote(args) {
		return args, ""
	}
	sessionID := HerdrRestoreResumeSession(args)
	if sessionID == "" {
		if p.note != nil {
			p.note("herdr codex restore: missing session id for read-only reporting")
		}
		return args, ""
	}
	if p.reissue == nil {
		return args, ""
	}
	token, binary, err := p.reissue(sessionID, p.pane)
	if err != nil || token == "" {
		if p.note != nil && err != nil {
			p.note("herdr codex restore: read-only reporting unavailable: %v", err)
		}
		return args, ""
	}
	if binary == "" && p.fallbackBinary != nil {
		binary = p.fallbackBinary()
	}
	if binary == "" {
		return args, ""
	}
	return InsertBeforeResumeOrDashDash(args, Args(binary)), token
}

// RestoreCodexArgs resolves optional leading "--readonly-reports" and
// "--launcher <name>" arguments and applies ApplyHerdrRestore.
func RestoreCodexArgs(args []string, resolveLauncher func(name string) ([]string, error), p RestorePorts) ([]string, string, error) {
	readonlyReports, rest := ParseHerdrRestoreFlags(args)
	if len(rest) >= 2 && rest[0] == "--launcher" {
		words, err := resolveLauncher(rest[1])
		if err != nil {
			return nil, "", err
		}
		rest = append(words, rest[2:]...)
	}
	argv, token := ApplyHerdrRestore(rest, readonlyReports, p)
	return argv, token, nil
}

// RequestHerdrReissue asks the local node over node.sock (authenticated with
// the machine's 0600 launch.key) to issue and bind a fresh read-only reporting
// grant for a Herdr-restored Codex pane.
func RequestHerdrReissue(ctx context.Context, dial func(context.Context, any) ([]byte, error), launchKey, session, pane string) (token, binary string, err error) {
	if dial == nil {
		dial = nodeclient.Dial
	}
	if launchKey == "" {
		return "", "", errors.New("launch key unavailable")
	}
	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	raw, err := dial(cctx, nodeclient.Request{
		Kind:      ReissueKind,
		SessionID: session,
		Pane:      pane,
		LaunchKey: launchKey,
	})
	if err != nil {
		return "", "", err
	}
	var resp struct {
		Token string `json:"token"`
		Bin   string `json:"bin"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return "", "", err
	}
	if resp.Error != "" {
		return "", "", errors.New(resp.Error)
	}
	if !isHexToken(resp.Token) {
		return "", "", errors.New("node returned invalid read-only report token")
	}
	return resp.Token, resp.Bin, nil
}

// HerdrPaneFromEnv resolves the pane identifier carried into a Herdr-restored
// pane's environment.
func HerdrPaneFromEnv() string {
	return strings.TrimSpace(os.Getenv(nodeclient.HerdrPaneEnv))
}

// ReissueTarget describes a verified session state for Herdr restore reissue.
// All fields are unexported.
type ReissueTarget struct {
	pane    string
	visitor bool
	reason  string
	bin     string
}

// NewReissueTarget builds a ReissueTarget from node-owned state.
func NewReissueTarget(pane string, visitor bool, reason, bin string) ReissueTarget {
	return ReissueTarget{pane: pane, visitor: visitor, reason: reason, bin: bin}
}

// HandleHerdrReissue validates and issues a bound read-only report grant for a
// Herdr-restored Codex pane. Callers must verify launch.key and same-user
// credentials before invoking this handler. bind reports whether the pane's
// book accepted the grant; when it does not, revoke drops the freshly issued
// token so the caller never receives an unbound grant.
func HandleHerdrReissue(sessionID, reqPane string, ok bool, target ReissueTarget,
	issue func() (string, error),
	bind func(token, pane, session string, grace time.Duration) bool,
	revoke func(token string)) map[string]any {
	if !nodeclient.ValidSessionID(sessionID) {
		return map[string]any{"error": "invalid session id"}
	}
	if !ok || target.visitor {
		return map[string]any{"error": "session is not eligible for read-only reporting"}
	}
	if target.reason != "" {
		return map[string]any{"error": "local read-only reporting unavailable: " + target.reason}
	}
	pane := reqPane
	if pane == "" {
		pane = target.pane
	}
	if pane == "" {
		return map[string]any{"error": "missing pane id for read-only report reissue"}
	}
	token, err := issue()
	if err != nil {
		return map[string]any{"error": err.Error()}
	}
	if !bind(token, pane, sessionID, ReissueGrace) {
		if revoke != nil {
			revoke(token)
		}
		return map[string]any{"error": "read-only report grant could not be bound to the pane"}
	}
	return map[string]any{"token": token, "bin": target.bin}
}
