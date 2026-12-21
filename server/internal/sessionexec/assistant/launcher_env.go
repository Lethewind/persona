package assistant

import (
	"strings"
	"unicode"

	"github.com/nwverse/persona/server/internal/lazyre"
)

var (
	envNameRe = lazyre.New(`^[A-Za-z_][A-Za-z0-9_]*$`)
	exportRe  = lazyre.New(`^export\s+`)
)

// EnvLine parses one launcher environment line the way the node launcher
// layer does: surrounding whitespace/BOM trimmed, comments skipped, an
// optional export prefix removed, quotes and trailing comments handled.
func EnvLine(line string) (k, v string, ok bool) {
	line = strings.TrimFunc(line, func(r rune) bool { return unicode.IsSpace(r) || r == '\uFEFF' })
	if line == "" || strings.HasPrefix(line, "#") {
		return "", "", true
	}
	line = exportRe.ReplaceAllString(line, "")
	k, v, ok = strings.Cut(line, "=")
	k = strings.TrimSpace(k)
	if !ok || !envNameRe.MatchString(k) {
		return "", "", false
	}
	rest := strings.TrimLeft(v, " \t")
	if rest != v && strings.HasPrefix(rest, "#") {
		return k, "", true // `A= # a note`: empty, as in a shell
	}
	v = rest
	if v != "" && (v[0] == '"' || v[0] == '\'') {
		if end := strings.IndexByte(v[1:], v[0]); end >= 0 {
			return k, v[1 : end+1], true
		}
	}
	for _, sep := range []string{" #", "\t#"} { // a comment after the value
		if i := strings.Index(v, sep); i >= 0 {
			v = v[:i]
		}
	}
	return k, strings.TrimSpace(v), true
}

// LauncherEnvVars splits a launcher's raw ENV block into ordered key/value
// pairs, dropping malformed lines.
func LauncherEnvVars(raw string) [][2]string {
	var out [][2]string
	for _, line := range strings.Split(raw, "\n") {
		k, v, ok := EnvLine(line)
		if ok && k != "" {
			out = append(out, [2]string{k, v})
		}
	}
	return out
}
