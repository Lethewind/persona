package node

import (
	"context"
	"io"

	"github.com/nwverse/persona/server/internal/agentexec/agy/profile"
)

// Login/status rendering for managed profiles. The token inspection, OAuth URL
// validation and line-filtering writer live in agentexec/agy/profile; the node
// root supplies the platform CLI finder through the leaf's injected port.

const agyProfileToken = profile.TokenFile

func readAgyProfileSignIn(home, id string) (string, bool, error) {
	return profile.ReadSignIn(home, id)
}

func agyProfileBinding(identity string, signedIn bool) string {
	return profile.Binding(identity, signedIn)
}

// LoginAgyProfile invokes the installed CLI's OAuth login in the profile HOME.
func LoginAgyProfile(ctx context.Context, home, id string, noBrowser bool, in io.Reader, out io.Writer) error {
	return profile.LoginWith(ctx, home, id, noBrowser, in, out, findAgyExecutable)
}
