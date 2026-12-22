package proto

import (
	"path"
	"path/filepath"
	"strings"
)

// ExpandHome makes a leading "~" in p the given machine's home: "~" is home itself, "~/x" (or `~\x` when home is a
// Windows path or on Windows) is x under home. Anything else, and every p when home is unknown (""), comes back
// unchanged. Only the user's own home is meant: "~user" stays.
func ExpandHome(p, home string) string {
	if home == "" {
		return p
	}
	if p == "~" {
		return home
	}
	if WindowsPath(home) {
		if rest, ok := strings.CutPrefix(p, "~/"); ok {
			return NodeJoin(home, rest)
		}
		if rest, ok := strings.CutPrefix(p, `~\`); ok {
			return NodeJoin(home, rest)
		}
		return p
	}
	if rest, ok := strings.CutPrefix(p, "~/"); ok {
		return filepath.Join(home, rest)
	}
	if filepath.Separator == '\\' {
		if rest, ok := strings.CutPrefix(p, `~\`); ok {
			return filepath.Join(home, rest)
		}
	}
	return p
}

// HomeNamed is dir with a home reached through a link written as the node names it: dir at or under real (the home
// with its links followed, NodeInfo.HomeReal) comes back at or under home, so /data/home/me/x is /home/me/x when
// /home/me -> /data/home/me. Anything else, and every dir when either home is unknown or they are the same, comes back
// unchanged.
func HomeNamed(dir, home, real string) string {
	if home == "" || real == "" {
		return dir
	}
	if WindowsPath(home) && WindowsPath(real) {
		return homeNamedWindows(dir, home, real)
	}
	if !strings.HasPrefix(home, "/") || !strings.HasPrefix(real, "/") {
		return dir
	}
	home, real = path.Clean(home), path.Clean(real)
	if home == real {
		return dir
	}
	prefix := real + "/"
	if real == "/" {
		prefix = "/"
	}
	if d := path.Clean(dir); d == real {
		return home
	} else if rest, ok := strings.CutPrefix(d, prefix); ok {
		return path.Join(home, rest)
	}
	return dir
}

func homeNamedWindows(dir, home, real string) string {
	if !WindowsPath(dir) {
		return dir
	}
	homeClean, realClean := NodeClean(home), NodeClean(real)
	if NodeKey(homeClean) == NodeKey(realClean) {
		return dir
	}
	dRoot, dRest, okD := windowsRoot(NodeClean(dir))
	rRoot, rRest, okR := windowsRoot(realClean)
	if !okD || !okR || !strings.EqualFold(dRoot, rRoot) {
		return dir
	}
	if rRest == "" {
		if dRest == "" {
			return homeClean
		}
		return NodeJoin(homeClean, dRest)
	}
	if dRest == "" {
		return dir
	}
	dSegs := strings.Split(dRest, `\`)
	rSegs := strings.Split(rRest, `\`)
	if len(dSegs) < len(rSegs) {
		return dir
	}
	for i, seg := range rSegs {
		if !strings.EqualFold(dSegs[i], seg) {
			return dir
		}
	}
	if len(dSegs) == len(rSegs) {
		return homeClean
	}
	return NodeJoin(homeClean, strings.Join(dSegs[len(rSegs):], `\`))
}
