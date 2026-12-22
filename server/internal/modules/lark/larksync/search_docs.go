package larksync

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/larksyncwire"
)

// Document and minutes search bounds.
const (
	docSearchPageSize       = 20                   // the platform's most per page
	docSearchPagesMost      = 200                  // pages per run in the first complete pass (each window continues next run)
	docSearchIncPages       = 25                   // pages per run once the first pass is done: the incremental open_time window
	docSearchWindow         = 30 * 24 * time.Hour  // active open_time window on the first complete pass
	docSearchEmptyWindow    = 180 * 24 * time.Hour // widened open_time probe window after an empty window
	docSearchMaxLookback    = 3 * 365 * 24 * time.Hour
	docSearchEmptyStop      = 2 // consecutive empty windows (30d + 180d = 7 months of silence) end the first pass
	sharedFolderDepth       = 2 // how far a folder search found is walked (its own walk, under driveDepthMost)
	minuteSearchPage        = 30
	minuteSearchPages       = 100
	minuteSearchWindow      = 30 * 24 * time.Hour  // active create_time window on the first complete pass
	minuteSearchEmptyWindow = 180 * 24 * time.Hour // widened create_time probe window after an empty window
	minuteSearchLookback    = 3 * 365 * 24 * time.Hour
	minuteSearchEmpty       = 2 // consecutive empty windows (30d + 180d = 7 months of silence) end the first pass
	minuteSearchOverlap     = 24 * time.Hour

	searchProgressV2 = 2 // time-windowed search progress schema version
)

// docSearchProgress is the docs_search cursor: how far the time-windowed first complete pass got (WindowEnd, Phase,
// Page) and, once it is Done, the watermark (Since) and newest edit seen, plus diagnostic counters from the last pass
// so 0-hit passes never disappear silently.
//
// Phases within each bounded time window (applied to both doc_filter and wiki_filter):
//   - 0: open_time in [start, end] (documents and team wiki pages the owner opened, edited, or commented on)
//   - 1: creator_ids=[owner] + create_time in [start, end] (documents and wiki pages created by the owner whose
//     last_open_time may still be 0, e.g. created via API/tools without opening in the client)
type docSearchProgress struct {
	Version        int    `json:"v,omitempty"`
	Done           bool   `json:"done,omitempty"`
	WindowEnd      int64  `json:"window_end,omitempty"`
	Floor          int64  `json:"floor,omitempty"`
	Phase          int    `json:"phase,omitempty"`
	Page           string `json:"page,omitempty"`
	EmptyWindows   int    `json:"empty_windows,omitempty"`
	WindowHits     int    `json:"window_hits,omitempty"`
	Started        int64  `json:"started,omitempty"`
	Since          int64  `json:"since,omitempty"`
	Newest         int64  `json:"newest,omitempty"`
	LastRunAt      int64  `json:"last_run_at,omitempty"`
	LastHits       int    `json:"last_hits"`
	WindowsChecked int    `json:"windows_checked,omitempty"`
	ZeroRuns       int    `json:"zero_runs,omitempty"`
	PassHits       int    `json:"pass_hits,omitempty"`
	PassWindows    int    `json:"pass_windows,omitempty"`
}

// searchUnit is one result of search/v2/doc_wiki/search.
type searchUnit struct {
	EntityType string          `json:"entity_type"` // DOC | WIKI
	Title      string          `json:"title"`
	TitleHL    string          `json:"title_highlighted"`
	Meta       json.RawMessage `json:"result_meta"`
}

// searchMeta is what a result says of its document; times may be seconds, milliseconds or text.
type searchMeta struct {
	Token      string          `json:"token"`
	ObjToken   string          `json:"obj_token"`
	DocTypes   string          `json:"doc_types"`
	URL        string          `json:"url"`
	OwnerID    string          `json:"owner_id"`
	CreatorID  string          `json:"creator_id"`
	UpdateTime json.RawMessage `json:"update_time"`
	EditTime   json.RawMessage `json:"edit_time"`
}

// readDocSearch finds documents and wiki pages the owner can read (including documents shared with them outside their
// own Drive) by slicing POST /open-apis/search/v2/doc_wiki/search into bounded open_time windows on both doc_filter
// and wiki_filter. Using open_time avoids unfiltered empty-query search returning 0 or truncating on enterprise
// tenants, while excluding tenant-wide public documents the owner never opened. The first pass walks backward in
// docSearchWindow slices while hits arrive, widens to docSearchEmptyWindow after an empty window, and stops after
// docSearchEmptyStop consecutive empty windows or docSearchMaxLookback; later passes read the incremental open_time
// window from the previous watermark less editOverlap. If the platform rejects a persisted or mid-run page_token as
// invalid or expired, that token is discarded and pagination restarts from page 1 of the current window and phase
// (already-indexed documents cost only an index lookup). Other search failures keep the cursor where it was; a 0-hit
// pass records explicit telemetry (LastHits, WindowsChecked, ZeroRuns) in the cursor.
func (r *run) readDocSearch(ctx context.Context) error {
	const resource = larksyncwire.ResDocSearch
	var prog docSearchProgress
	if raw := r.cursors[resource]; raw != "" {
		_ = json.Unmarshal([]byte(raw), &prog)
	}
	save := func(p docSearchProgress) {
		raw, _ := json.Marshal(p)
		r.moveCursor(resource, string(raw))
	}
	if prog.Version < searchProgressV2 {
		// Upgrade legacy unfiltered empty-query cursors into a fresh v2 time-windowed backfill while preserving
		// zero-run history and newest timestamp; already-indexed documents cost only an index lookup.
		prog = docSearchProgress{
			Version:  searchProgressV2,
			Newest:   prog.Newest,
			ZeroRuns: prog.ZeroRuns,
		}
	}
	phaseCount := 1
	if r.owner != "" {
		phaseCount = 2
	}
	if !prog.Done {
		next := prog
		if next.Started == 0 {
			next.Started = r.start.Unix()
		}
		if next.WindowEnd == 0 {
			next.WindowEnd = next.Started
		}
		if next.Floor == 0 {
			next.Floor = time.Unix(next.Started, 0).Add(-docSearchMaxLookback).Unix()
		}
		for pages := 0; next.WindowEnd > next.Floor && next.EmptyWindows < docSearchEmptyStop; {
			windowSec := int64(docSearchWindow / time.Second)
			if next.EmptyWindows > 0 {
				windowSec = int64(docSearchEmptyWindow / time.Second)
			}
			winStart := max(next.WindowEnd-windowSec, next.Floor)
			restarted := false
			for next.Phase < phaseCount {
				if r.overBudget() || pages >= docSearchPagesMost {
					r.partial = true
					next.LastRunAt = r.start.Unix()
					save(next)
					return nil
				}
				units, more, tok, err := r.searchDocsWindow(ctx, next.Phase, winStart, next.WindowEnd, next.Page)
				if err != nil {
					if next.Page != "" && !restarted && isStalePageTokenError(err) {
						next.Page = ""
						restarted = true
						continue
					}
					return r.settle(ctx, resource, err)
				}
				pages++
				newest, err := r.searchHits(ctx, next.Phase, units)
				if err != nil {
					return r.settle(ctx, resource, err)
				}
				if r.overBudget() {
					r.partial = true // this page is read again next run: what it read already costs nothing then
					next.LastRunAt = r.start.Unix()
					save(next)
					return nil
				}
				next.WindowHits += len(units)
				next.PassHits += len(units)
				next.Newest = max(next.Newest, newest)
				if more && tok != "" {
					next.Page = tok
					continue
				}
				next.Phase, next.Page = next.Phase+1, ""
				restarted = false
			}
			next.PassWindows++
			if next.WindowHits == 0 {
				next.EmptyWindows++
			} else {
				next.EmptyWindows = 0
			}
			next.WindowEnd = winStart
			next.Phase = 0
			next.Page = ""
			next.WindowHits = 0
		}
		zeroRuns := 0
		if next.PassHits == 0 {
			zeroRuns = next.ZeroRuns + 1
		}
		save(docSearchProgress{
			Version:        searchProgressV2,
			Done:           true,
			Since:          next.Started,
			Newest:         walkCursor(next.Newest, 0, r.start),
			LastRunAt:      r.start.Unix(),
			LastHits:       next.PassHits,
			WindowsChecked: next.PassWindows,
			ZeroRuns:       zeroRuns,
		})
		return nil
	}
	// Incremental pass: single bounded window [Since - editOverlap, Started] across phases.
	inc := prog
	if inc.Started == 0 {
		if inc.Since == 0 {
			inc.Since = inc.Newest
		}
		inc.Started = r.start.Unix()
		inc.Phase = 0
		inc.Page = ""
		inc.PassHits = 0
	}
	winStart := max(inc.Since-int64(editOverlap/time.Second), 0)
	winEnd := inc.Started
	if winEnd < winStart {
		winEnd = winStart
		inc.Started = winEnd
	}
	restarted := false
	for pages := 0; inc.Phase < phaseCount; {
		if r.overBudget() || pages >= docSearchIncPages {
			r.partial = true
			if prog.Started != 0 || inc.Phase > 0 || inc.Page != "" {
				inc.LastRunAt = r.start.Unix()
				save(inc)
			}
			return nil
		}
		units, more, tok, err := r.searchDocsWindow(ctx, inc.Phase, winStart, winEnd, inc.Page)
		if err != nil {
			if inc.Page != "" && !restarted && isStalePageTokenError(err) {
				inc.Page = ""
				restarted = true
				continue
			}
			return r.settle(ctx, resource, err)
		}
		pages++
		seen, err := r.searchHits(ctx, inc.Phase, units)
		if err != nil {
			return r.settle(ctx, resource, err)
		}
		if r.overBudget() {
			r.partial = true
			if prog.Started != 0 || inc.Phase > 0 || inc.Page != "" {
				inc.LastRunAt = r.start.Unix()
				save(inc)
			}
			return nil // this page stopped part way: resume here on the next pass
		}
		inc.PassHits += len(units)
		inc.Newest = max(inc.Newest, seen)
		if more && tok != "" {
			inc.Page = tok
			continue
		}
		inc.Phase, inc.Page = inc.Phase+1, ""
		restarted = false
	}
	zeroRuns := 0
	if inc.PassHits == 0 {
		zeroRuns = prog.ZeroRuns + 1
	}
	save(docSearchProgress{
		Version:        searchProgressV2,
		Done:           true,
		Since:          inc.Started,
		Newest:         inc.Newest,
		LastRunAt:      r.start.Unix(),
		LastHits:       inc.PassHits,
		WindowsChecked: 1,
		ZeroRuns:       zeroRuns,
	})
	return nil
}

// searchDocsWindow asks for one page of documents and wiki pages in [start, end] (Unix seconds), ordered newest edits
// first. Phase 0 filters by open_time (items the owner opened, edited, or commented on); phase 1 filters by
// creator_ids=[owner] + create_time (items created by the owner whose last_open_time may still be 0).
func (r *run) searchDocsWindow(ctx context.Context, phase int, start, end int64, pageTok string) ([]searchUnit, bool, string, error) {
	timeRange := map[string]int64{"start": start, "end": end}
	makeFilter := func() map[string]any {
		if phase == 1 {
			return map[string]any{
				"sort_type":   "EDIT_TIME",
				"creator_ids": []string{r.owner},
				"create_time": timeRange,
			}
		}
		return map[string]any{
			"sort_type": "EDIT_TIME",
			"open_time": timeRange,
		}
	}
	body := map[string]any{
		"query":       "",
		"page_size":   docSearchPageSize,
		"doc_filter":  makeFilter(),
		"wiki_filter": makeFilter(),
	}
	if pageTok != "" {
		body["page_token"] = pageTok
	}
	var data struct {
		page
		ResUnits []searchUnit `json:"res_units"`
	}
	err := r.sess.getJSON(ctx, request{family: famDocSearch, op: "search documents", method: "POST", path: "/open-apis/search/v2/doc_wiki/search", body: body}, &data)
	return data.ResUnits, data.HasMore, data.PageToken, err
}

// searchHits reads the documents of one page of results and says the newest edit among them.
// Phase 0 (open_time) tags documents as viewed (plus authored when owner_id/creator_id matches the binding owner);
// phase 1 (creator_ids=[owner] + create_time) tags documents as authored.
func (r *run) searchHits(ctx context.Context, phase int, units []searchUnit) (int64, error) {
	const resource, entry = larksyncwire.ResDocSearch, larksyncwire.EntryDocSearch
	var newest int64
	for _, u := range units {
		if r.overBudget() {
			return newest, nil
		}
		var m searchMeta
		_ = json.Unmarshal(u.Meta, &m)
		edited := looseUnix(m.UpdateTime)
		if edited == 0 {
			edited = looseUnix(m.EditTime)
		}
		newest = max(newest, edited)
		title := strings.NewReplacer("<h>", "", "</h>", "").Replace(cmpString(u.TitleHL, u.Title))
		r.learnWebHost(m.URL)
		typ, token := strings.ToLower(m.DocTypes), cmpString(m.ObjToken, m.Token)
		lt, lk, linked := docLinkFromURL(m.URL)
		switch {
		case linked && lt == "wiki":
			typ, token = "wiki", lk // a wiki node: resolved to the document it holds
		case linked && (typ == "" || token == ""):
			typ, token = cmpString(typ, lt), cmpString(token, lk)
		case strings.EqualFold(u.EntityType, "WIKI") && m.ObjToken == "":
			typ = "wiki"
		}
		if token == "" {
			continue
		}
		var sigs []string
		if phase == 1 {
			sigs = []string{kbwire.SignalAuthored}
		} else {
			sigs = []string{kbwire.SignalViewed}
			if r.isOwner(m.OwnerID) || r.isOwner(m.CreatorID) {
				sigs = append(sigs, kbwire.SignalAuthored)
			}
		}
		sigs = kbwire.CanonicalSignals(sigs)
		var err error
		switch {
		case typ == "minutes":
			r.leads = append(r.leads, minuteLead{token: token, url: m.URL, resource: resource, entry: entry})
		case typ == "folder":
			err = r.walkSharedFolder(ctx, token, sigs)
		case typ == "wiki":
			err = r.searchWikiHit(ctx, token, m.URL, title, sigs)
		case docType(typ):
			err = r.consider(ctx, resource, entry, docCandidate{objToken: token, objType: typ, title: title, url: m.URL, edited: edited, signals: sigs})
		}
		if err != nil {
			return newest, err
		}
	}
	return newest, nil
}

// walkSharedFolder reads a folder search found (shared with the owner, often): everything in it, however old, a
// document already held at its revision costing only the index's answer. A folder the owner may see but not list
// (code 1061004 and the like) is passed over: the documents in it they can read are search hits of their own, and
// one such folder must not fail the whole search every run.
func (r *run) walkSharedFolder(ctx context.Context, folder string, signals []string) error {
	w := &driveWalk{resource: larksyncwire.ResDocSearch, entry: larksyncwire.EntryDocSearch, signals: kbwire.CanonicalSignals(signals)}
	if err := r.walkFolder(ctx, w, folder, driveDepthMost-sharedFolderDepth+1); err != nil && passing(err) {
		return err
	}
	return nil
}

// searchWikiHit reads the document behind a wiki node search found: the node is resolved to its obj_token (one call,
// cached for the run), so it is the same document the wiki walk or a message link reads.
func (r *run) searchWikiHit(ctx context.Context, node, u, title string, signals []string) error {
	const resource, entry = larksyncwire.ResDocSearch, larksyncwire.EntryDocSearch
	info, ok := r.wikiNodes[node]
	if !ok {
		var data struct {
			Node struct {
				ObjToken    string `json:"obj_token"`
				ObjType     string `json:"obj_type"`
				Title       string `json:"title"`
				Owner       string `json:"owner"`
				Creator     string `json:"creator"`
				ObjEditTime string `json:"obj_edit_time"`
			} `json:"node"`
		}
		err := r.sess.getJSON(ctx, request{family: famWiki, op: "get wiki node", path: "/open-apis/wiki/v2/spaces/get_node", query: map[string]string{"token": node}}, &data)
		if err != nil {
			if passing(err) {
				return err
			}
			r.recordUnreadableDoc(resource, entry, node, "wiki", node, u, unreadableReason(err), signals...)
			return nil
		}
		info = wikiNodeInfo{
			objToken: data.Node.ObjToken,
			objType:  strings.ToLower(data.Node.ObjType),
			title:    data.Node.Title,
			owner:    strings.TrimSpace(data.Node.Owner),
			creator:  strings.TrimSpace(data.Node.Creator),
			edited:   parseUnix(data.Node.ObjEditTime),
		}
		r.wikiNodes[node] = info
	}
	switch {
	case info.objToken == "":
		return nil
	case info.objType == "minutes":
		r.leads = append(r.leads, minuteLead{token: info.objToken, url: u, resource: resource, entry: entry})
		return nil
	case !docType(info.objType):
		return nil
	}
	if u == "" {
		u = r.wikiURL(node)
	}
	sigs := slices.Clone(signals)
	if info.personal || r.isOwner(info.owner) || r.isOwner(info.creator) {
		sigs = append(sigs, kbwire.SignalAuthored)
	}
	return r.consider(ctx, resource, entry, docCandidate{
		objToken: info.objToken,
		objType:  info.objType,
		title:    cmpString(info.title, title),
		url:      u,
		alias:    node,
		edited:   info.edited,
		signals:  kbwire.CanonicalSignals(sigs),
	})
}

// looseUnix reads a time a search result gives as a number or text, in seconds or milliseconds; 0 when it cannot.
func looseUnix(raw json.RawMessage) int64 {
	s := strings.Trim(strings.TrimSpace(string(raw)), `"`)
	if s == "" || s == "null" {
		return 0
	}
	v, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		if t, terr := time.Parse(time.RFC3339, s); terr == nil {
			return t.Unix()
		}
		return 0
	}
	if v > 1e11 {
		v /= 1000
	}
	return v
}

// minuteSearchProgress is the minutes_search cursor: how far the time-windowed first complete pass got (WindowEnd,
// Phase, Page) and, once Done, the creation-time watermark (Since) for incremental passes, plus diagnostic counters so
// 0-hit passes stay visible.
//
// Phases within each bounded create_time window:
//   - 0: create_time window alone (all minutes visible to the user in that window)
//   - 1: owner_ids=[owner] + create_time window
//   - 2: participant_ids=[owner] + create_time window
type minuteSearchProgress struct {
	Version        int    `json:"v,omitempty"`
	Done           bool   `json:"done,omitempty"`
	WindowEnd      int64  `json:"window_end,omitempty"`
	Floor          int64  `json:"floor,omitempty"`
	Phase          int    `json:"phase,omitempty"`
	Page           string `json:"page,omitempty"`
	EmptyWindows   int    `json:"empty_windows,omitempty"`
	WindowHits     int    `json:"window_hits,omitempty"`
	Since          int64  `json:"since,omitempty"`
	Started        int64  `json:"started,omitempty"`
	LastRunAt      int64  `json:"last_run_at,omitempty"`
	LastHits       int    `json:"last_hits"`
	WindowsChecked int    `json:"windows_checked,omitempty"`
	ZeroRuns       int    `json:"zero_runs,omitempty"`
	PassHits       int    `json:"pass_hits,omitempty"`
	PassWindows    int    `json:"pass_windows,omitempty"`
}

// readMinuteSearch lists accessible minutes in bounded create_time windows (newest first) and reads each with its
// transcript, keyed by its token like a linked one. Every request carries an explicit create_time window so enterprise
// tenants never receive empty results from unfiltered queries. Within each window, phase 0 queries the time window
// alone (catching minutes visible or shared with the owner beyond strict owner/participant attribution), and when the
// owner's open_id is known, phases 1 and 2 also query owner_ids and participant_ids (deduplicated per run so each
// minute is fetched once). The first pass walks backward across runs in minuteSearchWindow slices; later passes read
// [Since - minuteSearchOverlap, start]. If the platform rejects a persisted or mid-run page_token as invalid or
// expired, that token is discarded and pagination restarts from page 1 of the current window and phase (already-indexed
// minutes cost only an index lookup). Other listing failures keep the cursor where it was; a 0-hit pass records
// explicit diagnostic counts in the cursor.
func (r *run) readMinuteSearch(ctx context.Context) error {
	const resource = larksyncwire.ResMinuteSearch
	var prog minuteSearchProgress
	if raw := r.cursors[resource]; raw != "" {
		_ = json.Unmarshal([]byte(raw), &prog)
	}
	save := func(p minuteSearchProgress) {
		raw, _ := json.Marshal(p)
		r.moveCursor(resource, string(raw))
	}
	if prog.Version < searchProgressV2 {
		prog = minuteSearchProgress{
			Version:  searchProgressV2,
			ZeroRuns: prog.ZeroRuns,
		}
	}
	phaseCount := 1
	if r.owner != "" {
		phaseCount = 3
	}
	readHits := func(items []minuteHit) (bool, error) {
		keys := make([]string, 0, len(items))
		for _, it := range items {
			keys = append(keys, larksyncwire.KeyMinute+it.token)
		}
		if err := r.lookup(ctx, keys...); err != nil {
			return false, err
		}
		for i, it := range items {
			if r.overBudget() {
				return true, nil
			}
			if err := r.readMinute(ctx, resource, keys[i], minuteLead{token: it.token, url: it.url, resource: resource, entry: larksyncwire.EntryMinuteSearch}); err != nil {
				return false, err
			}
		}
		return false, nil
	}

	if !prog.Done {
		next := prog
		if next.Started == 0 {
			next.Started = r.start.Unix()
		}
		if next.WindowEnd == 0 {
			next.WindowEnd = next.Started
		}
		if next.Floor == 0 {
			next.Floor = time.Unix(next.Started, 0).Add(-minuteSearchLookback).Unix()
		}
		for pages := 0; next.WindowEnd > next.Floor && next.EmptyWindows < minuteSearchEmpty; {
			windowSec := int64(minuteSearchWindow / time.Second)
			if next.EmptyWindows > 0 {
				windowSec = int64(minuteSearchEmptyWindow / time.Second)
			}
			winStart := max(next.WindowEnd-windowSec, next.Floor)
			restarted := false
			for next.Phase < phaseCount {
				if r.overBudget() || pages >= minuteSearchPages {
					r.partial = true
					next.LastRunAt = r.start.Unix()
					save(next)
					return nil
				}
				items, more, tok, err := r.searchMinutesWindow(ctx, next.Phase, winStart, next.WindowEnd, next.Page)
				if err != nil {
					if next.Page != "" && !restarted && isStalePageTokenError(err) {
						next.Page = ""
						restarted = true
						continue
					}
					return r.settle(ctx, resource, err)
				}
				pages++
				over, err := readHits(items)
				if err != nil {
					return r.settle(ctx, resource, err)
				}
				if over || r.overBudget() {
					r.partial = true
					next.LastRunAt = r.start.Unix()
					save(next) // this page again next run; what it read is held by then
					return nil
				}
				next.WindowHits += len(items)
				next.PassHits += len(items)
				if more && tok != "" {
					next.Page = tok
					continue
				}
				next.Phase, next.Page = next.Phase+1, ""
				restarted = false
			}
			next.PassWindows++
			if next.WindowHits == 0 {
				next.EmptyWindows++
			} else {
				next.EmptyWindows = 0
			}
			next.WindowEnd = winStart
			next.Phase = 0
			next.Page = ""
			next.WindowHits = 0
		}
		zeroRuns := 0
		if next.PassHits == 0 {
			zeroRuns = next.ZeroRuns + 1
		}
		save(minuteSearchProgress{
			Version:        searchProgressV2,
			Done:           true,
			Since:          next.Started,
			LastRunAt:      r.start.Unix(),
			LastHits:       next.PassHits,
			WindowsChecked: next.PassWindows,
			ZeroRuns:       zeroRuns,
		})
		return nil
	}

	// Incremental pass: single bounded window [Since - overlap, start] across phases.
	inc := prog
	if inc.Started == 0 {
		inc.Started = r.start.Unix()
		inc.Phase = 0
		inc.Page = ""
		inc.PassHits = 0
	}
	winStart := max(inc.Since-int64(minuteSearchOverlap/time.Second), 0)
	winEnd := inc.Started
	if winEnd < winStart {
		winEnd = winStart
		inc.Started = winEnd
	}
	restarted := false
	for pages := 0; inc.Phase < phaseCount; {
		if r.overBudget() || pages >= minuteSearchPages {
			r.partial = true
			if prog.Started != 0 || inc.Phase > 0 || inc.Page != "" {
				inc.LastRunAt = r.start.Unix()
				save(inc)
			}
			return nil
		}
		items, more, tok, err := r.searchMinutesWindow(ctx, inc.Phase, winStart, winEnd, inc.Page)
		if err != nil {
			if inc.Page != "" && !restarted && isStalePageTokenError(err) {
				inc.Page = ""
				restarted = true
				continue
			}
			return r.settle(ctx, resource, err)
		}
		pages++
		over, err := readHits(items)
		if err != nil {
			return r.settle(ctx, resource, err)
		}
		if over || r.overBudget() {
			r.partial = true
			if prog.Started != 0 || inc.Phase > 0 || inc.Page != "" {
				inc.LastRunAt = r.start.Unix()
				save(inc)
			}
			return nil
		}
		inc.PassHits += len(items)
		if more && tok != "" {
			inc.Page = tok
			continue
		}
		inc.Phase, inc.Page = inc.Phase+1, ""
		restarted = false
	}
	zeroRuns := 0
	if inc.PassHits == 0 {
		zeroRuns = prog.ZeroRuns + 1
	}
	save(minuteSearchProgress{
		Version:        searchProgressV2,
		Done:           true,
		Since:          inc.Started,
		LastRunAt:      r.start.Unix(),
		LastHits:       inc.PassHits,
		WindowsChecked: 1,
		ZeroRuns:       zeroRuns,
	})
	return nil
}

type minuteHit struct{ token, url string }

// searchMinutesWindow asks for one page of minutes created in [start, end] (Unix seconds) for phase
// (0: create_time only, 1: owner_ids + create_time, 2: participant_ids + create_time).
func (r *run) searchMinutesWindow(ctx context.Context, phase int, start, end int64, pageTok string) ([]minuteHit, bool, string, error) {
	filter := map[string]any{
		"create_time": map[string]string{
			"start_time": time.Unix(start, 0).UTC().Format(time.RFC3339),
			"end_time":   time.Unix(end, 0).UTC().Format(time.RFC3339),
		},
	}
	switch phase {
	case 1:
		filter["owner_ids"] = []string{r.owner}
	case 2:
		filter["participant_ids"] = []string{r.owner}
	}
	q := map[string]string{"page_size": strconv.Itoa(minuteSearchPage), "user_id_type": "open_id"}
	if pageTok != "" {
		q["page_token"] = pageTok
	}
	var data struct {
		page
		Items []struct {
			Token    string `json:"token"`
			MetaData struct {
				AppLink string `json:"app_link"`
			} `json:"meta_data"`
		} `json:"items"`
	}
	err := r.sess.getJSON(ctx, request{family: famMinuteSearch, op: "search minutes", method: "POST", path: "/open-apis/minutes/v1/minutes/search", query: q,
		body: map[string]any{"filter": filter, "sorter": "create_time_desc"}}, &data)
	var hits []minuteHit
	for _, it := range data.Items {
		if it.Token != "" {
			hits = append(hits, minuteHit{token: it.Token, url: it.MetaData.AppLink})
		}
	}
	return hits, data.HasMore, data.PageToken, err
}

// isStalePageTokenError reports whether err is an open-platform rejection of an expired or invalid search page_token.
// Only ErrKindOther rejections that name page_token alongside an invalid/expired signal qualify so auth, scope, rate
// limit, transient, and unrelated parameter errors keep their normal handling.
func isStalePageTokenError(err error) bool {
	e := asSyncError(err)
	if e == nil || e.Kind != larksyncwire.ErrKindOther {
		return false
	}
	msg := strings.ToLower(e.Msg)
	hasPageToken := strings.Contains(msg, "page_token") ||
		strings.Contains(msg, "page token") ||
		strings.Contains(msg, "pagetoken")
	if !hasPageToken {
		return false
	}
	return strings.Contains(msg, "invalid") ||
		strings.Contains(msg, "expir") ||
		strings.Contains(msg, "illegal") ||
		strings.Contains(msg, "outdated") ||
		strings.Contains(msg, "stale") ||
		strings.Contains(msg, "not found") ||
		strings.Contains(msg, "new search")
}
