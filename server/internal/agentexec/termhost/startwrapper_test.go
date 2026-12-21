package termhost

import "testing"

func TestPaneStartExitAgentStartScriptArgvIsOwnWrapper(t *testing.T) {
	if !OwnStartWrapperArgv([]string{"zsh", "-c", ". /home/u/.persona/agent-start-4019585618.sh"}) {
		t.Fatal("agent-start sourcing line must be recognised as the own wrapper")
	}
	if OwnStartWrapperArgv([]string{"-zsh"}) {
		t.Fatal("an interactive login shell must not look like the own wrapper")
	}
}
