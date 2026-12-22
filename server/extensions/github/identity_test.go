package github

import (
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
)

func TestAccountStamps(t *testing.T) {
	const stamp = "gh-message:issue#1x"
	if MarkLast(stamp, 0) != stamp || MarkLast(stamp, 27) != stamp+"#27" {
		t.Fatal("changed the saved move format")
	}
	for _, tc := range []struct {
		raw, base string
		epoch     uint64
	}{
		{stamp, stamp, 0}, {stamp + "#027", stamp, 27}, {"x#0", "x", 0}, {"x#", "x#", 0},
		{"x#1#2", "x#1", 2}, {"x#18446744073709551616", "x#18446744073709551616", 0},
	} {
		if UnmarkedLast(tc.raw) != tc.base || LastEpoch(tc.raw) != tc.epoch {
			t.Errorf("stamp %q: %q, %d", tc.raw, UnmarkedLast(tc.raw), LastEpoch(tc.raw))
		}
	}
	if !Mine("OWNER", "owner") || Mine("", "") || Mine("owner ", "owner") {
		t.Error("changed login matching")
	}
}

func TestSourceScopes(t *testing.T) {
	for _, tc := range []struct {
		header http.Header
		known  bool
		want   []string
	}{
		{nil, false, nil},
		{http.Header{"X-Oauth-Scopes": {""}}, true, nil},
		{http.Header{"X-Oauth-Scopes": {" repo, ,read:org,repo ", "ignored"}}, true, []string{"repo", "read:org", "repo"}},
	} {
		got, known := ScopesOf(tc.header)
		if known != tc.known || !slices.Equal(got, tc.want) {
			t.Errorf("%v: %q known=%t", tc.header, got, known)
		}
	}
}

func TestNotificationAndThreadIDs(t *testing.T) {
	const repo = "Org/Example"
	for _, path := range []string{"/issues/007", "/pulls/007"} {
		raw := "https://git.example.com/api/v3/repos/" + repo + path
		if got := NotificationThread(raw, "42"); got != repo+"#007" {
			t.Errorf("%s: %s", raw, got)
		}
	}
	if NotificationThread("/repos/Org/Example/issues/7?x=1", "42") != "notification:42" {
		t.Fatal("lost notification fallback")
	}
	allowed := func(s string) bool { return s == repo }
	if r, n, ok := ParseThread(repo+"#007", allowed); !ok || r != repo || n != "007" {
		t.Fatalf("read %s#%s, ok=%v", r, n, ok)
	}
	if r, n, ok := CanonicalThread(ThreadID(repo, 7), allowed); !ok || r != repo || n != 7 {
		t.Fatal("canonical number did not round trip")
	}
	for _, bad := range []string{"#007", "#0", "#-1", "#+1", "#7#1", "#", " #1", "#1\n", "#" + strings.Repeat("9", 60)} {
		if _, _, ok := CanonicalThread(repo+bad, allowed); ok {
			t.Errorf("accepted %q", bad)
		}
	}
	if ref := AvatarRef("Owner", "https://example.com/a?v=7"); ref != "avatar:Owner:7" {
		t.Errorf("avatar %q", ref)
	}
	if login, ok := AvatarLogin("avatar:Owner:"); !ok || login != "Owner" {
		t.Errorf("legacy avatar %q", login)
	}
}

func TestPaginationOnlyUsesLinkNumbers(t *testing.T) {
	u, err := url.Parse("/comments?filter=x%2Fy&page=4")
	if err != nil {
		t.Fatal(err)
	}
	if got := ListPage(*u, 2); got != "/comments?filter=x%2Fy&page=2&per_page=100" {
		t.Error(got)
	}

	for _, tc := range []struct {
		link string
		want int
	}{
		{"", 1}, {`<https://example.com/other?page=2>; rel="next", </canonical?page=5>; rel="last"`, 5},
		{`<x?page=2>; rel="next"`, 0}, {`<x?page=2&page=3>; rel="last"`, 0}, {`<x?page=0>; rel="last"`, 0},
	} {
		if got, err := ListLastPage(tc.link); got != tc.want || (err != nil) != (tc.want == 0) {
			t.Errorf("link %q: %d %v", tc.link, got, err)
		}
	}
}

func TestCheckRedirectRejectsSameOriginWriteRedirects(t *testing.T) {
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
		orig, err := http.NewRequest(method, "https://api.github.com/repos/org/repo/issues/comments/1", nil)
		if err != nil {
			t.Fatal(err)
		}
		orig.Header.Set("Authorization", "Bearer secret")
		next, err := http.NewRequest(method, "https://api.github.com/repos/org/repo/issues/comments/2", nil)
		if err != nil {
			t.Fatal(err)
		}
		next.Header.Set("Authorization", "Bearer secret")
		if err := CheckRedirect(next, []*http.Request{orig}); err != http.ErrUseLastResponse {
			t.Errorf("%s same-origin redirect: got %v, want http.ErrUseLastResponse", method, err)
		}
	}

	origGet, _ := http.NewRequest(http.MethodGet, "https://api.github.com/repos/org/repo/actions/jobs/1/logs", nil)
	origGet.Header.Set("Authorization", "Bearer secret")
	sameGet, _ := http.NewRequest(http.MethodGet, "https://api.github.com/repos/org/repo/actions/jobs/1/logs?v=2", nil)
	sameGet.Header.Set("Authorization", "Bearer secret")
	if err := CheckRedirect(sameGet, []*http.Request{origGet}); err != nil || sameGet.Header.Get("Authorization") != "Bearer secret" {
		t.Errorf("GET same-origin redirect: err=%v auth=%q", err, sameGet.Header.Get("Authorization"))
	}

	crossGet, _ := http.NewRequest(http.MethodGet, "https://pipelines.actions.githubusercontent.com/logs", nil)
	crossGet.Header.Set("Authorization", "Bearer secret")
	if err := CheckRedirect(crossGet, []*http.Request{origGet}); err != nil || crossGet.Header.Get("Authorization") != "" {
		t.Errorf("GET cross-origin redirect: err=%v auth=%q", err, crossGet.Header.Get("Authorization"))
	}
}
