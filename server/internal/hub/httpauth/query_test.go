package httpauth

import (
	"strings"
	"testing"
)

func TestLoggedQueryShape(t *testing.T) {
	atLimit := strings.Repeat("q=some%20words&", 32) + "turns=2"
	maskedPrefix := "?q=…" + strings.Repeat("&q=…", 31)
	for _, tc := range []struct {
		name string
		raw  string
		want string
	}{
		{"turn window", "turns=2&fold_work=1&lazy_images=1", "?fold_work=1&lazy_images=1&turns=2"},
		{"background fold", "turns=2&fold_background=1", "?fold_background=1&turns=2"},
		{"turn count", "turns=2", "?turns=2"},
		{"delta", "after_seq=94", "?after_seq=94"},
		{"sequence range", "from_seq=24&through_seq=81", "?from_seq=24&through_seq=81"},
		{"input metadata", "user_inputs=1&meta_only=1", "?meta_only=1&user_inputs=1"},
		{"navigation", "around_seq=94&radius=5&preview=94%3A42&history=7", "?around_seq=94&history=…&preview=…&radius=5"},
		{"session list options", "counts=1&cross_machine_hierarchy=1&facets=1&include_archived=1&include_hidden=1&cursor=42",
			"?counts=1&cross_machine_hierarchy=1&cursor=…&facets=1&include_archived=1&include_hidden=1"},
		{"feed paging", "snapshot=0&paginate=1&since=42", "?paginate=1&since=…&snapshot=0"},
		{"free text", "q=some%20words", "?q=…"},
		{"numeric search", "q=13800138000", "?q=…"},
		{"numeric id", "id=42", "?id=…"},
		{"numeric user content", "otp=123456&phone=123456789", "?otp=…&phone=…"},
		{"path", "dir=%2Fexample%2Fpath", "?dir=…"},
		{"integer length", "offset=012345678&limit=1234567890", "?limit=…&offset=012345678"},
		{"other numbers", "after_seq=-2&before_seq=1.5&limit=%2B3&offset=1e2&turns=%EF%BC%92", "?after_seq=…&before_seq=…&limit=…&offset=…&turns=…"},
		{"booleans", "summary=true&fold_work=false&lazy_images=TRUE&q=false", "?fold_work=false&lazy_images=…&q=…&summary=true"},
		{"empty values", "flag&filter=&summary=&token=", "?filter=&flag=&summary=&token="},
		{"numeric token", "token=123", "?token=…"},
		{"avatar call", "call=5f3a9c0e7b2d4f61a8e9d0c1b2a39485", "?call=…"},
		{"api key", "api_key=abc", "?api_key=…"},
		{"credential names", "my_token_hint=42&client_secret_hint=true&new_password=", "?client_secret_hint=…&my_token_hint=…&new_password="},
		{"encoded credential", "%74oken=123456", "?token=…"},
		{"dotted name", "oauth.code=123456", "??=…"},
		{"uppercase name", "TurnS=2", "??=…"},
		{"uppercase credential", "State=", "??="},
		{"name length", strings.Repeat("a", 32) + "=1&" + strings.Repeat("a", 33) + "=2", "?" + strings.Repeat("a", 32) + "=…&?=…"},
		{"encoded delimiter", "part%26name=2", "??=…"},
		{"encoded non-ASCII", "%E9%9B%AA=1", "??=…"},
		{"encoded identifier", "turn%73=%32", "?turns=2"},
		{"repeated names", "turns=0&a=7&turns=false&turns=words&turns=", "?a=…&turns=0&turns=false&turns=…&turns="},
		{"exact limit", atLimit, maskedPrefix + "&turns=2"},
		{"truncated", atLimit + "&z=1", maskedPrefix + "…"},
		{"empty query", "", ""},
		{"empty fields", "&&", ""},
		{"bad escape", "turns=2&q=%2", "?…"},
		{"bad semicolon", "turns=2&q=words;more", "?…"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := LoggedQueryShape(tc.raw); got != tc.want || len(got) > loggedQueryLimit {
				t.Errorf("query shape = %q (%d bytes), want %q", got, len(got), tc.want)
			}
		})
	}
	for _, name := range []string{
		"access_token", "key", "apikey", "secret", "code", "passcode", "pin", "password", "passwd",
		"signature", "sig", "auth", "authorization", "session_token", "state", "pair",
	} {
		t.Run(name, func(t *testing.T) {
			if got, want := LoggedQueryShape(name+"=false&"+name+"="), "?"+name+"=…&"+name+"="; got != want {
				t.Errorf("query shape = %q, want %q", got, want)
			}
		})
	}
}
