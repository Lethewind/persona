package webasset

import (
	"net/http/httptest"
	"strings"
	"testing"
)

// A prefix is a plain path of plain segments; anything that could leave the base tag's attribute, climb a level or
// name another host is no prefix.
func TestForwardedPrefix(t *testing.T) {
	for _, c := range []struct{ header, want string }{
		{"", ""},
		{"/persona", "/persona"},
		{"/persona/", "/persona"},
		{"/a/b-c_d.e~f", "/a/b-c_d.e~f"},
		{"/", ""},
		// not a plain path: ignored
		{"persona", ""},
		{`/x" onload="alert(1)`, ""},
		{"/x><script>", ""},
		{"/a b", ""},
		{"/a\tb", ""},
		{"/a/../b", ""},
		{"/a/./b", ""},
		{"/..", ""},
		{"//evil.example.com", ""},
		{"/a%2fb", ""},
		{"/" + strings.Repeat("a", MaxPrefix), ""},
	} {
		r := httptest.NewRequest("GET", "/", nil)
		if c.header != "" {
			r.Header.Set("X-Forwarded-Prefix", c.header)
		}
		if got := ForwardedPrefix(r); got != c.want {
			t.Errorf("%q: %q, want %q", c.header, got, c.want)
		}
	}
}
