package codexstart

import (
	"path/filepath"
	"strings"
)

// Execution is the resolved model/effort/service-tier selection a start
// carries. NewExecution builds it; the fields stay unexported.
type Execution struct {
	model       string
	effort      string
	serviceTier string
}

// NewExecution builds the start selection. A "default" model placeholder is
// normalized to "" exactly as the node planner did.
func NewExecution(model, effort, serviceTier string) Execution {
	if model == "default" {
		model = ""
	}
	return Execution{model: model, effort: effort, serviceTier: serviceTier}
}

// Ports are the node-owned helpers the argv planner cannot own: the exact
// readonly-config bit classifier and the TOML override reader.
type Ports struct {
	readOnlyBit           func(raw string) int
	developerInstructions func(raw string) (string, bool)
}

// NewPorts builds the planner ports.
func NewPorts(readOnlyBit func(raw string) int, developerInstructions func(raw string) (string, bool)) Ports {
	return Ports{readOnlyBit: readOnlyBit, developerInstructions: developerInstructions}
}

// Plan is the translated thread/start parameter plan. A not-OK plan means the
// argv must fall back to terminal start (the caller returns nil params).
type Plan struct {
	ok bool

	cwd string

	model    string
	modelSet bool

	sandbox    string
	sandboxSet bool

	approvalPolicy    string
	approvalPolicySet bool

	developerInstructions    string
	developerInstructionsSet bool

	serviceTier string
	endpoint    string

	effort string // config.model_reasoning_effort

	workspaceRoots  []string
	configOverrides []string // raw -c values applied verbatim to params.config

	readOnlyMask int
}

// OK reports whether argv translated to a complete, forwardable plan.
func (p Plan) OK() bool { return p.ok }

// Cwd is the start working directory.
func (p Plan) Cwd() string { return p.cwd }

// Model is the effective model (argv then execution override).
func (p Plan) Model() string { return p.model }

// ModelSet reports whether a model key is present, even when empty.
func (p Plan) ModelSet() bool { return p.modelSet }

// Sandbox is the sandbox mode.
func (p Plan) Sandbox() string { return p.sandbox }

// SandboxSet reports whether a sandbox key is present.
func (p Plan) SandboxSet() bool { return p.sandboxSet }

// ApprovalPolicy is the approval policy.
func (p Plan) ApprovalPolicy() string { return p.approvalPolicy }

// ApprovalPolicySet reports whether an approvalPolicy key is present.
func (p Plan) ApprovalPolicySet() bool { return p.approvalPolicySet }

// DeveloperInstructions is the translated -c developer_instructions value.
func (p Plan) DeveloperInstructions() string { return p.developerInstructions }

// DeveloperInstructionsSet reports whether the key is present.
func (p Plan) DeveloperInstructionsSet() bool { return p.developerInstructionsSet }

// ServiceTier is the requested service tier.
func (p Plan) ServiceTier() string { return p.serviceTier }

// Endpoint is the --remote endpoint, "" for a local app-server.
func (p Plan) Endpoint() string { return p.endpoint }

// Effort is the reasoning effort written to config.
func (p Plan) Effort() string { return p.effort }

// WorkspaceRoots is cwd followed by the --add-dir roots.
func (p Plan) WorkspaceRoots() []string { return p.workspaceRoots }

// ConfigOverrides are the raw -c profile values the caller applies to config.
func (p Plan) ConfigOverrides() []string { return p.configOverrides }

// ReadOnlyMask is the bitmask of recognized readonly-network configs.
func (p Plan) ReadOnlyMask() int { return p.readOnlyMask }

// PlanArgs translates Codex launcher argv into thread/start parameters. argv
// must already have the "default" model placeholder stripped by the caller.
// It returns a not-OK plan for any argv that cannot be forwarded faithfully;
// the node caller then falls back to the terminal route.
func PlanArgs(argv []string, cwd string, exec Execution, ports Ports) Plan {
	if exec.model == "default" {
		exec.model = ""
	}
	p := Plan{cwd: cwd, effort: exec.effort, serviceTier: exec.serviceTier}
	if len(argv) == 0 || filepath.Base(argv[0]) != "codex" {
		return p
	}
	var addDirs []string
	for i := 1; i < len(argv); i++ {
		flag, value, inline := strings.Cut(argv[i], "=")
		switch flag {
		case "--no-alt-screen":
			continue
		case "--dangerously-bypass-approvals-and-sandbox", "--yolo":
			p.sandbox, p.approvalPolicy = "danger-full-access", "never"
			p.sandboxSet, p.approvalPolicySet = true, true
		case "--model", "-m", "--sandbox", "-s", "--ask-for-approval", "-a", "--remote", "--add-dir", "-c", "--config":
			if !inline {
				i++
				if i == len(argv) {
					return p
				}
				value = argv[i]
			}
			switch flag {
			case "--model", "-m":
				p.model, p.modelSet = value, true
			case "--sandbox", "-s":
				p.sandbox, p.sandboxSet = value, true
			case "--ask-for-approval", "-a":
				p.approvalPolicy, p.approvalPolicySet = value, true
			case "--remote":
				p.endpoint = value
			case "--add-dir":
				if !filepath.IsAbs(value) {
					return p
				}
				addDirs = append(addDirs, value)
			case "-c", "--config":
				if bit := ports.readOnlyBit(value); bit != 0 {
					p.readOnlyMask |= bit
					p.configOverrides = append(p.configOverrides, value)
					continue
				}
				key, _, _ := strings.Cut(value, "=")
				if strings.TrimSpace(key) != "developer_instructions" {
					return p
				}
				instructions, ok := ports.developerInstructions(value)
				if !ok {
					return p
				}
				p.developerInstructions, p.developerInstructionsSet = instructions, true
			}
		default:
			return p
		}
	}
	if p.readOnlyMask != 0 {
		// Only forward a complete, intact read-only networked permissions profile,
		// and never alongside an explicit --sandbox flag (which overrides default_permissions).
		if p.readOnlyMask != readOnlyNetworkConfigAllBits || p.sandboxSet {
			return p
		}
	}
	if len(addDirs) != 0 {
		if p.endpoint != "" || !filepath.IsAbs(cwd) {
			return p
		}
		// This replaces the runtime workspace roots. Include cwd and let Codex
		// apply its configured sandbox settings, including its own write roots.
		p.workspaceRoots = append([]string{cwd}, addDirs...)
	}
	if exec.model != "" {
		p.model = exec.model
		p.modelSet = true
	}
	p.ok = true
	return p
}

// readOnlyNetworkConfigAllBits is the complete Persona networked read-only
// profile: the four exact -c overrides emitted by the capability spec.
const readOnlyNetworkConfigAllBits = 1<<0 | 1<<1 | 1<<2 | 1<<3

// ShouldPrepare reports whether a thread must be prepared on the app-server
// (model/effort/service-tier or a translatable permission/config plan) rather
// than started straight in the terminal.
func ShouldPrepare(argv []string, cwd string, exec Execution, dedicatedInstructions bool, ports Ports) bool {
	if exec.model != "" || exec.effort != "" || exec.serviceTier != "" || dedicatedInstructions {
		return true
	}
	p := PlanArgs(argv, cwd, exec, ports)
	if !p.ok {
		return false
	}
	return p.modelSet || p.sandboxSet || p.approvalPolicySet || p.developerInstructionsSet ||
		len(p.configOverrides) != 0 || p.effort != ""
}

// Field is one top-level thread/start wire parameter. Fields are constructed
// by the planner and read back by the node adapter, which owns the wire map and
// the node-only TOML config replay.
type Field struct {
	key   string
	value any
}

// NewField builds a wire parameter.
func NewField(key string, value any) Field { return Field{key: key, value: value} }

// Key is the JSON-RPC parameter name.
func (f Field) Key() string { return f.key }

// Value is the parameter value.
func (f Field) Value() any { return f.value }

// WireFields returns the top-level thread/start parameters the plan can emit
// directly. The node caller appends the config object (raw -c overrides
// replayed through its TOML reader and the reasoning effort) itself.
func (p Plan) WireFields() []Field {
	fields := []Field{NewField("cwd", p.cwd)}
	if p.modelSet {
		fields = append(fields, NewField("model", p.model))
	}
	if p.sandboxSet {
		fields = append(fields, NewField("sandbox", p.sandbox))
	}
	if p.approvalPolicySet {
		fields = append(fields, NewField("approvalPolicy", p.approvalPolicy))
	}
	if p.developerInstructionsSet {
		fields = append(fields, NewField("developerInstructions", p.developerInstructions))
	}
	if p.serviceTier != "" {
		fields = append(fields, NewField("serviceTier", p.serviceTier))
	}
	if len(p.workspaceRoots) != 0 {
		fields = append(fields, NewField("runtimeWorkspaceRoots", p.workspaceRoots))
	}
	return fields
}
