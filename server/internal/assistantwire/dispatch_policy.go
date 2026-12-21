package assistantwire

// DispatchSnapshot carries the snapshot across the hub dispatch boundary.
type DispatchSnapshot struct {
	Schema       int      `json:"schema_version"`
	Todo         string   `json:"todo_id"`
	Revision     string   `json:"revision"`
	Attempt      string   `json:"attempt_id"`
	Requirements string   `json:"requirements_version"`
	Policy       string   `json:"policy_version"`
	Key          string   `json:"action_key"`
	Phase        string   `json:"phase"`
	Kind         string   `json:"task_type"`
	Signal       string   `json:"signal"`
	Routes       []string `json:"allowed_routes"`
	Current      string   `json:"current_route"`
	Locked       bool     `json:"locked"`
	Failures     *int     `json:"quality_failures,omitempty"`
	Confirmed    bool     `json:"stall_confirmed"`
	Trigger      string   `json:"trigger_id"`
	Failure      string   `json:"failure_id"`
}

// DispatchProposal carries the proposal across the hub dispatch boundary.
type DispatchProposal struct {
	Schema   int    `json:"schema_version"`
	Key      string `json:"action_key"`
	Revision string `json:"revision"`
	Policy   string `json:"policy_version"`
	Action   string `json:"action"`
	Route    string `json:"route"`
	Reason   string `json:"reason"`
}

// DispatchGate carries the gate across the hub dispatch boundary.
type DispatchGate struct {
	Mode                             string
	Route, Wait, Handoff, Escalation bool
	Authorized, Budget, SafePoint    bool
	Lease, RequirementsAck           string
}

// DispatchReceipt carries the receipt across the hub dispatch boundary.
type DispatchReceipt struct{ Request, Model, Effort string }

// DispatchPolicyConfig carries the config across the hub dispatch boundary.
type DispatchPolicyConfig struct {
	Mode     string              `json:"mode"`
	Provider string              `json:"provider,omitempty"`
	Route    bool                `json:"route,omitempty"`
	Handoff  bool                `json:"handoff,omitempty"`
	Wait     bool                `json:"wait,omitempty"`
	Projects []string            `json:"projects,omitempty"`
	Roles    map[string]string   `json:"roles,omitempty"`
	Routes   map[string][]string `json:"routes,omitempty"`
}

// DispatchSample is a redacted supervisor observation, never an execution receipt.
type DispatchSample struct {
	Version  int      `json:"version"`
	Observed string   `json:"observed_at"`
	Task     string   `json:"task_ref"`
	Attempt  string   `json:"attempt_ref"`
	Trigger  string   `json:"trigger_id"`
	Failure  string   `json:"failure_id"`
	Signal   string   `json:"signal"`
	Pattern  string   `json:"pattern"`
	Evidence []string `json:"event_refs"`
	Rounds   []string `json:"round_refs,omitempty"`
	Count    *int     `json:"quality_failures,omitempty"`
	Proposal string   `json:"proposal"`
	Action   string   `json:"action"`
}
