package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extension/host"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Deployment verifiers: an extension's deployment_verifiers contribution checks whether a target environment is
// running a commit for repositories on its declared hosts or exact repositories (deploy.check;
// schema/extension/deployment.schema.json). Lists and routing never call a program; every RPC is bounded in time,
// every answer is re-checked, and any error or invalid answer fails closed to unknown.

// deployCheckMethod is the hub -> program method of deployment_verifiers (schema/extension/deployment.schema.json).
const deployCheckMethod = "deploy.check"

// deployCheckTimeout bounds one deploy.check RPC call.
var deployCheckTimeout = 10 * time.Second

const (
	deployDetailMost  = 200
	deployVersionMost = 128
	deployURLMost     = 2048
)

var deployCommitPattern = lazyre.New(`^[0-9a-f]{40}$`)

// Contract DTOs live in extwire so extension, extmgr, and callers share one canonical wire definition.
type (
	DeploymentVerifierInfo = extwire.DeploymentVerifierInfo
	DeployCheckRequest     = extwire.DeployCheckRequest
	DeployCheckOutcome     = extwire.DeployCheckOutcome
)

// DeploymentVerifiers lists every installed deployment_verifiers contribution, on or off; none before startup.
func (h *Manager) DeploymentVerifiers() []DeploymentVerifierInfo {
	if !h.startedNow() || h.extensions == nil {
		return nil
	}
	var out []DeploymentVerifierInfo
	for _, v := range h.extensions.reg.DeploymentVerifiers() {
		info, _ := h.extensions.deploymentVerifier(v)
		out = append(out, info)
	}
	return out
}

// DeploymentVerifierFor returns the installed deployment_verifiers contribution, on or off, matching
// (environment, repository); false before startup or when no verifier claims the target.
func (h *Manager) DeploymentVerifierFor(environment, repository string) (DeploymentVerifierInfo, bool) {
	if !h.startedNow() || h.extensions == nil {
		return DeploymentVerifierInfo{}, false
	}
	v, ok := h.extensions.reg.DeploymentVerifierFor(environment, repository)
	if !ok {
		return DeploymentVerifierInfo{}, false
	}
	info, _ := h.extensions.deploymentVerifier(v)
	return info, true
}

// CheckDeployment dispatches a bounded read-only deploy.check RPC to the verifier claiming (environment, repository).
// If no installed verifier claims the target, it returns state "unverified". If a matching verifier is disabled,
// not running, errors, times out, or returns an invalid answer (including state "in" without running_commit or
// running_version), it fails closed to state "unknown".
func (h *Manager) CheckDeployment(ctx context.Context, req DeployCheckRequest) DeployCheckOutcome {
	env := strings.ToLower(strings.TrimSpace(req.Environment))
	if env == "" || slices.Contains(extension.ReservedDeploymentEnvironments, env) {
		return deployUnknown("", wire.DeployErrorCodeFailed, "invalid or reserved deployment environment")
	}
	normRepo, ok := normalizeDeployRepo(req.Repository)
	if !ok {
		return deployUnknown("", wire.DeployErrorCodeFailed, "invalid repository")
	}
	commit := strings.ToLower(strings.TrimSpace(req.Commit))
	if !deployCommitPattern.MatchString(commit) {
		return deployUnknown("", wire.DeployErrorCodeFailed, "commit must be a 40-character lowercase hex SHA")
	}
	prURL := strings.TrimSpace(req.PRURL)
	if prURL != "" && !validDeployPRURL(prURL) {
		return deployUnknown("", wire.DeployErrorCodeFailed, "invalid pr_url")
	}
	if !h.startedNow() && !h.ready(ctx) || h.extensions == nil {
		return deployUnknown("", wire.DeployErrorCodeFailed, "extension manager is starting")
	}
	v, ok := h.extensions.reg.DeploymentVerifierFor(env, normRepo)
	if !ok {
		return DeployCheckOutcome{State: wire.DeployStateUnverified}
	}
	info, hp := h.extensions.deploymentVerifier(v)
	if hp == nil {
		return deployUnknown(string(info.ID), wire.DeployErrorCodeFailed, info.Name+" is disabled or unavailable")
	}
	params := wire.DeployCheckParams{
		Contribution: wire.DeploymentVerifierContributionID(v.Contribution),
		Environment:  env,
		Repository:   normRepo,
		Commit:       commit,
		PrURL:        prURL,
	}
	cctx, cancel := context.WithTimeout(ctx, deployCheckTimeout)
	defer cancel()
	var raw json.RawMessage
	if err := hp.proc.Call(cctx, deployCheckMethod, params, &raw); err != nil {
		return deployCallFailure(ctx, cctx, info, err)
	}
	return h.extensions.validateDeployAnswer(info, hp, env, normRepo, raw)
}

func (ps *extensions) deploymentVerifier(v extension.DeploymentVerifier) (DeploymentVerifierInfo, *hubExtension) {
	info := DeploymentVerifierInfo{
		ID:           extwire.DeploymentVerifierID("ext:" + v.Extension + "/" + v.Contribution),
		Extension:    v.Extension,
		Contribution: v.Contribution,
		Name:         v.Name,
		Environments: slices.Clone(v.Environments),
		Hosts:        slices.Clone(v.Hosts),
		Repositories: slices.Clone(v.Repositories),
		On:           v.On,
	}
	if !v.On {
		return info, nil
	}
	hp := ps.get(v.Extension)
	if hp == nil || hp.proc == nil {
		return info, nil
	}
	info.Available = programAnswers(hp.proc)
	return info, hp
}

func deployUnknown(verifier, code, detail string) DeployCheckOutcome {
	return DeployCheckOutcome{
		State:     wire.DeployStateUnknown,
		Verifier:  verifier,
		ErrorCode: code,
		Detail:    sanitizeDeployDetail(detail),
	}
}

func deployCallFailure(ctx, cctx context.Context, info DeploymentVerifierInfo, err error) DeployCheckOutcome {
	code := wire.DeployErrorCodeFailed
	var why string
	var re *rpc.Error
	switch {
	case ctx.Err() != nil && errors.Is(ctx.Err(), context.DeadlineExceeded):
		why = "no answer in time"
	case ctx.Err() != nil:
		why = "canceled"
	case cctx.Err() != nil:
		why = "no answer in " + deployCheckTimeout.String()
	case errors.Is(err, host.ErrNotRunning):
		why = info.Name + " is not running"
	case !errors.As(err, &re):
		why = err.Error()
	case re.Code == wire.DeployErrorCodeNotFound, re.Code == wire.DeployErrorCodeNotSignedIn, re.Code == wire.DeployErrorCodeRefused:
		code, why = re.Code, re.Message
	case re.Code == extension.CodeUnknownMethod, re.Code == extension.CodeNoContribution:
		why = "verifier does not implement deploy.check"
	default:
		why = re.Message
	}
	return deployUnknown(string(info.ID), code, why)
}

func (ps *extensions) validateDeployAnswer(info DeploymentVerifierInfo, hp *hubExtension, env, repo string, raw json.RawMessage) DeployCheckOutcome {
	refuse := func(why string) DeployCheckOutcome {
		ps.logf("plugin %s: deploy.check answer refused (%s %s): %s", hp.id, env, repo, why)
		return deployUnknown(string(info.ID), wire.DeployErrorCodeFailed, "verifier answer refused: "+why)
	}
	if err := wire.ValidateJSON("DeployCheckResult", raw); err != nil {
		return refuse(err.Error())
	}
	var res wire.DeployCheckResult
	if err := json.Unmarshal(raw, &res); err != nil {
		return refuse(err.Error())
	}
	if !slices.Contains(wire.DeployStates, res.State) {
		return refuse("unknown deploy state")
	}
	if res.RunningCommit != "" && !deployCommitPattern.MatchString(res.RunningCommit) {
		return refuse("invalid running_commit")
	}
	version := strings.TrimSpace(res.RunningVersion)
	if version != "" && (utf8.RuneCountInString(version) > deployVersionMost || strings.ContainsFunc(version, unicode.IsControl)) {
		return refuse("invalid running_version")
	}
	if res.State == wire.DeployStateIn && res.RunningCommit == "" && version == "" {
		return refuse(`state "in" requires running_commit or running_version`)
	}
	targetURL := strings.TrimSpace(res.TargetURL)
	if targetURL != "" && !validDeployHTTPSURL(targetURL) {
		targetURL = ""
	}
	return DeployCheckOutcome{
		State:          res.State,
		RunningCommit:  res.RunningCommit,
		RunningVersion: version,
		CheckedAt:      res.CheckedAt,
		Detail:         sanitizeDeployDetail(res.Detail),
		TargetURL:      targetURL,
		Verifier:       string(info.ID),
	}
}

func normalizeDeployRepo(raw string) (string, bool) {
	raw = strings.TrimSpace(raw)
	if len(raw) < 3 || len(raw) > 512 {
		return "", false
	}
	hostPart, rest, ok := strings.Cut(raw, "/")
	if !ok || hostPart == "" || rest == "" {
		return "", false
	}
	hostPart = strings.ToLower(hostPart)
	for _, seg := range strings.Split(rest, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return "", false
		}
	}
	return hostPart + "/" + rest, true
}

func validDeployHTTPSURL(raw string) bool {
	if len(raw) == 0 || len(raw) > deployURLMost {
		return false
	}
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && u.Host != "" && u.User == nil
}

// validDeployPRURL enforces a credential-free normalized PR/MR URL (https, no userinfo, query or fragment).
func validDeployPRURL(raw string) bool {
	if len(raw) == 0 || len(raw) > deployURLMost {
		return false
	}
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && u.Host != "" && u.User == nil && u.RawQuery == "" && !u.ForceQuery && u.Fragment == ""
}

func sanitizeDeployDetail(s string) string {
	clean := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
	return providerWords(clean, deployDetailMost-1)
}
