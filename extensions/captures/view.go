package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync/atomic"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	// InboxPage is the full extension page. It is intentionally not a nav_page: this staging change does not alter
	// the apps' navigation or replace the existing capture entry.
	InboxPage = "inbox"
	// ActiveCard is the overview projection. It shows counts and only entries that may be named outside the list.
	ActiveCard = "active"

	actionSave    = "save"
	actionOlder   = "older"
	actionNewer   = "newer"
	actionDetail  = "detail"
	actionBack    = "back"
	actionHistory = "history"
	actionHome    = "home"

	historyEntryMost = 20

	// view.schema.json caps one field value at 2,000 characters. Capture notes may be larger, so a legacy full
	// re-render must omit an oversized draft rather than return a view the hub rejects.
	fieldValueMost = 2000
)

type pageState struct {
	// Operation is generated with the form's first render and sent back with every submit. A lost action reply can be
	// retried with the same page state and therefore the same client operation ID.
	Operation string `json:"operation,omitempty"`
	// History opens the owner-only paginated history. The default page keeps the privacy-safe active projection; raw
	// capture text is rendered only after the owner explicitly opens history or a detail row.
	History bool `json:"history,omitempty"`
	// Before is the start cursor of the page currently shown (the newest-first position of its first row).
	Before string `json:"before,omitempty"`
	// Next is the cursor for the next older page, kept separate from Before so opening detail and returning does not
	// advance the page. It is consumed only by the explicit older action.
	Next string `json:"next,omitempty"`
	// Detail is the capture id whose owner-only detail is open.
	Detail string `json:"detail,omitempty"`
}

type page struct {
	service     *Service
	services    *atomic.Pointer[Service]
	operationID func() (string, error)
}

func newPage(service *Service) *page {
	return &page{service: service, operationID: newPageOperationID}
}

func newPageFromPointer(services *atomic.Pointer[Service]) *page {
	return &page{services: services, operationID: newPageOperationID}
}

func (p *page) currentService() *Service {
	if p.services != nil {
		return p.services.Load()
	}
	return p.service
}

func (p *page) renderInbox(ctx context.Context, request *ext.UIRequest) (*wire.View, error) {
	if request == nil {
		return nil, &ext.Error{Code: "invalid", Message: "ui request is required"}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	state, _, err := p.state(request.State)
	if err != nil {
		return nil, err
	}
	return p.inboxView(ctx, request.Locale, state, "", "", "", "", false)
}

func (p *page) actionInbox(ctx context.Context, request *ext.UIRequest) (*wire.ActionResult, error) {
	if request == nil {
		return nil, &ext.Error{Code: "invalid", Message: "ui request is required"}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	state, hadState, err := p.state(request.State)
	if err != nil {
		return nil, err
	}
	// Navigation submits the fields. Draft content stays out of page state.
	note := request.Values["note"]
	link := request.Values["link"]
	space := request.Values["space"]
	if request.Action != actionSave && draftOversized(note, link) {
		// A full view would clear the local edits. Older clients cannot patch a single row.
		warning := wordsFor(request.Locale).text("draft_before_leaving")
		if request.UIVersion < 5 {
			return &wire.ActionResult{Toast: warning}, nil
		}
		return &wire.ActionResult{Items: []wire.Component{problemComponent(warning)}}, nil
	}

	// Navigation and detail actions only change the page state; they never create or mutate a capture.
	switch request.Action {
	case actionHistory:
		state.History = true
		state.Before = ""
		state.Next = ""
		state.Detail = ""
		return p.navView(ctx, request.Locale, state, note, link, space)
	case actionHome:
		state.History = false
		state.Before = ""
		state.Next = ""
		state.Detail = ""
		return p.navView(ctx, request.Locale, state, note, link, space)
	case actionOlder:
		// Only an explicit older action consumes the next-page cursor; rendering must not advance the start.
		if state.Next != "" {
			state.Before = state.Next
		}
		state.Detail = ""
		return p.navView(ctx, request.Locale, state, note, link, space)
	case actionNewer:
		state.Before = ""
		state.Next = ""
		state.Detail = ""
		return p.navView(ctx, request.Locale, state, note, link, space)
	case actionDetail:
		id := strings.TrimSpace(request.Values["id"])
		if id != "" {
			state.Detail = id
		}
		return p.navView(ctx, request.Locale, state, note, link, space)
	case actionBack:
		if state.Detail != "" {
			state.Detail = "" // return to the history page below at the same start cursor
		} else {
			state.History = false
			state.Before = ""
			state.Next = ""
		}
		return p.navView(ctx, request.Locale, state, note, link, space)
	}

	if request.Action != actionSave {
		view, err := p.inboxView(ctx, request.Locale, state, note, link, space, "", false)
		return &wire.ActionResult{View: view}, err
	}
	service := p.currentService()
	if service == nil || !service.Available() {
		view, err := p.inboxView(ctx, request.Locale, state, note, link, space, "unavailable", false)
		return &wire.ActionResult{View: view}, err
	}
	kind := KindText
	if strings.TrimSpace(note) == "" && strings.TrimSpace(link) != "" {
		kind = KindURL
	}
	receipt, createErr := service.Create(ctx, CreateInput{
		ClientOperationID: state.Operation,
		Source:            string(SourceWeb),
		Kind:              string(kind),
		Text:              note,
		URL:               link,
		SpaceHint:         space,
	})
	if createErr != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		problem := "save_failed"
		if errors.Is(createErr, ErrInvalidCapture) {
			problem = "invalid"
		}
		if request.UIVersion >= 5 && hadState {
			// Update only the error row when the client already holds state.Operation. The existing fields stay
			// exactly as the client has them, including drafts longer than the field-value limit.
			words := wordsFor(request.Locale)
			return &wire.ActionResult{Items: []wire.Component{problemComponent(words.text(problem))}}, nil
		}
		view, err := p.inboxView(ctx, request.Locale, state, note, link, space, problem, false)
		return &wire.ActionResult{View: view}, err
	}

	next := state
	newOperation, err := p.operationID()
	if err != nil {
		return nil, err
	}
	next.Operation = newOperation
	next.Detail = ""
	// The capture is already committed, so keep returning the acknowledgement view even if refreshing the list fails.
	view, err := p.inboxView(ctx, request.Locale, next, "", "", "", "", true)
	if err != nil {
		return nil, err
	}
	words := wordsFor(request.Locale)
	toast := words.text("saved")
	if receipt.Duplicate {
		toast = words.text("duplicate")
	}
	return &wire.ActionResult{View: view, Toast: toast}, nil
}

// navView re-renders the page after a navigation action, preserving the form drafts the client sent.
func (p *page) navView(ctx context.Context, locale string, state pageState, note, link, space string) (*wire.ActionResult, error) {
	view, err := p.inboxView(ctx, locale, state, note, link, space, "", false)
	return &wire.ActionResult{View: view}, err
}

func (p *page) state(raw string) (pageState, bool, error) {
	var state pageState
	if raw != "" {
		_ = json.Unmarshal([]byte(raw), &state) // Malformed or old state simply starts a new operation.
	}
	if clientOperationIDPattern.MatchString(state.Operation) {
		return state, true, nil
	}
	id, err := p.operationID()
	if err != nil {
		return pageState{}, false, err
	}
	state.Operation = id
	return state, false, nil
}

func (p *page) inboxView(ctx context.Context, locale string, state pageState, note, link, space, problem string, keepAfterCommit bool) (*wire.View, error) {
	words := wordsFor(locale)
	view := &wire.View{Title: words.text("title"), State: ext.EncodeState(state), NoCache: true}
	service := p.currentService()
	if service == nil || !service.Available() {
		view.Sections = []wire.Section{{Items: []wire.Component{{Type: wire.ComponentText, Text: words.text("unavailable")}}}}
		return view, nil
	}

	formItems := []wire.Component{
		{
			Type: wire.ComponentField, Kind: wire.FieldKindMultiline, Key: "capture-note", Name: "note",
			Label: words.text("form_note"), Value: boundedFieldValue(note), Placeholder: words.text("form_note_placeholder"),
		},
		{
			Type: wire.ComponentField, Kind: wire.FieldKindText, Key: "capture-link", Name: "link",
			Label: words.text("form_link"), Value: boundedFieldValue(link), Placeholder: words.text("form_link_placeholder"),
		},
		{
			Type: wire.ComponentField, Kind: wire.FieldKindText, Key: "capture-space", Name: "space",
			Label: words.text("form_space"), Value: boundedFieldValue(space), Placeholder: words.text("form_space_placeholder"),
		},
		{
			Type: wire.ComponentButton, Key: "capture-save", Title: words.text("save"),
			Action: &wire.Action{ID: actionSave, Submit: true},
		},
	}
	problemText := ""
	if problem != "" {
		problemText = words.text(problem)
	}
	if draftOversized(note, link) {
		warning := words.text("draft_too_large")
		if problemText == "" {
			problemText = warning
		} else if problem != "draft_too_large" {
			problemText += " " + warning
		}
	}
	if problemText == "" {
		// Keep a stable key so UI version 5+ can replace this row in place after a failed action. A blank paragraph
		// is valid in every protocol version and avoids relying on the newer Visible binding.
		formItems = append(formItems, wire.Component{Type: wire.ComponentText, Key: "capture-problem", Text: " "})
	} else {
		formItems = append(formItems, problemComponent(problemText))
	}
	view.Sections = append(view.Sections, wire.Section{Key: "capture-compose", Items: formItems})

	active, err := service.Active(ctx)
	if err != nil {
		if !keepAfterCommit && ctx.Err() != nil {
			return nil, ctx.Err()
		}
		view.Sections = append(view.Sections, wire.Section{Items: []wire.Component{{
			Type: wire.ComponentText, Text: words.text("list_failed"),
		}}})
		return view, nil
	}
	view.Sections = append(view.Sections, activeSection(words, active))

	if state.Detail != "" {
		detail, detailErr := p.detailSection(ctx, words, service, CaptureID(state.Detail))
		if detailErr != nil {
			view.Sections = append(view.Sections, wire.Section{Items: []wire.Component{{
				Type: wire.ComponentText, Key: "capture-detail-failed", Text: words.text("detail_failed"),
			}}})
		} else {
			view.Sections = append(view.Sections, detail)
		}
	} else if state.History {
		page, historyErr := service.History(ctx, HistoryCursor(state.Before), historyEntryMost)
		if historyErr != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			view.Sections = append(view.Sections, wire.Section{Key: "capture-history", Items: []wire.Component{{
				Type: wire.ComponentText, Text: words.text("history_failed"),
			}}})
		} else {
			// Keep Before as this page's start cursor; Next is only consumed when the owner clicks older. Opening
			// detail and coming back therefore re-renders the same page.
			state.Next = string(page.Next)
			view.Sections = append(view.Sections, historySection(words, page, state.Before, state.Next))
		}
	} else {
		view.Sections = append(view.Sections, wire.Section{Key: "capture-history-open", Items: []wire.Component{{
			Type: wire.ComponentButton, Key: "capture-history-open-button", Title: words.text("history_open"),
			Action: &wire.Action{ID: actionHistory, Submit: true},
		}}})
	}
	view.State = ext.EncodeState(state)
	return view, nil
}

func draftOversized(note, link string) bool {
	return utf8.RuneCountInString(note) > fieldValueMost || utf8.RuneCountInString(link) > fieldValueMost
}

func boundedFieldValue(value string) string {
	if utf8.RuneCountInString(value) > fieldValueMost {
		return ""
	}
	return value
}

func problemComponent(text string) wire.Component {
	return wire.Component{Type: wire.ComponentText, Key: "capture-problem", Text: text}
}

func activeSection(words messages, active ActiveList) wire.Section {
	section := wire.Section{Key: "capture-active", Title: words.text("active_title")}
	if active.Waiting == 0 {
		section.Items = []wire.Component{{Type: wire.ComponentText, Text: words.text("active_empty")}}
		return section
	}
	// The badge counts only new + failed. Sorted rows are not waiting for the owner's attention, so they must not be
	// folded into the badge even though Waiting (new+sorted+failed) still feeds the briefing.
	if active.Attention > 0 {
		section.Items = append(section.Items, wire.Component{
			Type:  wire.ComponentRow,
			Key:   "capture-attention",
			Title: words.count("attention_count", active.Attention),
			Badge: &wire.Badge{Text: itoa(active.Attention), Tone: wire.ToneCaution},
		})
	} else {
		section.Items = append(section.Items, wire.Component{
			Type: wire.ComponentRow, Key: "capture-waiting", Title: words.count("waiting_count", active.Waiting),
		})
	}
	if active.Sorted > 0 {
		section.Items = append(section.Items, wire.Component{
			Type: wire.ComponentText, Key: "capture-sorted", Style: wire.TextStyleSecondary,
			Text: words.count("sorted_count", active.Sorted),
		})
	}
	if active.New > 0 {
		section.Items = append(section.Items, wire.Component{
			Type: wire.ComponentText, Key: "capture-pending", Style: wire.TextStyleSecondary,
			Text: words.count("pending_count", active.New),
		})
	}
	if active.Failed > 0 {
		section.Items = append(section.Items, wire.Component{
			Type: wire.ComponentText, Key: "capture-failed", Style: wire.TextStyleSecondary,
			Text: words.count("failed_count", active.Failed),
		})
	}
	if active.Sensitive > 0 {
		section.Items = append(section.Items, wire.Component{
			Type: wire.ComponentText, Key: "capture-sensitive", Style: wire.TextStyleSecondary,
			Text: words.count("sensitive_count", active.Sensitive),
		})
	}
	shown := min(len(active.Entries), 5)
	usedKeys := make(map[string]struct{}, shown)
	for _, entry := range active.Entries[:shown] {
		subtitle := words.text("status_" + string(entry.Status))
		if entry.Track != "" {
			if subtitle != "" {
				subtitle = entry.Track + " · " + subtitle
			} else {
				subtitle = entry.Track
			}
		}
		section.Items = append(section.Items, wire.Component{
			Type: wire.ComponentRow, Key: entryRowKey(entry.ID, usedKeys), Title: entry.Title, Subtitle: subtitle,
		})
	}
	if len(active.Entries) > shown {
		section.Footer = words.count("more_entries", len(active.Entries)-shown)
	}
	if active.More {
		section.Footer = joinFooter(section.Footer, words.text("showing_newest"))
	}
	return section
}

// ownerTitle names a row for the owner-only history and detail views. Unlike SafeTitle it never hides the owner's
// own text; this section is only rendered in the authenticated extension page.
func ownerTitle(capture Capture) string {
	title := oneLine(capture.Classification.Title)
	if title == "" {
		title = oneLine(strings.Join([]string{capture.Text, capture.URL}, " "))
	}
	return clipRunes(title, fieldValueMost)
}

func historySubtitle(words messages, capture Capture) string {
	parts := []string{words.text("status_" + string(capture.Status))}
	if !capture.CreatedAt.IsZero() {
		parts = append(parts, capture.CreatedAt.UTC().Format("2006-01-02 15:04"))
	}
	if capture.SpaceHint != "" {
		parts = append(parts, capture.SpaceHint)
	}
	return strings.Join(parts, " · ")
}

// historySection renders one page. startCursor is the cursor that produced this page (non-empty on older pages, so
// the newer button returns to the first page); nextCursor is the cursor for the following page and enables older.
func historySection(words messages, page HistoryPage, startCursor, nextCursor string) wire.Section {
	section := wire.Section{Key: "capture-history", Title: words.text("history_title")}
	section.Items = append(section.Items, wire.Component{
		Type: wire.ComponentButton, Key: "capture-history-close", Title: words.text("history_close"),
		Action: &wire.Action{ID: actionHome, Submit: true},
	})
	if len(page.Rows) == 0 {
		section.Items = append(section.Items, wire.Component{Type: wire.ComponentText, Text: words.text("history_empty")})
		return section
	}
	if startCursor != "" {
		section.Items = append(section.Items, wire.Component{
			Type: wire.ComponentButton, Key: "capture-history-newer", Title: words.text("history_newer"),
			Action: &wire.Action{ID: actionNewer, Submit: true},
		})
	}
	usedKeys := make(map[string]struct{}, len(page.Rows))
	for _, capture := range page.Rows {
		section.Items = append(section.Items, wire.Component{
			Type:     wire.ComponentRow,
			Key:      historyEntryKey(capture.ID, usedKeys),
			Title:    ownerTitle(capture),
			Subtitle: historySubtitle(words, capture),
			Action: &wire.Action{
				ID:     actionDetail,
				Submit: true,
				Values: map[string]string{"id": string(capture.ID)},
			},
		})
	}
	if nextCursor != "" {
		section.Items = append(section.Items, wire.Component{
			Type: wire.ComponentButton, Key: "capture-history-older", Title: words.text("history_older"),
			Action: &wire.Action{ID: actionOlder, Submit: true},
		})
	}
	return section
}

// historyEntryKey namespaces history row keys separately from the active section so the same capture can appear in
// both without a duplicate component key.
func historyEntryKey(id CaptureID, used map[string]struct{}) string {
	return entryRowKeyWithPrefix(id, used, "capture-history-entry-")
}

func (p *page) detailSection(ctx context.Context, words messages, service *Service, id CaptureID) (wire.Section, error) {
	capture, err := service.Capture(ctx, id)
	if err != nil {
		return wire.Section{}, err
	}
	items := []wire.Component{{
		Type: wire.ComponentButton, Key: "capture-detail-back", Title: words.text("detail_back"),
		Action: &wire.Action{ID: actionBack, Submit: true},
	}}
	items = append(items, wire.Component{
		Type: wire.ComponentText, Key: "capture-detail-title", Text: ownerTitle(capture),
	})
	items = append(items,
		detailMetaRow(words.text("detail_status"), words.text("status_"+string(capture.Status)), "capture-detail-status"),
		detailMetaRow(words.text("detail_created"), capture.CreatedAt.UTC().Format("2006-01-02 15:04 UTC"), "capture-detail-created"),
	)
	if !capture.UpdatedAt.IsZero() && !capture.UpdatedAt.Equal(capture.CreatedAt) {
		items = append(items, detailMetaRow(words.text("detail_updated"),
			capture.UpdatedAt.UTC().Format("2006-01-02 15:04 UTC"), "capture-detail-updated"))
	}
	items = append(items, wire.Component{
		Type: wire.ComponentText, Key: "capture-detail-origin",
		Text: words.format("detail_origin", "{source}", string(capture.Source), "{kind}", string(capture.Kind)),
	})
	if capture.SpaceHint != "" {
		items = append(items, detailMetaRow(words.text("detail_space"), capture.SpaceHint, "capture-detail-space"))
	}
	if capture.URL != "" {
		items = append(items, wire.Component{
			Type: wire.ComponentText, Key: "capture-detail-url-label", Text: words.text("detail_link"),
		})
		for i, chunk := range chunkRunes(capture.URL, fieldValueMost) {
			items = append(items, wire.Component{
				Type: wire.ComponentText, Key: fmt.Sprintf("capture-detail-url-%d", i), Text: chunk,
			})
		}
	}
	for i, chunk := range chunkRunes(capture.Text, fieldValueMost) {
		items = append(items, wire.Component{
			Type: wire.ComponentText, Key: fmt.Sprintf("capture-detail-text-%d", i), Text: chunk,
		})
	}
	if capture.Classification.Tagged {
		categories := capture.VisibleCategories()
		if len(categories) == 0 {
			items = append(items, detailMetaRow(words.text("detail_categories"), words.text("detail_no_categories"), "capture-detail-categories"))
		} else {
			names := make([]string, 0, len(categories))
			for _, category := range categories {
				names = append(names, category.Name)
			}
			items = append(items, detailMetaRow(words.text("detail_categories"), strings.Join(names, ", "), "capture-detail-categories"))
		}
	} else {
		items = append(items, detailMetaRow(words.text("detail_categories"), words.text("detail_untagged"), "capture-detail-categories"))
	}
	if capture.FiledTo != nil {
		ref := capture.FiledTo.Ref
		if capture.FiledTo.Track != "" {
			ref = capture.FiledTo.Track + " · " + ref
		}
		items = append(items, detailMetaRow(words.text("detail_filed"), ref, "capture-detail-filed"))
	}
	return wire.Section{Key: "capture-detail", Title: words.text("detail_title"), Items: items}, nil
}

func detailMetaRow(label, value, key string) wire.Component {
	return wire.Component{
		Type: wire.ComponentRow, Key: key, Title: label, Subtitle: value,
	}
}

func chunkRunes(value string, limit int) []string {
	if value == "" {
		return nil
	}
	runes := []rune(value)
	if len(runes) <= limit {
		return []string{value}
	}
	chunks := make([]string, 0, len(runes)/limit+1)
	for start := 0; start < len(runes); start += limit {
		end := min(start+limit, len(runes))
		chunks = append(chunks, string(runes[start:end]))
	}
	return chunks
}

func entryRowKey(id CaptureID, used map[string]struct{}) string {
	return entryRowKeyWithPrefix(id, used, "capture-entry-")
}

func entryRowKeyWithPrefix(id CaptureID, used map[string]struct{}, prefix string) string {
	const keyMax = 128
	base := ""
	if id != "" {
		candidate := prefix + string(id)
		if utf8.RuneCountInString(candidate) <= keyMax {
			base = candidate
		}
	}
	if base == "" {
		sum := sha256.Sum256([]byte(id))
		base = prefix + hex.EncodeToString(sum[:16])
	}
	key := base
	for suffix := 2; ; suffix++ {
		if _, exists := used[key]; !exists {
			used[key] = struct{}{}
			return key
		}
		tail := "-" + strconv.Itoa(suffix)
		if utf8.RuneCountInString(base)+len(tail) > keyMax {
			sum := sha256.Sum256([]byte(id))
			base = prefix + hex.EncodeToString(sum[:16])
		}
		key = base + tail
	}
}

func joinFooter(first, second string) string {
	if first == "" {
		return second
	}
	return first + " " + second
}

func (p *page) renderCard(ctx context.Context, request *ext.UIRequest) (*wire.View, error) {
	if request == nil {
		return nil, &ext.Error{Code: "invalid", Message: "ui request is required"}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	words := wordsFor(request.Locale)
	view := &wire.View{Title: words.text("title"), NoCache: true}
	service := p.currentService()
	if service == nil || !service.Available() {
		view.Sections = []wire.Section{{Items: []wire.Component{{Type: wire.ComponentText, Text: words.text("unavailable")}}}}
		return view, nil
	}
	active, err := service.Active(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		view.Sections = []wire.Section{{Items: []wire.Component{{Type: wire.ComponentText, Text: words.text("list_failed")}}}}
		return view, nil
	}
	section := wire.Section{}
	switch {
	case active.Attention == 0:
		section.Items = []wire.Component{{Type: wire.ComponentText, Text: words.text("card_empty")}}
	default:
		section.Items = []wire.Component{{
			Type: wire.ComponentMetric, Label: words.text("active_title"), Value: itoa(active.Attention),
			Detail: words.count("card_attention", active.Attention),
		}}
		if active.Sensitive > 0 {
			section.Items = append(section.Items, wire.Component{
				Type: wire.ComponentText, Style: wire.TextStyleSecondary,
				Text: words.count("card_private", active.Sensitive),
			})
		}
	}
	view.Sections = []wire.Section{section}
	return view, nil
}

// BriefLines renders the privacy-safe briefing. It is deliberately independent of the owner-only list view: only
// entries already judged safe have a title or track, and every other row is represented by a count.
func BriefLines(brief Brief, locale string) []string {
	words := wordsFor(locale)
	var lines []string
	if brief.Waiting > 0 {
		lines = append(lines, words.count("brief_waiting", brief.Waiting))
	}
	lines = append(lines, filedLines(words, brief)...)
	if brief.Sensitive > 0 {
		lines = append(lines, words.count("brief_count", brief.Sensitive))
	}
	return lines
}

// filedLines are the filed captures that may be named, then how many more there are.
func filedLines(words messages, brief Brief) []string {
	var lines []string
	for _, entry := range brief.Entries {
		lines = append(lines, filedLine(words, entry))
	}
	if brief.More > 0 {
		lines = append(lines, words.count("brief_more", brief.More))
	}
	return lines
}

func filedLine(words messages, entry BriefEntry) string {
	if entry.Track == "" {
		return words.format("brief_filed", "{title}", entry.Title)
	}
	return words.format("brief_filed_track", "{title}", entry.Title, "{track}", entry.Track)
}
