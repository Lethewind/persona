package signals

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/prompts"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/verify"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/voice"
)

// The correction ledger: the user's messages in S1, S2 and S3, screened by word lists, judged by the
// model (a correction of the AI? about which known entry, in any facet, or which new issue?). A correction later
// than its entry's Effective time by more than RecurAfter is a recurrence. New issues of one kind seen ≥2 times in
// ≥2 sessions become a ① entry; with K8 on it is stable at once and goes into exit A at the next compile. With no
// hand-written memory and no entries the ledger works the same: every correction is a new issue.

// RecurAfter: a correction within this time after the entry took effect is the same turn, not a recurrence.
const RecurAfter = 10 * time.Minute

const (
	judgeBatch   = 8
	catalogueMax = 220
	memoryPrefix = "memory:"
)

type ledger struct {
	o     *Options
	st    *store.State
	sd    *side
	day   string
	found []entry.Correction // the day's corrections, kept before or now: the screen's correction signals
	fresh map[string]bool    // corrections kept by this run
	mems  map[string]time.Time

	// Content-free diagnostic byte count of messages produced by g.userMsgs(). Never persisted.
	userOwnBytes int
}

// shortCorrectionRunes: a reply of the user's to the AI this short goes to the correction judge whatever its words
// (short-reply pass): "？？？", "又来了", "不是这个" carry no word of the list, and were
// missed before 0.2.0-beta.38. A bare agreement ("好", "ok") is no correction and is not sent.
const shortCorrectionRunes = 40

// shortReply: a short message answering an AI line or a card, not only agreement or "go on". Punctuation alone
// ("？？？") is a reply too: exasperation, not agreement.
func shortReply(m msg) bool {
	t := strings.TrimSpace(m.Text)
	if m.Prior == "" || t == "" || utf8.RuneCountInString(t) > shortCorrectionRunes {
		return false
	}
	q := norm.Q(t)
	return q == "" || !voice.Agreement(t) && !goOn.MatchString(q)
}

// goOn is a reply that only lets the AI go on ("好的继续", "continue").
var goOn = regexp.MustCompile(`^(好的?|行|可以|嗯+|ok|okay)?(继续|接着(做|来)?|开始吧?|go ?on|continue|proceed)(吧|呀|啊|干)?$`)

func corrID(m msg) string {
	return "c-" + hash(m.Session, fmt.Sprint(m.Seq), m.At.UTC().Format(time.RFC3339), m.Text)[:10]
}

// refusedKey identifies a refused correction candidate using only metadata (session, seq, timestamp)
// with zero bytes derived from m.Text, so the persisted refused key cannot be dictionary-inverted.
func refusedKey(m msg) string {
	return "r-" + hash(m.Session, fmt.Sprint(m.Seq), m.At.UTC().Format(time.RFC3339))[:10]
}

// msgBytes sums the text and prior-context byte lengths of messages returned
// by g.userMsgs() without duplicating message filtering logic.
func msgBytes(msgs []msg) int {
	total := 0
	for _, m := range msgs {
		total += len(m.Text) + len(m.Prior)
	}
	return total
}

func (l *ledger) run(ctx context.Context, g *gathered, res *Result) error {
	msgs := g.userMsgs()
	res.UserMsgs = len(msgs)
	l.userOwnBytes = msgBytes(msgs)
	now := l.o.now().UTC().Format(time.RFC3339)
	l.mems = map[string]time.Time{}
	for _, m := range g.Memories {
		if _, ok := l.sd.MemorySeen[m.Name]; !ok {
			l.sd.MemorySeen[m.Name] = now
		}
		l.mems[m.Name] = m.Created
	}
	kept := map[string]int{}
	for i, c := range l.st.Corrections {
		kept[c.ID] = i
	}
	var cand []msg
	for _, m := range msgs {
		id := corrID(m)
		rk := refusedKey(m)
		if i, ok := kept[id]; ok {
			l.found = append(l.found, l.st.Corrections[i])
			l.clearRefused(rk)
			continue
		}
		if l.isRefusedPending(rk) || match(entry.SigCorrection, m.Text, l.sd.Words) != "" || shortReply(m) {
			cand = append(cand, m)
		}
	}
	res.Screened = len(cand)
	if l.o.Model == nil || len(cand) == 0 {
		return nil
	}
	cat := l.catalogue(g)
	var batches [][]msg
	for i := 0; i < len(cand); i += judgeBatch {
		batches = append(batches, cand[i:min(i+judgeBatch, len(cand))])
	}
	// With Workers > 1 the initial batches are judged at once against a single pre-pass snapshot of open
	// issues; any split sub-batches reuse that same snapshot so parallel batches see a consistent view.
	multipleBatches := len(batches) >= 2
	answers := make([][]verdict, len(batches))
	errs := make([]error, len(batches))
	var parallelIssues []openIssue
	if l.o.Workers > 1 {
		parallelIssues = l.openIssuesSnapshot()
		l.o.unlocked(func() {
			parallel(ctx, l.o.Workers, len(batches), func(i int) {
				answers[i], errs[i] = l.judgeWithIssues(ctx, cat, parallelIssues, batches[i], multipleBatches)
			})
		})
	}
	for bi, batch := range batches {
		if err := ctx.Err(); err != nil {
			return err
		}
		issues := parallelIssues
		if l.o.Workers <= 1 {
			issues = l.openIssuesSnapshot()
		}
		first := true
		batchRefused, batchUnreadable := 0, 0
		calls, err := model.SplitOn(batch, model.SplitPolicy{MinBatch: 1}, func(sub []msg) error {
			var verdicts []verdict
			var jerr error
			if first && l.o.Workers > 1 {
				first = false
				verdicts, jerr = answers[bi], errs[bi]
			} else {
				first = false
				if err := ctx.Err(); err != nil {
					return err
				}
				verdicts, jerr = l.judgeWithIssues(ctx, cat, issues, sub, multipleBatches)
			}
			if jerr != nil {
				return jerr
			}
			for _, m := range sub {
				l.clearRefused(refusedKey(m))
			}
			for _, v := range verdicts {
				if v.I < 0 || v.I >= len(sub) || !v.Correction {
					continue
				}
				c := l.keep(sub[v.I], v, cat)
				if c.Demoted {
					reason := c.DemoteReason
					if reason == "" {
						reason = "non_owner_quote"
					}
					if res.DemotedCorrectionsByReason == nil {
						res.DemotedCorrectionsByReason = map[string]int{}
					}
					res.DemotedCorrectionsByReason[reason]++
				} else {
					res.Corrections++
					if c.Recurrence {
						res.Recurrences++
					}
				}
			}
			return nil
		}, func(sub []msg, cause string, outcome model.SplitOutcome, rerr error) {
			if cause == model.SplitCauseUnreadable {
				batchUnreadable++
			} else {
				batchRefused++
				res.RefusedBatches++
			}
			res.Refusals = append(res.Refusals, l.failureRecord(sub, cause, outcome, rerr))
			if outcome == model.SplitOutcomeSkipped {
				if cause != model.SplitCauseUnreadable {
					res.RefusedSkipped += len(sub)
				}
				for _, m := range sub {
					l.recordUnjudged(m, cause, rerr, now)
				}
			}
		})
		if batchRefused > 0 || batchUnreadable > 0 {
			res.SplitCalls += calls
			l.o.logf("signals: correction judge split tree: calls=%d refused=%d unreadable=%d", calls, batchRefused, batchUnreadable)
		}
		if errors.Is(err, model.ErrPaused) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			// The hub held the model past the call's wait: the day's signals stop here and the day stays open; what
			// was kept is kept (a correction is kept once, by its id) and the rest is judged on the next pass.
			return err
		}
		if err != nil {
			l.o.logf("signals: correction judge: %v", err)
			continue
		}
	}
	if res.Corrections > 0 {
		// Held (model_paused): the grouping is upkeep over every open issue, made again with the next correction.
		if err := l.groupIssues(ctx); err != nil && !errors.Is(err, model.ErrPaused) {
			l.o.logf("signals: issue grouping: %v", err)
		}
	}
	res.NewEntries = append(res.NewEntries, l.fileIssues()...)
	return nil
}

func (l *ledger) isRefusedPending(id string) bool {
	if l.sd == nil || len(l.sd.Refused) == 0 {
		return false
	}
	_, ok := l.sd.Refused[id]
	return ok
}

func (l *ledger) clearRefused(id string) {
	if l.sd == nil || len(l.sd.Refused) == 0 {
		return
	}
	delete(l.sd.Refused, id)
	if len(l.sd.Refused) == 0 {
		l.sd.Refused = nil
	}
}

func (l *ledger) recordUnjudged(m msg, cause string, err error, now string) {
	if l.sd.Refused == nil {
		l.sd.Refused = map[string]*RefusedCandidate{}
	}
	rk := refusedKey(m)
	models := model.SplitModels(err)
	reason := cut(verify.Redact(model.SplitReason(cause, err)), 160)
	recCause := ""
	if cause == model.SplitCauseUnreadable {
		recCause = store.RefusalCauseUnreadable
	}
	l.sd.Refused[rk] = &RefusedCandidate{
		ID:         rk,
		Day:        l.day,
		Session:    m.Session,
		Seq:        m.Seq,
		At:         m.At.UTC().Format(time.RFC3339),
		Models:     models,
		Reason:     reason,
		Cause:      recCause,
		RecordedAt: now,
	}
	l.o.logf("signals: correction judge %s single candidate %s (%s seq %d, models=%v): %s",
		cause, rk, m.Session, m.Seq, models, reason)
}

func (l *ledger) failureRecord(sub []msg, cause string, outcome model.SplitOutcome, err error) store.Refusal {
	reason := cut(verify.Redact(model.SplitReason(cause, err)), 160)
	r := store.Refusal{
		Step:   "signals_correct",
		Day:    l.day,
		Lines:  len(sub),
		Reason: reason,
	}
	if cause == model.SplitCauseUnreadable {
		r.Cause = store.RefusalCauseUnreadable
	}
	if outcome == model.SplitOutcomeSkipped {
		r.Outcome = store.RefusalSkipped
	} else {
		r.Outcome = store.RefusalSplit
	}
	if len(sub) > 0 {
		sameRef := true
		for _, m := range sub[1:] {
			if m.Ref != sub[0].Ref {
				sameRef = false
				break
			}
		}
		if sameRef {
			r.Unit = sub[0].Ref
			r.Name = sub[0].Session
			r.From, r.To = sub[0].Seq, sub[len(sub)-1].Seq
		} else {
			r.Unit = "signals/" + l.day
			r.Name = "signals_correct"
			r.From, r.To = 1, len(sub)
		}
	}
	return r
}

const groupMax = 200 // issues shown to the grouping call: the filed ones and the newest open ones

// groupIssues asks the model once which issues ask for the same change, and merges them: the judge names issues one
// batch at a time and gives the same kind of problem different keys. A group with a filed issue keeps that one (and
// its entry's text); otherwise the group's text replaces the members'.
func (l *ledger) groupIssues(ctx context.Context) error {
	var keys []string
	for k, is := range l.sd.Issues {
		if is.Text != "" {
			keys = append(keys, k)
		}
	}
	if len(keys) < 2 {
		return nil
	}
	sort.Slice(keys, func(i, j int) bool {
		a, b := l.sd.Issues[keys[i]], l.sd.Issues[keys[j]]
		if (a.Entry != "") != (b.Entry != "") {
			return a.Entry != ""
		}
		if a.First != b.First {
			return a.First > b.First
		}
		return keys[i] < keys[j]
	})
	if len(keys) > groupMax {
		keys = keys[:groupMax]
	}
	type inIssue struct {
		Key   string `json:"key"`
		Text  string `json:"text"`
		Count int    `json:"count"`
	}
	in := struct {
		Language string    `json:"language"`
		UserWord string    `json:"user_word"`
		Issues   []inIssue `json:"issues"`
	}{Language: l.o.Lang, UserWord: norm.UserWord(l.o.Lang)}
	for _, k := range keys {
		in.Issues = append(in.Issues, inIssue{Key: k, Text: l.sd.Issues[k].Text, Count: len(l.sd.Issues[k].Corrections)})
	}
	user, _ := json.Marshal(in)
	resp, err := l.o.Model.Complete(ctx, model.Request{Step: "signals_issues", Tier: l.o.Tier, System: prompts.Issues,
		User: string(user), MaxTokens: 4000, Schema: prompts.IssuesSchema})
	if err != nil {
		return err
	}
	var out struct {
		Groups []struct {
			Key     string   `json:"key"`
			Members []string `json:"members"`
			Text    string   `json:"text"`
		} `json:"groups"`
	}
	if err := json.Unmarshal([]byte(resp.Text), &out); err != nil {
		return fmt.Errorf("answer: %w", err)
	}
	for _, g := range out.Groups {
		l.merge(g.Key, g.Members, strings.TrimSpace(g.Text))
	}
	return nil
}

// merge folds a group of issues into one.
func (l *ledger) merge(key string, members []string, text string) {
	var group []string
	for _, m := range append([]string{key}, members...) {
		if l.sd.Issues[m] != nil && !slices.Contains(group, m) {
			group = append(group, m)
		}
	}
	if len(group) < 2 {
		return
	}
	keep := group[0]
	filed := 0
	for _, m := range group {
		if l.sd.Issues[m].Entry != "" {
			filed++
			if filed == 1 {
				keep = m
			}
		}
	}
	if filed > 1 {
		return // two filed issues are two entries: merging them belongs to the curator, not the ledger
	}
	into := l.sd.Issues[keep]
	if into.Entry == "" && text != "" {
		into.Text = text
	}
	moved := map[string]bool{}
	for _, m := range group {
		if m == keep {
			continue
		}
		is := l.sd.Issues[m]
		for _, c := range is.Corrections {
			if !slices.Contains(into.Corrections, c) {
				into.Corrections = append(into.Corrections, c)
			}
			moved[c] = true
		}
		for _, s := range is.Sessions {
			if !slices.Contains(into.Sessions, s) {
				into.Sessions = append(into.Sessions, s)
			}
		}
		if is.First < into.First {
			into.First = is.First
		}
		delete(l.sd.Issues, m)
	}
	for i := range l.st.Corrections {
		c := &l.st.Corrections[i]
		if moved[c.ID] {
			c.Issue = keep
			if into.Entry != "" && c.Entry == "" {
				c.Entry = into.Entry
			}
		}
	}
}

type catItem struct {
	ID    string `json:"id"`
	Facet string `json:"facet"`
	Text  string `json:"text"`
}

// catalogue is what a correction may be about: the user's ① entries first, then the other facets' entries by
// weight, then the hand-written memory (when the hub gives it). It may be empty.
func (l *ledger) catalogue(g *gathered) []catItem {
	var out []catItem
	add := func(e *entry.Entry) {
		if len(out) < catalogueMax {
			out = append(out, catItem{ID: e.ID, Facet: string(e.Facet), Text: cut(e.Shown(), 100)})
		}
	}
	var rest []*entry.Entry
	for _, e := range l.st.Entries {
		if !e.Live() || e.IsSensitive() {
			continue
		}
		rest = append(rest, e)
	}
	sort.Slice(rest, func(i, j int) bool {
		wi, wj := weight(rest[i]), weight(rest[j])
		if (rest[i].Facet == entry.Interaction) != (rest[j].Facet == entry.Interaction) {
			return rest[i].Facet == entry.Interaction
		}
		if wi != wj {
			return wi > wj
		}
		return rest[i].ID < rest[j].ID
	})
	for _, e := range rest {
		add(e)
	}
	for _, m := range g.Memories {
		text := m.Description
		if text == "" {
			text = m.Name
		}
		out = append(out, catItem{ID: memoryPrefix + m.Name, Facet: "memory", Text: cut(text, 120)})
	}
	return out
}

func weight(e *entry.Entry) int { return e.Count * max(1, len(e.Kinds)) }

type verdict struct {
	I          int    `json:"i"`
	Correction bool   `json:"correction"`
	Target     string `json:"target"`
	IssueKey   string `json:"issue_key"`
	IssueText  string `json:"issue_text"`
	Sensitive  string `json:"sensitive"`
}

type openIssue struct {
	Key  string `json:"key"`
	Text string `json:"text"`
}

func (l *ledger) openIssuesSnapshot() []openIssue {
	if l.sd == nil || len(l.sd.Issues) == 0 {
		return nil
	}
	keys := make([]string, 0, len(l.sd.Issues))
	for k := range l.sd.Issues {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]openIssue, 0, len(keys))
	for _, k := range keys {
		out = append(out, openIssue{Key: k, Text: l.sd.Issues[k].Text})
	}
	return out
}

func (l *ledger) judge(ctx context.Context, cat []catItem, batch []msg) ([]verdict, error) {
	return l.judgeWithIssues(ctx, cat, l.openIssuesSnapshot(), batch, false)
}

func (l *ledger) judgeWithIssues(ctx context.Context, cat []catItem, issues []openIssue, batch []msg, multiple bool) ([]verdict, error) {
	type inMsg struct {
		I      int    `json:"i"`
		Source string `json:"source"`
		Prior  string `json:"prior"`
		Text   string `json:"text"`
	}
	in := struct {
		Language   string      `json:"language"`
		UserWord   string      `json:"user_word"`
		Catalogue  []catItem   `json:"catalogue"`
		OpenIssues []openIssue `json:"open_issues"`
		Messages   []inMsg     `json:"messages"`
	}{Language: l.o.Lang, UserWord: norm.UserWord(l.o.Lang), Catalogue: cat, OpenIssues: issues}
	for i, m := range batch {
		src := "chat"
		if m.Card {
			src = "card"
		}
		in.Messages = append(in.Messages, inMsg{I: i, Source: src, Prior: verify.Redact(m.Prior), Text: verify.Redact(cut(m.Text, 600))})
	}
	user, _ := json.Marshal(in)
	resp, err := l.o.Model.Complete(ctx, model.Request{Step: "signals_correct", Tier: l.o.Tier, System: prompts.Correct,
		User: string(user), MaxTokens: 3000, Schema: prompts.CorrectSchema, CacheSystem: model.BatchCache("signals_correct", multiple)})
	if err != nil {
		return nil, err
	}
	var out struct {
		Verdicts []verdict `json:"verdicts"`
	}
	if err := json.Unmarshal([]byte(resp.Text), &out); err != nil {
		var models []string
		if resp.Model != "" {
			models = []string{resp.Model}
		}
		return nil, &model.UnreadableOutputError{
			Message: "unparseable signals JSON: " + err.Error(),
			Models:  models,
		}
	}
	return out.Verdicts, nil
}

var keyClean = regexp.MustCompile(`[^a-z0-9]+`)

func issueKey(s string) string {
	return strings.Trim(keyClean.ReplaceAllString(strings.ToLower(s), "-"), "-")
}

// classifyCorrectionDemote checks whether a correction candidate m is a genuine
// owner-authored direct correction or must be downgraded to a normal observation
// (never silently dropped). Returns (demoteReason, authority, sessionClass).
func classifyCorrectionDemote(st *store.State, m msg) (string, entry.SpeakerAuthority, entry.SessionClass) {
	hint := st.QuoteHint(m.Ref)
	cls := m.SessionClass
	if !cls.Valid() {
		cls = hint.SessionClass
	}
	probe := entry.Evidence{
		Source:       m.Source,
		Ref:          m.Ref,
		Who:          entry.WhoSelf,
		Role:         "user",
		SessionClass: cls,
		Authority:    m.Authority,
	}
	if m.Relayed {
		return "relayed_quote", entry.AuthAutomatedDispatch, cls
	}
	if cls == entry.SessionScheduled || hint.SessionClass == entry.SessionScheduled {
		return "scheduled_session", entry.AuthAutomatedDispatch, cls
	}
	if cls == entry.SessionDispatchedTask || hint.SessionClass == entry.SessionDispatchedTask || hint.ByPersona {
		return "dispatched_session", entry.AuthAutomatedDispatch, cls
	}
	if entry.IsAutomatedOwnerQuote(probe, hint, entry.ProfileDefault) {
		return "automated_dispatch", entry.AuthAutomatedDispatch, cls
	}
	if !entry.IsOwnerQuote(probe, hint, entry.ProfileDefault) {
		return "non_owner_quote", entry.AuthAIInferred, cls
	}
	if cls == entry.SessionMetaDev {
		return "meta_dev_session", entry.AuthDirectSelfStatement, cls
	}
	return "", entry.AuthDirectSelfCorrection, cls
}

// keep records one correction: against an entry or a memory file (with its recurrence), or under an issue.
// Non-owner, relayed, or automated corrections are retained with Demoted=true and DemoteReason so they are
// never silently dropped and never promoted as direct owner corrections.
func (l *ledger) keep(m msg, v verdict, cat []catItem) entry.Correction {
	demoteReason, auth, cls := classifyCorrectionDemote(l.st, m)
	c := entry.Correction{
		ID:           corrID(m),
		At:           m.At.UTC().Format(time.RFC3339),
		Day:          l.day,
		Source:       m.Source,
		Ref:          m.Ref,
		Seq:          m.Seq,
		Quote:        verify.Redact(cut(m.Text, 500)),
		Prior:        verify.Redact(cut(m.Prior, 200)),
		SessionClass: cls,
		Authority:    auth,
		Relayed:      m.Relayed,
		Demoted:      demoteReason != "",
		DemoteReason: demoteReason,
	}
	sens := v.Sensitive
	if sens != "" && !slices.Contains(entry.Sensitives, sens) {
		sens = "" // kept whatever the category: the entry it makes is tagged (0.2.0-beta.40)
	}
	target := v.Target
	if !slices.ContainsFunc(cat, func(x catItem) bool { return x.ID == target }) {
		target = ""
	}
	if target == "" {
		key := issueKey(v.IssueKey)
		if key == "" {
			key = "unnamed-" + c.ID[2:8] // its own issue until the grouping puts it with others
		}
		is := l.sd.Issues[key]
		if is == nil {
			is = &Issue{Key: key, Text: strings.TrimSpace(v.IssueText), First: l.day, Sensitive: sens}
			l.sd.Issues[key] = is
		}
		if is.Text == "" {
			is.Text = strings.TrimSpace(v.IssueText)
		}
		is.Corrections = append(is.Corrections, c.ID)
		// Occasions are a session on a day: the assistant's own conversation is one long session over many days, and
		// the same complaint on another day is not the same exchange.
		if occ := m.Session + "@" + m.At.In(l.o.loc()).Format("2006-01-02"); !slices.Contains(is.Sessions, occ) {
			is.Sessions = append(is.Sessions, occ)
		}
		c.Issue = key
		target = is.Entry // an issue already filed counts against its entry
	}
	c.Entry = target
	if eff, ok := l.effective(target); ok && m.At.Sub(eff) > RecurAfter {
		c.Recurrence = true
	}
	l.st.Corrections = append(l.st.Corrections, c)
	l.found = append(l.found, c)
	if l.fresh == nil {
		l.fresh = map[string]bool{}
	}
	l.fresh[c.ID] = true
	return c
}

// effective is when an entry or a memory file took effect: the entry's Effective (set by the exits when it first went
// out); a memory file's creation time from the hub memory-read RPC, else when the plugin first saw it.
func (l *ledger) effective(target string) (time.Time, bool) {
	if target == "" {
		return time.Time{}, false
	}
	if name, ok := strings.CutPrefix(target, memoryPrefix); ok {
		if t := l.mems[name]; !t.IsZero() {
			return t, true
		}
		t, err := time.Parse(time.RFC3339, l.sd.MemorySeen[name])
		return t, err == nil
	}
	e := l.st.Entries[target]
	if e == nil || e.Effective == "" {
		return time.Time{}, false
	}
	t, err := time.Parse(time.RFC3339, e.Effective)
	return t, err == nil
}

// fileIssues makes a ① entry of every issue seen ≥2 times in ≥2 sessions, and counts later corrections of a filed
// issue on its entry. Returns the entries made.
func (l *ledger) fileIssues() []string {
	byID := map[string]*entry.Correction{}
	for i := range l.st.Corrections {
		byID[l.st.Corrections[i].ID] = &l.st.Corrections[i]
	}
	var made []string
	keys := make([]string, 0, len(l.sd.Issues))
	for k := range l.sd.Issues {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		is := l.sd.Issues[k]
		if is.Text == "" || len(is.Corrections) < 2 || len(uniq(append([]string(nil), is.Sessions...))) < 2 {
			continue
		}
		if l.o.Observe == nil {
			continue
		}
		e := &entry.Entry{Facet: entry.Interaction, Grain: entry.Action, Type: "correction", Text: is.Text,
			Impact: entry.Impact{Moment: "every_turn", Action: is.Text}, Flags: []string{"ledger:" + k}}
		e.AddCategory(is.Sensitive, entry.ByModel)
		var sessions []string
		hasDirectOwnerCorr := false
		demoteReason := ""
		for _, id := range is.Corrections {
			c := byID[id]
			if c == nil || (is.Entry != "" && !l.fresh[id]) {
				continue // filed before: only this run's corrections are a new sighting
			}
			cls := c.SessionClass
			hint := l.st.QuoteHint(c.Ref)
			if !cls.Valid() {
				cls = hint.SessionClass
			}
			auth := c.Authority
			ev := entry.Evidence{
				Source:       c.Source,
				Ref:          c.Ref,
				Day:          c.Day,
				Seq:          c.Seq,
				Who:          entry.WhoSelf,
				Role:         "user",
				Quote:        c.Quote,
				SessionClass: cls,
				Authority:    auth,
			}
			if ev.Quote == "" {
				continue // a quote not kept (before 0.2.0-beta.40, K13) is no evidence
			}
			demoted := c.Demoted || c.Relayed
			reason := c.DemoteReason
			if !demoted {
				if entry.IsAutomatedOwnerQuote(ev, hint, entry.ProfileDefault) {
					demoted = true
					reason = "automated_dispatch"
				} else if !entry.IsOwnerQuote(ev, hint, entry.ProfileDefault) {
					demoted = true
					reason = "non_owner_quote"
				} else if cls == entry.SessionMetaDev {
					demoted = true
					reason = "meta_dev_session"
				}
			}
			if demoted {
				if ev.Authority == "" || ev.Authority == entry.AuthDirectSelfCorrection {
					if reason == "meta_dev_session" {
						ev.Authority = entry.AuthDirectSelfStatement
					} else {
						ev.Authority = entry.AuthAutomatedDispatch
					}
				}
				if demoteReason == "" {
					demoteReason = reason
					if demoteReason == "" {
						demoteReason = "non_owner_quote"
					}
				}
			} else {
				if ev.Authority == "" {
					ev.Authority = entry.AuthDirectSelfCorrection
				}
				hasDirectOwnerCorr = true
			}
			e.Evidence = append(e.Evidence, ev)
			sessions = append(sessions, c.Ref+"#"+c.Day)
		}
		if len(e.Evidence) == 0 {
			continue
		}
		if !hasDirectOwnerCorr {
			// Downgrade to a normal observation instead of silently dropping:
			// never emit Type="correction", AuthDirectSelfCorrection, or K8 auto-Stable.
			e.Type = "observation"
			if demoteReason != "" {
				e.Flags = append(e.Flags, "demoted:"+demoteReason)
			}
		}
		if is.Entry == "" {
			e.Count, e.Sessions = len(e.Evidence), len(uniq(sessions))
			if hasDirectOwnerCorr && entry.On(l.st.Switches, entry.K8AutoEffective) {
				e.Status = entry.Stable // K8: takes effect at once; the weekly report says so and the user can undo
			}
		}
		id := l.o.Observe(e, l.o.Run)
		if id == "" {
			continue
		}
		if is.Entry == "" {
			made = append(made, id)
		}
		is.Entry = id
		for _, cid := range is.Corrections {
			if c := byID[cid]; c != nil && c.Entry == "" {
				c.Entry = id
			}
		}
	}
	return made
}

// SampleWeek picks up to 30 of a week's corrections at random for the check page (5.1 step 4), under
// State.Samples["corrections/<week>"]. The pick is the same for the same week and ledger.
func SampleWeek(st *store.State, week string, days []string) []string {
	var ids []string
	for _, c := range st.Corrections {
		if slices.Contains(days, c.Day) {
			ids = append(ids, c.ID)
		}
	}
	sort.Strings(ids)
	seed := int64(0)
	for _, b := range []byte(hash("corrections", week)[:12]) {
		seed = seed*31 + int64(b)
	}
	r := rand.New(rand.NewSource(seed))
	r.Shuffle(len(ids), func(i, j int) { ids[i], ids[j] = ids[j], ids[i] })
	if len(ids) > 30 {
		ids = ids[:30]
	}
	sort.Strings(ids)
	if st.Samples == nil {
		st.Samples = map[string][]string{}
	}
	st.Samples["corrections/"+week] = ids
	return ids
}
