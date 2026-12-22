package deployverify

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/extwire"
)

const reviewURL = "https://forge.example/team/app/merge_requests/42"

var externalTarget = Target{Environment: "prod", Repository: "forge.example/team/app", Commit: strings.Repeat("a", 40)}

type verifierStub struct {
	items   []extwire.DeploymentVerifierInfo
	calls   []extwire.DeployCheckRequest
	respond func(context.Context, extwire.DeployCheckRequest) extwire.DeployCheckOutcome
}

func (v *verifierStub) DeploymentVerifiers() []extwire.DeploymentVerifierInfo { return v.items }

func (v *verifierStub) DeploymentVerifierFor(env, repo string) (extwire.DeploymentVerifierInfo, bool) {
	host, _, _ := strings.Cut(repo, "/")
	for _, item := range v.items {
		if slices.Contains(item.Environments, env) && (slices.Contains(item.Repositories, repo) || slices.Contains(item.Hosts, host)) {
			return item, true
		}
	}
	return extwire.DeploymentVerifierInfo{}, false
}

func (v *verifierStub) CheckDeployment(ctx context.Context, req extwire.DeployCheckRequest) extwire.DeployCheckOutcome {
	v.calls = append(v.calls, req)
	info, _ := v.DeploymentVerifierFor(req.Environment, req.Repository)
	out := v.respond(ctx, req)
	out.Verifier = string(info.ID)
	return out
}

func verifierForTest() *verifierStub {
	return &verifierStub{items: []extwire.DeploymentVerifierInfo{{
		ID: "ext:deploy/prod", Environments: []string{"prod"}, Hosts: []string{"forge.example"}, On: true, Available: true,
	}}}
}

func TestReviewDeploymentRoutesAndChecksFresh(t *testing.T) {
	v := verifierForTest()
	v.items[0].Repositories = []string{externalTarget.Repository}
	v.items[0].Hosts = nil
	if ForReview(t.Context(), v, "https://forge.example/team/other/merge_requests/42", repository.Identity{}) != nil {
		t.Fatal("exact repository registration applied to a sibling")
	}
	route := ForReview(t.Context(), v, reviewURL, repository.Identity{})
	if route == nil || len(v.calls) != 0 {
		t.Fatalf("route = %+v, deploy.check calls = %d", route, len(v.calls))
	}
	var c Checker
	state := wire.DeployStateIn
	v.respond = func(ctx context.Context, req extwire.DeployCheckRequest) extwire.DeployCheckOutcome {
		deadline, bounded := ctx.Deadline()
		if !bounded || time.Until(deadline) > callTimeout || time.Until(deadline) <= 0 {
			t.Fatalf("unbounded deploy.check deadline %v", deadline)
		}
		if req != (extwire.DeployCheckRequest{Environment: "prod", Repository: externalTarget.Repository, Commit: externalTarget.Commit, PRURL: reviewURL}) {
			t.Fatalf("request = %+v", req)
		}
		return extwire.DeployCheckOutcome{State: state, RunningCommit: externalTarget.Commit}
	}
	if got := c.Review(t.Context(), route, externalTarget.Commit); got.State != wire.DeployStateIn {
		t.Fatalf("initial reading = %+v", got)
	}
	state = wire.DeployStateOut
	if got := c.Review(t.Context(), route, externalTarget.Commit); got.State != wire.DeployStateOut || len(v.calls) != 2 {
		t.Fatalf("rollback reading = %+v after %d calls", got, len(v.calls))
	}
}

func TestReviewDeploymentSelectionFailsClosed(t *testing.T) {
	v := verifierForTest()
	v.items[0].Hosts = append(v.items[0].Hosts, "github.com")
	if ForReview(t.Context(), v, "https://github.com/nwverse/persona/pull/42", repository.Identity{}) != nil {
		t.Fatal("host-wide plugin displaced the built-in Persona deployment")
	}
	var c Checker
	route := ForReview(t.Context(), v, reviewURL, repository.Identity{})
	if route == nil {
		t.Fatal("expected a host match")
	}
	v.items[0].On = false
	if got := c.Review(t.Context(), route, externalTarget.Commit); got.State != wire.DeployStateUnknown {
		t.Fatalf("disabled verifier became fallback evidence: %+v", got)
	}
	v.items[0].On, v.items[0].Available = true, false
	if got := c.Review(t.Context(), route, externalTarget.Commit); got.State != wire.DeployStateUnknown {
		t.Fatalf("unavailable verifier became fallback evidence: %+v", got)
	}
	v.items[0].Available = true
	v.items = append(v.items, extwire.DeploymentVerifierInfo{
		ID: "ext:deploy/staging", Environments: []string{"staging"}, Repositories: []string{externalTarget.Repository}, On: true, Available: true,
	})
	if got := c.Review(t.Context(), ForReview(t.Context(), v, reviewURL, repository.Identity{}), externalTarget.Commit); got.State != wire.DeployStateUnknown ||
		got.Detail != "multiple deployment environments match this repository" {
		t.Fatalf("ambiguous exact and host-wide claims selected a target: %+v", got)
	}
	if len(v.calls) != 0 {
		t.Fatalf("dispatch from blocked route: %+v", v.calls)
	}
}

func TestWaitAdmissionExplainsExternalTargets(t *testing.T) {
	v := verifierForTest()
	unmatched := externalTarget
	unmatched.Environment = "staging"
	invalid := externalTarget
	invalid.Commit = "abcd"
	for _, tc := range []struct {
		name     string
		verifier Verifier
		target   Target
		enabled  bool
		allowed  bool
		hint     string
	}{
		{name: "off", verifier: v, target: externalTarget, hint: "local_hub, nwverse/persona"},
		{name: "no match", verifier: v, target: unmatched, enabled: true, hint: "no enabled deployment verifier matches"},
		{name: "no manager", target: externalTarget, enabled: true, hint: "no enabled deployment verifier matches"},
		{name: "bad commit", verifier: v, target: invalid, enabled: true, hint: "a full commit SHA"},
		{name: "matched", verifier: v, target: externalTarget, enabled: true, allowed: true, hint: "matched by an enabled deployment verifier"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			admission := AdmitWait(t.Context(), tc.verifier, tc.target, tc.enabled)
			if admission.Allows(tc.target) != tc.allowed || !strings.Contains(admission.Requirement(tc.target), tc.hint) {
				t.Fatalf("admission allows=%v, requirement=%q", admission.Allows(tc.target), admission.Requirement(tc.target))
			}
		})
	}
	if len(v.calls) != 0 {
		t.Fatalf("admission performed deploy.check: %+v", v.calls)
	}
}

type startingVerifier struct {
	*verifierStub
	start, stop chan struct{}
}

func (v startingVerifier) Started() <-chan struct{} { return v.start }
func (v startingVerifier) Stopped() <-chan struct{} { return v.stop }

func TestReviewDeploymentManagerUnavailable(t *testing.T) {
	v := startingVerifier{verifierStub: verifierForTest(), start: make(chan struct{}), stop: make(chan struct{})}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	var c Checker
	if route := ForReview(ctx, v, reviewURL, repository.Identity{}); route == nil || c.Review(ctx, route, externalTarget.Commit).State != wire.DeployStateUnknown {
		t.Fatal("starting registry was interpreted as an unclaimed repository")
	}
	close(v.start)
	close(v.stop)
	if route := ForReview(t.Context(), v, reviewURL, repository.Identity{}); route == nil || c.Review(t.Context(), route, externalTarget.Commit).State != wire.DeployStateUnknown {
		t.Fatal("stopped registry was interpreted as an unclaimed repository")
	}
}

func TestReviewDeploymentRejectsUnconfirmedEvidence(t *testing.T) {
	for _, tc := range []struct {
		name    string
		commit  string
		out     extwire.DeployCheckOutcome
		disable bool
		cancel  bool
	}{
		{name: "missing merge commit", out: extwire.DeployCheckOutcome{State: wire.DeployStateIn, RunningVersion: "42"}},
		{name: "in has no serving evidence", commit: externalTarget.Commit, out: extwire.DeployCheckOutcome{State: wire.DeployStateIn}},
		{name: "unsupported state", commit: externalTarget.Commit, out: extwire.DeployCheckOutcome{State: "other"}},
		{name: "error cannot become unverified", commit: externalTarget.Commit, out: extwire.DeployCheckOutcome{State: wire.DeployStateUnverified, ErrorCode: wire.DeployErrorCodeRefused}},
		{name: "disabled during check", commit: externalTarget.Commit, disable: true, out: extwire.DeployCheckOutcome{State: wire.DeployStateIn, RunningVersion: "42"}},
		{name: "canceled during check", commit: externalTarget.Commit, cancel: true, out: extwire.DeployCheckOutcome{State: wire.DeployStateIn, RunningVersion: "42"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := verifierForTest()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			v.respond = func(context.Context, extwire.DeployCheckRequest) extwire.DeployCheckOutcome {
				if tc.disable {
					v.items[0].On = false
				}
				if tc.cancel {
					cancel()
				}
				return tc.out
			}
			var c Checker
			if got := c.Review(ctx, ForReview(ctx, v, reviewURL, repository.Identity{}), tc.commit); got.State != wire.DeployStateUnknown {
				t.Fatalf("unconfirmed evidence returned %+v", got)
			}
			if tc.commit == "" && len(v.calls) != 0 {
				t.Fatal("dispatched without a confirmed full merge commit")
			}
		})
	}
}

func TestExternalDeploymentWaitCachesOnlyMisses(t *testing.T) {
	v := verifierForTest()
	if !CanWait(t.Context(), v, externalTarget) || len(v.calls) != 0 {
		t.Fatal("admission should use the installed verifier without an RPC")
	}
	for _, invalid := range []Target{
		{Environment: "prod", Repository: "unclaimed.example/team/app", Commit: externalTarget.Commit},
		{Environment: "prod", Repository: externalTarget.Repository, Commit: "abcd"},
		{Environment: "local_hub", Repository: externalTarget.Repository, Commit: externalTarget.Commit},
	} {
		if CanWait(t.Context(), v, invalid) {
			t.Fatalf("bad wait target admitted: %+v", invalid)
		}
	}
	v.items[0].On = false
	if CanWait(t.Context(), v, externalTarget) {
		t.Fatal("disabled verifier admitted a wait")
	}
	v.items[0].On = true
	state := wire.DeployStateOut
	v.respond = func(_ context.Context, req extwire.DeployCheckRequest) extwire.DeployCheckOutcome {
		if req.PRURL != "" || req.Commit != externalTarget.Commit {
			t.Fatalf("wait request = %+v", req)
		}
		return extwire.DeployCheckOutcome{State: state, RunningVersion: "42"}
	}
	var c Checker
	ctx, now := t.Context(), time.Now()
	if got := c.Wait(ctx, v, externalTarget, now); got.HasBuild() {
		t.Fatalf("out ended the wait: %+v", got)
	}
	state = wire.DeployStateIn
	if got := c.Wait(ctx, v, externalTarget, now.Add(waitTTL-time.Second)); got.HasBuild() || len(v.calls) != 1 {
		t.Fatalf("miss was not reused: %+v (%d calls)", got, len(v.calls))
	}
	if got := c.Wait(ctx, v, externalTarget, now.Add(waitTTL)); got.Version != "42" || len(v.calls) != 2 {
		t.Fatalf("in did not end the wait: %+v (%d calls)", got, len(v.calls))
	}
	state = wire.DeployStateUnverified
	if got := c.Wait(ctx, v, externalTarget, now.Add(waitTTL+time.Second)); got.HasBuild() || len(v.calls) != 3 {
		t.Fatalf("unverified reused a previous positive reading: %+v (%d calls)", got, len(v.calls))
	}
}

func TestDeploymentVerifierBackoffIsPerVerifierAndSkipsAuthenticationErrors(t *testing.T) {
	v := verifierForTest()
	other := externalTarget
	other.Environment = "staging"
	v.items = append(v.items, extwire.DeploymentVerifierInfo{
		ID: "ext:other/staging", Environments: []string{other.Environment}, Hosts: []string{"forge.example"}, On: true, Available: true,
	})
	failure := wire.DeployErrorCodeFailed
	v.respond = func(_ context.Context, req extwire.DeployCheckRequest) extwire.DeployCheckOutcome {
		if req.Environment == "prod" && failure != "" {
			return extwire.DeployCheckOutcome{State: wire.DeployStateUnknown, ErrorCode: failure}
		}
		return extwire.DeployCheckOutcome{State: wire.DeployStateIn, RunningCommit: externalTarget.Commit}
	}
	var c Checker
	ctx, now := t.Context(), time.Now()
	if c.Wait(ctx, v, externalTarget, now).HasBuild() || c.Wait(ctx, v, externalTarget, now.Add(waitTTL)).HasBuild() || len(v.calls) != 1 {
		t.Fatalf("failed verifier did not back off: %+v", v.calls)
	}
	if !c.Wait(ctx, v, other, now.Add(waitTTL)).HasBuild() {
		t.Fatal("one verifier paused another")
	}
	failure = wire.DeployErrorCodeNotSignedIn
	if c.Wait(ctx, v, externalTarget, now.Add(retryAfter)).HasBuild() || len(v.calls) != 3 {
		t.Fatal("verifier was not retried after the backoff elapsed")
	}
	failure = ""
	if !c.Wait(ctx, v, externalTarget, now.Add(retryAfter+time.Second)).HasBuild() || len(v.calls) != 4 {
		t.Fatal("sign-in recovery was delayed")
	}
}
