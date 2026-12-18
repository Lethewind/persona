package terminaldetectors

import "testing"

// TestEnvCommandIndexBareDoubleDash pins the ARK P2 fix: ["env", "--"] has no
// command after the separator and must return -1 instead of the out-of-range
// index 2, which the caller would dereference.
func TestEnvCommandIndexBareDoubleDash(t *testing.T) {
	cases := []struct {
		argv []string
		want int
	}{
		{argv: []string{"env", "--"}, want: -1},
		{argv: []string{"env", "--", "claude"}, want: 2},
		{argv: []string{"env", "-u", "FOO", "--", "claude"}, want: 4},
		{argv: []string{"env", "FOO=1", "claude"}, want: 2},
		{argv: []string{"env"}, want: -1},
		{argv: []string{"env", "FOO=1"}, want: -1},
	}
	for _, tc := range cases {
		got := envCommandIndex(tc.argv)
		if got != tc.want {
			t.Errorf("envCommandIndex(%v) = %d, want %d", tc.argv, got, tc.want)
		}
	}
}

// TestClaudeCLIPathArgvTrailingDoubleDashDoesNotPanic exercises the caller
// path that previously indexed argv[len(argv)] and panicked.
func TestClaudeCLIPathArgvTrailingDoubleDashDoesNotPanic(t *testing.T) {
	if claudeCLIPathArgv([]string{"env", "--"}) {
		t.Fatal("a bare env -- must not identify a Claude CLI command")
	}
	if !claudeCLIPathArgv([]string{"env", "--", "claude"}) {
		t.Fatal("env -- claude must still identify Claude")
	}
}
