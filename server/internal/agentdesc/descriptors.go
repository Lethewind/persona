// Package agentdesc holds the read-only DriverDescriptor table for the four
// agent families Persona ships in core: Claude Code, Codex, Antigravity (agy)
// and TRAE CLI (traex). It is the first converged fact source for the
// presentation, vocabulary and affordance facts previously duplicated across
// proto, assistant/models and assistant/dispatchcap.
//
// The table is plane-neutral shared contract data: it imports only the
// agentexec contract and the proto wire vocabulary, and never imports an
// assistant, node or nodecmd package. Both the control plane (assistant/models)
// and the device plane (node, nodecmd, agentexec drivers) may link it directly;
// it is the shared leaf that keeps the two planes from depending on the
// device-execution-named internal/agentexec/builtin shell. The
// control-plane consistency tests that compare this table with the legacy
// reference tables live under assistant/models (the control plane may compare
// against this contract; the contract never reaches back into it).
//
//persona:layer contract
package agentdesc

import (
	"fmt"
	"slices"

	"github.com/nwverse/persona/server/internal/agentexec"
	"github.com/nwverse/persona/server/internal/proto"
)

// DescriptorVersion is the schema version every built-in descriptor carries.
const DescriptorVersion = agentexec.DescriptorVersion

// Canonical family ids.
const (
	FamilyClaude = agentexec.FamilyClaude
	FamilyCodex  = agentexec.FamilyCodex
	FamilyAGY    = agentexec.FamilyAgy
	FamilyTraex  = agentexec.FamilyTraex
)

// typedModes copies the canonical proto mode word list into the contract's
// closed PermissionMode type, giving each package global its own backing array.
func typedModes(in []string) []agentexec.PermissionMode {
	out := make([]agentexec.PermissionMode, len(in))
	for i, id := range in {
		out[i] = agentexec.ParsePermissionMode(id)
	}
	return out
}

// typedEfforts is typedModes for the closed EffortLevel vocabulary. Its input
// is proto's closed DriverEffortLevel enum (the model-run vocabulary carries
// the typed set), so the bridge is an enum-to-enum projection rather than a
// cast back from arbitrary strings.
func typedEfforts(in []proto.DriverEffortLevel) []agentexec.EffortLevel {
	out := make([]agentexec.EffortLevel, len(in))
	for i, id := range in {
		out[i] = agentexec.EffortLevelFromWire(id)
	}
	return out
}

// effortLevels projects the canonical per-family effort word list from the
// proto model.run vocabulary table into the descriptor's closed EffortLevel
// type. proto is the dependency-free vocabulary layer; the descriptor aligns
// to it one-way rather than keeping a second word list.
func effortLevels(family agentexec.Family) []agentexec.EffortLevel {
	return typedEfforts(proto.ModelRunEffortVocabulary(string(family)).Levels)
}

// effortAllowAuto projects the per-family "auto" selection bit.
func effortAllowAuto(family agentexec.Family) bool {
	return proto.ModelRunEffortVocabulary(string(family)).AllowAuto
}

// inboxModesAgent is the effective inbox.agent set shared by Claude, Codex and
// TRAE: the full start vocabulary minus the universally rejected plan mode
// (dispatchcap matrix PurposeAgent rule). Order follows proto.PermissionModes.
var inboxModesAgent = []agentexec.PermissionMode{
	agentexec.PermissionModeDefault,
	agentexec.PermissionModeAccept,
	agentexec.PermissionModeAuto,
	agentexec.PermissionModeBypass,
}

// Claude is the Claude Code descriptor. Facts: proto.PermissionModes and
// proto.EffortLevels, ValidModelRunEffort's default branch (auto accepted),
// BuiltinRuntimeCaps claude row and the dispatchcap "claude" profile.
var Claude = agentexec.DriverDescriptor{
	Version: DescriptorVersion,
	Identity: agentexec.Identity{
		Family:   FamilyClaude,
		Protocol: agentexec.ProtocolCLI,
	},
	Presentation: agentexec.Presentation{
		DisplayName: "Claude Code",
		Aliases:     []string{"claude-code", "claudecode"},
		Icon:        agentexec.IconRef{Kind: agentexec.IconKindBuiltin, Key: "claude"},
	},
	Vocabulary: agentexec.Vocabulary{
		PermissionModes:      typedModes(proto.PermissionModes),
		InboxPermissionModes: slices.Clone(inboxModesAgent),
		EffortLevels:         effortLevels(FamilyClaude),
		AllowAutoEffort:      effortAllowAuto(FamilyClaude),
	},
	Uses: agentexec.Uses{
		InteractiveSession: true,
		HostedAssistant:    true,
		ModelInvocation:    true,
		ModelDiscovery:     true,
		HealthProbe:        true,
		TerminalPane:       true,
		ResumeSession:      true,
	},
	Dispatch: agentexec.DispatchCapabilities{
		NativeInbox:  true,
		NativeReview: true,
		Headless:     true,
	},
	Runtime: agentexec.RuntimeProfile{
		WireProtocols:       []proto.WireProtocol{proto.ProtocolAnthropicMessages},
		EffortVia:           proto.EffortCLIFlag,
		LiveSwitch:          []string{"model", "effort"},
		ResumeAcrossChannel: true,
		ModelFamilies:       []string{"claude"},
		Managed:             true,
	},
	Behaviors: agentexec.SessionBehaviors{
		RunHere:         true,
		History:         true,
		Assistant:       true,
		ModelRun:        true,
		ModelCatalog:    true,
		TranscriptKinds: []agentexec.TranscriptKind{agentexec.TranscriptClaudeJSONL},
	},
	Takeover: agentexec.TakeoverCapability{Supported: true, Kind: agentexec.TakeoverClaude},
}

// Codex is the Codex descriptor. Facts: proto.PermissionModes,
// proto.CodexEffortLevels plus the accepted "auto", BuiltinRuntimeCaps codex
// row and the dispatchcap "codex" profile.
var Codex = agentexec.DriverDescriptor{
	Version: DescriptorVersion,
	Identity: agentexec.Identity{
		Family:   FamilyCodex,
		Protocol: agentexec.ProtocolAppServer,
	},
	Presentation: agentexec.Presentation{
		DisplayName: "Codex",
		Aliases:     []string{"codex-cli", "codexcli"},
		Icon:        agentexec.IconRef{Kind: agentexec.IconKindBuiltin, Key: "codex"},
	},
	Vocabulary: agentexec.Vocabulary{
		PermissionModes:      typedModes(proto.PermissionModes),
		InboxPermissionModes: slices.Clone(inboxModesAgent),
		EffortLevels:         effortLevels(FamilyCodex),
		AllowAutoEffort:      effortAllowAuto(FamilyCodex),
	},
	Uses: agentexec.Uses{
		InteractiveSession: true,
		HostedAssistant:    true,
		ModelInvocation:    true,
		ModelDiscovery:     true,
		HealthProbe:        true,
		TerminalPane:       true,
		ResumeSession:      true,
	},
	Dispatch: agentexec.DispatchCapabilities{
		NativeInbox:  true,
		NativeReview: true,
		Headless:     true,
	},
	Runtime: agentexec.RuntimeProfile{
		WireProtocols:       []proto.WireProtocol{proto.ProtocolOpenAIResponses},
		EffortVia:           proto.EffortCLIFlag,
		LiveSwitch:          []string{"model", "effort"},
		ResumeAcrossChannel: true,
		ModelFamilies:       []string{"gpt"},
		Managed:             true,
	},
	Behaviors: agentexec.SessionBehaviors{
		FirstMessageDirectStart: true, // Launcher.PromptOptional for Codex
		RunHere:                 true,
		History:                 true,
		Assistant:               true,
		ModelRun:                true,
		ModelCatalog:            true,
		TranscriptKinds: []agentexec.TranscriptKind{
			agentexec.TranscriptCodexRollout,
			agentexec.TranscriptCodexSQLite,
		},
	},
	Takeover: agentexec.TakeoverCapability{Supported: true, Kind: agentexec.TakeoverCodex},
}

// AGY is the Antigravity descriptor. Facts: proto.PermissionModes and
// proto.EffortLevels (no "auto" in ValidModelRunEffort's agy branch), the
// BuiltinRuntimeCaps agy row, and the dispatchcap "agy" profile including the
// companion/needs-assistant bits and the narrower inbox mode set.
var AGY = agentexec.DriverDescriptor{
	Version: DescriptorVersion,
	Identity: agentexec.Identity{
		Family:   FamilyAGY,
		Protocol: agentexec.ProtocolACP,
	},
	Presentation: agentexec.Presentation{
		DisplayName: "Antigravity",
		Aliases:     []string{"antigravity"},
		Icon:        agentexec.IconRef{Kind: agentexec.IconKindBuiltin, Key: "agy"},
	},
	Vocabulary: agentexec.Vocabulary{
		PermissionModes: typedModes(proto.PermissionModes),
		EffortLevels:    effortLevels(FamilyAGY),
		AllowAutoEffort: effortAllowAuto(FamilyAGY),
		// dispatchcap agy inboxModes mask: default, acceptEdits,
		// bypassPermissions; plan is universally rejected and auto is masked out.
		InboxPermissionModes: []agentexec.PermissionMode{
			agentexec.PermissionModeDefault,
			agentexec.PermissionModeAccept,
			agentexec.PermissionModeBypass,
		},
	},
	Uses: agentexec.Uses{
		InteractiveSession: true,
		HostedAssistant:    true,
		ModelInvocation:    true,
		ModelDiscovery:     true,
		HealthProbe:        true,
		TerminalPane:       true,
		ResumeSession:      true,
	},
	Dispatch: agentexec.DispatchCapabilities{
		Companion:             true,
		Headless:              true,
		NeedsAssistantBackend: true,
	},
	Runtime: agentexec.RuntimeProfile{
		WireProtocols:       []proto.WireProtocol{proto.ProtocolGeminiNative},
		EffortVia:           proto.EffortACPConfig,
		LiveSwitch:          []string{"model"},
		ResumeAcrossChannel: true,
		ModelFamilies:       []string{"gemini"},
		Managed:             true,
	},
	Behaviors: agentexec.SessionBehaviors{
		History:         true,
		Assistant:       true,
		ModelRun:        true,
		ModelCatalog:    true,
		TranscriptKinds: []agentexec.TranscriptKind{agentexec.TranscriptAgyJSON},
	},
}

// TraeX is the TRAE CLI descriptor. It is a Codex-compatible CLI with its own
// home and rollout store. Facts: ValidModelRunEffort's traex branch uses
// proto.CodexEffortLevels without "auto"; the dispatchcap "traex" profile
// refuses start permission modes but accepts the full Persona mode set on the
// chat/app-server surface, reports native inbox and chat modes. The hub and
// node already brand it "TRAE CLI"; AgentDisplayName gains the matching row in
// this slice so the golden table is value-equal.
var TraeX = agentexec.DriverDescriptor{
	Version: DescriptorVersion,
	Identity: agentexec.Identity{
		Family:   FamilyTraex,
		Protocol: agentexec.ProtocolCLI,
	},
	Presentation: agentexec.Presentation{
		DisplayName: "TRAE CLI",
		// Observed spellings in the node's program recognition and voice target.
		Aliases: []string{"traecli", "trae-cli", "trae_cli"},
		Icon:    agentexec.IconRef{Kind: agentexec.IconKindBuiltin, Key: "traex"},
	},
	Vocabulary: agentexec.Vocabulary{
		// The terminal start takes no permission mode (dispatchcap refuseMode).
		PermissionModes:             nil,
		RefusesStartPermissionModes: true,
		ChatPermissionModes:         typedModes(proto.PermissionModes),
		// inbox.agent reaches traex through the chat-mode branch, which accepts
		// every canonical mode except the universal plan rejection.
		InboxPermissionModes: slices.Clone(inboxModesAgent),
		EffortLevels:         effortLevels(FamilyTraex),
		AllowAutoEffort:      effortAllowAuto(FamilyTraex),
	},
	Uses: agentexec.Uses{
		InteractiveSession: true,
		HostedAssistant:    true,
		// model.run is not wired for traex: modelRunAgentSupported excludes it
		// and node modelrunreg registers only claude/codex/agy. Keep both the
		// invocation and behavior flags false until that path exists.
		ModelInvocation: false,
		ModelDiscovery:  true,
		HealthProbe:     true,
		TerminalPane:    true,
		ResumeSession:   true,
	},
	Dispatch: agentexec.DispatchCapabilities{
		NativeInbox: true,
		ChatModes:   true,
	},
	Behaviors: agentexec.SessionBehaviors{
		History:         true,
		Assistant:       true,
		ModelRun:        false,
		ModelCatalog:    true,
		TranscriptKinds: []agentexec.TranscriptKind{agentexec.TranscriptCodexRollout},
	},
}

// Descriptors returns the four built-in descriptors in canonical family
// order. Every nested slice/map/pointer is deep-copied per call, so callers
// can mutate a returned descriptor without reaching the package globals or a
// registry that registered these values.
func Descriptors() []agentexec.DriverDescriptor {
	return []agentexec.DriverDescriptor{
		Claude.Clone(),
		Codex.Clone(),
		AGY.Clone(),
		TraeX.Clone(),
	}
}

// Register adds every built-in descriptor to r's Descriptors table under its
// canonical family/preferred protocol key. Registration is assembly-time and
// fails on a duplicate key, matching the other registry tables.
func Register(r *agentexec.Registry) error {
	if r == nil {
		return fmt.Errorf("agentdesc: cannot register descriptors into a nil registry")
	}
	for _, d := range Descriptors() {
		key := agentexec.AdapterKey{Family: d.Identity.Family, Protocol: d.Identity.Protocol}
		if err := r.Descriptors.Register(key, d); err != nil {
			return err
		}
	}
	return nil
}
