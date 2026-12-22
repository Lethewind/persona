package sessionreview

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/answerlang"
	"github.com/nwverse/persona/server/internal/assistant/codereview"
	"github.com/nwverse/persona/server/internal/assistant/launch/launchadapt"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/textfmt"
	"github.com/nwverse/persona/server/internal/wireids"
)

// An explicit independent review of one Agent session's work (#1808). The source is read only: the reviewer starts in
// enforced read-only mode in a disposable snapshot, so even an engine recovering it without that mode cannot edit the
// source tree. The manager's acknowledged review book, never node state.put, owns identity, recovery and the result card.

// Tool is the review cards' tool name; Running and Pending are a review whose reviewer has not finished and one whose
// card waits for the owner's answer.
const (
	sessionReviewSetting  = "assistant.session_reviews"
	Tool                  = codereview.ToolName
	sessionReviewIDPrefix = "review_"

	Running                = "running"
	Pending                = "pending"
	sessionReviewFailed    = "failed"
	sessionReviewSent      = "sent"
	sessionReviewDismissed = "dismissed"
	sessionReviewExpired   = "expired"
	sessionReviewReplaced  = "replaced"

	sessionReviewDeliverySent = "sent"
	sessionReviewAnswerSend   = codereview.AnswerSend
	sessionReviewAnswerResume = codereview.AnswerResume

	sessionReviewStartWait = 3 * time.Minute
	sessionReviewSendWait  = 5 * time.Minute
	sessionReviewKeepDone  = 50
)

// Review is one review as the book keeps it.
type Review struct {
	ID            string     `json:"id"`
	MachineID     string     `json:"machine_id"`
	SessionID     string     `json:"session_id"`
	ReviewerID    string     `json:"reviewer_session_id"`
	SessionTitle  string     `json:"session_title,omitempty"`
	Cwd           string     `json:"cwd,omitempty"`
	ReviewCwd     string     `json:"review_cwd,omitempty"`
	Worktree      string     `json:"worktree,omitempty"`
	Launcher      string     `json:"launcher,omitempty"`
	Model         string     `json:"model,omitempty"`
	Effort        string     `json:"effort,omitempty"`
	Language      string     `json:"language,omitempty"`
	Scope         string     `json:"scope,omitempty"`
	State         string     `json:"state"`
	Findings      string     `json:"findings,omitempty"`
	FindingsCount *int       `json:"findings_count,omitempty"`
	BlockingCount *int       `json:"blocking_count,omitempty"`
	Delivery      string     `json:"delivery,omitempty"`
	AnswerMode    string     `json:"answer_mode,omitempty"`
	Error         string     `json:"error,omitempty"`
	StartedAt     time.Time  `json:"started_at"`
	EndedAt       *time.Time `json:"ended_at,omitempty"`
	ResolvedAt    *time.Time `json:"resolved_at,omitempty"`
	CleanedAt     *time.Time `json:"cleaned_at,omitempty"`
}

type sessionReviewDocument struct {
	Revision int64    `json:"revision"`
	Reviews  []Review `json:"reviews"`
}

type sessionReviewBook struct {
	mu           sync.Mutex
	loaded       bool
	doc          sessionReviewDocument
	rev          uint64
	reviewerKeys map[[2]string]bool
	taking       map[string]bool
}

func (b *sessionReviewBook) bumpRevLocked() {
	if b.rev < 2 {
		b.rev = 2
		return
	}
	b.rev++
}

func buildReviewerKeys(reviews []Review) map[[2]string]bool {
	var out map[[2]string]bool
	for _, e := range reviews {
		if e.ReviewerID != "" {
			if out == nil {
				out = map[[2]string]bool{}
			}
			out[[2]string{e.MachineID, e.ReviewerID}] = true
		}
	}
	return out
}

// take marks run id as being finished by one turn end; false when another turn end already holds it.
func (b *sessionReviewBook) take(id string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.taking == nil {
		b.taking = map[string]bool{}
	}
	if b.taking[id] {
		return false
	}
	b.taking[id] = true
	return true
}

// release lets the next turn end take run id.
func (b *sessionReviewBook) release(id string) {
	b.mu.Lock()
	delete(b.taking, id)
	b.mu.Unlock()
}

// ErrStore is the book's error when the assistant has no store.
var (
	errSessionReviewRunning  = errors.New("an independent review is already running")
	errSessionReviewConflict = errors.New("the independent review book changed concurrently")
	ErrStore                 = errors.New("the independent review book is unavailable")
)

func cloneSessionReviewDocument(doc sessionReviewDocument) sessionReviewDocument {
	doc.Reviews = slices.Clone(doc.Reviews)
	return doc
}

// Records reads the book once. A failed read never becomes an empty book that a later write could erase.
func (s *Component) Records(ctx context.Context) ([]Review, error) {
	if !s.host.StoreInstalled() {
		return nil, ErrStore
	}
	b := &s.sessionReviews
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.loaded {
		st := s.host.Store()
		if st == nil {
			return nil, ErrStore
		}
		var doc sessionReviewDocument
		if _, err := st.Setting(ctx, sessionReviewSetting, &doc); err != nil {
			return slices.Clone(b.doc.Reviews), err
		}
		doc.Reviews = slices.Clone(doc.Reviews)
		b.doc, b.loaded = doc, true
		b.reviewerKeys = buildReviewerKeys(doc.Reviews)
		b.bumpRevLocked()
	}
	return slices.Clone(b.doc.Reviews), nil
}

// ReviewerKeys returns a monotonic revision and read-only set of (machine, reviewer_session_id) pairs
// from the review book. A zero revision signals a transient read failure that callers must not cache.
func (s *Component) ReviewerKeys(ctx context.Context) (uint64, map[[2]string]bool) {
	if !s.host.StoreInstalled() {
		return 1, nil
	}
	b := &s.sessionReviews
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.loaded {
		st := s.host.Store()
		if st == nil {
			return 1, nil
		}
		var doc sessionReviewDocument
		if _, err := st.Setting(ctx, sessionReviewSetting, &doc); err != nil {
			return 0, buildReviewerKeys(b.doc.Reviews)
		}
		doc.Reviews = slices.Clone(doc.Reviews)
		b.doc, b.loaded = doc, true
		b.reviewerKeys = buildReviewerKeys(doc.Reviews)
		b.bumpRevLocked()
	} else if b.rev < 2 {
		b.reviewerKeys = buildReviewerKeys(b.doc.Reviews)
		b.bumpRevLocked()
	}
	return b.rev, b.reviewerKeys
}

// changeSessionReviews serializes local writers, uses acknowledged CAS on the real store, and updates memory only
// after the write succeeds. The in-memory test store uses its acknowledged PutSetting; production always has CAS.
func (s *Component) changeSessionReviews(ctx context.Context, change func(*sessionReviewDocument) error) error {
	if !s.host.StoreInstalled() {
		return ErrStore
	}
	b := &s.sessionReviews
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.loaded {
		st := s.host.Store()
		if st == nil {
			return ErrStore
		}
		var doc sessionReviewDocument
		if _, err := st.Setting(ctx, sessionReviewSetting, &doc); err != nil {
			return err
		}
		b.doc, b.loaded = doc, true
	}
	doc := cloneSessionReviewDocument(b.doc)
	if err := change(&doc); err != nil {
		return err
	}
	// Never evict live work. Keep only the newest terminal records when the history exceeds its bound.
	if len(doc.Reviews) > sessionReviewKeepDone*2 {
		kept, terminal := make([]Review, 0, len(doc.Reviews)), 0
		for i := len(doc.Reviews) - 1; i >= 0; i-- {
			e := doc.Reviews[i]
			active := e.State == Running || e.State == Pending
			if !active {
				terminal++
			}
			if active || terminal <= sessionReviewKeepDone {
				kept = append(kept, e)
			}
		}
		slices.Reverse(kept)
		doc.Reviews = kept
	}
	expected := doc.Revision
	doc.Revision++
	st := s.host.Store()
	if st == nil {
		return ErrStore
	}
	if cas, ok := st.(settingComparer); ok {
		saved, err := cas.CompareSetting(ctx, sessionReviewSetting, expected, doc)
		if err != nil {
			return err
		}
		if !saved {
			b.loaded = false
			b.reviewerKeys = nil
			b.bumpRevLocked()
			return errSessionReviewConflict
		}
	} else if err := st.PutSetting(ctx, sessionReviewSetting, doc); err != nil {
		return err
	}
	b.doc = doc
	b.reviewerKeys = buildReviewerKeys(doc.Reviews)
	b.bumpRevLocked()
	return nil
}

func sessionReviewByID(reviews []Review, id string) (Review, bool) {
	for _, e := range reviews {
		if e.ID == id {
			return e, true
		}
	}
	return Review{}, false
}

func sessionReviewRunningOn(reviews []Review, machine, sid string) (Review, bool) {
	for _, e := range reviews {
		if e.MachineID == machine && e.SessionID == sid && e.State == Running {
			return e, true
		}
	}
	return Review{}, false
}

func (s *Component) mutateSessionReview(ctx context.Context, id string, change func(*Review) error) error {
	return s.changeSessionReviews(ctx, func(doc *sessionReviewDocument) error {
		for i := range doc.Reviews {
			if doc.Reviews[i].ID == id {
				return change(&doc.Reviews[i])
			}
		}
		return errGone(id)
	})
}

// ---- explicit start and lightweight menu state ----

// Routes serves the session menu's review routes: the start, and the state the menu shows.
func (s *Component) Routes() {
	s.host.Handle("POST /api/v1/sessions/{mid}/{sid}/review", s.startSessionReview)
	s.host.Handle("GET /api/v1/sessions/{mid}/{sid}/review", s.sessionReviewState)
}

func (s *Component) startSessionReview(w http.ResponseWriter, r *http.Request) {
	if !requestrole.Full(r) {
		apierr.Write(w, http.StatusForbidden, errors.New("read-only role cannot start a review"))
		return
	}
	machine, ok := s.host.FleetMachine(r.PathValue("mid"))
	if !ok {
		apierr.Write(w, http.StatusNotFound, i18n.Err("devices-api.unknown_machine"))
		return
	}
	req, err := codereview.DecodeRequest(r)
	if err != nil {
		apierr.Write(w, http.StatusBadRequest, err)
		return
	}
	ctx := r.Context()
	lang := s.host.Models().RequestCtxLang(ctx)
	c, ok := s.host.Session(ctx, machine, r.PathValue("sid"))
	if !ok || c.Assistant {
		apierr.WriteCode(w, http.StatusNotFound, "no_session", codereview.Err(lang, "no_session"))
		return
	}
	if c.Starting || c.Status == proto.StatusWorking || c.Status == proto.StatusBlocked {
		apierr.WriteCode(w, http.StatusConflict, "session_busy", codereview.Err(lang, "session_busy"))
		return
	}
	cwd := cmp.Or(c.WorkspaceCwd, c.Cwd)
	if cwd == "" {
		apierr.WriteCode(w, http.StatusConflict, "no_change", codereview.Err(lang, "no_change_not_git"))
		return
	}
	reviewCode, err := s.host.Models().ResolveModel(ctx, models.PurposeReviewCode)
	if err != nil {
		reviewCode = assistantwire.ModelBinding{}
	}
	target := codereview.ResolveTarget(req, reviewCode, c.Launcher)
	now := time.Now().UTC()
	e := Review{
		ID: sessionReviewIDPrefix + randomHex(8), MachineID: machine, SessionID: c.SessionID,
		ReviewerID: codereview.NewUUID(), SessionTitle: textfmt.AgentLabel(c), Cwd: c.Cwd, ReviewCwd: cwd,
		Launcher: target.Launcher, Model: target.Model, Effort: target.Effort,
		Language: string(lang), StartedAt: now, State: Running,
	}
	if err := s.changeSessionReviews(ctx, func(doc *sessionReviewDocument) error {
		if _, running := sessionReviewRunningOn(doc.Reviews, machine, c.SessionID); running {
			return errSessionReviewRunning
		}
		doc.Reviews = append(doc.Reviews, e)
		return nil
	}); err != nil {
		if errors.Is(err, errSessionReviewRunning) {
			apierr.WriteCode(w, http.StatusConflict, "review_running", codereview.Err(lang, "review_running"))
		} else {
			apierr.Write(w, http.StatusServiceUnavailable, codereview.Err(lang, "store_failed"))
		}
		return
	}
	rev, scope, err := s.host.ReviewChange(ctx, machine, cwd)
	if err != nil {
		s.abortSessionReview(ctx, e, "no_diff")
		apierr.Call(w, err)
		return
	}
	if len(rev.Files) == 0 && !rev.Truncated {
		s.abortSessionReview(ctx, e, "no_change")
		apierr.WriteCode(w, http.StatusConflict, "no_change", codereview.Err(lang, "no_change"))
		return
	}
	var startAgent models.StartAgent
	writeStartErr := func(err error) {
		var re *rpc.Error
		if errors.As(err, &re) && re.Code == "readonly_unsupported" {
			reviewer := codereview.ReviewerDisplayName(target.Launcher, startAgent)
			apierr.WriteCode(w, http.StatusConflict, "read_only_unsupported", codereview.Err(lang, "read_only_unsupported", i18n.Args{"agent": reviewer}))
			return
		}
		apierr.WriteCode(w, http.StatusConflict, "not_supported", codereview.Err(lang, "start_failed", i18n.Args{"error": err.Error()}))
	}
	// Resolve and validate read-only support BEFORE creating a disposable worktree snapshot (zero snapshot leaks).
	rctx, rcancel := context.WithTimeout(ctx, sessionReviewStartWait)
	resolved, _, err := s.host.Models().ResolveLaunch(rctx, models.LaunchResolveReq{
		Draft: assistantwire.LaunchDraftInput{
			Machine: machine, Workdir: cwd, Launcher: target.Launcher, Model: target.Model, Effort: target.Effort,
			Capability: "readonly", ReadonlyWork: true,
		},
		DraftFn:            launchadapt.DraftFromSessionReview,
		Caller:             assistantwire.LaunchCallerInput{Ceiling: "readonly", ParentMachine: machine, ParentSession: c.SessionID, Outbound: "denied"},
		SkipModelDefaults:  true,
		KeepLegacyDefaults: true,
		OutAgent:           &startAgent,
	})
	rcancel()
	if err == nil {
		err = codereview.ValidateReadonlyReviewer(resolved, startAgent)
	}
	if err != nil {
		s.abortSessionReview(ctx, e, "start")
		writeStartErr(err)
		return
	}
	diff, omitted := codereview.RenderDiff(*rev)
	e.Scope = scope
	e.Launcher = cmp.Or(resolved.LegacyLauncher, e.Launcher)
	e.Model = cmp.Or(resolved.EffectiveModel(), e.Model)
	e.Effort = cmp.Or(resolved.Effort, e.Effort)

	coord, host := s.host.CodeReviewCoord(), s.host.CodeReviewHost()
	sfKey := codereview.BuildKey(wireids.MachineID(machine), cmp.Or(rev.Root, cwd), *rev, e.Launcher, e.Model, e.Effort, proto.ModePlan)
	fl, waiterID, isLeader := coord.Flights().Acquire(sfKey)
	coord.BindFlight(e.ID, fl, waiterID)
	if !isLeader {
		select {
		case <-fl.Started():
		case <-ctx.Done():
			coord.ReleaseOrClean(ctx, host, e.ID, machine, "", "")
			s.abortSessionReview(context.WithoutCancel(ctx), e, "cancelled")
			apierr.Write(w, http.StatusRequestTimeout, ctx.Err())
			return
		}
		info := fl.StartInfo()
		if info.FailureText != "" {
			coord.UnbindFlight(e.ID)
			s.abortSessionReview(ctx, e, "start")
			writeStartErr(errors.New(info.FailureText))
			return
		}
		e.ReviewerID, e.Worktree = string(info.ReviewerSessionID), info.Worktree
		e.Launcher, e.Model, e.Effort = cmp.Or(info.Launcher, e.Launcher), cmp.Or(info.Model, e.Model), cmp.Or(info.Effort, e.Effort)
		if err := s.mutateSessionReview(ctx, e.ID, func(v *Review) error {
			if v.State != Running {
				return errGone(v.ID)
			}
			v.ReviewerID, v.Worktree, v.Scope, v.Launcher, v.Model, v.Effort = e.ReviewerID, e.Worktree, e.Scope, e.Launcher, e.Model, e.Effort
			return nil
		}); err != nil {
			coord.ReleaseOrClean(ctx, host, e.ID, machine, e.ReviewerID, e.Worktree)
			s.abortSessionReview(ctx, e, "store")
			apierr.Write(w, http.StatusServiceUnavailable, codereview.Err(lang, "store_failed"))
			return
		}
		go s.followSessionReviewFlight(e, fl)
		s.host.PublishSoon()
		apierr.WriteJSON(w, assistantwire.SessionReviewStartResponse{
			Running: true, ReviewerSessionID: wireids.SessionID(e.ReviewerID), StartedAt: now.Format(time.RFC3339),
		})
		return
	}
	published := false
	failFlight := func(wt, why string) {
		published = true
		info, clean := coord.Flights().PublishStart(fl, assistantwire.CodeReviewStartInfo{
			MachineID: wireids.MachineID(machine), Worktree: wt, FailureText: why,
			Outcome: assistantwire.AutoReviewOutcomeFailed, CloseAction: assistantwire.CodeReviewCloseSessionStop,
		})
		if clean {
			coord.CleanResources(ctx, host, fl, info)
		}
		coord.UnbindFlight(e.ID)
	}
	defer func() {
		if !published {
			failFlight(e.Worktree, "review start aborted")
		}
	}()

	ask := codereview.SessionReviewAsks(ctx, host, machine, c.SessionID)
	var snap proto.WorktreeSnapshot
	qctx, cancel := context.WithTimeout(ctx, sessionReviewStartWait)
	err = s.host.Call(qctx, machine, "worktree.snapshot", map[string]any{"cwd": cwd, "name_hint": c.Title}, &snap)
	cancel()
	if err != nil || snap.Path == "" {
		failFlight("", errText(err))
		s.abortSessionReview(ctx, e, "snapshot")
		if err != nil {
			apierr.Call(w, err)
		} else {
			apierr.WriteCode(w, http.StatusConflict, "not_supported", codereview.Err(lang, "not_supported"))
		}
		return
	}
	e.Worktree = snap.Path
	if info, clean := coord.Flights().SetWorktree(fl, wireids.MachineID(machine), snap.Path, assistantwire.CodeReviewCloseSessionStop); clean {
		coord.CleanResources(ctx, host, fl, info)
	}
	if err := s.mutateSessionReview(ctx, e.ID, func(v *Review) error {
		if v.State != Running {
			return errGone(v.ID)
		}
		v.Worktree, v.Scope, v.Launcher, v.Model, v.Effort = e.Worktree, e.Scope, e.Launcher, e.Model, e.Effort
		return nil
	}); err != nil {
		failFlight(snap.Path, err.Error())
		s.abortSessionReview(ctx, e, "store")
		apierr.Write(w, http.StatusServiceUnavailable, codereview.Err(lang, "store_failed"))
		return
	}
	resolved.Workdir = snap.Path
	prompt := prompts.RenderAgentReview(prompts.AgentReview{
		Language: answerlang.Of(string(lang)), Title: c.Title,
		Ask: ask, Scope: scope, Diff: diff, Omitted: omitted, DiffHealth: codereview.PromptDiffHealth(*rev, omitted),
	})
	params := map[string]any{
		"cwd": snap.Path, "permission_mode": "plan", "prompt": prompt,
		"tab_name": "review-" + textfmt.Short(c.SessionID), "async": true, "session_id": e.ReviewerID,
	}
	sctx, cancel := context.WithTimeout(ctx, sessionReviewStartWait)
	started, err := s.host.StartResolved(sctx, resolved, params, machine, c.SessionID)
	cancel()
	if err == nil && (started.SessionID == "" || started.StartError != "") {
		err = errors.New(cmp.Or(started.StartError, "no session"))
	}
	if err != nil {
		failFlight(snap.Path, err.Error())
		s.abortSessionReview(ctx, e, "start")
		writeStartErr(err)
		return
	}
	e.ReviewerID = started.SessionID // a node that assigned its own id is correlated by this acknowledged answer
	actualModel := cmp.Or(codereview.CleanModelID(started.Model), codereview.CleanModelID(e.Model))
	published = true
	if info, clean := coord.Flights().PublishStart(fl, assistantwire.CodeReviewStartInfo{
		MachineID: wireids.MachineID(machine), ReviewerSessionID: wireids.SessionID(e.ReviewerID), Worktree: snap.Path,
		Launcher: e.Launcher, Model: actualModel, Effort: e.Effort, CloseAction: assistantwire.CodeReviewCloseSessionStop,
	}); clean {
		coord.CleanResources(ctx, host, fl, info)
	}
	if err := s.mutateSessionReview(ctx, e.ID, func(v *Review) error {
		if v.State != Running {
			return errGone(v.ID)
		}
		v.ReviewerID = e.ReviewerID
		v.Model = cmp.Or(actualModel, v.Model)
		return nil
	}); err != nil {
		coord.ReleaseOrClean(ctx, host, e.ID, machine, e.ReviewerID, e.Worktree)
		s.abortSessionReview(ctx, e, "store")
		apierr.Write(w, http.StatusServiceUnavailable, codereview.Err(lang, "store_failed"))
		return
	}
	s.host.PublishSoon()
	apierr.WriteJSON(w, assistantwire.SessionReviewStartResponse{
		Running:           true,
		ReviewerSessionID: wireids.SessionID(e.ReviewerID),
		StartedAt:         now.Format(time.RFC3339),
	})
}

func (s *Component) sessionReviewOptions(ctx context.Context, machine string) []assistantwire.SessionReviewOption {
	lctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	launchers, err := s.host.Models().PickerLaunchers(lctx, machine)
	if err != nil {
		return nil
	}
	return codereview.ListReadonlyReviewers(launchers, s.host.Models().StoredLaunchers(ctx), s.host.Models().HiddenLaunchers(ctx), func(l models.StoredLauncher) bool {
		return s.host.Models().UsableOn(lctx, l, machine)
	})
}

func (s *Component) sessionReviewState(w http.ResponseWriter, r *http.Request) {
	machine, ok := s.host.FleetMachine(r.PathValue("mid"))
	if !ok {
		apierr.Write(w, http.StatusNotFound, i18n.Err("devices-api.unknown_machine"))
		return
	}
	ctx := r.Context()
	lang := s.host.Models().RequestCtxLang(ctx)
	c, ok := s.host.Session(ctx, machine, r.PathValue("sid"))
	if !ok || c.Assistant {
		apierr.WriteCode(w, http.StatusNotFound, "no_session", codereview.Err(lang, "no_session"))
		return
	}
	reviews, err := s.Records(ctx)
	if err != nil {
		apierr.Write(w, http.StatusServiceUnavailable, codereview.Err(lang, "store_failed"))
		return
	}
	reviewCode, err := s.host.Models().ResolveModel(ctx, models.PurposeReviewCode)
	if err != nil {
		reviewCode = assistantwire.ModelBinding{}
	}
	def := codereview.ResolveTarget(assistantwire.SessionReviewRequest{}, reviewCode, c.Launcher)
	out := assistantwire.SessionReviewStateResponse{
		HasChanges:      true,
		DefaultLauncher: def.Launcher,
		DefaultModel:    def.Model,
		DefaultEffort:   def.Effort,
	}
	if running, ok := sessionReviewRunningOn(reviews, machine, c.SessionID); ok {
		out.Running, out.StartedAt = true, running.StartedAt.Format(time.RFC3339)
		apierr.WriteJSON(w, out)
		return
	}
	out.Reviewers = s.sessionReviewOptions(ctx, machine)
	if c.Starting || c.Status == proto.StatusWorking || c.Status == proto.StatusBlocked {
		apierr.WriteJSON(w, out)
		return
	}
	if err := codereview.FillSessionReviewState(&out, cmp.Or(c.WorkspaceCwd, c.Cwd), func(dir string) (*proto.GitReview, string, error) { return s.host.ReviewChange(ctx, machine, dir) }); err != nil {
		apierr.Call(w, err)
		return
	}
	apierr.WriteJSON(w, out)
}

func (s *Component) abortSessionReview(ctx context.Context, e Review, why string) {
	now := time.Now().UTC()
	_ = s.mutateSessionReview(ctx, e.ID, func(v *Review) error {
		if v.State == Running {
			v.State, v.Error, v.EndedAt = sessionReviewFailed, why, &now
		}
		return nil
	})
	e.State = sessionReviewFailed
	s.host.PublishSoon()
	s.cleanSessionReview(ctx, e)
}

func (s *Component) cleanSessionReview(ctx context.Context, e Review) {
	if e.State == Running || e.CleanedAt != nil {
		return
	}
	if s.host.CodeReviewCoord().CleanEnded(ctx, s.host.CodeReviewHost(), e.ID, e.MachineID, e.ReviewerID, e.Worktree, assistantwire.CodeReviewCloseSessionStop, "") {
		now := time.Now().UTC()
		_ = s.mutateSessionReview(context.Background(), e.ID, func(v *Review) error {
			v.CleanedAt = &now
			return nil
		})
	}
}
