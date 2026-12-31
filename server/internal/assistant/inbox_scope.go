package assistant

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/inbox/assist"
	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/inboxread"
	"github.com/nwverse/persona/server/internal/assistant/inboxview"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

// Inbox scopes (docs/assistant/inbox.md "Channels and scopes"): an extension offers named sets of connector channels,
// and GET /api/v1/inbox?scope=<id> lists only the items in them. The Inbox filters here, on the server; the provider
// is asked which channels a scope covers and never sees an item. Without ?scope the list is what it always was.

// inboxScopeEvery is how long the scopes and a scope's channels are kept: a list polled every few seconds asks the
// provider once in that time.
const inboxScopeEvery = 15 * time.Second

// inboxScopeAnswer is a scope and what it covers, as the scoped list echoes it.
type inboxScopeAnswer struct {
	ID       modapi.InboxScopeID        `json:"id"`
	Name     string                     `json:"name"`
	Channels []modapi.InboxScopeChannel `json:"channels"`
}

// inboxScopeCache is the scopes and each asked scope's channels as last read, and when. A failure is never kept.
type inboxScopeCache struct {
	mu       sync.Mutex
	listAt   time.Time
	list     inboxScopeList
	channels map[modapi.InboxScopeID]inboxScopeKept
}

type inboxScopeKept struct {
	at     time.Time
	answer inboxScopeAnswer
}

func (s *Service) inboxScopeSource() modapi.InboxScopeSource {
	source, _ := s.ext.(modapi.InboxScopeSource)
	return source
}

// inboxScopeList is GET /api/v1/inbox/scopes' answer: the scopes offered, and the providers that could not be asked
// now (a scope of theirs the user picked is not gone).
type inboxScopeList struct {
	Scopes      []modapi.InboxScope         `json:"scopes"`
	Unavailable []modapi.InboxScopeProvider `json:"unavailable,omitempty"`
}

// inboxScopes is every provider's scopes, read at most once in inboxScopeEvery; a read with a provider that could
// not be asked is not kept. Its Scopes are never nil.
func (s *Service) inboxScopes(ctx context.Context) inboxScopeList {
	source := s.inboxScopeSource()
	if source == nil {
		return inboxScopeList{Scopes: []modapi.InboxScope{}}
	}
	c := &s.inbox.scopes
	c.mu.Lock()
	if !c.listAt.IsZero() && time.Since(c.listAt) < inboxScopeEvery {
		defer c.mu.Unlock()
		return c.list
	}
	c.mu.Unlock()
	scopes, unavailable := source.InboxScopes(ctx)
	if scopes == nil {
		scopes = []modapi.InboxScope{}
	}
	list := inboxScopeList{Scopes: scopes, Unavailable: unavailable}
	if len(unavailable) == 0 {
		c.mu.Lock()
		c.list, c.listAt = list, time.Now()
		c.mu.Unlock()
	}
	return list
}

// inboxScopeOf is the scope and its channels, read at most once in inboxScopeEvery. modapi.ErrInboxScopeUnknown when
// no provider offers it; another error when its provider could not be asked.
func (s *Service) inboxScopeOf(ctx context.Context, id modapi.InboxScopeID) (inboxScopeAnswer, error) {
	source := s.inboxScopeSource()
	if source == nil {
		return inboxScopeAnswer{}, modapi.ErrInboxScopeUnknown
	}
	c := &s.inbox.scopes
	c.mu.Lock()
	kept, ok := c.channels[id]
	c.mu.Unlock()
	if ok && time.Since(kept.at) < inboxScopeEvery {
		return kept.answer, nil
	}
	scope, channels, err := source.InboxScopeChannels(ctx, id)
	if err != nil {
		return inboxScopeAnswer{}, err
	}
	if channels == nil {
		channels = []modapi.InboxScopeChannel{}
	}
	answer := inboxScopeAnswer{ID: scope.ID, Name: scope.Name, Channels: channels}
	now := time.Now()
	c.mu.Lock()
	if c.channels == nil {
		c.channels = map[modapi.InboxScopeID]inboxScopeKept{}
	}
	for k, v := range c.channels { // scopes no longer asked for
		if now.Sub(v.at) >= inboxScopeEvery {
			delete(c.channels, k)
		}
	}
	c.channels[id] = inboxScopeKept{at: now, answer: answer}
	c.mu.Unlock()
	return answer, nil
}

// inboxScopedResponse is GET /api/v1/inbox?scope's answer: the list's, with the scope it was narrowed to.
type inboxScopedResponse struct {
	AsOf          time.Time                         `json:"as_of"`
	Items         []record.InboxItem                `json:"items"`
	Scope         inboxScopeAnswer                  `json:"scope"`
	StoredSources *assistantwire.InboxStoredSources `json:"stored_sources,omitempty"`
	Triage        assist.TriageStatus               `json:"triage"`
	AIVisible     bool                              `json:"ai_visible,omitempty"`
}

// writeInboxScoped answers GET /api/v1/inbox?scope=<id>: always the whole scoped list (no cursor: ?since is not
// read). An unknown scope is 404 not_found; a provider that could not be asked is 503 scope_unavailable, so the apps
// keep what they show instead of taking an empty or unfiltered list for the scope's.
func (s *Service) writeInboxScoped(w http.ResponseWriter, r *http.Request, all bool, id string, filter db.InboxSourceFilter, aiVisible bool) {
	scope, err := s.inboxScopeOf(r.Context(), modapi.InboxScopeID(id))
	if err != nil {
		inboxcontext.WriteInboxScopeError(w, errors.Is(err, modapi.ErrInboxScopeUnknown), proto.CodeNotFound)
		return
	}
	visCfg, providerAllowed, ok := inboxVisGate(s).FilterConfig(w, r.Context(), aiVisible)
	if !ok {
		return
	}
	presence := s.inboxPresence(r)
	r, collected := inboxview.StartList(r)
	matchScope := inboxread.NewScopeMatcher(scope.Channels)
	q := ledger.NewListQuery(all).
		WithSourceFilter(filter.Source, filter.SourceLabel).
		WithScope(matchScope)
	if aiVisible {
		q = q.WithVisibility(visCfg, providerAllowed)
	}
	res := s.inbox.List(q)
	items, asOf := res.Items(), res.AsOf()
	collected(len(items))
	if s.projectInboxItems(w, r, items) {
		apierr.WriteJSON(w, inboxScopedResponse{
			AsOf: asOf, Items: items, Scope: scope,
			StoredSources: presence, Triage: s.inboxTriage(), AIVisible: aiVisible,
		})
	}
}

// inboxScopeRoutes: GET /api/v1/inbox/scopes lists what the apps' scope switcher offers; none, no switcher.
func (s *Service) inboxScopeRoutes() {
	s.handle("GET /api/v1/inbox/scopes", func(w http.ResponseWriter, r *http.Request) {
		apierr.WriteJSON(w, s.inboxScopes(r.Context()))
	})
}
