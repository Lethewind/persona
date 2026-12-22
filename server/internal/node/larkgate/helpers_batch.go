package larkgate

import (
	"errors"
	"net/url"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/proto"
	localws "github.com/nwverse/persona/server/internal/taskworkspace/local"
)

func HasUnescapedShellGlobOrBrace(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' {
			i++
			continue
		}
		switch s[i] {
		case '*', '?', '[', ']', '{', '}':
			return true
		}
	}
	return false
}

func InboxHasCredentialSegment(p string) bool {
	if p == "" {
		return false
	}
	check := func(s string) bool {
		for _, seg := range strings.Split(strings.ReplaceAll(s, "\\", "/"), "/") {
			if seg != "" && CredentialName(seg) {
				return true
			}
		}
		return false
	}
	return check(p) || check(filepath.Clean(p))
}

func InboxOriginalAndResolved(path string) []string {
	path = filepath.Clean(path)
	paths := []string{path}
	current, suffix := path, []string{}
	for {
		resolved, err := filepath.EvalSymlinks(current)
		if err == nil {
			for i := len(suffix) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, suffix[i])
			}
			if resolved != path {
				paths = append(paths, resolved)
			}
			return paths
		}
		parent := filepath.Dir(current)
		if parent == current {
			return paths
		}
		suffix = append(suffix, filepath.Base(current))
		current = parent
	}
}

func ValidateGateProxyPath(rawRest string) (string, error) {
	if rawRest == "" {
		return "/", nil
	}
	segs := strings.Split(rawRest, "/")
	var b strings.Builder
	b.Grow(len(rawRest) + 1)
	for i, rawSeg := range segs {
		if rawSeg == "" {
			if i == len(segs)-1 && len(segs) > 1 {
				b.WriteByte('/')
				continue
			}
			return "", errors.New("empty path segment")
		}
		seg, err := url.PathUnescape(rawSeg)
		if err != nil {
			return "", err
		}
		if seg == "." || seg == ".." {
			return "", errors.New("dot path segment")
		}
		for j := 0; j < len(seg); j++ {
			ch := seg[j]
			if ch < 0x20 || ch == 0x7f || ch == '/' || ch == '\\' || ch == '?' || ch == '#' {
				return "", errors.New("disallowed character in path")
			}
		}
		b.WriteByte('/')
		b.WriteString(seg)
	}
	return b.String(), nil
}

func Within(path, dir string) bool { return localws.Within(path, dir) }

func ReadGuarded(path, own, home string, stateDirs []string) bool {
	if space := identity.SpaceAt(path); space != "" && space != own || identity.InHealthSpace(path) && own != identity.SpaceHealth {
		return true
	}
	for _, d := range stateDirs {
		if d != "" && Within(path, RealPath(filepath.Clean(d))) {
			return true
		}
	}
	if home != "" {
		h := RealPath(filepath.Clean(home))
		for _, d := range CredentialHomeDirs {
			if Within(path, filepath.Join(h, d)) {
				return true
			}
		}
		for _, f := range CredentialHomeFiles {
			if path == filepath.Join(h, f) {
				return true
			}
		}
	}
	for _, part := range strings.Split(filepath.ToSlash(path), "/") {
		if strings.Contains(strings.ToLower(part), "launcher-settings") {
			return true
		}
	}
	return CredentialName(filepath.Base(path))
}

func RealPath(p string) string { return localpath.ResolveExisting(p, filepath.EvalSymlinks) }

func WholeCommandReads(gates []proto.CommandGate, v LarkVerdict, write bool) bool {
	if write || v.CliWrite || v.Dynamic || len(v.Calls) == 0 {
		return false
	}
	return !slices.ContainsFunc(v.Calls, func(c LarkCall) bool { return !LarkCallRead(gates, c) || !LarkBypassSafe(c) })
}

func CallTitle(gates []proto.CommandGate, c LarkCall) string {
	if c.Gate >= 0 && c.Gate < len(gates) && gates[c.Gate].Title != "" {
		return gates[c.Gate].Title
	}
	if r := LarkGateRules(); r != nil {
		return r.DefaultTitle()
	}
	return ""
}

func LarkKnownWrite(c LarkCall) bool {
	if c.CLI && c.Method == "CLI" {
		if c.Risk == "write" || c.Risk == "high-risk-write" {
			return true
		}
		if c.Risk != "" {
			return false
		}
		// Risk discovery can be unavailable. Only an exact registered command
		// path is a fallback; a verb-like suffix on an unknown command is not
		// evidence that the operation is a known write.
		return LarkCLIKnownWrites[strings.Trim(c.Path, "/")]
	}
	switch strings.ToUpper(c.Method) {
	case "POST", "PUT", "PATCH", "DELETE":
		return true
	default:
		return false
	}
}

var CredentialHomeDirs = []string{".ssh", ".aws", ".gnupg", ".docker", ".kube", filepath.Join(".config", "gh"), filepath.Join(".config", "gcloud")}

var CredentialHomeFiles = []string{".netrc", ".npmrc", ".pypirc", ".git-credentials",
	filepath.Join(".claude", "settings.json"), filepath.Join(".claude", "settings.local.json"), filepath.Join(".claude", ".credentials.json"),
	filepath.Join(".claude.json"), filepath.Join(".codex", "auth.json"), filepath.Join(".codex", "config.toml")}

func CredentialName(name string) bool {
	n := strings.ToLower(name)
	switch {
	case n == ".env", strings.HasPrefix(n, ".env."), strings.HasSuffix(n, ".env"),
		strings.HasSuffix(n, ".cred"), strings.HasSuffix(n, ".creds"), strings.HasSuffix(n, ".pem"), strings.HasSuffix(n, ".key"),
		strings.HasSuffix(n, ".p12"), strings.HasSuffix(n, ".pfx"), strings.HasSuffix(n, ".keychain"), strings.HasSuffix(n, ".keychain-db"),
		strings.HasPrefix(n, "id_rsa"), strings.HasPrefix(n, "id_ed25519"), strings.HasPrefix(n, "id_ecdsa"),
		n == "hub.json", n == "credentials.json", n == "auth.json", n == "secrets.json", n == "admin.cred":
		return true
	}
	return false
}
