package assistant

import "testing"

// TestEnvLineTrimsUnquotedTrailingValueSpace pins the node launcher envLine
// contract after the W9-D5 move: an unquoted value loses its trailing whitespace
// left after a ` #` comment separator, while a quoted value keeps its exact
// inner bytes.
func TestEnvLineTrimsUnquotedTrailingValueSpace(t *testing.T) {
	cases := []struct {
		line  string
		wantK string
		wantV string
	}{
		{"FOO = spaced  # note", "FOO", "spaced"},
		{"FOO=bar  # note", "FOO", "bar"},
		{"FOO = spaced  ", "FOO", "spaced"},
		{`A="x # y" # z`, "A", "x # y"},
		{`Q="  keep inner  "`, "Q", "  keep inner  "},
		{"SINGLE='it''s'", "SINGLE", "it"},
	}
	for _, tc := range cases {
		k, v, ok := EnvLine(tc.line)
		if !ok {
			t.Errorf("EnvLine(%q) ok = false, want true", tc.line)
			continue
		}
		if k != tc.wantK || v != tc.wantV {
			t.Errorf("EnvLine(%q) = (%q, %q), want (%q, %q)", tc.line, k, v, tc.wantK, tc.wantV)
		}
	}
}
