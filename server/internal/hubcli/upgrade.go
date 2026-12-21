package hubcli

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/nwverse/persona/server/internal/clitext"
	"github.com/nwverse/persona/server/internal/hub"
)

// ErrUpgradeCheck means the command printed a verdict that prevents a direct start.
var ErrUpgradeCheck = errors.New("upgrade check refused a direct start")

// allowClientIncompatFlag is the explicit operator override for the client-version warning.
const allowClientIncompatFlag = "--allow-client-incompat"

func Upgrade(ctx context.Context, args []string, out io.Writer) error {
	usage := clitext.Named("usage: personad upgrade check")
	help := usage + "\n  " + allowClientIncompatFlag + "  start even when registered clients are too old (the warning list is still printed)"
	if len(args) == 1 && (clitext.IsHelpArg(args[0]) || args[0] == "help") ||
		len(args) == 2 && args[0] == "check" && clitext.IsHelpArg(args[1]) {
		_, err := fmt.Fprintln(out, help)
		return err
	}
	if len(args) == 1 && args[0] == "check" {
		return runUpgradeCheck(ctx, out, false)
	}
	if len(args) == 2 && args[0] == "check" && args[1] == allowClientIncompatFlag {
		return runUpgradeCheck(ctx, out, true)
	}
	return clitext.UsageError(usage)
}

func runUpgradeCheck(ctx context.Context, out io.Writer, allowClientIncompat bool) error {
	allowed, err := hub.UpgradeCheck(ctx, out, allowClientIncompat)
	if err != nil {
		return err
	}
	if !allowed {
		return ErrUpgradeCheck
	}
	return nil
}
