package captures

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"math"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/aiwire"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/captureswire"
	"github.com/nwverse/persona/server/internal/capturetext"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// Sorting quick captures (#13502): a work loop takes up each new capture and, in one call of the capture.sort use,
// sorts it into one of the tracks that take captures and tags its information categories. A capture the user put in
// a track, or one the model is sure of, is filed into that track's inbox/ on the assistant's machine
// (nodeproto.TrackInbox); the others stay in the list, sorted, for the user. No conversation gets a turn. A
// sensitive capture's push says only "1 capture".

const (
	// captureSortTimeout bounds one sorting call; captureFileTimeout one write on the node.
	captureSortTimeout = time.Minute
	captureFileTimeout = 30 * time.Second
	// captureAutoFile is the confidence from which a capture is filed without the user.
	captureAutoFile = 0.8
	// captureMaxAttempts is how often a capture is tried (sorted, or filed) before it is left to the user.
	captureMaxAttempts = 5
	// captureWorkers is how many captures are sorted at once; captureBatch how many a round takes up.
	captureWorkers = 2
	captureBatch   = 8
	// capturePoll is how often the loop looks without being woken (a model or a node that came back).
	capturePoll = time.Minute
)

// The actions sorting may suggest; only filing happens without the user.
var captureActions = []string{"keep", "discuss", "research"}

// Loop sorts the captures until ctx ends: when one comes in, and each capturePoll.
func (s *Service) Loop(ctx context.Context) {
	st := s.h.CaptureStore()
	if st == nil {
		return
	}
	writer, ok := st.(captureswire.Writer)
	if !ok {
		return
	}
	ctx = s.h.Background(ctx) // its model calls give their turn back when queued under a connection's cap
	wake := s.work.wakeup()
	t := time.NewTicker(capturePoll)
	defer t.Stop()
	for {
		if full := s.captureRound(ctx, writer); full {
			s.work.Kick() // more are waiting
		}
		select {
		case <-ctx.Done():
			return
		case <-wake:
		case <-t.C:
		}
	}
}

// SortRound runs one round directly against st, as the seam's Layer method and the Core's tests call it.
func (s *Service) SortRound(ctx context.Context, st captureswire.Store) bool {
	return s.captureRound(ctx, st)
}

// captureSortConfigured: the capture.sort use resolves to a model it can call. Without one, captures stay new, listed
// for the user.
func (s *Service) captureSortConfigured(ctx context.Context) bool {
	b, err := s.h.Models().ResolveModel(ctx, "capture.sort")
	return err == nil && s.h.Models().ModelUsable(ctx, b)
}

// captureRound sorts (or files) up to captureBatch captures, captureWorkers at a time; full says a whole batch was
// taken up and at least one capture moved forward, so more may be waiting.
func (s *Service) captureRound(ctx context.Context, st captureswire.Writer) (full bool) {
	sortConfigured := s.captureSortConfigured(ctx)
	rows, err := st.CapturesToSort(ctx, captureMaxAttempts, captureBatch)
	if err != nil {
		s.h.Logf("captures: read: %v", err)
		return false
	}
	work := make(chan captureswire.Capture)
	var progressed atomic.Bool
	var wg sync.WaitGroup
	for range captureWorkers {
		wg.Go(func() {
			for c := range work {
				if s.sortCapture(ctx, st, c, sortConfigured) {
					progressed.Store(true)
				}
			}
		})
	}
	for _, c := range rows {
		work <- c
	}
	close(work)
	wg.Wait()
	// Another round at once only when this one moved at least one capture forward:
	// captures waiting for their computer, a paused/unconfigured model, or transient
	// errors would otherwise make the loop spin.
	return len(rows) == captureBatch && progressed.Load()
}

// captureSortInput is the user message of a sorting call: data, never instructions (prompts/assistant/capture_sort.md).
type captureSortInput struct {
	Note   string         `json:"note"`
	Source string         `json:"source"`
	Spaces []captureSpace `json:"spaces"`
	Chosen string         `json:"chosen,omitempty"`
}

type captureSpace struct {
	Slug        string `json:"slug"`
	Title       string `json:"title"`
	Description string `json:"description,omitempty"`
}

// captureSortAnswer is a sorting call's answer.
type captureSortAnswer struct {
	Space      *string  `json:"space"`
	Confidence float64  `json:"confidence"`
	Action     string   `json:"action"`
	Title      string   `json:"title"`
	Deep       bool     `json:"deep"`
	Categories []string `json:"categories"`
}

// sortCaptureWith asks m to sort in: the categories it names that the manager knows, each once, and the rest as it
// answered.
func (s *Service) sortCaptureWith(ctx context.Context, m JSONModel, in captureSortInput) (captureSortAnswer, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(in); err != nil {
		return captureSortAnswer{}, err
	}
	var out captureSortAnswer
	if err := m.JSON(ctx, prompts.RenderCaptureSort(), strings.TrimSuffix(buf.String(), "\n"), &out); err != nil {
		return captureSortAnswer{}, err
	}
	out.Categories, _ = s.h.NormalCategories(out.Categories)
	return out, nil
}

// captureSortOf is what an answer makes of a capture: the track only when it is one of targets (hint, the user's
// choice, wins and is always filed), the action and title as known, the confidence between 0 and 1, filed on its own
// from captureAutoFile.
func captureSortOf(a captureSortAnswer, targets []Track, hint string) assistantwire.CaptureSort {
	out := assistantwire.CaptureSort{Deep: a.Deep, Title: textfmt.Clip(textfmt.OneLine(a.Title), capturetext.TitleMax)}
	if !math.IsNaN(a.Confidence) {
		out.Confidence = min(max(a.Confidence, 0), 1)
	}
	if slices.Contains(captureActions, a.Action) {
		out.Action = a.Action
	} else {
		out.Action = "keep"
	}
	if a.Space != nil && slices.ContainsFunc(targets, func(e Track) bool { return e.Slug() == *a.Space }) {
		out.Track = *a.Space
	}
	switch {
	case hint != "":
		out.Track, out.AutoFile = hint, true
	case out.Track != "" && out.Confidence >= captureAutoFile:
		out.AutoFile = true
	}
	return out
}

// sortCapture sorts capture c and files it when it should be; a capture sorted before to be filed is only filed.
// It reports whether c made forward progress (leaving the active queue or moving to sorted).
func (s *Service) sortCapture(ctx context.Context, st captureswire.Writer, c captureswire.Capture, sortConfigured bool) bool {
	var sorted assistantwire.CaptureSort
	if c.Status == assistantwire.CaptureSorted && json.Unmarshal(c.Sort, &sorted) == nil && sorted.AutoFile {
		return s.fileCapture(ctx, st, c, sorted, s.captureCategories(ctx, []captureswire.Capture{c})[string(c.ID)])
	}
	if !sortConfigured {
		return false
	}
	targets := s.captureTargets(ctx)
	hint := ""
	if spaceHint := string(c.SpaceHint); spaceHint != "" && slices.ContainsFunc(targets, func(e Track) bool {
		return e.Slug() == spaceHint
	}) {
		hint = spaceHint
	}
	in := captureSortInput{Note: capturetext.Note(c), Source: string(c.Source), Spaces: []captureSpace{}, Chosen: hint}
	for _, e := range targets {
		in.Spaces = append(in.Spaces, captureSpace{Slug: e.Slug(), Title: textfmt.OneLine(e.Title()), Description: textfmt.Clip(textfmt.OneLine(e.Description()), 200)})
	}
	b, _ := s.h.Models().ResolveModel(ctx, "capture.sort")
	cctx, cancel := context.WithTimeout(ctx, captureSortTimeout)
	a, err := s.sortCaptureWith(cctx, s.h.Models().PurposeModel("capture.sort"), in)
	cancel()
	if err != nil {
		if aiwire.ModelUnavailable(err) || ctx.Err() != nil {
			return false // stays new: no try counted
		}
		status := assistantwire.CaptureNew
		if c.Attempts+1 >= captureMaxAttempts {
			status = assistantwire.CaptureFailed
		}
		s.h.Logf("captures: sort %s: %v", c.ID, failureText(err))
		if _, err := st.SetCaptureResult(ctx, c.ID, status, nil, nil, failureText(err), true); err != nil {
			s.h.Logf("captures: keep %s: %v", c.ID, err)
		}
		return status == assistantwire.CaptureFailed
	}
	sorted = captureSortOf(a, targets, hint)
	sorted.Model, sorted.At = b.Model, time.Now().UTC()
	// What it carries: what the model tagged, and at least its track's default categories.
	cats := a.Categories
	if e, ok := s.h.Track(ctx, sorted.Track); ok && sorted.Track != "" {
		cats = append(cats, e.DefaultCategories()...)
	}
	cats, _ = s.h.NormalCategories(cats)
	tagged := s.keepCaptureTags(ctx, string(c.ID), cats, b.Model)
	raw, err := json.Marshal(sorted)
	if err != nil {
		return false
	}
	changed, err := st.SetCaptureResult(ctx, c.ID, assistantwire.CaptureSorted, raw, nil, "", false)
	if err != nil || !changed {
		if err != nil {
			s.h.Logf("captures: keep %s: %v", c.ID, err)
		}
		return false
	}
	c.Status, c.Sort = assistantwire.CaptureSorted, raw
	if sorted.AutoFile {
		s.fileCapture(ctx, st, c, sorted, capturetext.NewCats(cats, tagged))
	}
	return true
}

// failureText says why tagging failed, never the text: unconfigured, paused, timeout or the error. It mirrors the
// Core infotag.Failure classification without importing the stateful infotag package.
func failureText(err error) string {
	switch {
	case aiwire.IsNotConfigured(err):
		return "no model set up"
	case errors.Is(err, context.DeadlineExceeded):
		return "timed out"
	case aiwire.IsPaused(err):
		return "model paused"
	}
	return err.Error()
}

// captureCategories are the categories of captures rows, by id (an empty Cats for one never tagged or unreadable).
func (s *Service) captureCategories(ctx context.Context, rows []captureswire.Capture) map[string]capturetext.Cats {
	out := map[string]capturetext.Cats{}
	st := s.h.Categories()
	if st == nil || len(rows) == 0 {
		return out
	}
	ids := make([]string, 0, len(rows))
	for _, c := range rows {
		ids = append(ids, string(c.ID))
	}
	rctx, cancel := context.WithTimeout(ctx, categoryStoreTimeout)
	defer cancel()
	tags, err := st.InfoCategories(rctx, capturetext.CategoryKindCapture, ids)
	if err != nil {
		s.h.Logf("captures: read categories: %v", err)
		return out
	}
	for id, list := range tags {
		var cats []string
		tagged := false
		for _, t := range list {
			tagged = true
			if !t.RemovedByUser {
				cats = append(cats, t.Category)
			}
		}
		cats, _ = s.h.NormalCategories(cats)
		out[id] = capturetext.NewCats(cats, tagged)
	}
	return out
}

// categoryStoreTimeout bounds reading or writing one object's categories (infotag.StoreTimeout).
const categoryStoreTimeout = 5 * time.Second

// keepCaptureTags keeps capture id's categories (the none marker for none) and answers whether they were kept.
func (s *Service) keepCaptureTags(ctx context.Context, id string, cats []string, model string) bool {
	st := s.h.Categories()
	if st == nil {
		return false
	}
	if len(cats) == 0 {
		cats = []string{noneTagged}
	}
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), categoryStoreTimeout)
	defer cancel()
	if err := st.AddInfoCategories(wctx, capturetext.CategoryKindCapture, id, cats, "model", model); err != nil {
		s.h.Logf("captures: tag %s: %v", id, err)
		return false
	}
	return true
}

// noneTagged is the category kept for a capture tagged with none: it says the capture was tagged, and is no category.
const noneTagged = ""

// errNoTrackInbox: the assistant's computer cannot file into a track now (no computer set, a work computer, offline,
// or a node without nodeproto.TrackInbox): the capture waits, sorted, until it can or the user files it.
var errNoTrackInbox = errors.New("the assistant's computer does not file into tracks")

// fileCapture writes capture c into its track's inbox/ on the assistant's machine and pushes that it did. A track
// that no longer takes captures leaves it sorted for the user; a write that fails is tried again later.
func (s *Service) fileCapture(ctx context.Context, st captureswire.Writer, c captureswire.Capture, sorted assistantwire.CaptureSort, cats capturetext.Cats) bool {
	e, ok := s.captureTarget(ctx, sorted.Track)
	if !ok {
		sorted.AutoFile = false
		if raw, err := json.Marshal(sorted); err == nil {
			changed, err := st.SetCaptureResult(ctx, c.ID, assistantwire.CaptureSorted, raw, nil, "", false)
			if err != nil {
				s.h.Logf("captures: keep %s: %v", c.ID, err)
				return false
			}
			return changed
		}
		return false
	}
	path, err := s.writeCaptureFile(ctx, c, sorted, e, cats)
	if errors.Is(err, errNoTrackInbox) || ctx.Err() != nil {
		return false // not a try: it is filed once the computer can (each capturePoll)
	}
	if err != nil {
		s.h.Logf("captures: file %s into %q: %v", c.ID, e.Slug(), err)
		if _, err2 := st.SetCaptureResult(ctx, c.ID, assistantwire.CaptureSorted, nil, nil, err.Error(), true); err2 != nil {
			s.h.Logf("captures: keep %s: %v", c.ID, err2)
		}
		return c.Attempts+1 >= captureMaxAttempts
	}
	raw, err := json.Marshal(assistantwire.CaptureFiledTo{Kind: assistantwire.CaptureFiledKindSpaceFile, Track: e.Slug(), Ref: path})
	if err != nil {
		return false
	}
	changed, err := st.SetCaptureResult(ctx, c.ID, assistantwire.CaptureFiled, nil, raw, "", false)
	if err != nil {
		s.h.Logf("captures: keep %s: %v", c.ID, err)
		return false
	}
	if changed {
		s.pushCaptureFiled(ctx, c, sorted, e, cats)
	}
	return changed
}

// writeCaptureFile writes c as a file in track e's inbox/ on the assistant's machine and answers its path in the
// track's directory.
func (s *Service) writeCaptureFile(ctx context.Context, c captureswire.Capture, sorted assistantwire.CaptureSort, e Track, cats capturetext.Cats) (string, error) {
	machine := s.h.OwnMachine(ctx)
	if machine == "" || !s.h.TrackInboxNode(machine) {
		return "", errNoTrackInbox
	}
	if d, ok := s.h.Device(ctx, machine); !ok || !d.Online {
		return "", errNoTrackInbox
	}
	cctx, cancel := context.WithTimeout(ctx, captureFileTimeout)
	defer cancel()
	var res struct {
		Path string `json:"path"`
	}
	params := map[string]any{"dir": e.Dir(), "slug": e.Slug(), "name": captureFileName(c, s.h.Location(ctx)),
		"content": captureFileContent(c, sorted, cats.Categories())}
	if err := s.h.Call(cctx, machine, assistantwire.DeviceTrackInboxWrite, params, &res); err != nil {
		return "", err
	}
	return res.Path, nil
}

// captureFileName is c's file in a track's inbox/: the day it was captured, in the owner's zone, and its id.
func captureFileName(c captureswire.Capture, loc *time.Location) string {
	return c.CreatedAt.In(loc).Format(time.DateOnly) + "-" + string(c.ID) + ".md"
}

// captureFileContent is c's file: a small front matter (its id, when, from where, its categories), its title, then
// what was captured as it was.
func captureFileContent(c captureswire.Capture, sorted assistantwire.CaptureSort, cats []string) string {
	var b strings.Builder
	b.WriteString("---\n")
	b.WriteString("id: " + string(c.ID) + "\n")
	b.WriteString("captured_at: " + c.CreatedAt.UTC().Format(time.RFC3339) + "\n")
	b.WriteString("source: " + string(c.Source) + "\n")
	b.WriteString("kind: " + string(c.Kind) + "\n")
	b.WriteString("categories: [" + strings.Join(cats, ", ") + "]\n")
	b.WriteString("---\n\n")
	if sorted.Title != "" {
		b.WriteString("# " + sorted.Title + "\n\n")
	}
	if c.Text != "" {
		b.WriteString(c.Text + "\n")
	}
	if c.URL != "" {
		if c.Text != "" {
			b.WriteString("\n")
		}
		b.WriteString("<" + c.URL + ">\n")
	}
	return b.String()
}

// pushCaptureFiled tells the owner a capture was filed, quietly (P2): where and its title, or, for a sensitive one,
// only "1 capture".
func (s *Service) pushCaptureFiled(ctx context.Context, c captureswire.Capture, sorted assistantwire.CaptureSort, e Track, cats capturetext.Cats) {
	l := s.h.Lang(ctx)
	s.h.PushCaptureSorted(ctx, assistantwire.Notification{Subtitle: "Persona", Title: i18n.T(l, "assistant-captures.push_title"),
		Body: capturetext.Line(l, c, sorted, e.Slug(), e.Title(), cats), Level: assistantwire.LevelP2, RelatedKey: "capture:" + string(c.ID)})
}
