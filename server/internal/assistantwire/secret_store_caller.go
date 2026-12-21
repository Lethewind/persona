package assistantwire

import (
	"context"
	"encoding/json"
)

// A node attests a non-assistant secret_store caller only after binding its peer
// process to a local Agent session. The hub keeps this attestation in the call
// context, separate from the session id in the request, so an ordinary cached
// session miss does not turn a verified local caller into an unknown one. It is
// not usable from app or external-A2A ingress: only the authenticated node RPC
// decoder installs it.
type verifiedSecretStoreCallerKey struct{}

type verifiedSecretStoreCaller struct {
	session string
}

// WithVerifiedSecretStoreCaller binds the attestation to the exact session id
// the node verified. A later session remap intentionally loses it.
func WithVerifiedSecretStoreCaller(ctx context.Context, session string) context.Context {
	return context.WithValue(ctx, verifiedSecretStoreCallerKey{}, verifiedSecretStoreCaller{session: session})
}

// VerifiedSecretStoreCaller reports whether ctx carries the node attestation
// for session. It never authorizes a different session id.
func VerifiedSecretStoreCaller(ctx context.Context, session string) bool {
	v, ok := ctx.Value(verifiedSecretStoreCallerKey{}).(verifiedSecretStoreCaller)
	return ok && v.session != "" && v.session == session
}

// MarkVerifiedSecretStoreCaller adds the node attestation only at a local
// verification point, for a caller the node bound to an Agent session itself:
// never an assistant conversation, a guest's, or a desktop app's (whose session
// the app names), and never from a request field.
func MarkVerifiedSecretStoreCaller(params map[string]any, name string, assistant, guest, desktop bool) {
	if name == "secret_store" && !assistant && !guest && !desktop {
		params["verified_secret_store_caller"] = true
	}
}

// LocalToolCallParams preserves the CLI caller's original MCP envelope and
// attests only a secret_store call whose local session binding succeeded.
func LocalToolCallParams(name string, args json.RawMessage, session string, assistant, guest bool) map[string]any {
	params := map[string]any{"name": name, "args": args, "session_id": session, "assistant": assistant, "guest": guest}
	MarkVerifiedSecretStoreCaller(params, name, assistant, guest, false)
	return params
}
