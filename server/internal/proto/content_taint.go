package proto

import (
	"cmp"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/rpc"
)

// TaintSourceClass identifies the untrusted external source class that tainted a turn or session.
type TaintSourceClass string

const (
	TaintSourceInbox           TaintSourceClass = "inbox"
	TaintSourceWeb             TaintSourceClass = "web"
	TaintSourceExternalMessage TaintSourceClass = "external_message"
	TaintSourceWebhook         TaintSourceClass = "webhook"
	TaintSourceUntrustedData   TaintSourceClass = "untrusted_data"
)

// TaintPivotClass identifies one of the four high-risk write pivot classes gated by execpolicy when tainted.
type TaintPivotClass string

const (
	PivotRemoteVCS                TaintPivotClass = "remote_vcs"
	PivotDeployOrDestructiveShell TaintPivotClass = "deploy_or_destructive_shell"
	PivotCredentialExfil          TaintPivotClass = "credential_exfil"
	PivotOutboundSend             TaintPivotClass = "outbound_send"
)

// TaintExecPolicyMode describes the active taint execpolicy enforcement mode.
type TaintExecPolicyMode string

const (
	TaintExecPolicyOff     TaintExecPolicyMode = "off"
	TaintExecPolicyObserve TaintExecPolicyMode = "observe"
	TaintExecPolicyEnforce TaintExecPolicyMode = "enforce"
)

// Wire parameter keys, node->manager event name, and breakerreg name for transitive content taint.
const (
	ParamContentTaint      = "content_taint"
	ParamClearContentTaint = "clear_content_taint"
	EventTaintPivot        = "node.taint_pivot"
	BreakerTaintExecPolicy = "taint.execpolicy"
)

// ContentTaint records provenance for external/untrusted content propagated transitively across
// Inbox -> Main -> Leader -> Worker hops and persisted across state.put / state.load.
type ContentTaint struct {
	SourceClass   TaintSourceClass `json:"source_class"`
	Origin        string           `json:"origin,omitempty"`
	Lineage       rpc.LineageID    `json:"lineage,omitempty"`
	Hops          int              `json:"hops,omitempty"`
	SessionScoped bool             `json:"session_scoped,omitempty"`
	MarkedAt      time.Time        `json:"marked_at,omitzero"`
}

// TaintPivotEvent notifies the manager when a node's execpolicy observes or enforces a high-risk
// pivot write on a tainted session (or clears a session), feeding the "taint.execpolicy" breaker.
type TaintPivotEvent struct {
	Session     string              `json:"session_id"`
	Mode        TaintExecPolicyMode `json:"mode"`
	PivotClass  TaintPivotClass     `json:"pivot_class,omitempty"`
	SourceClass TaintSourceClass    `json:"source_class,omitempty"`
	Reason      string              `json:"reason,omitempty"`
	Enforced    bool                `json:"enforced,omitempty"`
	Cleared     bool                `json:"cleared,omitempty"`
	ObservedAt  time.Time           `json:"observed_at,omitzero"`
}

// Active reports whether t represents an active content taint provenance record.
func (t *ContentTaint) Active() bool {
	return t != nil && strings.TrimSpace(string(t.SourceClass)) != ""
}

// Clone returns a deep copy of t, or nil when t is inactive.
func (t *ContentTaint) Clone() *ContentTaint {
	if !t.Active() {
		return nil
	}
	cp := *t
	cp.SourceClass = TaintSourceClass(strings.TrimSpace(string(cp.SourceClass)))
	cp.Origin = strings.TrimSpace(cp.Origin)
	cp.Lineage = rpc.LineageID(strings.TrimSpace(string(cp.Lineage)))
	if cp.Hops < 1 {
		cp.Hops = 1
	}
	if !cp.MarkedAt.IsZero() {
		cp.MarkedAt = cp.MarkedAt.UTC()
	}
	return &cp
}

// NewContentTaint constructs a normalized ContentTaint provenance marker.
func NewContentTaint(sourceClass TaintSourceClass, origin string, lineage rpc.LineageID, hops int, sessionScoped bool, markedAt time.Time) *ContentTaint {
	sc := TaintSourceClass(strings.TrimSpace(string(sourceClass)))
	if sc == "" {
		sc = TaintSourceUntrustedData
	}
	if hops < 1 {
		hops = 1
	}
	if !markedAt.IsZero() {
		markedAt = markedAt.UTC()
	}
	return &ContentTaint{
		SourceClass:   sc,
		Origin:        strings.TrimSpace(origin),
		Lineage:       rpc.LineageID(strings.TrimSpace(string(lineage))),
		Hops:          hops,
		SessionScoped: sessionScoped,
		MarkedAt:      markedAt,
	}
}

// NextHop advances t monotonically by one delegation hop, preserving lineage and earliest MarkedAt.
func (t *ContentTaint) NextHop(lineage rpc.LineageID, sessionScoped bool, now time.Time) *ContentTaint {
	cp := t.Clone()
	if cp == nil {
		return nil
	}
	cp.Hops++
	if cp.Lineage == "" {
		cp.Lineage = rpc.LineageID(strings.TrimSpace(string(lineage)))
	}
	cp.SessionScoped = cp.SessionScoped || sessionScoped
	if cp.MarkedAt.IsZero() && !now.IsZero() {
		cp.MarkedAt = now.UTC()
	}
	return cp
}

// MergeContentTaint monotonically merges two optional taint records, keeping the union of taint.
func MergeContentTaint(a, b *ContentTaint) *ContentTaint {
	ca, cb := a.Clone(), b.Clone()
	if ca == nil {
		return cb
	}
	if cb == nil {
		return ca
	}
	out := *ca
	if taintSourceRank(cb.SourceClass) > taintSourceRank(out.SourceClass) {
		out.SourceClass = cb.SourceClass
	}
	out.Origin = cmp.Or(out.Origin, cb.Origin)
	out.Lineage = cmp.Or(out.Lineage, cb.Lineage)
	if cb.Hops > out.Hops {
		out.Hops = cb.Hops
	}
	out.SessionScoped = out.SessionScoped || cb.SessionScoped
	switch {
	case out.MarkedAt.IsZero():
		out.MarkedAt = cb.MarkedAt
	case !cb.MarkedAt.IsZero() && cb.MarkedAt.Before(out.MarkedAt):
		out.MarkedAt = cb.MarkedAt
	}
	return &out
}

func taintSourceRank(sc TaintSourceClass) int {
	switch sc {
	case TaintSourceInbox:
		return 5
	case TaintSourceExternalMessage:
		return 4
	case TaintSourceWebhook:
		return 3
	case TaintSourceWeb:
		return 2
	case TaintSourceUntrustedData:
		return 1
	default:
		return 0
	}
}

// TaintSourceClassFromReason maps a turn-source or external-data detection reason to a typed TaintSourceClass.
func TaintSourceClassFromReason(reason string) TaintSourceClass {
	lower := strings.ToLower(strings.TrimSpace(reason))
	switch {
	case lower == "":
		return ""
	case strings.Contains(lower, "inbox"):
		return TaintSourceInbox
	case strings.Contains(lower, "webhook"):
		return TaintSourceWebhook
	case strings.Contains(lower, "web") || strings.Contains(lower, "fetch") || strings.Contains(lower, "url"):
		return TaintSourceWeb
	case strings.Contains(lower, "external_message") || strings.Contains(lower, "external_sender") ||
		strings.Contains(lower, "mail") || strings.Contains(lower, "email") ||
		strings.Contains(lower, "lark") || strings.Contains(lower, "slack") || strings.Contains(lower, "telegram"):
		return TaintSourceExternalMessage
	default:
		return TaintSourceUntrustedData
	}
}
