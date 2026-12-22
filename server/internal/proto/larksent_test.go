package proto

import "testing"

func TestAgentAPIWriteGET(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		method string
		path   string
		want   bool
	}{
		{"canonical export", "GET", "/maintenance/export", true},
		{"canonical head", "HEAD", "/documents/share/password", true},
		{"lowercase method", "get", "/links/open", true},
		{"post is not write get", "POST", "/maintenance/export", false},
		{"ordinary read", "GET", "/conversations/feed-1/messages", false},
		{"percent-encoded export", "GET", "/maintenance/%65xport", true},
		{"percent-encoded head password", "HEAD", "/documents/share/%70assword", true},
		{"percent-encoded links open", "GET", "/links/%6fpen", true},
		{"percent-encoded qr-code", "GET", "/conversations/feed-1/%71r-code", true},
		{"percent-encoded share-link", "GET", "/calendar/event/ev-1/%73hare-link", true},
		{"percent-encoded my-link", "GET", "/contacts/%6dy-link", true},
		{"percent-encoded audio", "GET", "/meetings/participants/p-1/%61udio", true},
		{"case-obfuscated literal", "GET", "/links/Open", true},
		{"case-obfuscated percent-encoded", "GET", "/maintenance/%45xport", true},
		{"query suffix", "GET", "/links/open?url=https%3A%2F%2Fexample.invalid", true},
		{"fragment suffix", "GET", "/maintenance/export#section", true},
		{"duplicate slash", "GET", "/maintenance//export", true},
		{"dot segment", "GET", "/maintenance/./export", true},
		{"dot-dot segment", "GET", "/a/../maintenance/export", true},
		{"percent-encoded dot-dot segment", "GET", "/a/%2e%2e/maintenance/%65xport", true},
		{"trailing slash", "GET", "/conversations/feed-1/qr-code/", true},
		{"wildcard with encoded slash stays single segment", "GET", "/conversations/a%2Fb/qr-code", true},
		{"empty wildcard segment does not match", "GET", "/conversations//qr-code", false},
		{"malformed escape in wildcard stays matched", "GET", "/conversations/%zz/qr-code", true},
		{"malformed escape in literal does not match", "GET", "/maintenance/%zz", false},
		{"empty path", "GET", "", false},
		{"root path", "GET", "/", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := AgentAPIWriteGET(tc.method, tc.path); got != tc.want {
				t.Errorf("AgentAPIWriteGET(%q, %q) = %v, want %v", tc.method, tc.path, got, tc.want)
			}
		})
	}
}
