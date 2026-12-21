package node

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modelhttp"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// modelExecution is the per-turn execution metadata. Its shared value fields
// live in modelswitch.Execution (embedded here) so the switch/recovery core
// owns the same typed shape; the process handles below are node-root-only and
// never enter the fingerprint JSON.
type modelExecution struct {
	modelswitch.Execution
	startEcho       *echoRecord
	taskSpace       *taskSpace
	launcherGuessed bool
}

// supervisionDeliveryKey marks a send that is the manager's own supervision message (message_source "supervision").
type supervisionDeliveryKey struct{}

// withSupervisionDelivery marks ctx for a send from message source src when that is a supervision message.
func withSupervisionDelivery(ctx context.Context, src *proto.MessageSource) context.Context {
	if src != nil && src.Kind == proto.SourceSupervision {
		return context.WithValue(ctx, supervisionDeliveryKey{}, true)
	}
	return ctx
}

// runtimePolicyDropped decides what a runtime conversation does with a supervision policy it cannot carry: a runtime has no
// separate policy channel. The manager's own supervision message is refused, since delivered without its policy it would
// leave a supervisor unsupervised; anything else (a person's message the hub could not tell was for a runtime
// conversation) goes through without the policy rather than shutting that conversation's owner out.
func (n *Node) runtimePolicyDropped(ctx context.Context, id string) error {
	_, preparing := ctx.Value(segmentTitleKey{}).(string)
	if preparing || ctx.Value(supervisionDeliveryKey{}) == true {
		return n.supervisionRuntimeRefusal(ctx)
	}
	n.logf("assistant %s: runs on a runtime, which has no channel for supervision policy: sending the message without it", short(id))
	return nil
}

func (n *Node) supervisionRuntimeRefusal(ctx context.Context) error {
	// Use an existing inventory only. A refusal must not start engines or shell discovery.
	launcherCache.Lock()
	list := append([]proto.Launcher(nil), launcherCache.list...)
	launcherCache.Unlock()
	if n.runtimes != nil {
		list = n.runtimes.withShell(n.runtimes.launchers(), list)
	}
	list = append(list, n.managedInferLaunchers()...)
	names := proto.SupervisionLauncherNames(list)
	return refusal(assistantwire.CodeSupervisionRuntime, i18n.T(i18n.From(ctx), "rpc-errors.assistant_supervision_runtime",
		supervisionNamesArgs(i18n.From(ctx), names)), map[string]any{"launchers": names})
}

// Preserve the runtime's delivery evidence. A coded refusal alone does not prove
// that an unknown or older runtime sent nothing.
func (n *Node) localizeSupervisionRefusal(ctx context.Context, err error) error {
	var re *rpc.Error
	if !errors.As(err, &re) {
		return err
	}
	if re.Code == assistantwire.CodeSupervisionAccount {
		copy := *re
		copy.Message = i18n.T(i18n.From(ctx), "rpc-errors.assistant_supervision_account")
		return &copy
	}
	if re.Code != assistantwire.CodeSupervisionRuntime {
		return err
	}
	localized := n.supervisionRuntimeRefusal(ctx).(*rpc.Error)
	var data map[string]any
	if len(re.Data) > 0 && json.Unmarshal(re.Data, &data) != nil {
		return err
	}
	if data == nil {
		data = map[string]any{}
	}
	var inventory map[string]any
	_ = json.Unmarshal(localized.Data, &inventory)
	data["launchers"] = inventory["launchers"]
	localized.Data, _ = json.Marshal(data)
	return localized
}

func supervisionNamesArgs(lang i18n.Lang, names []string) i18n.Args {
	label := strings.Join(names, ", ")
	if label == "" {
		label = i18n.T(lang, "rpc-errors.assistant_supervision_none")
	}
	return i18n.Args{"launchers": label}
}

// check refuses a model that is not a model id (proto.ValidModelID, #1644) before anything runs; the error's text is
// what the manager reads as a refused request (assistant startRequestErr), so it stays "invalid model". The effort is
// checked against the launcher's own levels: a codex one takes ultra (validModesFor).
func (m modelExecution) check(launcher string) error {
	return m.Execution.Check(launcher)
}

func (m modelExecution) checkModel() error {
	return m.Execution.CheckModel()
}

// assistantOriginToolPolicy is the only origin distinction that changes a process's built-in tools. Other origin values
// remain useful audit metadata, but user, channel, spawned and an explicitly ordinary empty origin all run the same tools.
func assistantOriginToolPolicy(origin string) string {
	return modelswitch.AssistantOriginToolPolicy(origin)
}

// executionFingerprint also detects a managed provider changed before the next turn (any of its fields, the #2455 ones
// included): another process, resumed on the same conversation. It is the process key (processKey) with the turn key
// (the model and effort) in it.
func (n *Node) executionFingerprint(launcher string, m modelExecution) string {
	return n.fingerprintOf(launcher, m, true)
}

// processKey is what a running process was started with besides its turn key (docs/assistant/execution-spec.md,
// "Switch levels"): a send whose process key is the process's own and whose model or effort is another goes into the
// same process when its agent switches them live (assistant_live_switch.go). The start environment the model decides
// (its window, compaction, reply limit, a tier named for it) is part of it: a model with other limits restarts.
func (n *Node) processKey(launcher string, m modelExecution) string {
	return n.fingerprintOf(launcher, m, false)
}

// fingerprintFields uses the same effective source as the process environment.
// A prepared process can have an implicit role and no session ID until its first send.
func fingerprintFields(m modelExecution, turn bool) modelExecution {
	m.Execution = modelswitch.FingerprintFields(m.Execution, turn)
	return m
}

func (n *Node) fingerprintOf(launcher string, m modelExecution, turn bool) string {
	model := m.Model
	m = fingerprintFields(m, turn)
	l, ok := n.managedCatalog(launcher)
	return modelswitch.FingerprintBytes(m.Execution, model, l, ok)
}

// catalogFingerprint is executionFingerprint as it was before the process key (and the same bytes): what keys a
// launcher's model list, its cached catalog and its skills' scope, which follow every change of the entry, its models
// included.
func (n *Node) catalogFingerprint(launcher string) string {
	l, ok := n.managedCatalog(launcher)
	return modelswitch.CatalogFingerprintBytes(l, ok)
}

// modelStartKey is what a start of l on model takes from the model beyond its name: the environment providerEnv writes
// for it without the model variables that only follow the session model (a live switch changes those), and its declared
// window. Explicitly configured tier/small/subagent routes (configuredClaudeRoute or l.Env) are fixed process settings
// and stay in the key even when the session switches to the same model ID.
func modelStartKey(l proto.ManagedLauncher, model string) []byte {
	return modelswitch.ModelStartKey(l, model)
}

func modelStartEnv(l proto.ManagedLauncher, model string) (map[string]string, int) {
	return modelswitch.ModelStartEnv(l, model)
}

// processKeyDiff returns a privacy-safe category naming why before and after produce different processKey values on
// launcher, for liveSwitch fallback diagnostics; "execution_fields" lists the differing fields by name, never value.
func (n *Node) processKeyDiff(launcher string, before, after modelExecution) string {
	b, a := fingerprintFields(before, false), fingerprintFields(after, false)
	if b.Fingerprint != a.Fingerprint {
		return "proc_fingerprint"
	}
	if names, changed := nodekit.ChangedFields(b, a); changed {
		return "execution_fields" + names
	}
	l, ok := n.managedCatalog(launcher)
	return modelswitch.ProcessKeyDiffCategory(b.Execution, a.Execution, b.Fingerprint, a.Fingerprint, "", l, ok)
}

func executionOption(options []modelExecution) modelExecution {
	if len(options) > 0 {
		return options[0]
	}
	return modelExecution{}
}

// withExec is m on the turn exec says (nil: a hub that sends none, m as it is): the model the runtime gets is exec's
// wire model, never the spec's canonical one, and the spec rides along for the process to keep.
func (m modelExecution) withExec(exec *proto.ExecTurn) modelExecution {
	m.Execution = m.Execution.WithExec(exec)
	return m
}

func (m modelExecution) withSupervision(policy *string) modelExecution {
	m.Execution = m.Execution.WithSupervision(policy)
	return m
}

// withStyle applies the manager's style_instructions: nil (the key absent) keeps the conversation's stored text, ""
// clears it.
func (m modelExecution) withStyle(style *string) modelExecution {
	m.Execution = m.Execution.WithStyle(style)
	return m
}

// systemLayer is the one text a conversation's system layer carries: the supervision policy, then the tone card after
// a blank line (no source whitespace deleted), either alone when the other is empty. Claude takes a single
// --append-system-prompt, so the two never go apart. Without a card it is the policy byte for byte.
func (m modelExecution) systemLayer() string {
	return m.Execution.SystemLayer()
}

func (m modelExecution) withSupervisionRole(role *assistantwire.SupervisionRole) modelExecution {
	m.Execution = m.Execution.WithSupervisionRole(role)
	return m
}

func (m modelExecution) withDirectLeader(on bool) modelExecution {
	m.Execution = m.Execution.WithDirectLeader(on)
	return m
}

// assistantModel is the launcher and model the hub runs conversation id's next message on (as a message from the phone
// would be), for a message the node sends it by itself. Started on the model it last ran, the conversation's next message
// from the phone would need another process (#1554). Nothing when the hub can't say (an older hub): the conversation's own.
func (n *Node) assistantModel(ctx context.Context, id string) (string, modelExecution) {
	launcher, execution, _ := n.assistantModelDecision(ctx, id)
	return launcher, execution
}

// assistantModelDecision also re-attests origin for background-task recovery. Its boolean says whether the hub answered
// at all. Only the manager's explicit origin_known attests an ordinary empty origin: a successful empty response, an older
// hub and an unavailable answer all leave a pre-upgrade record unknown and must not start it with ordinary tools.
func (n *Node) assistantModelDecision(ctx context.Context, id string) (string, modelExecution, bool) {
	var res struct {
		Source                  modelhttp.Source               `json:"model_source"`
		Launcher                string                         `json:"launcher"`
		Model                   string                         `json:"model"`
		Effort                  string                         `json:"effort"`
		ModelFingerprint        string                         `json:"model_fingerprint"`
		ProcFingerprint         string                         `json:"proc_fingerprint"`
		Runtime                 string                         `json:"runtime"`
		CacheKeepalive          *assistantwire.CacheKeepalive  `json:"cache_keepalive"`
		IsMain                  bool                           `json:"is_main"`
		IsLeader                bool                           `json:"is_leader"`
		MainCompact             int                            `json:"main_compact_window"`
		FollowsSetting          bool                           `json:"follows_setting"` // in the process key, as a send carries it
		External                *proto.ExternalExecution       `json:"external"`
		Origin                  string                         `json:"origin"`
		OriginKnown             bool                           `json:"origin_known"`
		InboxPermissionMode     string                         `json:"inbox_permission_mode"`
		DefaultPermissionMode   string                         `json:"default_permission_mode"`
		PermissionModeExplicit  bool                           `json:"permission_mode_explicit"`
		SupervisionInstructions *string                        `json:"supervision_instructions"`
		SupervisionRole         *assistantwire.SupervisionRole `json:"supervision_role"`
		DirectLeader            bool                           `json:"direct_leader"`
		StyleInstructions       *string                        `json:"style_instructions"`
		ClaudeInteractive       bool                           `json:"claude_interactive"` // #10058: a send's own flag, here for starts no send makes
		TUISubmitConfirm        *bool                          `json:"tui_submit_confirm"`
	}
	if n.peer == nil || n.peer.Call(ctx, "assistant.model", map[string]any{"session_id": id}, &res) != nil {
		return "", modelExecution{}, false
	}
	return res.Launcher, (modelExecution{Source: res.Source, Model: res.Model, Effort: res.Effort, UseEffort: res.ModelFingerprint != "", Fingerprint: res.ModelFingerprint, ProcFingerprint: res.ProcFingerprint, Runtime: n.externalRuntime(id, res.Launcher, res.Runtime), IsMain: res.IsMain, IsLeader: res.IsLeader, CacheKeepalive: res.CacheKeepalive, MainCompactWindow: res.MainCompact, FollowsSetting: res.FollowsSetting, External: res.External, Origin: res.Origin, OriginKnown: res.OriginKnown, InboxPermissionMode: res.InboxPermissionMode, DefaultPermissionMode: res.DefaultPermissionMode, PermissionModeExplicit: res.PermissionModeExplicit, Interactive: res.ClaudeInteractive, TUISubmitConfirm: res.TUISubmitConfirm}).withSupervision(res.SupervisionInstructions).withSupervisionRole(res.SupervisionRole).withDirectLeader(res.DirectLeader).withStyle(res.StyleInstructions), true
}

// strictProtectedExecution identifies owner-facing conversations without changing worker/task retry policy.
func strictProtectedExecution(m modelExecution) bool {
	return m.IsMain || m.FollowsSetting
}

// --- modelswitch compatibility aliases ---
// Compatibility aliases for the model-switch rule core moved to
// agentexec/modelswitch. White-box tests and the remaining Node orchestration
// keep naming these root symbols unchanged.
var (
	modelCommand  = modelswitch.ModelCommand
	modelOutcome  = modelswitch.ModelOutcome
	modelRecorded = modelswitch.ModelRecorded
	modelRecordIn = modelswitch.ModelRecordIn
)

type (
	modelUnconfirmed = modelswitch.ModelUnconfirmed
	pendingModel     = modelswitch.PendingModel
	awaitedModel     = modelswitch.AwaitedModel
)

const (
	modelRecordMost = modelswitch.ModelRecordMost
	pendingModelTTL = modelswitch.PendingModelTTL
	awaitedModelTTL = modelswitch.AwaitedModelTTL
)

// modelLook stays root-owned because white-box tests shorten the same variable
// the setModel poll loop reads.
var modelLook = 200 * time.Millisecond
