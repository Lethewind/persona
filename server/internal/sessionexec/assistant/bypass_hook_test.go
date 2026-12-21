package assistant

import "testing"

func TestAssistantBypassHookTagMatching(t *testing.T) {
	for _, tag := range BypassHookTags {
		if !IsBypassHookCommand("extension hook --config-dir '/tmp/a b' " + tag) {
			t.Errorf("existing tag not recognized: %s", tag)
		}
		if IsBypassHookCommand("extension hook " + tag + ".other") {
			t.Errorf("a suffix is not the ownership marker: %s.other", tag)
		}
	}
	for _, command := range []string{"", "extension hook", "extension hook --persona-extension=agent-bypass-allow extra"} {
		if IsBypassHookCommand(command) {
			t.Errorf("unrelated command accepted: %q", command)
		}
	}
}
