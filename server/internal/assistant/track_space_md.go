package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/spacereview"
	"github.com/nwverse/persona/server/internal/assistant/spacestore"
	"github.com/nwverse/persona/server/internal/assistantwire"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
)

const spaceStateTool = "space_state_update"

func (s *Service) trackSpaceMDRoutes() {
	s.handle("GET /api/v1/assistant/tracks/{slug}/space-md", s.documentHTTP)
	s.handle("PUT /api/v1/assistant/tracks/{slug}/space-md", s.documentHTTP)
	s.handle("POST /api/v1/assistant/tracks/{slug}/space-md/adopt", s.documentHTTP)
}

func (s *Service) documentHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost && !userOnly(w, r) || r.Method == http.MethodPut && !spacesWriter(w, r) {
		return
	}
	if docs := s.spaceDocs(); docs != nil {
		docs.ServeHTTP(w, r)
		return
	}
	apierr.Write(w, http.StatusInternalServerError, i18n.Err("assistant-health.space_md_unavailable"))
}

type documentFleet struct{ s *Service }

func (s *Service) spaceDocs() *spacestore.Store { return s.initSpaceDocs(s.runCtx()) }

func (s *Service) initSpaceDocs(ctx context.Context) *spacestore.Store {
	d, ok := s.store().(spacestore.Repository)
	if !ok {
		return nil
	}
	r := &s.trackReg
	r.documentOnce.Do(func() {
		r.docs = spacestore.New(ctx, d, documentFleet{s}, s.logf)
	})
	return r.docs
}

func (h documentFleet) Directory(ctx context.Context, slug string) string {
	if e, ok := h.s.spaceTrack(ctx, slug); ok {
		return trackRel(e)
	}
	return ""
}

func (h documentFleet) Template(ctx context.Context, slug string) string {
	e, _ := h.s.spaceTrack(ctx, slug)
	return h.s.initialSpaceMD(ctx, e)
}

func (h documentFleet) Machines(ctx context.Context, slug string) (string, []Device, []string, bool, error) {
	s := h.s
	cfg := s.settings(ctx)
	trusted := spaceBackfillMachines(cfg)
	for i, id := range trusted {
		trusted[i] = s.canonical(id)
	}
	rows, ok := s.spaceCatalog(ctx)
	if !ok {
		return "", nil, nil, false, errors.New("space catalog unavailable")
	}
	for _, r := range rows {
		if !r.Deleted && !r.Archived && r.Space == slug && s.spaceMachineAllowed(ctx, cfg, r.MachineID, r.SessionID) {
			trusted = append(trusted, s.canonical(r.MachineID))
		}
	}
	return s.canonical(cfg.MachineID), s.devices(ctx), trusted, s.trackPolicy(ctx, slug).DenyMainRead, nil
}

func (h documentFleet) Original(ctx context.Context, id string) bool {
	return h.s.isAssistantSpaceMachine(h.s.settings(ctx), id)
}

func (h documentFleet) Controlled(ctx context.Context, id string) bool {
	return !h.s.machinePending(ctx, id) && !slices.ContainsFunc(h.s.hello(ctx).Assistant.WorkMachines, func(work string) bool { return h.s.sameMachine(id, work) })
}
func (h documentFleet) Announced(id string) bool {
	nodes, ok := h.s.logicalHistory().PhysicalDevices().(nodeAnnouncer)
	return ok && nodes.NodeAnnounced(id, nodeproto.TrackSpaceMD)
}
func (h documentFleet) Call(ctx context.Context, id string, c assistantwire.SpaceMDCall) (out assistantwire.SpaceMD, err error) {
	err = h.s.call(ctx, id, assistantwire.DeviceAssistantSpaceMD, c, &out)
	return
}
func (h documentFleet) Prepare(ctx context.Context, id, slug string) error {
	_, _, err := h.s.prepareSpaceIf(ctx, id, slug, true)
	return err
}

func (s *Service) checkSpaceDocs(ctx context.Context, machine string) {
	if docs := s.spaceDocs(); docs != nil {
		if machine != "" {
			docs.Remember(ctx, s.canonical(machine))
		} else {
			docs.RefreshSeen(ctx, s.devices(ctx))
		}
		for _, slug := range s.spaceTracks(ctx) {
			docs.Signal(slug, machine != "")
		}
	}
}

// spaceTools are the tools conversation session on machine gets for being in a space track (spaceTrack): the one
// that replaces its SPACE.md's state block (none in the health space or the main chat), and spacereview's opt-in tool
// in an isolated space. With that setting off, every other conversation's list stays as it was.
func (s *Service) spaceTools(ctx context.Context, machine, session string) []proto.Tool {
	if session == "" || !s.spaceMachineAllowed(ctx, s.settings(ctx), machine, session) {
		return nil
	}
	space, ok := s.selfSpace(ctx, session)
	if !ok || space == "" {
		return nil
	}
	review := spacereview.New(secondOpinionHost{s: s}).Tools(ctx, machine, session) // opt-in, isolated spaces only
	if _, ok := s.spaceTrack(ctx, space); !ok || space == SpaceHealth {
		return review
	}
	return append(review, toolsNamed([]string{spaceStateTool})...)
}

// toolSpaceStateUpdate replaces the state block of the SPACE.md of the space track conversation self is in. The list
// offers it only there (spaceTools); a call from anywhere else is refused here as well.
func (s *Service) toolSpaceStateUpdate(ctx context.Context, machine, self string, args json.RawMessage) (string, error) {
	_, guest, err := s.guestOf(ctx, machine, self)
	if err != nil || guest || !slices.ContainsFunc(s.spaceTools(ctx, machine, self), func(t proto.Tool) bool { return t.Name == spaceStateTool }) {
		return "", errors.New(spaceStateTool + " is only for the conversations inside a space")
	}
	if why := s.spaceStateRefusal(ctx, machine, self); why != "" {
		return "", errors.New(why)
	}
	var p struct {
		Text string `json:"text"`
	}
	if err := strictParams(spaceStateTool, args, &p); err != nil {
		return "", err
	}
	text := strings.TrimRight(p.Text, "\r\n")
	switch {
	case !utf8.ValidString(text):
		return "", errors.New("text: not UTF-8 text")
	case len(text) > assistantwire.SpaceMDStateMax:
		return "", fmt.Errorf("text is %d bytes; the state block holds at most %d: keep only the current state", len(text), assistantwire.SpaceMDStateMax)
	}
	space, _ := s.selfSpace(ctx, self)
	docs := s.spaceDocs()
	if docs == nil {
		return "", i18n.Err("assistant-health.space_md_unavailable")
	}
	if err := docs.PutState(ctx, space, text); err != nil {
		return "", err
	}
	return "The space state was saved. The rest of SPACE.md is unchanged.", nil
}

// spaceStateRefusal says why conversation self on machine, inside a space (spaceTools), may not write its SPACE.md's
// state block, "" when it may. The state block ends the space's instructions, so what writes it is what other people's
// words must not reach: a conversation that talks with others (the inbox's AI twin, a Feishu /agent) or that an
// extension opened for its own ends (outward_reader.go) does not write it. A conversation the extension contributing
// the space's kind opened in that space is the space's own, as the user's in the app is: that extension is the space
// product itself (space-conversations opens each of a space's conversations from the user's message on its page).
// It is refused while where the conversation comes from cannot be told, as outwardReader is.
func (s *Service) spaceStateRefusal(ctx context.Context, machine, self string) string {
	if !isOutwardReader(ctx) {
		return ""
	}
	refused := spaceStateTool + " is only for the space's own conversations: this one talks with other people or was opened by an extension for its own use"
	b := &s.origins
	b.mu.Lock()
	if !s.originsLocked(ctx) {
		b.mu.Unlock()
		return refused
	}
	o := b.m[self]
	b.mu.Unlock()
	if o == nil || o.Origin != OriginExtension || o.Ext == "" || !s.sameMachine(machine, o.MachineID) {
		return refused
	}
	space, _ := s.selfSpace(ctx, self)
	e, ok := s.spaceTrack(ctx, space)
	if !ok {
		return refused
	}
	if k, ok := s.trackKinds(ctx).Find(e.Kind); !ok || !k.OwnedBy(o.Ext) {
		return refused
	}
	return ""
}
