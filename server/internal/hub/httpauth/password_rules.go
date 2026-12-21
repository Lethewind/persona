package httpauth

import (
	"crypto/sha256"
	"encoding/base64"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/lazyre"
)

// Pure format/digest rules for the password-PAKE sign-in and PKCE exchange (#34788 Phase 2a).
// The PAKE state machine and HTTP handlers stay in the hub root; these predicates are shared by
// the handlers and their fixture-free tests.

// PKCEChallengePattern is the base64url SHA-256 challenge alphabet/length produced by the
// client (43 characters).
var PKCEChallengePattern = lazyre.New(`^[A-Za-z0-9_-]{43}$`)

// PKCEVerifierPattern bounds the raw PKCE verifier (RFC 7636: 43–128 unreserved characters).
var PKCEVerifierPattern = lazyre.New(`^[A-Za-z0-9._~-]{43,128}$`)

// PKCEChallenge encodes the SHA-256 of a verifier the same way the exchange handler did.
func PKCEChallenge(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// ValidPasswordLoginKind reports the client kinds the password start accepts.
func ValidPasswordLoginKind(kind string) bool {
	return kind == "web" || kind == "phone" || kind == "desktop"
}

// PasswordRevision returns the stored PAKE record revision, or "" when no password is
// configured. It is the revision the admin state view and optimistic save compare against.
func PasswordRevision(p *db.ClientPassword) string {
	if p == nil {
		return ""
	}
	return p.Revision
}
