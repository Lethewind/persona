// Package deployverify checks external deployment evidence for delivery and wait conditions.
//
//persona:layer application
package deployverify

import (
	"context"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/update"
)

const (
	callTimeout = 10 * time.Second
	waitTTL     = time.Minute
	retryAfter  = 5 * time.Minute
)

// Verifier is the deployment capability of the extension manager.
type Verifier interface {
	DeploymentVerifiers() []extwire.DeploymentVerifierInfo
	DeploymentVerifierFor(environment, repository string) (extwire.DeploymentVerifierInfo, bool)
	CheckDeployment(context.Context, extwire.DeployCheckRequest) extwire.DeployCheckOutcome
}

type cachedWait struct {
	verifier extwire.DeploymentVerifierID
	outcome  extwire.DeployCheckOutcome
	until    time.Time
}

// Checker is usable at its zero value. Reviews read live. Waits briefly reuse
// misses, and a transient RPC failure backs off only the verifier that failed.
type Checker struct {
	mu    sync.Mutex
	waits map[Target]cachedWait
	pause map[extwire.DeploymentVerifierID]time.Time
}

func unknown(detail string) extwire.DeployCheckOutcome {
	return extwire.DeployCheckOutcome{State: wire.DeployStateUnknown, Detail: detail}
}

func awaitManager(ctx context.Context, verifier Verifier) bool {
	var stop <-chan struct{}
	if lifecycle, ok := verifier.(interface{ Stopped() <-chan struct{} }); ok {
		stop = lifecycle.Stopped()
	}
	started, ok := verifier.(interface{ Started() <-chan struct{} })
	if !ok {
		return true
	}
	ready := started.Started()
	if ready == nil {
		return true
	}
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	select {
	case <-ready:
		select {
		case <-stop:
			return false
		default:
			return true
		}
	case <-stop:
		return false
	case <-ctx.Done():
		return false
	}
}

func (c *Checker) check(ctx context.Context, verifier Verifier, target Target, prURL string, now time.Time, waiting bool) extwire.DeployCheckOutcome {
	if ctx.Err() != nil {
		return unknown("deployment verification canceled or timed out")
	}
	if !ValidTarget(target) || target.Local() {
		return unknown("deployment target requires a full merge commit and an external environment")
	}
	info, found := verifier.DeploymentVerifierFor(target.Environment, target.Repository)
	if !found || !info.On || !info.Available {
		return unknown("deployment verifier is disabled or unavailable")
	}
	c.mu.Lock()
	paused := now.Before(c.pause[info.ID])
	cached := c.waits[target]
	c.mu.Unlock()
	if paused {
		return unknown("deployment verifier did not answer recently and will be retried")
	}
	if waiting && cached.verifier == info.ID && now.Before(cached.until) {
		return cached.outcome
	}
	call, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	out := verifier.CheckDeployment(call, extwire.DeployCheckRequest{
		Environment: target.Environment, Repository: target.Repository, Commit: target.Commit, PRURL: prURL,
	})
	if ctx.Err() != nil {
		return unknown("deployment verification canceled or timed out")
	}
	if call.Err() != nil {
		out = unknown("deployment verifier did not answer in time")
		out.ErrorCode = wire.DeployErrorCodeFailed
	}
	if out.ErrorCode != "" {
		out.State = wire.DeployStateUnknown
	}
	current, found := verifier.DeploymentVerifierFor(target.Environment, target.Repository)
	if !found || !current.On || !current.Available || current.ID != info.ID || out.Verifier != "" && out.Verifier != string(info.ID) {
		return unknown("deployment verifier changed or became unavailable during the check")
	}
	switch out.State {
	case wire.DeployStateIn:
		if out.RunningCommit != "" && !update.IsFullCommitSHA(out.RunningCommit) ||
			out.RunningCommit == "" && strings.TrimSpace(out.RunningVersion) == "" {
			return unknown("deployment verifier omitted the running commit or version")
		}
	case wire.DeployStateOut, wire.DeployStateUnverified, wire.DeployStateUnknown:
	default:
		return unknown("deployment verifier returned an invalid state")
	}
	c.remember(info.ID, target, out, now, waiting)
	return out
}

func (c *Checker) remember(verifier extwire.DeploymentVerifierID, target Target, out extwire.DeployCheckOutcome, now time.Time, waiting bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if out.State == wire.DeployStateUnknown && out.ErrorCode == wire.DeployErrorCodeFailed {
		if c.pause == nil {
			c.pause = make(map[extwire.DeploymentVerifierID]time.Time)
		}
		for id, until := range c.pause {
			if !now.Before(until) {
				delete(c.pause, id)
			}
		}
		c.pause[verifier] = now.Add(retryAfter)
	}
	if out.State == wire.DeployStateIn {
		delete(c.waits, target)
	}
	if !waiting || out.State == wire.DeployStateIn || out.ErrorCode != "" {
		return
	}
	if c.waits == nil || len(c.waits) >= 512 {
		c.waits = make(map[Target]cachedWait)
	}
	c.waits[target] = cachedWait{verifier: verifier, outcome: out, until: now.Add(waitTTL)}
}
