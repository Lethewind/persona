package node

import (
	"github.com/nwverse/persona/server/internal/node/transcriptindex"

	"context"
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	mprobe "github.com/nwverse/persona/server/internal/node/machineops/probe"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	sessionassistant "github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// modelExecution is the per-turn execution metadata. Its shared value fields
// live in modelswitch.Execution (embedded here) so the switch/recovery core
// owns the same typed shape; the process handles below are node-root-only and
// never enter the fingerprint JSON.
type modelExecution struct {
	modelswitch.Execution
	startEcho       *transcriptindex.EchoRecord
	taskSpace       *taskSpace
	opening         *record.OpeningRecord
	launcherGuessed bool
}

// terminal is what the record of a terminal start keeps of m.
func (m modelExecution) terminal() recordwire.TerminalExecution {
	return recordwire.TerminalExecution{Model: m.Model, Effort: m.Effort, Fingerprint: m.Fingerprint, ServiceTier: m.ServiceTier, ConfigDir: m.ConfigDir,
		TaskInstructions: m.TaskInstructions, Visitor: m.Visitor, Readonly: m.EnforceReadonly}
}

// sent is what the record of an assistant conversation keeps of the execution its process runs with.
func (m modelExecution) sent() recordwire.SendExecution {
	return recordwire.SendExecution{Model: m.Model, Fingerprint: m.Fingerprint, Effort: m.Effort, ConfigDir: m.ConfigDir,
		Origin: m.Origin, OriginKnown: m.OriginKnown, Visitor: m.Visitor, Router: m.IsRouter(), Supervision: m.Supervision,
		IsMain: m.IsMain, IsLeader: m.IsLeader, FollowsSetting: m.FollowsSetting, Strict: m.Strict, PersistedModel: m.PersistedModel,
		MainCompactWindow: m.MainCompactWindow, Policy: m.SupervisionInstructions, Style: m.StyleInstructions, Prompt: m.SystemPrompt, Role: m.SupervisionRole}
}

// executionOf is e, which p runs or ran, as a send takes it: on the opening record p was started on.
func executionOf(p *nodeassistant.Process, e modelswitch.Execution) modelExecution {
	return modelExecution{Execution: e, opening: p.OpenedOn()}
}

// runtimePolicyDropped decides what a runtime conversation does with a supervision policy it cannot carry: a runtime has no
// separate policy channel. The manager's own supervision message is refused, since delivered without its policy it would
// leave a supervisor unsupervised; anything else (a person's message the hub could not tell was for a runtime
// conversation) goes through without the policy rather than shutting that conversation's owner out.
func (n *Node) runtimePolicyDropped(ctx context.Context, id string) error {
	_, preparing := ctx.Value(nodeassistant.SegmentTitleKey{}).(string)
	if preparing || sessionassistant.IsSupervision(ctx) {
		return n.supervisionRuntimeRefusal(ctx)
	}
	n.logf("assistant %s: runs on a runtime, which has no channel for supervision policy: sending the message without it", short(id))
	return nil
}

func (n *Node) supervisionRuntimeRefusal(ctx context.Context) error {
	// Use an existing inventory only. A refusal must not start engines or shell discovery.
	list := mprobe.DefaultDiscovery.List()
	if n.runtimes != nil {
		list = n.runtimes.withShell(n.runtimes.launchers(), list)
	}
	list = append(list, n.managedInferLaunchers()...)
	names := proto.SupervisionLauncherNames(list)
	return refusal(assistantwire.CodeSupervisionRuntime, i18n.T(i18n.From(ctx), "rpc-errors.assistant_supervision_runtime",
		nodeassistant.SupervisionNamesArgs(i18n.From(ctx), names)), map[string]any{"launchers": names})
}

// Preserve the runtime's delivery evidence. A coded refusal alone does not prove
// that an unknown or older runtime sent nothing.
func (n *Node) localizeSupervisionRefusal(ctx context.Context, err error) error {
	return nodekit.LocalizeSupervisionRefusal(err, assistantwire.CodeSupervisionAccount, assistantwire.CodeSupervisionRuntime,
		i18n.T(i18n.From(ctx), "rpc-errors.assistant_supervision_account"),
		func() *rpc.Error { return n.supervisionRuntimeRefusal(ctx).(*rpc.Error) })
}

func (m modelExecution) check(launcher string) error { return m.Execution.Check(launcher) }
func (m modelExecution) checkModel() error           { return m.Execution.CheckModel() }
func (n *Node) executionFingerprint(l string, m modelExecution) string {
	return n.fingerprintOf(l, m, true)
}
func (n *Node) processKey(l string, m modelExecution) string { return n.fingerprintOf(l, m, false) }
func fingerprintFields(m modelExecution, turn bool) modelExecution {
	m.Execution = modelswitch.FingerprintFields(m.Execution, turn)
	return m
}
func (n *Node) fingerprintOf(launcher string, m modelExecution, turn bool) string {
	model := m.Model
	m = fingerprintFields(m, turn)
	l, ok := n.managed.Catalog(launcher)
	return modelswitch.FingerprintBytes(m.Execution, model, l, ok)
}
func (n *Node) catalogFingerprint(launcher string) string {
	l, ok := n.managed.Catalog(launcher)
	return modelswitch.CatalogFingerprintBytes(l, ok)
}
func (n *Node) processKeyDiff(launcher string, before, after modelExecution) string {
	b, a := fingerprintFields(before, false), fingerprintFields(after, false)
	if b.Fingerprint != a.Fingerprint {
		return "proc_fingerprint"
	}
	if names, changed := nodekit.ChangedFields(b, a); changed {
		return "execution_fields" + names
	}
	l, ok := n.managed.Catalog(launcher)
	return modelswitch.ProcessKeyDiffCategory(b.Execution, a.Execution, b.Fingerprint, a.Fingerprint, "", l, ok)
}
func executionOption(options []modelExecution) modelExecution {
	if len(options) > 0 {
		return options[0]
	}
	return modelExecution{}
}
func (m modelExecution) withExec(e *proto.ExecTurn) modelExecution {
	m.Execution = m.Execution.WithExec(e)
	return m
}
func (m modelExecution) withSupervision(p *string) modelExecution {
	m.Execution = m.Execution.WithSupervision(p)
	return m
}
func (m modelExecution) withStyle(s *string) modelExecution {
	m.Execution = m.Execution.WithStyle(s)
	return m
}
func (m modelExecution) withSessionProfile(p assistantwire.SessionProfile, s *string) modelExecution {
	m.Execution = m.Execution.WithSessionProfile(p).WithSystemPrompt(s)
	return m
}
func (m modelExecution) systemLayer() string { return m.Execution.SystemLayer() }
func (m modelExecution) withSupervisionRole(r *assistantwire.SupervisionRole) modelExecution {
	m.Execution = m.Execution.WithSupervisionRole(r)
	return m
}
func (m modelExecution) withDirectLeader(on bool) modelExecution {
	m.Execution = m.Execution.WithDirectLeader(on)
	return m
}
func (n *Node) assistantModel(ctx context.Context, id string) (string, modelExecution) {
	launcher, execution, _ := n.assistantModelDecision(ctx, id)
	return launcher, execution
}

// assistantModelDecision also re-attests origin and information categories for background-task recovery and cold starts.
// Its boolean says whether the hub answered at all. Only the manager's explicit origin_known attests an ordinary empty
// origin: a successful empty response, an older hub and an unavailable answer all leave a pre-upgrade record unknown and
// must not start it with ordinary tools. When the reply carries categories or categories_unknown, the node syncs them
// into assistantCategories immediately so any resumed process inherits the attested PERSONA_CATEGORIES.
func (n *Node) assistantModelDecision(ctx context.Context, id string) (string, modelExecution, bool) {
	var raw json.RawMessage
	if n.peer == nil || n.peer.Call(ctx, "assistant.model", map[string]any{"session_id": id}, &raw) != nil {
		return "", modelExecution{}, false
	}
	launcher, exec, err := modelswitch.DecodeAssistantModel(raw, func(l, rt string) string { return n.externalRuntime(id, l, rt) })
	if err != nil {
		return "", modelExecution{}, false
	}
	n.setSessionCategories(id, exec.Categories, exec.CategoriesUnknown)
	return launcher, modelExecution{Execution: exec}, true
}

// --- modelswitch compatibility aliases ---
// Compatibility aliases for the model-switch rule core moved to
// node/agentexec/modelswitch. White-box tests and the remaining Node orchestration
// keep naming these root symbols unchanged.

type (
	pendingModel = modelswitch.PendingModel
	awaitedModel = modelswitch.AwaitedModel
)

const pendingModelTTL = modelswitch.PendingModelTTL

// modelLook stays root-owned because white-box tests doctor.Shorten the same variable
// the setModel poll loop reads.
var modelLook = 200 * time.Millisecond
