package dispatchwait

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/dispatch/dispatchwaitwire"
)

// The wire shapes are the contract package's; aliases keep the component's call site short without declaring a
// second exported record set.
type (
	Condition            = dispatchwaitwire.Condition
	RegisterRequest      = dispatchwaitwire.RegisterRequest
	RegisterResult       = dispatchwaitwire.RegisterResult
	Observation          = dispatchwaitwire.Observation
	Event                = dispatchwaitwire.Event
	Wake                 = dispatchwaitwire.Wake
	ResumeResult         = dispatchwaitwire.ResumeResult
	Record               = dispatchwaitwire.Record
	KeyMaterial          = dispatchwaitwire.KeyMaterial
	BackgroundCompletion = dispatchwaitwire.BackgroundCompletion
	TodoID               = dispatchwaitwire.TodoID
	WaitID               = dispatchwaitwire.WaitID
	AttemptID            = dispatchwaitwire.AttemptID
	EventID              = dispatchwaitwire.EventID
	TaskID               = dispatchwaitwire.TaskID
)

// Stable code and outcome aliases.
const (
	KindPR            = dispatchwaitwire.KindPR
	KindCI            = dispatchwaitwire.KindCI
	KindDeploy        = dispatchwaitwire.KindDeploy
	KindBatch         = dispatchwaitwire.KindBatch
	KindBackground    = dispatchwaitwire.KindBackground
	TriggerChanged    = dispatchwaitwire.TriggerChanged
	TriggerMatch      = dispatchwaitwire.TriggerMatch
	OutcomeOpen       = dispatchwaitwire.OutcomeOpen
	OutcomeHit        = dispatchwaitwire.OutcomeHit
	OutcomeTimeout    = dispatchwaitwire.OutcomeTimeout
	OutcomeCancelled  = dispatchwaitwire.OutcomeCancelled
	OutcomeSuperseded = dispatchwaitwire.OutcomeSuperseded

	CodeWaiting         = dispatchwaitwire.CodeWaiting
	CodeAlreadyWaiting  = dispatchwaitwire.CodeAlreadyWaiting
	CodeSatisfied       = dispatchwaitwire.CodeSatisfied
	CodeRejected        = dispatchwaitwire.CodeRejected
	CodeStaleGeneration = dispatchwaitwire.CodeStaleGeneration
	CodeStaleRevision   = dispatchwaitwire.CodeStaleRevision
)

// ErrRejected marks a request that fails admission: unknown condition kind, missing identity or a revision the
// store does not accept. Callers must fall back to the legacy dispatch path rather than park the task.
var ErrRejected = errors.New("dispatchwait: condition wait rejected")

// ErrConflict marks a durable record whose state or revision does not allow the requested transition. It is a
// normal racing outcome, not a fault: the caller re-reads and recomputes.
var ErrConflict = errors.New("dispatchwait: wait record conflicts with current state")

// Key derives the deterministic wait key per the contract: task, revision, action key, generation, trusted
// condition reference and baseline. Two registrations of the same logical wait collide; a changed generation or
// condition is a new wait.
func Key(m KeyMaterial) string {
	raw, _ := json.Marshal(struct {
		TodoID     string `json:"todo_id"`
		Revision   string `json:"revision"`
		ActionKey  string `json:"action_key"`
		Generation int    `json:"generation"`
		Kind       string `json:"kind"`
		Reference  string `json:"reference"`
		Trigger    string `json:"trigger"`
		Target     string `json:"target"`
		Baseline   string `json:"baseline"`
	}{string(m.TodoID), m.Revision, m.ActionKey, m.Generation, m.Condition.Kind, m.Condition.Reference,
		m.Condition.Trigger, m.Condition.Target, m.Baseline})
	sum := sha256.Sum256(raw)
	return "dw1_" + hex.EncodeToString(sum[:16])
}

// WaitIDOf returns the per-registration identity. The key already covers generation and condition, so the id is
// the same stable digest and stores can key rows without a separate sequence.
func WaitIDOf(m KeyMaterial) WaitID { return WaitID(Key(m)) }

// ValidateRequest checks admission shape and the whitelist. It never inspects credentials or commands.
func ValidateRequest(r RegisterRequest) error {
	if strings.TrimSpace(string(r.TodoID)) == "" {
		return fmt.Errorf("%w: todo_id is required", ErrRejected)
	}
	if strings.TrimSpace(r.Revision) == "" {
		return fmt.Errorf("%w: revision is required", ErrRejected)
	}
	if strings.TrimSpace(r.ActionKey) == "" {
		return fmt.Errorf("%w: action_key is required", ErrRejected)
	}
	if r.Generation < 0 {
		return fmt.Errorf("%w: generation must be nonnegative", ErrRejected)
	}
	if err := ValidateCondition(r.Condition); err != nil {
		return err
	}
	if r.Deadline.IsZero() {
		return fmt.Errorf("%w: deadline is required", ErrRejected)
	}
	return nil
}

// ValidateCondition enforces the trusted-condition whitelist and trigger shape.
func ValidateCondition(c Condition) error {
	switch c.Kind {
	case KindPR, KindCI, KindDeploy, KindBatch, KindBackground:
	default:
		return fmt.Errorf("%w: condition kind %q is not in the trusted whitelist", ErrRejected, c.Kind)
	}
	if strings.TrimSpace(c.Reference) == "" || len(c.Reference) > 512 {
		return fmt.Errorf("%w: condition reference is required and bounded to 512 bytes", ErrRejected)
	}
	switch c.Trigger {
	case TriggerChanged:
		return nil
	case TriggerMatch:
		if c.Target == "" || len(c.Target) > 2048 {
			return fmt.Errorf("%w: match requires a nonempty target of at most 2048 bytes", ErrRejected)
		}
		return nil
	default:
		return fmt.Errorf("%w: trigger must be changed or match", ErrRejected)
	}
}

// Evaluate reports whether an observation satisfies the condition against the stored baseline. For changed, any
// difference from BaselineValue counts; for match, the value is a literal substring of Target, matching hub watch
// semantics. Regex evaluation stays inside a trusted adapter that reports the resulting value.
func Evaluate(c Condition, baseline string, obs Observation) bool {
	switch c.Trigger {
	case TriggerMatch:
		return strings.Contains(obs.Value, c.Target)
	case TriggerChanged:
		if baseline == "" {
			// No baseline value: the first read establishes it and cannot itself prove a change unless the
			// adapter reports an explicit cursor advance.
			return obs.Changed && obs.Cursor != ""
		}
		return obs.Value != baseline
	default:
		return false
	}
}

// Terminal reports whether outcome ends the wait without a wake.
func Terminal(outcome string) bool {
	switch outcome {
	case OutcomeTimeout, OutcomeCancelled, OutcomeSuperseded:
		return true
	}
	return false
}

// Wakes reports whether outcome is a wake-producing terminal state.
func Wakes(outcome string) bool { return outcome == OutcomeHit }
