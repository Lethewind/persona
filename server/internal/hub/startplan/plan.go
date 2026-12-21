// Package startplan checks the execution plan against the start the Hub admitted.
//
//persona:layer library
package startplan

import (
	"encoding/json"
	"errors"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Apply checks the typed reply before projecting it onto the original node
// request. Neither a missing plan nor a rejected selection can request a retry.
func Apply(dst assistantwire.AgentStartParams, plan assistantwire.AgentStartPlan) error {
	in := *dst.Plan
	if string(plan.MachineID) != dst.MachineID || proto.IsExternalLauncher(plan.Launcher) {
		return errors.New("invalid start target")
	}
	if plan.Async && !assistantwire.CanStartAsync(in.Async, string(in.ResumeSessionID), plan.Launcher, string(plan.AgentType)) {
		return errors.New("unexpected asynchronous start")
	}
	if !allowedPermission(in, plan) {
		return errors.New("start plan exceeds the requested permissions")
	}
	if in.ResumeSessionID != "" {
		if plan.Launcher != in.Launcher || in.AgentType != "" && plan.AgentType != in.AgentType ||
			plan.Model != in.Model || plan.Host != in.Host || plan.PermissionMode != in.PermissionMode ||
			plan.Effort != in.Effort || plan.Speed != "" || plan.Exec != nil || plan.ExplicitModel != "" ||
			plan.ModelFingerprint != "" || plan.ProcFingerprint != "" {
			return errors.New("start plan changed the session to resume")
		}
	} else {
		if plan.Launcher == "" || plan.ExplicitModel != "" && plan.ExplicitModel != plan.Model {
			return errors.New("invalid launcher or model in start plan")
		}
		if in.WorkSession && !exactWorkTarget(in, plan) {
			return errors.New("start plan changed the selected work target")
		}
		dst.Params["launch"] = "engine"
		delete(dst.Params, "runtime")
		delete(dst.Params, "channel")
	}
	dst.ApplySelection(plan.AgentStartSelection)
	dst.SetOption("explicit_model", plan.ExplicitModel)
	dst.SetOption("model_fingerprint", plan.ModelFingerprint)
	dst.SetOption("proc_fingerprint", plan.ProcFingerprint)
	dst.SetOption("plan_then", plan.PlanThen)
	delete(dst.Params, "launcher_default_effort")
	if plan.EnforceReadonly {
		dst.Params["enforce_readonly"] = true
	}
	if plan.Exec != nil {
		dst.Params["exec"] = *plan.Exec
	}
	return nil
}

func exactWorkTarget(in assistantwire.AgentStartIntent, plan assistantwire.AgentStartPlan) bool {
	model := strings.TrimSpace(in.Model)
	if plan.AgentType != in.AgentType || plan.Host != in.Host || plan.Model != model || plan.Effort != strings.TrimSpace(in.Effort) {
		return false
	}
	if plan.Exec == nil {
		return true
	}
	spec := plan.Exec.Spec
	return spec.Runtime == string(in.AgentType) && (in.Channel == "" || spec.Channel == strings.TrimSpace(in.Channel)) &&
		spec.Model == model && spec.Effort == plan.Effort && plan.Exec.WireModel == "" && plan.Exec.WireEffort == ""
}

func allowedPermission(in assistantwire.AgentStartIntent, plan assistantwire.AgentStartPlan) bool {
	mode := plan.PermissionMode
	if in.PermissionMode != "" && mode != in.PermissionMode || plan.PlanThen != "" && mode != proto.ModePlan {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(in.Capability)) {
	case "readonly":
		// The resolver defaults to plan but preserves an explicit bypass. The hook enforces readonly in either mode.
		return plan.EnforceReadonly && (mode == "" || mode == proto.ModePlan || in.PermissionMode == proto.ModeBypass) && workspaceMode(plan.PlanThen)
	case "plan":
		return mode == proto.ModePlan && workspaceMode(plan.PlanThen)
	case "workspace", "default", "acceptedits", "auto":
		return workspaceMode(mode) && workspaceMode(plan.PlanThen)
	case "full", "bypasspermissions", "dontask":
		return true
	case "":
		return in.PermissionMode != proto.ModePlan || in.ResumeSessionID != "" || plan.EnforceReadonly
	}
	return false
}

func workspaceMode(mode string) bool {
	switch mode {
	case "", "default", "acceptEdits", "auto", proto.ModePlan:
		return true
	}
	return false
}

// CutNameFrom is what a started session is named from: the start of it, at most assistantwire.StartedNameFromRunes.
func CutNameFrom(s string) string {
	n := 0
	for i := range s {
		if n == assistantwire.StartedNameFromRunes {
			return s[:i]
		}
		n++
	}
	return s
}

// DirectoryRefusal translates only the uncoded missing-directory reply from an older node.
func DirectoryRefusal(err error, dir string) error {
	var legacy *rpc.Error
	if errors.As(err, &legacy) && legacy.Code == "" && len(legacy.Data) == 0 {
		if dir != "" && legacy.Message == "directory "+dir+" does not exist" {
			data, _ := json.Marshal(map[string]any{"directory": dir, "delivered": "none", "retryable": false})
			return &rpc.Error{Code: proto.CodeDirectoryMissing, Message: legacy.Message, Data: data}
		}
	}
	return err
}
