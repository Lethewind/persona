package kb

import (
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/kbwire"
)

func (it *Item) normalizeBody() {
	it.normalizeBodyLen(it.Content != "", len(it.Content))
}

// normalizeBodyLen is normalizeBody for a metadata-only decode, which knows whether the stored content was non-empty
// and its decoded length without holding the content string.
func (it *Item) normalizeBodyLen(present bool, contentLen int) {
	if !kbwire.ValidBodyState(it.BodyState) || it.BodyState == kbwire.BodyComplete && !present {
		it.BodyState = ""
	}
	it.BodyBytes = max(0, it.BodyBytes)
	if present {
		if it.BodyState == "" {
			it.BodyState = kbwire.BodyComplete
		}
		if it.BodyBytes == 0 {
			it.BodyBytes = contentLen
		}
	}
}

func (it Item) sourceUpdated() time.Time {
	if it.BodySourceUpdatedAt.IsZero() {
		return it.ModifiedAt
	}
	return it.BodySourceUpdatedAt
}

func (it Item) Stale() bool {
	return (kbwire.Item{BodyFetchedAt: it.BodyFetchedAt, BodySourceUpdatedAt: it.BodySourceUpdatedAt, ModifiedAt: it.ModifiedAt}).Stale()
}

func (it Item) MetadataOnly() bool {
	return (kbwire.Item{Kind: it.Kind, Content: it.Content, BodyState: it.BodyState, BodyBytes: it.BodyBytes}).MetadataOnly()
}

func (it *Item) copyBody(src *Item) {
	it.BodyState, it.BodyBytes = src.BodyState, src.BodyBytes
	it.BodyFetchedAt, it.BodySourceUpdatedAt = src.BodyFetchedAt, src.BodySourceUpdatedAt
	it.ModifiedAt = src.ModifiedAt
}

// An older source may refresh a title without knowing about the stored body.
func (it *Item) inheritBody(old *Item) {
	if it.BodyState == "" && it.Content == "" && it.BodyHash == "" {
		modified, source, fetched, size := it.ModifiedAt, it.BodySourceUpdatedAt, it.BodyFetchedAt, it.BodyBytes
		it.Content, it.BodyHash = old.Content, old.BodyHash
		it.copyBody(old)
		if !fetched.IsZero() {
			it.BodyFetchedAt = fetched
		}
		if size != 0 {
			it.BodyBytes = size
		}
		if !modified.IsZero() {
			it.ModifiedAt = modified
		}
		if !source.IsZero() {
			it.BodySourceUpdatedAt = source
		}
	}
	if it.Content == old.Content && it.BodyFetchedAt.IsZero() {
		it.BodyFetchedAt = old.BodyFetchedAt
	}
}

func (it Item) taggingChanged(old *Item) bool {
	contentChanged := it.Content != old.Content
	if old.contentOmitted {
		// The list copy never carried Content; compare a fingerprint of the decoded body and the body metadata.
		contentChanged = it.contentSum != old.contentSum || it.BodyHash != old.BodyHash || it.BodyBytes != old.BodyBytes
	}
	return it.Title != old.Title || contentChanged || it.BodyState != old.BodyState || !it.At.Equal(old.At)
}

func (it Item) bodyChanged(old *Item) bool {
	it.inheritBody(old)
	return it.Content != old.Content || it.BodyState != old.BodyState || it.BodyBytes != old.BodyBytes ||
		!it.BodyFetchedAt.Equal(old.BodyFetchedAt) || !it.sourceUpdated().Equal(old.sourceUpdated())
}

// searchCoverage counts visible matches before ranking without retaining unbounded snippets.
type searchCoverage struct {
	total    int
	maxCount int
	ids      []string
	lastPath string
}

const maxBodylessIDs = 50

func (c *searchCoverage) full() bool { return c != nil && c.total >= c.maxCount }

func (c *searchCoverage) match(rel, raw string) {
	if c == nil {
		return
	}
	if !c.full() {
		c.total++
	}
	// Each file contributes one contiguous group of lines. Check its
	// snapshot once, including when earlier files filled the count.
	if c.lastPath == rel || len(c.ids) >= maxBodylessIDs {
		return
	}
	c.lastPath = rel
	kind, id, ok := entryOf(rel)
	if !ok || (kind != KindDoc && kind != KindMeeting && kind != KindEvent) {
		return
	}

	// Use the same snapshot that matched. Reopening by ID could observe a
	// later version, and would perform a second disk read for every hit.
	var it Item
	if json.Unmarshal([]byte(raw), &it) != nil {
		return
	}
	it.Kind = kind
	it.normalizeBody()
	if it.ID == "" {
		it.ID = id
	}
	if it.MetadataOnly() {
		c.ids = append(c.ids, it.ID)
	}
}

func (e *Engine) SearchCoverageText(query, kind string, messages bool, limit int, skipPath func(string) bool, skip ...func(string) bool) (string, int, []string, bool) {
	text, total, ids, truncated, _ := e.SearchCoverage(query, kind, messages, limit, skipPath, skip...)
	return text, total, ids, truncated
}

// SearchCoverage runs one search and returns its rendered text, coverage counters, truncation state and whether
// alias OR groups were active. The multiple return values avoid adding an exported legacy-package record type.
func (e *Engine) SearchCoverage(query, kind string, messages bool, limit int, skipPath func(string) bool, skip ...func(string) bool) (string, int, []string, bool, bool) {
	c := &searchCoverage{maxCount: max(10*limit, 500), ids: []string{}}
	report := e.searchTieredCovered(c, query, kind, messages, limit, skipPath, skip...)
	return formatScopedSearch(report, kind), c.total, c.ids, c.full() || c.total > len(report.Hits), report.AliasExpanded
}
