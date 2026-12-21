package mcpdiscovery

import (
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/exttools"
	"github.com/nwverse/persona/server/internal/assistant/sessionauth"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// RevisionKey marks the context of a discovery that carries a revision: such a caller recovers a list it missed
// through its revision, so the root's leader tools (task_leader.go) never hold it in the legacy startup wait.
type RevisionKey struct{}

// Discover answers one discovery of machine's session: its tools ("tools", in "tool_language"), the revision that names
// the list and its catalog digest, and its visibility decision unless the session is unnamed and its tools open. When
// since is already the current revision, it waits for the next change or the heartbeat and lists again once: the new
// list, or "unchanged" while the revision is still since ("unchanged" at once when ctx ends during the wait). A
// visibility policy that fails closed, or a list with no digest, answers VisibilityFailure. An ordinary failed listing
// answers its error; a page-routine identity failure answers an attested routine's error or a revision-less page-less list.
func (c *Component) Discover(ctx context.Context, machine, session string, assistant, guest bool, since string) map[string]any {
	if since != "" {
		ctx = context.WithValue(ctx, RevisionKey{}, true)
	}
	// Check admission separately. A fresh capture binds the list and revision to the same effective policy.
	admission := c.host.DiscoveryContext(ctx, machine, session, assistant)
	policy := c.host.ToolVisibilityDecision(admission, machine, session, true)
	if policy.Mode == assistantwire.ToolVisibilityFailClosed {
		return c.VisibilityFailure(admission, policy)
	}
	if assistant {
		c.host.GuardDeniedForDiscovery(admission, machine, session)
	}
	for waited := false; ; waited = true {
		base, changed := c.host.ToolsSnapshot()
		view := c.host.CaptureModules(c.host.DiscoveryContext(ctx, machine, session, assistant))
		decision := c.host.ToolVisibilityDecision(view, machine, session, true)
		if decision.Mode == assistantwire.ToolVisibilityFailClosed {
			return c.VisibilityFailure(view, decision)
		}
		language := c.host.ToolLanguage(view)
		watch := since != "" && !waited && assistant && !guest && machine != "" && session != ""
		tools, track, err := c.host.VisibleTools(view, machine, session, assistant, guest, decision, language, watch)
		if err != nil {
			return listingFailure(view, err, tools, language)
		}
		if tools == nil {
			tools = []proto.Tool{}
		}
		digest, err := exttools.CatalogDigest(tools)
		if err != nil {
			return c.VisibilityFailure(view, decision)
		}
		cursor, err := c.mcpVisibilityCursor(view, machine, session, assistant, base, decision, digest)
		if err != nil {
			return pageRoutineIdentityFailure(view, err, tools, language)
		}
		out := map[string]any{"revision": cursor, "catalog_digest": digest}
		if session != "" || decision.Mode != assistantwire.ToolVisibilityOpen {
			out["tool_visibility"] = decision
		}
		if since != cursor {
			out["tools"], out["tool_language"] = exttools.WireTools(tools), language
			return out
		}
		out["unchanged"] = true
		if waited {
			return out
		}
		c.host.WatchEvent("wait")
		timer := time.NewTimer(c.host.Heartbeat())
		defer timer.Stop()
		for {
			select {
			case <-ctx.Done():
				return out
			case <-timer.C:
				c.host.WatchEvent("heartbeat")
			case <-track.changed:
				if track.current == nil || !track.current() {
					track = TrackWatch{}
					continue
				}
			case <-changed:
			}
			break
		}
	}
}

// VisibilityFailure is the answer to a discovery whose visibility policy fails closed: the error in the user's
// language, and the decision.
func (c *Component) VisibilityFailure(ctx context.Context, decision assistantwire.ToolVisibilityDecision) map[string]any {
	return map[string]any{
		"error":           i18n.T(c.host.Lang(ctx), "assistant-tool_visibility.unavailable"),
		"tool_visibility": decision,
	}
}

func (c *Component) mcpVisibilityCursor(ctx context.Context, machine, session string, assistant bool, base string, decision assistantwire.ToolVisibilityDecision, catalog string) (string, error) {
	guarded, err := c.host.GuardDiscoveryCursor(ctx, machine, session, assistant, base)
	if err != nil {
		return "", err
	}
	return assistantwire.MCPVisibilityCursor(guarded+":catalog_digest="+catalog, decision), nil
}

// listingFailure preserves an ordinary listing error while making page-routine identity failures explicitly
// noncacheable. An attested routine gets the error; any other caller gets only a revision-less, page-less list.
func listingFailure(ctx context.Context, err error, tools []proto.Tool, language string) map[string]any {
	var authorization *sessionauth.PageRoutineAuthorization
	if errors.As(err, &authorization) {
		return pageRoutineIdentityFailure(ctx, err, tools, language)
	}
	return map[string]any{"error": err.Error()}
}

// pageRoutineIdentityFailure shapes a page-routine identity failure for discovery using the same identity fact and
// fallback filter as views (sessionauth): an attested routine is answered with the explicit error, while any other
// caller gets an ordered, non-nil degraded list with no revision or catalog digest.
func pageRoutineIdentityFailure(ctx context.Context, err error, tools []proto.Tool, language string) map[string]any {
	if sessionauth.PageRoutineAttested(ctx) {
		return map[string]any{"error": err.Error()}
	}
	return map[string]any{"tools": sessionauth.PageRoutineFallbackTools(tools), "tool_language": language}
}
