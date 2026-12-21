package assistant

import (
	"context"
	"net/http"
	"slices"

	"github.com/nwverse/persona/server/internal/assistant/infoaccess"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// What an extension may read of the assistant's sensitive information (#13246, scene 6 of docs/assistant/health.md
// "Using information by scene"): the user's own extension (trust owner, such as their memory extension) reads
// everything; a third party's (every extension the user did not mark) reads sensitive information only of the
// categories the user granted it, each one. Only the user changes either, in the app.

// extensionReaderKey carries the grant of the extension that reads, in a request's or an RPC's context
// (withExtensionReader), read once for the whole request.
type extensionReaderKey struct{}

// withExtensionReader is ctx of a read by extension ext: what it is shown is decided by ext's grant
// (extensionHides), read here once. ext "" is an extension whose id did not come: a third party's with no grant.
func (s *Service) withExtensionReader(ctx context.Context, ext string) context.Context {
	g := extensionGrant{}
	if ext != "" {
		g = s.extensionGrantOf(ctx, ext)
	}
	return context.WithValue(ctx, extensionReaderKey{}, g)
}

// readerGrant is what the extension reading in ctx may read (withExtensionReader): none outside such a read, and
// none for an extension the store cannot tell, as for a third party's with no grant.
func readerGrant(ctx context.Context) extensionGrant {
	g, _ := ctx.Value(extensionReaderKey{}).(extensionGrant)
	return g
}

// extensionGrantOf is extension ext's grant.
func (s *Service) extensionGrantOf(ctx context.Context, ext string) extensionGrant {
	st, ok := s.store().(extensionTrustStore)
	if !ok {
		return extensionGrant{}
	}
	all, err := st.ExtensionTrusts(ctx)
	if err != nil {
		s.logf("extension trust: read: %v", err)
		return extensionGrant{}
	}
	t := all[ext]
	cats, _ := normalCategories(t.Categories)
	return extensionGrant{Owner: t.Trust == assistantwire.ExtensionTrustOwner, Categories: cats}
}

// trackUse is what everything from track space carries at least (trackFloor), for a decision made by track.
func (s *Service) trackUse(ctx context.Context, space string) infoUse {
	floor, known := s.trackFloor(ctx, space)
	return infoUse{Categories: floor, Known: known, SourceTrack: space, Rules: s.trackRules(ctx, space)}
}

// extensionHides: the extension reading in ctx (withExtensionReader) is not shown what comes from track space (usage,
// sceneExtension, by the track's default categories). Without a grant this is the track's HideFromExtensions.
func (s *Service) extensionHides(ctx context.Context, space string) bool {
	return usage(s.trackUse(ctx, space), sceneExtension, readerGrant(ctx)) == usageDeny
}

// extensionHidesConversation: the extension reading in ctx is not shown conversation c, by its categories as a whole
// (its track's, as c says it, and what it was tagged with; not known while a turn of it waits to be tagged).
func (s *Service) extensionHidesConversation(ctx context.Context, c proto.Session) bool {
	return conversationReader{service: s}.hides(ctx, c)
}

type conversationReader struct {
	service          *Service
	excludeSensitive bool
}

func (reader conversationReader) hides(ctx context.Context, c proto.Session) bool {
	s := reader.service
	space, known := s.logicalHistory().ConversationRowSpace(ctx, c)
	if !known || reader.excludeSensitive && (space == SpaceHealth || runSpace(c) == SpaceHealth) {
		return true
	}
	cats, _, ok := s.categoryStateIn(ctx, c.SessionID, space, true)
	info := infoUse{Categories: cats, Known: ok && !s.infoTagWaiting.Has(c.SessionID), SourceTrack: space, Rules: s.trackRules(ctx, space)}
	return reader.excludeSensitive && info.Sensitive() || usage(info, sceneExtension, readerGrant(ctx)) == usageDeny
}

// Hides says whether the usage rules deny an extension with grant g a sensitive document of this category: the
// knowledge base's DocGrant (internal/assistant/knowledge), which it asks of its Host for every document it would
// show an extension.
func (g extensionGrant) Hides(sensitive bool, category string) bool {
	return usage(kbDocInfoUse(sensitive, category), sceneExtension, g) == usageDeny
}

// kbDocInfoUse is the information a knowledge-base document of this sensitivity and category carries, as the usage
// rules read it.
func kbDocInfoUse(sensitive bool, category string) infoUse {
	if !knowledge.DocSensitive(sensitive, category) {
		return infoUse{Known: true}
	}
	if cats, ok := normalCategories([]string{category}); ok && len(cats) > 0 {
		return infoUse{Categories: cats, Known: true}
	}
	// Explicitly sensitive without a known information category: only owner-trusted extensions may read.
	return infoUse{Known: false}
}

// extensionHidesEntryWith decides whether an extension with grant is hidden from ledger entry e, combining its source
// track's floor and usage rules (base) with the entry's own categories (scene 6, #13548).
func extensionHidesEntryWith(grant extensionGrant, base infoUse, e proto.AssistantEntry) bool {
	cats, catsKnown := normalCategories(append(slices.Clone(base.Categories), e.Category...))
	info := infoUse{
		Categories:  cats,
		Known:       base.Known && catsKnown,
		SourceTrack: base.SourceTrack,
		Rules:       base.Rules,
	}
	return usage(info, sceneExtension, grant) == usageDeny
}

// extensionReaderRequest is r with the reading extension's grant in its context, when an extension's token sent it
// (the hub's headers: a client's own are dropped on the way).
func (s *Service) extensionReaderRequest(r *http.Request) *http.Request {
	if r.Header.Get(RoleHeader) != roleExtension {
		return r
	}
	return r.WithContext(s.withExtensionReader(r.Context(), r.Header.Get(ExtensionHeader)))
}

// userOnly answers 403 unless r is the user's own (a full-access client): an extension's token, a scoped device or
// an agent never changes who reads what (#13246).
func userOnly(w http.ResponseWriter, r *http.Request) bool {
	return infoaccess.UserOnly(w, r)
}

// The extension trust's routes, the owners cache and a conversation's category routes are internal/assistant/infoaccess
// (#7891). What the root keeps of them: the store's and the cache's names, which the read gate above, the Service's
// extOwners field and the tests use; the component on each use; the forwarders under the names bus.go, profile.go and
// service.go call; and the Host adapter.

// extensionTrustStore keeps the trusts and grants (infoaccess.Store), under the name the read gate and the tests use.
type extensionTrustStore = infoaccess.Store

// extensionOwnerCache keeps the extension owners between writes (infoaccess.OwnerCache): the Service's extOwners.
type extensionOwnerCache = infoaccess.OwnerCache

// infoAccess is the extension trust's routes on the Service, made on each use over its extOwners
// (internal/assistant/infoaccess).
func (s *Service) infoAccess() *infoaccess.Component {
	return infoaccess.New(&infoAccessHost{s}, &s.extOwners)
}

// infoAccessRoutes binds the extension trust's and a conversation's category routes (service.go calls it).
func (s *Service) infoAccessRoutes() { s.infoAccess().Routes() }

// extensionIsOwner checks the current trust row for a token authenticated by this Assistant's extension manager
// (bus.go calls it).
func (s *Service) extensionIsOwner(ctx context.Context, extension string) bool {
	return s.infoAccess().ExtensionIsOwner(ctx, extension)
}

// extensionOwners are the extensions the user marked as their own, sorted (profile.go calls it).
func (s *Service) extensionOwners(ctx context.Context) []string {
	return s.infoAccess().ExtensionOwners(ctx)
}

// infoAccessHost is the extension trust's Host: the Service it forwards to, held in a field (platform_host.go says
// why).
type infoAccessHost struct{ s *Service }

var _ infoaccess.Host = (*infoAccessHost)(nil)

func (h *infoAccessHost) Handle(pattern string, fn http.HandlerFunc) { h.s.handle(pattern, fn) }
func (h *infoAccessHost) Store() Store                               { return h.s.store() }
func (h *infoAccessHost) Logf(format string, args ...any)            { h.s.logf(format, args...) }
func (h *infoAccessHost) Publish(ctx context.Context)                { h.s.publish(ctx) }
func (h *infoAccessHost) ConversationSpace(ctx context.Context, id string) (string, bool) {
	return h.s.conversationSpace(ctx, id)
}
func (h *infoAccessHost) TrackFloor(ctx context.Context, space string) ([]string, bool) {
	return h.s.trackFloor(ctx, space)
}
func (h *infoAccessHost) NormalCategories(cats []string) ([]string, bool) {
	return normalCategories(cats)
}
func (h *infoAccessHost) ExtensionHides(ctx context.Context, space string) bool {
	return h.s.extensionHides(ctx, space)
}
func (h *infoAccessHost) SpacesWriter(w http.ResponseWriter, r *http.Request) bool {
	return spacesWriter(w, r)
}
