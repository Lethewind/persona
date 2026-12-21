package inboxcontext

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/textfmt"
)

const (
	visibleDonePageFloor = 50
	visibleDaysPageSize  = 200

	// CodeExtensionConfirmForbidden is the HTTP error code returned when an extension token attempts to confirm a suggestion.
	CodeExtensionConfirmForbidden = "extension_confirm_forbidden"
	// CodeExtensionRuleForbidden is the HTTP error code returned when an extension token attempts to create a cross-chat inbox rule while a visibility boundary applies to the source.
	CodeExtensionRuleForbidden = "extension_rule_forbidden"
)

var (
	// VisibleDoneMaxPages bounds how many raw done-history pages an extension request scans before reporting truncated=true.
	VisibleDoneMaxPages = 200

	errExtensionConfirmForbidden = i18n.ErrEnglish("inbox-errors.extension_confirm_forbidden")
	errExtensionRuleForbidden    = i18n.ErrEnglish("inbox-errors.extension_rule_forbidden")
)

type bulkVisibilityKey struct{}

type bulkVisibilityOpt struct {
	cfg     *assistantwire.InboxVisibilityConfig
	allowed map[string]bool
	extID   string
}

// WithBulkVisibility attaches an extension's live visibility snapshot to ctx for filter-mode bulk filing.
func WithBulkVisibility(
	ctx context.Context,
	cfg *assistantwire.InboxVisibilityConfig,
	allowed map[string]bool,
) context.Context {
	return context.WithValue(ctx, bulkVisibilityKey{}, bulkVisibilityOpt{cfg: cfg, allowed: allowed})
}

// WithExtensionRuleContext attaches an extension's live visibility snapshot and extension ID to ctx
// for rule creation/editing routes.
func WithExtensionRuleContext(
	ctx context.Context,
	cfg *assistantwire.InboxVisibilityConfig,
	allowed map[string]bool,
	extID string,
) context.Context {
	return context.WithValue(ctx, bulkVisibilityKey{}, bulkVisibilityOpt{cfg: cfg, allowed: allowed, extID: strings.TrimSpace(extID)})
}

// BulkVisibility returns the active extension visibility snapshot attached to ctx, if any.
func BulkVisibility(ctx context.Context) (*assistantwire.InboxVisibilityConfig, map[string]bool, bool) {
	v, ok := ctx.Value(bulkVisibilityKey{}).(bulkVisibilityOpt)
	return v.cfg, v.allowed, ok
}

// RuleCreator returns the extension ID recorded on ctx for an extension rule mutation, or "" for owner callers.
func RuleCreator(ctx context.Context) string {
	v, _ := ctx.Value(bulkVisibilityKey{}).(bulkVisibilityOpt)
	return v.extID
}

// SuggestedReplyChainText returns the localized handling-chain label for a reply suggestion card,
// naming the publishing extension when publishedBy is non-empty instead of attributing it to the assistant.
func SuggestedReplyChainText(l i18n.Lang, publishedBy, publishedByName string) string {
	if publishedBy != "" {
		label := ExtensionLabel(publishedByName)
		if label == "" {
			label = ExtensionLabel(publishedBy)
		}
		return i18n.T(l, "assistant-inbox_chain.suggested_reply_extension", i18n.Args{"extension": label})
	}
	return i18n.T(l, "assistant-inbox_chain.suggested_reply")
}

// extensionLabelMax caps an extension's name where the Inbox shows it: a manifest's display name has no length limit.
const extensionLabelMax = 64

// ExtensionLabel is an extension's display name as the Inbox shows it (a reply card's published_by_extension_name,
// the handling chain): on one line and cut at a rune boundary to extensionLabelMax runes, an ellipsis marking the cut.
func ExtensionLabel(name string) string {
	return textfmt.Clip(textfmt.OneLine(name), extensionLabelMax)
}

// ParseDoneDaysZone validates an IANA timezone name for GET /api/v1/inbox/done/days.
// Rejects empty and "Local" so day buckets always reflect an explicit client timezone.
func ParseDoneDaysZone(tz string) (*time.Location, bool) {
	if tz == "" || tz == "Local" || len(tz) > 64 {
		return nil, false
	}
	loc, err := time.LoadLocation(tz)
	return loc, err == nil
}

// CountDoneDays buckets done timestamps by calendar day in loc, newest day first.
func CountDoneDays[D any](times []time.Time, loc *time.Location, makeDay func(day string, count int) D) []D {
	counts := map[string]int{}
	for _, at := range times {
		counts[at.In(loc).Format(time.DateOnly)]++
	}
	keys := make([]string, 0, len(counts))
	for day := range counts {
		keys = append(keys, day)
	}
	slices.SortFunc(keys, func(a, b string) int { return strings.Compare(b, a) })
	out := make([]D, 0, len(keys))
	for _, day := range keys {
		out = append(out, makeDay(day, counts[day]))
	}
	return out
}

// CollectVisibleDone pages through a done-history source and keeps only items allowed by keep,
// up to limit items, returning the next cursor without exposing hidden item IDs when full.
// When the scan hits VisibleDoneMaxPages before filling limit while more history exists past its last page,
// truncated is true and hasNext is false (no hidden item cursor is exposed); a last full page that ends the
// history is not truncated.
func CollectVisibleDone[T any](
	limit int,
	before time.Time,
	beforeID string,
	fetch func(before time.Time, beforeID string, fetchLimit int) (items []T, lastAt time.Time, lastID string, rawCount int, err error),
	keep func(*T) bool,
	itemKey func(*T) (time.Time, string),
) (kept []T, nextAt time.Time, nextID string, hasNext, truncated bool, err error) {
	kept = []T{}
	if limit <= 0 {
		return kept, time.Time{}, "", false, false, nil
	}
	fetchLimit := max(limit, visibleDonePageFloor)
	curBefore, curBeforeID := before, beforeID
	maxPages := max(VisibleDoneMaxPages, 1)
	for range maxPages {
		batch, lastAt, lastID, rawCount, err := fetch(curBefore, curBeforeID, fetchLimit)
		if err != nil {
			return nil, time.Time{}, "", false, false, err
		}
		for i := range batch {
			if !keep(&batch[i]) {
				continue
			}
			kept = append(kept, batch[i])
			if len(kept) == limit {
				at, id := itemKey(&batch[i])
				return kept, at, id, true, false, nil
			}
		}
		if rawCount < fetchLimit || lastAt.IsZero() {
			return kept, time.Time{}, "", false, false, nil
		}
		curBefore, curBeforeID = lastAt, lastID
	}
	more, err := moreDone(fetch, curBefore, curBeforeID)
	if err != nil {
		return nil, time.Time{}, "", false, false, err
	}
	return kept, time.Time{}, "", false, more, nil
}

// moreDone reports whether the source holds any row past the cursor where a scan stopped at VisibleDoneMaxPages: a
// one-row read, so a page budget that ends exactly on the history's last full page is not reported as truncated.
func moreDone[T any](
	fetch func(before time.Time, beforeID string, fetchLimit int) (items []T, lastAt time.Time, lastID string, rawCount int, err error),
	before time.Time, beforeID string,
) (bool, error) {
	_, _, _, rawCount, err := fetch(before, beforeID, 1)
	return rawCount > 0, err
}

// CollectVisibleDoneTimes walks a done-history source and collects DoneAt timestamps of visible items.
// When the scan hits VisibleDoneMaxPages while more history exists past its last page, truncated is true.
func CollectVisibleDoneTimes[T any](
	fetch func(before time.Time, beforeID string, fetchLimit int) (items []T, lastAt time.Time, lastID string, rawCount int, err error),
	keep func(*T) bool,
	doneAt func(*T) *time.Time,
) ([]time.Time, bool, error) {
	var times []time.Time
	var curBefore time.Time
	var curBeforeID string
	maxPages := max(VisibleDoneMaxPages, 1)
	for range maxPages {
		batch, lastAt, lastID, rawCount, err := fetch(curBefore, curBeforeID, visibleDaysPageSize)
		if err != nil {
			return nil, false, err
		}
		for i := range batch {
			if !keep(&batch[i]) {
				continue
			}
			if at := doneAt(&batch[i]); at != nil {
				times = append(times, *at)
			}
		}
		if rawCount < visibleDaysPageSize || lastAt.IsZero() {
			return times, false, nil
		}
		curBefore, curBeforeID = lastAt, lastID
	}
	more, err := moreDone(fetch, curBefore, curBeforeID)
	if err != nil {
		return nil, false, err
	}
	return times, more, nil
}

// FilterInboxTree enforces ai_visible filtering on an inbox tree response: if the target inbox item
// is hidden, returns visible=false; otherwise drops hidden children and hidden inbox ancestors.
func FilterInboxTree[T any, A any](
	hasTarget bool,
	targetVisible bool,
	children []T,
	childVisible func(*T) bool,
	ancestors []A,
	ancestorVisible func(*A) bool,
) (visible bool, keptChildren []T, keptAncestors []A) {
	if hasTarget && !targetVisible {
		return false, nil, nil
	}
	keptChildren = make([]T, 0, len(children))
	for i := range children {
		if childVisible(&children[i]) {
			keptChildren = append(keptChildren, children[i])
		}
	}
	keptAncestors = make([]A, 0, len(ancestors))
	for i := range ancestors {
		if ancestorVisible(&ancestors[i]) {
			keptAncestors = append(keptAncestors, ancestors[i])
		}
	}
	return true, keptChildren, keptAncestors
}

// VisGate bundles live visibility callbacks so assistant routes enforce fail-closed ai_visible
// filtering for extension callers without duplicating closure wiring.
type VisGate struct {
	inboxUp     func(http.ResponseWriter, *http.Request) bool
	loadCfg     func(context.Context) (*assistantwire.InboxVisibilityConfig, error)
	providers   func(*assistantwire.InboxVisibilityConfig) map[string]bool
	itemVisible func(context.Context, string, *assistantwire.InboxVisibilityConfig, map[string]bool) (bool, error)
	unavailErr  error
	noItemErr   error
}

// NewVisGate constructs a VisGate for extension inbox visibility enforcement.
func NewVisGate(
	inboxUp func(http.ResponseWriter, *http.Request) bool,
	loadCfg func(context.Context) (*assistantwire.InboxVisibilityConfig, error),
	providers func(*assistantwire.InboxVisibilityConfig) map[string]bool,
	itemVisible func(context.Context, string, *assistantwire.InboxVisibilityConfig, map[string]bool) (bool, error),
	unavailErr, noItemErr error,
) VisGate {
	return VisGate{
		inboxUp:     inboxUp,
		loadCfg:     loadCfg,
		providers:   providers,
		itemVisible: itemVisible,
		unavailErr:  unavailErr,
		noItemErr:   noItemErr,
	}
}

// FilterConfig loads the live visibility config and provider allow-list when aiVisible is requested.
func (g VisGate) FilterConfig(
	w http.ResponseWriter, ctx context.Context, aiVisible bool,
) (*assistantwire.InboxVisibilityConfig, map[string]bool, bool) {
	return AIVisibleFilterConfig(w, ctx, aiVisible, g.loadCfg, g.providers, g.unavailErr)
}

// ItemUp checks inboxUp and enforces fail-closed ai_visible access on r.PathValue("id") for extensions.
func (g VisGate) ItemUp(w http.ResponseWriter, r *http.Request) bool {
	return g.ItemIDUp(w, r, r.PathValue("id"))
}

// ItemIDUp checks inboxUp and enforces fail-closed ai_visible access on id for extensions.
func (g VisGate) ItemIDUp(w http.ResponseWriter, r *http.Request, id string) bool {
	return g.inboxUp(w, r) && g.CheckItemID(w, r, id)
}

// CheckItemID enforces fail-closed ai_visible access on id for extensions when inboxUp already ran.
func (g VisGate) CheckItemID(w http.ResponseWriter, r *http.Request, id string) bool {
	return CheckExtensionItemIDAccess(
		w, r, id, g.loadCfg, g.providers, g.unavailErr, g.noItemErr,
		func(target string, visCfg *assistantwire.InboxVisibilityConfig, allowed map[string]bool) (bool, error) {
			return g.itemVisible(r.Context(), target, visCfg, allowed)
		},
	)
}

// CheckExtensionItemAccess enforces fail-closed ai_visible checks on single-item routes for extension
// callers: unreadable config or lookup errors write 503, excluded items write 404 without mutating state.
func CheckExtensionItemAccess(
	w http.ResponseWriter,
	r *http.Request,
	loadCfg func(context.Context) (*assistantwire.InboxVisibilityConfig, error),
	providers func(*assistantwire.InboxVisibilityConfig) map[string]bool,
	unavailErr, noItemErr error,
	check func(id string, cfg *assistantwire.InboxVisibilityConfig, allowed map[string]bool) (visible bool, err error),
) bool {
	return CheckExtensionItemIDAccess(w, r, r.PathValue("id"), loadCfg, providers, unavailErr, noItemErr, check)
}

// CheckExtensionItemIDAccess enforces fail-closed ai_visible checks for an explicit inbox item id.
func CheckExtensionItemIDAccess(
	w http.ResponseWriter,
	r *http.Request,
	id string,
	loadCfg func(context.Context) (*assistantwire.InboxVisibilityConfig, error),
	providers func(*assistantwire.InboxVisibilityConfig) map[string]bool,
	unavailErr, noItemErr error,
	check func(id string, cfg *assistantwire.InboxVisibilityConfig, allowed map[string]bool) (visible bool, err error),
) bool {
	if !IsExtensionRequest(r) {
		return true
	}
	cfg, allowed, ok := AIVisibleFilterConfig(w, r.Context(), true, loadCfg, providers, unavailErr)
	if !ok {
		return false
	}
	visible, err := check(id, cfg, allowed)
	if err != nil {
		apierr.WriteCode(w, http.StatusServiceUnavailable, assistantwire.CodeInboxUnavailable, unavailErr)
		return false
	}
	if !visible {
		apierr.Write(w, http.StatusNotFound, noItemErr)
		return false
	}
	return true
}

// CheckExtensionSuggestionConfirm refuses extension tokens trying to confirm an inbox suggestion.
func CheckExtensionSuggestionConfirm(w http.ResponseWriter, r *http.Request, action, confirmAction string) bool {
	if action == confirmAction && IsExtensionRequest(r) {
		apierr.WriteCode(w, http.StatusForbidden, CodeExtensionConfirmForbidden, errExtensionConfirmForbidden)
		return false
	}
	return true
}

// PartitionVisibleTargets splits batch targets into visible targets to process and unique hidden IDs
// that must be reported as skipped("missing") without leaking or mutating them.
func PartitionVisibleTargets[T any](
	targets []T,
	idOf func(T) string,
	visible func(id string) (bool, error),
) (kept []T, hidden []string, err error) {
	kept = make([]T, 0, len(targets))
	hiddenSeen := map[string]bool{}
	for _, t := range targets {
		id := idOf(t)
		ok, checkErr := visible(id)
		if checkErr != nil {
			return nil, nil, checkErr
		}
		if !ok {
			if !hiddenSeen[id] {
				hiddenSeen[id] = true
				hidden = append(hidden, id)
			}
			continue
		}
		kept = append(kept, t)
	}
	return kept, hidden, nil
}

// OrderSkips stably orders skipped entries by their first-seen position in the request so
// extension-hidden IDs are indistinguishable in position from nonexistent IDs.
func OrderSkips[S any](skips []S, idOf func(S) string, order map[string]int) {
	if len(skips) < 2 || len(order) == 0 {
		return
	}
	pos := func(id string) int {
		if idx, ok := order[id]; ok {
			return idx
		}
		return len(order)
	}
	slices.SortStableFunc(skips, func(a, b S) int {
		return pos(idOf(a)) - pos(idOf(b))
	})
}

// ServeBulk runs a bulk inbox write route, filtering hidden target IDs to skipped("missing") and
// restricting filter-mode matches to ai_visible items for extension callers (503 on unreadable config).
func ServeBulk[T any, R any](
	g VisGate, w http.ResponseWriter, r *http.Request,
	hasFilter bool,
	targets []T,
	idOf func(T) string,
	run func(context.Context, []T) (R, error),
	addMissing func(*R, []string, map[string]int),
) {
	ctx := r.Context()
	var hidden []string
	var order map[string]int
	if IsExtensionRequest(r) {
		visCfg, allowed, ok := g.FilterConfig(w, ctx, true)
		if !ok {
			return
		}
		if hasFilter {
			ctx = WithBulkVisibility(ctx, visCfg, allowed)
		} else {
			order = make(map[string]int, len(targets))
			for i, t := range targets {
				id := idOf(t)
				if _, seen := order[id]; !seen {
					order[id] = i
				}
			}
			var err error
			targets, hidden, err = PartitionVisibleTargets(targets, idOf, func(id string) (bool, error) {
				return g.itemVisible(ctx, id, visCfg, allowed)
			})
			if err != nil {
				apierr.WriteCode(w, http.StatusServiceUnavailable, assistantwire.CodeInboxUnavailable, g.unavailErr)
				return
			}
		}
	}
	res, err := run(ctx, targets)
	if err != nil {
		apierr.Write(w, http.StatusInternalServerError, err)
		return
	}
	if len(hidden) > 0 {
		addMissing(&res, hidden, order)
	}
	apierr.WriteJSON(w, res)
}

// BuildBulkReply builds the changed IDs slice and optional reopen undo handle for POST /api/v1/inbox/bulk.
func BuildBulkReply[I any](action, reopenAction string, changed []I, idOf func(I) string) (ids []string, undoAction string, undoIDs []string) {
	ids = make([]string, 0, len(changed))
	for _, it := range changed {
		ids = append(ids, idOf(it))
	}
	if action != reopenAction && len(ids) > 0 {
		return ids, reopenAction, ids
	}
	return ids, "", nil
}

// DecodeDoneBatch decodes raw stored done-history rows and computes the batch's trailing cursor.
func DecodeDoneBatch[R any, I any](
	rows []R,
	rowMeta func(R) (data []byte, id string, doneAt *time.Time),
	decode func([]byte) (I, bool),
) (kept []I, lastAt time.Time, lastID string) {
	kept = []I{}
	for _, row := range rows {
		data, _, _ := rowMeta(row)
		if it, ok := decode(data); ok {
			kept = append(kept, it)
		}
	}
	if n := len(rows); n > 0 {
		_, id, at := rowMeta(rows[n-1])
		if at != nil {
			lastAt, lastID = *at, id
		}
	}
	return kept, lastAt, lastID
}

// OutboundChannelFamily normalizes a channel or inbox source name to its outbound family.
func OutboundChannelFamily(channel string) string {
	switch strings.TrimSpace(channel) {
	case "larkcli", "lark":
		return "lark"
	default:
		return strings.TrimSpace(channel)
	}
}

// UnambiguousConnectorSender returns the single non-empty sender tag value in tags, or "" when
// missing, blank, or conflicting across multiple sender tags.
func UnambiguousConnectorSender(tags []connector.Tag) string {
	senderID := ""
	ambiguous := false
	for _, tag := range tags {
		if tag.Key != connector.TagSender {
			continue
		}
		v := strings.TrimSpace(tag.Value)
		if v == "" {
			ambiguous = true
			continue
		}
		if senderID == "" {
			senderID = v
		} else if senderID != v {
			ambiguous = true
		}
	}
	if ambiguous {
		return ""
	}
	return senderID
}

// ServeSetInboxParent handles PUT /api/v1/inbox/{id}/parent, enforcing a single live ai_visible
// snapshot on both the target item and any inbox parent ID for extension callers.
func ServeSetInboxParent[P any, I any](
	g VisGate, w http.ResponseWriter, r *http.Request,
	parentRef func(*P) (kind, id string),
	setParent func(context.Context, string, *P) (I, int, error),
) {
	if !g.inboxUp(w, r) {
		return
	}
	ctx, extVis := r.Context(), IsExtensionRequest(r)
	visCfg, allowed, ok := g.FilterConfig(w, ctx, extVis)
	if !ok {
		return
	}
	checkVis := func(id string) bool {
		vis, err := g.itemVisible(ctx, id, visCfg, allowed)
		if err != nil {
			apierr.WriteCode(w, http.StatusServiceUnavailable, assistantwire.CodeInboxUnavailable, g.unavailErr)
			return false
		}
		if !vis {
			apierr.Write(w, http.StatusNotFound, g.noItemErr)
			return false
		}
		return true
	}
	targetID := r.PathValue("id")
	if extVis && !checkVis(targetID) {
		return
	}
	var in *P
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		apierr.Write(w, http.StatusBadRequest, err)
		return
	}
	if in != nil {
		kind, parentID := parentRef(in)
		if kind == "" && parentID == "" {
			in = nil
		} else if extVis && kind == "inbox" && parentID != "" && !checkVis(parentID) {
			return
		}
	}
	it, code, err := setParent(ctx, targetID, in)
	if err != nil {
		apierr.Write(w, code, err)
		return
	}
	apierr.WriteJSON(w, it)
}

// LoadDonePage runs one done-history page query against a batch loader, handling extension multi-page
// visibility filtering and single-page owner reads uniformly.
func LoadDonePage[T any](
	limit int, before time.Time, beforeID string, extVis bool,
	load func(before time.Time, beforeID string, fetchLimit int) ([]T, time.Time, string, int, error),
	itemKey func(*T) (time.Time, string),
) (items []T, nextAt time.Time, nextID string, hasNext, truncated bool, err error) {
	if extVis {
		return CollectVisibleDone(limit, before, beforeID, load, func(*T) bool { return true }, itemKey)
	}
	items, lastAt, lastID, rawCount, err := load(before, beforeID, limit)
	if err != nil {
		return nil, time.Time{}, "", false, false, err
	}
	return items, lastAt, lastID, rawCount == limit && !lastAt.IsZero(), false, nil
}

// LoadDoneDays loads calendar-day counts from DB or visible-filtered DB batches.
func LoadDoneDays[T any, D any](
	extVis bool, loc *time.Location,
	loadDB func() ([]D, error),
	loadBatch func(before time.Time, beforeID string, fetchLimit int) ([]T, time.Time, string, int, error),
	doneAt func(*T) *time.Time,
	makeDay func(day string, count int) D,
) ([]D, bool, error) {
	if !extVis {
		days, err := loadDB()
		if days == nil && err == nil {
			days = []D{}
		}
		return days, false, err
	}
	times, truncated, err := CollectVisibleDoneTimes(loadBatch, func(*T) bool { return true }, doneAt)
	if err != nil {
		return nil, false, err
	}
	return CountDoneDays(times, loc, makeDay), truncated, nil
}

// ServeInboxGroups handles GET /api/v1/inbox/groups with fail-closed live visibility config,
// applying provider allow-list enforcement for extension callers while keeping owner behavior unchanged.
func ServeInboxGroups[Q any, R any](
	g VisGate, w http.ResponseWriter, r *http.Request,
	parseQuery func(url.Values) (Q, error),
	build func(Q, time.Time, *assistantwire.InboxVisibilityConfig, map[string]bool) R,
) {
	if !g.inboxUp(w, r) {
		return
	}
	q, err := parseQuery(r.URL.Query())
	if err != nil {
		apierr.Write(w, http.StatusBadRequest, err)
		return
	}
	ext := IsExtensionRequest(r)
	visCfg, err := g.loadCfg(r.Context())
	if err != nil {
		if ext {
			apierr.WriteCode(w, http.StatusServiceUnavailable, assistantwire.CodeInboxUnavailable, g.unavailErr)
		} else {
			apierr.Write(w, http.StatusServiceUnavailable, err)
		}
		return
	}
	var providerAllowed map[string]bool
	if ext && g.providers != nil {
		providerAllowed = g.providers(visCfg)
	}
	apierr.WriteJSON(w, build(q, time.Now().UTC(), visCfg, providerAllowed))
}

// VisibilityBoundaryActive reports whether cfg enforces any chat visibility limit for source.
func VisibilityBoundaryActive(cfg *assistantwire.InboxVisibilityConfig, source string) bool {
	return cfg != nil && (cfg.DirectChats || len(cfg.Chats) > 0) && cfg.AppliesTo(source)
}

// ChatExcludedByConfig reports whether chatID is explicitly listed in cfg.Chats (or empty).
func ChatExcludedByConfig(cfg *assistantwire.InboxVisibilityConfig, chatID string) bool {
	if cfg == nil {
		return false
	}
	want := strings.TrimSpace(chatID)
	if want == "" {
		return true
	}
	for _, excluded := range cfg.Chats {
		if strings.TrimSpace(excluded) == want {
			return true
		}
	}
	return false
}

// VisibleIDSet returns nil for non-extension requests, or the map of currently visible item IDs
// under the extension visibility snapshot carried in ctx.
func VisibleIDSet[I any](
	ctx context.Context,
	items map[string]I,
	visible func(I, *assistantwire.InboxVisibilityConfig, map[string]bool) bool,
) map[string]bool {
	visCfg, allowed, extVis := BulkVisibility(ctx)
	if !extVis {
		return nil
	}
	only := make(map[string]bool, len(items))
	for id, it := range items {
		if visible(it, visCfg, allowed) {
			only[id] = true
		}
	}
	return only
}

// ChatVisibleGroup reports whether items contain at least one item matching (source, chatID)
// and none of those items are excluded by visCfg.
func ChatVisibleGroup[I any](
	items map[string]I,
	source, chatID string,
	matchesChat func(I, string, string) bool,
	excluded func(I) bool,
) bool {
	want, found := strings.TrimSpace(chatID), false
	for _, it := range items {
		if !matchesChat(it, source, want) {
			continue
		}
		if excluded(it) {
			return false
		}
		found = true
	}
	return found
}

// VisibleGroupChats precomputes a lookup for chats that have at least one item in items
// and no item excluded by visCfg, so rule-list filtering runs in O(items + rules) instead of O(rules * items).
func VisibleGroupChats[I any](
	items map[string]I,
	chatOf func(I) (source, chatID string, ok bool),
	excluded func(I) bool,
) func(source, chatID string) bool {
	type chatKey struct{ source, chatID string }
	state := make(map[chatKey]bool)
	for _, it := range items {
		src, chatID, ok := chatOf(it)
		if !ok {
			continue
		}
		k := chatKey{src, strings.TrimSpace(chatID)}
		if k.chatID == "" {
			continue
		}
		if excluded(it) {
			state[k] = false
		} else if _, seen := state[k]; !seen {
			state[k] = true
		}
	}
	return func(source, chatID string) bool {
		return state[chatKey{source, strings.TrimSpace(chatID)}]
	}
}

// FilterVisibleRules returns all when caller (the calling extension's id) is "", the owner's request. For an
// extension it holds the book lock once, builds the visible-group lookup, keeps only the rules ExtensionRuleVisible
// allows and shows each kept rule's creator (the field creator points at) only when it is the caller (ShownCreator):
// one extension never learns another's id or which rules it made.
func FilterVisibleRules[R any](
	all []R,
	caller string,
	book sync.Locker,
	groupVis func() func(source, chatID string) bool,
	keyOf func(*R) (source, tag, value string),
	creator func(*R) *string,
	visCfg *assistantwire.InboxVisibilityConfig,
	allowed map[string]bool,
) []R {
	if caller == "" {
		return all
	}
	book.Lock()
	defer book.Unlock()
	gv := groupVis()
	out := make([]R, 0, len(all))
	for _, rule := range all {
		if src, tag, val := keyOf(&rule); !ExtensionRuleVisible(src, tag, val, visCfg, allowed, gv) {
			continue
		}
		by := creator(&rule)
		*by = shownCreator(caller, *by)
		out = append(out, rule)
	}
	return out
}

// ShownCreator is the created_by_extension a rule mutation's response shows: any creator to the owner, and to an
// extension (RuleCreator on ctx) only its own id, so a POST on a target another extension's rule holds names no one.
func ShownCreator(ctx context.Context, createdBy string) string {
	return shownCreator(RuleCreator(ctx), createdBy)
}

func shownCreator(caller, createdBy string) string {
	if caller == "" || createdBy == caller {
		return createdBy
	}
	return ""
}

// ExtensionRuleVisible reports whether an inbox mute or policy keyed by (source, tag, value)
// is visible and editable by an extension caller under a live visibility snapshot. Sources without
// an active visibility boundary are always visible; when a visibility boundary applies to source,
// undeclared providers, cross-chat rules (sender, repo), and hidden chats are excluded; when
// DirectChats is enabled, chatIsVisibleGroup must positively confirm that the chat is a visible
// non-direct chat (fail-closed when unknown).
func ExtensionRuleVisible(
	source, tag, value string,
	visCfg *assistantwire.InboxVisibilityConfig,
	providerAllowed map[string]bool,
	chatIsVisibleGroup func(source, chatID string) bool,
) bool {
	if !VisibilityBoundaryActive(visCfg, source) {
		return true
	}
	if providerAllowed != nil && !providerAllowed[source] {
		return false
	}
	if tag != connector.TagChat {
		return false
	}
	if ChatExcludedByConfig(visCfg, value) {
		return false
	}
	if visCfg.DirectChats {
		return chatIsVisibleGroup != nil && chatIsVisibleGroup(source, value)
	}
	return true
}

// RuleVisSnapshot holds a live visibility snapshot for evaluating extension-created inbox rules.
// When uninitialized or unreadable (known == false), Allows fails closed so extension rules never apply to hidden rows.
type RuleVisSnapshot struct {
	set     bool
	known   bool
	cfg     *assistantwire.InboxVisibilityConfig
	allowed map[string]bool
}

// Allows reports whether an extension-created rule may apply to an item under this snapshot.
func (s RuleVisSnapshot) Allows(visible func(*assistantwire.InboxVisibilityConfig, map[string]bool) bool) bool {
	return s.set && s.known && visible(s.cfg, s.allowed)
}

// ResolveRuleVis returns the live visibility snapshot for applying extension-created rules:
// reuses any extension BulkVisibility snapshot already on ctx, otherwise calls loadCfg + providers
// (failing closed on error). Returns immediately without calling loadCfg when hasExtRules is false.
func ResolveRuleVis(
	ctx context.Context,
	hasExtRules bool,
	loadCfg func(context.Context) (*assistantwire.InboxVisibilityConfig, error),
	providers func(*assistantwire.InboxVisibilityConfig) map[string]bool,
) (RuleVisSnapshot, bool) {
	if !hasExtRules {
		return RuleVisSnapshot{}, false
	}
	if visCfg, allowed, ok := BulkVisibility(ctx); ok {
		return RuleVisSnapshot{set: true, known: true, cfg: visCfg, allowed: allowed}, true
	}
	visCfg, err := loadCfg(ctx)
	if err != nil {
		return RuleVisSnapshot{set: true, known: false}, true
	}
	var allowed map[string]bool
	if providers != nil {
		allowed = providers(visCfg)
	}
	return RuleVisSnapshot{set: true, known: true, cfg: visCfg, allowed: allowed}, true
}

// ChatTagOf extracts an item's (source, chatID) pair without allocating mute options.
func ChatTagOf(
	source string,
	connTags []connector.Tag,
	hasConnector bool,
	larkFeed string,
	hasLarkChat bool,
) (string, string, bool) {
	if hasConnector {
		for _, t := range connTags {
			if t.Key == connector.TagChat && t.Value != "" {
				return source, t.Value, true
			}
		}
		return "", "", false
	}
	if hasLarkChat && larkFeed != "" {
		return source, larkFeed, true
	}
	return "", "", false
}

// ExtractMuteOptions builds the deduplicated list of mute/policy options for an inbox item.
func ExtractMuteOptions[O any](
	mutableTags []string,
	hasConnector bool, connTags []connector.Tag,
	hasLarkChat bool, larkFeed, larkChatName string, larkIsGroup bool, larkSenderID, larkSenderName string,
	hasMail bool, mailFromEmail, mailFromName string,
	makeOpt func(tag, value, name string) O,
	tagOf func(O) string,
) []O {
	var out []O
	add := func(tag, value, name string) {
		if value == "" || slices.ContainsFunc(out, func(m O) bool { return tagOf(m) == tag }) {
			return
		}
		if name == "" {
			name = value
		}
		out = append(out, makeOpt(tag, value, name))
	}
	switch {
	case hasConnector:
		for _, t := range connTags {
			if slices.Contains(mutableTags, t.Key) {
				add(t.Key, t.Value, t.Name)
			}
		}
	case hasLarkChat:
		add(connector.TagChat, larkFeed, larkChatName)
		if larkIsGroup {
			add(connector.TagSender, larkSenderID, larkSenderName)
		}
	case hasMail:
		add(connector.TagSender, strings.ToLower(mailFromEmail), mailFromName)
	}
	return out
}

// MatchMute finds the first mute matching any option of an item, skipping owner-assigned larkcli sender mutes
// and skipping extension-created mutes whenever extAllows returns false.
func MatchMute[M any, O any](
	mutes []M,
	opts []O,
	itemSource string,
	skipLarkSender bool,
	optFields func(O) (tag, value string),
	muteFields func(*M) (source, tag, value, createdByExt string),
	extAllows func() bool,
) *M {
	extChecked, extOK := false, false
	for _, o := range opts {
		oTag, oVal := optFields(o)
		if oTag == connector.TagSender && skipLarkSender {
			continue
		}
		for i := range mutes {
			m := &mutes[i]
			src, tag, val, byExt := muteFields(m)
			if src != itemSource || tag != oTag || val != oVal {
				continue
			}
			if byExt != "" {
				if !extChecked {
					extChecked, extOK = true, extAllows()
				}
				if !extOK {
					continue
				}
			}
			return m
		}
	}
	return nil
}

// ResolveProviders evaluates allowed(src) for every source in sources when visCfg has an active boundary.
func ResolveProviders(
	visCfg *assistantwire.InboxVisibilityConfig,
	sources map[string]bool,
	allowed func(*assistantwire.InboxVisibilityConfig, string) bool,
) map[string]bool {
	if visCfg == nil || !visCfg.DirectChats && len(visCfg.Chats) == 0 {
		return nil
	}
	for src := range sources {
		sources[src] = allowed(visCfg, src)
	}
	return sources
}

// UpsertMute finds or inserts m in current, promoting an extension-created mute to owner-owned when
// an owner re-mutes the same target. Returns the updated slice, resolved mute, and whether persistence is needed.
func UpsertMute[M any](
	current []M,
	m M,
	same func(M, M) bool,
	createdByExt func(M) string,
	clearCreator func(*M),
	initNew func(*M),
) (next []M, resolved M, persist bool) {
	i := slices.IndexFunc(current, func(x M) bool { return same(x, m) })
	if i >= 0 {
		x := current[i]
		if createdByExt(x) != "" && createdByExt(m) == "" {
			clearCreator(&x)
			next = slices.Clone(current)
			next[i] = x
			return next, x, true
		}
		return current, x, false
	}
	initNew(&m)
	return append(slices.Clone(current), m), m, true
}

// UpsertPolicy updates or inserts a policy into current, returning the new slice, resolved policy, and found=false
// only when editing by explicit ID that no longer exists.
func UpsertPolicy[P any](
	current []P,
	p P,
	hasID func(P) bool,
	match func(existing, incoming P) bool,
	merge func(existing, incoming P) (updated P, remove bool),
	initNew func(*P),
) (next []P, resolved P, found bool) {
	next = slices.Clone(current)
	i := slices.IndexFunc(next, func(x P) bool { return match(x, p) })
	if i >= 0 {
		updated, remove := merge(next[i], p)
		if remove {
			next = slices.Delete(next, i, i+1)
		} else {
			next[i] = updated
		}
		return next, updated, true
	}
	if hasID(p) {
		return nil, p, false
	}
	initNew(&p)
	return append(next, p), p, true
}

// ExcludedWithMembers walks an inbox item and its merged/retained-content refs to report whether
// the item or any contributor is excluded under cfg, breaking cycles safely.
func ExcludedWithMembers[I comparable, R any](
	root I,
	zero I,
	cfg *assistantwire.InboxVisibilityConfig,
	resolve func(I) I,
	isExcluded func(I) bool,
	mergedFrom func(I) []R,
	contentRefs func(I) []R,
	refInfo func(R) (id, source string),
	lookup func(id string) (I, bool),
	mergedInto func(member, parent I) bool,
) bool {
	if root == zero {
		return false
	}
	root = resolve(root)
	visiting := map[I]bool{}
	var walk func(I) bool
	walk = func(cur I) bool {
		if cur == zero || visiting[cur] {
			return false
		}
		if isExcluded(cur) {
			return true
		}
		visiting[cur] = true
		defer delete(visiting, cur)
		for _, ref := range mergedFrom(cur) {
			id, _ := refInfo(ref)
			if m, ok := lookup(id); ok && mergedInto(m, cur) && walk(m) {
				return true
			}
		}
		for _, ref := range contentRefs(cur) {
			id, src := refInfo(ref)
			m, ok := lookup(id)
			if !ok {
				if VisibilityBoundaryActive(cfg, src) {
					return true
				}
				continue
			}
			if walk(m) {
				return true
			}
		}
		return false
	}
	return walk(root)
}

// ParseRepoMutes validates owner/repo names and builds a lowercased keep-set for InboxRepoMutes.
func ParseRepoMutes(repos []string) (map[string]bool, error) {
	keep := make(map[string]bool, len(repos))
	for _, r := range repos {
		if !strings.Contains(r, "/") {
			return nil, i18n.ErrEnglish("inbox-errors.muted_repository", i18n.Args{"repo": strconv.Quote(r)})
		}
		keep[strings.ToLower(r)] = true
	}
	return keep, nil
}

// FindMuteOption selects the first option matching tag from opts.
func FindMuteOption[O any](opts []O, tag string, tagOf func(O) string) (O, bool) {
	if idx := slices.IndexFunc(opts, func(o O) bool { return tagOf(o) == tag }); idx >= 0 {
		return opts[idx], true
	}
	var zero O
	return zero, false
}

// CollectDoneTimes extracts DoneAt timestamps for items matching keep and buckets them by calendar day in loc.
func CollectDoneTimes[I any, D any](
	items map[string]I,
	loc *time.Location,
	keep func(I) (*time.Time, bool),
	makeDay func(day string, count int) D,
) []D {
	var times []time.Time
	for _, it := range items {
		if at, ok := keep(it); ok && at != nil {
			times = append(times, *at)
		}
	}
	return CountDoneDays(times, loc, makeDay)
}

// BuildDonePage builds one done-history page either from an in-memory filtered slice (when hasDB is false)
// or from the database batch loader (handling extension multi-page visibility filtering and truncation).
func BuildDonePage[I any, C any](
	hasDB bool,
	limit int,
	before time.Time,
	beforeID string,
	extVis bool,
	memItems func() []I,
	dbBatch func(before time.Time, beforeID string, fetchLimit int) ([]I, time.Time, string, int, error),
	itemKey func(*I) (time.Time, string),
	makeCursor func(time.Time, string) *C,
) (items []I, next *C, truncated bool, err error) {
	if !hasDB {
		items = memItems()
		if items == nil {
			items = []I{}
		}
		if last := len(items) - 1; last >= 0 && len(items) == limit {
			if at, id := itemKey(&items[last]); !at.IsZero() {
				next = makeCursor(at, id)
			}
		}
		return items, next, false, nil
	}
	var nextAt time.Time
	var nextID string
	var hasNext bool
	items, nextAt, nextID, hasNext, truncated, err = LoadDonePage(limit, before, beforeID, extVis, dbBatch, itemKey)
	if err != nil {
		return []I{}, nil, false, err
	}
	if hasNext && !nextAt.IsZero() {
		next = makeCursor(nextAt, nextID)
	}
	return items, next, truncated, nil
}

// CheckStoredOrLiveItem checks visibility for an inbox item ID against live memory first (including
// merged-away raw items) and falls back to stored history when the item is no longer in memory.
func CheckStoredOrLiveItem[I any](
	lock func(),
	unlock func(),
	mergedAwayHidden func() bool,
	liveSnapshot func() (I, bool),
	loadStored func() (I, bool, error),
	allowed func(*I) bool,
) (bool, error) {
	lock()
	if mergedAwayHidden() {
		unlock()
		return false, nil
	}
	c, ok := liveSnapshot()
	if !ok {
		unlock()
		var err error
		if c, ok, err = loadStored(); err != nil || !ok {
			return !ok, err
		}
		lock()
	}
	vis := allowed(&c)
	unlock()
	return vis, nil
}

// ServeInboxItemRule handles item-backed rule creation routes (POST /inbox/mutes and
// POST /inbox/policies), enforcing fail-closed ai_visible access on item_id and refusing
// cross-chat rule keys (sender, repo) while a visibility boundary applies to the source for
// extension callers (404 on hidden item, 403 on cross-chat rule, 503 on unreadable config)
// while keeping owner behaviour unchanged.
func ServeInboxItemRule[In any, Opt any](
	g VisGate, w http.ResponseWriter, r *http.Request,
	itemIDOf func(In) string,
	validate func(In) error,
	lookup func(In) (source string, opt Opt, found, hasOpt bool),
	tagOf func(Opt) string,
	noOptErr error,
	save func(context.Context, In, string, Opt) (any, error),
) {
	if !g.inboxUp(w, r) {
		return
	}
	var in In
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		apierr.Write(w, http.StatusBadRequest, err)
		return
	}
	if validate != nil {
		if err := validate(in); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
	}
	ctx := r.Context()
	var visCfg *assistantwire.InboxVisibilityConfig
	ext := IsExtensionRequest(r)
	if ext {
		var allowed map[string]bool
		var visOK bool
		visCfg, allowed, visOK = g.FilterConfig(w, ctx, true)
		if !visOK {
			return
		}
		visible, err := g.itemVisible(ctx, itemIDOf(in), visCfg, allowed)
		if err != nil {
			apierr.WriteCode(w, http.StatusServiceUnavailable, assistantwire.CodeInboxUnavailable, g.unavailErr)
			return
		}
		if !visible {
			apierr.Write(w, http.StatusNotFound, g.noItemErr)
			return
		}
		ctx = WithExtensionRuleContext(ctx, visCfg, allowed, ExtensionID(r))
	}
	src, opt, ok, hasOpt := lookup(in)
	if !ok {
		apierr.Write(w, http.StatusNotFound, g.noItemErr)
		return
	}
	if !hasOpt {
		apierr.Write(w, http.StatusBadRequest, noOptErr)
		return
	}
	if ext && VisibilityBoundaryActive(visCfg, src) && tagOf(opt) != connector.TagChat {
		apierr.WriteCode(w, http.StatusForbidden, CodeExtensionRuleForbidden, errExtensionRuleForbidden)
		return
	}
	out, err := save(ctx, in, src, opt)
	if err != nil {
		apierr.Write(w, http.StatusInternalServerError, err)
		return
	}
	apierr.WriteJSON(w, out)
}

// ServeInboxRuleList handles GET /api/v1/inbox/mutes and GET /api/v1/inbox/policies. The owner gets every rule list
// returns. For extension callers (503 on unreadable config) FilterVisibleRules leaves out rules covering hidden chats,
// cross-chat rules under an active boundary and undeclared sources, and shows created_by_extension only on the
// caller's own rules. groupVis is VisibleGroupChats for the live config, called under book.
func ServeInboxRuleList[R any](
	g VisGate, w http.ResponseWriter, r *http.Request,
	key string,
	list func() []R,
	book sync.Locker,
	groupVis func(*assistantwire.InboxVisibilityConfig) func(source, chatID string) bool,
	keyOf func(*R) (source, tag, value string),
	creator func(*R) *string,
) {
	if !g.inboxUp(w, r) {
		return
	}
	if !IsExtensionRequest(r) {
		apierr.WriteJSON(w, map[string]any{key: list()})
		return
	}
	visCfg, allowed, ok := g.FilterConfig(w, r.Context(), true)
	if !ok {
		return
	}
	rules := FilterVisibleRules(list(), ExtensionID(r), book,
		func() func(string, string) bool { return groupVis(visCfg) }, keyOf, creator, visCfg, allowed)
	apierr.WriteJSON(w, map[string]any{key: rules})
}

// ServeInboxRuleDelete handles DELETE /api/v1/inbox/mutes/{id} and DELETE /api/v1/inbox/policies/{id},
// refusing to delete hidden rules for extension callers (200 ok:true matching a nonexistent rule id,
// 503 on unreadable config) while keeping owner behaviour unchanged.
func ServeInboxRuleDelete(
	g VisGate, w http.ResponseWriter, r *http.Request,
	remove func(context.Context, string, *assistantwire.InboxVisibilityConfig, map[string]bool, bool) error,
) {
	if !g.inboxUp(w, r) {
		return
	}
	var visCfg *assistantwire.InboxVisibilityConfig
	var allowed map[string]bool
	ext := IsExtensionRequest(r)
	if ext {
		var ok bool
		visCfg, allowed, ok = g.FilterConfig(w, r.Context(), true)
		if !ok {
			return
		}
	}
	if err := remove(r.Context(), r.PathValue("id"), visCfg, allowed, ext); err != nil {
		apierr.Write(w, http.StatusInternalServerError, err)
		return
	}
	apierr.WriteJSON(w, map[string]any{"ok": true})
}

// ServeInboxPolicyPatch handles PATCH /api/v1/inbox/policies/{id}, treating hidden rules as 404
// without mutation for extension callers (503 on unreadable config) and restricting immediate
// application counts to visible items while keeping owner behaviour unchanged.
func ServeInboxPolicyPatch[In any](
	g VisGate, w http.ResponseWriter, r *http.Request,
	validate func(In) error,
	exists func(id string, visCfg *assistantwire.InboxVisibilityConfig, allowed map[string]bool, ext bool) bool,
	noPolicyErr error,
	save func(context.Context, string, In) (any, error),
) {
	if !g.inboxUp(w, r) {
		return
	}
	var in In
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		apierr.Write(w, http.StatusBadRequest, err)
		return
	}
	if validate != nil {
		if err := validate(in); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
	}
	ctx := r.Context()
	var visCfg *assistantwire.InboxVisibilityConfig
	var allowed map[string]bool
	ext := IsExtensionRequest(r)
	if ext {
		var ok bool
		visCfg, allowed, ok = g.FilterConfig(w, ctx, true)
		if !ok {
			return
		}
		ctx = WithExtensionRuleContext(ctx, visCfg, allowed, ExtensionID(r))
	}
	id := r.PathValue("id")
	if !exists(id, visCfg, allowed, ext) {
		apierr.Write(w, http.StatusNotFound, noPolicyErr)
		return
	}
	out, err := save(ctx, id, in)
	if err != nil {
		apierr.Write(w, http.StatusInternalServerError, err)
		return
	}
	apierr.WriteJSON(w, out)
}

// ServeInboxFolders handles GET /api/v1/inbox/folders, aggregating only ai_visible items for
// extension callers (503 on unreadable config) while keeping owner behaviour unchanged.
func ServeInboxFolders(
	g VisGate, w http.ResponseWriter, r *http.Request,
	state func(all bool, visCfg *assistantwire.InboxVisibilityConfig, allowed map[string]bool, ext bool) map[string]any,
) {
	if !g.inboxUp(w, r) {
		return
	}
	all := r.URL.Query().Get("sources") == "all"
	if !IsExtensionRequest(r) {
		apierr.WriteJSON(w, state(all, nil, nil, false))
		return
	}
	visCfg, allowed, ok := g.FilterConfig(w, r.Context(), true)
	if !ok {
		return
	}
	apierr.WriteJSON(w, state(all, visCfg, allowed, true))
}

// ServeInboxFoldersPut handles PUT /api/v1/inbox/folders, failing closed on unreadable visibility
// config for extension callers and filtering the returned folders snapshot.
func ServeInboxFoldersPut(
	g VisGate, w http.ResponseWriter, r *http.Request,
	update func(context.Context, *bool, *string) error,
	state func(all bool, visCfg *assistantwire.InboxVisibilityConfig, allowed map[string]bool, ext bool) map[string]any,
) {
	if !g.inboxUp(w, r) {
		return
	}
	var in struct {
		Enabled *bool   `json:"enabled"`
		Rules   *string `json:"rules"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		apierr.Write(w, http.StatusBadRequest, err)
		return
	}
	var visCfg *assistantwire.InboxVisibilityConfig
	var allowed map[string]bool
	ext := IsExtensionRequest(r)
	if ext {
		var ok bool
		visCfg, allowed, ok = g.FilterConfig(w, r.Context(), true)
		if !ok {
			return
		}
	}
	if err := update(r.Context(), in.Enabled, in.Rules); err != nil {
		apierr.Write(w, http.StatusInternalServerError, err)
		return
	}
	apierr.WriteJSON(w, state(r.URL.Query().Get("sources") == "all", visCfg, allowed, ext))
}

// MembersVisible reports whether every merged or retained-content member ref is allowed by the
// extension's live provider allow-list and item visibility check.
func MembersVisible[R any](
	providerAllowed map[string]bool,
	merged []R,
	contentRefs []R,
	refInfo func(R) (id, source string),
	memberVisible func(id string) bool,
) bool {
	if providerAllowed == nil {
		return true
	}
	check := func(refs []R, requireSource bool) bool {
		for _, ref := range refs {
			id, src := refInfo(ref)
			if (requireSource || src != "") && !providerAllowed[src] {
				return false
			}
			if !memberVisible(id) {
				return false
			}
		}
		return true
	}
	return check(merged, true) && check(contentRefs, false)
}

// ServeInboxMerge handles POST /api/v1/inbox/merge, attaching a live visibility snapshot to ctx
// for extension callers (503 on unreadable config) while keeping owner behaviour unchanged.
func ServeInboxMerge[Raw any, Out any](
	g VisGate, w http.ResponseWriter, r *http.Request,
	decode func(http.ResponseWriter, *http.Request) ([]Raw, bool),
	run func(context.Context, []Raw) (Out, error),
	isConflict func(error) bool,
) {
	if !g.inboxUp(w, r) {
		return
	}
	raw, ok := decode(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	if IsExtensionRequest(r) {
		visCfg, allowed, visOK := g.FilterConfig(w, ctx, true)
		if !visOK {
			return
		}
		ctx = WithBulkVisibility(ctx, visCfg, allowed)
	}
	out, err := run(ctx, raw)
	switch {
	case err == nil:
		apierr.WriteJSON(w, out)
	case isConflict(err):
		apierr.Write(w, http.StatusConflict, err)
	default:
		apierr.Write(w, http.StatusServiceUnavailable, err)
	}
}

// ServeInboxUnmerge handles POST /api/v1/inbox/merge/undo, requiring the survivor and every merged
// member to be visible under one live visibility snapshot for extension callers (404 when any is
// hidden, 503 on unreadable config) while keeping owner behaviour unchanged.
func ServeInboxUnmerge[I any](
	g VisGate, w http.ResponseWriter, r *http.Request,
	decode func(http.ResponseWriter, *http.Request) (string, bool),
	checkVisible func(context.Context, string, *assistantwire.InboxVisibilityConfig, map[string]bool) bool,
	run func(context.Context, string) ([]I, error),
) {
	if !g.inboxUp(w, r) {
		return
	}
	id, ok := decode(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	if IsExtensionRequest(r) {
		visCfg, allowed, visOK := g.FilterConfig(w, ctx, true)
		if !visOK {
			return
		}
		if !checkVisible(ctx, id, visCfg, allowed) {
			apierr.Write(w, http.StatusNotFound, g.noItemErr)
			return
		}
	}
	changed, err := run(ctx, id)
	if err != nil {
		apierr.Write(w, http.StatusNotFound, err)
		return
	}
	apierr.WriteJSON(w, map[string]any{"changed": changed})
}

// ParseDoneQuery parses limit, before, and before_id query parameters for GET /api/v1/inbox/done.
func ParseDoneQuery(v url.Values, defaultLimit, maxLimit int, errLimit, errCursor error) (limit int, before time.Time, beforeID string, err error) {
	limit = defaultLimit
	if raw := v.Get("limit"); raw != "" {
		n, parseErr := strconv.Atoi(raw)
		if parseErr != nil || n < 1 || n > maxLimit {
			return limit, time.Time{}, "", errLimit
		}
		limit = n
	}
	switch raw := v.Get("before"); {
	case raw != "":
		at, parseErr := time.Parse(time.RFC3339Nano, raw)
		if parseErr != nil {
			return limit, time.Time{}, "", errCursor
		}
		before, beforeID = at, v.Get("before_id")
	case v.Get("before_id") != "":
		return limit, time.Time{}, "", errCursor
	}
	return limit, before, beforeID, nil
}

// DoneBefore reports whether an item done at at with id comes after (older than) before/beforeID in done-history order.
func DoneBefore(at time.Time, id string, before time.Time, beforeID string) bool {
	return at.Before(before) || (at.Equal(before) && id < beforeID)
}

// SelectDoneItems filters, orders newest-done-first, and caps a slice of done items to limit.
func SelectDoneItems[T any](items []T, limit int, before time.Time, beforeID string, keep func(T) bool, doneAt func(T) time.Time, idOf func(T) string) []T {
	var out []T
	for _, it := range items {
		if !keep(it) {
			continue
		}
		if !before.IsZero() && !DoneBefore(doneAt(it), idOf(it), before, beforeID) {
			continue
		}
		out = append(out, it)
	}
	slices.SortFunc(out, func(x, y T) int {
		if DoneBefore(doneAt(x), idOf(x), doneAt(y), idOf(y)) {
			return 1
		}
		if DoneBefore(doneAt(y), idOf(y), doneAt(x), idOf(x)) {
			return -1
		}
		return 0
	})
	return out[:min(len(out), limit)]
}

// CheckParentRef validates an inbox parent kind and id.
func CheckParentRef(kind, id string, maxID int, errKind, errID error) error {
	if kind != "inbox" && kind != "todo" && kind != "session" && kind != "agent" {
		return errKind
	}
	if id == "" || len(id) > maxID || strings.TrimSpace(id) != id || strings.IndexFunc(id, unicode.IsControl) >= 0 {
		return errID
	}
	if kind == "agent" {
		source, key, ok := strings.Cut(id, ":")
		if !ok || source == "" || key == "" {
			return errID
		}
	}
	return nil
}

// CheckParentFits checks that hanging item id under parent does not create a cycle or exceed maxDepth.
func CheckParentFits(id, parent string, maxDepth int, nextParent func(cur string) (kind, nextID string, hasParent bool), errCycle, errDeep error) error {
	depth := 1
	for cur, seen := parent, map[string]bool{}; ; depth++ {
		if cur == id || seen[cur] {
			return errCycle
		}
		seen[cur] = true
		if depth > maxDepth {
			return errDeep
		}
		kind, nextID, ok := nextParent(cur)
		if !ok {
			break
		}
		if kind != "inbox" {
			depth++
			break
		}
		cur = nextID
	}
	if depth > maxDepth {
		return errDeep
	}
	return nil
}

// SortTreeChildren orders tree children by StartedAt ascending, breaking ties by ID ascending.
func SortTreeChildren[T any](children []T, startedAt func(T) time.Time, idOf func(T) string) {
	slices.SortStableFunc(children, func(a, b T) int {
		if d := startedAt(a).Compare(startedAt(b)); d != 0 {
			return d
		}
		return strings.Compare(idOf(a), idOf(b))
	})
}

// ServeInboxDone handles GET /api/v1/inbox/done with fail-closed ai_visible filtering for extension callers.
func ServeInboxDone[Q any, P any](
	g VisGate, w http.ResponseWriter, r *http.Request,
	parseQuery func(url.Values) (Q, error),
	loadPage func(context.Context, Q, bool, *assistantwire.InboxVisibilityConfig, map[string]bool) (P, error),
	project func(http.ResponseWriter, *http.Request, P) bool,
	logErr func(error),
) {
	if !g.inboxUp(w, r) {
		return
	}
	extVis := IsExtensionRequest(r)
	visCfg, allowed, ok := g.FilterConfig(w, r.Context(), extVis)
	if !ok {
		return
	}
	q, err := parseQuery(r.URL.Query())
	if err != nil {
		apierr.Write(w, http.StatusBadRequest, err)
		return
	}
	page, err := loadPage(r.Context(), q, extVis, visCfg, allowed)
	if err != nil {
		logErr(err)
		apierr.WriteCode(w, http.StatusServiceUnavailable, assistantwire.CodeInboxUnavailable, g.unavailErr)
		return
	}
	if project(w, r, page) {
		apierr.WriteJSON(w, page)
	}
}

// ServeInboxDoneDays handles GET /api/v1/inbox/done/days with fail-closed ai_visible filtering for extension callers.
func ServeInboxDoneDays[D any](
	g VisGate, w http.ResponseWriter, r *http.Request,
	loadDays func(context.Context, string, *time.Location, bool, bool, *assistantwire.InboxVisibilityConfig, map[string]bool) ([]D, bool, error),
	makeResp func(tz string, days []D, truncated bool) any,
	logErr func(error),
	zoneErr error,
) {
	if !g.inboxUp(w, r) {
		return
	}
	extVis := IsExtensionRequest(r)
	visCfg, allowed, ok := g.FilterConfig(w, r.Context(), extVis)
	if !ok {
		return
	}
	tz := r.URL.Query().Get("tz")
	loc, valid := ParseDoneDaysZone(tz)
	if !valid {
		apierr.Write(w, http.StatusBadRequest, zoneErr)
		return
	}
	days, truncated, err := loadDays(r.Context(), tz, loc, r.URL.Query().Get("sources") == "all", extVis, visCfg, allowed)
	if err != nil {
		logErr(err)
		apierr.WriteCode(w, http.StatusServiceUnavailable, assistantwire.CodeInboxUnavailable, g.unavailErr)
		return
	}
	apierr.WriteJSON(w, makeResp(tz, days, truncated))
}

// ServeInboxTree handles GET /api/v1/inbox/tree/{kind}/{id...} with fail-closed ai_visible filtering for extensions.
func ServeInboxTree[Tree any](
	g VisGate, w http.ResponseWriter, r *http.Request,
	loadTree func(kind, id string) (Tree, error),
	filterExt func(Tree, *assistantwire.InboxVisibilityConfig, map[string]bool) (Tree, bool),
	project func(http.ResponseWriter, *http.Request, Tree) bool,
	isNotFound func(error) bool,
) {
	if !g.inboxUp(w, r) {
		return
	}
	extVis := IsExtensionRequest(r)
	visCfg, allowed, ok := g.FilterConfig(w, r.Context(), extVis)
	if !ok {
		return
	}
	t, err := loadTree(r.PathValue("kind"), r.PathValue("id"))
	if err == nil && extVis {
		var visible bool
		if t, visible = filterExt(t, visCfg, allowed); !visible {
			err = g.noItemErr
		}
	}
	switch {
	case isNotFound(err):
		apierr.Write(w, http.StatusNotFound, err)
	case err != nil:
		apierr.Write(w, http.StatusBadRequest, err)
	default:
		if project(w, r, t) {
			apierr.WriteJSON(w, t)
		}
	}
}
