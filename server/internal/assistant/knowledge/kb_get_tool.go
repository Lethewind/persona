package knowledge

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistant/knowledge/recordingview"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/recordingwire"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// RenderKBGetTool is the kb_get tool's read path: parameter validation, entity resolution, the access
// policy, recording windows and the optional truncated-transcript hour index. The assistant root supplies the
// access predicate, locale and recording action-line callbacks.
func RenderKBGetTool(
	e *kb.Engine,
	kind, id, section, from, to string,
	recentCharsArg *int,
	limit, maxBytes, offset int,
	outward bool,
	allowEntity func(string) bool,
	loc *time.Location,
	lang i18n.Lang,
	minutesActions func(id string, m *kb.Minutes) string,
	recapActions func(id string, rc *kb.DayRecap) string,
	recordingsAt func(kind, id string) string,
	priority ...[]string,
) (string, error) {
	section, recentChars, err := KBGetRecentChars(section, recentCharsArg)
	if err != nil {
		return "", err
	}
	from, to = strings.TrimSpace(from), strings.TrimSpace(to)
	if kind != kb.KindRecording && (from != "" || to != "") {
		return "", fmt.Errorf("from/to are supported only for kind=%q", kb.KindRecording)
	}
	_, _, windowActive, err := recordingview.ParseWindow(from, to)
	if err != nil {
		return "", err
	}
	resolved, hint := e.ResolveEntityID(kind, id, allowEntity)
	if allowEntity != nil && !allowEntity(resolved) {
		return "", fmt.Errorf("%s/%s: %w", kind, id, kb.ErrNotFound)
	}
	d, err := e.Get(kind, resolved, recentChars)
	if err != nil {
		if errors.Is(err, kb.ErrNotFound) {
			hint = appendEntitySuggestions(e, kind, id, hint, outward, allowEntity)
		}
		if hint != "" {
			return "", fmt.Errorf("%s/%s: %w (%s)", kind, id, err, hint)
		}
		return "", fmt.Errorf("%s/%s: %w", kind, id, err)
	}
	if outward {
		kb.FilterDetail(d, hideForGrant(e, nil))
	}
	var plan *recordingPlan
	if kind == kb.KindRecording {
		if outward {
			d = restrictedRecording(d)
		}
		plan, err = prepareRecordingPlan(e, d, from, to, windowActive, section, limit, offset, recentChars, recentCharsArg != nil)
		if err != nil {
			return "", fmt.Errorf("%s/%s: %w", kind, id, err)
		}
	}
	var review strings.Builder
	WriteProjectReview(&review, lang, d.ProjectMode, d.Freshness, d.Sources)
	render := kbGetRender{
		e:              e,
		kind:           kind,
		detail:         d,
		section:        section,
		limit:          limit,
		offset:         offset,
		loc:            loc,
		lang:           lang,
		review:         review.String(),
		hideLocalPath:  outward,
		minutesActions: minutesActions,
		recapActions:   recapActions,
		recordingsAt:   recordingsAt,
		priority:       priority,
	}
	out, info := render.run(maxBytes)
	if plan == nil || !plan.indexAllowed() || (!plan.recentClipped && !info.transcriptCut()) {
		return out, nil
	}
	footer := plan.hourFooter(d)
	if footer == "" {
		return out, nil
	}
	bodyLimit := len(out)
	if section == "" || section == "all" || maxBytes > 0 {
		bodyLimit = effectiveKBGetMaxBytes(maxBytes) - len(footer)
	}
	// At most 5 token quarters per two UTF-8 bytes. Reserve room for the
	// directory even when the first render already hit the token ceiling.
	if tokens := GetMaxTokens - EstTokens(footer); EstTokens(out) > tokens {
		bodyLimit = min(bodyLimit, tokens*8/5)
	}
	if len(out) > bodyLimit {
		// Keep the original page if the index would crowd out the transcript.
		if bodyLimit < 256 {
			return out, nil
		}
		path := d.Path
		if outward {
			path = ""
		}
		out, _ = fitKBGetAtLimit(info.raw, path, bodyLimit, 0)
	}
	return out + footer, nil
}

type recordingPlan struct {
	rec           kb.Recording
	zone          *time.Location
	recentClipped bool
	section       string
	limit         int
	offset        int
}

func prepareRecordingPlan(
	e *kb.Engine,
	d *kb.Detail,
	from, to string,
	windowActive bool,
	section string,
	limit, offset, recentChars int,
	explicitRecent bool,
) (*recordingPlan, error) {
	var rec kb.Recording
	if err := json.Unmarshal(d.Meta, &rec); err != nil || !rec.HasClock() {
		if windowActive {
			return nil, fmt.Errorf("recording start time is unavailable, so from/to cannot be applied")
		}
		return nil, nil
	}
	zone := time.UTC
	if e.Store != nil && e.Store.Zone() != nil {
		zone = e.Store.Zone()
	}
	zone = recordingwire.RecordingZone(&rec, zone)
	if windowActive {
		lines, err := recordingview.SelectLines(d.Segments, rec, zone, from, to)
		if err != nil {
			return nil, err
		}
		text := strings.Join(lines, "\n")
		// An explicit prefix cap applies to selected lines, never to the empty-window notice.
		if text == "" {
			text = fmt.Sprintf("[no transcript lines in from=%q to=%q; times use the recording's local clock]", from, to)
		} else if explicitRecent {
			if recentChars <= 0 {
				text = ""
			} else {
				text = textfmt.Clip(text, recentChars)
			}
		}
		d.Recent = text
		return nil, nil
	}
	if recentChars <= 0 || d.Recent == "" {
		return nil, nil
	}
	// Engine.Get uses textfmt.Clip, which appends one extra rune only on a cut.
	return &recordingPlan{
		rec:           rec,
		zone:          zone,
		recentClipped: utf8.RuneCountInString(d.Recent) > recentChars,
		section:       section,
		limit:         limit,
		offset:        offset,
	}, nil
}

func (p *recordingPlan) indexAllowed() bool {
	if p.limit != 0 || p.offset != 0 {
		return false
	}
	return p.section == "" || p.section == "all" || p.section == "messages"
}

func (p *recordingPlan) hourFooter(d *kb.Detail) string {
	index := recordingview.HourIndex(d.Segments, p.rec, p.zone, d.Speakers)
	if index == "" {
		return ""
	}
	return "\n" + index
}

func effectiveKBGetMaxBytes(maxBytes int) int {
	if maxBytes <= 0 {
		return DefaultKBGetMaxBytes
	}
	return min(max(maxBytes, MinKBGetMaxBytes), MaxKBGetMaxBytes)
}

func appendEntitySuggestions(e *kb.Engine, kind, query, hint string, outward bool, allowEntity func(string) bool) string {
	candidates := e.EntityCandidates(query, kind, 3)
	parts := make([]string, 0, len(candidates))
	for _, candidate := range candidates {
		if outward && candidate.Kind() != kind {
			continue
		}
		if candidate.Kind() == kind && allowEntity != nil && !allowEntity(candidate.ID()) {
			continue
		}
		ref := candidate.Kind() + "/" + candidate.ID()
		if strings.Contains(hint, ref) || candidate.Kind() == kind && strings.Contains(hint, candidate.ID()) {
			continue
		}
		parts = append(parts, ref)
	}
	if len(parts) == 0 {
		return hint
	}
	suggestion := "did you mean: " + strings.Join(parts, ", ")
	if hint == "" {
		return suggestion
	}
	return hint + "; " + suggestion
}

type kbGetRender struct {
	e              *kb.Engine
	kind           string
	detail         *kb.Detail
	section        string
	limit          int
	offset         int
	loc            *time.Location
	lang           i18n.Lang
	review         string
	hideLocalPath  bool
	minutesActions func(id string, m *kb.Minutes) string
	recapActions   func(id string, rc *kb.DayRecap) string
	recordingsAt   func(kind, id string) string
	priority       [][]string
}

type kbGetRenderInfo struct {
	raw             string
	transcriptStart int
	fit             kbGetFitInfo
}

func (i kbGetRenderInfo) transcriptCut() bool {
	if i.transcriptStart < 0 || !i.fit.cut {
		return false
	}
	if i.fit.prefixCut {
		return true
	}
	return i.fit.omittedEnd > i.transcriptStart && i.fit.omittedStart < len(i.raw)
}

func (r kbGetRender) run(maxBytes int) (string, kbGetRenderInfo) {
	d := r.detail
	displayPath := d.Path
	if r.hideLocalPath {
		displayPath = ""
	}
	if r.kind == kb.KindRecording && (r.section == "" || r.section == "all") && r.limit == 0 && r.offset == 0 {
		raw := renderKBGetFullRaw(r.e, r.kind, d, 0, 0, r.loc, r.lang, r.review, r.minutesActions, r.recapActions, r.recordingsAt, r.hideLocalPath, r.priority...)
		if r.hideLocalPath {
			raw = stripKBGetPathHeader(raw, d.Path)
		}
		start := recordingTranscriptStart(raw)
		out, fit := fitKBGetBoundedInfo(raw, displayPath, maxBytes, r.offset)
		return out, kbGetRenderInfo{raw: raw, transcriptStart: start, fit: fit}
	}
	if r.section == "messages" && r.limit == 0 && r.offset == 0 && r.kind == kb.KindRecording {
		raw := RecordingInfo(r.e, d, r.hideLocalPath) + "\n" + renderKBGetMessages(r.kind, d, 0, 0, r.loc)
		if r.hideLocalPath {
			raw = stripKBGetPathHeader(raw, d.Path)
		}
		start := recordingTranscriptStart(raw)
		out, tokenCut := fitKBGetInfo(raw, displayPath)
		fit := kbGetFitInfo{}
		if tokenCut {
			fit = kbGetFitInfo{cut: true, prefixCut: true}
		}
		if maxBytes > 0 {
			var byteFit kbGetFitInfo
			out, byteFit = fitKBGetBoundedInfo(out, displayPath, maxBytes, 0)
			if tokenCut {
				byteFit.cut, byteFit.prefixCut = true, true
			}
			fit = byteFit
		}
		return out, kbGetRenderInfo{raw: raw, transcriptStart: start, fit: fit}
	}
	out := renderKBGetBoundedWithPath(r.e, r.kind, d, r.section, r.limit, maxBytes, r.offset, r.loc, r.lang, r.review, r.minutesActions, r.recapActions, r.recordingsAt, r.hideLocalPath, r.priority...)
	return out, kbGetRenderInfo{}
}

func recordingTranscriptStart(raw string) int {
	const heading = "\ntranscript.md:\n"
	at := strings.LastIndex(raw, heading)
	if at < 0 {
		return -1
	}
	return at + len(heading)
}
