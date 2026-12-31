package codexhome

import (
	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/proto"
)

// BlockedCanonical applies patterns when the caller already resolved def and
// canon. canonicalize maps the raw path for the default-home exemption.
func BlockedCanonical(nodeHome, raw, canon, def, legacy string, patterns []string, canonicalize func(string) string) bool {
	return NewHomeBlocker(nodeHome, func() string { return localpath.RealHome(nodeHome) }, canonicalize).
		Blocked(raw, canon, def, legacy, patterns)
}

type HomeBlocker struct {
	home         string
	realHome     func() string
	canonicalize func(raw string) string
}

// NewHomeBlocker builds the blocker. realHome resolves the node home's real
// path lazily, only once matching is reached, and canonicalize maps a raw
// CODEX_HOME to its canonical form; it is called only when the caller did not
// already supply one.
func NewHomeBlocker(home string, realHome func() string, canonicalize func(raw string) string) HomeBlocker {
	return HomeBlocker{home: home, realHome: realHome, canonicalize: canonicalize}
}

// Blocked reports whether raw/canon match any pattern. The default and legacy
// homes are never blocked, and the result is evaluated against both the raw and
// canonical paths so a symlinked home cannot evade the list.
func (b HomeBlocker) Blocked(raw, canon, def, legacy string, patterns []string) bool {
	if len(patterns) == 0 || (raw == "" && canon == "") {
		return false
	}
	canonOf := func(p string) string {
		if b.canonicalize != nil {
			return b.canonicalize(p)
		}
		return p
	}
	if canon == "" {
		canon = canonOf(raw)
	}
	if IsDefaultHome(canon, def, legacy) {
		return false
	}
	if raw != "" && IsDefaultHome(canonOf(raw), def, legacy) {
		return false
	}
	real := b.home
	if b.realHome != nil {
		real = b.realHome()
	}
	if raw != "" && proto.DirPatternMatchedOn(raw, b.home, real, patterns) != "" {
		return true
	}
	return canon != "" && proto.DirPatternMatchedOn(canon, b.home, real, patterns) != ""
}
