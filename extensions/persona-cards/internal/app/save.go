package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/persona-cards/internal/cards"
	"github.com/nwverse/persona-extensions/extensions/persona-cards/internal/clean"
	"github.com/nwverse/persona-extensions/extensions/persona-cards/internal/i18n"
	"github.com/nwverse/persona-extensions/extensions/persona-cards/internal/store"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type cardEdit struct {
	ID       string          `json:"id"`
	Name     string          `json:"name"`
	Rules    string          `json:"rules"`
	Examples []cards.Example `json:"examples"`
}

type bindingArg struct {
	Surface      string `json:"surface"`
	Audience     string `json:"audience"`
	Channel      string `json:"channel"`
	Setting      string `json:"setting"`
	Conversation string `json:"conversation"`
	Contact      string `json:"contact"`
	Card         string `json:"card"`
}

type saveArgs struct {
	Drafts       []string      `json:"drafts"`
	Cards        []cardEdit    `json:"cards"`
	Bindings     *[]bindingArg `json:"bindings"`
	Retire       []string      `json:"retire"`
	RollbackTo   int64         `json:"rollback_to"`
	Conversation string        `json:"conversation"`
	Reason       string        `json:"reason"`
}

// toolSave is personacards_save: it builds one style.propose from the drafts, card edits, bindings, retirements or a
// rollback, and answers with the pending approval. Nothing changes until the owner allows it on the phone.
func (p *Plugin) toolSave(ctx context.Context, s state, raw json.RawMessage, _ string) (string, error) {
	var a saveArgs
	if err := decodeArgs(raw, &a); err != nil {
		return "", err
	}
	text, _, err := p.proposeSave(ctx, s, a, nil)
	return text, err
}

// saveTimeout bounds the hub round-trips performed while holding pendingMu.
var saveTimeout = 60 * time.Second

// proposeSave validates a save, holds pendingMu across the waiting-limit check, style.propose and addPending, and
// returns the owner-facing answer and approval id. proposalIDs ties weekly proposals to the pending save atomically.
func (p *Plugin) proposeSave(ctx context.Context, s state, a saveArgs, proposalIDs []string) (string, string, error) {
	if !s.styleOK || !s.granted["style.read"] || !s.granted["style.write"] {
		return "", "", coded("unsupported", s.t("no_style"))
	}
	a.Reason = strings.TrimSpace(a.Reason)
	if a.Reason == "" {
		return "", "", coded("invalid_params", "reason is required")
	}
	if a.RollbackTo > 0 && (len(a.Drafts) > 0 || len(a.Cards) > 0 || a.Bindings != nil || len(a.Retire) > 0) {
		return "", "", coded("invalid_params", "rollback_to comes alone")
	}
	if a.RollbackTo == 0 && len(a.Drafts) == 0 && len(a.Cards) == 0 && a.Bindings == nil && len(a.Retire) == 0 {
		return "", "", coded("invalid_params", "nothing to save: give drafts, cards, bindings, retire or rollback_to")
	}
	p.pendingMu.Lock()
	defer p.pendingMu.Unlock()
	callCtx, cancel := context.WithTimeout(ctx, saveTimeout)
	defer cancel()
	p.refreshPendingLocked(callCtx, s)
	if n := len(waiting(loadPending(s.st))); n >= maxWaiting {
		// The hub refuses a third waiting proposal of one extension (tone_busy): say so before asking.
		return "", "", coded("tone_busy", s.t("save_busy"))
	}
	var last error
	for attempt := 0; attempt < 2; attempt++ {
		set, err := styleCurrent(callCtx, s.hub, 0)
		if err != nil {
			return "", "", err
		}
		prop, how, drafts, err := buildProposal(s, set, a)
		if err != nil {
			return "", "", err
		}
		status, err := stylePropose(callCtx, s.hub, prop)
		if errCode(err) == "tone_conflict" && attempt == 0 {
			// A stale base (someone saved meanwhile) is worth one more try on the new set; a binding clash is not.
			if now, cerr := styleCurrent(callCtx, s.hub, 0); cerr == nil && now.Revision != set.Revision {
				last = err
				continue
			}
		}
		if err != nil {
			return "", "", refusal(s, err)
		}
		if len(proposalIDs) > 0 {
			how = "proposal"
		}
		ps := pendingSave{ApprovalID: string(status.ApprovalID), At: p.now(), Base: set.Revision, How: how, Summary: clean.Clip(a.Reason, 200),
			Drafts: drafts, Proposals: proposalIDs, Status: string(status.Status), Revision: status.Revision, Reason: status.Reason}
		if err := addPending(s.st, ps); err != nil {
			return "", "", err
		}
		for _, e := range a.Cards {
			if slices.Contains(cards.Keys, e.ID) && strings.TrimSpace(e.Rules) != "" {
				if d, _ := loadDraft(s.st, e.ID); d != nil {
					d.RulesText = strings.TrimSpace(e.Rules)
					if len(e.Examples) > 0 {
						d.Examples = cards.CleanExamples(e.Examples)
					}
					_ = s.st.Save(store.Card(e.ID), d)
				}
			}
		}
		if status.Status == "applied" {
			p.refreshPendingLocked(callCtx, s)
		}
		text := s.t("save_sent", i18n.Args{"id": string(status.ApprovalID), "status": word(s.lang, "status_", string(status.Status))})
		if note := unboundNote(s, set, prop); note != "" {
			text += "\n" + note
		}
		return text, ps.ApprovalID, nil
	}
	return "", "", refusal(s, last)
}

// maxWaiting is how many of this extension's proposals the hub lets wait for the owner at once.
const maxWaiting = 2

// refusal is a refused or timed-out style.propose in the owner's words, by its code.
func refusal(s state, err error) error {
	if errors.Is(err, context.DeadlineExceeded) {
		return coded("timeout", s.t("save_timeout"))
	}
	if errors.Is(err, context.Canceled) {
		return coded("canceled", s.t("save_timeout"))
	}
	why := err.Error()
	var e *ext.Error
	if errors.As(err, &e) && e.Message != "" {
		why = e.Message
	}
	switch code := errCode(err); code {
	case wire.StyleErrorCodeToneTooLarge:
		return coded(code, s.t("save_too_large"))
	case wire.StyleErrorCodeToneBusy:
		return coded(code, s.t("save_busy"))
	case wire.StyleErrorCodeToneInvalid:
		return coded(code, s.t("save_invalid", i18n.Args{"why": why}))
	case wire.StyleErrorCodeToneConflict:
		return coded(code, s.t("save_conflict", i18n.Args{"why": why}))
	case "":
		return coded("failed", s.t("save_refused", i18n.Args{"why": why}))
	default:
		return coded(code, s.t("save_refused", i18n.Args{"why": why}))
	}
}

// unboundNote says when new cards will not be bound by themselves: the hub makes the default bindings (owner, the
// casual card for familiar settings, the formal card for big groups and public settings, no card for Agents) only on
// the first save into a set without bindings.
func unboundNote(s state, set wire.StyleSet, prop wire.StyleProposal) string {
	if len(set.Bindings) == 0 && len(set.Cards) == 0 || prop.Bindings != nil {
		return ""
	}
	var names []string
	for _, c := range prop.Cards {
		if c.ID == "" {
			names = append(names, c.Name)
		}
	}
	if len(names) == 0 {
		return ""
	}
	return s.t("save_unbound", i18n.Args{"names": strings.Join(names, s.t("list_sep"))})
}

func errCodeOr(err error, fallback string) string {
	if c := errCode(err); c != "" {
		return c
	}
	return fallback
}

// buildProposal turns the arguments into one proposal on set. how names what kind of change it is; drafts are the
// draft keys it saves.
func buildProposal(s state, set wire.StyleSet, a saveArgs) (wire.StyleProposal, string, []string, error) {
	prop := wire.StyleProposal{Base: set.Revision, Reason: clean.Clip(a.Reason, 500), Conversation: wire.StyleConversation(strings.TrimSpace(a.Conversation))}
	if a.RollbackTo > 0 {
		if a.RollbackTo >= set.Revision {
			return prop, "", nil, coded("invalid_params", s.t("rollback_not_earlier", i18n.Args{"revision": fmt.Sprint(set.Revision)}))
		}
		prop.RollbackTo = a.RollbackTo
		return prop, "rollback", nil, nil
	}
	how := "edit"
	var drafts []string
	byID := map[string]wire.StyleCard{}
	for _, c := range set.Cards {
		byID[string(c.ID)] = c
	}
	idOf := func(key string) (string, error) {
		d, err := loadDraft(s.st, key)
		if err != nil {
			return "", err
		}
		if d == nil {
			return "", nil
		}
		return savedID(set, d), nil
	}
	add := func(c wire.StyleCardDraft) {
		for i, x := range prop.Cards {
			if x.ID != "" && x.ID == c.ID || x.ID == "" && strings.EqualFold(x.Name, c.Name) {
				prop.Cards[i] = c
				return
			}
		}
		prop.Cards = append(prop.Cards, c)
	}
	draftKeys, bad := cards.Expand(a.Drafts)
	if len(bad) > 0 {
		return prop, "", nil, coded("invalid_params", "drafts are to_owner, as_owner (both outward cards), as_owner_casual or as_owner_formal")
	}
	for _, key := range draftKeys {
		d, err := loadDraft(s.st, key)
		if err != nil {
			return prop, "", nil, err
		}
		if d == nil {
			return prop, "", nil, coded("not_found", s.t("no_draft", i18n.Args{"key": key}))
		}
		add(draftCard(set, d))
		drafts = append(drafts, key)
		how = "save"
	}
	for _, e := range a.Cards {
		var c wire.StyleCardDraft
		if e.ID == cards.AsOwner {
			return prop, "", nil, coded("invalid_params", s.t("bind_as_owner_one"))
		}
		if slices.Contains(cards.Keys, e.ID) {
			d, err := loadDraft(s.st, e.ID)
			if err != nil {
				return prop, "", nil, err
			}
			if d == nil {
				// A card written in the chat (the interview, a template): it becomes a hand-written draft.
				if strings.TrimSpace(e.Rules) == "" {
					return prop, "", nil, coded("not_found", s.t("no_draft", i18n.Args{"key": e.ID}))
				}
				d = &cards.Draft{Key: e.ID, Name: cards.NameOf(e.ID, s.lang), Lang: string(s.lang), Source: "hand_written",
					DefaultUse: cards.DefaultUseOf(e.ID), RulesText: strings.TrimSpace(e.Rules), Examples: cards.CleanExamples(e.Examples),
					Baseline: cards.IsOutward(e.ID), At: time.Now()}
				if n := strings.TrimSpace(e.Name); n != "" {
					d.Name = clean.Clip(n, cards.MaxNameRunes)
				}
				if err := s.st.Save(store.Card(e.ID), d); err != nil {
					return prop, "", nil, err
				}
			}
			if sid := savedID(set, d); sid != "" {
				// Already saved on the hub: start from the hub's card verbatim so edits change only what the caller named.
				old := byID[sid]
				c = wire.StyleCardDraft{ID: old.ID, Name: old.Name, Rules: old.Rules, Examples: old.Examples, Voice: old.Voice, Source: old.Source, DefaultUse: old.DefaultUse}
			} else {
				c = draftCard(set, d)
			}
			drafts = append(drafts, e.ID)
		} else {
			old, ok := byID[e.ID]
			if !ok {
				return prop, "", nil, coded("not_found", s.t("no_card", i18n.Args{"id": e.ID}))
			}
			c = wire.StyleCardDraft{ID: old.ID, Name: old.Name, Rules: old.Rules, Examples: old.Examples, Voice: old.Voice, Source: old.Source, DefaultUse: old.DefaultUse}
		}
		if n := strings.TrimSpace(e.Name); n != "" {
			c.Name = cards.VisibleLine(n)
		}
		if r := strings.TrimSpace(e.Rules); r != "" {
			c.Rules = cards.Visible(r)
		}
		if e.Examples != nil {
			c.Examples = sanitizeExamples(styleExamples(cards.CleanExamples(e.Examples)))
		}
		add(c)
	}
	retired := map[string]bool{}
	for _, id := range a.Retire {
		if slices.Contains(cards.Keys, id) {
			sid, err := idOf(id)
			if err != nil {
				return prop, "", nil, err
			}
			id = sid
		}
		if _, ok := byID[id]; !ok {
			return prop, "", nil, coded("not_found", s.t("no_card", i18n.Args{"id": id}))
		}
		retired[id] = true
		prop.Retire = append(prop.Retire, wire.StyleCardID(id))
		how = "retire"
	}
	switch {
	case a.Bindings != nil:
		var list []wire.StyleBinding
		for _, b := range *a.Bindings {
			card := strings.TrimSpace(b.Card)
			if card == cards.AsOwner {
				return prop, "", nil, coded("invalid_params", s.t("bind_as_owner_one"))
			}
			if slices.Contains(cards.Keys, card) {
				id, err := idOf(card)
				if err != nil {
					return prop, "", nil, err
				}
				if id == "" {
					return prop, "", nil, coded("invalid_params", s.t("bind_unsaved", i18n.Args{"key": card}))
				}
				card = id
			}
			list = append(list, wire.StyleBinding{Surface: wire.StyleSurface(b.Surface), Audience: wire.StyleAudience(b.Audience),
				Channel: wire.StyleChannel(b.Channel), Setting: wire.StyleSetting(b.Setting), Conversation: wire.StyleConversation(b.Conversation),
				Contact: wire.StyleContact(b.Contact), Card: wire.StyleCardID(card)})
		}
		if list == nil {
			list = []wire.StyleBinding{}
		}
		prop.Bindings = &wire.StyleBindingsChange{Bindings: list}
		if how == "edit" && len(prop.Cards) == 0 {
			how = "bindings"
		}
	case len(retired) > 0:
		// A retired card's bindings go in the same change.
		kept := []wire.StyleBinding{}
		for _, b := range set.Bindings {
			if !retired[string(b.Card)] {
				kept = append(kept, b)
			}
		}
		prop.Bindings = &wire.StyleBindingsChange{Bindings: kept}
	}
	return prop, how, drafts, nil
}

// savedID is the id of the saved card a draft became: the one recorded when its save was allowed, else a card of
// the same name (the owner's earlier save of it).
func savedID(set wire.StyleSet, d *cards.Draft) string {
	for _, c := range set.Cards {
		if d.Saved != "" && string(c.ID) == d.Saved {
			return d.Saved
		}
	}
	for _, c := range set.Cards {
		if strings.EqualFold(c.Name, d.Name) {
			return string(c.ID)
		}
	}
	return ""
}

// draftCard is a draft as a proposal's card: the next version of its saved card, or a new card.
func draftCard(set wire.StyleSet, d *cards.Draft) wire.StyleCardDraft {
	c := wire.StyleCardDraft{Name: cards.VisibleLine(clean.Clip(d.Name, cards.MaxNameRunes)), Rules: cards.Visible(d.Text()),
		Examples: sanitizeExamples(styleExamples(d.Examples)),
		Source:   wire.StyleCardSource(sourceOr(d.Source)), DefaultUse: wire.StyleDefaultUse(d.DefaultUse)}
	if id := savedID(set, d); id != "" {
		c.ID = wire.StyleCardID(id)
		for _, old := range set.Cards {
			if old.ID == c.ID {
				c.DefaultUse, c.Voice = old.DefaultUse, old.Voice
			}
		}
	}
	return c
}

func sanitizeExamples(in []wire.StyleExample) []wire.StyleExample {
	if len(in) == 0 {
		return in
	}
	var kept []wire.StyleExample
	for _, e := range in {
		if text := strings.TrimSpace(cards.Visible(e.Text)); text != "" {
			e.Text = text
			kept = append(kept, e)
		}
	}
	return kept
}

func sourceOr(s string) string {
	switch s {
	case "hand_written", "from_history", "template", "import":
		return s
	}
	return "hand_written"
}

func styleExamples(in []cards.Example) []wire.StyleExample {
	var out []wire.StyleExample
	for _, e := range in {
		out = append(out, wire.StyleExample{Lang: wire.StyleLang(e.Lang), Text: e.Text})
	}
	return out
}

func addPending(st *store.Store, ps pendingSave) error {
	all := loadPending(st)
	all = append(all, ps)
	if len(all) > 50 {
		all = all[len(all)-50:]
	}
	return st.Save(store.Pending, all)
}

// waiting are the saves still pending on the phone.
func waiting(all []pendingSave) []pendingSave {
	var out []pendingSave
	for _, ps := range all {
		if ps.Status == "pending" {
			out = append(out, ps)
		}
	}
	return out
}

// refreshPending follows every pending save unless another save or refresh is already in flight, so read-only
// paths (the page, personacards_get and personacards_proposals) never stall behind an in-flight save.
func (p *Plugin) refreshPending(ctx context.Context, s state) {
	if !s.styleOK || !s.granted["style.write"] {
		return
	}
	if !p.pendingMu.TryLock() {
		return
	}
	defer p.pendingMu.Unlock()
	callCtx, cancel := context.WithTimeout(ctx, saveTimeout)
	defer cancel()
	p.refreshPendingLocked(callCtx, s)
}

func (p *Plugin) refreshPendingLocked(ctx context.Context, s state) {
	if !s.styleOK || !s.granted["style.write"] {
		return
	}
	all := loadPending(s.st)
	changed := false
	for i, ps := range all {
		if ps.Status != "pending" && !(ps.Status == "applied" && ps.Revision > 0 && !logged(s.st, ps.Revision)) {
			continue
		}
		st, err := styleProposal(ctx, s.hub, wire.StyleApprovalID(ps.ApprovalID))
		if err != nil {
			if errCode(err) == "not_found" {
				all[i].Status, changed = "expired", true
			}
			continue
		}
		if string(st.Status) == ps.Status && st.Status != "applied" {
			continue
		}
		all[i].Status, all[i].Revision, all[i].Reason, changed = string(st.Status), st.Revision, st.Reason, true
		switch st.Status {
		case "applied":
			p.applied(ctx, s, all[i])
		case "declined", "expired", "failed":
			reopenProposals(s.st, ps.Proposals)
		}
	}
	if changed {
		_ = s.st.Save(store.Pending, all)
	}
}

func logged(st *store.Store, revision int64) bool {
	return slices.ContainsFunc(loadVersions(st), func(v versionEntry) bool { return v.Revision == revision })
}

// applied records an allowed save: the version log, the drafts' card ids, the proposals it carried.
func (p *Plugin) applied(ctx context.Context, s state, ps pendingSave) {
	if ps.Revision == 0 || logged(s.st, ps.Revision) {
		return
	}
	set, err := styleCurrent(ctx, s.hub, ps.Revision)
	if err != nil {
		return
	}
	entry := versionEntry{Revision: set.Revision, At: set.At, How: ps.How, Summary: ps.Summary, ApprovalID: ps.ApprovalID}
	if entry.At.IsZero() {
		entry.At = p.now()
	}
	for _, c := range set.Cards {
		entry.Cards = append(entry.Cards, cardRef{ID: string(c.ID), Name: c.Name, Version: c.Version})
	}
	vs := append(loadVersions(s.st), entry)
	slices.SortStableFunc(vs, func(a, b versionEntry) int { return int(a.Revision - b.Revision) })
	if len(vs) > maxVersions {
		vs = vs[len(vs)-maxVersions:]
	}
	_ = s.st.Save(store.Versions, vs)
	for _, key := range ps.Drafts {
		d, _ := loadDraft(s.st, key)
		if d == nil {
			continue
		}
		if id := savedID(set, d); id != "" && d.Saved != id {
			d.Saved = id
			_ = s.st.Save(store.Card(key), d)
		}
	}
	if len(ps.Proposals) > 0 {
		all := loadProposals(s.st)
		for i := range all.Items {
			if slices.Contains(ps.Proposals, all.Items[i].ID) {
				all.Items[i].Status = "applied"
			}
		}
		_ = s.st.Save(store.Proposals, all)
	}
}
