package node

import (
	"context"
	"os"
	"runtime"
	"time"

	"github.com/nwverse/persona/server/internal/node/netdiag"
)

// OS/system-proxy and login-shell-proxy discovery for companion/bridge startup. The pure parsing, allowlisting and
// env-merge rules live in node/netdiag (sysproxy.go); this file keeps the host IO, the test-replaceable seams and the
// thin lowercase wrappers the rest of the node root and its white-box tests call.

const (
	// loopbackNoProxy keeps companion <-> agy acp loopback RPC/HTTP and local gate proxies off any system proxy.
	loopbackNoProxy = netdiag.LoopbackNoProxy
	// shellProxyMaxOutput bounds stdout retained from the login-shell probe so noisy rc loops cannot balloon memory.
	shellProxyMaxOutput = netdiag.ShellProxyMaxOutput
	// shellProxyScript emits only the eight standard proxy variables exported in the user's login shell, NUL-delimited
	// and framed by control-byte markers so rc startup banners, exit traps, and arbitrary values cannot spoof fields.
	// Running `/bin/sh -c` ensures only exported environment variables (never shell-local vars or uncalled helper
	// functions) are read and no secrets are emitted.
	shellProxyScript = `/bin/sh -c 'printf "\001persona-shell-proxy-begin\001"
printf "HTTP_PROXY=%s\000http_proxy=%s\000HTTPS_PROXY=%s\000https_proxy=%s\000ALL_PROXY=%s\000all_proxy=%s\000NO_PROXY=%s\000no_proxy=%s" \
  "${HTTP_PROXY-}" "${http_proxy-}" "${HTTPS_PROXY-}" "${https_proxy-}" "${ALL_PROXY-}" "${all_proxy-}" "${NO_PROXY-}" "${no_proxy-}"
printf "\001persona-shell-proxy-end\001"' </dev/null`
)

var (
	// systemProxyTimeout caps how long macOS `scutil --proxy` may take when starting a companion.
	systemProxyTimeout = 2 * time.Second
	// shellProxyTimeout caps how long probing the login shell for proxy variables may take when starting a companion.
	shellProxyTimeout = 5 * time.Second
	// detectSystemProxy reads the OS-level proxy settings; tests replace it to avoid querying the host OS.
	detectSystemProxy = readSystemProxy
	// detectShellProxy reads validated proxy variables from the user's login shell; tests replace it to stay shell-free.
	detectShellProxy = readShellProxy
	// shellProxyCommand builds the login-shell probe command; tests replace it to exercise timeouts and failures.
	shellProxyCommand = loginShell
)

// shellProxyEnvClear lists all proxy/bypass variables stripped before probing the login shell so only variables
// exported by the user's shell startup files are observed.
var shellProxyEnvClear = []string{
	"HTTP_PROXY", "http_proxy",
	"HTTPS_PROXY", "https_proxy",
	"ALL_PROXY", "all_proxy",
	"NO_PROXY", "no_proxy",
}

// shellProxyGuardEnv disables interactive startup prompts and auto-updates from oh-my-zsh, oh-my-bash, and
// powerlevel10k while probing the login shell (mirrors startShellEnv's startup guards without setting agentMarkEnv).
var shellProxyGuardEnv = [][2]string{
	{"DISABLE_AUTO_UPDATE", "true"},
	{"DISABLE_UPDATE_PROMPT", "true"},
	{"ZSH_DISABLE_COMPFIX", "true"},
	{"POWERLEVEL9K_DISABLE_CONFIGURATION_WIZARD", "true"},
}

type systemProxy = netdiag.SystemProxy
type shellProxy = netdiag.ShellProxy

// withSystemProxyEnv falls back to OS system proxy settings (macOS `scutil --proxy`, no-op on other OSes) when base
// does not explicitly set any proxy variable (including an explicit empty value such as `HTTPS_PROXY=`).
func withSystemProxyEnv(ctx context.Context, base []string) []string {
	if hasExplicitProxyEnv(base) {
		return base
	}
	return applySystemProxyEnv(base, detectSystemProxy(ctx))
}

// withShellProxyEnv falls back to validated proxy variables exported by the user's login shell when base does not
// explicitly set any proxy variable (including an explicit empty value such as `HTTPS_PROXY=`).
func withShellProxyEnv(ctx context.Context, base []string) []string {
	if hasExplicitProxyEnv(base) {
		return base
	}
	return applyShellProxyEnv(base, detectShellProxy(ctx))
}

// readShellProxy probes the user's login shell for exported proxy environment variables (no-op on Windows).
// Errors and timeouts fail open so bridge startup is never blocked.
func readShellProxy(ctx context.Context) shellProxy {
	if runtime.GOOS == "windows" {
		return shellProxy{}
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil {
		return shellProxy{}
	}
	pctx, cancel := context.WithTimeout(ctx, shellProxyTimeout)
	defer cancel()
	cmd := shellProxyCommand(pctx, shellProxyScript)
	if cmd == nil {
		return shellProxy{}
	}
	killGroupOnCancel(cmd)
	if home := userHome(); home != "" {
		if st, err := os.Stat(home); err == nil && st.IsDir() {
			cmd.Dir = home
		}
	}
	env := withoutEnv(os.Environ(), shellProxyEnvClear)
	for _, kv := range shellProxyGuardEnv {
		env = setEnvVar(env, kv[0], kv[1])
	}
	cmd.Env = env
	stdout := netdiag.NewShellProxyTailBuffer(shellProxyMaxOutput)
	cmd.Stdout = stdout
	_ = cmd.Run()
	if ctx.Err() != nil {
		return shellProxy{}
	}
	return parseShellProxyOutput(stdout.String())
}

// Thin lowercase adapters over the netdiag core, keeping the node root call sites and white-box tests unchanged.

func applySystemProxyEnv(base []string, p systemProxy) []string {
	return netdiag.ApplySystemProxyEnv(base, p)
}

func applyShellProxyEnv(base []string, p shellProxy) []string {
	return netdiag.ApplyShellProxyEnv(base, p)
}

func hasExplicitProxyEnv(env []string) bool { return netdiag.HasExplicitProxyEnv(env) }

func setEnvVar(env []string, key, value string) []string { return netdiag.SetEnvVar(env, key, value) }

func parseScutilProxy(out string) systemProxy { return netdiag.ParseScutilProxy(out) }

func parseShellProxyOutput(out string) shellProxy { return netdiag.ParseShellProxyOutput(out) }

func validateShellProxyURL(raw string) string { return netdiag.ValidateShellProxyURL(raw) }

func sanitizeShellNoProxy(raw string) string { return netdiag.SanitizeShellNoProxy(raw) }

func hasUnsafeASCII(s string) bool { return netdiag.HasUnsafeASCII(s) }
