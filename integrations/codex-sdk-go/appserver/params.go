package appserver

import "encoding/json"

// InitializeParams is the initialize request params. ClientInfo identifies the
// driver; Capabilities advertises optional protocol features.
type InitializeParams struct {
	ClientInfo   ClientInfo      `json:"clientInfo"`
	Capabilities map[string]bool `json:"capabilities,omitempty"`
}

// ClientInfo is the calling client identity.
type ClientInfo struct {
	Name    string `json:"name"`
	Title   string `json:"title,omitempty"`
	Version string `json:"version"`
}

// InitializeResult is the initialize response. Codex reports the resolved
// codexHome; other fields are version/feature negotiation.
type InitializeResult struct {
	CodexHome string `json:"codexHome,omitempty"`
	UserAgent string `json:"userAgent,omitempty"`
}

// ThreadStartParams starts a new thread.
type ThreadStartParams struct {
	Cwd            string         `json:"cwd,omitempty"`
	ProjectID      string         `json:"projectId,omitempty"`
	Model          string         `json:"model,omitempty"`
	Effort         string         `json:"effort,omitempty"`
	ApprovalPolicy string         `json:"approvalPolicy,omitempty"`
	SandboxPolicy  *SandboxPolicy `json:"sandboxPolicy,omitempty"`
}

// ThreadResumeParams resumes an existing thread.
type ThreadResumeParams struct {
	ThreadID     string `json:"threadId"`
	ExcludeTurns bool   `json:"excludeTurns,omitempty"`
}

// SandboxPolicy is the app-server sandbox policy object. The wire protocol
// carries networkAccess as a JSON boolean; the pointer keeps an explicit
// false distinguishable from an unset field (which is omitted).
type SandboxPolicy struct {
	Type          string `json:"type"`
	NetworkAccess *bool  `json:"networkAccess,omitempty"`
}

// ThreadResult is the thread object returned by start/resume.
type ThreadResult struct {
	Thread         Thread `json:"thread"`
	Model          string `json:"model,omitempty"`
	ServiceTier    string `json:"serviceTier,omitempty"`
	ApprovalPolicy string `json:"approvalPolicy,omitempty"`
	Sandbox        *struct {
		Type string `json:"type"`
	} `json:"sandbox,omitempty"`
}

// Thread is the identity/location of a thread.
type Thread struct {
	ID   string `json:"id"`
	Path string `json:"path,omitempty"`
}

// InputItem is one turn/start input block. TextInput is the standard text
// block; LocalImage references an image path.
type InputItem struct {
	Type         string `json:"type"`
	Text         string `json:"text,omitempty"`
	Path         string `json:"path,omitempty"`
	TextElements []any  `json:"text_elements,omitempty"`
}

// TextInput builds a text input block (the canonical empty text_elements).
func TextInput(text string) InputItem {
	return InputItem{Type: "text", Text: text, TextElements: []any{}}
}

// LocalImageInput builds a local image input block.
func LocalImageInput(path string) InputItem {
	return InputItem{Type: "localImage", Path: path}
}

// TurnStartParams starts a turn on a thread.
type TurnStartParams struct {
	ThreadID            string         `json:"threadId"`
	Input               []InputItem    `json:"input"`
	ClientUserMessageID string         `json:"clientUserMessageId,omitempty"`
	ExpectedTurnID      string         `json:"expectedTurnId,omitempty"`
	Model               string         `json:"model,omitempty"`
	Effort              string         `json:"effort,omitempty"`
	ApprovalPolicy      string         `json:"approvalPolicy,omitempty"`
	SandboxPolicy       *SandboxPolicy `json:"sandboxPolicy,omitempty"`
	// CollaborationMode carries model/effort settings as the host sends them.
	CollaborationMode json.RawMessage `json:"collaborationMode,omitempty"`
}

// TurnResult is the turn object returned by turn/start.
type TurnResult struct {
	Turn Turn `json:"turn"`
}

// Turn identifies a turn.
type Turn struct {
	ID     string          `json:"id"`
	Status string          `json:"status,omitempty"`
	Error  json.RawMessage `json:"error,omitempty"`
}

// TurnInterruptParams interrupts the active turn.
type TurnInterruptParams struct {
	ThreadID string `json:"threadId"`
	TurnID   string `json:"turnId,omitempty"`
}

// ThreadNameSetParams sets a thread's name.
type ThreadNameSetParams struct {
	ThreadID string `json:"threadId"`
	Name     string `json:"name"`
}

// ThreadSettingsUpdateParams updates model/effort on a thread.
type ThreadSettingsUpdateParams struct {
	ThreadID string `json:"threadId"`
	Model    string `json:"model,omitempty"`
	Effort   string `json:"effort,omitempty"`
}

// QueueAddParams enqueues input for a busy thread.
type QueueAddParams struct {
	ThreadID            string      `json:"threadId"`
	Input               []InputItem `json:"input"`
	ClientUserMessageID string      `json:"clientUserMessageId,omitempty"`
}

// QueueAddResult acknowledges a queued submission.
type QueueAddResult struct {
	QueuedSubmission struct {
		ID string `json:"id"`
	} `json:"queuedSubmission"`
}

// EventParams is the typed params of the notifications this SDK models.
// Unknown fields stay in Raw.
type EventParams struct {
	ThreadID   string          `json:"threadId"`
	TurnID     string          `json:"turnId"`
	Delta      string          `json:"delta"`
	RequestID  json.RawMessage `json:"requestId"`
	ThreadName *string         `json:"threadName"`

	Turn *Turn      `json:"turn"`
	Item *EventItem `json:"item"`

	ThreadSettings *struct {
		Model       string          `json:"model"`
		Effort      string          `json:"effort"`
		ServiceTier json.RawMessage `json:"serviceTier"`
	} `json:"threadSettings"`

	Status json.RawMessage `json:"status"`
	Plan   []struct {
		Step   string `json:"step"`
		Status string `json:"status"`
	} `json:"plan"`

	Raw json.RawMessage `json:"-"`
}

// EventItem is the item shape carried by item/started and item/completed.
type EventItem struct {
	Type    string `json:"type"`
	ID      string `json:"id"`
	Text    string `json:"text"`
	Phase   string `json:"phase"`
	Status  string `json:"status"`
	Changes []struct {
		Path string `json:"path"`
	} `json:"changes"`
}

// ApprovalRequest is the union of params the server sends for an approval or
// user-input request. Command is raw because it is either a string or an argv
// array across versions; decode with CommandString/CommandArgv.
type ApprovalRequest struct {
	ThreadID   string          `json:"threadId"`
	TurnID     string          `json:"turnId"`
	ItemID     string          `json:"itemId"`
	ApprovalID string          `json:"approvalId"`
	Kind       string          `json:"kind"`
	Reason     string          `json:"reason"`
	Command    json.RawMessage `json:"command"`
	Cwd        string          `json:"cwd"`
	GrantRoot  string          `json:"grantRoot"`
	ServerName string          `json:"serverName"`
	Message    string          `json:"message"`
	Mode       string          `json:"mode"`

	// FileChange requests.
	FileChanges map[string]json.RawMessage `json:"fileChanges"`

	// Permissions request.
	Permissions json.RawMessage `json:"permissions"`

	// User input questions.
	Questions []ApprovalQuestion `json:"questions"`

	// Decisions the server advertises for this request; empty means every
	// decision is offered.
	AvailableDecisions []json.RawMessage `json:"availableDecisions"`

	// Amendments.
	ExecAmendment     json.RawMessage `json:"proposedExecpolicyAmendment"`
	NetworkAmendments json.RawMessage `json:"proposedNetworkPolicyAmendments"`

	// Meta block.
	Meta struct {
		Kind       string          `json:"codex_approval_kind"`
		ToolParams json.RawMessage `json:"tool_params"`
	} `json:"_meta"`

	Raw json.RawMessage `json:"-"`
}

// ApprovalQuestion is one user-input question.
type ApprovalQuestion struct {
	ID       string           `json:"id"`
	Header   string           `json:"header"`
	Question string           `json:"question"`
	Options  []ApprovalOption `json:"options"`
}

// ApprovalOption is one answer option.
type ApprovalOption struct {
	Label       string `json:"label"`
	Description string `json:"description"`
}

// CommandString decodes a string command.
func (r *ApprovalRequest) CommandString() (string, bool) {
	var s string
	if err := json.Unmarshal(r.Command, &s); err == nil {
		return s, true
	}
	return "", false
}

// CommandArgv decodes an argv array.
func (r *ApprovalRequest) CommandArgv() ([]string, bool) {
	var argv []string
	if err := json.Unmarshal(r.Command, &argv); err == nil {
		return argv, true
	}
	return nil, false
}

// Decision values for command/file approvals.
const (
	DecisionAccept           = "accept"
	DecisionAcceptForSession = "acceptForSession"
	DecisionDecline          = "decline"
	DecisionCancel           = "cancel"
	// Legacy names.
	DecisionApproved           = "approved"
	DecisionApprovedForSession = "approved_for_session"
	DecisionAbort              = "abort"
)

// ApprovalDecision builds a command/file approval result. The caller chooses
// the decision; this SDK never picks allow on its own. It marshals as the
// inner JSON object the app-server expects ({"decision": "accept"} or a typed
// amendment envelope).
type ApprovalDecision struct {
	// Decision is one of the Decision* constants or a typed amendment object.
	Decision any
}

// MarshalJSON emits the decision object itself rather than a wrapper.
func (d ApprovalDecision) MarshalJSON() ([]byte, error) {
	return json.Marshal(d.Decision)
}

// Accept returns the bare accept decision.
func Accept() ApprovalDecision {
	return ApprovalDecision{Decision: map[string]any{"decision": DecisionAccept}}
}

// AcceptForSession returns the accept-for-session decision.
func AcceptForSession() ApprovalDecision {
	return ApprovalDecision{Decision: map[string]any{"decision": DecisionAcceptForSession}}
}

// Decline returns a decline decision with an optional explanation shown to the
// model.
func Decline(reason string) ApprovalDecision {
	if reason == "" {
		return ApprovalDecision{Decision: map[string]any{"decision": DecisionDecline}}
	}
	return ApprovalDecision{Decision: map[string]any{"decision": DecisionDecline, "reason": reason}}
}

// Cancel returns the cancel decision.
func Cancel() ApprovalDecision {
	return ApprovalDecision{Decision: map[string]any{"decision": DecisionCancel}}
}

// LegacyApproved uses the pre-rename decision name.
func LegacyApproved() ApprovalDecision {
	return ApprovalDecision{Decision: map[string]any{"decision": DecisionApproved}}
}

// LegacyAbort uses the pre-rename abort decision.
func LegacyAbort() ApprovalDecision {
	return ApprovalDecision{Decision: map[string]any{"decision": DecisionAbort}}
}

// ExecPolicyAmendment is the modern accept-with-execpolicy-amendment body.
type ExecPolicyAmendment struct {
	ExecpolicyAmendment []string `json:"execpolicy_amendment"`
}

// AcceptWithExecAmendment accepts and persists the command prefix rule.
func AcceptWithExecAmendment(prefix []string) ApprovalDecision {
	return ApprovalDecision{Decision: map[string]any{
		"decision": map[string]any{
			"acceptWithExecpolicyAmendment": ExecPolicyAmendment{ExecpolicyAmendment: prefix},
		},
	}}
}

// NetworkAmendment is one network policy rule.
type NetworkAmendment struct {
	Action string `json:"action"`
	Host   string `json:"host"`
}

// NetworkPolicyAmendment wraps a rule under the wire key.
type NetworkPolicyAmendment struct {
	NetworkPolicyAmendment NetworkAmendment `json:"network_policy_amendment"`
}

// AcceptWithNetworkAmendment accepts and persists a network rule.
func AcceptWithNetworkAmendment(rule NetworkAmendment) ApprovalDecision {
	return ApprovalDecision{Decision: map[string]any{
		"decision": map[string]any{
			"applyNetworkPolicyAmendment": NetworkPolicyAmendment{NetworkPolicyAmendment: rule},
		},
	}}
}

// UserInputAnswer is the {"answers": {...}} reply body for requestUserInput.
type UserInputAnswer struct {
	Answers map[string]AnswerValues `json:"answers"`
}

// AnswerValues is one question's answer list.
type AnswerValues struct {
	Answers []string `json:"answers"`
}

// NewUserInputAnswer builds a user-input reply.
func NewUserInputAnswer(answers map[string][]string) UserInputAnswer {
	out := UserInputAnswer{Answers: make(map[string]AnswerValues, len(answers))}
	for id, vals := range answers {
		out.Answers[id] = AnswerValues{Answers: vals}
	}
	return out
}
