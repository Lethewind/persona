package netdiag

import (
	"strings"

	"github.com/nwverse/persona/server/internal/osproc"
)

// PaneProxyCommand prepares a private POSIX launch line. A resident terminal
// server may not inherit any proxy settings. Look at the actual pane shell
// after its startup files ran, and scope any fallback to this command alone.
// The input is a parsed system proxy, never the node's process environment.
func PaneProxyCommand(program, cmd string, system SystemProxy, prepare func(string) string) string {
	plain := prepare(cmd)
	env := ApplySystemProxyEnv(nil, system)
	if len(env) == 0 {
		return plain
	}
	var prefix strings.Builder
	for _, kv := range env {
		k, value, _ := strings.Cut(kv, "=")
		if k == "no_proxy" {
			continue // both spellings are emitted together below
		}
		if k == "NO_PROXY" {
			// Go and other clients may prefer different spellings. Preserve
			// both original lists before appending the system exceptions.
			prefix.WriteString(`NO_PROXY="${NO_PROXY:+$NO_PROXY,}${no_proxy:+$no_proxy,}"` + osproc.ShellQuote(value) + ` no_proxy="$NO_PROXY" `)
			continue
		}
		prefix.WriteString(k + "=" + osproc.ShellQuote(value) + " ")
	}
	// An explicit proxy (even an empty value) prefixes the lookup with an
	// x. Only an absolute executable path with no such prefix can match.
	// Function and alias resolutions keep the original launcher semantics.
	const explicit = `"${HTTP_PROXY+x}${http_proxy+x}${HTTPS_PROXY+x}${https_proxy+x}${ALL_PROXY+x}${all_proxy+x}"`
	return "case " + explicit + "$(command -v " + osproc.ShellQuote(program) + ") in /*) " +
		prepare(prefix.String()+cmd) + " ;; *) " + plain + " ;; esac"
}
