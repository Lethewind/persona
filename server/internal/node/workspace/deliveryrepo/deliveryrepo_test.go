package deliveryrepo_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/node/workspace/deliveryrepo"
)

func TestNormalize(t *testing.T) {
	for raw, want := range map[string]string{
		"Example/Project":                     "example/project",
		"github.com/example/project":          "github.com/example/project",
		"https://github.com/example/project/": "github.com/example/project",
		"git.example.com:8443/team/app":       "git.example.com:8443/team/app",
		"https://git.example.com:8443/t/a/":   "git.example.com:8443/t/a",
		"git.example.com:0/team/app":          "",
		"git.example.com:bad/team/app":        "",
		"example/team:8443":                   "",
		"example/../secret":                   "",
		"example/project?x=1":                 "",
		"not-a-repository":                    "",
	} {
		if got := deliveryrepo.Normalize(raw); got != want {
			t.Fatalf("normalize %q = %q, want %q", raw, got, want)
		}
	}
}

func TestRequestedMatchesRegistration(t *testing.T) {
	for _, tc := range []struct {
		name, repository, url, configured string
		want                              bool
	}{
		{"host-qualified request, path-only registration", "github.com/example/project", "", "example/project", true},
		{"URL request, host-qualified registration", "team/other", "https://git.example.com/team/other", "git.example.com/team/other", true},
		{"port-qualified URL", "team/port", "https://git.example.com:8443/team/port", "git.example.com:8443/team/port", true},
		{"different port", "team/port", "https://git.example.com/team/port", "git.example.com:8443/team/port", false},
		{"foreign host", "team/app", "https://evil.example/team/app", "github.com/team/app", false},
		{"host-blind request, host-qualified registration", "team/other", "", "git.example.com/team/other", false},
		{"unrelated repository", "example/unrelated", "", "example/project", false},
		{"no repository", "", "", "example/project", false},
	} {
		got := deliveryrepo.Requested(tc.repository, tc.url).Matches(deliveryrepo.Split(tc.configured))
		if got != tc.want {
			t.Fatalf("%s: matched = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestRequestedPath(t *testing.T) {
	if got := deliveryrepo.Requested("team/other", "https://git.example.com/Team/Other.git").Path(); got != "team/other" {
		t.Fatalf("URL request path = %q", got)
	}
	if got := deliveryrepo.Requested("not-a-repository", "").Path(); got != "" {
		t.Fatalf("invalid request path = %q", got)
	}
}

func TestMatchesOrigin(t *testing.T) {
	requested := deliveryrepo.Requested("example/project", "https://git.example.com/example/project")
	for origin, want := range map[string]bool{
		"git.example.com/example/project":                          true,
		"account-0123456789abcdef@git.example.com/example/project": true,
		"code.example.com/example/project":                         false,
		"git.example.com/example/other":                            false,
		"file:/home/agent/example/project":                         false,
	} {
		if got := requested.MatchesOrigin(origin); got != want {
			t.Fatalf("origin %q matched = %v, want %v", origin, got, want)
		}
	}
	if (deliveryrepo.Ref{}).MatchesOrigin("git.example.com/example/project") {
		t.Fatal("a request without a repository matched an origin")
	}
}
