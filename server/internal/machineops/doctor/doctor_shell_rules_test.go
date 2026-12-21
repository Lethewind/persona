package doctor_test

// Shell command-word and hooks-config extraction rules. These are pure string
// rules; the node-only rootAssign integration assertion stays in node.

import (
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/machineops/doctor"
	"github.com/nwverse/persona/server/internal/osproc"
)

func TestShellFirstWordRules(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"/usr/bin/personad hook":       "/usr/bin/personad",
		"'/opt/my dir/personad' hook":  "/opt/my dir/personad",
		`'/opt/it'\''s/personad' hook`: "/opt/it's/personad",
		"  /bin/x":                     "/bin/x",
		"":                             "",
		"'/unterminated hook":          "",
		// The node's directory in front (rootAssign) is not the program.
		"PERSONA_HOME=/h/.persona /usr/bin/personad hook":          "/usr/bin/personad",
		"PERSONA_HOME='/h/my dir' A=1 '/opt/my dir/personad' hook": "/opt/my dir/personad",
		"PERSONA_HOME=/h/.persona":                                 "",
		"'/opt/a=b/personad' hook":                                 "/opt/a=b/personad",
		"/opt/a=b/personad hook":                                   "/opt/a=b/personad",
		`PERSONA_HOME='/it'\''s' '/opt/it'\''s/personad' hook`:     "/opt/it's/personad",
	} {
		if got := doctor.ShellFirstWord(in); got != want {
			t.Errorf("shellFirstWord(%q) = %q, want %q", in, got, want)
		}
	}
	// Whatever shellQuote writes reads back the same.
	for _, p := range []string{"/a/b", "/a b/c", "/it's/x", "/q\"x/y", `/back\slash/x`, `/it\'s/x`} {
		if got := doctor.ShellFirstWord(osproc.ShellQuote(p) + " hook"); got != p {
			t.Errorf("round trip of %q: %q", p, got)
		}
	}
}

// A shell-form hook's program is its command line's first word; an exec-form one's ("args" given) is its command as it
// is, spaces included.
func TestConfigCommandsBothForms(t *testing.T) {
	t.Parallel()
	b := []byte(`{"hooks": {
		"Stop": [{"hooks": [{"type": "command", "command": "'/opt/my dir/personad' hook"}]}],
		"MessageDisplay": [{"hooks": [{"type": "command", "command": "/opt/my dir/persona-node", "args": ["hook"]}]}],
		"Notification": [{"hooks": [{"type": "command", "command": "/opt/no args", "args": []}]}]
	}}`)
	got := doctor.ConfigCommands(b)
	slices.Sort(got)
	if want := []string{"/opt/my dir/persona-node", "/opt/my dir/personad", "/opt/no args"}; !slices.Equal(got, want) {
		t.Fatalf("configCommands = %q, want %q", got, want)
	}
}
