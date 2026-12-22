package app

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/persona-cards/internal/cards"
	"github.com/nwverse/persona-extensions/extensions/persona-cards/internal/clean"
	"github.com/nwverse/persona-extensions/extensions/persona-cards/internal/i18n"
	"github.com/nwverse/persona-extensions/extensions/persona-cards/internal/store"
	"github.com/nwverse/persona-extensions/extensions/persona-cards/internal/weigh"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// minNewLines is how many new lines "my voice" needs before the weekly pass asks the model about them.
const minNewLines = 30

// weekly is the schedule job: read what is new since the watermarks and turn it into proposals. It never changes a
// card: proposals wait for the owner in personacards_proposals and on the page.
func (p *Plugin) weekly(ctx context.Context, _ *ext.Hub, params wire.ScheduleRunParams) (wire.ScheduleRunResult, error) {
	s, err := p.state()
	if err != nil {
		return wire.ScheduleRunResult{}, err
	}
	n, err := p.findProposals(ctx, s)
	if err != nil {
		p.logf("weekly: %v", err)
		return wire.ScheduleRunResult{}, err
	}
	p.logf("weekly: %d new proposals", n)
	return wire.ScheduleRunResult{}, nil
}

// baseline says whether the owner ever started: a scan ran or a draft exists. Without one the weekly pass reads
// nothing (installing the extension changes nothing for someone who never uses it).
func baseline(st *store.Store) bool {
	if loadWatermarks(st).FirstScan.IsZero() {
		for _, k := range cards.Keys {
			if d, _ := loadDraft(st, k); d != nil {
				return true
			}
		}
		return false
	}
	return true
}

// currentRules are the lines of a card as it stands: the saved card's rules when it was saved, else the draft's,
// along with the saved hub card id when one exists.
func currentRules(ctx context.Context, s state, key string) ([]string, *cards.Draft, string) {
	d, _ := loadDraft(s.st, key)
	text, sid := "", ""
	if d != nil {
		text = d.Text()
		if s.styleOK && s.granted["style.read"] {
			if set, err := styleCurrent(ctx, s.hub, 0); err == nil {
				if id := savedID(set, d); id != "" {
					sid = id
					for _, c := range set.Cards {
						if string(c.ID) == id {
							text = c.Rules
						}
					}
				}
			}
		}
	}
	var out []string
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "- "))
		if line != "" {
			out = append(out, line)
		}
	}
	return out, d, sid
}

// findProposals is one incremental pass over new history (at most a third of the first scan's batches).
func (p *Plugin) findProposals(ctx context.Context, s state) (int, error) {
	if !baseline(s.st) || !s.granted["models"] {
		return 0, nil
	}
	now := p.now()
	wm := loadWatermarks(s.st)
	rep := &scanReport{}
	scrub := scrubberFor(ctx, s)
	all := loadProposals(s.st)
	added := 0
	since := wm.LastScan
	if since.IsZero() {
		since = now.AddDate(0, -1, 0)
	}
	if s.granted["assistant.read"] {
		msgs, err := collectToOwner(ctx, s, since, &wm, true, rep)
		if err != nil {
			return 0, err
		}
		budget := max(1, s.cfg.MaxBatches/3)
		items, _, err := classify(ctx, s, scrub, msgs, budget, rep)
		if err != nil {
			return 0, err
		}
		var ev toOwnerEvidence
		_ = s.st.Load(store.Evidence(cards.ToOwner), &ev)
		for i := range items {
			items[i].New = true
		}
		var old []weigh.Item
		for _, it := range ev.Items {
			it.New = false
			if t, err := time.Parse(time.DateOnly, it.Date); err == nil && now.Sub(t) < 180*24*time.Hour {
				old = append(old, it)
			}
		}
		if hasStyle(items) {
			existing, _, _ := currentRules(ctx, s, cards.ToOwner)
			groups, _, _, err := group(ctx, s, scrub, append(old, items...), existing, "")
			if err != nil {
				return 0, err
			}
			out := weigh.Decide(groups, weigh.DefaultPolicy(now))
			for _, r := range out.Rules {
				if !hasNew(r.Items) {
					continue
				}
				pr := proposal{Card: cards.ToOwner, Kind: "add", Rule: ruleOf(r), Created: now, Status: "pending", LongTerm: newLongTerm(r.Items)}
				switch {
				case r.Existing >= 0:
					continue // the card already says it
				case r.Against >= 0 && r.Against < len(existing):
					pr.Kind, pr.Replaces = "change", existing[r.Against]
				}
				if addProposal(&all, pr, now) {
					added++
				}
			}
		}
		ev.Items = trimItems(append(old, items...))
		if err := s.st.Save(store.Evidence(cards.ToOwner), ev); err != nil {
			return added, err
		}
	}
	if s.cfg.readChats() && s.granted["kb.read"] && s.granted["sent.read"] {
		lines, err := collectAsOwner(ctx, s, since, &wm, true, rep)
		if err != nil {
			return added, err
		}
		bySetting, _ := sampleLines(scrub, lines)
		for _, key := range cards.Outward {
			tier := cards.TierOf(key)
			sample := bySetting[tier]
			if len(sample) < minNewLines {
				continue
			}
			existing, d, _ := currentRules(ctx, s, key)
			if d == nil {
				continue // this setting's card was never drafted
			}
			out, _, err := describeVoice(ctx, s, tier, stratified(sample), profilesOf(sample), existing)
			if err != nil {
				return added, err
			}
			rules, _ := verifyTraits(scrub, out, sample, tier)
			for _, r := range rules {
				if r.Days < 2 || saysAlready(existing, r.Text) {
					continue // a new trait needs quotes from two different days
				}
				if addProposal(&all, proposal{Card: key, Kind: "add", Rule: r, Created: now, Status: "pending"}, now) {
					added++
				}
			}
			var ev asOwnerEvidence
			_ = s.st.Load(store.Evidence(key), &ev)
			ev.Lines = append(sample, ev.Lines...)
			if len(ev.Lines) > maxSampleLines {
				ev.Lines = ev.Lines[:maxSampleLines]
			}
			ev.Profiles = profilesOf(ev.Lines)
			_ = s.st.Save(store.Evidence(key), ev)
		}
	}
	wm.LastWeekly = now
	if err := s.st.Save(store.Watermarks, wm); err != nil {
		return added, err
	}
	return added, s.st.Save(store.Proposals, all)
}

func hasStyle(items []weigh.Item) bool {
	return slices.ContainsFunc(items, func(it weigh.Item) bool { return it.Label != weigh.None && it.Label != weigh.ContentComplaint })
}

func hasNew(items []weigh.Item) bool {
	return slices.ContainsFunc(items, func(it weigh.Item) bool { return it.New })
}

func newLongTerm(items []weigh.Item) bool {
	return slices.ContainsFunc(items, func(it weigh.Item) bool { return it.New && it.LongTerm() })
}

// saysAlready says whether an existing rule line already contains the rule's text.
func saysAlready(existing []string, rule string) bool {
	n := clean.Normalize(rule)
	return slices.ContainsFunc(existing, func(e string) bool { return strings.Contains(clean.Normalize(e), n) })
}

// proposalKey identifies a proposal across weeks: the card and the rule's normalized text and scope.
func proposalKey(pr proposal) string {
	return pr.Card + "|" + ruleID(pr.Rule.Text, pr.Rule.Surface, pr.Rule.Language, pr.Rule.Setting)
}

// addProposal adds pr unless the same rule is already pending or accepted, or was declined in the last 30 days
// (a new explicit long-term instruction brings it back).
func addProposal(all *proposals, pr proposal, now time.Time) bool {
	pr.Key = proposalKey(pr)
	for _, old := range all.Items {
		if old.Key != pr.Key {
			continue
		}
		switch old.Status {
		case "pending", "accepted":
			return false
		case "declined":
			if now.Sub(old.Decided) < declineQuiet && !pr.LongTerm {
				return false
			}
		}
	}
	pr.ID = "p" + shortHash(pr.Key + now.Format(time.RFC3339Nano))[:8]
	all.Items = append(all.Items, pr)
	if len(all.Items) > 200 {
		all.Items = all.Items[len(all.Items)-200:]
	}
	return true
}

func pendingProposals(all proposals) []proposal {
	var out []proposal
	for _, pr := range all.Items {
		if pr.Status == "pending" {
			out = append(out, pr)
		}
	}
	return out
}

// reopenProposals puts the proposals of a save the owner did not allow back to pending.
func reopenProposals(st *store.Store, ids []string) {
	if len(ids) == 0 {
		return
	}
	all := loadProposals(st)
	for i := range all.Items {
		if slices.Contains(ids, all.Items[i].ID) && all.Items[i].Status == "accepted" {
			all.Items[i].Status, all.Items[i].ApprovalID = "pending", ""
		}
	}
	_ = st.Save(store.Proposals, all)
}

type proposalsArgs struct {
	Action string   `json:"action"`
	IDs    []string `json:"ids"`
	Scope  string   `json:"scope"`
}

// toolProposals is personacards_proposals.
func (p *Plugin) toolProposals(ctx context.Context, s state, raw json.RawMessage, _ string) (string, error) {
	var a proposalsArgs
	if err := decodeArgs(raw, &a); err != nil {
		return "", err
	}
	p.refreshPending(ctx, s)
	switch strings.TrimSpace(a.Action) {
	case "", "list":
		return listProposals(s), nil
	case "refresh":
		n, err := p.refreshNow(ctx, s)
		if err != nil {
			return "", err
		}
		return s.t("proposals_refreshed", i18n.Args{"n": fmt.Sprint(n)}) + "\n\n" + listProposals(s), nil
	case "decline":
		return declineProposals(p, s, a.IDs)
	case "accept":
		return p.acceptProposals(ctx, s, a.IDs, a.Scope)
	}
	return "", coded("invalid_params", "action is list, accept, decline or refresh")
}

// refreshNow runs the weekly pass now, bounded by the tool call: a long pass keeps running and its proposals
// appear in the next list.
func (p *Plugin) refreshNow(ctx context.Context, s state) (int, error) {
	p.mu.Lock()
	if p.refresh != nil {
		select {
		case <-p.refresh.done:
			p.refresh = nil
		default:
			p.mu.Unlock()
			return 0, coded("busy", s.t("refresh_running"))
		}
	}
	job := &scanJob{done: make(chan struct{})}
	p.refresh = job
	p.mu.Unlock()
	var n int
	go func() {
		defer close(job.done)
		var err error
		n, err = p.findProposals(s.ctx, s)
		job.mu.Lock()
		job.err = err
		job.mu.Unlock()
	}()
	select {
	case <-job.done:
		_, err, _ := job.snapshot()
		return n, err
	case <-time.After(scanWait):
		return 0, nil
	case <-ctx.Done():
		return 0, ctx.Err()
	}
}

func listProposals(s state) string {
	pending := pendingProposals(loadProposals(s.st))
	if len(pending) == 0 {
		return s.t("proposals_none")
	}
	var b strings.Builder
	b.WriteString(s.t("proposals_head", i18n.Args{"n": fmt.Sprint(len(pending))}) + "\n")
	for _, pr := range pending {
		name := cards.NameOf(pr.Card, s.lang)
		line := s.t("proposal_add", i18n.Args{"card": name, "rule": cards.Line(pr.Rule, s.lang)})
		if pr.Kind == "change" {
			line = s.t("proposal_change", i18n.Args{"card": name, "rule": cards.Line(pr.Rule, s.lang), "old": pr.Replaces})
		}
		b.WriteString("- [" + pr.ID + "] " + line + "\n")
		for _, q := range pr.Rule.Quotes {
			b.WriteString("  " + quoteLine(s.lang, q) + "\n")
		}
	}
	b.WriteString("\n" + s.t("proposals_next"))
	return b.String()
}

func declineProposals(p *Plugin, s state, ids []string) (string, error) {
	if len(ids) == 0 {
		return "", coded("invalid_params", "ids are required")
	}
	all := loadProposals(s.st)
	n := 0
	for i := range all.Items {
		if slices.Contains(ids, all.Items[i].ID) && all.Items[i].Status == "pending" {
			all.Items[i].Status, all.Items[i].Decided = "declined", p.now()
			n++
		}
	}
	if err := s.st.Save(store.Proposals, all); err != nil {
		return "", err
	}
	return s.t("proposals_declined", i18n.Args{"n": fmt.Sprint(n)}), nil
}

// acceptProposals writes the accepted rules into each card's text (a new line, or the line it replaces) and asks the
// owner to allow the new versions with one style.propose.
func (p *Plugin) acceptProposals(ctx context.Context, s state, ids []string, scope string) (string, error) {
	if len(ids) == 0 {
		return "", coded("invalid_params", "ids are required")
	}
	if !s.styleOK || !s.granted["style.write"] {
		return "", coded("unsupported", s.t("no_style"))
	}
	all := loadProposals(s.st)
	var picked []proposal
	for _, pr := range all.Items {
		if slices.Contains(ids, pr.ID) && pr.Status == "pending" {
			picked = append(picked, pr)
		}
	}
	if len(picked) == 0 {
		return "", coded("not_found", s.t("proposals_unknown"))
	}
	scope = strings.TrimSpace(scope)
	var edits []cardEdit
	var summary []string
	acceptedRules := map[string]string{}
	for _, key := range cards.Keys {
		lines, d, sid := currentRules(ctx, s, key)
		if d == nil {
			continue
		}
		touched := false
		for _, pr := range picked {
			if pr.Card != key {
				continue
			}
			line := cards.Line(pr.Rule, s.lang)
			if scope != "" {
				line += s.t("scope_only", i18n.Args{"scope": scope})
			}
			lines = placeRule(s.lang, lines, line, pr.Replaces)
			summary = append(summary, clean.Clip(pr.Rule.Text, 60))
			touched = true
		}
		if !touched {
			continue
		}
		text := "- " + strings.Join(lines, "\n- ")
		if cards.IsOutward(key) {
			title := cards.BaselineTitle(key, s.lang)
			text = strings.ReplaceAll(text, "- "+title, title)
		}
		if len([]rune(text)) > cards.MaxRulesRunes {
			return "", coded("too_long", s.t("rules_too_long"))
		}
		targetID := key
		if sid != "" {
			targetID = sid
		}
		edits = append(edits, cardEdit{ID: targetID, Rules: text})
		acceptedRules[key] = text
	}
	if len(edits) == 0 {
		return "", coded("not_found", s.t("proposals_no_card"))
	}
	reason := s.t("proposal_reason", i18n.Args{"rules": strings.Join(summary, s.t("list_sep"))})
	pickedIDs := make([]string, 0, len(picked))
	for _, pr := range picked {
		pickedIDs = append(pickedIDs, pr.ID)
	}
	text, approvalID, err := p.proposeSave(ctx, s, saveArgs{Cards: edits, Reason: clean.Clip(reason, 500)}, pickedIDs)
	if err != nil {
		return "", err
	}
	for key, rules := range acceptedRules {
		if d, _ := loadDraft(s.st, key); d != nil {
			if trimmed := strings.TrimSpace(rules); d.RulesText != trimmed {
				d.RulesText = trimmed
				_ = s.st.Save(store.Card(key), d)
			}
		}
	}
	all = loadProposals(s.st)
	for i := range all.Items {
		if slices.Contains(pickedIDs, all.Items[i].ID) && all.Items[i].Status == "pending" {
			all.Items[i].Status, all.Items[i].ApprovalID, all.Items[i].Decided = "accepted", approvalID, p.now()
		}
	}
	_ = s.st.Save(store.Proposals, all)
	return text, nil
}

// placeRule puts a rule line into a card's lines: in place of the line it replaces, else before the outward
// baseline, else at the end.
func placeRule(l i18n.Lang, lines []string, line, replaces string) []string {
	if replaces != "" {
		for i, old := range lines {
			if strings.Contains(clean.Normalize(old), clean.Normalize(replaces)) {
				lines[i] = line
				return lines
			}
		}
	}
	for _, key := range cards.Outward {
		if i := slices.Index(lines, cards.BaselineTitle(key, l)); i >= 0 {
			return slices.Insert(lines, i, line)
		}
	}
	return append(lines, line)
}
