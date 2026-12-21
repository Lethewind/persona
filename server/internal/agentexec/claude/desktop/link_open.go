package desktop

import (
	"context"
	"errors"
)

// OpenSessionLink validates a claude:// desktop link and hands it to the shell
// opener only when the platform reports the protocol registered. The
// registration probe and opener are injected so the rule stays platform-free;
// the node supplies the Windows registry probe and shell open. The context is
// checked first so a cancelled send never touches the registry or shell.
func OpenSessionLink(ctx context.Context, link string, registered func() bool, open func(string) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !ValidSessionLink(link) {
		return errors.New("invalid Claude desktop session link")
	}
	if !registered() {
		return errors.New("claude:// is not registered")
	}
	return open(link)
}
