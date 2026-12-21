package inboxreconcile

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

const (
	// ListToolName is the read-only MCP tool for listing Persona Inbox items.
	ListToolName = "inbox_list"
	// GetToolName is the read-only MCP tool for inspecting a single Persona Inbox item.
	GetToolName = "inbox_get"

	defaultReadListLimit = 20
	maxReadListLimit     = 50
	maxReadSnippetRunes  = 180
	maxReadBodyRunes     = 8000
)

// ReadToolNames lists the read-only Inbox inspection MCP tools in canonical order.
var ReadToolNames = []string{ListToolName, GetToolName}

// IsReadTool reports whether name is one of the read-only Inbox inspection tools.
func IsReadTool(name string) bool {
	return name == ListToolName || name == GetToolName
}

// ListRequest holds validated arguments for inbox_list.
type ListRequest struct {
	status string
	source string
	folder string
	query  string
	limit  int
}

// ParseListRequest decodes and validates an inbox_list JSON argument payload.
func ParseListRequest(raw json.RawMessage) (ListRequest, error) {
	var in struct {
		Status string `json:"status"`
		Source string `json:"source"`
		Folder string `json:"folder"`
		Query  string `json:"query"`
		Limit  *int   `json:"limit"`
	}
	if len(strings.TrimSpace(string(raw))) > 0 {
		if err := json.Unmarshal(raw, &in); err != nil {
			return ListRequest{}, fmt.Errorf("arguments: %v", err)
		}
	}
	status := strings.ToLower(strings.TrimSpace(in.Status))
	if status == "" {
		status = "open"
	}
	switch status {
	case "open", "done", "all":
	default:
		return ListRequest{}, fmt.Errorf("status must be one of open, done, or all (got %q)", in.Status)
	}
	limit := defaultReadListLimit
	if in.Limit != nil {
		if *in.Limit < 1 {
			return ListRequest{}, errors.New("limit must be at least 1")
		}
		limit = min(*in.Limit, maxReadListLimit)
	}
	folder := strings.TrimSpace(in.Folder)
	if folder != "" && !strings.EqualFold(folder, "unfiled") {
		folder = normalizeReadFolder(folder)
		if folder == "" {
			return ListRequest{}, fmt.Errorf("folder %q has no name between the slashes", in.Folder)
		}
	} else if strings.EqualFold(folder, "unfiled") {
		folder = "unfiled"
	}
	return ListRequest{
		status: status,
		source: strings.ToLower(strings.TrimSpace(in.Source)),
		folder: folder,
		query:  strings.ToLower(strings.TrimSpace(in.Query)),
		limit:  limit,
	}, nil
}

// ParseGetRequest decodes and validates an inbox_get JSON argument payload.
func ParseGetRequest(raw json.RawMessage) (string, error) {
	var in struct {
		ID string `json:"id"`
	}
	if len(strings.TrimSpace(string(raw))) > 0 {
		if err := json.Unmarshal(raw, &in); err != nil {
			return "", fmt.Errorf("arguments: %v", err)
		}
	}
	id := strings.TrimSpace(in.ID)
	if id == "" {
		return "", errors.New("id is required")
	}
	return id, nil
}

// ReadItem is a read-only projection of one visible Persona Inbox item.
type ReadItem struct {
	id                string
	source            string
	sourceName        string
	kind              string
	title             string
	sender            string
	where             string
	folder            string
	tier              string
	status            string
	now               string
	version           string
	open              bool
	urgent            bool
	mentioned         bool
	read              bool
	count             int
	doneBy            string
	doneAt            *time.Time
	startedAt         time.Time
	updatedAt         time.Time
	summary           string
	recap             string
	preview           string
	body              string
	reason            string
	handlingState     string
	handlingReason    string
	suggestionKind    string
	suggestionSummary string
	suggestionText    string
	followNext        string
	parentKind        string
	parentID          string
}

// NewReadItem constructs a ReadItem with core identity and display metadata.
func NewReadItem(id, source, sourceName, kind, title, sender, where, folder, tier, status, now, version string) ReadItem {
	return ReadItem{
		id: id, source: source, sourceName: sourceName, kind: kind, title: title,
		sender: sender, where: where, folder: folder, tier: tier, status: status, now: now, version: version,
	}
}

// WithFlags attaches boolean state flags and item message count.
func (r ReadItem) WithFlags(open, urgent, mentioned, read bool, count int) ReadItem {
	r.open, r.urgent, r.mentioned, r.read, r.count = open, urgent, mentioned, read, count
	return r
}

// WithLifecycle attaches completion and timestamp metadata.
func (r ReadItem) WithLifecycle(doneBy string, doneAt *time.Time, startedAt, updatedAt time.Time) ReadItem {
	r.doneBy, r.doneAt, r.startedAt, r.updatedAt = doneBy, doneAt, startedAt, updatedAt
	return r
}

// WithText attaches summary, recap, preview, body, and reason text sections.
func (r ReadItem) WithText(summary, recap, preview, body, reason string) ReadItem {
	r.summary, r.recap, r.preview, r.body, r.reason = summary, recap, preview, body, reason
	return r
}

// WithHandling attaches handling state and error/reason detail.
func (r ReadItem) WithHandling(state, reason string) ReadItem {
	r.handlingState, r.handlingReason = state, reason
	return r
}

// WithSuggestion attaches pending suggestion metadata and draft text.
func (r ReadItem) WithSuggestion(kind, summary, text string) ReadItem {
	r.suggestionKind, r.suggestionSummary, r.suggestionText = kind, summary, text
	return r
}

// WithLinks attaches follow-up and parent reference details.
func (r ReadItem) WithLinks(followNext, parentKind, parentID string) ReadItem {
	r.followNext, r.parentKind, r.parentID = followNext, parentKind, parentID
	return r
}

func normalizeReadFolder(raw string) string {
	return assistantwire.NormalizeInboxFolder(raw)
}

func singleLine(s string) string {
	return strings.Join(strings.Fields(strings.TrimSpace(s)), " ")
}

func clipText(s string, maxRunes int) string {
	s = strings.TrimSpace(s)
	if maxRunes <= 0 || utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	r := []rune(s)
	return strings.TrimSpace(string(r[:maxRunes])) + "…"
}

func matchesListRequest(it ReadItem, req ListRequest) bool {
	switch req.status {
	case "open":
		if !it.open {
			return false
		}
	case "done":
		if it.open {
			return false
		}
	}
	if req.source != "" {
		src := strings.ToLower(strings.TrimSpace(it.source))
		name := strings.ToLower(strings.TrimSpace(it.sourceName))
		if src != req.source && name != req.source {
			return false
		}
	}
	if req.folder != "" {
		if req.folder == "unfiled" {
			if strings.TrimSpace(it.folder) != "" {
				return false
			}
		} else {
			f := normalizeReadFolder(it.folder)
			if f != req.folder && !strings.HasPrefix(f, req.folder+"/") {
				return false
			}
		}
	}
	if req.query != "" {
		haystack := strings.ToLower(strings.Join([]string{
			it.id, it.title, it.sender, it.where, it.folder, it.summary, it.recap, it.preview, it.source, it.sourceName,
		}, "\n"))
		if !strings.Contains(haystack, req.query) {
			return false
		}
	}
	return true
}

// FormatList filters, orders, and renders visible Inbox items for inbox_list.
func FormatList(items []ReadItem, req ListRequest) string {
	matched := make([]ReadItem, 0, len(items))
	for _, it := range items {
		if matchesListRequest(it, req) {
			matched = append(matched, it)
		}
	}
	sort.Slice(matched, func(i, j int) bool {
		if matched[i].open != matched[j].open {
			return matched[i].open
		}
		if matched[i].open && matched[i].urgent != matched[j].urgent {
			return matched[i].urgent
		}
		if !matched[i].updatedAt.Equal(matched[j].updatedAt) {
			return matched[i].updatedAt.After(matched[j].updatedAt)
		}
		return matched[i].id < matched[j].id
	})
	total := len(matched)
	if total == 0 {
		return fmt.Sprintf("No matching %s inbox items.", req.status)
	}
	shown := matched
	if len(shown) > req.limit {
		shown = shown[:req.limit]
	}
	var out strings.Builder
	fmt.Fprintf(&out, "Inbox items (%s): showing %d of %d", req.status, len(shown), total)
	if req.source != "" {
		fmt.Fprintf(&out, " · source=%s", req.source)
	}
	if req.folder != "" {
		fmt.Fprintf(&out, " · folder=%s", req.folder)
	}
	if req.query != "" {
		fmt.Fprintf(&out, " · query=%q", req.query)
	}
	out.WriteString("\n")
	for _, it := range shown {
		state := "open"
		if !it.open {
			state = "done"
		}
		src := it.sourceName
		if src == "" {
			src = it.source
		}
		fmt.Fprintf(&out, "- id=%s · [%s] · %s · %s", it.id, state, singleLine(src), clipText(singleLine(it.title), 90))
		if it.sender != "" {
			fmt.Fprintf(&out, " · from %s", clipText(singleLine(it.sender), 40))
		}
		if it.tier != "" {
			fmt.Fprintf(&out, " · tier=%s", it.tier)
		}
		if it.urgent {
			out.WriteString(" · urgent")
		}
		if it.folder != "" {
			fmt.Fprintf(&out, " · folder=%s", it.folder)
		}
		if it.suggestionKind != "" {
			fmt.Fprintf(&out, " · suggestion=%s", it.suggestionKind)
		}
		if !it.updatedAt.IsZero() {
			fmt.Fprintf(&out, " · %s", it.updatedAt.UTC().Format(time.RFC3339))
		}
		out.WriteString("\n")
		snippet := firstNonEmptyTrimmed(it.recap, it.summary, it.preview)
		if snippet != "" {
			fmt.Fprintf(&out, "  %s\n", clipText(singleLine(snippet), maxReadSnippetRunes))
		}
	}
	return strings.TrimRight(out.String(), "\n")
}

// FormatDetail renders a single visible Inbox item for inbox_get.
func FormatDetail(it ReadItem) string {
	var out strings.Builder
	state := "open"
	if !it.open {
		state = "done"
	}
	src := it.sourceName
	if src == "" {
		src = it.source
	}
	fmt.Fprintf(&out, "id: %s\n", it.id)
	fmt.Fprintf(&out, "status: %s", state)
	if !it.open && it.doneBy != "" {
		fmt.Fprintf(&out, " (done_by=%s)", it.doneBy)
	}
	out.WriteString("\n")
	if it.version != "" {
		fmt.Fprintf(&out, "version: %s\n", it.version)
	}
	if src != "" {
		fmt.Fprintf(&out, "source: %s", singleLine(src))
		if it.source != "" && !strings.EqualFold(it.source, src) {
			fmt.Fprintf(&out, " (%s)", it.source)
		}
		out.WriteString("\n")
	}
	if it.kind != "" {
		fmt.Fprintf(&out, "kind: %s\n", it.kind)
	}
	if it.title != "" {
		fmt.Fprintf(&out, "title: %s\n", singleLine(it.title))
	}
	if it.sender != "" {
		fmt.Fprintf(&out, "sender: %s\n", singleLine(it.sender))
	}
	if it.where != "" {
		fmt.Fprintf(&out, "where: %s\n", singleLine(it.where))
	}
	if it.folder != "" {
		fmt.Fprintf(&out, "folder: %s\n", it.folder)
	}
	if it.tier != "" {
		fmt.Fprintf(&out, "tier: %s\n", it.tier)
	}
	var flags []string
	if it.urgent {
		flags = append(flags, "urgent")
	}
	if it.mentioned {
		flags = append(flags, "mentioned")
	}
	if it.read {
		flags = append(flags, "read")
	}
	if len(flags) > 0 {
		fmt.Fprintf(&out, "flags: %s\n", strings.Join(flags, ", "))
	}
	if it.count > 0 {
		fmt.Fprintf(&out, "count: %d\n", it.count)
	}
	if !it.startedAt.IsZero() {
		fmt.Fprintf(&out, "started_at: %s\n", it.startedAt.UTC().Format(time.RFC3339))
	}
	if !it.updatedAt.IsZero() {
		fmt.Fprintf(&out, "updated_at: %s\n", it.updatedAt.UTC().Format(time.RFC3339))
	}
	if it.doneAt != nil && !it.doneAt.IsZero() {
		fmt.Fprintf(&out, "done_at: %s\n", it.doneAt.UTC().Format(time.RFC3339))
	}
	if it.now != "" {
		fmt.Fprintf(&out, "now: %s\n", it.now)
	}
	if it.handlingState != "" {
		fmt.Fprintf(&out, "handling: %s", it.handlingState)
		if it.handlingReason != "" {
			fmt.Fprintf(&out, " (%s)", clipText(singleLine(it.handlingReason), maxReadSnippetRunes))
		}
		out.WriteString("\n")
	}
	if it.followNext != "" {
		fmt.Fprintf(&out, "follow_next: %s\n", clipText(singleLine(it.followNext), maxReadSnippetRunes))
	}
	if it.parentKind != "" || it.parentID != "" {
		fmt.Fprintf(&out, "parent: %s %s\n", it.parentKind, it.parentID)
	}
	writeSection := func(label, body string) {
		body = strings.TrimSpace(body)
		if body == "" {
			return
		}
		fmt.Fprintf(&out, "\n%s:\n%s\n", label, clipText(body, maxReadBodyRunes))
	}
	writeSection("summary", it.summary)
	writeSection("recap", it.recap)
	writeSection("reason", it.reason)
	writeSection("preview", it.preview)
	if strings.TrimSpace(it.body) != "" && strings.TrimSpace(it.body) != strings.TrimSpace(it.preview) {
		writeSection("body", it.body)
	}
	if it.suggestionKind != "" || it.suggestionSummary != "" || it.suggestionText != "" {
		var parts []string
		if it.suggestionKind != "" {
			parts = append(parts, "kind="+it.suggestionKind)
		}
		if it.suggestionSummary != "" {
			parts = append(parts, clipText(singleLine(it.suggestionSummary), maxReadSnippetRunes))
		}
		if len(parts) > 0 {
			fmt.Fprintf(&out, "\nsuggestion: %s\n", strings.Join(parts, " · "))
		}
		if strings.TrimSpace(it.suggestionText) != "" {
			fmt.Fprintf(&out, "%s\n", clipText(it.suggestionText, maxReadBodyRunes))
		}
	}
	return strings.TrimRight(out.String(), "\n")
}

// FolderStat summarizes one Inbox folder for FormatFolders.
type FolderStat struct {
	path  string
	count int
	open  int
}

// NewFolderStat constructs a FolderStat summary row.
func NewFolderStat(path string, count, open int) FolderStat {
	return FolderStat{path: path, count: count, open: open}
}

// FoldersRequest holds validated arguments for inbox_folders.
type FoldersRequest struct {
	folder  string
	unfiled bool
}

// WantsItems reports whether the request asks to list items under a folder or unfiled.
func (r FoldersRequest) WantsItems() bool {
	return r.folder != "" || r.unfiled
}

// ParseFoldersRequest decodes and validates an inbox_folders JSON payload.
func ParseFoldersRequest(raw json.RawMessage) (FoldersRequest, error) {
	var a struct {
		Folder  string `json:"folder"`
		Unfiled bool   `json:"unfiled"`
	}
	if err := json.Unmarshal(raw, &a); err != nil {
		return FoldersRequest{}, fmt.Errorf("arguments: %v", err)
	}
	f := normalizeReadFolder(a.Folder)
	if f == "" && strings.TrimSpace(a.Folder) != "" {
		return FoldersRequest{}, fmt.Errorf("folder %q has no name between the slashes", a.Folder)
	}
	return FoldersRequest{folder: f, unfiled: a.Unfiled}, nil
}

// FormatFolders renders the inbox_folders response identically to the legacy root formatter.
func FormatFolders(autoFiling bool, folders []FolderStat, items []ReadItem, req FoldersRequest, maxItems int) string {
	var out strings.Builder
	if autoFiling {
		out.WriteString("Automatic filing is on: the triage model files new items that have no folder.\n")
	} else {
		out.WriteString("Automatic filing is off: only moves by the user (or inbox_move) file items.\n")
	}
	if len(folders) == 0 {
		out.WriteString("No folders in use.\n")
	} else {
		out.WriteString("Folders in use (items, open):\n")
		for _, x := range folders {
			fmt.Fprintf(&out, "- %s (%d, %d open)\n", x.path, x.count, x.open)
		}
	}
	if !req.WantsItems() {
		return out.String()
	}
	matched := make([]ReadItem, 0, len(items))
	for _, it := range items {
		if req.folder != "" && (it.folder == req.folder || strings.HasPrefix(it.folder, req.folder+"/")) || req.folder == "" && it.folder == "" {
			matched = append(matched, it)
		}
	}
	sort.Slice(matched, func(i, j int) bool {
		if matched[i].open != matched[j].open {
			return matched[i].open
		}
		return matched[i].updatedAt.After(matched[j].updatedAt)
	})
	where := "in no folder"
	if req.folder != "" {
		where = "in " + req.folder + " and below"
	}
	countStr := fmt.Sprintf("%d items", len(matched))
	if len(matched) == 1 {
		countStr = "1 item"
	}
	fmt.Fprintf(&out, "\n%s %s", countStr, where)
	if maxItems > 0 && len(matched) > maxItems {
		fmt.Fprintf(&out, " (the %d most recent open ones first)", maxItems)
		matched = matched[:maxItems]
	}
	out.WriteString(":\n")
	for _, it := range matched {
		fmt.Fprintf(&out, "- id=%s · %s · %s", it.id, it.sourceName, clipText(singleLine(it.title), 80))
		if it.sender != "" {
			fmt.Fprintf(&out, " · from %s", singleLine(it.sender))
		}
		if it.folder != "" && it.folder != req.folder {
			fmt.Fprintf(&out, " · folder %s", it.folder)
		}
		if !it.open {
			out.WriteString(" · done")
		}
		out.WriteString("\n")
	}
	return out.String()
}

// RunMove validates inbox_move arguments, verifies every id exists, and applies move to each item.
func RunMove(raw json.RawMessage, ready func() error, withLock func(func(exists func(string) bool)), move func(id string, folder *string) error) (string, error) {
	var a struct {
		Items  []string `json:"items"`
		Folder *string  `json:"folder"`
	}
	if err := json.Unmarshal(raw, &a); err != nil {
		return "", fmt.Errorf("arguments: %v", err)
	}
	if len(a.Items) == 0 || a.Folder == nil {
		return "", errors.New("items (ids from inbox_folders) and folder are required; folder \"\" takes the items out of every folder")
	}
	f := assistantwire.NormalizeInboxFolder(*a.Folder)
	if f == "" && strings.TrimSpace(*a.Folder) != "" {
		return "", fmt.Errorf("folder %q has no name between the slashes; nothing was moved", *a.Folder)
	}
	if err := ready(); err != nil {
		return "", err
	}
	var ids, unknown []string
	seen := map[string]bool{}
	withLock(func(exists func(string) bool) {
		for _, id := range a.Items {
			id = strings.TrimSpace(id)
			if seen[id] {
				continue
			}
			seen[id] = true
			if !exists(id) {
				unknown = append(unknown, id)
			} else {
				ids = append(ids, id)
			}
		}
	})
	if len(unknown) > 0 {
		return "", fmt.Errorf("no inbox item %s (ids come from inbox_folders); nothing was moved", strings.Join(unknown, ", "))
	}
	var failed []string
	for _, id := range ids {
		if err := move(id, &f); err != nil {
			failed = append(failed, id+" ("+err.Error()+")")
		}
	}
	moved := len(ids) - len(failed)
	where := "into " + f
	if f == "" {
		where = "out of every folder"
	}
	if len(failed) > 0 {
		return "", fmt.Errorf("moved %d of %d items %s; not moved: %s", moved, len(ids), where, strings.Join(failed, "; "))
	}
	countStr := fmt.Sprintf("%d items", moved)
	if moved == 1 {
		countStr = "1 item"
	}
	return fmt.Sprintf("Moved %s %s. They stay where they are put: the triage model no longer files them.", countStr, where), nil
}

// RunList parses raw arguments, loads visible Inbox items via load, and renders the filtered list.
func RunList(raw json.RawMessage, load func() ([]ReadItem, error)) (string, error) {
	req, err := ParseListRequest(raw)
	if err != nil {
		return "", err
	}
	items, err := load()
	if err != nil {
		return "", err
	}
	return FormatList(items, req), nil
}

// RunGet parses raw arguments, loads one visible Inbox item via load, and renders its details.
func RunGet(raw json.RawMessage, load func(id string) (ReadItem, bool, error)) (string, error) {
	id, err := ParseGetRequest(raw)
	if err != nil {
		return "", err
	}
	item, ok, err := load(id)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", ErrNotFound
	}
	return FormatDetail(item), nil
}

func firstNonEmptyTrimmed(vals ...string) string {
	idx := slices.IndexFunc(vals, func(s string) bool { return strings.TrimSpace(s) != "" })
	if idx < 0 {
		return ""
	}
	return strings.TrimSpace(vals[idx])
}
