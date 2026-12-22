package github

import (
	"net/http"
	"strings"
)

// checkGitHubRedirect preserves GitHub's signed download redirects without letting a credential or device-code form
// follow a redirect across origins. A 307 or 308 must never repeat a write, even on the same origin.
func checkGitHubRedirect(req *http.Request, via []*http.Request) error {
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
