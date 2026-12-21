package knowledge

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/entityref"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/recordingwire"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// Sectioned and compact rendering for kb_get (#26414).
//
// Leaving section empty (or "all") keeps the historical full rendering byte-for-byte so existing callers and
// tests are unaffected. Callers that want smaller inline payloads without spilling to disk can pass
// section="compact" (essentials of meta + summary + latest log tail), or read individual sections ("meta",
// "summary", "log", "messages") with optional recent_chars, limit and offset parameters.

const (
	kbGetDefaultRecentChars = 12000
	kbGetMaxRecentChars     = 24000
	kbGetCompactPeopleCap   = 8
	kbGetCompactListCap     = 10
	kbGetCompactSummaryCap  = 4000
	kbGetCompactLogLines    = 8
	kbGetDefaultLogLimit    = 30
	kbGetMaxLogLimit        = 200
	kbGetMemoryDefaultLimit = 30
	kbGetMemoryMaxLimit     = 100
	kbGetMemoryTextRunes    = 240
)

// KBGetRecentChars validates section and computes the recentChars budget passed to kb.Engine.Get.
func KBGetRecentChars(section string, recentChars *int) (normalized string, chars int, err error) {
	sec := strings.ToLower(strings.TrimSpace(section))
	switch sec {
	case "", "all", "compact", "meta", "summary", "log", "messages", "memory":
	default:
		return "", 0, fmt.Errorf("unknown section %q: one of all, compact, meta, summary, log, messages, memory", section)
	}
	if recentChars != nil {
		return sec, max(0, min(*recentChars, kbGetMaxRecentChars)), nil
	}
	switch sec {
	case "", "all", "messages":
		return sec, kbGetDefaultRecentChars, nil
	default:
		return sec, 0, nil
	}
}

// RenderKBGet formats a kb.Detail for the kb_get tool according to section, limit and offset.
// Auxiliary callbacks keep assistant-root concerns (review wording, to-do action lines, recordings lookup)
// decoupled from this package without introducing exported record types.
func RenderKBGet(
	e *kb.Engine,
	kind string,
	d *kb.Detail,
	section string,
	limit, offset int,
	loc *time.Location,
	lang i18n.Lang,
	reviewText string,
	minutesActions func(id string, m *kb.Minutes) string,
	recapActions func(id string, rc *kb.DayRecap) string,
	recordingsAt func(kind, id string) string,
) string {
	return renderSection(e, kind, d, section, limit, offset, loc, lang, reviewText, minutesActions, recapActions, recordingsAt, false)
}

func renderSection(
	e *kb.Engine,
	kind string,
	d *kb.Detail,
	section string,
	limit, offset int,
	loc *time.Location,
	lang i18n.Lang,
	reviewText string,
	minutesActions func(id string, m *kb.Minutes) string,
	recapActions func(id string, rc *kb.DayRecap) string,
	recordingsAt func(kind, id string) string,
	restricted bool,
	priority ...[]string,
) string {
	prefix := ""
	switch section {
	case "meta", "summary", "log", "messages", "compact":
		if info := detailBody(e, kind, d, restricted); info != "" {
			prefix = info + "\n"
		}
	}
	switch section {
	case "meta":
		return FitKBGet(prefix+renderKBGetMeta(e, kind, d, reviewText, restricted, priority...), d.Path)
	case "summary":
		return FitKBGet(prefix+renderKBGetSummary(e, kind, d, limit, offset, minutesActions, recapActions), d.Path)
	case "log":
		return FitKBGet(prefix+renderKBGetLog(e, kind, d, limit, offset), d.Path)
	case "memory":
		return FitKBGet(renderKBGetMemory(e, kind, d, limit, offset, loc), d.Path)
	case "messages":
		return FitKBGet(prefix+renderKBGetMessages(kind, d, limit, offset, loc), d.Path)
	case "compact":
		return FitKBGet(prefix+renderKBGetCompact(e, kind, d, limit, loc, reviewText, minutesActions, recapActions, restricted, priority...), d.Path)
	default:
		return FitKBGet(renderKBGetFullRaw(e, kind, d, limit, offset, loc, lang, reviewText, minutesActions, recapActions, recordingsAt, restricted, priority...), d.Path)
	}
}

func projectTreeTextFor(e *kb.Engine, kind, id string, restricted bool) string {
	if kind != kb.KindProject {
		return ""
	}
	t, ok := e.ProjectTreeOf(id)
	if !ok {
		return ""
	}
	if restricted {
		t = kb.FilterProjectTree(t, hideForGrant(e, nil))
	}
	return ProjectTreeText(t)
}

func stripOrFoldChatReactionRefs(raw []byte, kind string, restricted, fold bool) ([]byte, string) {
	if kind != kb.KindChat || !json.Valid(raw) {
		return raw, ""
	}
	var obj map[string]json.RawMessage
	if json.Unmarshal(raw, &obj) != nil {
		return raw, ""
	}
	rr, has := obj["reaction_refs"]
	if !has {
		return raw, ""
	}
	if restricted {
		delete(obj, "reaction_refs")
		out, err := json.Marshal(obj)
		if err != nil {
			return raw, ""
		}
		return out, ""
	}
	if !fold {
		return raw, ""
	}
	var refs []kb.ReactionRef
	if json.Unmarshal(rr, &refs) != nil || len(refs) == 0 {
		return raw, ""
	}
	delete(obj, "reaction_refs")
	out, err := json.Marshal(obj)
	if err != nil {
		return raw, ""
	}
	return out, fmt.Sprintf("[reaction_refs: %d shown below in References; pass section=\"meta\" for full JSON]\n", len(refs))
}

func formatMetaJSON(kind string, d *kb.Detail, restricted, foldReactionRefs bool, priority ...[]string) (meta []byte, folded string) {
	meta = kb.PromptMeta(kind, d.Meta)
	if kind == kb.KindProject {
		meta, folded = FoldPeople(meta, d.Links, filepath.Join(d.Path, "meta.json"), priority...)
	}
	if kind == kb.KindChat {
		var rrNote string
		meta, rrNote = stripOrFoldChatReactionRefs(meta, kind, restricted, foldReactionRefs)
		folded += rrNote
	}
	var indented bytes.Buffer
	if json.Valid(meta) && json.Indent(&indented, bytes.TrimSpace(meta), "", "  ") == nil {
		meta = append(indented.Bytes(), '\n')
	}
	return meta, folded
}

// RenderKBGetOutward is RenderKBGetBounded for outward-facing readers (meeting rooms, inbox,
// external channels): omits local filesystem Path headers and local file-read hints.
func RenderKBGetOutward(
	e *kb.Engine,
	kind string,
	d *kb.Detail,
	section string,
	limit, maxBytes, offset int,
	loc *time.Location,
	lang i18n.Lang,
	reviewText string,
	minutesActions func(id string, m *kb.Minutes) string,
	recapActions func(id string, rc *kb.DayRecap) string,
	recordingsAt func(kind, id string) string,
) string {
	if kind == kb.KindRecording {
		d = restrictedRecording(d)
	}
	return renderKBGetBoundedWithPath(e, kind, d, section, limit, maxBytes, offset, loc, lang, reviewText, minutesActions, recapActions, recordingsAt, true)
}

// RenderKBGetBounded combines sectioned/compact rendering (#26414) with bounded head+tail output
// and byte-offset pagination (#26422). When no sub-section or line limit is requested
// (section is "" or "all" and limit == 0), offset is a byte offset into the full rendered output
// bounded by FitKBGetBounded (default 9000 bytes, preserving head metadata and latest tail).
// When a specific section or limit > 0 is requested, offset is a line offset handled by RenderKBGet,
// and an explicit maxBytes > 0 further bounds the resulting section output with FitKBGetBounded.
func RenderKBGetBounded(
	e *kb.Engine,
	kind string,
	d *kb.Detail,
	section string,
	limit, maxBytes, offset int,
	loc *time.Location,
	lang i18n.Lang,
	reviewText string,
	minutesActions func(id string, m *kb.Minutes) string,
	recapActions func(id string, rc *kb.DayRecap) string,
	recordingsAt func(kind, id string) string,
) string {
	return renderKBGetBoundedWithPath(e, kind, d, section, limit, maxBytes, offset, loc, lang, reviewText, minutesActions, recapActions, recordingsAt, false)
}

func renderKBGetBoundedWithPath(
	e *kb.Engine,
	kind string,
	d *kb.Detail,
	section string,
	limit, maxBytes, offset int,
	loc *time.Location,
	lang i18n.Lang,
	reviewText string,
	minutesActions func(id string, m *kb.Minutes) string,
	recapActions func(id string, rc *kb.DayRecap) string,
	recordingsAt func(kind, id string) string,
	hideLocalPath bool,
	priority ...[]string,
) string {
	displayPath := d.Path
	if hideLocalPath {
		displayPath = ""
	}
	if (section == "" || section == "all") && limit == 0 {
		raw := renderKBGetFullRaw(e, kind, d, 0, 0, loc, lang, reviewText, minutesActions, recapActions, recordingsAt, hideLocalPath, priority...)
		if hideLocalPath {
			raw = stripKBGetPathHeader(raw, d.Path)
		}
		return FitKBGetBounded(raw, displayPath, maxBytes, offset)
	}
	out := renderSection(e, kind, d, section, limit, offset, loc, lang, reviewText, minutesActions, recapActions, recordingsAt, hideLocalPath, priority...)
	if hideLocalPath {
		out = stripKBGetPathHeader(out, d.Path)
	}
	if maxBytes > 0 {
		return FitKBGetBounded(out, displayPath, maxBytes, 0)
	}
	return out
}

func stripKBGetPathHeader(out, localPath string) string {
	if localPath == "" {
		return out
	}
	out = strings.ReplaceAll(out, "Path: "+localPath+"\n\n", "")
	out = strings.ReplaceAll(out, "Path: "+localPath+"\n", "")
	out = strings.ReplaceAll(out, filepath.Join(localPath, "meta.json"), "meta.json")
	out = strings.ReplaceAll(out, localPath, "")
	return strings.TrimLeft(out, "\n")
}

func renderKBGetFullRaw(
	e *kb.Engine,
	kind string,
	d *kb.Detail,
	limit, offset int,
	loc *time.Location,
	lang i18n.Lang,
	reviewText string,
	minutesActions func(id string, m *kb.Minutes) string,
	recapActions func(id string, rc *kb.DayRecap) string,
	recordingsAt func(kind, id string) string,
	restricted bool,
	priority ...[]string,
) string {
	meta, folded := formatMetaJSON(kind, d, restricted, true, priority...)
	var b strings.Builder
	if info := detailBody(e, kind, d, restricted); info != "" {
		b.WriteString(info + "\n")
	}
	review := reviewText
	if review != "" && EstTokens(d.Summary)+EstTokens(string(meta))+EstTokens(review) > GetMaxTokens/2 {
		b.WriteString(review)
		b.WriteString("\n\n")
		review = ""
	}
	fmt.Fprintf(&b, "Path: %s\n\nmeta.json:\n%s%s\n", d.Path, meta, folded)
	b.WriteString(projectTreeTextFor(e, kind, d.ID, restricted))
	if d.Summary != "" {
		fmt.Fprintf(&b, "\nsummary.md:\n%s\n", d.Summary)
	}
	if review != "" {
		fmt.Fprintf(&b, "\n%s\n", review)
	}
	if len(d.Log) > 0 {
		logLines := d.Log
		if limit > 0 || offset > 0 {
			logLines, _ = sliceTailLines(logLines, limit, offset)
		}
		if len(logLines) > 0 {
			fmt.Fprintf(&b, "\nlog.md (latest):\n%s\n", strings.Join(logLines, "\n"))
		}
	}
	if len(d.Moments) > 0 {
		fmt.Fprintf(&b, "\n%s\n", i18n.T(lang, "assistant-kb_tools.moments_heading"))
		for _, m := range d.Moments {
			fmt.Fprintf(&b, "- %s %s · %d comments · %s — %s\n", m.ID, m.At.In(loc).Format("2006-01-02"), m.Comments, m.Note, m.Text)
		}
	}
	if len(d.Minutes) > 0 { // a meeting's minutes, before the transcript the 12k cut may end early
		var m kb.Minutes
		if json.Unmarshal(d.Minutes, &m) == nil && m.Markdown != "" {
			fmt.Fprintf(&b, "\nminutes.md:\n%s\n", m.Markdown)
			if minutesActions != nil {
				b.WriteString(minutesActions(d.ID, &m))
			}
		}
	}
	if len(d.Recap) > 0 { // an all-day recording's recap (kb_day.go): a whole day's transcript is far past the cut
		var rc kb.DayRecap
		if json.Unmarshal(d.Recap, &rc) == nil && rc.Markdown != "" {
			fmt.Fprintf(&b, "\nrecap.md:\n%s\n", rc.Markdown)
			if recapActions != nil {
				b.WriteString(recapActions(d.ID, &rc))
			}
		}
	}
	// A meeting's photos (photos.md) and shared artifacts (artifacts.md): after the minutes' action items, before the transcript.
	if kind == kb.KindRecording {
		b.WriteString(e.RecordingMediaMarkdown(d.ID))
	}
	if (kind == kb.KindMeeting || kind == kb.KindEvent) && recordingsAt != nil {
		b.WriteString(recordingsAt(kind, d.ID))
	}
	writeTrimmedRecordingNote(&b, kind, d, loc)
	writeChatReactionRefs(&b, kind, d.Meta, restricted, loc, 0)
	recent := d.Recent
	if recent != "" && (limit > 0 || offset > 0) {
		recent, _ = paginateTextLines(recent, limit, offset)
	}
	switch {
	case recent != "" && kind == kb.KindRecording:
		fmt.Fprintf(&b, "\ntranscript.md:\n%s\n", recent)
	case recent != "":
		fmt.Fprintf(&b, "\nMessages, last 7 days:\n%s\n", recent)
	}
	return b.String()
}

func renderKBGetMeta(e *kb.Engine, kind string, d *kb.Detail, reviewText string, restricted bool, priority ...[]string) string {
	meta, folded := formatMetaJSON(kind, d, restricted, false, priority...)
	var b strings.Builder
	fmt.Fprintf(&b, "Path: %s\n\nmeta.json:\n%s%s\n", d.Path, meta, folded)
	b.WriteString(projectTreeTextFor(e, kind, d.ID, restricted))
	if reviewText != "" {
		fmt.Fprintf(&b, "\n%s\n", reviewText)
	}
	return b.String()
}

func renderKBGetSummary(
	e *kb.Engine,
	kind string,
	d *kb.Detail,
	limit, offset int,
	minutesActions func(id string, m *kb.Minutes) string,
	recapActions func(id string, rc *kb.DayRecap) string,
) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Path: %s\n", d.Path)
	wrote := false
	if d.Summary != "" {
		body, note := paginateTextLines(d.Summary, limit, offset)
		fmt.Fprintf(&b, "\nsummary.md:\n%s\n", body)
		if note != "" {
			b.WriteString(note + "\n")
		}
		wrote = true
	}
	if len(d.Minutes) > 0 {
		var m kb.Minutes
		if json.Unmarshal(d.Minutes, &m) == nil && m.Markdown != "" {
			body, note := paginateTextLines(m.Markdown, limit, offset)
			fmt.Fprintf(&b, "\nminutes.md:\n%s\n", body)
			if minutesActions != nil {
				b.WriteString(minutesActions(d.ID, &m))
			}
			if note != "" {
				b.WriteString(note + "\n")
			}
			wrote = true
		}
	}
	if len(d.Recap) > 0 {
		var rc kb.DayRecap
		if json.Unmarshal(d.Recap, &rc) == nil && rc.Markdown != "" {
			body, note := paginateTextLines(rc.Markdown, limit, offset)
			fmt.Fprintf(&b, "\nrecap.md:\n%s\n", body)
			if recapActions != nil {
				b.WriteString(recapActions(d.ID, &rc))
			}
			if note != "" {
				b.WriteString(note + "\n")
			}
			wrote = true
		}
	}
	if kind == kb.KindRecording {
		if media := e.RecordingMediaMarkdown(d.ID); media != "" {
			b.WriteString(media)
			wrote = true
		}
	}
	if !wrote {
		b.WriteString("\n(no summary)\n")
	}
	return b.String()
}

func renderKBGetLog(e *kb.Engine, kind string, d *kb.Detail, limit, offset int) string {
	if limit <= 0 {
		limit = kbGetDefaultLogLimit
	}
	if limit > kbGetMaxLogLimit {
		limit = kbGetMaxLogLimit
	}
	if offset < 0 {
		offset = 0
	}
	var all []string
	var more bool
	if kind == kb.KindProject {
		want := offset + limit + 1 // +1 probe to report whether older entries remain
		fetched := e.Store.Log(d.ID, want)
		more = len(fetched) > offset+limit
		if more {
			fetched = fetched[len(fetched)-(offset+limit):]
		}
		all = fetched
	} else {
		raw, err := os.ReadFile(filepath.Join(d.Path, "log.md"))
		if err == nil {
			for _, ln := range strings.Split(strings.TrimRight(string(raw), "\n"), "\n") {
				if strings.TrimSpace(ln) != "" {
					all = append(all, ln)
				}
			}
			more = len(all) > offset+limit
		}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Path: %s\n", d.Path)
	page, total := sliceTailLines(all, limit, offset)
	if len(page) == 0 {
		if total == 0 {
			b.WriteString("\n(no log.md entries)\n")
		} else {
			fmt.Fprintf(&b, "\n(no log.md entries at offset=%d; total available=%d)\n", offset, total)
		}
		return b.String()
	}
	fmt.Fprintf(&b, "\nlog.md (showing %d entries, offset=%d from latest):\n%s\n", len(page), offset, strings.Join(page, "\n"))
	if more {
		fmt.Fprintf(&b, "[more log entries available; pass section=\"log\", offset=%d, limit=%d]\n", offset+len(page), limit)
	}
	return b.String()
}

// renderKBGetMemory lists the project's currently effective outcome/decision/pitfall records with their exact ids,
// newest first, so the model can name one in kb_update retire_memory (#33599). Superseded and retired records are
// absent; the ids are what the retire tombstone points at.
func renderKBGetMemory(e *kb.Engine, kind string, d *kb.Detail, limit, offset int, loc *time.Location) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Path: %s\n", d.Path)
	if kind != kb.KindProject {
		b.WriteString("\nmemory section is available only for kind=projects.\n")
		return b.String()
	}
	if limit <= 0 {
		limit = kbGetMemoryDefaultLimit
	}
	if limit > kbGetMemoryMaxLimit {
		limit = kbGetMemoryMaxLimit
	}
	if offset < 0 {
		offset = 0
	}
	entries := e.ProjectMemoryEffective(d.ID)
	if len(entries) == 0 {
		b.WriteString("\nmemory.jsonl has no effective outcomes, decisions or pitfalls.\n")
		return b.String()
	}
	page := entries
	more := false
	if offset >= len(page) {
		page = nil
	} else {
		end := min(offset+limit, len(page))
		more = end < len(page)
		page = page[offset:end]
	}
	fmt.Fprintf(&b, "\nproject memory (showing %d of %d effective record(s), newest first; pass offset=%d, limit=%d for more):\n",
		len(page), len(entries), offset, limit)
	for _, en := range page {
		date := memoryEntryDate(en.RecordedAt, loc)
		text := clipMemoryEntryText(en.Text)
		fmt.Fprintf(&b, "- %s · %s · %s · %s\n", en.ID, en.Kind, date, text)
	}
	if more {
		fmt.Fprintf(&b, "[more memory records; pass section=\"memory\", offset=%d, limit=%d]\n", offset+len(page), limit)
	}
	b.WriteString("Use kb_update with retire_memory=[{\"id\": \"<id>\", \"reason\": \"...\"}] to retire a stale record; ")
	b.WriteString("retired records no longer reach snapshots or dispatches.\n")
	return b.String()
}

func memoryEntryDate(recordedAt string, loc *time.Location) string {
	if recordedAt == "" {
		return "unknown date"
	}
	if t, err := time.Parse(time.RFC3339Nano, recordedAt); err == nil {
		if loc != nil {
			t = t.In(loc)
		}
		return t.Format("2006-01-02")
	}
	if len(recordedAt) >= 10 {
		return recordedAt[:10]
	}
	return recordedAt
}

func clipMemoryEntryText(text string) string {
	text = strings.Join(strings.Fields(text), " ")
	runes := []rune(text)
	if len(runes) <= kbGetMemoryTextRunes {
		return text
	}
	return string(runes[:kbGetMemoryTextRunes]) + "…"
}

func renderKBGetMessages(kind string, d *kb.Detail, limit, offset int, loc *time.Location) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Path: %s\n", d.Path)
	writeTrimmedRecordingNote(&b, kind, d, loc)
	if d.Recent == "" {
		if kind == kb.KindRecording {
			b.WriteString("\n(no transcript available)\n")
		} else {
			b.WriteString("\n(no recent messages)\n")
		}
		return b.String()
	}
	body, note := paginateTextLines(d.Recent, limit, offset)
	if kind == kb.KindRecording {
		fmt.Fprintf(&b, "\ntranscript.md:\n%s\n", body)
	} else {
		fmt.Fprintf(&b, "\nMessages, last 7 days:\n%s\n", body)
	}
	if note != "" {
		b.WriteString(note + "\n")
	}
	return b.String()
}

func writeChatReactionRefs(b *strings.Builder, kind string, meta []byte, restricted bool, loc *time.Location, maxItems int) {
	if restricted || kind != kb.KindChat || len(meta) == 0 {
		return
	}
	var chatRefs struct {
		ReactionRefs []kb.ReactionRef `json:"reaction_refs"`
	}
	if json.Unmarshal(meta, &chatRefs) != nil || len(chatRefs.ReactionRefs) == 0 {
		return
	}
	refs := chatRefs.ReactionRefs
	truncated := 0
	if maxItems > 0 && len(refs) > maxItems {
		truncated = len(refs) - maxItems
		refs = refs[:maxItems]
	}
	b.WriteString("\nReferences (owner reactions):\n")
	for _, ref := range refs {
		stamp := ""
		if !ref.At.IsZero() {
			at := ref.At
			if loc != nil {
				at = at.In(loc)
			}
			stamp = at.Format("2006-01-02 15:04")
		}
		rx := strings.Join(ref.Reactions, ", ")
		switch {
		case ref.Sender != "" && ref.Snippet != "":
			fmt.Fprintf(b, "- %s [%s] %s: %s\n", stamp, rx, ref.Sender, ref.Snippet)
		case ref.Snippet != "":
			fmt.Fprintf(b, "- %s [%s] %s\n", stamp, rx, ref.Snippet)
		default:
			fmt.Fprintf(b, "- %s [%s]\n", stamp, rx)
		}
	}
	if truncated > 0 {
		fmt.Fprintf(b, "[%d more owner-reaction references; pass section=\"all\" or section=\"meta\" for full list]\n", truncated)
	}
}

func renderKBGetCompact(
	e *kb.Engine,
	kind string,
	d *kb.Detail,
	limit int,
	loc *time.Location,
	reviewText string,
	minutesActions func(id string, m *kb.Minutes) string,
	recapActions func(id string, rc *kb.DayRecap) string,
	restricted bool,
	priority ...[]string,
) string {
	meta, foldNotes := compactMetaJSON(kb.PromptMeta(kind, d.Meta), kind, restricted, d.Links, priority...)
	var b strings.Builder
	fmt.Fprintf(&b, "Path: %s\n\nmeta.json (compact):\n%s", d.Path, meta)
	if foldNotes != "" {
		b.WriteString(foldNotes)
	}
	b.WriteByte('\n')
	b.WriteString(projectTreeTextFor(e, kind, d.ID, restricted))
	if reviewText != "" {
		fmt.Fprintf(&b, "\n%s\n", reviewText)
	}
	if d.Summary != "" {
		clipped := textfmt.Clip(d.Summary, kbGetCompactSummaryCap)
		fmt.Fprintf(&b, "\nsummary.md:\n%s\n", clipped)
		if clipped != d.Summary {
			b.WriteString("[summary truncated in compact view; pass section=\"summary\" for full text]\n")
		}
	}
	if len(d.Minutes) > 0 {
		var m kb.Minutes
		if json.Unmarshal(d.Minutes, &m) == nil && m.Markdown != "" {
			clipped := textfmt.Clip(m.Markdown, kbGetCompactSummaryCap)
			fmt.Fprintf(&b, "\nminutes.md:\n%s\n", clipped)
			if minutesActions != nil {
				b.WriteString(minutesActions(d.ID, &m))
			}
			if clipped != m.Markdown {
				b.WriteString("[minutes truncated in compact view; pass section=\"summary\" for full text]\n")
			}
		}
	}
	if len(d.Recap) > 0 {
		var rc kb.DayRecap
		if json.Unmarshal(d.Recap, &rc) == nil && rc.Markdown != "" {
			clipped := textfmt.Clip(rc.Markdown, kbGetCompactSummaryCap)
			fmt.Fprintf(&b, "\nrecap.md:\n%s\n", clipped)
			if recapActions != nil {
				b.WriteString(recapActions(d.ID, &rc))
			}
			if clipped != rc.Markdown {
				b.WriteString("[recap truncated in compact view; pass section=\"summary\" for full text]\n")
			}
		}
	}
	logCap := kbGetCompactLogLines
	if limit > 0 {
		logCap = min(limit, kbGetMaxLogLimit)
	}
	if len(d.Log) > 0 {
		tail := d.Log
		if len(tail) > logCap {
			tail = tail[len(tail)-logCap:]
		}
		fmt.Fprintf(&b, "\nlog.md (latest %d):\n%s\n", len(tail), strings.Join(tail, "\n"))
	}
	writeChatReactionRefs(&b, kind, d.Meta, restricted, loc, kbGetCompactListCap)
	b.WriteString("\n[compact view; pass section=meta|summary|log|messages|all for full sections]\n")
	return b.String()
}

func compactMetaJSON(raw []byte, kind string, restricted bool, links []kb.Entry, priority ...[]string) ([]byte, string) {
	if !json.Valid(raw) {
		return raw, ""
	}
	out, rrNote := stripOrFoldChatReactionRefs(raw, kind, restricted, true)
	keyIDs, selfIDs := peoplePriority(priority)
	if len(keyIDs) == 0 {
		selfIDs = nil
	}
	var identity struct {
		Slug string `json:"slug"`
		ID   string `json:"id"`
	}
	_ = json.Unmarshal(out, &identity)
	relationKeyShown := 0
	var notes []string
	if rrNote != "" {
		notes = append(notes, strings.TrimSuffix(rrNote, "\n"))
	}
	// Fold bulky string-array fields (people, chats, items, projects, keywords) to keep compact view small.
	foldList := func(key string, capN int, preferLinksKind string) {
		var obj map[string]json.RawMessage
		if json.Unmarshal(out, &obj) != nil {
			return
		}
		val, ok := obj[key]
		if !ok {
			return
		}
		var list []string
		if json.Unmarshal(val, &list) != nil || len(list) <= capN {
			return
		}
		shown := make([]string, 0, capN)
		if preferLinksKind != "" {
			listed := make(map[string]bool, len(list))
			for _, id := range list {
				listed[id] = true
			}
			taken := map[string]bool{}
			if key == "people" && len(keyIDs) > 0 {
				for _, id := range keyIDs {
					if relationKeyShown >= 5 || len(shown) >= capN {
						break
					}
					if listed[id] && !taken[id] {
						shown = append(shown, id)
						taken[id] = true
						relationKeyShown++
					}
				}
				for _, id := range selfIDs {
					if len(shown) >= capN {
						break
					}
					if listed[id] && !taken[id] {
						shown = append(shown, id)
						taken[id] = true
					}
				}
			}
			for _, l := range links {
				if l.Kind == preferLinksKind && listed[l.ID] && !taken[l.ID] && len(shown) < capN {
					shown = append(shown, l.ID)
					taken[l.ID] = true
				}
			}
			for _, id := range list {
				if !taken[id] && len(shown) < capN {
					shown = append(shown, id)
					taken[id] = true
				}
			}
		} else {
			shown = list[:capN]
		}
		short, err := json.Marshal(shown)
		if err != nil {
			return
		}
		if replaced, ok := replaceTopKey(out, key, short); ok {
			out = replaced
			note := fmt.Sprintf("[%s folded: %d of %d shown; pass section=\"meta\" for full metadata]", key, len(shown), len(list))
			if key == "people" && relationKeyShown > 0 {
				projectID := identity.Slug
				if projectID == "" {
					projectID = identity.ID
				}
				note = fmt.Sprintf("[people folded: %d of %d shown; %d relation-priority first; kb_graph entity=projects/%s reads edges; pass section=\"meta\" for full metadata]",
					len(shown), len(list), relationKeyShown, projectID)
			}
			notes = append(notes, note)
		}
	}
	foldList("people", kbGetCompactPeopleCap, kb.KindPerson)
	foldList("chats", kbGetCompactListCap, kb.KindChat)
	foldList("items", kbGetCompactListCap, "")
	foldList("projects", kbGetCompactListCap, kb.KindProject)
	foldList("keywords", kbGetCompactListCap, "")

	var indented bytes.Buffer
	if json.Indent(&indented, bytes.TrimSpace(out), "", "  ") == nil {
		out = append(indented.Bytes(), '\n')
	}
	noteText := ""
	if len(notes) > 0 {
		noteText = strings.Join(notes, "\n") + "\n"
	}
	return out, noteText
}

func writeTrimmedRecordingNote(b *strings.Builder, kind string, d *kb.Detail, loc *time.Location) {
	var trimmed struct {
		At   *time.Time                  `json:"trimmed_at"`
		Kind recordingwire.RecordingKind `json:"kind"`
	}
	switch {
	case kind != kb.KindRecording || json.Unmarshal(d.Meta, &trimmed) != nil || trimmed.At == nil:
	case trimmed.Kind == kb.RecordingDay:
		fmt.Fprintf(b, "\ntranscript.md: expired %s (assistant.recording_text_days); only the recap above is kept, until "+
			"assistant.minutes_days after the day (0 means forever, the default), and it can't be written again.\n", trimmed.At.In(loc).Format("2006-01-02"))
	default:
		fmt.Fprintf(b, "\ntranscript.md: expired %s (assistant.recording_text_days); only the minutes above are kept, until "+
			"assistant.minutes_days after the meeting (0 means forever, the default), and they can't be made again.\n", trimmed.At.In(loc).Format("2006-01-02"))
	}
}

// sliceTailLines slices chronological lines from the end: offset=0 selects the newest limit lines.
func sliceTailLines(lines []string, limit, offset int) ([]string, int) {
	total := len(lines)
	if offset < 0 {
		offset = 0
	}
	end := total - offset
	if end <= 0 {
		return nil, total
	}
	start := 0
	if limit > 0 && end-limit > 0 {
		start = end - limit
	}
	return lines[start:end], total
}

// paginateTextLines applies optional 0-based line offset and limit to multiline text.
func paginateTextLines(text string, limit, offset int) (string, string) {
	if limit <= 0 && offset <= 0 {
		return text, ""
	}
	trimmed := strings.TrimSuffix(text, "\n")
	lines := strings.Split(trimmed, "\n")
	total := len(lines)
	if offset < 0 {
		offset = 0
	}
	if offset >= total {
		return "", fmt.Sprintf("[lines %d..%d of %d: no more lines]", offset, offset, total)
	}
	end := total
	if limit > 0 && offset+limit < end {
		end = offset + limit
	}
	body := strings.Join(lines[offset:end], "\n")
	if end < total {
		return body, fmt.Sprintf("[showing lines %d-%d of %d; pass offset=%d, limit=%d for more]", offset+1, end, total, end, max(limit, end-offset))
	}
	if offset > 0 {
		return body, fmt.Sprintf("[showing lines %d-%d of %d]", offset+1, end, total)
	}
	return body, ""
}

// ProjectKBEntityRef turns KB entity metadata into a validated display-first dual-channel
// entityref.Ref backed by an internal_key role and KB provenance. Its auto-generated ref alias
// uses an opaque hash handle so raw KB keys are never embedded into outward context lines.
func ProjectKBEntityRef(kbKind, name, rawURL, machineKey, scope string) (entityref.Ref, error) {
	kind, ok := mapKBEntityKind(kbKind)
	if !ok {
		return entityref.Ref{}, fmt.Errorf("knowledge: unsupported entity kind %q", kbKind)
	}
	key := strings.TrimSpace(machineKey)
	refAlias := ""
	if key != "" {
		refAlias = kind.String() + ":" + kb.OpaqueEntityHandle(key)
	}
	opts := []entityref.RefOption{
		entityref.WithProvenance(entityref.SourceKB(), scope),
	}
	if strings.TrimSpace(name) != "" {
		opts = append(opts, entityref.WithDisplayName(name))
	}
	if strings.TrimSpace(rawURL) != "" {
		opts = append(opts, entityref.WithDisplayURL(rawURL))
	}
	return entityref.NewRef(refAlias, kind, machineKey, entityref.IDRoleInternalKey(), opts...)
}

// ProjectKBDetailEntityRef extracts display metadata from a kb.Detail and projects it into a
// validated display-first entityref.Ref. Benign non-HTTP(S) stored URIs (such as local file://
// paths or relative doc paths) are gracefully omitted from display.url, while dangerous schemes
// (javascript:, data:, vbscript:) and control characters fail closed.
func ProjectKBDetailEntityRef(kbKind string, d *kb.Detail, scope string) (entityref.Ref, error) {
	if d == nil {
		return entityref.Ref{}, errors.New("knowledge: kb detail is required")
	}
	var meta struct {
		Name       string   `json:"name"`
		Title      string   `json:"title"`
		URL        string   `json:"url"`
		SourceURL  string   `json:"source_url"`
		SourceURLs []string `json:"source_urls"`
		Source     string   `json:"source"`
	}
	if len(d.Meta) > 0 {
		_ = json.Unmarshal(d.Meta, &meta)
	}
	displayName := cmp.Or(strings.TrimSpace(meta.Name), strings.TrimSpace(meta.Title))
	candidates := make([]string, 0, 2+len(meta.SourceURLs))
	candidates = append(candidates, meta.URL, meta.SourceURL)
	candidates = append(candidates, meta.SourceURLs...)
	displayURL, err := kb.SelectDisplayURL(candidates)
	if err != nil {
		return entityref.Ref{}, err
	}
	effectiveKind := cmp.Or(strings.TrimSpace(kbKind), strings.TrimSpace(d.Kind))
	effectiveScope := cmp.Or(strings.TrimSpace(scope), strings.TrimSpace(meta.Source))
	return ProjectKBEntityRef(effectiveKind, displayName, displayURL, d.ID, effectiveScope)
}

// FormatOutwardEntityLine formats KB entity metadata as a display-first writing-context line,
// placing verified names/links ahead of metadata and falling back to "unnamed <kind>, id <id>"
// when both display name and URL are absent.
func FormatOutwardEntityLine(kbKind, name, rawURL, machineKey, scope string) (string, error) {
	ref, err := ProjectKBEntityRef(kbKind, name, rawURL, machineKey, scope)
	if err != nil {
		return "", err
	}
	return ref.ProjectContextLine(), nil
}

func mapKBEntityKind(kbKind string) (entityref.EntityKind, bool) {
	switch strings.ToLower(strings.TrimSpace(kbKind)) {
	case kb.KindPerson, "person":
		return entityref.KindPerson(), true
	case kb.KindChat, "chat":
		return entityref.KindChat(), true
	case kb.KindProject, "project":
		return entityref.KindProject(), true
	case kb.KindDoc, "doc", kb.KindTopic, "topic", kb.KindMeeting, kb.KindEvent, kb.KindRecording:
		return entityref.KindDoc(), true
	default:
		return entityref.ParseEntityKind(kbKind)
	}
}
