package models

import (
	"cmp"
	"context"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// The switch levels (docs/assistant/execution-spec.md "Switch levels"): what changing a conversation from one execution
// to another takes, decided once by classifySwitch from the dimensions that change. Only a handoff makes a summary and a
// new segment; a live switch and a resume keep the conversation, its session and its epoch, and go as a pick does (the
// next turn runs on it; the computer switches the running process, or restarts it with the same session).
const (
	// SwitchLive: same computer, runtime and channel; only what the runtime switches in a running process changes.
	SwitchLive = proto.SwitchLive
	// SwitchResume: same computer and runtime, the process restarted on the same session: another channel the runtime
	// resumes across, or a model or effort it does not switch live.
	SwitchResume = proto.SwitchResume
	// SwitchHandoff: another computer or runtime, a runtime that cannot resume on the new channel, an external adapter,
	// or an execution the declarations cannot say: a summary and a new segment (beginLogicalSwitch).
	SwitchHandoff = proto.SwitchHandoff
)

// ConversationExecution is where and on what a conversation runs (a conversation switch's from and to).
type ConversationExecution struct {
	Machine string `json:"machine"`
	// Runtime and Channel with Model and Effort are the spec (docs/assistant/execution-spec.md "Execution identity");
	// Launcher is its alias, or what an item planned before specs names alone.
	Runtime        string `json:"runtime,omitempty"`
	Channel        string `json:"channel,omitempty"`
	Launcher       string `json:"launcher"`
	Model          string `json:"model,omitempty"`
	Effort         string `json:"effort,omitempty"`
	PermissionMode string `json:"permission_mode,omitempty"`
}

// switchSpec is e as a spec: its own runtime and channel, else its launcher's; the model canonical. false for an
// external adapter or a launcher no declaration stands for.
func (d ExecDecl) switchSpec(e ConversationExecution) (proto.ExecutionSpec, bool) {
	if proto.IsExternalLauncher(e.Launcher) {
		return proto.ExecutionSpec{}, false
	}
	spec := proto.ExecutionSpec{Runtime: e.Runtime, Channel: e.Channel, Model: e.Model, Effort: e.Effort}.Trimmed()
	if spec.Runtime == "" || spec.Channel == "" {
		got, ok := d.specOfLauncher(e.Launcher, spec.Model, spec.Effort)
		if !ok {
			return proto.ExecutionSpec{}, false
		}
		spec = got
	}
	if spec.Model != "" {
		v := d.Judge(spec, "")
		spec.Model = v.Spec.Model
		spec.Effort = cmp.Or(spec.Effort, v.Spec.Effort)
	}
	return spec, true
}

// ClassifySwitch is the level of switching a conversation from before to after, both on their computers.
func (d ExecDecl) ClassifySwitch(before, after ConversationExecution) proto.SwitchLevel {
	if before.Machine != "" && after.Machine != "" && before.Machine != after.Machine {
		return SwitchHandoff
	}
	if cmp.Or(before.PermissionMode, "default") != cmp.Or(after.PermissionMode, cmp.Or(before.PermissionMode, "default")) {
		return SwitchHandoff // a permission mode goes with a prepared segment
	}
	from, ok := d.switchSpec(before)
	if !ok {
		return SwitchHandoff
	}
	to, ok := d.switchSpec(after)
	if !ok || from.Runtime != to.Runtime {
		return SwitchHandoff
	}
	rc, ok := d.Runtimes[to.Runtime]
	if !ok {
		return SwitchHandoff
	}
	outFrom, okFrom := d.ExecTurnOf(from)
	outTo, okTo := d.ExecTurnOf(to)
	if !okTo {
		return SwitchHandoff // the target does not run: nothing to resume on
	}
	agyLauncherChange := to.Runtime == "agy" && before.Launcher != "" && after.Launcher != "" && before.Launcher != after.Launcher
	if from.Channel != to.Channel || agyLauncherChange {
		if rc.ResumeAcrossChannel && d.canResumeAcrossChannels(to.Runtime, from.Channel, to.Channel) {
			return SwitchResume
		}
		return SwitchHandoff
	}
	if !okFrom {
		return SwitchResume
	}
	var changed []string
	if outFrom.Turn.WireModel != outTo.Turn.WireModel || outFrom.Launcher != outTo.Launcher {
		changed = append(changed, "model")
	}
	if outFrom.Turn.WireEffort != outTo.Turn.WireEffort {
		changed = append(changed, "effort")
	}
	for _, dim := range changed {
		if !slices.Contains(rc.LiveSwitch, dim) {
			return SwitchResume
		}
	}
	return SwitchLive
}

// canResumeAcrossChannels reports whether runtime may resume the same session across fromChannel and toChannel.
// For Claude Code, this mirrors the node's private profile boundary (node/assistant_config_dir.go): managed API-key
// channels share transcripts across channels by injecting target providerEnv in memory, whereas switching out of a
// managed private profile to a non-managed launcher or switching across profile-bound OAuth managed profiles requires
// a handoff rather than failing later on send with assistant_launcher_profile_switch.
func (d ExecDecl) canResumeAcrossChannels(runtime, fromChannel, toChannel string) bool {
	if runtime == "agy" {
		// Managed OAuth profiles bind each transcript to its signed-in owner.
		from, _ := proto.ShellChannelLauncher(fromChannel)
		to, _ := proto.ShellChannelLauncher(toChannel)
		return !strings.HasPrefix(from, "agy@") && !strings.HasPrefix(to, "agy@")
	}
	if runtime != "claude" {
		return true
	}
	fromCh := d.Channels[fromChannel]
	toCh := d.Channels[toChannel]
	if fromCh.Kind == proto.ChannelManaged && toCh.Kind != proto.ChannelManaged {
		return false
	}
	if d.ClaudeOAuthManaged[fromChannel] || d.ClaudeOAuthManaged[toChannel] {
		return false
	}
	return true
}

// LeavesPrivateProfile reports whether moving a Claude Code conversation in place from before, on a managed
// connection, to after crosses the node's private profile boundary (canResumeAcrossChannels, node/assistant_config_dir.go):
// after cannot resume the transcript in the managed private profile, so the move takes a handoff, as ClassifySwitch
// says, never a pick saved in place that every send would refuse with assistant_launcher_profile_switch. A launcher
// the declarations cannot read is no managed API-key connection, the only kind the node resumes such a transcript on.
func (d ExecDecl) LeavesPrivateProfile(before, after ConversationExecution) bool {
	from, ok := d.switchSpec(before)
	if !ok || from.Runtime != "claude" || d.Channels[from.Channel].Kind != proto.ChannelManaged {
		return false
	}
	to, ok := d.switchSpec(after)
	if !ok {
		return after.Launcher != "" && after.Launcher != before.Launcher
	}
	return to.Runtime == from.Runtime && to.Channel != from.Channel && !d.canResumeAcrossChannels(to.Runtime, from.Channel, to.Channel)
}

// NormalExecution is e as a fence compares it: its spec filled from its launcher and its model canonical, so a
// session row (the wire model it ran) and a kept target (the canonical one) of the same execution compare equal.
func (d ExecDecl) NormalExecution(e ConversationExecution) ConversationExecution {
	spec, ok := d.switchSpec(e)
	if !ok {
		return e
	}
	e.Runtime, e.Channel, e.Model = spec.Runtime, spec.Channel, spec.Model
	if e.Effort == "" {
		e.Effort = spec.Effort
	}
	return e
}

// SameExecutionNow is sameConversationExecution of a and b as the declarations read them (normalExecution).
func (c *Component) SameExecutionNow(ctx context.Context, a, b ConversationExecution) bool {
	if SameConversationExecution(a, b) {
		return true
	}
	d := c.ExecDecl(ctx)
	return SameConversationExecution(d.NormalExecution(a), d.NormalExecution(b))
}

func SameConversationExecution(a, b ConversationExecution) bool {
	permission := func(v string) string { return cmp.Or(v, "default") }
	// An item planned before specs names no runtime or channel: its launcher alone says what it ran.
	sameSpec := a.Runtime == "" || b.Runtime == "" || a.Runtime == b.Runtime && a.Channel == b.Channel
	return a.Machine == b.Machine && sameSpec && a.Launcher == b.Launcher && a.Model == b.Model && a.Effort == b.Effort && permission(a.PermissionMode) == permission(b.PermissionMode)
}

// ExecutionNow is what a conversation runs on now: its logical conversation's active segment once it switched, else
// what its row says (on machine when the row names none).
func ExecutionNow(machine string, row proto.Session, c *db.LogicalConversation) ConversationExecution {
	if c != nil && c.Epoch > 1 {
		if active, ok := c.Active(); ok {
			route := c.Route(active.ID)
			return ConversationExecution{Machine: active.MachineID, Runtime: route.Runtime, Channel: route.Channel, Launcher: active.Launcher, Model: active.Model, Effort: active.Effort, PermissionMode: active.PermissionMode}
		}
	}
	model := row.Model
	if row.RequestedModel != nil {
		model = *row.RequestedModel
	}
	return ConversationExecution{Machine: cmp.Or(row.MachineID, machine), Launcher: cmp.Or(row.Launcher, proto.SessionEngineAgent(row)), Model: model, Effort: row.Effort, PermissionMode: row.PermissionMode}
}
