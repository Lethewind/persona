package captures

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/captureswire"
	"github.com/nwverse/persona/server/internal/lazyre"
)

// Quick capture (#13502): the WRITE plane. Taking one capture in is a single write, answered at once: no
// conversation gets a message or a turn. The work loop (sort.go) sorts it into a track and tags it later, in one
// model call, and files the ones it is sure of into that track's inbox/. The Core keeps the read plane
// (internal/assistant/captures).

// Limits of what one capture holds.
const (
	captureTextMax = 32 << 10
	captureURLMax  = 2048
	captureBodyMax = 64 << 10
	captureListMax = 200
)

// captureClientID is a device's id for one capture: what an offline device sends again with each retry.
var captureClientID = lazyre.New(`^[A-Za-z0-9._:-]{8,128}$`)

var (
	captureSources = []string{assistantwire.CaptureSourceShareIOS, assistantwire.CaptureSourceShareAndroid, assistantwire.CaptureSourceWatch,
		assistantwire.CaptureSourceSiri, assistantwire.CaptureSourceWeb, assistantwire.CaptureSourceFeishu, assistantwire.CaptureSourceShortcut}
	captureKinds = captureStrings(assistantwire.CaptureKindText, assistantwire.CaptureKindURL, assistantwire.CaptureKindVoice)
)

// captureStrings are enum values as plain strings, for validation messages.
func captureStrings[T ~string](values ...T) []string {
	out := make([]string, len(values))
	for i, v := range values {
		out[i] = string(v)
	}
	return out
}

// Service is the captures module's layer on one manager. Its only state is the Work that wakes the loop; the
// composition root makes one per manager.
type Service struct {
	h    Host
	work *Work
}

// New makes the module's layer on h.
func New(h Host) *Service { return &Service{h: h, work: &Work{}} }

// Routes registers POST /api/v1/assistant/captures through handle. The Core read plane registers GET itself.
func (s *Service) Routes(handle func(pattern string, fn http.HandlerFunc)) {
	handle("POST /api/v1/assistant/captures", s.captureCreate)
}

// Kick wakes the loop (used by the POST route and tests through the layer).
func (s *Service) Kick() { s.work.Kick() }

// captureTarget is track slug when a capture may be filed into it: a track with a directory of its own here
// (spaceTrack: never the health space, nor an archived one) whose config takes captures.
func (s *Service) captureTarget(ctx context.Context, slug string) (Track, bool) {
	e, ok := s.h.SpaceTrack(ctx, slug)
	if !ok || !e.CaptureTarget() {
		return nil, false
	}
	return e, true
}

// captureTargets are the tracks a capture may be filed into, by slug.
func (s *Service) captureTargets(ctx context.Context) []Track {
	var out []Track
	for _, slug := range s.h.SpaceTracks(ctx) {
		if e, ok := s.captureTarget(ctx, slug); ok {
			out = append(out, e)
		}
	}
	return out
}

// checkCapture checks what POST /api/v1/assistant/captures was given, trimmed.
func (s *Service) checkCapture(ctx context.Context, in *assistantwire.CaptureCreate) error {
	in.Text, in.URL, in.SpaceHint = strings.TrimSpace(in.Text), strings.TrimSpace(in.URL), strings.TrimSpace(in.SpaceHint)
	switch {
	case !captureClientID.MatchString(string(in.ClientID)):
		return errors.New("client_id: 8-128 letters, digits, dots, dashes, underscores or colons, the same on every retry")
	case !slices.Contains(captureSources, in.Source):
		return fmt.Errorf("source: one of %s", strings.Join(captureSources, ", "))
	case !in.Kind.Valid():
		return fmt.Errorf("kind: one of %s (images and files come later)", strings.Join(captureKinds, ", "))
	case len(in.Text) > captureTextMax:
		return fmt.Errorf("text: larger than %d bytes", captureTextMax)
	case in.Text == "" && in.URL == "":
		return errors.New("text or url: a capture holds something")
	case in.Kind == assistantwire.CaptureKindURL && in.URL == "":
		return errors.New("url: a link capture has one")
	}
	if in.URL != "" {
		u, err := url.Parse(in.URL)
		if err != nil || len(in.URL) > captureURLMax || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return fmt.Errorf("url: an http or https address of at most %d bytes", captureURLMax)
		}
	}
	if in.SpaceHint != "" {
		if _, ok := s.captureTarget(ctx, in.SpaceHint); !ok {
			return fmt.Errorf("space_hint: %q is not a track that takes captures", in.SpaceHint)
		}
	}
	return nil
}

func (s *Service) captureCreate(w http.ResponseWriter, r *http.Request) {
	if !s.h.UserOnly(w, r) {
		return
	}
	st := s.h.CaptureStore()
	if st == nil {
		apierr.Write(w, http.StatusServiceUnavailable, errors.New("capture store unavailable"))
		return
	}
	writer, ok := st.(captureswire.Writer)
	if !ok {
		apierr.Write(w, http.StatusServiceUnavailable, errors.New("capture store unavailable"))
		return
	}
	var in assistantwire.CaptureCreate
	// Fields this version does not know are ignored, so a newer device's capture still goes in.
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, captureBodyMax)).Decode(&in); err != nil {
		apierr.Write(w, http.StatusBadRequest, err)
		return
	}
	ctx := r.Context()
	if err := s.checkCapture(ctx, &in); err != nil {
		apierr.Write(w, http.StatusBadRequest, err)
		return
	}
	got, created, err := writer.InsertCapture(ctx, captureswire.Capture{ID: captureswire.CaptureID("cap_" + randomHex(8)),
		ClientID: captureswire.ClientID(in.ClientID), Source: assistantwire.CaptureSource(in.Source), Kind: in.Kind,
		Text: in.Text, URL: in.URL, SpaceHint: captureswire.SpaceSlug(in.SpaceHint)})
	if err != nil {
		apierr.Write(w, http.StatusInternalServerError, err)
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusAccepted
		s.work.Kick()
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(assistantwire.CaptureAccepted{ID: assistantwire.CaptureID(got.ID), Status: got.Status,
		Duplicate: !created})
}

// randomHex is n random bytes in hex, for a capture's id (the Core root's service.go keeps its own copy).
func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
