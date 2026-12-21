package profile

import (
	"github.com/nwverse/persona/server/internal/agentexec/agy"
	"github.com/nwverse/persona/server/internal/agentexec/usagequota"
)

// UsageAccount is the account key and label of a profile's usage reading, from its sign-in identity and email
// (ReadSignInAccount). A sign-in that names an email is keyed by it, as the built-in runtime:agy and wrapper readings
// are (usagequota.AgyAccountKey), so the hub merges one account's readings from every profile, computer and source.
// Each computer signs a profile in on its own and gets its own refresh token, so a key derived from the sign-in split
// one account per computer. A sign-in that names no email keeps that per-sign-in key and no label.
func UsageAccount(identity, email string) (key, label string) {
	if email = usagequota.AgyUsageEmail(email); email != "" {
		return usagequota.AgyAccountKey(email), usagequota.CleanText(email, 128)
	}
	return agy.SignInDigest(identity), ""
}
