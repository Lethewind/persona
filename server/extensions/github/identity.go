// Package github shares GitHub authentication, queries, archive and Inbox sync
// between the built-in connector and standalone builds. The host owns storage.
//
//persona:layer library
package github

import (
	"net/http"
	"slices"
	"strconv"
	"strings"
)

// Host is the GitHub host the connector reads: github.com when Auth.Host is empty.
func Host(raw string) string {
	if raw == "" {
		return "github.com"
	}
	return strings.ToLower(raw)
}

// Endpoints returns the REST and web roots. An API override never changes the web host.
func Endpoints(raw, override string) (string, string) {
	host := Host(raw)
	api := "https://api.github.com"
	if host != "github.com" {
		api = "https://" + host + "/api/v3"
	}
	if override != "" {
		api = override
	}
	return api, "https://" + host
}

// SameAccount compares GitHub logins without rewriting the spelling GitHub returned.
func SameAccount(a, b string) bool { return strings.EqualFold(a, b) }

// Mine excludes an unknown account even when the author has no login.
func Mine(login, me string) bool { return me != "" && SameAccount(login, me) }

// MarkLast is the move stamp as the hub keeps it (InboxThing.Last), read under epoch: as it is while the connector
// has only ever read as one account (nothing changes for a hub that never changes account), and with the epoch
// after it from the first change on. The hub hands a reply the move its item holds: LastEpoch reads whose it is.
func MarkLast(stamp string, epoch uint64) string {
	if epoch == 0 {
		return stamp
	}
	return stamp + "#" + strconv.FormatUint(epoch, 10)
}

// splitLast accepts the original unsuffixed stamp and the last valid decimal epoch suffix.
func splitLast(last string) (string, uint64) {
	if i := strings.LastIndexByte(last, '#'); i >= 0 {
		if epoch, err := strconv.ParseUint(last[i+1:], 10, 64); err == nil {
			return last[:i], epoch
		}
	}
	return last, 0
}

func LastEpoch(last string) uint64 {
	_, epoch := splitLast(last)
	return epoch
}

func UnmarkedLast(last string) string {
	stamp, _ := splitLast(last)
	return stamp
}

// ScopesOf reads X-OAuth-Scopes ("repo, read:org"); known is false when GitHub did not send it.
func ScopesOf(h http.Header) ([]string, bool) {
	if h == nil || len(h.Values("X-OAuth-Scopes")) == 0 {
		return nil, false
	}
	var out []string
	for _, s := range strings.Split(h.Get("X-OAuth-Scopes"), ",") {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	return out, true
}

// ScopeCoverage returns which reads and writes the sign-in covers. A full repo scope also covers notifications.
func ScopeCoverage(granted []string) (repo, public, notifications bool) {
	repo = slices.Contains(granted, "repo")
	return repo, repo || slices.Contains(granted, "public_repo"), repo || slices.Contains(granted, "notifications")
}

// MatchesHost accepts the legacy connector secret, which predates host binding.
// Once bound, a sign-in cannot follow a configuration change to another host.
func MatchesHost(saved, configured string) bool {
	return saved == "" || strings.EqualFold(saved, Host(configured))
}

// CheckRedirect preserves GitHub's signed download redirects without letting a
// credential or device-code form follow a redirect across origins.
func CheckRedirect(req *http.Request, via []*http.Request) error {
	// A 307 or 308 must never repeat a write, even on the same origin.
	if len(via) >= 10 || via[0].Method == http.MethodPost || (req.Method != http.MethodGet && req.Method != http.MethodHead) {
		return http.ErrUseLastResponse
	}
	first := via[0]
	if first.URL.Scheme != req.URL.Scheme || !strings.EqualFold(first.URL.Host, req.URL.Host) {
		if first.Method != http.MethodGet {
			return http.ErrUseLastResponse
		}
		req.Header.Del("Authorization")
	}
	return nil
}
