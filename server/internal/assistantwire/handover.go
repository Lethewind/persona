package assistantwire

import (
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/nwverse/persona/server/internal/buswire"
)

const (
	// MethodManagerHandover coordinates zero-503 Manager hot handover phases across Hub and Nodes.
	MethodManagerHandover = "manager.handover"
	// MethodManagerHandoverPrepare instructs the built-in child manager to freeze, drain, snapshot, and prepare a handover generation.
	MethodManagerHandoverPrepare = "manager.handover.prepare"
	// MethodManagerHandoverAbort instructs a prepared child manager to execute TakeBack after an aborted slot switch.
	MethodManagerHandoverAbort = "manager.handover.abort"
	// EventManagerHandover is the one-way handover phase notification sent to Nodes.
	EventManagerHandover = "manager.handover"
	// EnvHotHandover gates zero-503 Manager hot handover behavior (default off).
	EnvHotHandover = "PERSONA_MANAGER_HOT_HANDOVER"
	// EnvManagerHandover carries the non-secret handover generation spec ("<G+1>" or "<G+1>:takeback").
	EnvManagerHandover = "PERSONA_MANAGER_HANDOVER"
)

// HotHandoverEnabled reports whether PERSONA_MANAGER_HOT_HANDOVER is explicitly enabled (default false/off).
func HotHandoverEnabled() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(EnvHotHandover))) {
	case "1", "true", "on":
		return true
	default:
		return false
	}
}

// ParseHandoverSpec parses PERSONA_MANAGER_HANDOVER ("<G+1>" or "<G+1>:takeback").
func ParseHandoverSpec(raw string) (gen int64, takeback bool, ok bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0, false, false
	}
	if num, cut := strings.CutSuffix(raw, ":takeback"); cut {
		takeback = true
		raw = num
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || n <= 0 {
		return 0, false, false
	}
	return n, takeback, true
}

// FormatHandoverSpec encodes generation gen (and optional takeback suffix) for PERSONA_MANAGER_HANDOVER.
func FormatHandoverSpec(gen int64, takeback bool) string {
	if gen <= 0 {
		return ""
	}
	if takeback {
		return strconv.FormatInt(gen, 10) + ":takeback"
	}
	return strconv.FormatInt(gen, 10)
}

// WithHandoverEnv replaces or removes PERSONA_MANAGER_HANDOVER in env (removes when spec is empty).
func WithHandoverEnv(env []string, spec string) []string {
	prefix := EnvManagerHandover + "="
	out := make([]string, 0, len(env)+1)
	for _, kv := range env {
		if strings.HasPrefix(kv, prefix) {
			continue
		}
		out = append(out, kv)
	}
	if spec != "" {
		out = append(out, prefix+spec)
	}
	return out
}

// HandoverPhase is the closed phase enum carried by manager.handover messages.
type HandoverPhase struct{ wire string }

const (
	handoverPhaseBegin     = "begin"
	handoverPhaseFreeze    = "freeze"
	handoverPhaseConfirmed = "confirmed"
	handoverPhaseAborted   = "aborted"
)

var (
	// HandoverPhaseBegin opens the bounded 15s hold window on Hub and Nodes.
	HandoverPhaseBegin = HandoverPhase{wire: handoverPhaseBegin}
	// HandoverPhaseFreeze is an alias accepted identically to HandoverPhaseBegin.
	HandoverPhaseFreeze = HandoverPhase{wire: handoverPhaseFreeze}
	// HandoverPhaseConfirmed atomically promotes probation -> current and FIFO-replays held traffic.
	HandoverPhaseConfirmed = HandoverPhase{wire: handoverPhaseConfirmed}
	// HandoverPhaseAborted drops any probation slot and resumes held traffic on the parent epoch.
	HandoverPhaseAborted = HandoverPhase{wire: handoverPhaseAborted}
)

// ParseHandoverPhase parses a wire handover phase string.
func ParseHandoverPhase(raw string) (HandoverPhase, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case handoverPhaseBegin:
		return HandoverPhaseBegin, true
	case handoverPhaseFreeze:
		return HandoverPhaseFreeze, true
	case handoverPhaseConfirmed:
		return HandoverPhaseConfirmed, true
	case handoverPhaseAborted:
		return HandoverPhaseAborted, true
	default:
		return HandoverPhase{}, false
	}
}

func (p HandoverPhase) String() string { return p.wire }
func (p HandoverPhase) Valid() bool    { return p.IsBegin() || p.IsConfirmed() || p.IsAborted() }
func (p HandoverPhase) IsBegin() bool {
	return p.wire == handoverPhaseBegin || p.wire == handoverPhaseFreeze
}
func (p HandoverPhase) IsConfirmed() bool { return p.wire == handoverPhaseConfirmed }
func (p HandoverPhase) IsAborted() bool   { return p.wire == handoverPhaseAborted }

// MarshalJSON encodes p as a JSON string.
func (p HandoverPhase) MarshalJSON() ([]byte, error) {
	if !p.Valid() {
		return nil, fmt.Errorf("assistantwire.HandoverPhase: invalid phase %q", p.wire)
	}
	return json.Marshal(p.wire)
}

// UnmarshalJSON decodes a closed HandoverPhase value.
func (p *HandoverPhase) UnmarshalJSON(data []byte) error {
	var raw string
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	parsed, ok := ParseHandoverPhase(raw)
	if !ok {
		return fmt.Errorf("assistantwire.HandoverPhase: invalid phase %q", raw)
	}
	*p = parsed
	return nil
}

// ManagerHandover is the payload for MethodManagerHandover / EventManagerHandover.
type ManagerHandover struct {
	Phase             HandoverPhase `json:"phase"`
	Epoch             int64         `json:"epoch,omitempty"`
	ExpectedNextEpoch int64         `json:"expected_next_epoch,omitempty"`
	Generation        int64         `json:"generation,omitempty"`
	HoldMS            int64         `json:"hold_ms,omitempty"`
	Reason            string        `json:"reason,omitempty"`
}

// ManagerHandoverReply acknowledges a manager.handover RPC on the Hub.
type ManagerHandoverReply struct {
	OK    bool  `json:"ok"`
	Held  bool  `json:"held,omitempty"`
	Epoch int64 `json:"epoch,omitempty"`
}

// ManagerHandoverMethod is the typed bus RPC descriptor for manager.handover.
var ManagerHandoverMethod = buswire.Method[ManagerHandover, ManagerHandoverReply]{Name: MethodManagerHandover}

// ManagerHandoverPrepareRequest instructs the built-in manager to freeze, drain, snapshot, and prepare a handover generation.
type ManagerHandoverPrepareRequest struct {
	Reason string `json:"reason,omitempty"`
}

// ManagerHandoverPrepareReply returns the prepared generation and epoch transition bounds.
type ManagerHandoverPrepareReply struct {
	OK                bool  `json:"ok"`
	Generation        int64 `json:"generation,omitempty"`
	FromEpoch         int64 `json:"from_epoch,omitempty"`
	ExpectedNextEpoch int64 `json:"expected_next_epoch,omitempty"`
}

// ManagerHandoverPrepareMethod is the typed bus RPC descriptor for manager.handover.prepare.
var ManagerHandoverPrepareMethod = buswire.Method[ManagerHandoverPrepareRequest, ManagerHandoverPrepareReply]{Name: MethodManagerHandoverPrepare}

// ManagerHandoverAbortRequest instructs a prepared manager to execute TakeBack after an aborted switch.
type ManagerHandoverAbortRequest struct {
	Generation int64  `json:"generation,omitempty"`
	Reason     string `json:"reason,omitempty"`
}

// ManagerHandoverAbortReply acknowledges TakeBack completion and reports the resumed epoch.
type ManagerHandoverAbortReply struct {
	OK    bool  `json:"ok"`
	Epoch int64 `json:"epoch,omitempty"`
}

// ManagerHandoverAbortMethod is the typed bus RPC descriptor for manager.handover.abort.
var ManagerHandoverAbortMethod = buswire.Method[ManagerHandoverAbortRequest, ManagerHandoverAbortReply]{Name: MethodManagerHandoverAbort}
