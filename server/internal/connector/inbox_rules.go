package connector

import (
	"context"
	"fmt"

	"github.com/nwverse/persona/server/internal/connectorwire"
)

// InboxSourceRules returns the source-owned Inbox rules of the registered connector, when it supplies them.
func (r *Registry) InboxSourceRules(id string) (connectorwire.InboxSourceRules, bool) {
	if r == nil {
		return nil, false
	}
	rules, ok := r.Get(id).(connectorwire.InboxSourceRules)
	return rules, ok
}

// InboxReplayProvider selects the enabled, healthy registered source that offers exact-message recovery. The
// capability is source-owned; the hub does not recognize a source by its id or thread prefix.
func (r *Registry) InboxReplayProvider(ctx context.Context) (string, Connector, connectorwire.InboxReplayProvider, error) {
	if r == nil {
		return "", nil, nil, fmt.Errorf("Inbox replay is not enabled")
	}
	for _, c := range r.All() {
		if !r.Feeds(c.ID(), FeedInbox) {
			continue
		}
		replay, ok := c.(connectorwire.InboxReplayProvider)
		if !ok {
			continue
		}
		if StatusOf(ctx, c).State != StateOK {
			return "", nil, nil, fmt.Errorf("Inbox replay is not available")
		}
		return c.ID(), c, replay, nil
	}
	return "", nil, nil, fmt.Errorf("Inbox replay is not enabled")
}
