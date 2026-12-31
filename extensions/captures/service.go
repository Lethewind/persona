package main

import (
	"context"
	"errors"
	"strings"
	"time"
)

const (
	defaultSortPoll = time.Minute
	sortBatchMost   = 8
)

// Classifier is the asynchronous classification seam (modelClassifier in production). No model call is made during
// Create and no conversation is started. An error wrapping errClassifierUnavailable is not a failed try.
type Classifier interface {
	Classify(ctx context.Context, capture Capture) (Classification, error)
}

// CaptureTargets optionally checks a space hint against the tracks that accept captures. The manager composition
// wires it when the track directory is available. Without it, a hint is preserved but never filed automatically;
// this staging package has no track dependency.
type CaptureTargets interface {
	AcceptsCapture(ctx context.Context, slug string) (bool, error)
}

// SpaceDefaultCategories is the trusted source of a space's default information categories. The Manager composes it
// from the verified track configuration; the extension never derives defaults from the untrusted hint itself.
type SpaceDefaultCategories interface {
	// DefaultCategories returns the verified defaults and known=false when the space configuration is unavailable
	// or unknown. known=true with an empty slice means the space deliberately has no defaults.
	DefaultCategories(ctx context.Context, slug string) (categories []string, known bool, err error)
}

// Service owns the capture inbox application logic. It has no conversation, navigation, database or HTTP dependency.
type Service struct {
	scope      Scope
	store      RecordStore
	classifier Classifier
	filer      Filer
	notifier   SortedNotifier
	targets    CaptureTargets
	spaceCats  SpaceDefaultCategories
	now        func() time.Time
	newID      func() (CaptureID, error)
	poll       time.Duration
	wake       chan struct{}
}

// Option customizes the clock, IDs or classifier in tests and the future manager adapter.
type Option func(*Service)

// WithClock replaces the wall clock.
func WithClock(now func() time.Time) Option {
	return func(s *Service) {
		if now != nil {
			s.now = now
		}
	}
}

// WithCaptureIDs replaces the random capture-ID generator.
func WithCaptureIDs(newID func() (CaptureID, error)) Option {
	return func(s *Service) {
		if newID != nil {
			s.newID = newID
		}
	}
}

// WithClassifier installs the asynchronous classifier used by Run or ClassifyPending.
func WithClassifier(classifier Classifier) Option {
	return func(s *Service) { s.classifier = classifier }
}

// WithFiler files each sorted capture, those that were sorted before it was available included.
func WithFiler(filer Filer) Option {
	return func(s *Service) { s.filer = filer }
}

// WithNotifier tells the owner about each capture sorted from now on.
func WithNotifier(notifier SortedNotifier) Option {
	return func(s *Service) { s.notifier = notifier }
}

// WithCaptureTargets installs the optional trusted track-directory check for space hints.
func WithCaptureTargets(targets CaptureTargets) Option {
	return func(s *Service) { s.targets = targets }
}

// WithSpaceDefaultCategories installs the trusted source of space default categories.
func WithSpaceDefaultCategories(categories SpaceDefaultCategories) Option {
	return func(s *Service) {
		if categories != nil {
			s.spaceCats = categories
		}
	}
}

// WithPollInterval changes the idle recovery poll. Tests use a short interval; production keeps the default minute.
func WithPollInterval(interval time.Duration) Option {
	return func(s *Service) {
		if interval > 0 {
			s.poll = interval
		}
	}
}

// NewService builds one scoped inbox. A nil store is allowed so the staged program can render an honest unavailable
// state; Create and reads then return ErrStoreUnavailable and never fall back to process-local durability.
func NewService(scope Scope, store RecordStore, options ...Option) (*Service, error) {
	if err := scope.validate(); err != nil {
		return nil, err
	}
	s := &Service{
		scope: scope,
		store: store,
		now:   time.Now,
		newID: newCaptureID,
		poll:  defaultSortPoll,
		wake:  make(chan struct{}, 1),
	}
	for _, option := range options {
		option(s)
	}
	return s, nil
}

// Available reports whether a durable store is wired.
func (s *Service) Available() bool { return s != nil && s.store != nil }

// Create durably accepts one capture before any classification work is signalled. A duplicate operation ID returns
// the existing row and does not enqueue another classification or create another capture. Store errors return no
// receipt, even when the outcome of a previous commit is unknown; the client should retry with the same operation ID.
func (s *Service) Create(ctx context.Context, in CreateInput) (Receipt, error) {
	if !s.Available() {
		return Receipt{}, ErrStoreUnavailable
	}
	if err := ctx.Err(); err != nil {
		return Receipt{}, err
	}
	normalized, err := normalizeCreate(in)
	if err != nil {
		return Receipt{}, err
	}
	if normalized.SpaceHint != "" && s.targets != nil {
		accepted, err := s.targets.AcceptsCapture(ctx, normalized.SpaceHint)
		if err != nil {
			return Receipt{}, err
		}
		if !accepted {
			return Receipt{}, invalidCapture("space_hint")
		}
	}
	id, err := s.newID()
	if err != nil {
		return Receipt{}, err
	}
	now := s.now().UTC()
	candidate := Capture{
		ID:                id,
		ClientOperationID: normalized.OperationID,
		CreatedAt:         now,
		UpdatedAt:         now,
		Source:            normalized.Source,
		Kind:              normalized.Kind,
		Text:              normalized.Text,
		URL:               normalized.URL,
		SpaceHint:         normalized.SpaceHint,
		Status:            StatusNew,
	}
	stored, created, err := s.store.Insert(ctx, s.scope, candidate)
	if err != nil {
		return Receipt{}, err
	}
	if created {
		s.Kick()
	}
	return Receipt{ID: stored.ID, Status: stored.Status, Duplicate: !created}, nil
}

// Operation returns one committed capture by its client operation id for the trusted scope.
func (s *Service) Operation(ctx context.Context, operation OperationID) (Capture, bool, error) {
	if !s.Available() {
		return Capture{}, false, ErrStoreUnavailable
	}
	if err := ctx.Err(); err != nil {
		return Capture{}, false, err
	}
	if !clientOperationIDPattern.MatchString(string(operation)) {
		return Capture{}, false, invalidCapture("client_operation_id")
	}
	return s.store.GetByOperation(ctx, s.scope, operation)
}

// Kick wakes the classification loop without waiting for it. It is safe to call after a commit and never blocks the
// acknowledgement path.
func (s *Service) Kick() {
	if s == nil || s.wake == nil {
		return
	}
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// Run classifies pending rows, files them and sends their notices until ctx ends. Filing comes before the notices, so a
// capture's one notice can say where it went. Create never calls Classify directly, so a slow
// model or unavailable classifier cannot delay the durable receipt.
func (s *Service) Run(ctx context.Context) {
	if !s.Available() || s.classifier == nil && s.filer == nil && s.notifier == nil {
		return
	}
	ticker := time.NewTicker(s.poll)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.wake:
		case <-ticker.C:
		}
		for {
			batch, err := s.ClassifyPending(ctx, sortBatchMost)
			if err != nil || batch.Taken == 0 || batch.Failed > 0 || batch.Classified == 0 || ctx.Err() != nil {
				// A failed row stays new below the attempt cap. Stop the immediate drain after any failure so the
				// next recovery poll (or a later explicit wake) retries it instead of burning all attempts in a
				// tight loop. No successful state change also means there is nothing to drain immediately.
				break
			}
		}
		if ctx.Err() != nil {
			return
		}
		for {
			filed, err := s.FilePending(ctx, sortBatchMost)
			if err != nil || filed < sortBatchMost || ctx.Err() != nil {
				break // a capture that was not filed waits for the next poll
			}
		}
		if ctx.Err() != nil {
			return
		}
		for {
			sent, err := s.DeliverNotices(ctx, sortBatchMost)
			if err != nil || sent < sortBatchMost || ctx.Err() != nil {
				break // a notice that failed waits for the next poll
			}
		}
	}
}

// ClassificationBatch describes one worker round. Taken counts rows claimed from the pending queue, Classified
// counts successful durable transitions, and Failed counts classifier errors recorded for a later retry.
type ClassificationBatch struct {
	Taken      int
	Classified int
	Failed     int
}

// ClassifyPending runs at most limit pending rows. It is separate from Create so a worker, test or future scheduler
// can own execution without changing the acknowledgement contract.
func (s *Service) ClassifyPending(ctx context.Context, limit int) (ClassificationBatch, error) {
	if !s.Available() || s.classifier == nil || limit <= 0 {
		return ClassificationBatch{}, nil
	}
	if err := ctx.Err(); err != nil {
		return ClassificationBatch{}, err
	}
	if limit > sortBatchMost {
		limit = sortBatchMost
	}
	rows, err := s.store.Pending(ctx, s.scope, limit)
	if err != nil {
		return ClassificationBatch{}, err
	}
	batch := ClassificationBatch{Taken: len(rows)}
	for _, row := range rows {
		if ctx.Err() != nil {
			return batch, ctx.Err()
		}
		result, classifyErr := s.classifier.Classify(ctx, row)
		if ctx.Err() != nil {
			return batch, ctx.Err()
		}
		if classifyErr != nil {
			if errors.Is(classifyErr, errClassifierUnavailable) {
				return batch, nil // the rest would meet the same model
			}
			if err := s.store.FailClassification(ctx, s.scope, row.ID, s.now().UTC()); err != nil {
				return batch, err
			}
			batch.Failed++
			continue
		}
		result.Categories = normalizeCategories(result.Categories)
		result.Title = clipRunes(oneLine(result.Title), 200)
		if err := s.applySpaceDefaults(ctx, row, &result); err != nil {
			return batch, err
		}
		changed, err := s.store.SaveClassification(ctx, s.scope, row.ID, result, s.notifier != nil, s.now().UTC())
		if err != nil {
			return batch, err
		}
		if changed {
			batch.Classified++
		}
	}
	return batch, nil
}

// FilePending files at most limit sorted captures and answers how many were filed. The document is written before the
// capture's status changes, so a filed capture always has one. A failed try is counted and repeated on a later round, up to
// maxFileAttempts; the capture then stays in the list.
func (s *Service) FilePending(ctx context.Context, limit int) (int, error) {
	if !s.Available() || s.filer == nil || limit <= 0 {
		return 0, nil
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	rows, err := s.store.PendingFilings(ctx, s.scope, limit)
	if err != nil {
		return 0, err
	}
	filed := 0
	for _, row := range rows {
		if ctx.Err() != nil {
			return filed, ctx.Err()
		}
		ref, fileErr := s.filer.File(ctx, row)
		if ctx.Err() != nil {
			return filed, ctx.Err()
		}
		if errors.Is(fileErr, errFilerUnavailable) {
			return filed, nil // the rest would meet the same knowledge base
		}
		var to *FiledTo
		if fileErr == nil {
			to = &FiledTo{Ref: ref}
		}
		if err := s.store.SettleFiling(ctx, s.scope, row.ID, to, s.now().UTC()); err != nil {
			return filed, err
		}
		if to != nil {
			filed++
		}
	}
	return filed, nil
}

// DeliverNotices sends at most limit waiting notices and answers how many were accepted. A failed one is kept and tried
// again on a later round, up to maxNoticeAttempts.
func (s *Service) DeliverNotices(ctx context.Context, limit int) (int, error) {
	if !s.Available() || s.notifier == nil || limit <= 0 {
		return 0, nil
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	rows, err := s.store.PendingNotices(ctx, s.scope, limit)
	if err != nil {
		return 0, err
	}
	sent := 0
	for _, row := range rows {
		if ctx.Err() != nil {
			return sent, ctx.Err()
		}
		notifyErr := s.notifier.NotifySorted(ctx, row)
		if ctx.Err() != nil {
			return sent, ctx.Err()
		}
		if errors.Is(notifyErr, errNoticeUnavailable) {
			return sent, nil
		}
		if err := s.store.SettleNotice(ctx, s.scope, row.ID, notifyErr == nil); err != nil {
			return sent, err
		}
		if notifyErr == nil {
			sent++
		}
	}
	return sent, nil
}

// Only confirmed defaults (or no hint) can establish that an empty category list is safe.
// The store resolves any remaining live categories after applying the owner's removals.
func (s *Service) applySpaceDefaults(ctx context.Context, row Capture, result *Classification) error {
	result.Tagged = row.SpaceHint == ""
	if row.SpaceHint == "" || s.spaceCats == nil {
		return nil
	}
	defaults, known, err := s.spaceCats.DefaultCategories(ctx, row.SpaceHint)
	if err != nil || !known {
		return err
	}
	result.Tagged = true
	merged := make([]Category, 0, len(result.Categories)+len(defaults))
	merged = append(merged, result.Categories...)
	for _, name := range defaults {
		merged = append(merged, Category{Name: name})
	}
	result.Categories = normalizeCategories(merged)
	return nil
}

func normalizeCategories(input []Category) []Category {
	seen := make(map[string]struct{}, len(input))
	out := make([]Category, 0, len(input))
	for _, category := range input {
		name := strings.TrimSpace(category.Name)
		if name == "" || len(out) >= 32 || len([]rune(name)) > 64 {
			continue
		}
		key := strings.ToLower(name)
		if _, exists := seen[key]; exists {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, Category{Name: name})
	}
	return out
}

// ActiveEntry is one safe row in the active list. Sensitive rows never become entries; they only increase counts.
type ActiveEntry struct {
	ID     CaptureID
	Title  string
	Track  string
	Status Status
}

// ActiveList is one bounded, internally consistent read of the active inbox. Waiting equals New+Sorted+Failed and
// also Sensitive+Safe. Counts describe the returned window when More is true. Attention is the badge count: only
// New+Failed, never Waiting (sorted rows must not light the needs-attention badge).
type ActiveList struct {
	Waiting     int
	Attention   int
	New         int
	Sorted      int
	Failed      int
	Untagged    int
	Categorized int
	Sensitive   int
	Safe        int
	Entries     []ActiveEntry
	More        bool
}

// Active reads the newest active rows once and derives every count from that same page. It does not issue a second
// count query, so the card and list cannot disagree because of concurrent classification between two reads.
func (s *Service) Active(ctx context.Context) (ActiveList, error) {
	if !s.Available() {
		return ActiveList{}, ErrStoreUnavailable
	}
	if err := ctx.Err(); err != nil {
		return ActiveList{}, err
	}
	rows, err := s.store.List(ctx, s.scope, Filter{Statuses: ActiveStatuses(), Limit: activeListMost + 1})
	if err != nil {
		return ActiveList{}, err
	}
	out := ActiveList{More: len(rows) > activeListMost}
	if out.More {
		rows = rows[:activeListMost]
	}
	out.Entries = make([]ActiveEntry, 0, len(rows))
	for _, row := range rows {
		switch row.Status {
		case StatusNew:
			out.New++
		case StatusSorted:
			out.Sorted++
		case StatusFailed:
			out.Failed++
		}
		switch {
		case row.Untagged():
			out.Untagged++
			out.Sensitive++
		case len(row.VisibleCategories()) > 0:
			out.Categorized++
			out.Sensitive++
		default:
			if title, ok := row.SafeTitle(); ok {
				out.Safe++
				track, _ := row.SafeTrack()
				out.Entries = append(out.Entries, ActiveEntry{ID: row.ID, Title: title, Track: track, Status: row.Status})
			} else {
				// Keep Active consistent with Brief: a tagged row with no nameable text/title is counted as sensitive.
				out.Sensitive++
			}
		}
	}
	out.Waiting = out.New + out.Sorted + out.Failed
	out.Attention = out.New + out.Failed
	return out, nil
}

// History returns one owner-only page across every status, newest first. The cursor is opaque and comes from a
// previous page; an empty cursor starts at the newest row.
func (s *Service) History(ctx context.Context, cursor HistoryCursor, limit int) (HistoryPage, error) {
	if !s.Available() {
		return HistoryPage{}, ErrStoreUnavailable
	}
	if err := ctx.Err(); err != nil {
		return HistoryPage{}, err
	}
	if limit <= 0 {
		limit = HistoryPageSize
	}
	return s.store.HistoryPage(ctx, s.scope, cursor, limit)
}

// Capture returns one owner-visible capture for the detail page. The extension page is owner-only; the shared
// brief and card projections keep using the sensitivity rules instead.
func (s *Service) Capture(ctx context.Context, id CaptureID) (Capture, error) {
	if !s.Available() {
		return Capture{}, ErrStoreUnavailable
	}
	if err := ctx.Err(); err != nil {
		return Capture{}, err
	}
	stored, found, err := s.store.Get(ctx, s.scope, id)
	if err != nil {
		return Capture{}, err
	}
	if !found {
		return Capture{}, ErrCaptureNotFound
	}
	return stored, nil
}

// BriefEntry names only a non-sensitive filed capture.
type BriefEntry struct {
	Title string
	Track string
}

// Brief is the privacy-safe briefing projection. Waiting contributes only a count. Among filed captures in the window,
// sensitive rows contribute only to Sensitive; at most briefRowsMost safe rows carry a title and track.
type Brief struct {
	Waiting   int
	Entries   []BriefEntry
	More      int
	Sensitive int
}

// Brief builds the same waiting and filed projections as the current Core read plane, without reading categories
// separately: classification tags are stored with the record and interpreted by Capture.Sensitive.
func (s *Service) Brief(ctx context.Context, since time.Time) (Brief, error) {
	if !s.Available() {
		return Brief{}, ErrStoreUnavailable
	}
	if err := ctx.Err(); err != nil {
		return Brief{}, err
	}
	waiting, err := s.store.List(ctx, s.scope, Filter{Statuses: []Status{StatusNew, StatusSorted, StatusFailed}, Limit: activeListMost + 1})
	if err != nil {
		return Brief{}, err
	}
	out := Brief{}
	out.Waiting = min(len(waiting), activeListMost)

	filed, err := s.store.List(ctx, s.scope, Filter{Statuses: []Status{StatusFiled}, UpdatedSince: since, Limit: activeListMost})
	if err != nil {
		return Brief{}, err
	}
	for _, row := range filed {
		if row.Sensitive() {
			out.Sensitive++
			continue
		}
		title, ok := row.SafeTitle()
		if !ok {
			// A tagged row with no title/text cannot be named. Count it as sensitive rather than emitting a blank
			// line; this also keeps malformed fixtures from leaking an empty but identifiable entry.
			out.Sensitive++
			continue
		}
		if len(out.Entries) >= briefRowsMost {
			out.More++
			continue
		}
		track, _ := row.SafeTrack()
		out.Entries = append(out.Entries, BriefEntry{Title: title, Track: track})
	}
	return out, nil
}
