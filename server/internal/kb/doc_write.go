package kb

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/kbwire"
)

type (
	DocID          = kbwire.DocID
	DocWriter      = kbwire.DocWriter
	DocWrite       = kbwire.DocWrite
	DocWriteResult = kbwire.DocWriteResult
)

var (
	ErrNotDocWriter = kbwire.ErrNotDocWriter
	ErrDocConflict  = kbwire.ErrDocConflict
	ErrBadDoc       = kbwire.ErrBadDoc
)

func badDoc(format string, args ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{ErrBadDoc}, args...)...)
}

// PutExtensionDoc creates or updates a controlled document owned by extension (its storage key).
func (e *Engine) PutExtensionDoc(w DocWrite, extension string, now time.Time) (DocWriteResult, error) {
	if strings.TrimSpace(extension) == "" {
		return DocWriteResult{}, badDoc("extension is required")
	}
	return e.PutDoc(w, ExtensionWriter(extension), extension, now)
}

// PutUserDoc creates or updates a controlled document owned by the user (full-access HTTP / CLI callers).
func (e *Engine) PutUserDoc(w DocWrite, now time.Time) (DocWriteResult, error) {
	return e.PutDoc(w, UserWriter, UserWriter, now)
}

// PutDoc creates or updates a controlled document under docs/<id>.json with strict ID validation, ownership checks,
// optional optimistic concurrency (ExpectedRevision), idempotent content hashing, atomic persistence and immediate
// search/index visibility.
func (e *Engine) PutDoc(w DocWrite, writer, source string, now time.Time) (DocWriteResult, error) {
	if e.Store.ReadOnly() {
		return DocWriteResult{}, ErrReadOnly
	}
	if strings.TrimSpace(writer) == "" {
		return DocWriteResult{}, badDoc("writer is required")
	}
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	norm, err := e.checkDocWrite(w)
	if err != nil {
		return DocWriteResult{}, err
	}
	id := string(norm.ID)
	sum, err := docWriteSum(norm)
	if err != nil {
		return DocWriteResult{}, err
	}
	bodySum := sha256.Sum256([]byte(norm.Body))
	bodyHash := hex.EncodeToString(bodySum[:])

	st := e.Store
	st.docMu.Lock()
	defer st.docMu.Unlock()

	it, exists := st.Item(KindDoc, id)
	if exists && (it.Writer == nil || it.Writer.By != writer) {
		return DocWriteResult{ID: norm.ID}, ErrNotDocWriter
	}
	if w.ExpectedRevision != nil {
		expected := *w.ExpectedRevision
		if (!exists && expected != 0) || (exists && it.Revision != expected) {
			return DocWriteResult{ID: norm.ID, Revision: revisionOf(it)}, ErrDocConflict
		}
	}
	if exists && it.Writer.Sum == sum {
		return DocWriteResult{
			ID:         norm.ID,
			Revision:   it.Revision,
			Unchanged:  true,
			Sensitive:  it.Sensitive,
			Category:   it.Category,
			ModifiedAt: it.ModifiedAt,
		}, nil
	}
	if !exists {
		it = &Item{Kind: KindDoc, ID: id, Seen: now}
	}
	restrict := exists && norm.Sensitive && (!it.Sensitive || it.Category != norm.Category)
	it.Source = source
	it.Title = norm.Title
	it.Summary = norm.Summary
	it.Note = oneLine(norm.Summary)
	it.Content = norm.Body
	it.BodyFetchedAt, it.BodySourceUpdatedAt = now, now
	it.BodyState, it.BodyBytes = "", len(norm.Body)
	it.normalizeBody()
	it.BodyHash = bodyHash
	it.Category = norm.Category
	it.Sensitive = norm.Sensitive
	it.Tags = norm.Tags
	if !norm.At.IsZero() {
		it.At = norm.At
	} else if it.At.IsZero() {
		it.At = now
	}
	if it.Seen.IsZero() {
		it.Seen = now
	}
	it.ModifiedAt = now
	it.Revision++
	it.Writer = &DocWriter{By: writer, Sum: sum, At: now}
	// Mark tagged and locked so background LLM TagItems neither leaks sensitive summaries to a model nor overwrites tags.
	it.Locked = true
	it.TaggedAt = now

	var linked []string
	for _, slug := range norm.Projects {
		if !slices.Contains(it.Excluded["projects"], slug) {
			linked = append(linked, slug)
		}
	}
	it.Projects = addUnique(it.Projects, linked...)

	if err := st.putEntity(KindDoc, id, it, &it.Tagging, true); err != nil {
		return DocWriteResult{ID: norm.ID}, err
	}
	// Changed files are read directly until the incremental index catches up.
	// A tighter visibility policy must also discard the prior physical entry.
	if restrict {
		st.SearchIndexPurge()
	}
	for _, slug := range linked {
		if p, ok := st.Project(slug); ok && !slices.Contains(p.Items, KindDoc+"/"+id) {
			p.Items = addUnique(p.Items, KindDoc+"/"+id)
			if err := st.putEntity(KindProject, p.Slug, p, &p.Tagging, false); err != nil {
				return DocWriteResult{ID: norm.ID}, err
			}
		}
	}
	e.index(KindDoc, id, it.Title, it.Tagging, it.Note, it.At)
	return DocWriteResult{
		ID:         norm.ID,
		Revision:   it.Revision,
		Created:    !exists,
		Sensitive:  it.Sensitive,
		Category:   it.Category,
		ModifiedAt: it.ModifiedAt,
	}, nil
}

func revisionOf(it *Item) int64 {
	if it == nil {
		return 0
	}
	return it.Revision
}

type normalizedDocWrite struct {
	ID        DocID     `json:"id"`
	Title     string    `json:"title"`
	Summary   string    `json:"summary,omitempty"`
	Body      string    `json:"body"`
	Category  string    `json:"category,omitempty"`
	Tags      []string  `json:"tags,omitempty"`
	Sensitive bool      `json:"sensitive,omitempty"`
	At        time.Time `json:"at,omitzero"`
	Projects  []string  `json:"projects,omitempty"`
}

func (e *Engine) checkDocWrite(w DocWrite) (normalizedDocWrite, error) {
	id := string(w.ID)
	if !kbwire.ValidDocID(id) || SafeID(id) != id || filepath.Base(id) != id {
		return normalizedDocWrite{}, badDoc("id must be 1-%d ASCII [a-zA-Z0-9._-] starting and ending with alphanumeric, without '..'", kbwire.DocWriteMaxIDBytes)
	}
	rawTitle := strings.TrimSpace(w.Title)
	if rawTitle == "" {
		return normalizedDocWrite{}, badDoc("title is required")
	}
	if utf8.RuneCountInString(rawTitle) > kbwire.DocWriteMaxTitleRunes {
		return normalizedDocWrite{}, badDoc("title must be at most %d characters", kbwire.DocWriteMaxTitleRunes)
	}
	title := oneLine(rawTitle)
	summary := strings.TrimSpace(w.Summary)
	if utf8.RuneCountInString(summary) > kbwire.DocWriteMaxSummaryRunes {
		return normalizedDocWrite{}, badDoc("summary must be at most %d characters", kbwire.DocWriteMaxSummaryRunes)
	}
	body := strings.TrimSpace(w.Body)
	if body == "" {
		return normalizedDocWrite{}, badDoc("body is required")
	}
	if len(body) > kbwire.DocWriteMaxBodyBytes {
		return normalizedDocWrite{}, badDoc("body must be at most %d bytes", kbwire.DocWriteMaxBodyBytes)
	}
	category, ok := kbwire.NormalizeCategory(w.Category)
	if !ok {
		return normalizedDocWrite{}, badDoc("category must be a lowercase slug of at most %d characters", kbwire.DocWriteMaxCategoryLen)
	}
	if len(w.Tags) > kbwire.DocWriteMaxTags {
		return normalizedDocWrite{}, badDoc("at most %d tags", kbwire.DocWriteMaxTags)
	}
	var tags []string
	for _, raw := range w.Tags {
		tag := strings.TrimSpace(raw)
		if tag == "" {
			continue
		}
		if utf8.RuneCountInString(tag) > kbwire.DocWriteMaxTagRunes {
			return normalizedDocWrite{}, badDoc("each tag must be at most %d characters", kbwire.DocWriteMaxTagRunes)
		}
		tags = append(tags, tag)
	}
	tags = slices.Compact(slices.Sorted(slices.Values(tags)))
	if len(w.Projects) > kbwire.DocWriteMaxProjects {
		return normalizedDocWrite{}, badDoc("at most %d projects", kbwire.DocWriteMaxProjects)
	}
	var projects []string
	for _, slug := range w.Projects {
		p, found := e.Store.Project(slug)
		if !found {
			if p = e.FindProject(slug); p == nil {
				return normalizedDocWrite{}, badDoc("no project %q", slug)
			}
		}
		projects = append(projects, p.Slug)
	}
	projects = slices.Compact(slices.Sorted(slices.Values(projects)))
	if w.ExpectedRevision != nil && *w.ExpectedRevision < 0 {
		return normalizedDocWrite{}, badDoc("expected_revision must be nonnegative")
	}
	var at time.Time
	if !w.At.IsZero() {
		at = w.At.UTC()
	}
	sensitive := w.Sensitive || kbwire.IsSensitiveCategory(category)
	return normalizedDocWrite{
		ID:        DocID(id),
		Title:     title,
		Summary:   summary,
		Body:      body,
		Category:  category,
		Tags:      tags,
		Sensitive: sensitive,
		At:        at,
		Projects:  projects,
	}, nil
}

func docWriteSum(w normalizedDocWrite) (string, error) {
	raw, err := json.Marshal(w)
	if err != nil {
		return "", err
	}
	h := sha256.Sum256(raw)
	return hex.EncodeToString(h[:]), nil
}
