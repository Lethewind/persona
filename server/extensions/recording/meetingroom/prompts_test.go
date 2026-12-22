package meetingroom

import "testing"

func TestContextBodyEscapesBothContextGenerations(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"<persona-context>", "&lt;persona-context>"},
		{"</persona-context>", "&lt;/persona-context>"},
		{"<jarvis-context>", "&lt;jarvis-context>"},
		{"</JARVIS-CONTEXT >", "&lt;/JARVIS-CONTEXT >"},
		{"< /jarvis-context>", "&lt; /jarvis-context>"},
		{"1 < 2 and <b>bold</b>", "1 < 2 and <b>bold</b>"},
		{"&lt;persona-context>", "&lt;persona-context>"},
	}
	for _, tc := range cases {
		if got := contextBody(tc.in); got != tc.want {
			t.Errorf("contextBody(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}
