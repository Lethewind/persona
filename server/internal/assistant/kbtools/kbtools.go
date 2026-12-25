package kbtools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/kbgraph"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/meetingtools"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// The tools on the knowledge base, which is the assistant's own (kb_*, internal/assistant/knowledge): kb_search,
// kb_list, kb_get and kb_update. The arguments, the rules and what the model reads are here.

// kbSearchBudget is the per-call search ceiling; a variable so focused tests can expire admission without holding a
// real search slot for 30 seconds.
var kbSearchBudget = kb.ForegroundSearchBudget

// ---- kb_* (prompts/mcp/kb) ----

// Tool runs the kb tool name (kb_search, kb_list, kb_get or kb_update) with args, and is what the model reads of it.
func (c *Component) Tool(ctx context.Context, name string, args json.RawMessage) (string, error) {
	e, err := c.host.Knowledge(ctx)
	if err != nil {
		return "", err
	}
	scope, scoped := ScopeOf(ctx)
	switch name {
	case "kb_graph":
		if scoped {
			return "", fmt.Errorf("unknown tool %s", name)
		}
		outward := c.host.OutwardReader(ctx)
		allowEntity := meetingtools.KBEntityAllow(ctx, e, kb.KindProject, outward, knowledge.DocSensitive)
		return kbgraph.Run(ctx, e, args, outward, allowEntity)
	case "kb_search":
		a := struct {
			Query    string `json:"query"`
			Kind     string `json:"kind"`
			Messages *bool  `json:"messages"`
			Limit    int    `json:"limit"`
		}{}
		_ = json.Unmarshal(args, &a)
		if a.Limit <= 0 {
			a.Limit = 40
		}
		messages, limit := a.Messages == nil || *a.Messages, min(a.Limit, 200)
		var skipPath func(rel string) bool
		var scrubText func(rel, raw string) string
		if scoped {
			messages = false
			a.Kind = strings.TrimSpace(a.Kind)
			if !scope.Active() || (a.Kind != "" && !AllowsKind(a.Kind)) {
				l := c.host.Lang(ctx)
				empty := i18n.T(l, "assistant-kb_tools.search_empty_no_query")
				if strings.TrimSpace(a.Query) != "" {
					empty = i18n.T(l, "assistant-kb_tools.search_empty", i18n.Args{"query": a.Query})
				}
				header, err := json.Marshal(map[string]any{
					"total_candidates": 0, "matched_bodyless": []string{}, "truncated_by_limit": false,
					"stop_reason": kbwire.SearchStopComplete, "stop_cause": kbwire.SearchCauseNone,
					"index_ready": kb.SearchIndexed && e.Store.SearchIndexReadyCached(), "sync_warnings": []map[string]any{},
				})
				if err != nil {
					return "", fmt.Errorf("encode search coverage: %w", err)
				}
				return string(header) + "\n" + empty, nil
			}
			skipPath = scope.SkipPath(e)
			scrubText = func(rel, raw string) string {
				return kb.ScrubSearchText(rel, raw, func(k, id string) bool { return scope.Allows(e, k, id) })
			}
		} else {
			if c.host.OutwardReader(ctx) || meetingtools.IsRoomScope(ctx) {
				skipPath = kb.DocSkipPath(e, knowledge.DocSensitive)
			}
			if meetingtools.IsRoomScope(ctx) {
				skipPath = meetingtools.SkipKBPath(e, skipPath)
			}
			if a.Kind != "" && !knowledge.RPCKind(a.Kind) {
				return "", fmt.Errorf("kind %q: one of projects, chats, people, docs, meetings, events, recordings, topics", a.Kind)
			}
		}
		skips := c.profileSkip(ctx)
		if scoped && len(skips) == 0 {
			skips = []func(string) bool{kb.PrivateProfileLine}
		}
		searchCtx, cancelSearch := context.WithTimeout(ctx, kbSearchBudget)
		var (
			out           string
			total         int
			hitCount      int
			ids           []string
			truncated     bool
			aliasExpanded bool
			partial       bool
			stopReason    string
			stopCause     string
		)
		switch {
		case scoped:
			out, total, hitCount, ids, truncated, aliasExpanded, partial, stopReason, stopCause, err = e.SearchCoverageScopedContextOutcome(searchCtx, a.Query, a.Kind, messages, limit, skipPath, scrubText, skips...)
		case len(skips) != 0: // profileSkip: the fixed outward policy
			out, total, hitCount, ids, truncated, aliasExpanded, partial, stopReason, stopCause, err = e.SearchOutwardCoverageContextOutcome(searchCtx, a.Query, a.Kind, messages, limit, skipPath)
		default:
			out, total, hitCount, ids, truncated, aliasExpanded, partial, stopReason, stopCause, err = e.SearchCoverageContextOutcome(searchCtx, a.Query, a.Kind, messages, limit, skipPath, skips...)
		}
		parentErr := ctx.Err()
		cancelSearch()
		if err != nil { // ended while waiting for a scan slot
			if parentErr == nil && errors.Is(err, context.DeadlineExceeded) {
				return "", errors.New(i18n.T(c.host.Lang(ctx), "assistant-kb_tools.search_queue_timeout"))
			}
			return "", err
		}
		if parentErr != nil {
			return "", parentErr
		}
		return c.formatSearchToolOutput(ctx, a.Query, out, total, hitCount, ids, truncated, aliasExpanded, partial,
			kb.SearchIndexed && e.Store.SearchIndexReadyCached(), stopReason, stopCause)
	case "kb_list":
		var a struct {
			Kind, Tag         string
			IncludeProvenance bool     `json:"include_provenance,omitempty"`
			BodyState         []string `json:"body_state,omitempty"`
			IncludeUntitled   bool     `json:"include_untitled,omitempty"`
			Group             string   `json:"group,omitempty"`
			Limit             int
		}
		if err := json.Unmarshal(args, &a); err != nil || !kbwire.ValidBodyFilter(a.BodyState) || (a.Group != "" && a.Group != "domain") {
			return "", fmt.Errorf("invalid kb_list parameters")
		}
		if a.Limit <= 0 {
			a.Limit = 30
		}
		if scoped {
			a.Kind = strings.TrimSpace(a.Kind)
			if !scope.Active() || !AllowsKind(a.Kind) {
				return i18n.T(c.host.Lang(ctx), "assistant-kb_tools.list_empty"), nil
			}
			a.IncludeProvenance = false
			a.IncludeUntitled = false
			a.Group = ""
		}
		items := e.ListForTool(a.Kind, a.Tag, a.IncludeUntitled, a.BodyState, a.IncludeProvenance)
		if scoped {
			filtered := items[:0]
			for _, it := range items {
				if scope.Allows(e, a.Kind, it.ID) {
					filtered = append(filtered, it)
				}
			}
			items = filtered
		} else {
			if c.host.OutwardReader(ctx) || meetingtools.IsRoomScope(ctx) {
				filtered := items[:0]
				for _, it := range items {
					if !knowledge.DocSensitive(it.Sensitive, it.Category) {
						filtered = append(filtered, it)
					}
				}
				items = filtered
			}
			if meetingtools.IsRoomScope(ctx) {
				items = meetingtools.FilterRoomKBItems(e, a.Kind, items)
			}
		}
		var recordingInfo map[string]string
		if a.Kind == kb.KindRecording {
			recordingInfo = make(map[string]string)
			items = c.recordingLines(ctx, e, items, a.Limit, recordingInfo)
		}
		if len(items) > a.Limit {
			items = items[:a.Limit]
		}
		if a.Kind == kb.KindMeeting || a.Kind == kb.KindEvent { // when it is (or was), so "last week's" can be told
			loc := c.host.Location(ctx)
			for i, x := range items {
				if !x.Updated.IsZero() {
					items[i].Extra = strings.TrimSpace(x.Updated.In(loc).Format("2006-01-02 15:04") + " " + x.Extra)
				}
			}
		}
		if len(items) == 0 {
			return i18n.T(c.host.Lang(ctx), "assistant-kb_tools.list_empty"), nil
		}
		var b strings.Builder
		lang := c.host.Lang(ctx)
		writeRows := func(rows []kb.Entry) {
			for _, x := range rows {
				var rank string
				if (a.Kind != kb.KindTopic && a.Kind != kb.KindPerson) || x.Importance != "" || x.Relevance != 0 {
					rank = c.host.ListRank(x.Importance, x.Relevance)
				}
				writeListRow(&b, lang, x, rank, recordingInfo[x.ID], a.IncludeProvenance)
			}
		}
		if a.Group == "domain" && a.Kind == kb.KindTopic {
			for _, group := range e.GroupTopicsByDomain(items) {
				title := group.AncestorTitle()
				switch {
				case group.IsUncategorized():
					title = i18n.T(lang, "assistant-kb_tools.domain_uncategorized")
				case group.HasDomain():
					title = group.DomainDisplayName(string(lang))
				}
				rows := group.Entries()
				title = textfmt.ClipBytes(listField(title), 270)
				fmt.Fprintf(&b, "## %s (%d)\n", title, len(rows))
				writeRows(rows)
			}
			return b.String(), nil
		}
		writeRows(items)
		return b.String(), nil
	case "kb_get":
		var a struct {
			Kind        string `json:"kind"`
			ID          string `json:"id"`
			Path        string `json:"path"` // not in the schema: a kb_search path the model sent (#36517)
			Section     string `json:"section"`
			From        string `json:"from"`
			To          string `json:"to"`
			RecentChars *int   `json:"recent_chars"`
			Limit       int    `json:"limit"`
			MaxBytes    int    `json:"max_bytes"`
			Offset      int    `json:"offset"`
		}
		const params = "kind*, id*, section, from, to, recent_chars, limit, max_bytes, offset"
		if err := knowledge.DecodeParams(name, args, &a); err != nil {
			return "", fmt.Errorf("%w\nparams: %s", err, params)
		}
		if scoped {
			if hasUnsafePathRef(a.ID) || hasUnsafePathRef(a.Path) {
				ref := strings.TrimSpace(a.ID)
				if ref == "" {
					ref = strings.TrimSpace(a.Path)
				}
				return "", fmt.Errorf("%s/%s: %w", strings.TrimSpace(a.Kind), ref, kb.ErrNotFound)
			}
			if a.Kind, a.ID, a.Section, err = kbGetRef(a.Kind, a.ID, a.Path, a.Section); err != nil || a.ID == "" {
				return "", fmt.Errorf("%s/%s: %w", strings.TrimSpace(a.Kind), strings.TrimSpace(a.ID), kb.ErrNotFound)
			}
			if !scope.Active() || !AllowsKind(a.Kind) {
				return "", fmt.Errorf("%s/%s: %w", a.Kind, a.ID, kb.ErrNotFound)
			}
			return knowledge.RenderScopedKBGetTool(
				e, a.Kind, a.ID, a.Section, a.Limit, a.MaxBytes, a.Offset,
				func(k, id string) bool { return scope.Allows(e, k, id) },
				c.host.Location(ctx), c.host.Lang(ctx),
			)
		}
		if a.Kind, a.ID, a.Section, err = kbGetRef(a.Kind, a.ID, a.Path, a.Section); err != nil {
			return "", fmt.Errorf("%w\nparams: %s", err, params)
		}
		if a.ID == "" {
			return "", fmt.Errorf("kb_get requires id\nparams: %s", params)
		}
		outward := c.host.OutwardReader(ctx) || meetingtools.IsRoomScope(ctx)
		allowEntity := meetingtools.KBEntityAllow(ctx, e, a.Kind, outward, knowledge.DocSensitive)
		keyPeople, selfPeople := relationGetPeople(ctx, e, a.Kind, a.ID, outward, allowEntity)
		return knowledge.RenderKBGetTool(
			e, a.Kind, a.ID, a.Section, a.From, a.To, a.RecentChars,
			a.Limit, a.MaxBytes, a.Offset, outward, allowEntity, c.host.Location(ctx), c.host.Lang(ctx),
			func(id string, m *kb.Minutes) string { return c.host.MinutesActionLines(ctx, id, m) },
			func(id string, rc *kb.DayRecap) string { return c.host.RecapActionLines(ctx, id, rc) },
			func(kind, id string) string { return c.recordingsAt(ctx, e, kind, id) },
			keyPeople, selfPeople,
		)
	case "kb_relations":
		if scoped {
			return "", fmt.Errorf("unknown tool %s", name)
		}
		return c.relationTool(ctx, e, args)
	case "kb_update":
		if scoped {
			return "", fmt.Errorf("unknown tool %s", name)
		}
		if e.Store.ReadOnly() {
			return "", kb.ErrReadOnly
		}
		var a struct {
			Kind string `json:"kind"`
			ID   string `json:"id"`
			kb.UserUpdate
		}
		if err := knowledge.DecodeParams(name, args, &a); err != nil {
			return "", err
		}
		if err := kb.ValidateTimelineAckPayload(args); err != nil {
			return "", err
		}
		if a.AckTimelineThrough == nil && a.LockLists == nil { // a removal keeps out just that link; locking a whole list is the user's choice in the app
			a.LockLists = new(false)
		}
		if err := c.host.CheckWrite(ctx, args); err != nil {
			return "", err
		}
		if inspect := WriteInspectOf(ctx); inspect != nil {
			if text := UpdateWriteText(args); text != "" {
				cats, err := inspect(text)
				if err != nil {
					return "", err
				}
				a.SensitiveCategories = cats
			}
		}
		// A conversation that writes to other people may be steered by what they wrote, and one the root marked is not
		// the owner's at all (requestrole.NotOwner): neither can ask for a rewrite now, and their merges wait for the rewrite
		// cooldown (kb.UserUpdate.NotOwner).
		a.NotOwner = c.host.OutwardReader(ctx) || requestrole.NotOwner(ctx)
		retireRequested := len(a.RetireMemory) > 0
		retireReport := ""
		if retireRequested {
			retireReport, err = c.retireMemory(ctx, e, a.Kind, a.ID, a.UserUpdate)
			if err != nil {
				return "", err
			}
		}
		a.RetireMemory = nil // the tombstones are written above; ApplyUser handles entity fields only
		if retireRequested && !kbUpdateHasOtherFields(args) {
			if len(a.SensitiveCategories) > 0 {
				if _, err := e.ApplyUser(a.Kind, a.ID, kb.UserUpdate{SensitiveCategories: a.SensitiveCategories, NotOwner: a.NotOwner}); err != nil {
					return retireReport, &mixedRetireFieldError{retireReport: retireReport, fieldErr: err}
				}
				retireReport += "\nMarked sensitive categories: " + strings.Join(a.SensitiveCategories, ", ") + "."
			}
			return retireReport, nil
		}
		ignored := kb.UserUnsupported(a.Kind, a.UserUpdate)
		var undo *kb.UserUpdate
		if a.Kind == kb.KindProject {
			undo = e.TreeUndo(a.ID, a.UserUpdate)
		}
		id, err := e.ApplyUser(a.Kind, a.ID, a.UserUpdate)
		if err != nil {
			// The tombstones are already durable. The root turns a non-nil tool error into the model-visible failure
			// text from err.Error(), so carry the retire receipt on the error instead of dropping it (S4): the model
			// still learns exactly which records were retired and can retry only the field update.
			if retireReport != "" {
				return retireReport, &mixedRetireFieldError{retireReport: retireReport, fieldErr: err}
			}
			return "", err
		}
		if a.Unmerge {
			return "Unmerged " + a.Kind + "/" + id + ".", nil
		}
		out := "Saved " + a.Kind + "/" + id + "."
		if len(a.SensitiveCategories) > 0 {
			out += "\nMarked sensitive categories: " + strings.Join(a.SensitiveCategories, ", ") + "."
		}
		if retireReport != "" {
			out = retireReport + "\n" + out
		}
		for _, f := range ignored { // said, so the model does not take a dropped field for written
			out += "\nNot saved: " + f.Field + " (" + f.Reason + ")."
		}
		if a.Kind == kb.KindProject && (a.Parent != nil || a.Milestones != nil || a.Milestone != nil) {
			out += knowledge.ProjectTreeSaved(e, id, undo)
		}
		return out, nil
	}
	return "", fmt.Errorf("unknown tool %s", name)
}

// formatSearchToolOutput renders the coverage header and the text the model reads. Only a completed search may use
// the ordinary no-match wording; every other stop with no rendered hits says that coverage is incomplete.
func (c *Component) formatSearchToolOutput(ctx context.Context, query, out string, total, hitCount int, ids []string,
	truncated, aliasExpanded, partial, indexReady bool, stopReason, stopCause string,
) (string, error) {
	stopReason = kbwire.NormalizeSearchStop(stopReason)
	if stopCause == "" {
		if stopReason == kbwire.SearchStopComplete {
			stopCause = kbwire.SearchCauseNone
		} else {
			stopCause = kbwire.SearchCauseUnknown
		}
	} else {
		stopCause = kbwire.NormalizeSearchCause(stopCause)
	}
	incomplete := kbwire.SearchStopIsIncomplete(stopReason)
	zeroIncomplete := hitCount == 0 && stopReason != kbwire.SearchStopComplete
	partial = partial || incomplete || zeroIncomplete
	if zeroIncomplete {
		// Notices such as [skipped] extra-directory warnings must not mask the fact that no complete empty answer
		// was obtained. With no displayed hit there is nothing for the general partial-results sentence to describe.
		out = i18n.T(c.host.Lang(ctx), "assistant-kb_tools.search_incomplete_empty")
	} else if out == "" {
		l := c.host.Lang(ctx)
		if stopReason == kbwire.SearchStopComplete && strings.TrimSpace(query) == "" {
			out = i18n.T(l, "assistant-kb_tools.search_empty_no_query")
		} else if stopReason == kbwire.SearchStopComplete {
			out = i18n.T(l, "assistant-kb_tools.search_empty", i18n.Args{"query": query})
		} else {
			out = i18n.T(l, "assistant-kb_tools.search_incomplete_empty")
		}
	}
	if partial && hitCount > 0 {
		out += "\n" + i18n.T(c.host.Lang(ctx), "assistant-kb_tools.search_partial")
	}
	headerFields := map[string]any{
		"total_candidates": total, "matched_bodyless": ids, "truncated_by_limit": truncated,
		"stop_reason": stopReason, "stop_cause": stopCause,
		"index_ready": indexReady, "sync_warnings": c.warnings(ctx),
	}
	if partial {
		headerFields["partial"] = true
	}
	if aliasExpanded {
		headerFields["alias_expanded"] = true
	}
	header, err := json.Marshal(headerFields)
	if err != nil {
		return "", fmt.Errorf("encode search coverage: %w", err)
	}
	return string(header) + "\n" + out, nil
}

// kbUpdateHasOtherFields reports whether the kb_update payload carries any field besides kind, id and
// retire_memory, so a retire-only call does not also run the empty entity update.
func kbUpdateHasOtherFields(args json.RawMessage) bool {
	var fields map[string]json.RawMessage
	if json.Unmarshal(args, &fields) != nil {
		return true // let the strict decoder report the malformed payload
	}
	for key := range fields {
		if key != "kind" && key != "id" && key != "retire_memory" {
			return true
		}
	}
	return false
}

const retireMemoryMaxItems = 10

// retireMemory appends memory_retired tombstones for the requested project records. Authorization is checked once
// before any write; per-id failures are listed as "Not retired" so a batch can retire the records that exist.
func (c *Component) retireMemory(ctx context.Context, e *kb.Engine, kind, id string, u kb.UserUpdate) (string, error) {
	if kind != kb.KindProject {
		return "", errors.New("retire_memory applies only to kind=projects")
	}
	if len(u.RetireMemory) > retireMemoryMaxItems {
		return "", fmt.Errorf("retire_memory accepts at most %d records per call", retireMemoryMaxItems)
	}
	project := e.FindProject(id)
	if project == nil {
		return "", fmt.Errorf("%s: %w", id, kb.ErrNotFound)
	}
	authority, ok := c.host.(CallerAuthority)
	if !ok {
		return "", ErrRetireForbidden
	}
	facts, err := authority.RetireCallerFacts(ctx)
	if err != nil {
		return "", err
	}
	by, err := AuthorizeRetire(project.Slug, facts)
	if err != nil {
		return "", err
	}
	now := time.Now().UTC()
	var retired, already, notRetired []string
	for _, item := range u.RetireMemory {
		id := strings.TrimSpace(item.ID)
		if id == "" {
			notRetired = append(notRetired, "(empty id): no record named")
			continue
		}
		tomb, status, err := e.RetireProjectMemoryDetailed(project.Slug, id, item.Reason, by, now)
		if err != nil {
			notRetired = append(notRetired, fmt.Sprintf("- %s: %v", id, err))
			continue
		}
		switch status {
		case "created":
			line := fmt.Sprintf("- %s -> tombstone %s", id, tomb.ID)
			if text := clipRetireReceiptText(tomb.Conclusion); text != "" {
				line += ": " + text
			}
			retired = append(retired, line)
		case "already":
			already = append(already, fmt.Sprintf("- %s: already retired by %s", id, tomb.ID))
		case "tombstone":
			already = append(already, fmt.Sprintf("- %s: that id is itself a retirement tombstone", id))
		case "hidden":
			already = append(already, fmt.Sprintf("- %s: already hidden by a newer record", id))
		}
	}
	return buildRetireReport(project.Slug, retired, already, notRetired), nil
}

// buildRetireReport renders the per-item retire receipt. The headline counts only tombstones this call newly wrote;
// idempotent no-ops (repeat retire, tombstone id, already-superseded target) are listed separately so they do not
// inflate the retired count.
func buildRetireReport(slug string, retired, already, notRetired []string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Retired %d project memory record(s) in project %q; they no longer reach snapshots or dispatches.",
		len(retired), slug)
	for _, line := range retired {
		b.WriteByte('\n')
		b.WriteString(line)
	}
	if len(already) > 0 {
		b.WriteString("\nAlready retired or hidden (no new tombstone):")
		for _, line := range already {
			b.WriteByte('\n')
			b.WriteString(line)
		}
	}
	if len(notRetired) > 0 {
		b.WriteString("\nNot retired:")
		for _, line := range notRetired {
			b.WriteByte('\n')
			if strings.HasPrefix(line, "- ") {
				b.WriteString(line)
			} else {
				b.WriteString("- ")
				b.WriteString(line)
			}
		}
	}
	return b.String()
}

// mixedRetireFieldError reports that retire tombstones were written but the ordinary entity-field update failed. Its
// message leads with the itemized retire receipt so the model sees the partial success through the error result;
// Unwrap preserves the field error for errors.Is/classification.
type mixedRetireFieldError struct {
	retireReport string
	fieldErr     error
}

func (e *mixedRetireFieldError) Error() string {
	return e.retireReport + "\n\nThe other update was not saved: " + e.fieldErr.Error()
}

func (e *mixedRetireFieldError) Unwrap() error { return e.fieldErr }

func clipRetireReceiptText(text string) string {
	text = strings.Join(strings.Fields(text), " ")
	runes := []rune(text)
	if len(runes) <= 160 {
		return text
	}
	return string(runes[:160]) + "…"
}

func prefix(p, s string) string {
	if s == "" {
		return ""
	}
	return p + s
}

// recordingsAt is what kb_get adds to calendar item kind/id (meetings or events, id as stored): the recordings matched
// to it (kb.Engine.RecordingsAt: by time, as their calendar item or their imported meeting, #8872, or one of its other
// join entries, #28748), which hold its minutes; "" when there are none.
func (c *Component) recordingsAt(ctx context.Context, e *kb.Engine, kind, id string) string {
	var at []kb.Entry
	for _, r := range e.RecordingsAt(kind, id) {
		if meetingtools.IsRoomScope(ctx) && !meetingtools.RoomRecordingAllowed(e, string(r.ID)) {
			continue
		}
		at = append(at, kb.Entry{Kind: kb.KindRecording, ID: string(r.ID), Name: r.Name, Updated: r.StartedAt})
	}
	if len(at) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("\nRecorded at it (kb_get kind=recordings for the minutes and the transcript):\n")
	format := knowledge.RecordingFormatter(e, c.host.OutwardReader(ctx) || meetingtools.IsRoomScope(ctx))
	for _, x := range c.recordingLines(ctx, e, at, 10, nil) {
		if d, err := e.Get(kb.KindRecording, x.ID, 0); err == nil {
			x.Extra += " " + format(d)
		}
		fmt.Fprintf(&b, "- %s · %s %s\n", x.ID, x.Name, x.Extra)
	}
	return b.String()
}

// recordingLines is kb_list's first limit recordings newest first (what "the meeting just now" asks for), each saying
// when it started, for how long, and whether it has minutes.
func (c *Component) recordingLines(ctx context.Context, e *kb.Engine, items []kb.Entry, limit int, info map[string]string) []kb.Entry {
	loc := c.host.Location(ctx)
	sort.SliceStable(items, func(i, j int) bool { return items[i].Updated.After(items[j].Updated) })
	items = items[:min(limit, len(items))]
	for i, x := range items {
		r, ok := e.Store.Recording(x.ID)
		if !ok {
			continue
		}
		extra := r.ListTime(loc) + " " + r.Device
		switch r.MinutesState {
		case kb.MinutesReady:
			extra += " minutes"
		case kb.MinutesPending:
			extra += " minutes-pending"
		case kb.MinutesFailed:
			extra += " minutes-failed"
		}
		if r.Kind == kb.RecordingDay { // an all-day recording (kb_day.go): its recap, not minutes
			extra += " all-day"
			if r.RecapState != "" {
				extra += " recap-" + string(r.RecapState)
			}
		}
		if r.Trimmed() {
			extra += " transcript-expired"
		}
		if info != nil {
			info[x.ID] = knowledge.RecordingListInfo(e, r, x.Paused)
		}
		items[i].Extra = extra
	}
	return items
}

// profileSkip is what kb_search passes over for the conversation of ctx: the lines of the private parts of
// profiles for one that writes to other people, so they do not take up its limit; nothing for the others.
func (c *Component) profileSkip(ctx context.Context) []func(string) bool {
	if c.host.OutwardReader(ctx) {
		return []func(string) bool{kb.PrivateProfileLine}
	}
	return nil
}
