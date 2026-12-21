package kb

import (
	"cmp"
	"context"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// ItemSource is defined in the contract package kbwire; the old name stays.
type ItemSource = kbwire.ItemSource

// ingestItemsResult is what one shared item ingestion batch did. It stays unexported: the exported Engine.IngestItems
// returns it to the assistant knowledge component, which maps the counts onto its own bus result; the package's
// shrink-only app-exported-record baseline counts exported record types.
type ingestItemsResult struct {
	Written int // new items stored
	Updated int // existing items changed and rewritten
	Skipped int // items not written: idempotent unchanged, a selection/ownership gate, a stale revision or an expired document
}

// IngestItems is the single ingestion core for every connector item. The items.list pull (CollectItems) fetches the
// batch through the connector's ItemSource and the connector.items.put push hands the batch straight in; both call
// this with the trusted source id, so deduplication, canonical alignment, Selection gates, ownership checks and
// atomic writes have one implementation and cannot diverge between push and pull.
func (e *Engine) IngestItems(ctx context.Context, source string, items []kbwire.Item) (ingestItemsResult, error) {
	if e.Store.ReadOnly() {
		return ingestItemsResult{}, ErrReadOnly
	}
	var res ingestItemsResult
	now := time.Now().UTC()
	sel, ret := e.selection(), e.Retention()
	var aligned itemTokens // built once, on the first item with a canonical key that has no stored copy under its ID
	for _, w := range items {
		it := ItemFromWire(w)
		it.Source = source
		old, ok := e.Store.Item(it.Kind, it.ID)
		if it.CanonicalKey != "" {
			// The same content from several sources (the Lark user sync's bindings, the Lark gateway): one item, kept
			// under the ID and owner it was first stored with (items_canonical.go).
			if !ok {
				old, ok = aligned.find(e.Store, &it)
			}
			if it.Kind == KindDoc && sel != nil {
				if x := sel.Item(source, ItemDoc, it.ID); x != nil && !x.Read {
					res.Skipped++
					continue
				}
				checkSource, checkID, checkSignals := source, it.ID, it.Signals
				if ok {
					checkSource, checkID = e.itemSource(old), old.ID
					checkSignals = kbwire.CanonicalSignals(append(slices.Clone(old.Signals), it.Signals...))
				}
				if !sel.DocSelected(ret, DocFacts{Source: checkSource, ID: checkID, Signals: checkSignals}) {
					res.Skipped++
					continue
				}
			}
			if ok {
				merged, err := e.mergeCanonical(old, &it, source)
				if err != nil {
					return res, err
				}
				changed := merged != old
				merged, removed, err := e.convergeCanonicalNeighbors(merged, append([]string{it.ID}, it.Aliases...))
				if err != nil {
					return res, err
				}
				if removed > 0 {
					changed = true
				}
				if changed { // mergeCanonical wrote the merged item when something changed
					res.Updated++
				} else {
					res.Skipped++
				}
				aligned.add(merged) // the names it gained find it for the items after it
				continue
			}
			it.Seen = now
			if it.Kind == KindDoc && sel != nil {
				if days, ok := sel.DocDays(DocFacts{Source: source, ID: it.ID, Signals: it.Signals}); ok && docExpired(&it, now, days) {
					res.Skipped++
					continue
				}
			}
			if err := e.Store.PutItem(&it); err != nil {
				return res, err
			}
			res.Written++
			aligned.add(&it)
			continue
		}
		if it.Kind == KindDoc && sel != nil && !sel.DocSelected(ret, DocFacts{Source: source, ID: it.ID, Signals: it.Signals}) {
			res.Skipped++
			continue
		}
		if ok {
			// An ID alone cannot identify an owner: legacy or colliding items stay
			// with their original source unless a stored chat proves ownership.
			owner := e.itemSource(old)
			if owner != source {
				res.Skipped++
				continue
			}
			if itemIsHollow(old) && itemIsHollow(&it) {
				// A canonical record may already list this stub's ID as an alias (the reverse arrival order).
				// Merge into that survivor instead of updating the hollow file, then deleting it.
				if canonical, found := aligned.findCanonical(e.Store, &it); found && canonical.ID != old.ID {
					merged, removed, err := e.convergeHollowPair(it.Kind, canonical.ID, old.ID, &it)
					if err != nil {
						return res, err
					}
					if merged != nil {
						if removed {
							aligned.repoint(it.Kind, old.ID, canonical.ID)
							e.finishItemMerges([]itemRedirect{{kind: it.Kind, from: old.ID, to: canonical.ID, survivor: merged}})
						}
						aligned.add(merged)
						res.Updated++
						continue
					}
				}
			}
			if !it.bodyChanged(old) && old.Revision == it.Revision && old.Source == it.Source && old.Title == it.Title && old.At.Equal(it.At) {
				if !slices.Equal(kbwire.CanonicalSignals(old.Signals), it.Signals) { // canonical: a reordering is no change
					// Only why it concerns the owner moved: keep them as the source says now, without tagging it again.
					old.Signals = it.Signals
					if err := e.Store.PutItem(old); err != nil {
						return res, err
					}
					res.Updated++
				} else {
					res.Skipped++
				}
				continue
			}
			if it.Revision < old.Revision {
				// An older revision arrived late: what is stored stays (a source that sends no revisions sends 0 for
				// every item, so this never holds for it).
				res.Skipped++
				continue
			}
			carryOver(&it, old)
			keepCanonical(&it, old)
		} else {
			it.Seen = now
			if it.Kind == KindDoc && sel != nil {
				// Past its days already (an old document a source still lists): not written, as Prune would delete it.
				if days, ok := sel.DocDays(DocFacts{Source: source, ID: it.ID, Signals: it.Signals}); ok && docExpired(&it, now, days) {
					res.Skipped++
					continue
				}
			}
		}
		if itemIsHollow(&it) && !ok {
			// The canonical item was stored first and already knows this alias: never create the hollow file
			// beside it. An unsaved sighting may add only the canonical fields another source may contribute.
			if canonical, found := aligned.findCanonical(e.Store, &it); found {
				if !e.restrictedSightingChanges(canonical, &it) {
					res.Skipped++
					continue
				}
				merged, _, err := e.convergeHollowPair(it.Kind, canonical.ID, "", &it)
				if err != nil {
					return res, err
				}
				if merged != nil {
					aligned.add(merged)
					res.Updated++
					continue
				}
			}
		}
		if err := e.Store.PutItem(&it); err != nil {
			return res, err
		}
		if ok {
			res.Updated++
		} else {
			res.Written++
		}
	}
	return res, nil
}

// CollectItems stores new meetings and events and fills in titles of documents seen in chats. With a selection
// (Engine.Selection), a document is stored only when it selects it (Selection.DocSelected): one it does not select is
// not written, and one already stored is left as it is (the selection stops writes; only Prune deletes, by days).
//
// The source-specific step is only the fetch; the write loop is IngestItems, the same core connector.items.put
// pushes through, and the title completion is FillCollectDocTitles over the shared FillDocTitles helper.
func (e *Engine) CollectItems(ctx context.Context, src ItemSource, sources ...string) error {
	if e.Store.ReadOnly() {
		return ErrReadOnly
	}
	source := ""
	if len(sources) > 0 {
		source = sources[0]
	}
	items, err := src.Items(ctx)
	if err != nil {
		return err
	}
	if _, err := e.IngestItems(ctx, source, items); err != nil {
		return err
	}
	e.FillCollectDocTitles(ctx, src, source)
	return nil
}

// FillCollectDocTitles is the connector-pull lane's title-completion phase: up to ten untitled documents owned by
// source get a title from the connector's items.doc_title call per round; a title the source cannot tell falls
// back to the URL. It also attributes a legacy document that only recovers its owner through a source chat (for
// example a doc with an empty Source and Where=<chat id>) to the pulling source, matching the ownership contract
// pinned by TestCollectItemsConnectorOwnership. The generic FillDocTitles helper in lark.go serves the Lark
// import path with its own title function and does not perform this source attribution, so the pull lane keeps
// its own loop here. Callers that drive fetch and ingestion separately for lock granularity (the assistant
// knowledge lane) call this after the ingestion phase.
func (e *Engine) FillCollectDocTitles(ctx context.Context, src ItemSource, source string) {
	sel := e.selection()
	n := 0
	items, err := e.Store.ItemsContext(ctx, KindDoc)
	if err != nil {
		return
	}
	for _, it := range items {
		if it.Title != "" || n >= 10 || ctx.Err() != nil || e.itemSource(it) != source {
			continue
		}
		if sel != nil {
			if x := sel.Item(source, ItemDoc, it.ID); x != nil && !x.Read { // the user keeps it from being read
				continue
			}
		}
		it.Source = source
		n++
		if t := src.DocTitle(ctx, it.URL); t != "" {
			it.Title = t
		} else {
			it.Title = it.URL
		}
		_ = e.Store.PutItem(it)
	}
}

// BodylessItems returns stored items of kinds that carry a URL but have no body content yet (Content and BodyHash are
// both empty), excluding items owned by excludeSource (when non-empty) and items marked read=false by the selection.
// Unlike List, untitled stubs (such as link stubs written by noteDoc) are included. Results are ordered newest first
// (At, falling back to Seen) and capped at limit.
func (e *Engine) BodylessItems(kinds []string, excludeSource string, limit int) []*Item {
	out, _ := e.BodylessItemsFiltered(context.Background(), kinds, excludeSource, limit, time.Time{}, nil)
	return out
}

// BodylessItemsFiltered is BodylessItems with visibility and observation-time filtering applied before the cap.
func (e *Engine) BodylessItemsFiltered(ctx context.Context, kinds []string, excludeSource string, limit int,
	observedSince time.Time, hide func(sensitive bool, category string) bool) ([]*Item, error) {
	if limit <= 0 {
		return nil, nil
	}
	return e.bodylessItemsFiltered(ctx, kinds, excludeSource, limit, observedSince, hide)
}

// bodylessItemsFiltered implements the read; a negative limit keeps every match for total-and-page callers.
func (e *Engine) bodylessItemsFiltered(ctx context.Context, kinds []string, excludeSource string, limit int,
	observedSince time.Time, hide func(sensitive bool, category string) bool) ([]*Item, error) {
	filter := bodylessFilter{observedSince: observedSince, hide: hide}
	sel := e.selection()
	var memo VisibilityMemo
	// Only source filters need legacy chat attribution. Resolve each chat at most once per request.
	needOwner := excludeSource != "" || (sel != nil && len(sel.Items) != 0)
	owners := make(map[string]string)
	var out []*Item
	for _, k := range kinds {
		switch k {
		case KindDoc, KindMeeting, KindEvent:
		default:
			continue
		}
		items, err := e.Store.ItemsContext(ctx, k)
		if err != nil {
			return nil, err
		}
		for _, it := range items {
			if it.Kind == "" {
				it.Kind = k
			}
			if strings.TrimSpace(it.URL) == "" || itemHasBody(it) || it.BodyHash != "" {
				continue
			}
			owner := it.Source
			if needOwner && owner == "" && it.Where != "" {
				var known bool
				if owner, known = owners[it.Where]; !known {
					owner = e.itemSource(it)
					owners[it.Where] = owner
				}
			}
			if excludeSource != "" && owner == excludeSource {
				continue
			}
			if sel != nil {
				if x := sel.Item(owner, ItemDoc, it.ID); x != nil && !x.Read {
					continue
				}
			}
			if !filter.allows(k, it, &memo) {
				continue
			}
			out = append(out, it)
		}
	}
	itemOrderTime := func(it *Item) time.Time {
		if !it.At.IsZero() {
			return it.At
		}
		return it.Seen
	}
	sort.SliceStable(out, func(i, j int) bool {
		ti, tj := itemOrderTime(out[i]), itemOrderTime(out[j])
		if !ti.Equal(tj) {
			return ti.After(tj)
		}
		if out[i].Kind != out[j].Kind {
			return out[i].Kind < out[j].Kind
		}
		return out[i].ID < out[j].ID
	})
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// itemSource recovers legacy attribution only from an existing source chat.
func (e *Engine) itemSource(it *Item) string {
	if it.Source != "" {
		return it.Source
	}
	if c, found := e.Store.Chat(it.Where); found {
		if c.Connector != "" {
			return c.Connector
		}
		return c.Source
	}
	return ""
}

type itemTags struct {
	Items []struct {
		ID         string     `json:"id"`
		Importance string     `json:"importance"`
		Relevance  modelScore `json:"relevance"`
		Tags       []string   `json:"tags"`
		Project    string     `json:"project"`
		Note       string     `json:"note"`
	} `json:"items"`
}

// tagItemsBatch is how many items one tagging call reads.
const tagItemsBatch = 40

// TagItems tags documents, meetings and events that are new or changed, tagItemsBatch per call and at most max calls
// per run; more reports that untagged ones are left for the next round: the cap was reached, the connection is paused or
// the run ended (not when no model is set up: the next collection asks again). The items of a batch whose call failed,
// or items the model omitted from its reply, wait (retryWait, per item) without setting TaggedAt and the next batch goes
// on, so items the model fails or omits do not stay permanently locked at relevance 0, cost a call only after backoff
// rather than every run, and do not hold back the rest; an item changed since (what the model reads of it) is tried at
// once. A paused connection or no model returns its error at once without counting.
func (e *Engine) TagItems(ctx context.Context, max int) (more bool, err error) {
	if e.Model == nil {
		return false, nil
	}
	now := time.Now()
	var todo []*Item
	due := map[string]bool{}
	for _, k := range []string{KindEvent, KindMeeting, KindDoc} {
		items, err := e.Store.ItemsContext(ctx, k)
		if err != nil {
			// Cancellation ends the scan as it already ended the model-call loop, without turning a shutdown into a
			// tagging failure for the caller.
			return len(todo) > 0, nil
		}
		for _, it := range items {
			if !it.MetadataOnly() && it.TaggedAt.IsZero() && it.Title != "" && !it.Locked {
				key := it.Kind + "/" + it.ID
				due[key] = true
				if e.retries().items.waits(key, itemAbout(it), now) {
					continue
				}
				todo = append(todo, it)
			}
		}
	}
	e.retries().items.keep(due) // tagged, locked or gone in the meantime
	for calls := 0; len(todo) > 0 && ctx.Err() == nil; calls++ {
		if calls >= max {
			return true, nil
		}
		batch := todo[:min(tagItemsBatch, len(todo))]
		todo = todo[len(batch):]
		byID := map[string]*Item{}
		owner := e.knowledgeOwner()
		in := prompts.KBItemsInput{Language: owner.Language, Projects: e.knownProjects(), Tags: e.TopTags(40)}
		for _, it := range batch {
			key := it.Kind + "/" + it.ID
			byID[key] = it
			var at time.Time
			if !it.At.IsZero() {
				at = it.At.In(e.Store.Zone())
			}
			where := it.Where
			if c, ok := e.Store.Chat(it.Where); ok {
				where = c.Name
			}
			in.Items = append(in.Items, prompts.KBItem{Pinned: it.Pinned, Key: key, Kind: it.Kind, Title: it.Title, At: at, Where: where})
		}
		var out itemTags
		cctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
		err := jsonMaxNoThinking(cctx, e.modelFor("kb.items"), prompts.RenderKBItems(owner), prompts.RenderKBItemsInput(in), 6000, &out)
		cancel()
		if err != nil {
			if deferred(ctx, err) {
				return !ai.IsNotConfigured(err), err
			}
			var f projectRetry
			for _, it := range batch {
				f = e.retries().items.fail(it.Kind+"/"+it.ID, itemAbout(it))
			}
			e.logf("tag items: %v (%d item(s), failed %d time(s) in a row, next try in %s)", err, len(batch), f.failures, retryWait(f.failures))
			continue
		}
		e.Store.applyMu.Lock()
		now := time.Now().UTC()
		tagged := make(map[string]bool, len(out.Items))
		for _, t := range out.Items {
			it := byID[t.ID]
			if it == nil {
				continue
			}
			key := it.Kind + "/" + it.ID
			cur, exists := e.Store.Item(it.Kind, it.ID)
			if !exists || !cur.awaitingTagsFor(it) {
				continue
			}
			it = cur
			applyTags(&it.Tagging, t.Importance, int(t.Relevance), t.Tags, now)
			it.Note = oneLine(t.Note)
			if p := e.FindProject(t.Project); p != nil {
				it.Projects = addUnique(it.Projects, p.Slug)
				projKey := it.Kind + "/" + SafeID(it.ID)
				n := len(p.Items)
				if p.Items = addUnique(p.Items, projKey); len(p.Items) != n {
					_ = e.Store.PutProject(p)
				}
			}
			_ = e.Store.PutItem(it)
			e.index(it.Kind, it.ID, it.Title, it.Tagging, it.Note, it.At)
			tagged[key] = true
		}
		var skipped []*Item
		skippedKeys := make(map[string]bool)
		for _, it := range batch {
			key := it.Kind + "/" + it.ID
			if tagged[key] {
				continue
			}
			if cur, exists := e.Store.Item(it.Kind, it.ID); exists && cur.awaitingTagsFor(it) {
				skipped = append(skipped, it)
				skippedKeys[key] = true
			}
		}
		e.Store.applyMu.Unlock()
		for _, it := range batch {
			key := it.Kind + "/" + it.ID
			if !skippedKeys[key] {
				e.retries().items.clear(key)
			}
		}
		// Leave omitted items untagged so Relevance is not permanently locked at 0;
		// back them off through the retry set so they retry later instead of every run.
		if len(skipped) > 0 {
			var f projectRetry
			for _, it := range skipped {
				f = e.retries().items.fail(it.Kind+"/"+it.ID, itemAbout(it))
			}
			e.logf("tag items: model omitted %d of %d item(s) (failed %d time(s) in a row, next try in %s)",
				len(skipped), len(batch), f.failures, retryWait(f.failures))
		}
	}
	return len(todo) > 0, nil // the run ended with some not tried
}

func (cur *Item) awaitingTagsFor(sent *Item) bool {
	return !cur.Locked && cur.TaggedAt.IsZero() && !cur.MetadataOnly() && !cur.taggingChanged(sent) && itemAbout(cur) == itemAbout(sent)
}

// itemAbout is what the model reads of an item to tag it: an item changed since a failure is tried at once.
func itemAbout(it *Item) string {
	return it.Title + "\x00" + it.At.UTC().Format(time.RFC3339) + "\x00" + it.Where + "\x00" + it.Pinned + "\x00" + it.BodyState + "\x00" + it.BodyHash
}

// --- reading ---

// Defined in the contract package kbwire (docs/server/architecture.md "Contract packages"); the old names stay.
type (
	Entry = kbwire.Entry
	Hit   = kbwire.Hit
)

// SearchFiltered is Search with an optional path predicate; files for which skipPath returns true are skipped before
// being read and never consume limit.
func (e *Engine) SearchFiltered(query string, messages bool, limit int, skipPath func(rel string) bool, skip ...func(line string) bool) []Hit {
	s := e.newSearcher(query, limit, true)
	if s == nil {
		return nil
	}
	s.skip = skip
	s.skipPath = skipPath
	o := e.searchFiles()
	s.scanAll(o.files)
	for _, dir := range e.ExtraDirs {
		if s.full() {
			break
		}
		if readable, _ := e.extraDirAnswers(dir); !readable {
			continue
		}
		_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if d.IsDir() && p != dir && strings.HasPrefix(d.Name(), ".") {
				return filepath.SkipDir // .git and the like
			}
			if !d.IsDir() && strings.HasSuffix(p, ".md") {
				s.scan(p)
			}
			return nil
		})
	}
	if messages {
		s.scanAll(o.days)
	}
	s.scanAll(o.moments)
	return s.hits
}

// Search finds lines containing every word of the query (case-insensitive) in summaries, metadata, timelines, the
// Markdown of the ExtraDirs and (when messages is set) the message archive; newest message days first. At most limit
// hits. A line skip says yes to is passed over (not a hit, and not counted against limit).
func (e *Engine) Search(query string, messages bool, limit int, skip ...func(line string) bool) []Hit {
	return e.SearchFiltered(query, messages, limit, nil, skip...)
}

// SearchRankedFiltered is SearchRanked with an optional path predicate; files for which skipPath returns true are
// skipped before being read and never consume limit.
func (e *Engine) SearchRankedFiltered(query string, messages bool, limit int, skipPath func(rel string) bool, skip ...func(line string) bool) []Hit {
	s := e.newSearcher(query, limit, true)
	if s == nil {
		return nil
	}
	s.skip = skip
	s.skipPath = skipPath
	o := e.searchFiles()
	ordered := slices.Clone(o.files)
	sort.SliceStable(ordered, func(i, j int) bool { return searchFileTier(ordered[i].rel) < searchFileTier(ordered[j].rel) })
	s.scanAll(ordered)
	for _, dir := range e.ExtraDirs {
		if s.full() {
			break
		}
		if readable, _ := e.extraDirAnswers(dir); !readable {
			continue
		}
		_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if d.IsDir() && p != dir && strings.HasPrefix(d.Name(), ".") {
				return filepath.SkipDir
			}
			if !d.IsDir() && strings.HasSuffix(p, ".md") {
				s.scan(p)
			}
			return nil
		})
	}
	if messages {
		s.scanAll(o.days)
	}
	s.scanAll(o.moments)
	return s.hits
}

// SearchRanked is Search ordered by distilled-knowledge tier (projects, topics, recordings, docs/meetings/events,
// people, then chats; summary.md before log.md before meta.json) so high-volume chat profiles do not exhaust the
// hit cap before summaries are scanned.
func (e *Engine) SearchRanked(query string, messages bool, limit int, skip ...func(line string) bool) []Hit {
	return e.SearchRankedFiltered(query, messages, limit, nil, skip...)
}

// SearchKindFiltered is SearchKind with an optional path predicate; files for which skipPath returns true are skipped
// before being read and never consume limit.
func (e *Engine) SearchKindFiltered(query, kind string, messages bool, limit int, skipPath func(rel string) bool, skip ...func(line string) bool) []Hit {
	switch kind {
	case KindProject, KindChat, KindPerson, KindDoc, KindMeeting, KindEvent, KindRecording, KindTopic:
	default:
		return nil
	}
	s := e.newSearcher(query, limit, kind == KindRecording)
	if s == nil {
		return nil
	}
	s.skip = skip
	s.skipPath = skipPath
	list := e.List(kind, "")
	if kind == KindRecording { // kb_list's order for recordings, newest first (List ranks them by the model's importance)
		start := map[string]time.Time{}
		for _, r := range e.Store.Recordings() {
			start[SafeID(string(r.ID))] = r.StartedAt
		}
		sort.SliceStable(list, func(i, j int) bool { return start[SafeID(list[i].ID)].After(start[SafeID(list[j].ID)]) })
	}
	rank := make(map[string]int, len(list))
	for i, en := range list {
		r := i
		if !s.match(en.Name) {
			r += len(list)
		}
		rank[SafeID(en.ID)] = r
	}
	o := e.searchFiles()
	type ranked struct {
		d    *dirEnt
		rank int
	}
	var files []ranked
	for _, d := range o.files {
		if !strings.HasPrefix(d.rel, kind+"/") || !kbSearchAllowed(d.rel) {
			continue
		}
		r := 2 * len(list) // a file of no listed entry: last
		if _, id, ok := entryOf(d.rel); ok {
			if i, ok := rank[id]; ok {
				r = i
			} else if kind == KindDoc && e.isUntitledDocStub(d.rel) {
				// Untitled docs/<id>.json stubs are hidden from List and Find; exclude them from docs search too.
				continue
			}
		}
		files = append(files, ranked{d, r})
	}
	sort.SliceStable(files, func(i, j int) bool { return files[i].rank < files[j].rank })
	inOrder := make([]*dirEnt, len(files))
	for i, f := range files {
		inOrder[i] = f.d
	}
	s.scanAll(inOrder)
	if messages && kind == KindChat {
		// Every day is a chat's: o.days are the files under a messages/ directory, which only chats have.
		s.scanAll(o.days, func(d *dirEnt) bool { return strings.HasPrefix(d.rel, kind+"/") })
	}
	return s.hits
}

// SearchKind is Search within one kind of entry (projects, chats, people, docs, meetings, events, recordings): the
// files under that kind's directory, by entry, those whose name has every word of the query first, then as List ranks
// them (the walk alone goes by id, and a recording's id is random, so "last week's" one could come after older ones);
// with messages, the chats' message days after them, newest first. Never the ExtraDirs or the Moments posts. Nil for
// any other kind. skip as for Search.
func (e *Engine) SearchKind(query, kind string, messages bool, limit int, skip ...func(line string) bool) []Hit {
	return e.SearchKindFiltered(query, kind, messages, limit, nil, skip...)
}

// searcher gathers the hits of Search and SearchKind: the lines with every word of the query, at most limit.
type searcher struct {
	e         *Engine
	match     func(string) bool
	ws        []string
	gen       uint64
	recording map[string]map[string][]byte
	limit     int
	hits      []Hit
	skip      []func(line string) bool // lines never to give (Search's skip)
	skipPath  func(rel string) bool    // archive-relative paths skipped before reading
	folded    func(rel string) bool    // a folded meeting's item, which List leaves out (foldedMeetingFiles)
	// filter is the search index asked this query (search_index.go); nil without one, and every file is read.
	filter *searchFilter
}

// newSearcher starts a search; nil when there is nothing to find. Files come through Find's cache (findCache.text): a
// file unchanged since an earlier search is one stat, not a read and a fold, and one without every word is skipped
// whole. A search stops at limit, so it leaves the pruning of files no longer there to Find, which sees them all; the
// cache is bounded either way (findCacheBytes). recordings: the search may read recordings' files, whose accepted
// text is read once for it (recordingSearchView).
func (e *Engine) newSearcher(query string, limit int, recordings bool) *searcher {
	match := matcher(query)
	if match == nil || limit <= 0 {
		return nil
	}
	s := &searcher{e: e, match: match, ws: words(query), limit: limit, folded: e.foldedMeetingFiles()}
	if recordings {
		s.recording = e.Store.recordingSearchView()
	}
	s.filter = e.searchFilter(s.ws)
	s.gen = e.find.begin()
	return s
}

// scanAll scans the files of the data dir in l, in order, until the limit; only those keep says yes to, when it is
// given. With a search index the files it rules out are passed over without being read: a stretch of files at a
// time is looked at (a stat each, in parallel), a short one first and longer ones as the search goes on without
// filling the limit, then the files left of it are scanned in order. A query no file has costs the stats alone.
func (s *searcher) scanAll(l []*dirEnt, keep ...func(*dirEnt) bool) {
	want := func(d *dirEnt) bool {
		if s.skipPath != nil && s.skipPath(d.rel) || s.folded(d.rel) {
			return false
		}
		return len(keep) == 0 || keep[0](d)
	}
	if s.filter == nil {
		for _, d := range l {
			if s.full() {
				return
			}
			if want(d) {
				s.scan(d.fullPath(s.e.Store.Dir))
			}
		}
		return
	}
	workers := max(1, min(8, runtime.NumCPU()))
	var paths []string
	for n := 64; len(l) > 0 && !s.full(); n = min(2*n, 8192) {
		part := l[:min(n, len(l))]
		l = l[len(part):]
		paths = append(paths[:0], make([]string, len(part))...)
		each(len(part), workers, func(i int) {
			d := part[i]
			if !want(d) {
				return
			}
			paths[i] = d.fullPath(s.e.Store.Dir)
			if recordingViewFile(d.rel) {
				return // not read from disk (searchText): the index does not have it
			}
			// A file that is gone is left to scan, which finds it so.
			if st := statFile(paths[i]); st.ok && s.filter.skip(d.rel, st) {
				paths[i] = ""
			}
		})
		for _, path := range paths {
			if s.full() {
				return
			}
			if path != "" {
				s.scan(path)
			}
		}
	}
}

func (s *searcher) full() bool {
	return len(s.hits) >= s.limit
}

// scan adds the lines of file p that match, until the limit.
func (s *searcher) scan(p string) {
	if s.full() {
		return
	}
	t, _, ok := s.e.searchText(p, s.gen, s.recording)
	if !ok || !hasAll(t.lower, s.ws) {
		return
	}
	rel, err := filepath.Rel(s.e.Store.Dir, p)
	if err != nil || strings.HasPrefix(rel, "..") {
		rel = p
	}
	for _, l := range strings.Split(t.raw, "\n") {
		if s.full() {
			return
		}
		if s.match(l) && !s.skipped(l) {
			s.hits = append(s.hits, Hit{Path: rel, Line: clip(strings.TrimSpace(l), 300)})
		}
	}
}

func (s *searcher) skipped(l string) bool {
	for _, f := range s.skip {
		if f(l) {
			return true
		}
	}
	return false
}

// clip cuts s to its first n runes plus an ellipsis (textfmt.Clip).
var clip = textfmt.Clip

// Rank orders by importance, then relevance, then recency.
func Rank(list []Entry) {
	sort.SliceStable(list, func(i, j int) bool { return rankedBefore(&list[i], &list[j]) })
}

func rankedBefore(a, b *Entry) bool {
	imp := func(s string) int {
		if s == "" {
			return 4
		}
		return int(s[1] - '0')
	}
	if imp(a.Importance) != imp(b.Importance) {
		return imp(a.Importance) < imp(b.Importance)
	}
	if a.Relevance != b.Relevance {
		return a.Relevance > b.Relevance
	}
	return a.Updated.After(b.Updated)
}

// List returns the entities of a kind as ranked entries; tag filters to those carrying it. The meetings leave out the
// other join entries of a meeting a recording carries (meetingFold), so every list shows that meeting once.
func (e *Engine) List(kind, tag string, includeUntitled ...bool) []Entry {
	out, _ := e.ListContext(context.Background(), kind, tag, includeUntitled...)
	return out
}

// ListContext is List with request cancellation.
func (e *Engine) ListContext(ctx context.Context, kind, tag string, includeUntitled ...bool) ([]Entry, error) {
	return e.listForToolContext(ctx, kind, tag, len(includeUntitled) > 0 && includeUntitled[0], nil, true)
}

// ListByBodyState filters at enumeration time, before ranking and paging.
func (e *Engine) ListByBodyState(kind, tag string, includeUntitled bool, states []string) []Entry {
	out, _ := e.ListByBodyStateContext(context.Background(), kind, tag, includeUntitled, states)
	return out
}

// ListByBodyStateContext is ListByBodyState with request cancellation.
func (e *Engine) ListByBodyStateContext(ctx context.Context, kind, tag string, includeUntitled bool, states []string) ([]Entry, error) {
	return e.listForToolContext(ctx, kind, tag, includeUntitled, states, true)
}

// ListForTool skips resolving linked project sources for navigation rows.
// Other readers keep the full entry contract through ListByBodyState.
func (e *Engine) ListForTool(kind, tag string, includeUntitled bool, states []string, provenance bool) []Entry {
	out, _ := e.listForToolContext(context.Background(), kind, tag, includeUntitled, states, provenance)
	return out
}

func (e *Engine) listForToolContext(ctx context.Context, kind, tag string, includeUntitled bool, states []string, provenance bool) ([]Entry, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var out []Entry
	has := func(t []string) bool {
		if tag == "" {
			return true
		}
		for _, x := range t {
			if x == tag {
				return true
			}
		}
		return false
	}
	switch kind {
	case KindProject:
		return e.listProjectEntriesContext(ctx, has, provenance)
	case KindChat:
		chats, err := e.Store.ChatsContext(ctx)
		if err != nil {
			return nil, err
		}
		for _, c := range chats {
			if has(c.Tags) {
				en := Entry{Kind: kind, ID: c.ID, Name: c.Name, OneLine: c.OneLine, Importance: c.Importance,
					Relevance: c.Relevance, Tags: c.Tags, Updated: c.LastAt, Extra: c.Kind, Source: c.Source}
				sens, cat := SensitivityOfTagging(c.Tagging)
				applyEntrySensitivity(&en, sens, cat)
				out = append(out, en)
			}
		}
	case KindPerson:
		return e.copyIndexedEntries(ctx, kind, has)
	case KindDoc, KindMeeting, KindEvent:
		items, err := e.Store.ItemsContext(ctx, kind)
		if err != nil {
			return nil, err
		}
		var fold meetingFold
		if kind == KindMeeting { // a meeting its app lists once per join is one entry, its recording's (#28748)
			fold = e.meetingFold(items)
		}
		for _, it := range items {
			if has(it.Tags) && (it.Title != "" || includeUntitled) && (len(states) == 0 || slices.Contains(states, it.BodyState)) && !fold.folds(it.ID) {
				out = append(out, itemEntry(kind, it))
			}
		}
	case KindRecording:
		recordings, err := e.Store.RecordingsContext(ctx)
		if err != nil {
			return nil, err
		}
		for _, r := range recordings {
			if has(r.Tags) {
				out = append(out, e.recordingEntryOf(r))
			}
		}
	case KindTopic:
		return e.listTopicsContext(ctx, has)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	Rank(out)
	return out, nil
}

func (e *Engine) listProjectEntries(has func([]string) bool, provenance bool) []Entry {
	out, _ := e.listProjectEntriesContext(context.Background(), has, provenance)
	return out
}

func (e *Engine) listProjectEntriesContext(ctx context.Context, has func([]string) bool, provenance bool) ([]Entry, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if provenance {
		return e.copyIndexedEntries(ctx, KindProject, has)
	}
	e.Store.metaMu.Lock()
	defer e.Store.metaMu.Unlock()
	projects, err := e.Store.ProjectsContext(ctx)
	if err != nil {
		return nil, err
	}
	var out []Entry
	for _, project := range projects {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if has(project.Tags) && project.Live() {
			out = append(out, e.projectEntry(project, nil))
		}
	}
	Rank(out)
	return out, nil
}

// Page applies an already validated offset and limit to total entries. next is set when another page starts at end.
func Page(total, offset, limit int) (start, end int, next *int) {
	start = min(offset, total)
	end = start + min(total-start, limit)
	if end < total {
		n := end
		next = &n
	}
	return start, end, next
}

// Tagged is entries, one kind's List, less those that do not carry tag, in their order: what List(kind, tag) returns,
// without reading the kind again (an entry carries its entity's tags, and List ranks stably). Entries for no tag.
func Tagged(entries []Entry, tag string) []Entry {
	if tag == "" {
		return entries
	}
	var out []Entry
	for _, en := range entries {
		if slices.Contains(en.Tags, tag) {
			out = append(out, en)
		}
	}
	return out
}

// itemEntry is a document, meeting or event of kind as lists and links show it: Extra is its link, Source the connector
// that supplied it (#8872).
func itemEntry(kind string, it *Item) Entry {
	en := Entry{
		Kind:                kind,
		ID:                  it.ID,
		Name:                it.Title,
		OneLine:             it.Note,
		Importance:          it.Importance,
		Relevance:           it.Relevance,
		Tags:                it.Tags,
		Updated:             it.At,
		Seen:                it.Seen,
		ModifiedAt:          it.ModifiedAt,
		BodyState:           it.BodyState,
		BodyBytes:           it.BodyBytes,
		BodyFetchedAt:       it.BodyFetchedAt,
		BodySourceUpdatedAt: it.sourceUpdated(),
		Revision:            it.Revision,
		Category:            it.Category,
		Sensitive:           it.Sensitive,
		Extra:               it.URL,
		Source:              it.Source,
	}
	sens, cat := SensitivityOfItem(it)
	applyEntrySensitivity(&en, sens, cat)
	return en
}

// recordingEntry is a recording as lists show it: Extra is the device it was made on, RecordingKind its kind (a
// recording stored before kinds is a note, as an upload without one is), MeetingID its imported meeting's id (#8872).
// Updated keeps r.StartedAt for backward-compatible default ordering; ModifiedAt carries r.Updated (when the recording
// or its minutes/summary were last modified) alongside Revision and MinutesVersion.
func recordingEntry(r *Recording) Entry {
	e := Entry{
		Kind:           KindRecording,
		ID:             string(r.ID),
		Name:           r.Name,
		OneLine:        r.OneLine,
		Importance:     r.Importance,
		Relevance:      r.Relevance,
		Tags:           r.Tags,
		Updated:        r.StartedAt,
		ModifiedAt:     r.Updated,
		Revision:       r.Revision,
		MinutesVersion: r.MinutesVersion,
		Extra:          r.Device,
		RecordingKind:  string(cmp.Or(r.Kind, RecordingNote)),
	}
	if date := r.DateOnly(); date != "" {
		e.RecordingDate = date
		e.Extra = strings.TrimSpace(date + " (time unknown) " + r.Device)
	}
	if r.ImportedMeeting != nil {
		e.MeetingID = string(r.ImportedMeeting.ID)
	}
	sens, cat := SensitivityOfTagging(r.Tagging)
	applyEntrySensitivity(&e, sens, cat)
	return e
}

// Prompt is a short Markdown digest of the most important projects and chats, for the assistant's live snapshot.
func (e *Engine) Prompt(projects, chats int) string {
	return e.PromptContext(context.Background(), projects, chats)
}

// One slot per store covers the last limits and language. In-process writes
// replace the generation. External edits become visible after the short TTL.
func (s *Store) invalidatePrompt() { s.prompt.Store(&promptSnapshot{}) }

type promptSnapshot struct {
	projects, chats int
	language, text  string
	expires         time.Time
}

// PromptContext ranks on metadata alone. Only selected projects need evidence,
// and the digest never needs a catalog of source links.
func (e *Engine) PromptContext(ctx context.Context, projects, chats int) string {
	if ctx.Err() != nil {
		return ""
	}
	s := e.Store
	d := prompts.KBDigest{Language: e.knowledgeOwner().Language}
	old := s.prompt.Load()
	if old != nil && old.projects == projects && old.chats == chats && old.language == d.Language && time.Now().Before(old.expires) {
		return old.text
	}
	for _, kind := range []string{KindProject, KindChat} {
		if ctx.Err() != nil {
			return ""
		}
		if kind == KindProject && projects <= 0 || kind == KindChat && chats <= 0 {
			continue
		}
		ids, err := s.entityIDs(kind)
		if err != nil {
			return ""
		}
		var entries []Entry
		for _, id := range ids {
			if ctx.Err() != nil {
				return ""
			}
			if kind == KindChat {
				if c, ok := s.Chat(id); ok && !c.Ended() && c.Importance != "P3" {
					entries = append(entries, Entry{ID: c.ID, Name: c.Name, Importance: c.Importance, Relevance: c.Relevance, Updated: c.LastAt, OneLine: c.OneLine})
				}
			} else if p, ok := s.Project(id); ok && p.Live() && p.Status != "done" && p.Status != "ignored" {
				entries = append(entries, Entry{ID: p.Slug, Importance: p.Importance, Relevance: p.Relevance, Updated: p.Updated})
			}
		}
		Rank(entries)
		for _, entry := range entries {
			if ctx.Err() != nil {
				return ""
			}
			if kind == KindChat {
				d.Chats = append(d.Chats, digestEntry(entry))
				if len(d.Chats) >= chats {
					break
				}
			} else if project, ok := e.promptProject(ctx, entry.ID); ok {
				d.Projects = append(d.Projects, digestEntry(project))
				if len(d.Projects) >= projects {
					break
				}
			}
		}
	}
	if ctx.Err() != nil {
		return ""
	}
	text := prompts.RenderKBDigest(d)
	s.prompt.CompareAndSwap(old, &promptSnapshot{projects, chats, d.Language, text, time.Now().Add(90 * time.Second)})
	return text
}

func (e *Engine) promptProject(ctx context.Context, id string) (Entry, bool) {
	s := e.Store
	if !s.metaMu.TryLock() {
		const retry = 5 * time.Millisecond
		timer := time.NewTimer(retry)
		defer timer.Stop()
		for {
			select {
			case <-ctx.Done():
				return Entry{}, false
			case <-timer.C:
			}
			if s.metaMu.TryLock() {
				break
			}
			timer.Reset(retry)
		}
	}
	defer s.metaMu.Unlock()
	p, ok := s.Project(id)
	if !ok || !p.Live() || p.Status == "done" || p.Status == "ignored" {
		return Entry{}, false
	}
	if ended, _ := e.projectEndedContext(ctx, p); ended || ctx.Err() != nil {
		return Entry{}, false
	}
	x := Entry{ID: p.Slug, Name: p.Name, Importance: p.Importance, Relevance: p.Relevance}
	if p.Mode != referenceOnly && p.OneLine != "" {
		fresh, _ := e.projectFreshnessContext(ctx, p, s.Summary(KindProject, id))
		if fresh == nil || !fresh.Fields["one_line"].NeedsReview {
			x.OneLine = p.OneLine
		}
	}
	return x, true
}

func digestEntry(x Entry) prompts.KBDigestEntry {
	return prompts.KBDigestEntry{ID: x.ID, Name: x.Name, Importance: x.Importance, OneLine: x.OneLine, Relevance: x.Relevance}
}

// carryOver gives an update of a stored item what the source does not send (tags, projects, note, first seen); the
// item is tagged again, as it changed. The Tagging it copies carries the mark that it was read from disk, so a write
// after the item was deleted meanwhile (a prune, a forget) does not bring it back (putEntity skips a persisted item
// that is no longer there).
func carryOver(it, old *Item) {
	it.inheritBody(old)
	it.Tagging, it.Projects, it.Note, it.Seen = old.Tagging, old.Projects, old.Note, old.Seen
	if it.taggingChanged(old) {
		it.Tagging.TaggedAt = time.Time{}
	}
}
