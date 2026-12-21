package hub

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/nwverse/persona/server/internal/clitext"
	"github.com/nwverse/persona/server/internal/hub/httpauth"
)

// The mesh from the command line on the hub's machine (docs/server/mesh.md "Admin APIs and CLI"):
// bodies live in hub/httpauth/peer_cli.go; root keeps thin wrappers and the test-overridable adminCallLimit.

const peerUsage = httpauth.PeerCLIUsage

var adminCallLimit = 45 * time.Second

// PairPeer prints a code another hub pairs with this one by (`personad hub pair --peer`).
func PairPeer(ctx context.Context) error {
	cfg, err := runningHubConfig()
	if err != nil {
		return err
	}
	return httpauth.RunPairPeer(ctx, os.Stdout, os.Stderr, cfg.adminCall)
}

// PeerCommand runs `personad hub peer add|list|remove|center`.
func PeerCommand(ctx context.Context, args []string, stdin io.Reader, out io.Writer) error {
	if httpauth.PeerHelpAsked(args) {
		fmt.Fprintln(out, clitext.Named(httpauth.PeerCLIUsage))
		return nil
	}
	if err := checkPeerArgs(args); err != nil {
		return err
	}
	cfg, err := runningHubConfig()
	if err != nil {
		return err
	}
	return httpauth.RunPeerCommand(ctx, args, stdin, out, cfg.adminCall)
}

func checkPeerArgs(args []string) error { return httpauth.CheckPeerArgs(args) }

// cliError is a command's error in the terminal's language, wrapping what it is about.
type cliError struct {
	text string
	err  error
}

func (e *cliError) Error() string { return e.text }
func (e *cliError) Unwrap() error { return e.err }

// adminCallError is the hub refusing an adminCall: its text and apierr code.
type adminCallError struct {
	status int
	code   string
	text   string
}

func (e *adminCallError) Error() string { return e.text }
func (e *adminCallError) Code() string  { return e.code }

func (c *Config) adminCall(ctx context.Context, method, path string, body, out any) error {
	err := httpauth.LoopbackAdminCall(ctx, c.Listen, c.Token, adminCallLimit, method, path, body, out)
	var ce interface {
		Status() int
		Code() string
		Error() string
	}
	if errors.As(err, &ce) {
		return &adminCallError{status: ce.Status(), code: ce.Code(), text: ce.Error()}
	}
	return err
}
