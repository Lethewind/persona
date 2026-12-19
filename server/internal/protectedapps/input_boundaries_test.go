package protectedapps

import "testing"

func TestInputHostEscapes(t *testing.T) {
	const encoded = "%D0%B0bc.invalid"
	for _, tc := range []struct {
		name, authority string
		want            bool
	}{
		{"bad_end", encoded + "%zz", true},
		{"bad_start", "%zz" + encoded, true},
		{"adjacent", "%" + encoded + "%2", true},
		{"bad_port", encoded + "%:bad", true},
		{"literal", "\u0430bc.invalid%zz", true},
		{"raw_mixed", "%2A\u0436%!", true},
		{"ascii", "%61bc.invalid%zz", false},
		{"once", "%25D0%25B0bc.invalid%zz", false},
		{"path", "demo.invalid%zz/" + encoded, false},
		{"backslash", "demo.invalid%zz\\" + encoded, false},
		{"query", "demo.invalid%zz?q=" + encoded, false},
		{"fragment", "demo.invalid%zz#" + encoded, false},
		{"userinfo", encoded + "%zz@demo.invalid", false},
		{"port", "demo.invalid:" + encoded + "%zz", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := spoofedHost("https://" + tc.authority); got != tc.want {
				t.Errorf("spoofedHost = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestInputQuotedRefBoundary(t *testing.T) {
	const ref = "op://Demo/Example Login/username"
	const raw = "SECRET_KEY=synthetic_value_1234"
	const sensitive = "secret_env_credential"
	for _, tc := range []struct {
		name, value, want string
	}{
		{"and", "'" + ref + "'&& next", ""},
		{"or", "\"" + ref + "\"||next", ""},
		{"pipe", "'" + ref + "'|next", ""},
		{"background", "'" + ref + "'& next", ""},
		{"in", "'" + ref + "'<file", ""},
		{"out", "'" + ref + "'>file", ""},
		{"append", "'" + ref + "'>>file", ""},
		{"later_and", "'" + ref + "'&&" + raw, sensitive},
		{"later_or", "'" + ref + "'||" + raw, sensitive},
		{"later_pipe", "'" + ref + "'|" + raw, sensitive},
		{"later_redirect", "'" + ref + "'>" + raw, sensitive},
		{"later_space", "'" + ref + "'|| " + raw, sensitive},
		{"suffix", "'" + ref + "'extra|next", sensitive},
		{"unclosed", "'" + ref + "&& next", sensitive},
		{"unquoted", "op://Demo/Record/field|next", sensitive},
		{"wrong_shape", "'op://Demo/Record'&& next", sensitive},
		{"other_provider", "'demo://Demo/Record/field'|next", sensitive},
		{"concatenated", "'" + ref + "'<(more)", sensitive},
		{"concatenated_out", "'" + ref + "'>(more)", sensitive},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := detectSecretKind("AUTH_TOKEN=" + tc.value); got != tc.want {
				t.Errorf("classification = %q, want %q", got, tc.want)
			}
		})
	}
}
