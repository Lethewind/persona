package codexdaemon

import "strings"

// CompactCommand reports whether text is Codex's own /compact command and
// nothing else, with no photos. A skill would be named in the text, so none
// goes with it either. The app-server runs no slash commands: the node sends
// this as thread/compact/start instead of a model turn.
func CompactCommand(text string, imageCount int) bool {
	return imageCount == 0 && strings.TrimSpace(text) == "/compact"
}
