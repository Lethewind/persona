package triage

import "testing"

// Synthetic matcher lock-in for the history/fast-path shared predicates.
func TestBlockedChatIDTrimsAndFoldsCase(t *testing.T) {
	block := []string{"  SyNtH-ChAt-01  "}
	if !BlockedChat(block, "synth-chat-01", "") {
		t.Fatal("BlockedChat must ignore surrounding whitespace and id case")
	}
	if !BlockedChat([]string{"synth-room"}, "", "  Synth Room  ") {
		t.Fatal("BlockedChat must retain normalized display-name matching")
	}
	if BlockedChat([]string{"other-chat"}, "synth-chat-01", "") {
		t.Fatal("unrelated chat id matched")
	}
}

func TestBlockedSenderTrimsAndBlankDoesNotMatchEmptySpeaker(t *testing.T) {
	if !BlockedSender("  Blocked-Bot  ", []string{" blocked-bot "}) {
		t.Fatal("BlockedSender must trim configured labels and match case-insensitively")
	}
	if BlockedSender("", []string{"   "}) {
		t.Fatal("a whitespace-only block label must not match an empty speaker")
	}
	if BlockedSender("", []string{"blocked-bot"}) {
		t.Fatal("an empty speaker matched a non-empty block label")
	}
}
