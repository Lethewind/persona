package archive

import (
	"context"
	"net/http"
	"strconv"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/github/internal/ghwire"
)

// Request is one authenticated GitHub API call. The connector owns credentials, retries and shared rate accounting.
type Request func(ctx context.Context, method, path string, hdr http.Header, out any) (int, http.Header, error)

func (request Request) get(ctx context.Context, path string, out any) (http.Header, error) {
	_, h, err := request(ctx, http.MethodGet, path, nil, out)
	return h, err
}

// RateLimited says whether a failed request ran into a rate limit rather than being refused for good: a 429, or a 403
// that says "rate limit" (or an older GitHub Enterprise's "abuse detection"), names a Retry-After or has a quota used
// up (X-RateLimit-Remaining 0). err is the request's error, h its answer's headers.
func RateLimited(h http.Header, err error) bool {
	if err == nil {
		return false
	}
	message := strings.ToLower(err.Error())
	return strings.Contains(message, " 429 ") || strings.Contains(message, " 403 ") &&
		(strings.Contains(message, "rate limit") || strings.Contains(message, "abuse detection") || h.Get("Retry-After") != "" || h.Get("X-RateLimit-Remaining") == "0")
}

// REST types shared with the read tools.
type (
	Issue  = ghwire.Issue
	User   = ghwire.User
	Remark = ghwire.Remark
)

// ThreadID joins a canonical repository and numeric issue / pull request number.
func ThreadID(repo string, number int) string { return repo + "#" + strconv.Itoa(number) }

// ParseThread splits owner/name#digits without normalizing the digits.
func ParseThread(thread string, validRepo func(string) bool) (repo, number string, ok bool) {
	repo, number, ok = strings.Cut(thread, "#")
	if !ok || number == "" || !validRepo(repo) {
		return "", "", false
	}
	for _, c := range number {
		if c < '0' || c > '9' {
			return "", "", false
		}
	}
	return repo, number, true
}

// CanonicalThread additionally requires a positive number that round-trips for writes and recalls.
func CanonicalThread(thread string, validRepo func(string) bool) (string, int, bool) {
	repo, digits, ok := ParseThread(thread, validRepo)
	if !ok {
		return "", 0, false
	}
	n, err := strconv.Atoi(digits)
	if err != nil || n <= 0 || strconv.Itoa(n) != digits {
		return "", 0, false
	}
	return repo, n, true
}

// SameAccount compares GitHub logins, which are case-insensitive.
func SameAccount(a, b string) bool { return strings.EqualFold(a, b) }

// Mine says whether login is the signed-in user.
func Mine(login, me string) bool { return me != "" && SameAccount(login, me) }

func reviewVerb(state string) string {
	switch state {
	case "APPROVED":
		return "批准了" // i18n-ignore: existing GitHub review data
	case "CHANGES_REQUESTED":
		return "要求修改" // i18n-ignore: existing GitHub review data
	case "COMMENTED":
		return "评审了" // i18n-ignore: existing GitHub review data
	}
	return ""
}
