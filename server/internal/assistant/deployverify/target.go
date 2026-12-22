package deployverify

import (
	"context"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/deployverify/ledger"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/update"
)

var externalEnvironment = lazyre.New(`^[a-z][a-z0-9_-]{0,63}$`)

// Enabled reports whether the default-off deployment verifier setting is on.
func Enabled(saved *bool) bool { return saved != nil && *saved }

type Target = ledger.Target

// ValidTarget checks the saved shape. The registry validates and authorizes external repositories during routing.
func ValidTarget(d Target) bool {
	return update.IsFullCommitSHA(d.Commit) &&
		(d.Local() || d.Environment != ledger.LocalEnvironment && externalEnvironment.MatchString(d.Environment) && d.Repository != "")
}

// CanWait checks admission without a deploy.check call. A temporarily unavailable
// program can still be watched as long as its contribution is enabled.
func CanWait(ctx context.Context, verifier Verifier, d Target) bool {
	d.Commit = strings.ToLower(strings.TrimSpace(d.Commit))
	if verifier == nil || !ValidTarget(d) || d.Local() || !awaitManager(ctx, verifier) {
		return false
	}
	info, ok := verifier.DeploymentVerifierFor(d.Environment, d.Repository)
	return ok && info.On
}

// WaitAdmission keeps the feature setting distinct from a matching enabled verifier.
// The zero value supports only the built-in local deployment target.
type WaitAdmission struct {
	external bool
	matched  bool
}

func AdmitWait(ctx context.Context, verifier Verifier, d Target, enabled bool) WaitAdmission {
	return WaitAdmission{external: enabled, matched: enabled && CanWait(ctx, verifier, d)}
}

func (a WaitAdmission) Allows(d Target) bool {
	return ValidTarget(d) && (d.Local() || a.matched)
}

func (a WaitAdmission) Requirement(d Target) string {
	if !a.external {
		return "evidence.deploy_contains (external_event only, with local_hub, nwverse/persona and a full commit SHA; use it as the sole external binding)"
	}
	if ValidTarget(d) && !d.Local() && !a.matched {
		return "evidence.deploy_contains (no enabled deployment verifier matches the requested environment and repository)"
	}
	return "evidence.deploy_contains (external_event only, with a full commit SHA and either local_hub / nwverse/persona or an environment and repository matched by an enabled deployment verifier; use it as the sole external binding)"
}

// Wait checks an admitted external target. Only an affirmative observation can end the wait.
func (c *Checker) Wait(ctx context.Context, verifier Verifier, d Target, now time.Time) Observation {
	if verifier == nil {
		return Observation{}
	}
	out := c.check(ctx, verifier, d, "", now, true)
	if out.State == wire.DeployStateIn {
		return Observation{Commit: out.RunningCommit, Version: out.RunningVersion}
	}
	return Observation{}
}

// Review represents a claimed external check, including a route that could
// not be resolved safely. A nil review means the caller should use its old path.
type Review struct {
	verifier Verifier
	target   Target
	prURL    string
	blocked  string
}

// ForReview selects the unique environment claimed for the review's repository.
// The review tool supplies no environment. Each explicit wait names its own.
// Exact and host-wide claims in different environments are ambiguous without that input.
func ForReview(ctx context.Context, verifier Verifier, pr string, id repository.Identity) *Review {
	if verifier == nil {
		return nil
	}
	if id.Path == "" {
		parsed, link, err := repository.ParseTaskLink(pr)
		if err != nil || link.Kind != "pull_request" {
			return nil
		}
		id, pr = parsed, link.CanonicalURL
	}
	u, err := url.Parse(id.InstanceURL)
	if err != nil || u.Hostname() == "" {
		return nil
	}
	host := strings.ToLower(u.Hostname())
	if host == "github.com" && strings.EqualFold(id.Path, ledger.LocalRepository) {
		return nil
	}
	if !awaitManager(ctx, verifier) {
		return &Review{blocked: "deployment verifiers are not ready"}
	}
	repo := host + "/" + id.Path
	var environment string
	for _, item := range verifier.DeploymentVerifiers() {
		if !slices.Contains(item.Repositories, repo) && !slices.Contains(item.Hosts, host) {
			continue
		}
		for _, env := range item.Environments {
			if env == ledger.LocalEnvironment {
				continue
			}
			if environment != "" && environment != env {
				return &Review{blocked: "multiple deployment environments match this repository"}
			}
			environment = env
		}
	}
	if environment == "" {
		return nil
	}
	link, err := url.Parse(pr)
	if err != nil || link.Scheme != "https" || !strings.EqualFold(link.Hostname(), host) ||
		link.User != nil || link.RawQuery != "" || link.ForceQuery || strings.Contains(pr, "#") {
		pr = "" // The commit and repository suffice. Never pass URL credentials or annotations to a verifier.
	}
	return &Review{verifier: verifier, target: Target{Environment: environment, Repository: repo}, prURL: pr}
}

// Review checks the code host's confirmed merge commit.
func (c *Checker) Review(ctx context.Context, review *Review, commit string) extwire.DeployCheckOutcome {
	if review.blocked != "" {
		return unknown(review.blocked)
	}
	target := review.target
	target.Commit = strings.ToLower(commit)
	return c.check(ctx, review.verifier, target, review.prURL, time.Now(), false)
}
