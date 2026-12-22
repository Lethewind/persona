// Package machinecards shapes the lists of computers the apps render (GET /api/v1/machines and its pushes, and the
// admin page's).
//
//persona:layer library
package machinecards

import (
	"net/url"
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
)

// DedupeByUID collapses app-facing cards that name the same physical computer: a migrated legacy machine id
// can be reported as a projected entry sharing the node's machine_uid with its canonical card (the MacMiniWork1
// alias for mini3). Report order decides the kept card (the canonical config entry is reported first). The hub's
// registry keeps every id for routing; only the list the apps render is deduplicated. Rows without a
// machine_uid are untouched, and the same uid under different managers stays separate.
func DedupeByUID(list []proto.Machine) []proto.Machine {
	type cardKey struct{ manager, uid string }
	seen := make(map[cardKey]struct{}, len(list))
	out := make([]proto.Machine, 0, len(list))
	for _, s := range list {
		if s.MachineUID != "" {
			key := cardKey{manager: s.Manager, uid: s.MachineUID}
			if _, dup := seen[key]; dup {
				continue
			}
			seen[key] = struct{}{}
		}
		out = append(out, s)
	}
	return out
}

// RedactProxy is a proxy URL without its password.
func RedactProxy(raw string) string {
	if !strings.Contains(raw, "@") {
		return raw
	}
	if u, err := url.Parse(raw); err == nil && u.User != nil {
		u.User = url.User(u.User.Username())
		return u.String()
	}
	scheme := ""
	rest := raw
	if idx := strings.Index(raw, "://"); idx >= 0 {
		scheme = raw[:idx+3]
		rest = raw[idx+3:]
	}
	at := strings.LastIndex(rest, "@")
	if at < 0 {
		return raw
	}
	userinfo, host := rest[:at], rest[at+1:]
	if user, _, hasColon := strings.Cut(userinfo, ":"); hasColon {
		if user == "" {
			return scheme + host
		}
		return scheme + user + "@" + host
	}
	return raw
}
