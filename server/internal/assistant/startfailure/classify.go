package startfailure

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// workspaceProblem reads a task-workspace diagnostic's code through its structural ProblemCode method, so this leaf
// classifies it without importing the taskworkspace package.
func workspaceProblem(err error) (string, bool) {
	var p interface{ ProblemCode() string }
	if errors.As(err, &p) {
		return p.ProblemCode(), true
	}
	return "", false
}

// Classify takes the strongest evidence for one start. A code from a newer
// peer is authoritative even when this version cannot interpret it. Prefer
// the direct RPC response to the session report, then transport errors,
// then exact legacy messages from any source, then weaker text hints.
func Classify(o Observation) Fact {
	if o.launcherOnly {
		if f := cliFact(o.text); f.kind != KindUnknown() {
			return f
		}
		return launcherHint(o.text, false)
	}
	re, _ := errors.AsType[*rpc.Error](o.err)
	if re != nil && re.Code != "" {
		var detail struct{ Where, Kind string }
		if (re.Code == proto.CodeLauncherMissing || re.Code == proto.CodeClaudeMissing) && json.Unmarshal(re.Data, &detail) == nil {
			return codedFact(re.Code, detail.Where, detail.Kind)
		}
		return codedFact(re.Code, "", "")
	}
	var sessionText string
	if s := o.session; s != nil {
		// A failed start can share a session row with an older turn.
		switch {
		case s.StartErrorCode != "":
			return codedFact(s.StartErrorCode, s.StartErrorArgs["where"], s.StartErrorArgs["kind"])
		case s.StartError != "":
			sessionText = s.StartError
		case s.TurnErrorCode == proto.TurnErrorRateLimited && (s.TurnErrorResetsAt != nil || s.TurnErrorKind == proto.TurnErrorUsageLimit):
			return codedFact(proto.TurnErrorUsageLimit, "", "")
		case s.TurnErrorCode != "":
			return codedFact(s.TurnErrorCode, "", "")
		case s.TurnErrorKind == proto.TurnErrorUsageLimit:
			return codedFact(proto.TurnErrorUsageLimit, "", "")
		default:
			sessionText = s.TurnError
		}
	}
	if p, ok := workspaceProblem(o.err); ok && p != "" {
		// A workspace diagnostic can quote any underlying launcher error.
		if p == "operation_unknown" {
			return Fact{kind: KindWorkspaceUnknown(), evidence: EvidenceStructured()}
		}
		return Fact{evidence: EvidenceStructured()}
	}

	if kind := transportKind(o.err); kind != KindUnknown() {
		return Fact{kind: kind, evidence: EvidenceTransport()}
	}
	// A start reported later in the session list carries the node's original
	// message. Apply the same exact relay checks as for a synchronous RPC.
	if s := o.session; s != nil && s.StartError != "" {
		if kind := transportKind(&rpc.Error{Message: s.StartError}); kind != KindUnknown() {
			return Fact{kind: kind, evidence: EvidenceTransport()}
		}
	}

	// Read the original RPC message without the caller's wrapping prefix.
	var message string
	if re != nil {
		message = re.Message
	} else if o.err != nil {
		message = o.err.Error()
	}
	if o.resume && resumeFailed(message) {
		return Fact{kind: KindRequestRejected(), evidence: EvidenceLegacy()}
	}
	texts := [...]string{message, sessionText, o.text}
	for _, text := range texts {
		if f := legacyFact(strings.TrimSpace(text)); f.kind != KindUnknown() {
			return f
		}
	}
	for _, text := range texts {
		if f := hintFact(text); f.kind != KindUnknown() {
			return f
		}
	}
	return Fact{}
}

func transportKind(err error) Kind {
	re, _ := errors.AsType[*rpc.Error](err)
	if errors.Is(err, context.Canceled) || re != nil && re.Message == context.Canceled.Error() {
		return KindWaitCanceled()
	}
	if errors.Is(err, assistantwire.ErrNoDevice) {
		return KindDisconnected()
	}
	switch apierr.NodeCode(err) {
	case "timeout":
		return KindWaitTimeout()
	case "node_unreachable", "node_reconnecting":
		return KindDisconnected()
	}
	return KindUnknown()
}

func codedFact(code, where, problem string) Fact {
	f := Fact{evidence: EvidenceStructured()}
	switch code {
	case devicewire.CodeNodeClosed, "machine_offline", "no_device", "node_unreachable", "node_reconnecting":
		f.kind = KindDisconnected()
	case "cancelled":
		f.kind = KindWaitCanceled()
	case devicewire.CodeDeadline, "timeout":
		f.kind = KindWaitTimeout()
	case DirectoryMissing:
		f.kind = KindDirectoryMissing()
	case proto.CodeTerminalNotReady:
		f.kind = KindTerminalNotReady()
	case proto.CodeShellWaiting:
		f.kind = KindShellWaiting()
	case proto.CodeStartLineRejected:
		f.kind = KindStartLineRejected()
	case proto.CodeAgentStartStalled:
		f.kind = KindAgentStalled()
	case proto.CodeAgyPoolFull, proto.CodeAgyUpgrading:
		f.kind = KindRuntimeBusy()
		f.command = CommandAgy()
	case proto.CodeAgyCompanionOffline, proto.CodeAgyMCPUnavailable:
		f.kind = KindRuntimeUnavailable()
		f.command = CommandAgy()
	case proto.CodeAgyColdStartTimeout:
		f.kind = KindAgyColdStartTimeout()
		f.command = CommandAgy()
	case proto.CodeAgyStartTimeout:
		f.kind = KindAgyStartTimeout()
		f.command = CommandAgy()
	case proto.CodeAgyIncompatible:
		f.kind = KindCLIOutdated()
		f.command = CommandAgy()
	case "engine_missing", "runtime_away", "not_running", "orca_not_registered":
		f.kind = KindEngineUnavailable()
	case proto.CodeClaudeMissing, proto.CodeLauncherMissing:
		f.kind, f.command = KindLauncherMissing(), CommandLauncher()
		if code == proto.CodeClaudeMissing {
			f.kind, f.command = KindClaudeMissing(), CommandClaude()
		}
		if where == "terminal" {
			f.kind = KindTerminalMissing()
			switch problem {
			case "no_such_file":
				f.problem = ProblemNoSuchFile()
			case "permission_denied":
				f.problem = ProblemPermissionDenied()
			}
		}
	case proto.CodeClaudeNotLoggedIn, proto.CodeCodexNotLoggedIn, proto.CodeAgyNotLoggedIn, proto.TurnErrorNotLoggedIn:
		f.kind = KindSignedOut()
		switch code {
		case proto.CodeClaudeNotLoggedIn:
			f.command = CommandClaude()
		case proto.CodeCodexNotLoggedIn:
			f.command = CommandCodex()
		case proto.CodeAgyNotLoggedIn:
			f.command = CommandAgy()
		}
	case proto.TurnErrorAuthFailed:
		f.kind = KindAuth()
	case proto.TurnErrorModelRoute:
		f.kind = KindModelRoute()
	case proto.TurnErrorRateLimited:
		f.kind = KindRateLimited()
	case proto.TurnErrorUsageLimit:
		f.kind = KindUsageLimit()
	case proto.TurnErrorUpstreamUnavailable, proto.TurnErrorCapacityUnavailable:
		f.kind = KindUpstreamUnavailable()
	case "bad_request", "codex_needs_prompt", "codex_resume", "codex_read_only", "orca_resume", "open_elsewhere",
		"runtime_session", "native_archive_failed", "native_archive_busy", "native_archive_live", proto.CodeResumeUnknown,
		"identity_conflict", "ultracode_unsupported", "readonly_unsupported", proto.CodeDirectoryUntypable, proto.CodeDirectoryUnavailable,
		proto.CodeCodexInvalidConfigModel, proto.CodeNodeOutdated, proto.CodeLauncherKindMissing, proto.CodeLauncherIncompatible, proto.CodeModelNotOffered,
		proto.CodeWorkspaceStartInFlight, proto.CodeWorkspaceSessionActive:
		f.kind = KindRequestRejected()
	default:
		if strings.HasPrefix(code, "codex_takeover_") {
			f.kind = KindRequestRejected()
		}
	}
	return f
}
