// Package approval carries a prepared assistant mutation between its owner and
// the interaction coordinator. Executable closures remain process-local and are
// never serialized; operations that survive manager restarts supply a versioned,
// credential-free Durable descriptor executed by a registered family executor.
package approval

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// ErrStale says the current state no longer produces the proposal on the card.
// The operation must not apply; the owner needs a fresh card.
var ErrStale = errors.New("the proposal is stale; ask for a fresh approval")

// ErrNotApplied says execution had not started, so no side effect is possible.
// It is for validation and durability failures before Apply, never for an Apply
// error whose side effects are unknown.
var ErrNotApplied = errors.New("the operation was not applied")

// Operation is one immutable proposal and its owner-specific apply path. Apply
// must recheck current state immediately before changing anything. Discard
// releases any owner-side handle without applying; it is optional for direct
// in-process operations and used by the hub's retained settings handle.
type Operation struct {
	// LayoutRestore is a revision-bound inverse for the separately stored public layout.
	LayoutRestore json.RawMessage `json:"-"`
	// ScopedSwitch is populated only by the single-extension switch setter.
	ScopedSwitch func() (key, installation, revision string, enabled, request bool) `json:"-"`

	ExtensionConfig interface {
		Snapshot() (string, string, json.RawMessage, json.RawMessage)
		Commit(context.Context) (string, error)
	} `json:"-"`

	// OwnerOnly disables autonomous cardless approval for this prepared operation
	// (e.g. when the caller already determined autonomous execution is ineligible
	// and skipped autonomous-only privacy screening). Never serialized.
	OwnerOnly bool `json:"-"`

	// Replacement identifies equivalent proposals within a conversation. A new
	// operation replaces an older one only after that older card is Clarifying.
	Replacement string
	Apply       func(context.Context, proto.Resolution) (string, error)
	Discard     func(context.Context, string)
	// Denied and Unanswered preserve each tool's existing non-approval result.
	Denied     string
	Unanswered string
	// InitialWait, when positive, caps a clarifiable card's initial blocking window
	// before detaching into waiting state without shortening ix.ExpiresAt for one-shot fallback.
	InitialWait time.Duration
	// Durable is an optional versioned, credential-free operation descriptor that
	// lets a manager-owned prepared card survive restarts via a deterministic
	// family executor. Closures above are never serialized.
	Durable *Durable
}

// InitialWaitOr returns InitialWait when positive and smaller than def, else def.
func (o Operation) InitialWaitOr(def time.Duration) time.Duration {
	if o.InitialWait > 0 && o.InitialWait < def {
		return o.InitialWait
	}
	return def
}

// Outcome is what the original tool call returns. Clarifying is non-final: the
// same card and prepared operation remain pending for a later genuine Allow or
// Deny. Text is the tool result in either phase.
type Outcome struct {
	Clarifying bool   `json:"clarifying,omitempty"`
	Text       string `json:"text"`
}

// ClarifyingText explicitly prevents the model from issuing an equivalent card.
const ClarifyingText = "The owner asked a question about this approval. It is not an approval decision and nothing changed. The question arrives as a separate owner message; answer it then. The original approval card remains valid and is still pending; do not retry the tool or create another approval. A later message reports its outcome."

// WaitingText is the original tool call's non-final result when the owner has not answered within the card's decision
// window: the card stays pending on the owner's apps (the Persona app and the web), where they can still approve it,
// whether or not a notification reached them.
const WaitingText = "The owner has not answered this approval yet. Nothing changed. End this turn now. The card stays pending in the Persona app and web, where the owner can still allow or deny it, even without a notification; do not retry the tool or create another approval. A later message will report its outcome."
