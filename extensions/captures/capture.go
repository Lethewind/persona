package main

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Limits copied from the current capture write plane. They keep one note small enough for a model, a list and the
// bounded record store without changing the existing clients' payload expectations.
const (
	textMost        = 32 << 10
	urlMost         = 2048
	activeListMost  = 200
	briefRowsMost   = 5
	briefTitleMost  = 60
	maxSortAttempts = 5
)

// categoryLimit bounds the live and removed category lists independently.
const categoryLimit = 32

var clientOperationIDPattern = regexp.MustCompile(`^[A-Za-z0-9._:-]{8,128}$`)

// Source is where a capture came from. It is the same closed vocabulary the current host writer accepts.
type Source string

const (
	SourceShareIOS     Source = "share_ios"
	SourceShareAndroid Source = "share_android"
	SourceWatch        Source = "watch"
	SourceSiri         Source = "siri"
	SourceWeb          Source = "web"
	SourceFeishu       Source = "feishu"
	SourceShortcut     Source = "shortcut"
)

// Kind is the capture payload kind. Images and files are intentionally not part of this staging slice.
type Kind string

const (
	KindText  Kind = "text"
	KindURL   Kind = "url"
	KindVoice Kind = "voice"
)

// Status is a capture's position in the inbox workflow.
type Status string

const (
	StatusNew       Status = "new"
	StatusSorted    Status = "sorted"
	StatusFiled     Status = "filed"
	StatusDismissed Status = "dismissed"
	StatusFailed    Status = "failed"
)

// ActiveStatuses are the rows the active inbox and the waiting brief count. Filed and dismissed rows are history.
func ActiveStatuses() []Status {
	return []Status{StatusNew, StatusSorted, StatusFailed}
}

// Scope is the trusted owner and installation partition for every record operation. It never comes from page
// values, query parameters or the capture payload; the future host record adapter supplies it from authenticated
// process context.
type Scope struct {
	Owner        string
	Installation string
}

func (s Scope) validate() error {
	if !validScopePart(s.Owner) || !validScopePart(s.Installation) {
		return errors.New("trusted owner and installation scope are required")
	}
	return nil
}

func validScopePart(value string) bool {
	return value != "" && len(value) <= 200 && strings.TrimSpace(value) == value &&
		!strings.ContainsFunc(value, func(r rune) bool { return unicode.IsControl(r) })
}

// CaptureID identifies one stored capture. The service mints it; it is opaque to clients.
type CaptureID string

// OperationID is the client's own identity for one logical save. The same value is resent after a lost reply and is
// unique within the trusted Scope.
type OperationID string

// Category is one information tag. RemovedByUser tags stay in storage so classification cannot add them back, but
// they are not part of the live category projection.
type Category struct {
	Name          string `json:"name"`
	RemovedByUser bool   `json:"removed_by_user,omitempty"`
}

// Classification is the asynchronous result. Tagged is separate from Categories: a successful tagging call with no
// categories still proves the row was looked at; an untagged row remains sensitive outside the owner-only list.
type Classification struct {
	Title      string  `json:"title,omitempty"`
	Track      string  `json:"track,omitempty"`
	Action     string  `json:"action,omitempty"`
	Confidence float64 `json:"confidence,omitempty"`
	// AutoFile is optional since the handoff. nil is the market plugin's historical default (every sorted row may be
	// filed); an explicit false marks a built-in manual row that must never be auto-filed; true continues automatic
	// filing. Online classification leaves it nil, preserving the released market behaviour.
	AutoFile   *bool      `json:"auto_file,omitempty"`
	Deep       bool       `json:"deep,omitempty"`
	Categories []Category `json:"categories,omitempty"`
	Tagged     bool       `json:"tagged"`
}

// FiledTo says where a classified capture was filed. Ref is the knowledge base's own key of the document, docs/<id>.
type FiledTo struct {
	Track string `json:"track,omitempty"`
	Ref   string `json:"ref,omitempty"`
}

// Capture is one persisted quick note. Text and URL are owner data: logs, briefs and non-owner projections must not
// copy them unless Sensitive is false and the caller is the owner-only list.
type Capture struct {
	ID                CaptureID      `json:"id"`
	ClientOperationID OperationID    `json:"client_operation_id"`
	CreatedAt         time.Time      `json:"created_at"`
	UpdatedAt         time.Time      `json:"updated_at"`
	Source            Source         `json:"source"`
	Kind              Kind           `json:"kind"`
	Text              string         `json:"text,omitempty"`
	URL               string         `json:"url,omitempty"`
	SpaceHint         string         `json:"space_hint,omitempty"`
	Status            Status         `json:"status"`
	Classification    Classification `json:"classification"`
	FiledTo           *FiledTo       `json:"filed_to,omitempty"`
	Attempts          int            `json:"attempts,omitempty"`
	FileAttempts      int            `json:"file_attempts,omitempty"`
	Notice            *Notice        `json:"notice,omitempty"`
}

// Notice is a message about a sorted capture that is still to be sent. It is committed together with the sort result, so
// neither a lost reply nor a restart loses it, and it is cleared once it was accepted or given up on.
type Notice struct {
	Attempts int `json:"attempts,omitempty"`
}

// Untagged reports whether classification has never produced a tag result for this row.
func (c Capture) Untagged() bool { return !c.Classification.Tagged }

// VisibleCategories are the live, non-empty categories after user removals.
func (c Capture) VisibleCategories() []Category {
	out := make([]Category, 0, len(c.Classification.Categories))
	for _, category := range c.Classification.Categories {
		if category.RemovedByUser || strings.TrimSpace(category.Name) == "" {
			continue
		}
		out = append(out, category)
	}
	return out
}

// Merge against the current record on every write attempt. With unknown space defaults,
// only a category that survives user removals can establish a tag result.
func (c *Capture) mergeClassification(result Classification) {
	if result.AutoFile == nil {
		result.AutoFile = c.Classification.AutoFile
	}
	categories, hasLive := mergeCategories(c.Classification.Categories, result.Categories)
	result.Categories = categories
	result.Tagged = result.Tagged || hasLive
	c.Classification = result
}

// mergeCategories unions the retained live tags from the stored row with a new classification result so an imported
// category survives a later model answer that omits it. User-removed tombstones win over every live source, and
// tombstones and live tags are bounded independently so tombstones can never crowd out a sensitive category.
func mergeCategories(existing, incoming []Category) (categories []Category, hasLive bool) {
	removed := make(map[string]struct{})
	tombstones := make([]Category, 0, len(existing))
	addTombstone := func(category Category) {
		if !category.RemovedByUser || len(tombstones) >= categoryLimit {
			return
		}
		name := strings.TrimSpace(category.Name)
		if name == "" || len([]rune(name)) > 64 {
			return
		}
		key := strings.ToLower(name)
		if _, exists := removed[key]; exists {
			return
		}
		removed[key] = struct{}{}
		tombstones = append(tombstones, Category{Name: name, RemovedByUser: true})
	}
	for _, category := range existing {
		addTombstone(category)
	}
	for _, category := range incoming {
		addTombstone(category)
	}
	live := make([]Category, 0, len(existing)+len(incoming))
	seen := make(map[string]struct{}, len(existing)+len(incoming))
	addLive := func(category Category) {
		if category.RemovedByUser {
			return
		}
		name := strings.TrimSpace(category.Name)
		if name == "" || len([]rune(name)) > 64 {
			return
		}
		key := strings.ToLower(name)
		if _, wasRemoved := removed[key]; wasRemoved {
			return
		}
		if _, exists := seen[key]; exists || len(live) >= categoryLimit {
			return
		}
		seen[key] = struct{}{}
		live = append(live, Category{Name: name})
	}
	// Stored tags first, then the model result: a re-classification must not drop a trusted imported tag merely
	// because the model returned an empty category list.
	for _, category := range existing {
		addLive(category)
	}
	for _, category := range incoming {
		addLive(category)
	}
	if len(tombstones) == 0 && len(live) == 0 {
		return nil, false
	}
	out := make([]Category, 0, len(tombstones)+len(live))
	out = append(out, tombstones...)
	out = append(out, live...)
	return out, len(live) > 0
}

// Sensitive preserves the current product rule: an untagged capture, or one carrying any live category, is named
// nowhere outside the owner-only capture list. Such a row contributes only to counts.
func (c Capture) Sensitive() bool {
	return c.Untagged() || len(c.VisibleCategories()) > 0
}

// SafeTitle returns a one-line title only for a capture allowed to be named in a brief or shared projection. The
// boolean is false for every sensitive row, so callers cannot accidentally fall back to its text or URL.
func (c Capture) SafeTitle() (string, bool) {
	if c.Sensitive() {
		return "", false
	}
	title := oneLine(c.Classification.Title)
	if title == "" {
		title = oneLine(strings.Join([]string{c.Text, safeFallbackURL(c.URL)}, " "))
	}
	title = clipRunes(title, briefTitleMost)
	return title, title != ""
}

// safeFallbackURL strips userinfo credentials, query parameters, and fragments before a raw URL can
// appear in a shared projection (cards, push notifications, or routine briefings). Malformed URLs
// fail closed to empty so unparseable credentials cannot leak into public projections.
func safeFallbackURL(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	u, err := url.Parse(trimmed)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return ""
	}
	u.User = nil
	u.RawQuery = ""
	u.ForceQuery = false
	u.Fragment = ""
	u.RawFragment = ""
	return u.String()
}

// title is the sorted title, or the start of the note when sorting gave none. It ignores sensitivity: outside the owner's
// own list and documents, use SafeTitle.
func (c Capture) title() string {
	title := oneLine(c.Classification.Title)
	if title == "" {
		title = oneLine(strings.Join([]string{c.Text, c.URL}, " "))
	}
	return clipRunes(title, briefTitleMost)
}

// SafeTrack returns the filed or suggested track only for a capture that may be named outside the list.
func (c Capture) SafeTrack() (string, bool) {
	if c.Sensitive() {
		return "", false
	}
	if c.FiledTo != nil {
		if track := oneLine(c.FiledTo.Track); track != "" {
			return clipRunes(track, briefTitleMost), true
		}
	}
	if track := oneLine(c.Classification.Track); track != "" {
		return clipRunes(track, briefTitleMost), true
	}
	return "", false
}

// oneLine also drops control characters: the host refuses a whole briefing answer that contains one.
func oneLine(value string) string {
	return strings.Join(strings.FieldsFunc(value, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }), " ")
}

func clipRunes(value string, limit int) string {
	runes := []rune(value)
	if len(runes) <= limit {
		return value
	}
	if limit <= 0 {
		return ""
	}
	// Reserve room for the ellipsis itself so the result never exceeds the component's string limit.
	const ellipsis = "…"
	head := limit - utf8.RuneCountInString(ellipsis)
	return string(runes[:head]) + ellipsis
}

// CreateInput is one requested save. All fields are untrusted; Scope is deliberately absent and supplied by the
// service's trusted construction instead.
type CreateInput struct {
	ClientOperationID string
	Source            string
	Kind              string
	Text              string
	URL               string
	SpaceHint         string
}

type normalizedCreate struct {
	OperationID OperationID
	Source      Source
	Kind        Kind
	Text        string
	URL         string
	SpaceHint   string
}

var (
	// ErrStoreUnavailable means no durable store is wired. Callers must not claim that a save succeeded.
	ErrStoreUnavailable = errors.New("capture record store unavailable")
	// ErrInvalidCapture marks a request that failed the same payload rules as the current write plane.
	ErrInvalidCapture = errors.New("invalid capture")
)

func invalidCapture(field string) error {
	return fmt.Errorf("%w: %s", ErrInvalidCapture, field)
}

func normalizeCreate(in CreateInput) (normalizedCreate, error) {
	out := normalizedCreate{
		OperationID: OperationID(in.ClientOperationID),
		Text:        strings.TrimSpace(in.Text),
		URL:         strings.TrimSpace(in.URL),
		SpaceHint:   strings.TrimSpace(in.SpaceHint),
	}
	if !clientOperationIDPattern.MatchString(in.ClientOperationID) {
		return out, invalidCapture("client_operation_id")
	}
	switch Source(in.Source) {
	case SourceShareIOS, SourceShareAndroid, SourceWatch, SourceSiri, SourceWeb, SourceFeishu, SourceShortcut:
		out.Source = Source(in.Source)
	default:
		return out, invalidCapture("source")
	}
	switch Kind(in.Kind) {
	case KindText, KindURL, KindVoice:
		out.Kind = Kind(in.Kind)
	default:
		return out, invalidCapture("kind")
	}
	if !utf8.ValidString(out.Text) || len(out.Text) > textMost {
		return out, invalidCapture("text")
	}
	if !utf8.ValidString(out.URL) {
		return out, invalidCapture("url")
	}
	if !utf8.ValidString(out.SpaceHint) {
		return out, invalidCapture("space_hint")
	}
	if (out.Text == "" || oneLine(out.Text) == "") && out.URL == "" {
		return out, invalidCapture("text_or_url")
	}
	if out.Kind == KindURL && out.URL == "" {
		return out, invalidCapture("url_required")
	}
	if out.URL != "" {
		completed, ok := completeBareURL(out.URL)
		if !ok || len(completed) > urlMost {
			return out, invalidCapture("url")
		}
		out.URL = completed
	}
	if out.SpaceHint != "" && (len(out.SpaceHint) > 128 || strings.ContainsFunc(out.SpaceHint, func(r rune) bool {
		return unicode.IsControl(r)
	})) {
		return out, invalidCapture("space_hint")
	}
	return out, nil
}

// completeBareURL adds https:// to a bare domain the owner typed without a scheme (example.com/path). Explicit
// http(s) URLs pass through; other schemes, email addresses, userinfo and malformed hosts are rejected rather than
// guessed. The scheme must start the string: a URL embedded in a query parameter does not count.
func completeBareURL(raw string) (string, bool) {
	if strings.ContainsFunc(raw, unicode.IsSpace) || strings.ContainsFunc(raw, func(r rune) bool {
		return unicode.IsControl(r)
	}) {
		return "", false
	}
	if idx := strings.Index(raw, "://"); idx > 0 && validSchemeToken(raw[:idx]) {
		u, err := url.Parse(raw)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
			return "", false
		}
		return raw, true
	}
	// A colon without "//" is host:port when the prefix looks like a host; otherwise it is a non-web scheme
	// such as mailto: and must not be turned into https://mailto:….
	if colon := strings.IndexByte(raw, ':'); colon > 0 {
		prefix := raw[:colon]
		if !looksLikeHostPrefix(prefix) && validSchemeToken(prefix) {
			return "", false
		}
	}
	candidate := "https://" + raw
	u, err := url.Parse(candidate)
	if err != nil || u.Hostname() == "" || u.User != nil || !validBareHost(u.Hostname()) {
		return "", false
	}
	return candidate, true
}

func validSchemeToken(token string) bool {
	if token == "" || len(token) > 32 {
		return false
	}
	for i, r := range token {
		switch {
		case r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z':
		case i > 0 && (r >= '0' && r <= '9' || r == '+' || r == '-' || r == '.'):
		default:
			return false
		}
	}
	return true
}

func looksLikeHostPrefix(prefix string) bool {
	return prefix == "localhost" || net.ParseIP(prefix) != nil || strings.Contains(prefix, ".")
}

func validBareHost(host string) bool {
	if host == "localhost" || net.ParseIP(host) != nil {
		return true
	}
	if host == "" || strings.Contains(host, "@") {
		return false
	}
	host = strings.TrimSuffix(host, ".")
	labels := strings.Split(host, ".")
	if len(labels) < 2 {
		return false
	}
	for _, label := range labels {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, r := range label {
			if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' ||
				unicode.IsLetter(r) || unicode.IsDigit(r) {
				continue
			}
			return false
		}
	}
	return true
}

// Receipt is the durable acknowledgement. Duplicate is true when this operation ID was already committed; ID and
// Status are then the existing row's current identity and state.
type Receipt struct {
	ID        CaptureID `json:"id"`
	Status    Status    `json:"status"`
	Duplicate bool      `json:"duplicate"`
}

func newCaptureID() (CaptureID, error) {
	var raw [8]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return CaptureID("cap_" + hex.EncodeToString(raw[:])), nil
}

func newPageOperationID() (string, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return "ui_" + hex.EncodeToString(raw[:]), nil
}

// captureIndexEntry is one index row a capture belongs to. The operations index stores the stable operation link;
// every other index stores the capture itself. Both online writes and the offline legacy converter build their
// batches from this single plan so keys, collections and sort keys can never drift.
type captureIndexEntry struct {
	Collection string
	Key        string
	SortKey    []byte
	// Link marks the operation index, whose value is operationLink rather than the capture JSON.
	Link bool
}

// captureIndexEntries returns every collection row for the capture's current state, in commit order. The main
// captures row and the operations link always come first; the state indexes follow.
func captureIndexEntries(capture Capture) []captureIndexEntry {
	createdSort := captureSortKey(capture.CreatedAt)
	entries := []captureIndexEntry{{
		Collection: recordCollectionCaptures,
		Key:        string(capture.ID),
		SortKey:    createdSort,
	}}
	if capture.ClientOperationID != "" {
		entries = append(entries, captureIndexEntry{
			Collection: recordCollectionOperations,
			Key:        string(capture.ClientOperationID),
			SortKey:    createdSort,
			Link:       true,
		})
	}
	if activeStatus(capture.Status) {
		entries = append(entries, captureIndexEntry{
			Collection: recordCollectionActive,
			Key:        string(capture.ID),
			SortKey:    createdSort,
		})
	}
	if needsSorting(capture) || needsNotice(capture) {
		entries = append(entries, captureIndexEntry{
			Collection: recordCollectionPending,
			Key:        string(capture.ID),
			SortKey:    createdSort,
		})
	}
	if capture.Status == StatusFiled {
		entries = append(entries, captureIndexEntry{
			Collection: recordCollectionFiled,
			Key:        string(capture.ID),
			SortKey:    captureSortKey(capture.UpdatedAt),
		})
	}
	return entries
}

// autoFileEnabled reports whether a sorted capture may continue into the knowledge base. nil keeps the released
// market default (every sorted row files); an explicit false blocks a built-in manual row imported at handoff.
func autoFileEnabled(classification Classification) bool {
	return classification.AutoFile == nil || *classification.AutoFile
}
