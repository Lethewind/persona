package tui

// StartDialogMatcher answers the start-up dialogs the node owns (folder trust, first-run screens, the Bypass
// Permissions confirmation when asked for, and the offers it declines). The process entry (nodecmd) supplies the
// node's table; the bridge is a separate process and does not import the node root. It reports the dialog name, the
// keys to send, and whether the dialog is the Bypass Permissions confirmation.
type StartDialogMatcher func(plain string, acceptBypass bool) (name string, keys []string, bypass bool)

// dialogAnswer returns the keys for the screen through the injected matcher, or none when it was not supplied.
func (b *bridge) dialogAnswer(plain string) (name string, keys []string, bypass bool) {
	if b.matchDialog == nil {
		return "", nil, false
	}
	return b.matchDialog(plain, b.spec.AcceptBypass)
}
