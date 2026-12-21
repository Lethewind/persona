// Package capturehostadapt is the Core-side adapter for the optional quick-capture module seam
// (internal/captureshost): it forwards the module's narrow Host calls to the assistant Service and bridges the
// Core info-category rows and model component to the neutral contract types. It lives in a subpackage so the
// assistant root package's line ratchet sees only the thin construction shell in capture_sort.go (Phase A PR-C3,
// tracking issue #35361).
//
//persona:layer application
package adapt

import (
	"context"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistant/captures"
	"github.com/nwverse/persona/server/internal/assistant/infotag"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/captureshost"
	"github.com/nwverse/persona/server/internal/captureswire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Core is the assistant Service surface the adapter forwards to. The root's *Service satisfies it; the track
// conversions stay in the root because they name trackRow.
type Core interface {
	Logf(format string, args ...any)
	Lang(ctx context.Context) i18n.Lang
	Location(ctx context.Context) *time.Location
	Call(ctx context.Context, device, method string, params, out any) error
	Device(ctx context.Context, id string) (assistantwire.Device, bool)
	UserOnly(w http.ResponseWriter, r *http.Request) bool
	Handle(pattern string, fn http.HandlerFunc)
	Store() platform.Store
	Models() *models.Component
	OwnMachine(ctx context.Context) string
	SpaceTracks(ctx context.Context) []string
	SpaceTrack(ctx context.Context, slug string) (captureshost.Track, bool)
	Track(ctx context.Context, slug string) (captureshost.Track, bool)
	NormalCategories(cats []string) ([]string, bool)
	TrackInboxNode(machine string) bool
	PushCaptureSorted(ctx context.Context, n assistantwire.Notification)
}

// Host is captureshost.Host over the assistant Service.
type Host struct{ core Core }

var _ captureshost.Host = (*Host)(nil)

// New makes the seam host over the root Service core.
func New(c Core) *Host { return &Host{core: c} }

// Background marks model work as background slot-queueable, exactly as the Core loop did.
func (h *Host) Background(ctx context.Context) context.Context { return ai.Background(ctx) }

func (h *Host) Logf(format string, args ...any)             { h.core.Logf(format, args...) }
func (h *Host) Lang(ctx context.Context) i18n.Lang          { return h.core.Lang(ctx) }
func (h *Host) Location(ctx context.Context) *time.Location { return h.core.Location(ctx) }
func (h *Host) Call(ctx context.Context, device, method string, params, out any) error {
	return h.core.Call(ctx, device, method, params, out)
}
func (h *Host) Device(ctx context.Context, id string) (assistantwire.Device, bool) {
	return h.core.Device(ctx, id)
}
func (h *Host) UserOnly(w http.ResponseWriter, r *http.Request) bool { return h.core.UserOnly(w, r) }
func (h *Host) Handle(pattern string, fn http.HandlerFunc)           { h.core.Handle(pattern, fn) }
func (h *Host) OwnMachine(ctx context.Context) string                { return h.core.OwnMachine(ctx) }
func (h *Host) SpaceTracks(ctx context.Context) []string             { return h.core.SpaceTracks(ctx) }
func (h *Host) SpaceTrack(ctx context.Context, slug string) (captureshost.Track, bool) {
	return h.core.SpaceTrack(ctx, slug)
}
func (h *Host) Track(ctx context.Context, slug string) (captureshost.Track, bool) {
	return h.core.Track(ctx, slug)
}
func (h *Host) NormalCategories(cats []string) ([]string, bool) { return h.core.NormalCategories(cats) }
func (h *Host) TrackInboxNode(machine string) bool              { return h.core.TrackInboxNode(machine) }
func (h *Host) PushCaptureSorted(ctx context.Context, n assistantwire.Notification) {
	h.core.PushCaptureSorted(ctx, n)
}

// CaptureStore is the neutral captures store; nil when the manager has none.
func (h *Host) CaptureStore() captureswire.Store {
	st, _ := h.core.Store().(captureswire.Store)
	return st
}

// Categories bridges the Core info-category store to the neutral captureswire category rows; nil when absent.
func (h *Host) Categories() captureshost.CategoryStore {
	st, ok := h.core.Store().(infotag.CategoryStore)
	if !ok {
		return nil
	}
	return categoryBridge{st: st}
}

// Models adapts the concrete models component to the seam's narrow port.
func (h *Host) Models() captureshost.ModelPort { return modelPort{models: h.core.Models()} }

// ReadHost is the Core read plane's narrow captures.Host over the same seam host.
type ReadHost struct{ h *Host }

var _ captures.Host = ReadHost{}

// NewRead makes the read-plane host.
func NewRead(c Core) ReadHost { return ReadHost{h: New(c)} }

func (r ReadHost) Store() platform.Store { return r.h.core.Store() }
func (r ReadHost) Logf(format string, args ...any) {
	r.h.core.Logf(format, args...)
}
func (r ReadHost) Lang(ctx context.Context) i18n.Lang { return r.h.core.Lang(ctx) }
func (r ReadHost) Location(ctx context.Context) *time.Location {
	return r.h.core.Location(ctx)
}
func (r ReadHost) Handle(pattern string, fn http.HandlerFunc) { r.h.core.Handle(pattern, fn) }
func (r ReadHost) NormalCategories(cats []string) ([]string, bool) {
	return r.h.core.NormalCategories(cats)
}
func (r ReadHost) UserOnly(w http.ResponseWriter, rq *http.Request) bool {
	return r.h.core.UserOnly(w, rq)
}
func (r ReadHost) Track(ctx context.Context, slug string) (captures.Track, bool) {
	t, ok := r.h.core.Track(ctx, slug)
	return t, ok
}

type categoryBridge struct{ st infotag.CategoryStore }

func (b categoryBridge) InfoCategories(ctx context.Context, kind string, refs []string) (map[string][]captureswire.Category, error) {
	tags, err := b.st.InfoCategories(ctx, kind, refs)
	if err != nil {
		return nil, err
	}
	out := make(map[string][]captureswire.Category, len(tags))
	for id, list := range tags {
		rows := make([]captureswire.Category, 0, len(list))
		for _, t := range list {
			rows = append(rows, captureswire.Category{Category: t.Category, RemovedByUser: t.RemovedByUser})
		}
		out[id] = rows
	}
	return out, nil
}

func (b categoryBridge) AddInfoCategories(ctx context.Context, kind, ref string, cats []string, by, model string) error {
	return b.st.AddInfoCategories(ctx, kind, ref, cats, by, model)
}

type modelPort struct{ models *models.Component }

func (m modelPort) ResolveModel(ctx context.Context, purpose string) (assistantwire.ModelBinding, error) {
	return m.models.ResolveModel(ctx, purpose)
}
func (m modelPort) ModelUsable(ctx context.Context, b assistantwire.ModelBinding) bool {
	return m.models.ModelUsable(ctx, b)
}
func (m modelPort) PurposeModel(purpose string) captureshost.JSONModel {
	return m.models.PurposeModel(purpose)
}
