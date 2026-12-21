package assistant

import (
	"context"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/captures"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/captureshost"
	capturehostadapt "github.com/nwverse/persona/server/internal/captureshost/adapt"
	"github.com/nwverse/persona/server/internal/captureswire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/nodeproto"
)

// Quick capture root side (#13502, #7891): Core READ plane plus the captures-module seam wiring (#35361 PR-C3).

func (s *Service) quickCaptures() *captures.Component {
	return captures.New(capturehostadapt.NewRead(captureSeam{s}))
}

// captureRoutes binds GET always and the module POST through the seam when built in/on; absent POST is unbound (405).
func (s *Service) captureRoutes() {
	s.quickCaptures().Routes()
	if l, ok := captureshost.New(s.moduleSwitch, capturehostadapt.New(captureSeam{s})); ok {
		s.capturesMod = l
		l.Routes(s.handle)
	}
}
func (s *Service) captureLoop(ctx context.Context) {
	if s.capturesMod != nil {
		s.capturesMod.Loop(ctx)
	}
}
func (s *Service) captureSortRound(ctx context.Context, st captureswire.Store) bool {
	if s.capturesMod == nil {
		return false
	}
	return s.capturesMod.SortRound(ctx, st)
}

// captureSeam is the root Service as the adapter Core surface; track conversions name the root trackRow.
type captureSeam struct{ s *Service }

func (c captureSeam) Logf(f string, a ...any)                     { c.s.logf(f, a...) }
func (c captureSeam) Lang(ctx context.Context) i18n.Lang          { return c.s.lang(ctx) }
func (c captureSeam) Location(ctx context.Context) *time.Location { return c.s.location(ctx) }
func (c captureSeam) Call(ctx context.Context, d, m string, p, out any) error {
	return c.s.call(ctx, d, m, p, out)
}
func (c captureSeam) Device(ctx context.Context, id string) (Device, bool) {
	return c.s.device(ctx, id)
}
func (c captureSeam) UserOnly(w http.ResponseWriter, r *http.Request) bool { return userOnly(w, r) }
func (c captureSeam) Handle(p string, fn http.HandlerFunc)                 { c.s.handle(p, fn) }
func (c captureSeam) Store() Store                                         { return c.s.store() }
func (c captureSeam) Models() *models.Component                            { return c.s.models() }
func (c captureSeam) OwnMachine(ctx context.Context) string                { return c.s.settings(ctx).MachineID }
func (c captureSeam) SpaceTracks(ctx context.Context) []string             { return c.s.spaceTracks(ctx) }
func (c captureSeam) SpaceTrack(ctx context.Context, slug string) (captureshost.Track, bool) {
	return trackRowOf(c.s.spaceTrack(ctx, slug))
}
func (c captureSeam) Track(ctx context.Context, slug string) (captureshost.Track, bool) {
	return trackRowOf(c.s.trackEntryOf(ctx, slug))
}
func (c captureSeam) NormalCategories(cats []string) ([]string, bool) { return normalCategories(cats) }
func (c captureSeam) TrackInboxNode(m string) bool {
	nodes, ok := c.s.logicalHistory().PhysicalDevices().(nodeAnnouncer)
	return ok && nodes.NodeAnnounced(m, nodeproto.TrackInbox)
}
func (c captureSeam) PushCaptureSorted(ctx context.Context, n Notification) {
	c.s.push(withCard(ctx, cardCaptureSorted), n)
}

func trackRowOf(e trackEntry, ok bool) (*trackRow, bool) {
	if !ok {
		return nil, false
	}
	return &trackRow{e}, true
}
