package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr/sourcesubs"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/subscriptions"
)

// Source subscriptions (#2038, docs/extensions/subscriptions.md): the core is internal/subscriptions, and what the
// manager offers of them is extmgr/sourcesubs. Here the two get the manager's connectors, database, audit and
// broadcasts. This is the one file of the package that imports internal/subscriptions (#44694).

// subscriptionsFeature is in the manager's report once subscriptions deliver to the Inbox and the knowledge base
// (#2039, so now): the apps show their entry rows only then, so a subscription the user turns on does what its switch
// says.
const subscriptionsFeature = "source_subscriptions"

// subscriptionPushFeature says a device can hand in its own items (POST /api/v1/subscriptions/-/push, #3848): the iOS
// Shortcuts action tells an older hub apart by it.
const subscriptionPushFeature = "subscription_push"

// inboxSourcesFeature says the pages are Inbox Sources (#5278): the built-in sources beside the subscriptions, the
// recommended ones, Set Up with the assistant (persona://ask) and the preview. The apps show Settings' Inbox Sources
// row only with it; an older manager's pages list subscriptions alone.
const inboxSourcesFeature = "inbox_sources"

// inboxSourcesGraphFeature says GET /api/v1/subscriptions/-/graph answers (#5741): the apps offer Inbox Sources'
// relationship view only with it.
const inboxSourcesGraphFeature = "inbox_sources_graph"

// subscriptionsShown says whether the report carries subscriptionsFeature.
func (h *Manager) subscriptionsShown() bool { return h.subs.Shown() }

// startSubscriptions makes the service and starts its runner (after the connectors, so it finds them).
func (h *Manager) startSubscriptions(ctx context.Context) {
	var store subscriptions.Store
	if d, ok := h.store.(subscriptions.DB); ok {
		store = subscriptions.NewDBStore(d)
	} else {
		store = subscriptions.NewMemStore() // no database (tests): kept in memory only
	}
	s := subscriptions.New(h.subscriptionOptions(store))
	h.subs.Use(s)
	go s.Run(ctx)
}

// subscriptionOptions are the service's parts in this manager, over store.
func (h *Manager) subscriptionOptions(store subscriptions.Store) subscriptions.Options {
	s := h.sources()
	return subscriptions.Options{
		Store:      store,
		Connectors: s.Connectors(),
		ReadAllowed: func(_ context.Context, sub subscriptions.Subscription) bool {
			return h.inboxVisibilitySubscriptionAllowed(sub.ID, sub.Connector)
		},
		Location: h.userLocation,
		Audit: func(ctx context.Context, id, action string, by subscriptions.Actor, detail map[string]any) {
			h.audit(ctx, id, action, by.ID, detail)
		},
		// A subscription changed (saved, ran, deleted): the apps showing it read it again.
		Changed: func(s subscriptions.Subscription, removed bool) {
			h.broadcast(map[string]any{"type": "subscription", "id": s.ID, "connector": s.Connector, "revision": s.Revision,
				"state": s.State, "removed": removed})
		},
		Logf:     h.logf,
		Features: subscriptions.Features{Deliver: true, Generate: true},
		// Drafting recipes (#2040): the assistant holds the keys and the purpose subscription.recipe.
		Model:    s.Model(),
		Models:   s.ModelInfo,
		Language: func(ctx context.Context) string { return h.contextLang(ctx).Name() },
		// The destinations (#2039): each subscription is an internal source of the Inbox's rounds (sourcesubs ReadInbox)
		// and of the knowledge base's archives (kbArchives, sourcesubs Entry.Archive).
		Lang: h.userLang,
		ExtensionRules: func(ext string) string {
			if h.extensions == nil {
				return ""
			}
			return h.extensionTriageRules(ext)
		},
		Delivered: func(s subscriptions.Subscription) {
			if s.ToInbox {
				h.kickInbox()
			}
			if s.ToKB {
				h.kbKick(s.ID, connector.ScopeChats)
			}
		},
		Forget: h.forgetSubscription,
	}
}

// forgetSubscription removes what the Inbox and the knowledge base took from a subscription (a delete with its data,
// which switched it off first). Both parts are asked; either failing leaves the subscription for another delete.
func (h *Manager) forgetSubscription(ctx context.Context, s subscriptions.Subscription) error {
	f, kerr := h.forgetArchive(ctx, s.ID)
	n, ierr := h.forgetInbox(ctx, s.ID)
	if err := errors.Join(kerr, ierr); err != nil {
		if kbOffline(kerr) || kbOffline(ierr) || errors.Is(ierr, errAssistantOffline) {
			return &subscriptions.Error{Status: http.StatusServiceUnavailable, Code: assistantwire.CodeAssistantOffline,
				Message: "the assistant is away: its Inbox items and knowledge-base chats could not be deleted yet"}
		}
		return err
	}
	h.logf("subscription %s: deleted %d chat(s) from the knowledge base and %d Inbox item(s)", s.ID, f.Chats, n)
	return nil
}

// Subscriptions is the service, for the declarative pages (#2041) and tests; nil before the manager runs.
func (h *Manager) Subscriptions() *subscriptions.Service { return h.subs.Service() }

// sources are the subscriptions with this manager as their host.
func (h *Manager) sources() sourcesubs.Sources { return sourcesubs.New(&h.subs, subscriptionHost{h}) }

func (h *Manager) subscriptionRoutes(mux *http.ServeMux) { h.sources().Routes(mux) }

func (h *Manager) subscriptionTools() []proto.Tool { return h.sources().Tools() }

func (h *Manager) callSubscriptionTool(ctx context.Context, by asker, name string, args json.RawMessage) proto.ToolResult {
	return h.sources().CallTool(ctx, by.machine, by.session, name, args)
}

func (h *Manager) readSubscriptions(ctx context.Context, r *assistantwire.InboxRound, things bool) {
	h.sources().ReadInbox(ctx, r, things)
}

// subscriptionHost is the manager as the subscriptions use it; its built-in sources are in inbox_sources.go.
type subscriptionHost struct{ h *Manager }

var _ sourcesubs.Host = subscriptionHost{}

func (s subscriptionHost) Call(ctx context.Context, method string, params, out any) error {
	return s.h.callAssistant(ctx, method, params, out)
}
func (s subscriptionHost) Logf(format string, args ...any)           { s.h.logf(format, args...) }
func (s subscriptionHost) Lang() i18n.Lang                           { return s.h.userLang() }
func (s subscriptionHost) ContextLang(ctx context.Context) i18n.Lang { return s.h.contextLang(ctx) }
func (s subscriptionHost) Location() *time.Location                  { return s.h.userLocation() }

func (s subscriptionHost) Caller(ctx context.Context) (by subscriptions.Actor, device, full bool) {
	p := principalOf(ctx)
	return subscriptions.Actor{ID: actorOf(ctx), Name: p.Name}, p.ID != "", p.Role == roleFull
}

func (s subscriptionHost) ReadPage(w http.ResponseWriter, r *http.Request, v any) bool {
	return readExtensionJSON(w, r, v)
}
func (s subscriptionHost) Unsupported(raw []string) []string { return extension.KnownComponents(raw) }

func (s subscriptionHost) Confirm(ctx context.Context, ix proto.Interaction, op approval.Operation) (approval.Outcome, error) {
	return s.h.waitPrepared(ctx, ix, op)
}

func (s subscriptionHost) Cwd(machine, session string) string {
	return s.h.askerCwd(asker{machine, session})
}

func (s subscriptionHost) Registry() *connector.Registry { return s.h.connectors }

func (s subscriptionHost) ExtensionOf(c connector.Connector) string {
	if hp := s.h.extensions.ownerOf(c); hp != nil {
		return hp.id
	}
	return ""
}

func (s subscriptionHost) Blocked(id string) bool { return s.h.inboxVisibilityBlocksSource(id) }
func (s subscriptionHost) Allowed(id, connector string) bool {
	return s.h.inboxVisibilitySubscriptionAllowed(id, connector)
}
func (s subscriptionHost) Archiving() bool { return !s.h.kbOff() && !s.h.kbReadOnly() }
