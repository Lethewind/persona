package node

import (
	"context"
	"errors"
	"time"

	termherdr "github.com/nwverse/persona/server/internal/agentexec/termhost/herdr"
	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// #19711: a stale classic herdr server can answer while its pane state is stale, so starts fail with pane_not_found.
// The resync + serialized cooldown-limited recycle is termhost/herdr.RecoverStartPane; this file keeps the Node start wrapper, secret-ticket/named-session/autostart-off (#19991) gates and localized refusal.

// herdrRecycleCooldown bounds recycle frequency; a repeat inside the window shares the in-flight recycle.
var herdrRecycleCooldown = 30 * time.Second

// herdrPaneNotFound unwraps the run-launcher / host.Mark / rpc layers to herdr's pane_not_found code.
func herdrPaneNotFound(err error) bool {
	return herdr.IsPaneNotFound(err)
}

// herdrClassicStartHost resolves the classic default herdr host a start would use (not herdr-core/Orca/runtime).
func (n *Node) herdrClassicStartHost(ctx context.Context) (*herdrHost, bool) {
	launch, err := n.launcherFor(n.startKind(ctx))
	if err != nil {
		return nil, false
	}
	h, ok := launch.(*herdrHost)
	if !ok || h.Client() == nil {
		return nil, false
	}
	return h, true
}

// RecycleSocket exposes the classic client socket to the core recycle loop.
func (h *herdrHost) RecycleSocket() string { return h.Client().Socket }

// RecycleStop stops the classic server for the core recycle loop.
func (h *herdrHost) RecycleStop(ctx context.Context) error { return h.Client().ServerStop(ctx) }

// recoverHerdrStartPane performs the resync + one serialized server recycle after a pane_not_found start failure; the state machine is termhost/herdr.RecoverStartPane, this is the Node binding.
func (n *Node) recoverHerdrStartPane(ctx context.Context, h *herdrHost) error {
	return termherdr.RecoverStartPane(resumeBuildDeps{n: n}, ctx, &n.hstart, h, herdrRecycleCooldown)
}

// herdrDegradedRefusal builds the localized owner-facing refusal; the raw cause and recovery error stay in detail.
func herdrDegradedRefusal(ctx context.Context, cause error, recoveryErr error) error {
	detail := cause.Error()
	if recoveryErr != nil {
		detail += "; recovery: " + recoveryErr.Error()
	}
	return refusal(engineMissing,
		i18n.T(i18n.From(ctx), "rpc-errors.engine_herdr_degraded", i18n.Args{"engine": proto.EngineNames[proto.EngineHerdr]}),
		map[string]any{
			"engine": proto.EngineHerdr,
			"reason": "herdr_degraded",
			"detail": detail,
		})
}

// start wraps startOnce with the #19711 one-shot pane_not_found recovery; every session.start/async/switch entry funnels through n.start, so all agents are covered.
func (n *Node) start(ctx context.Context, cwd, launcher, prompt, resume, workspaceID, mode, effort, tabName, newID, agentType string, options ...modelExecution) (*proto.Session, error) {
	s, err := n.startOnce(ctx, cwd, launcher, prompt, resume, workspaceID, mode, effort, tabName, newID, agentType, options...)
	if err == nil || !herdrPaneNotFound(err) {
		return s, err
	}
	// A secret ticket is single-use and reserved inside the first attempt; retrying would fail the ticket guard.
	if executionOption(options).SecretTicket != "" {
		return s, err
	}
	// A qualified workspace ("@<named-session>:…") routes to a named server this recovery does not recycle.
	if session, _ := herdr.SplitID(workspaceID); session != "" {
		return s, err
	}
	h, ok := n.herdrClassicStartHost(ctx)
	if !ok {
		// pane_not_found from a non-classic host (herdr-core/Orca/...): no classic recycle applies.
		return s, err
	}
	// Autostart off (#19991): the owner runs herdr; never stop/restart their server, return the degraded refusal.
	if n.hstart.AutostartOff() {
		n.logf("start %s: herdr pane_not_found but herdr_autostart is off; leaving the owner-managed server untouched", newID)
		return nil, herdrDegradedRefusal(ctx, err, errors.New("herdr automatic start is disabled; restart herdr on this computer manually"))
	}
	n.logf("start %s: herdr pane_not_found on the start path; attempting one resync+recycle recovery (#19711)", newID)
	if rerr := n.recoverHerdrStartPane(ctx, h); rerr != nil {
		n.logf("herdr pane recovery failed: %v (start error: %v)", rerr, err)
		return nil, herdrDegradedRefusal(ctx, err, rerr)
	}
	return n.startOnce(ctx, cwd, launcher, prompt, resume, workspaceID, mode, effort, tabName, newID, agentType, options...)
}
