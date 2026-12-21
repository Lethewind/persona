package views

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/big"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/sessionauth"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// The page tool (Dashboards, #15017; docs/assistant/dashboards.md): how assistant conversations draft, update, read,
// list, and remove kept dashboards. Sensitive spaces confirm outbound writes via privacy.Decide; outward readers,
// guests, the background supervisor, routine runs, and non-built-in managers do not write dashboards. Drafts present a
// preview card and only enter the sidebar when the owner taps Keep (applyPageOffer).

// PageToolName is the stable wire name of the page tool. Its value is owned by the shared page-routine rule in
// sessionauth so mcpdiscovery and views filter the same single tool identity.
const PageToolName = sessionauth.PageToolName

// The preview card's choices (its actions' ids): the hub's own, as on a page (wire.AgentPageActionPrefix).
const (
	PageOfferKeep    = "persona.keep"
	PageOfferKeepPin = "persona.keep_pin"
	PageOfferNotNow  = "persona.not_now"
	// PageOfferSection is the preview's last section, its choices; replaced by a line once the draft is gone.
	PageOfferSection = "persona.offer"
	// pagePreviewSections is how many of the page's own sections the preview shows.
	pagePreviewSections = 3
	// pageRecentTaps is how many of the owner's latest taps page get gives.
	pageRecentTaps = 10
	pageNoteMost   = 120
	pageWhyMost    = 200
)

func pageOfferAction(action string) bool {
	return action == PageOfferKeep || action == PageOfferKeepPin || action == PageOfferNotNow
}

// PageCaller is a conversation that may write pages: its machine (canonical) and public id, and whether it is the
// main conversation (it writes the main conversation's pages and may read other conversations' kept pages).
type PageCaller struct {
	machine, session, space string
	main                    bool
}

// pageRefused is why a conversation does not get the page tool, in a sentence the model can act on.
type pageRefused struct{ why string }

func (e *pageRefused) Error() string { return "page: " + e.why }

func RefusePage(why string) error { return &pageRefused{why: why} }

// PageCallerOf is the conversation session on machine as the page tool's caller, or why it is not one. listing skips
// the check that asks its computer (the node asking for its tools says it is an assistant conversation).
func (s *Component) PageCallerOf(ctx context.Context, machine, session string, listing bool) (PageCaller, error) {
	if !s.PagesManager() {
		return PageCaller{}, RefusePage("dashboards are the built-in assistant's; conversations of this manager do not make them.")
	}
	if _, ok := s.PageStore(); !ok {
		return PageCaller{}, RefusePage("dashboards need the assistant's database, which this process does not have.")
	}
	if !s.DashboardsOn(ctx) {
		return PageCaller{}, RefusePage("Dashboards are off. Only the owner turns them on, in Settings › Assistant; answer in the chat instead.")
	}
	if machine == "" || session == "" {
		return PageCaller{}, RefusePage("only an assistant conversation makes dashboards.")
	}
	if _, guest, err := s.host.GuestOf(ctx, machine, session); err != nil || guest {
		return PageCaller{}, RefusePage("a meeting guest does not make dashboards.")
	}
	if s.host.OutwardReader(ctx, machine, session) {
		return PageCaller{}, RefusePage("a conversation that writes to other people (the Inbox's, Lark /agent's, an extension's) does not make dashboards; the owner can ask for one in the main conversation.")
	}
	if s.host.IsBackground(ctx, s.host.SupervisionHoldKey(ctx, session)) {
		return PageCaller{}, RefusePage("the background supervisor does not make dashboards.")
	}
	if routine, err := s.host.RoutineConversation(ctx, machine, session); err != nil || routine {
		return PageCaller{}, RefusePage("a scheduled routine's run does not make dashboards; the conversation the owner talks in does.")
	}
	if !listing {
		if c, ok := s.host.Session(ctx, machine, session); !ok || !c.Assistant {
			return PageCaller{}, RefusePage("only an assistant conversation makes dashboards.")
		}
	}
	mainMachine, mainSession := s.host.MainChat(ctx)
	main := mainSession != "" && mainSession == session && s.host.SameMachine(machine, mainMachine)
	return PageCaller{machine: s.host.CanonicalMachine(machine), session: session, space: s.host.AgentCallerSpace(ctx, machine, session), main: main}, nil
}

// PageToolListed narrows tools for conversation session on machine:
//   - a page-bound routine run gets no notify_user/inbox_post/phone_notify/web_publish and gets page narrowed to get/patch of its own page
//     while its grant and current-run checks pass;
//   - any other conversation gets page only if it may write dashboards, and web_publish only if it is not an excluded conversation
//     (meeting/group guest, outward reader such as Inbox AI twin / Lark /agent / extension, or non-built-in manager).
func (c *Component) PageToolListed(ctx context.Context, machine, session string, tools []proto.Tool) []proto.Tool {
	out, _ := c.PageToolListedChecked(ctx, machine, session, tools)
	return out
}

// PageToolListedChecked also returns identity-read failures. With one, an attested routine gets no list and any other
// caller gets tools without the page-routine-dependent ones: only those fail closed, every
// other tool stays listed. Discovery must not turn that list into a cacheable one (mcpdiscovery gives it no revision).
func (c *Component) PageToolListedChecked(ctx context.Context, machine, session string, tools []proto.Tool) ([]proto.Tool, error) {
	if routine, routinePage, ok, err := c.host.PageRoutineOf(ctx, machine, session); err != nil {
		if pageRoutineAttested(ctx) {
			return nil, err
		}
		return routineTools(tools, "", false), err
	} else if ok {
		page, _, _, _, allowedErr := c.host.PageRoutineGrant(ctx, machine, session, routine, routinePage, "", "", true)
		out := routineTools(tools, routinePage, allowedErr == nil && pageOwnerSupported(page))
		return out, nil
	}
	dropPage := slices.ContainsFunc(tools, func(t proto.Tool) bool { return t.Name == PageToolName })
	if dropPage {
		_, err := c.PageCallerOf(ctx, machine, session, true)
		dropPage = err != nil
	}
	dropPublish := slices.ContainsFunc(tools, func(t proto.Tool) bool { return t.Name == assistantwire.ArtifactToolName }) &&
		!c.WebPublishListed(ctx, machine, session)
	if !dropPage && !dropPublish {
		return tools, nil
	}
	return slices.DeleteFunc(slices.Clone(tools), func(t proto.Tool) bool {
		return (dropPage && t.Name == PageToolName) || (dropPublish && t.Name == assistantwire.ArtifactToolName)
	}), nil
}

// WebPublishListed reports whether conversation session on machine may see the web_publish drafting tool.
// Excludes non-built-in managers, missing sessions, meeting/group guests (fail-closed on error), and outward
// readers (Inbox AI twin, Lark /agent, extensions, or unreadable origin book).
func (c *Component) WebPublishListed(ctx context.Context, machine, session string) bool {
	if !c.PagesManager() || machine == "" || session == "" {
		return false
	}
	if _, guest, err := c.host.GuestOf(ctx, machine, session); err != nil || guest {
		return false
	}
	return !c.host.OutwardReader(ctx, machine, session)
}

// The database reserves owner kinds for later Managers. Only these two
// shapes have a known reader, writer and delivery destination in this build.
func pageOwnerSupported(p *db.AssistantPageRow) bool {
	return p != nil && ((p.OwnerKind == db.AssistantPageOwnerMain && p.OwnerMachine == "" && p.OwnerRef == "") ||
		(p.OwnerKind == db.AssistantPageOwnerConversation && p.OwnerMachine != "" && p.OwnerRef != ""))
}

// pageWrites: the caller may write page p (its owner is the main conversation and the caller is it now, or the caller is
// the conversation that owns it).
func (s *Component) pageWrites(c PageCaller, p *db.AssistantPageRow) bool {
	if !pageOwnerSupported(p) {
		return false
	}
	if p.OwnerKind == db.AssistantPageOwnerMain {
		return c.main
	}
	return p.OwnerRef == c.session && s.host.SameMachine(p.OwnerMachine, c.machine)
}

// pageToolInput is the page tool's arguments (prompts/mcp/assistant/page.md).
type pageToolInput struct {
	Action          string          `json:"action"`
	ID              string          `json:"id"`
	Title           string          `json:"title"`
	Icon            string          `json:"icon"`
	Why             string          `json:"why"`
	View            json.RawMessage `json:"view"`
	FromView        json.RawMessage `json:"from_view"`
	Watch           json.RawMessage `json:"watch"`
	Reading         json.RawMessage `json:"reading"`
	Items           json.RawMessage `json:"items"`
	AlertText       string          `json:"alert_text"`
	Version         int64           `json:"version"`
	ExpectedVersion *int64          `json:"-"`
	IdempotencyKey  string          `json:"-"`
	Note            string          `json:"note"`
	Reason          string          `json:"reason"`
}

func checkPatchNulls(args json.RawMessage) error {
	if !bytes.Contains(args, []byte("null")) {
		return nil
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(args, &fields); err != nil {
		return err
	}
	for name, value := range fields {
		if name != "watch" && isExplicitNullJSON(value) {
			return fmt.Errorf("%s must not be null", name)
		}
	}
	return nil
}

func (in *pageToolInput) decode(args json.RawMessage) error {
	raw := struct {
		*pageToolInput
		ExpectedVersion json.RawMessage `json:"expected_version"`
		IdempotencyKey  json.RawMessage `json:"idempotency_key"`
	}{pageToolInput: in}
	if err := json.Unmarshal(args, &raw); err != nil {
		return err
	}
	if in.Action == "patch" {
		if err := checkPatchNulls(args); err != nil {
			return err
		}
	} else if raw.ExpectedVersion != nil || raw.IdempotencyKey != nil {
		return errors.New("expected_version and idempotency_key require patch")
	}
	if raw.ExpectedVersion != nil {
		number, ok := new(big.Rat).SetString(string(raw.ExpectedVersion))
		if !ok || !number.IsInt() || !number.Num().IsInt64() || number.Sign() <= 0 || number.Num().Int64() >= 9007199254740991 {
			return errors.New("expected_version must be a positive safe version")
		}
		version := number.Num().Int64()
		in.ExpectedVersion = &version
	}
	if raw.IdempotencyKey != nil {
		var key string
		if err := json.Unmarshal(raw.IdempotencyKey, &key); err != nil || strings.TrimSpace(key) == "" || utf8.RuneCountInString(key) > 128 {
			return errors.New("invalid idempotency_key")
		}
		in.IdempotencyKey = key
	}
	return nil
}

// ToolPage runs the page tool for conversation self on machine.
func (s *Component) ToolPage(ctx context.Context, machine, self string, args json.RawMessage) (string, error) {
	var in pageToolInput
	if err := in.decode(args); err != nil {
		return "", fmt.Errorf("invalid arguments: %w", err)
	}
	if len(in.FromView) != 0 && in.Action != "create" {
		return "", errors.New("from_view: only page create accepts a source card")
	}
	if routine, routinePage, ok, err := s.host.PageRoutineOf(ctx, machine, self); err != nil {
		return "", err
	} else if ok {
		page, runMachine, runSession, runID, err := s.host.PageRoutineGrant(ctx, machine, self, routine, routinePage, in.Action, in.ID, false)
		if err != nil {
			return "", err
		}
		if !pageOwnerSupported(page) {
			return "", db.ErrPageSlotDenied
		}
		writer := db.AssistantPageWriter{Kind: db.AssistantPageByRoutine, Machine: runMachine, Session: runSession, RunID: runID}
		return s.usePageSlots(ctx, routine, writer, in, args)
	}
	c, err := s.PageCallerOf(ctx, machine, self, false)
	if err != nil {
		return "", err
	}
	st, _ := s.PageStore()
	if in.Action == "create" || in.Action == "update" || in.Action == "patch" {
		text := strings.TrimSpace(strings.Join([]string{in.Title, in.Why, in.Note, in.AlertText, string(in.View), string(in.Watch), string(in.Reading), string(in.Items)}, "\n"))
		if err := s.host.ConfirmOutboundOrErr(ctx, machine, self, "", "", PageToolName, text, "page "+in.Action+": "+textfmt.FirstNonEmpty(strings.TrimSpace(in.Title), strings.TrimSpace(in.ID), "dashboard"), args, "the dashboard was not changed"); err != nil {
			return "", err
		}
	}
	switch in.Action {
	case "create":
		return s.pageCreate(ctx, st, machine, c, in)
	case "update":
		return s.pageUpdate(ctx, st, c, in)
	case "patch":
		return s.pagePatchByWriter(ctx, st, c, in)
	case "get":
		return s.pageGet(ctx, st, c, in)
	case "list":
		return s.pageList(ctx, st, c)
	case "remove":
		return s.pageRemove(ctx, st, c, in)
	}
	return "", errors.New("action: create, update, patch, get, list or remove")
}

// pageLine checks a one-line text argument of at most most characters.
func pageLine(field, text string, most int) (string, error) {
	text = strings.TrimSpace(text)
	if !utf8.ValidString(text) || utf8.RuneCountInString(text) > most || strings.ContainsFunc(text, unicode.IsControl) {
		return "", fmt.Errorf("%s: one line of at most %d characters", field, most)
	}
	return text, nil
}

// parsePageView is a page's view as the tool takes it: the page floor (wire.ParseAgentPage), as it is stored.
func parsePageView(raw json.RawMessage) (*wire.View, json.RawMessage, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil, errors.New("view is required: the whole page as a View")
	}
	v, err := wire.ParseAgentPage(raw)
	if err != nil {
		return nil, nil, fmt.Errorf("invalid view: %w", err)
	}
	stored, err := json.Marshal(v)
	if err != nil {
		return nil, nil, err
	}
	return v, stored, nil
}

// PageWriteError is a store's refusal of a write as the tool says it: a word the model can act on first.
func PageWriteError(err error) error {
	switch {
	case errors.Is(err, db.ErrAssistantPageNotFound):
		return errors.New("not_found: no such page; page list gives the ids")
	case errors.Is(err, db.ErrAssistantPageVersion):
		return errors.New("version_conflict: the page changed; read it with page get first, then update from its version")
	case errors.Is(err, db.ErrAssistantPagePaused):
		return errors.New("paused_by_owner: the owner paused this page's updates; ask the owner in the chat before changing it")
	case errors.Is(err, db.ErrAssistantPageRate), errors.Is(err, db.ErrAssistantPagesRate):
		return fmt.Errorf("rate_limited: %v; update it later, with what changed meanwhile", err)
	case errors.Is(err, db.ErrAssistantPageRemoved):
		return errors.New("removed: the page was removed or not kept; it is no longer written")
	case errors.Is(err, db.ErrAssistantPageNotKept):
		return errors.New("not_kept: this page is still a draft; readings and patches start only after the owner keeps it")
	case errors.Is(err, db.ErrAssistantPageKept):
		return errors.New("title and icon: once kept they are the owner's; update the contents only")
	case errors.Is(err, db.ErrAssistantPageWatchDisplay):
		return errors.New("watch_display_fixed: a kept page's watch display cannot change; draft a new page instead")
	}
	return err
}

func (s *Component) pageCreate(ctx context.Context, st PageStore, callMachine string, c PageCaller, in pageToolInput) (string, error) {
	title, err := wire.CheckAgentPageTitle(in.Title)
	if err == nil {
		title, err = pageTitleRules(false).Check(title)
	}
	if err != nil {
		return "", err
	}
	icon := cmp.Or(strings.TrimSpace(in.Icon), wire.AgentPageIconDefault)
	if err := wire.CheckAgentPageIcon(icon); err != nil {
		return "", err
	}
	why, err := pageLine("why", in.Why, pageWhyMost)
	if err != nil {
		return "", err
	}
	note, err := pageLine("note", in.Note, pageNoteMost)
	if err != nil {
		return "", err
	}
	var watch *wire.PageWatch
	var storedWatch json.RawMessage
	if HasNonNullJSON(in.Watch) {
		watch, err = wire.ParsePageWatch(in.Watch)
		if err != nil {
			return "", fmt.Errorf("invalid watch: %w", err)
		}
		storedWatch, err = json.Marshal(watch)
		if err != nil {
			return "", err
		}
	}
	var v *wire.View
	var stored json.RawMessage
	views, err := s.ViewsStore()
	if err != nil {
		return "", err
	}
	switch {
	case len(in.FromView) != 0:
		if len(in.View) != 0 {
			return "", errors.New("from_view: choose either a source card or an explicit view")
		}
		v, stored, err = s.pageFromCard(ctx, st, views, c, in.FromView)
	case HasNonNullJSON(in.View) || watch == nil:
		v, stored, err = parsePageView(in.View)
	default:
		stored = json.RawMessage(`{}`)
	}
	if err != nil {
		return "", err
	}
	stored, _ = keyNewPageView(stored, nil)
	l := s.host.Lang(ctx)
	preview := PagePreviewWatch(v, watch, s.host.PageRoutineRule(ctx, "", l), title, why, l)
	card := "view_" + randomHex(8)
	draft := db.NewAssistantPage{ID: db.NewAssistantPageID(), Title: title, Icon: icon, OwnerKind: db.AssistantPageOwnerMain,
		CreatedMachine: c.machine, CreatedSession: c.session, OfferView: card, Why: why, View: stored, Watch: storedWatch, Note: note, At: time.Now()}
	if !c.main {
		draft.OwnerKind, draft.OwnerMachine, draft.OwnerRef = db.AssistantPageOwnerConversation, c.machine, c.session
	}
	p, err := st.CreateAssistantPage(ctx, draft)
	var taken *db.AssistantPageTitleTakenError
	switch {
	case errors.As(err, &taken):
		// Return the existing page's ID only when the caller can read it.
		existing, readErr := st.AssistantPage(ctx, taken.ID)
		if readErr != nil || existing == nil || existing.Status != db.AssistantPageActive ||
			(!s.pageWrites(c, existing) && !s.pageMainRead(ctx, c, existing)) {
			return "", db.ErrAssistantPageTitleTaken
		}
		return assistantwire.ToolJSON(map[string]any{"error": "exists", "id": taken.ID})
	case errors.Is(err, db.ErrAssistantPagesRate):
		return "", PageWriteError(err)
	case err != nil:
		return "", err
	}
	if _, err := s.ShowView(ctx, views, callMachine, c.session, card, &preview, db.AssistantViewPinNone); err != nil {
		// the draft has no card to keep it from: it goes, as one the owner did not want
		if _, _, derr := st.DeclineAssistantPage(context.WithoutCancel(ctx), card, time.Now()); derr != nil {
			s.host.Logf("assistant pages: dropping draft %s without its card: %v", p.ID, derr)
		}
		return "", err
	}
	return assistantwire.ToolJSON(map[string]any{"id": p.ID, "version": p.Version, "status": p.Status})
}

func (s *Component) pageUpdate(ctx context.Context, st PageStore, c PageCaller, in pageToolInput) (string, error) {
	p, err := s.WritablePage(ctx, st, c, in.ID)
	if err != nil {
		return "", err
	}
	// The write expects the version it started from: the page read again after its keys are filled may already carry
	// a routine's patch, which this update must not overwrite unseen.
	read := p.Version
	if p, err = s.keyedRoutinePage(ctx, st, p); err != nil {
		return "", err
	}
	note, err := pageLine("note", in.Note, pageNoteMost)
	if err != nil {
		return "", err
	}
	hasView := HasNonNullJSON(in.View)
	hasWatch := HasNonNullJSON(in.Watch)
	clearWatch := isExplicitNullJSON(in.Watch)

	var storedWatch json.RawMessage
	if hasWatch {
		w, err := wire.ParsePageWatch(in.Watch)
		if err != nil {
			return "", fmt.Errorf("invalid watch: %w", err)
		}
		storedWatch, err = json.Marshal(w)
		if err != nil {
			return "", err
		}
	}
	var v *wire.View
	var storedView json.RawMessage
	switch {
	case hasView:
		v, storedView, err = parsePageView(in.View)
		if err != nil {
			return "", err
		}
		var fresh map[string]string
		storedView, fresh = keyNewPageView(storedView, p.View)
		if err := s.routineKeysKept(ctx, st, p, storedView, fresh); err != nil {
			return "", err
		}
	case clearWatch:
		if p.Status == db.AssistantPageDraft && (!HasNonNullJSON(p.View) || bytes.Equal(bytes.TrimSpace(p.View), []byte("{}"))) {
			return "", errors.New("view is required when clearing watch")
		}
	case !hasWatch:
		return "", errors.New("view is required: the whole page as a View (or watch)")
	}
	u := db.AssistantPageUpdate{ID: p.ID, Expected: cmp.Or(in.Version, read), View: storedView, Watch: storedWatch, ClearWatch: clearWatch,
		By: db.AssistantPageWriter{Kind: db.AssistantPageByAgent, Machine: c.machine, Session: c.session, Note: note}, At: time.Now()}
	if in.Title != "" || in.Icon != "" {
		if p.Status != db.AssistantPageDraft {
			return "", PageWriteError(db.ErrAssistantPageKept)
		}
		if in.Title != "" {
			if u.Title, err = wire.CheckAgentPageTitle(in.Title); err == nil {
				u.Title, err = pageTitleRules(false).Check(u.Title)
			}
			if err != nil {
				return "", err
			}
		}
		if in.Icon != "" {
			if err := wire.CheckAgentPageIcon(in.Icon); err != nil {
				return "", err
			}
			u.Icon = in.Icon
		}
	}
	row, err := st.UpdateAssistantPage(ctx, u)
	if err != nil {
		return "", PageWriteError(err)
	}
	if row.Status == db.AssistantPageDraft {
		s.RedrawPageOffer(ctx, row, v)
	} else {
		s.pageWritten(row)
	}
	return assistantwire.ToolJSON(map[string]any{"version": row.Version})
}

// keyedRoutinePage is kept page p with a bound routine read again after its display fields got their keys
// (FillKeys), so the conversation that writes it reads, and replaces, the keys its routine's grant names; any other
// page is p.
func (s *Component) keyedRoutinePage(ctx context.Context, st PageStore, p *db.AssistantPageRow) (*db.AssistantPageRow, error) {
	if p.Status != db.AssistantPageActive || p.RoutineID == "" {
		return p, nil
	}
	if err := s.FillKeys(ctx, st, p.ID); err != nil {
		return nil, err
	}
	return st.AssistantPage(ctx, p.ID)
}

// routineKeysKept refuses an update of kept page p to view when a key its routine's grant names, on a component p has
// now, is gone while a component of that key's type came without a key (fresh: the keys view was given anew): most
// likely the same component, sent back without its key, which would end the owner's grant. Removing a component is
// not refused, and a granted key whose component an earlier update removed is not this update's to keep.
func (s *Component) routineKeysKept(ctx context.Context, st PageStore, p *db.AssistantPageRow, view json.RawMessage, fresh map[string]string) error {
	if p.Status != db.AssistantPageActive || p.RoutineID == "" || len(fresh) == 0 {
		return nil
	}
	grants, err := st.AssistantPageGrants(ctx, p.ID)
	if err != nil {
		return err
	}
	var granted pageSlots
	for _, g := range grants {
		if g.GranteeKind == db.AssistantPageGrantRoutine && g.GranteeRef == p.RoutineID && len(g.Slots) > 0 {
			_ = json.Unmarshal(g.Slots, &granted)
		}
	}
	present, stored := map[string]bool{}, map[string]bool{}
	_, items := pageViewItems(view)
	for _, item := range items {
		present[item.key()] = true
	}
	_, items = pageViewItems(p.View)
	for _, item := range items {
		stored[item.key()] = true
	}
	freshKinds := map[string]bool{}
	for _, kind := range fresh {
		freshKinds[kind] = true
	}
	for key, kind := range granted.Items {
		if stored[key] && !present[key] && freshKinds[kind] {
			return fmt.Errorf("keys_lost: the page's scheduled task may refresh the %s with key %q, which this update drops while sending a %s without a key; read the page with page get and send each component back with its key (leave out only components you mean to remove)", kind, key, kind)
		}
	}
	return nil
}

// WritablePage is page id when the caller may write it.
func (s *Component) WritablePage(ctx context.Context, st PageStore, c PageCaller, id string) (*db.AssistantPageRow, error) {
	if !PageIDPattern.MatchString(id) {
		return nil, errors.New("id: the pg_ id page create or page list gave")
	}
	p, err := st.AssistantPage(ctx, id)
	if err != nil {
		return nil, PageWriteError(err)
	}
	if !s.pageWrites(c, p) {
		return nil, errors.New("forbidden: another conversation keeps this page; ask it with conversation_send")
	}
	if p.Status == db.AssistantPageRemoved {
		return nil, PageWriteError(db.ErrAssistantPageRemoved)
	}
	return p, nil
}

// pageTap is one of the owner's taps as page get gives it.
type pageTap struct {
	Action string            `json:"action"`
	Values map[string]string `json:"values"`
	At     time.Time         `json:"at"`
	Status string            `json:"status"`
}

// pageReadingEntry is one stored watch reading as page get gives it.
type pageReadingEntry struct {
	Reading   json.RawMessage `json:"reading"`
	AlertText string          `json:"alert_text,omitempty"`
	Note      string          `json:"note,omitempty"`
	ByKind    string          `json:"by_kind"`
	At        time.Time       `json:"at"`
}

func (s *Component) pageGet(ctx context.Context, st PageStore, c PageCaller, in pageToolInput) (string, error) {
	if !PageIDPattern.MatchString(in.ID) {
		return "", errors.New("id: the pg_ id page create or page list gave")
	}
	p, err := st.AssistantPage(ctx, in.ID)
	if err != nil {
		return "", PageWriteError(err)
	}
	writes := s.pageWrites(c, p)
	// The main conversation may also read eligible kept pages. Drafts are their owners' alone.
	if !writes && !s.pageMainRead(ctx, c, p) {
		return "", errors.New("forbidden: another conversation keeps this page")
	}
	if writes {
		if p, err = s.keyedRoutinePage(ctx, st, p); err != nil {
			return "", err
		}
	}
	return s.pageGetResponse(ctx, st, p, !writes)
}

func (c *Component) pageGetResponse(ctx context.Context, st PageStore, p *db.AssistantPageRow, readOnly bool) (string, error) {
	taps, err := st.AssistantPageActions(ctx, p.ID, pageRecentTaps)
	if err != nil {
		return "", err
	}
	recent := make([]pageTap, 0, len(taps))
	for _, a := range taps {
		values := a.Values
		if values == nil {
			values = map[string]string{}
		}
		recent = append(recent, pageTap{Action: a.Action, Values: values, At: a.At, Status: a.Status})
	}
	out := map[string]any{"id": p.ID, "title": p.Title, "status": p.Status, "pinned": p.Pinned, "paused": p.Paused,
		"version": p.Version, "updated_at": p.ContentAt, "view": p.View, "recent_actions": recent}
	if p.RoutineID != "" {
		out["routine_id"] = p.RoutineID
	}
	if HasNonNullJSON(p.Watch) {
		out["watch"] = p.Watch
		rows, err := st.AssistantPageReadings(ctx, p.ID, 0)
		if err != nil {
			return "", err
		}
		readings := make([]pageReadingEntry, 0, len(rows))
		for _, r := range rows {
			readings = append(readings, pageReadingEntry{
				Reading:   r.Reading,
				AlertText: r.AlertText,
				Note:      r.Note,
				ByKind:    r.ByKind,
				At:        r.At,
			})
		}
		out["readings"] = readings
	}
	if readOnly {
		out["read_only"] = true
	}
	return assistantwire.ToolJSON(out)
}

// pageEntry is one page as page list gives it.
type pageEntry struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	Status string `json:"status"`
	Pinned bool   `json:"pinned"`
	Paused bool   `json:"paused"`
}

func (s *Component) pageList(ctx context.Context, st PageStore, c PageCaller) (string, error) {
	all, err := st.AssistantPages(ctx, db.AssistantPageQuery{Status: []string{db.AssistantPageActive, db.AssistantPageDraft}})
	if err != nil {
		return "", err
	}
	mine, others := []pageEntry{}, []pageEntry{}
	for i := range all {
		p := &all[i]
		e := pageEntry{ID: p.ID, Title: p.Title, Status: p.Status, Pinned: p.Pinned, Paused: p.Paused}
		switch {
		case s.pageWrites(c, p):
			mine = append(mine, e)
		case s.pageMainRead(ctx, c, p):
			others = append(others, e)
		}
	}
	out := map[string]any{"pages": mine}
	if c.main {
		out["read_only"] = others // kept by other conversations: the owner may ask what they keep
	}
	return assistantwire.ToolJSON(out)
}

func (s *Component) pageMainRead(ctx context.Context, c PageCaller, p *db.AssistantPageRow) bool {
	return c.main && pageOwnerSupported(p) && p.Status == db.AssistantPageActive && !s.pageOwnerSpaceHidden(ctx, c.space, p)
}

func (c *Component) pageOwnerSpaceHidden(ctx context.Context, callerSpace string, p *db.AssistantPageRow) bool {
	if p.OwnerKind != db.AssistantPageOwnerConversation || p.OwnerRef == "" {
		return false
	}
	sp, known := c.host.ConversationSpace(ctx, p.OwnerRef)
	return sp != "" && sp != callerSpace && (!known || c.host.DenyMainRead(ctx, sp))
}

func (s *Component) pageRemove(ctx context.Context, st PageStore, c PageCaller, in pageToolInput) (string, error) {
	p, err := s.WritablePage(ctx, st, c, in.ID)
	if err != nil {
		return "", err
	}
	reason, err := pageLine("reason", in.Reason, db.AssistantPageReasonMost)
	if err == nil && reason == "" {
		err = errors.New("reason: say in a line why, for the owner")
	}
	if err != nil {
		return "", err
	}
	if p.Status == db.AssistantPageDraft {
		// a draft is withdrawn: its card says so, its held routine is deleted, and it never shows
		row, _, err := st.DeclineAssistantPage(ctx, p.OfferView, time.Now())
		if err != nil {
			return "", PageWriteError(err)
		}
		s.closePageOffer(ctx, row, "offer_withdrawn")
		s.host.PageRoutineDeleted(ctx, row.ID, cmp.Or(row.RoutineID, p.RoutineID))
		return assistantwire.ToolJSON(map[string]any{"status": row.Status})
	}
	var row *db.AssistantPageRow
	var changed bool
	err = s.pages.events.refresh.changeSlots(ctx, p.ID, pageRoutineBinding{}, true, func(locked context.Context) error {
		var err error
		row, changed, err = st.RemoveAssistantPageWithReason(locked, p.ID, db.AssistantPageRemovedByAgent, reason, time.Now())
		return err
	})
	if err != nil {
		return "", PageWriteError(err)
	}
	if changed {
		s.host.PageRoutineRemoved(ctx, row.ID, row.RoutineID)
		s.pageOverviewChanged(row)
	}
	s.pagesTold(ctx, row.ID, changed)
	return assistantwire.ToolJSON(map[string]any{"status": row.Status})
}

// ---- the preview card ----

// pagePreview is the card a draft is offered on: the page read-only (its first sections, without buttons, forms or
// anything else to tap), then why it exists and the owner's three choices.
func pagePreview(page *wire.View, title, why string, l i18n.Lang) wire.View {
	return PagePreviewWatch(page, nil, "", title, why, l)
}

// PagePreviewWatch builds a draft's preview card, adding the watch summary (Checks, How often, Shows) and switches
// (Alert me when …, Show on Overview) above the three submit choices when watch is non-nil; often is its routine's
// rule in words (pageroutine's Rule).
func PagePreviewWatch(page *wire.View, watch *wire.PageWatch, often, title, why string, l i18n.Lang) wire.View {
	v := wire.View{Title: title, Fallback: pagePreviewFallbackWatch(page, watch, title, l)}
	if page != nil {
		for _, sec := range page.Sections {
			if len(v.Sections) == pagePreviewSections {
				break
			}
			if sec, ok := readOnlySection(sec); ok {
				v.Sections = append(v.Sections, sec)
			}
		}
	}
	if watch != nil {
		v.Sections = append(v.Sections, pageWatchPreviewSection(watch, often, l))
	}
	v.Sections = append(v.Sections, pageOfferChoicesWatch(watch, why, l))
	if _, err := wire.ParseAssistantView(PageJSON(v)); err != nil {
		// a page whose read-only part a card does not take (it never should): its words, then watch + choices
		var secs []wire.Section
		if page != nil && page.Fallback != "" {
			secs = append(secs, wire.Section{Key: "persona.preview", Items: []wire.Component{{Type: wire.ComponentText, Key: "persona.preview",
				Text: textfmt.Clip(page.Fallback, 2000)}}})
		}
		if watch != nil {
			secs = append(secs, pageWatchPreviewSection(watch, often, l))
		}
		secs = append(secs, pageOfferChoicesWatch(watch, why, l))
		v.Sections = secs
	}
	return v
}

func PageJSON(v any) json.RawMessage {
	raw, _ := json.Marshal(v)
	return raw
}

// pagePreviewFallbackWatch is the card's words without its components: the draft and the choices, then the page's or watch's.
func pagePreviewFallbackWatch(page *wire.View, watch *wire.PageWatch, title string, l i18n.Lang) string {
	tail := ""
	switch {
	case page != nil && page.Fallback != "":
		tail = page.Fallback
	case watch != nil:
		tail = watch.Question
	}
	head := i18n.T(l, "assistant-pages.offer_fallback", i18n.Args{"title": title})
	if tail == "" {
		return textfmt.Clip(head, 2000)
	}
	return textfmt.Clip(head+"\n"+tail, 2000)
}

// pageOfferChoices is the preview's last section: why the page exists, and Keep in Dashboards, Keep and pin to the
// sidebar, Not now. Each is a reply: the conversation is told what the owner chose, as for any card.
func pageOfferChoices(why string, l i18n.Lang) wire.Section {
	return pageOfferChoicesWatch(nil, why, l)
}

func pageOfferChoicesWatch(watch *wire.PageWatch, why string, l i18n.Lang) wire.Section {
	sec := wire.Section{Key: PageOfferSection, Title: pageWord(l, "offer_title")}
	if why != "" {
		sec.Items = append(sec.Items, wire.Component{Type: wire.ComponentText, Key: "persona.why", Text: why, Style: wire.TextStyleSecondary})
	}
	if watch != nil {
		if watch.Alert != nil {
			sec.Items = append(sec.Items, wire.Component{
				Type:  wire.ComponentField,
				Key:   "persona.offer.alert",
				Name:  PageOfferFieldAlert,
				Label: PageWatchAlertLabel(watch, l),
				Kind:  wire.FieldKindToggle,
				Value: "false",
			})
		}
		sec.Items = append(sec.Items, wire.Component{
			Type:  wire.ComponentField,
			Key:   "persona.offer.overview",
			Name:  PageOfferFieldOverview,
			Label: PageRoutineWord(l, "preview_overview"),
			Kind:  wire.FieldKindToggle,
			Value: "false",
		})
	}
	for _, c := range []struct{ id, word string }{{PageOfferKeep, "keep"}, {PageOfferKeepPin, "keep_pin"}, {PageOfferNotNow, "not_now"}} {
		word := pageWord(l, c.word)
		sec.Items = append(sec.Items, wire.Component{Type: wire.ComponentButton, Key: c.id, Title: word, Action: &wire.Action{ID: c.id, Reply: word, Submit: watch != nil}})
	}
	return sec
}

// readOnlyRefused are the components a preview leaves out: they are there to be tapped or typed into.
var readOnlyRefused = []string{wire.ComponentButton, wire.ComponentField, wire.ComponentSegmented, "composer", "comment_thread", "breadcrumb"}

// readOnlySection is sec without anything to tap: the components that are controls go, the others lose their actions.
// ok is false when nothing is left.
func readOnlySection(sec wire.Section) (wire.Section, bool) {
	out := sec
	out.More, out.Link, out.Items = nil, nil, nil
	for _, e := range sec.Items {
		if slices.Contains(readOnlyRefused, e.Type) {
			continue
		}
		e.Action, e.Button, e.Actions, e.Buttons, e.Control = nil, nil, nil, nil, nil
		e.Expand, e.Load, e.Comment, e.Reply, e.Context, e.MarkViewed, e.Draft, e.Navigate = nil, nil, nil, nil, nil, nil, nil, nil
		e.Crumbs, e.Threads = nil, nil
		e.Tiles = slices.Clone(e.Tiles)
		for i := range e.Tiles {
			e.Tiles[i].Action, e.Tiles[i].Actions, e.Tiles[i].Control = nil, nil, nil
		}
		e.Nodes = slices.Clone(e.Nodes)
		for i := range e.Nodes {
			e.Nodes[i].Action = nil
		}
		out.Items = append(out.Items, e)
	}
	return out, len(out.Items) > 0
}

// ShowView puts v in conversation's feed as a new live card id, made on machine, pinned as pin (view_show's path).
func (c *Component) ShowView(ctx context.Context, st ViewStore, machine, conversation, id string, v *wire.View, pin string) (wire.AssistantView, error) {
	view, err := json.Marshal(v)
	if err != nil {
		return wire.AssistantView{}, err
	}
	at := time.Now().UTC()
	row := db.AssistantViewRow{ID: id, Conversation: conversation, MachineID: machine, View: view, Version: 1, CreatedAt: at, UpdatedAt: at, Pin: pin}
	out, err := StoredView(row)
	if err != nil {
		return wire.AssistantView{}, err
	}
	body, err := json.Marshal(map[string]any{"view": out})
	if err != nil {
		return wire.AssistantView{}, err
	}
	feed := db.FeedRow{ID: "feed_" + randomHex(8), Conversation: conversation, At: at, Kind: assistantwire.FeedView, Ref: row.ID, Body: body}
	if err := st.CreateAssistantView(ctx, row, feed); err != nil {
		return wire.AssistantView{}, err
	}
	c.host.BroadcastFeedItem(ctx, conversation, assistantwire.FeedItem{ID: feed.ID, Conversation: conversation, At: at, Kind: assistantwire.FeedView, Ref: row.ID, Body: body})
	c.ViewChanged(out)
	return out, nil
}

// RewriteView replaces live card id of conversation with v, from whatever version it has now.
func (c *Component) RewriteView(ctx context.Context, conversation, id string, edit func(*wire.View) bool) error {
	st, err := c.ViewsStore()
	if err != nil {
		return err
	}
	row, err := st.AssistantView(ctx, conversation, id)
	if err != nil {
		return err
	}
	var v wire.View
	if err := json.Unmarshal(row.View, &v); err != nil {
		return err
	}
	if !edit(&v) {
		return nil
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	updated, err := st.UpdateAssistantView(ctx, conversation, id, row.Version, raw, time.Now().UTC())
	if err != nil {
		return err
	}
	out, err := StoredView(*updated)
	if err != nil {
		return err
	}
	c.ViewChanged(out)
	return nil
}

// RedrawPageOffer draws draft p's preview card again from its new contents v (nil parses p.View), watch, and routine.
func (c *Component) RedrawPageOffer(ctx context.Context, p *db.AssistantPageRow, v *wire.View) {
	if p == nil || p.OfferView == "" {
		return
	}
	if v == nil && HasNonNullJSON(p.View) && !bytes.Equal(bytes.TrimSpace(p.View), []byte("{}")) {
		v, _ = wire.ParseStoredAgentPage(p.View)
	}
	var watch *wire.PageWatch
	if HasNonNullJSON(p.Watch) {
		watch, _ = wire.ParsePageWatch(p.Watch)
	}
	l := c.host.Lang(ctx)
	preview := PagePreviewWatch(v, watch, c.host.PageRoutineRule(ctx, p.RoutineID, l), p.Title, p.Why, l)
	if err := c.RewriteView(ctx, p.CreatedSession, p.OfferView, func(card *wire.View) bool {
		*card = preview
		return true
	}); err != nil {
		c.host.Logf("assistant pages: the preview of %s: %v", p.ID, err)
	}
}

// closePageOffer replaces the choices of the card draft p was offered on with a line saying why it is no longer
// offered (key: offer_expired, offer_withdrawn).
func (c *Component) closePageOffer(ctx context.Context, p *db.AssistantPageRow, key string) {
	if p == nil || p.OfferView == "" {
		return
	}
	line := pageWord(c.host.Lang(ctx), key)
	if err := c.RewriteView(ctx, p.CreatedSession, p.OfferView, func(card *wire.View) bool {
		i := slices.IndexFunc(card.Sections, func(sec wire.Section) bool { return sec.Key == PageOfferSection })
		if i < 0 {
			return false
		}
		card.Sections[i] = wire.Section{Key: PageOfferSection, Items: []wire.Component{{Type: wire.ComponentText, Key: "persona.closed", Text: line, Style: wire.TextStyleSecondary}}}
		card.Fallback = textfmt.Clip(line+"\n"+card.Fallback, 2000)
		return true
	}); err != nil && !errors.Is(err, db.ErrAssistantViewNotFound) {
		c.host.Logf("assistant pages: the card of %s: %v", p.ID, err)
	}
}

// ---- Keep ----

// applyPageOffer is the owner's choice on a draft's preview card, applied in the request that makes it (before the
// card's answer is stored and told to the conversation in the background): Keep makes the draft a kept page (pinned
// too for Keep and pin, while fewer than three are), so it is in the sidebar at once, even while the conversation's
// computer is offline and the card's answer waits for it; Not now declines it. It is idempotent by the card. It
// answers the request itself (and says so) when the choice cannot be made: the card is then not answered, so the owner
// can choose again. An action on a card that offers no page is not its business.
func (c *Component) applyPageOffer(w http.ResponseWriter, r *http.Request, st ViewActionStore, a db.AssistantViewActionRow) bool {
	if a.Kind == viewActionKindHTML || !pageOfferAction(a.Action) {
		return false
	}
	ps, ok := c.PageStore()
	if !ok {
		return false
	}
	ctx := r.Context()
	p, err := ps.AssistantPageByOffer(ctx, a.Key)
	if errors.Is(err, db.ErrAssistantPageNotFound) {
		return false
	}
	if err != nil {
		apierr.Write(w, http.StatusServiceUnavailable, err)
		return true
	}
	refuse := func(code, key string) bool {
		apierr.WriteCode(w, http.StatusConflict, code, i18n.Err("assistant-pages."+key))
		return true
	}
	now := time.Now()
	if a.Action == PageOfferNotNow {
		declined, _, err := ps.DeclineAssistantPage(ctx, a.Key, now)
		switch {
		case errors.Is(err, db.ErrAssistantPageNotDraft):
			return refuse("page_kept", "already_kept")
		case errors.Is(err, db.ErrAssistantPageRemoved):
			ViewChangedNow(w, r, st, a.Conversation, a.Key) // expired: the card says so
			return true
		case err != nil:
			apierr.Write(w, http.StatusServiceUnavailable, err)
			return true
		}
		if declined != nil {
			c.host.PageRoutineDeleted(ctx, declined.ID, cmp.Or(declined.RoutineID, p.RoutineID))
		}
		return false
	}
	if !c.DashboardsOn(ctx) {
		return refuse("dashboards_off", "off")
	}
	var values map[string]string
	if len(a.Values) > 0 {
		_ = json.Unmarshal(a.Values, &values)
	}
	alertOn := values[PageOfferFieldAlert] == "true"
	onOverview := values[PageOfferFieldOverview] == "true"
	device := r.Header.Get(extwire.HeaderDevice)
	kept, changed, err := ps.KeepAssistantPage(ctx, db.AssistantPageKeep{
		RoutineSlots: func(page *db.AssistantPageRow) json.RawMessage {
			return PageJSON(declaredPageSlots(page))
		},
		FillKeys:   FillPageKeys,
		OfferView:  a.Key,
		Device:     device,
		Pin:        a.Action == PageOfferKeepPin,
		AlertOn:    alertOn,
		OnOverview: onOverview,
		At:         now,
	})
	switch {
	case errors.Is(err, db.ErrAssistantPageRemoved):
		ViewChangedNow(w, r, st, a.Conversation, a.Key)
		return true
	case errors.Is(err, db.ErrAssistantPageKeptLimit):
		return refuse("page_limit", "kept_limit")
	case errors.Is(err, db.ErrAssistantPageTitleTaken):
		return refuse("page_title_taken", "title_taken")
	case err != nil:
		apierr.Write(w, http.StatusServiceUnavailable, err)
		return true
	}
	if changed {
		if kept.RoutineID != "" {
			if granted, err := ps.HasAssistantPageDataGrant(ctx, kept.ID, db.AssistantPageGrantRoutine, kept.RoutineID); err == nil && granted {
				c.host.ArmPageRoutine(ctx, kept.ID, kept.RoutineID, now)
			}
		}
		c.PagesListChanged(ctx)
		pinned := ""
		if kept.Pinned {
			pinned = kept.ID
		}
		if err := c.showPagesInSidebar(ctx, pinned); err != nil {
			c.host.Logf("assistant pages: sidebar keys for %s: %v", p.ID, err)
		}
	}
	return false
}

// pageOffer: live card id offers a draft (its choices are the hub's, and the draft's contents are page update's).
func (c *Component) pageOffer(ctx context.Context, id string) bool {
	ps, ok := c.PageStore()
	if !ok {
		return false
	}
	_, err := ps.AssistantPageByOffer(ctx, id)
	return err == nil
}

// conversationDeletionWriter is the legacy store's conversation-deletion operation.
type conversationDeletionWriter interface {
	PutConversationDeletion(context.Context, string, string, json.RawMessage) error
}

// DeleteConversationPages commits a conversation deletion and returns the kept page IDs to invalidate. New stores
// return the transaction's actual IDs; the snapshot remains only as the compatibility path for older store adapters.
func (c *Component) DeleteConversationPages(ctx context.Context, store conversationDeletionWriter, machine, id string, raw json.RawMessage) ([]string, error) {
	if pages, ok := store.(interface {
		PutConversationDeletionPages(context.Context, string, string, json.RawMessage) ([]string, error)
	}); ok {
		return pages.PutConversationDeletionPages(ctx, machine, id, raw)
	}
	kept := c.ConversationKeptPages(ctx, machine, id)
	return kept, store.PutConversationDeletion(ctx, machine, id, raw)
}

// ConversationKeptPages are the ids of the pages conversation id on machine keeps, which go to Recently removed when
// it is deleted.
func (c *Component) ConversationKeptPages(ctx context.Context, machine, id string) []string {
	st, ok := c.PageStore()
	if !ok || !c.PagesManager() {
		return nil
	}
	pages, err := st.AssistantPages(ctx, db.AssistantPageQuery{Status: []string{db.AssistantPageActive},
		OwnerKind: db.AssistantPageOwnerConversation, OwnerMachine: machine, OwnerRef: id})
	if err != nil {
		c.host.Logf("assistant pages: the pages of %s: %v", textfmt.Short(id), err)
		return nil
	}
	ids := make([]string, 0, len(pages))
	for _, p := range pages {
		ids = append(ids, p.ID)
	}
	return ids
}

// ExpirePageOffers says on the cards of drafts that expired that they did, and deletes their held routines.
func (c *Component) ExpirePageOffers(ctx context.Context, expired []db.AssistantPageRow) {
	for i := range expired {
		c.closePageOffer(ctx, &expired[i], "offer_expired")
		if expired[i].RoutineID != "" {
			c.host.PageRoutineDeleted(ctx, expired[i].ID, expired[i].RoutineID)
		}
	}
}

// ---- the page routines' words, tool and watch draft preview (assistant/pageroutine keeps their schedule side) ----

// Preview card watch section and toggle field names.
const (
	pageWatchSection       = "persona.watch"
	PageOfferFieldAlert    = "alert"
	PageOfferFieldOverview = "on_overview"
)

func PageRoutineWord(l i18n.Lang, key string, args ...i18n.Args) string {
	return i18n.T(l, "assistant-page-routine."+key, args...)
}

// PageConversationGranter names the writing conversation that granted a routine data rights on a kept page.
func PageConversationGranter(c PageCaller) string {
	return c.machine + "/" + c.session
}

// pageRoutineTool returns the narrowed page tool definition listed to a page-bound routine run (get and patch only).
func pageRoutineTool(pageID string) proto.Tool {
	return proto.Tool{
		Name:        PageToolName,
		Description: fmt.Sprintf("Read or patch dashboard %s (get and patch only; no create, update, list or remove).", pageID),
		InputSchema: pageSlotSchema(pageID),
	}
}

// pageWatchPreviewSection builds the read-only summary section (Checks, How often, Shows) shown above a watch draft's
// switches and choices; often is its routine's rule in words (pageroutine's Rule).
func pageWatchPreviewSection(w *wire.PageWatch, often string, l i18n.Lang) wire.Section {
	return wire.Section{
		Key: pageWatchSection,
		Items: []wire.Component{
			{
				Type:     wire.ComponentRow,
				Key:      "persona.watch.checks",
				Title:    PageRoutineWord(l, "preview_checks"),
				Subtitle: w.Question,
			},
			{
				Type:     wire.ComponentRow,
				Key:      "persona.watch.often",
				Title:    PageRoutineWord(l, "preview_often"),
				Subtitle: often,
			},
			{
				Type:     wire.ComponentRow,
				Key:      "persona.watch.shows",
				Title:    PageRoutineWord(l, "preview_shows"),
				Subtitle: pageWatchDisplayText(w, l),
			},
		},
	}
}

// pageWatchDisplayText names the watch display in plain words for the preview card.
func pageWatchDisplayText(w *wire.PageWatch, l i18n.Lang) string {
	switch w.Display {
	case wire.PageWatchNumber:
		if w.Unit != "" {
			return PageRoutineWord(l, "preview_display_number_unit", i18n.Args{"unit": w.Unit})
		}
		return PageRoutineWord(l, "preview_display_number")
	case wire.PageWatchStatus:
		return PageRoutineWord(l, "preview_display_status")
	case wire.PageWatchTable:
		if len(w.Columns) > 0 {
			cols := strings.Join(w.Columns, PageRoutineWord(l, "freq_day_sep"))
			return PageRoutineWord(l, "preview_display_table_cols", i18n.Args{"columns": cols})
		}
		return PageRoutineWord(l, "preview_display_table")
	case wire.PageWatchTrend:
		if w.Unit != "" {
			return PageRoutineWord(l, "preview_display_trend_unit", i18n.Args{"unit": w.Unit})
		}
		return PageRoutineWord(l, "preview_display_trend")
	}
	return string(w.Display)
}

// PageWatchAlertLabel formats the watch's alert rule in plain words for the preview card's toggle label.
func PageWatchAlertLabel(w *wire.PageWatch, l i18n.Lang) string {
	if w == nil || w.Alert == nil {
		return ""
	}
	switch w.Alert.When {
	case wire.PageWatchAlertAbove:
		return PageRoutineWord(l, "preview_alert_above", i18n.Args{"value": formatWatchNumberUnit(w.Alert.Number, w.Unit)})
	case wire.PageWatchAlertBelow:
		return PageRoutineWord(l, "preview_alert_below", i18n.Args{"value": formatWatchNumberUnit(w.Alert.Number, w.Unit)})
	case wire.PageWatchAlertStatus:
		if w.Alert.Status == wire.PageWatchStatusProblem {
			return PageRoutineWord(l, "preview_alert_status_problem")
		}
		return PageRoutineWord(l, "preview_alert_status_warning")
	case wire.PageWatchAlertRows:
		return PageRoutineWord(l, "preview_alert_rows", i18n.Args{"count": w.Alert.Rows})
	}
	return ""
}

func formatWatchNumberUnit(v float64, unit string) string {
	if v == 0 {
		v = 0
	}
	var num string
	if math.Trunc(v) == v && math.Abs(v) < 1e15 {
		num = strconv.FormatInt(int64(v), 10)
	} else {
		num = strconv.FormatFloat(v, 'f', -1, 64)
	}
	if unit == "" {
		return num
	}
	if unit == "%" {
		return num + unit
	}
	return num + " " + unit
}
