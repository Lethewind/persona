package knowledge

import (
	"context"
	"crypto/rand"
	"encoding/hex"

	"github.com/nwverse/persona/server/internal/buswire"
)

// What the knowledge base used of the root package's small helpers, here so it does not reach back for them.

// CodeRecordingDeleted: the recording was deleted here; the phone drops it instead of uploading it again (the root's
// space_recordings.go answers it too).
const CodeRecordingDeleted = "recording_deleted"

// roleExtension is assistantwire.RoleHeader's value for an extension's token (the root's handler.go).
const roleExtension = "extension"

// answerRequest binds a handler to its wire descriptor while leaving parameter validation to the caller; a nil decoder
// lets a parameterless method ignore its input (the root's handleAssistantRequest).
func answerRequest[P, R any](ctx context.Context, _ buswire.Method[P, R], decode func(any) error, run func(context.Context, P) (R, error)) (any, bool, error) {
	var p P
	if decode != nil {
		if err := decode(&p); err != nil {
			return nil, true, err
		}
	}
	out, err := run(ctx, p)
	if err != nil {
		return nil, true, err
	}
	return out, true, nil
}

// randomHex is n random bytes in hex.
func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
