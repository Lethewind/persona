package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona-extensions/extensions/persona-cards/internal/cards"
	"github.com/nwverse/persona-extensions/extensions/persona-cards/internal/clean"
	"github.com/nwverse/persona-extensions/extensions/persona-cards/internal/i18n"
	"github.com/nwverse/persona-extensions/extensions/persona-cards/internal/stats"
	"github.com/nwverse/persona-extensions/extensions/persona-cards/internal/store"
	"github.com/nwverse/persona-extensions/extensions/persona-cards/internal/weigh"
	"github.com/nwverse/persona/sdk/go/wire"
)

// Model call bounds.
const (
	batchSize       = 40
	classifyTimeout = 90
	draftTimeout    = 180
	maxGroupItems   = 300
	classifyWorkers = 3
)

// scanJob is one background scan (or proposals refresh).
type scanJob struct {
	done   chan struct{}
	mu     sync.Mutex
	report scanReport
	err    error
}

func (j *scanJob) snapshot() (scanReport, error, bool) {
	j.mu.Lock()
	defer j.mu.Unlock()
	select {
	case <-j.done:
		return j.report, j.err, true
	default:
		return j.report, nil, false
	}
}

func (j *scanJob) phase(p string) {
	j.mu.Lock()
	j.report.Phase = p
	j.mu.Unlock()
}

// startScan starts a scan unless one is running, which it returns instead.
func (p *Plugin) startScan(s state, months int, keys []string) *scanJob {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.job != nil {
		select {
		case <-p.job.done:
		default:
			return p.job
		}
	}
	job := &scanJob{done: make(chan struct{}), report: scanReport{Started: p.now(), Months: months, Phase: "starting", Cards: keys}}
	p.job = job
	go func() {
		defer close(job.done)
		err := p.runScan(s.ctx, s, job, months, keys)
		job.mu.Lock()
		job.err = err
		job.report.Finished = p.now()
		if err != nil {
			job.report.Phase = "failed"
			job.report.Error = err.Error()
		} else {
			job.report.Phase = "done"
		}
		rep := job.report
		job.mu.Unlock()
		if err := s.st.Save(store.Scan, rep); err != nil {
			p.logf("scan report: %v", err)
		}
	}()
	return job
}

// runScan drafts the cards named by keys from the last months of history. It counts into a report of its own and
// publishes it under the job's lock when it ends (a status call may read the job meanwhile). One card failing does
// not lose the other: its reason goes in the report, and the scan fails only when no card could be drafted.
func (p *Plugin) runScan(ctx context.Context, s state, job *scanJob, months int, keys []string) error {
	rep := &scanReport{Counts: map[string]int{}}
	defer func() {
		job.mu.Lock()
		job.report.Counts, job.report.Input, job.report.Output = rep.Counts, rep.Input, rep.Output
		job.mu.Unlock()
	}()
	if !s.granted["models"] {
		return errors.New(s.t("need_scope", i18n.Args{"scope": "models"}))
	}
	now := p.now()
	since := now.AddDate(0, -months, 0)
	wm := loadWatermarks(s.st)
	scrub := scrubberFor(ctx, s)
	use := func(u wire.ModelUsage) { rep.Input += u.InputTokens; rep.Output += u.OutputTokens }
	var drafts []*cards.Draft
	var failures []string
	if slices.Contains(keys, cards.ToOwner) {
		d, err := p.scanToOwner(ctx, s, job, scrub, since, now, &wm, rep, use)
		if err != nil {
			failures = append(failures, cards.NameOf(cards.ToOwner, s.lang)+": "+err.Error())
		} else {
			drafts = append(drafts, d)
		}
	}
	var tiers []string
	for _, k := range keys {
		if cards.IsOutward(k) {
			tiers = append(tiers, k)
		}
	}
	if len(tiers) > 0 {
		ds, err := p.scanOutward(ctx, s, job, scrub, since, now, &wm, rep, use, tiers)
		if err != nil {
			for _, k := range tiers {
				failures = append(failures, cards.NameOf(k, s.lang)+": "+err.Error())
			}
		}
		drafts = append(drafts, ds...)
	}
	if len(drafts) == 0 {
		return errors.New(strings.Join(failures, "; "))
	}
	if len(failures) > 0 {
		job.mu.Lock()
		job.report.Error = strings.Join(failures, "; ")
		job.mu.Unlock()
	}
	askQuestions(drafts, s.lang, rep.Counts["chats_reach_unknown"] > 0)
	for _, d := range drafts {
		if old, _ := loadDraft(s.st, d.Key); old != nil {
			d.Saved = old.Saved
		}
		if err := s.st.Save(store.Card(d.Key), d); err != nil {
			return err
		}
	}
	if wm.FirstScan.IsZero() {
		wm.FirstScan = now
	}
	wm.LastScan = now
	return s.st.Save(store.Watermarks, wm)
}

// scanToOwner drafts "to me" from what the owner said to Persona.
func (p *Plugin) scanToOwner(ctx context.Context, s state, job *scanJob, scrub *clean.Scrubber, since, now time.Time, wm *watermarks, rep *scanReport, use func(wire.ModelUsage)) (*cards.Draft, error) {
	if !s.granted["assistant.read"] {
		return nil, errors.New(s.t("need_scope", i18n.Args{"scope": "assistant.read"}))
	}
	job.phase("reading_conversations")
	msgs, err := collectToOwner(ctx, s, since, wm, false, rep)
	if err != nil {
		return nil, err
	}
	job.phase("classifying")
	items, usage, err := classify(ctx, s, scrub, msgs, s.cfg.MaxBatches, rep)
	use(usage)
	if err != nil {
		return nil, err
	}
	if err := s.st.Save(store.Evidence(cards.ToOwner), toOwnerEvidence{Items: trimItems(items)}); err != nil {
		return nil, err
	}
	job.phase("drafting_to_owner")
	d, usage, err := draftToOwner(ctx, s, scrub, items, now)
	use(usage)
	return d, err
}

// scanOutward drafts the outward cards named by tiers ("my voice · casual" and "· formal") from the lines the owner
// typed to other people, each card from its own setting's lines only.
func (p *Plugin) scanOutward(ctx context.Context, s state, job *scanJob, scrub *clean.Scrubber, since, now time.Time, wm *watermarks, rep *scanReport, use func(wire.ModelUsage), tiers []string) ([]*cards.Draft, error) {
	if !s.cfg.readChats() {
		return nil, errors.New(s.t("chats_off"))
	}
	for _, scope := range []string{"kb.read", "sent.read"} {
		if !s.granted[scope] {
			return nil, errors.New(s.t("need_scope", i18n.Args{"scope": scope}))
		}
	}
	job.phase("reading_chats")
	lines, err := collectAsOwner(ctx, s, since, wm, false, rep)
	if err != nil {
		return nil, err
	}
	job.phase("drafting_as_owner")
	ds, usage, err := draftOutward(ctx, s, scrub, lines, tiers, now, rep)
	use(usage)
	return ds, err
}

// trimItems keeps the newest maxEvidenceItems statements that are about style.
func trimItems(items []weigh.Item) []weigh.Item {
	var kept []weigh.Item
	for _, it := range items {
		if it.Label != weigh.None && it.Label != weigh.ContentComplaint {
			kept = append(kept, it)
		}
	}
	sort.SliceStable(kept, func(i, j int) bool { return kept[i].Date > kept[j].Date })
	if len(kept) > maxEvidenceItems {
		kept = kept[:maxEvidenceItems]
	}
	return kept
}

type classifyIn struct {
	ID   string `json:"id"`
	Date string `json:"date"`
	Said string `json:"said"`
	Prev string `json:"prev,omitempty"`
}

type classifyOut struct {
	Items []struct {
		ID          string `json:"id"`
		Label       string `json:"label"`
		Surface     string `json:"surface"`
		Language    string `json:"language"`
		Dimension   string `json:"dimension"`
		Generalizer bool   `json:"generalizer"`
		Emotional   bool   `json:"emotional"`
	} `json:"items"`
}

// classify labels the candidate statements (those with a style keyword), newest first, at most maxBatches batches
// of 40. Everything the model reads is scrubbed.
func classify(ctx context.Context, s state, scrub *clean.Scrubber, msgs []ownerMsg, maxBatches int, rep *scanReport) ([]weigh.Item, wire.ModelUsage, error) {
	var cands []ownerMsg
	for _, m := range msgs {
		if candidate(m.Text) {
			cands = append(cands, m)
		}
	}
	sort.SliceStable(cands, func(i, j int) bool { return cands[i].At.After(cands[j].At) })
	if most := maxBatches * batchSize; len(cands) > most {
		rep.count("candidates_over_budget", len(cands)-most)
		cands = cands[:most]
	}
	rep.count("candidates", len(cands))
	byID := map[string]ownerMsg{}
	var batches [][]classifyIn
	for i, m := range cands {
		id := fmt.Sprintf("c%d", i)
		byID[id] = m
		if i%batchSize == 0 {
			batches = append(batches, nil)
		}
		batches[len(batches)-1] = append(batches[len(batches)-1], classifyIn{ID: id, Date: m.Date, Said: scrub.Text(m.Text), Prev: scrub.Text(m.Prev)})
	}
	var (
		mu    sync.Mutex
		items []weigh.Item
		usage wire.ModelUsage
		first error
	)
	work := make(chan []classifyIn)
	var wg sync.WaitGroup
	for w := 0; w < classifyWorkers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for batch := range work {
				raw, _ := json.Marshal(batch)
				var out classifyOut
				u, err := completeJSON(ctx, s.hub, wire.ModelCompleteParams{
					System: classifySystem, Messages: []wire.ModelMessage{{Role: "user", Content: string(raw)}},
					MaxTokens: 4096, TimeoutSeconds: classifyTimeout, Label: "persona.classify", Models: s.cfg.CheapModels,
				}, classifySchema, &out)
				mu.Lock()
				addUsage(&usage, u)
				rep.count("batches", 1)
				if err != nil {
					if first == nil {
						first = err
					}
					mu.Unlock()
					continue
				}
				for _, o := range out.Items {
					m, ok := byID[o.ID]
					if !ok {
						continue
					}
					items = append(items, weigh.Item{
						ID: o.ID, Date: m.Date, Label: weigh.Label(o.Label), Generalizer: o.Generalizer, Emotional: o.Emotional,
						Text: scrub.Text(m.Text), Source: "persona_chat", Surface: o.Surface, Language: o.Language, Dimension: o.Dimension,
					})
				}
				mu.Unlock()
			}
		}()
	}
	for _, b := range batches {
		if ctx.Err() != nil {
			break
		}
		work <- b
	}
	close(work)
	wg.Wait()
	if len(items) == 0 && first != nil {
		return nil, usage, modelError(s, first)
	}
	sort.SliceStable(items, func(i, j int) bool { return items[i].Date < items[j].Date })
	// Ids are per run; give each a stable one for the evidence file.
	for i := range items {
		m := byID[items[i].ID]
		items[i].ID = m.ID
	}
	rep.count("classified", len(items))
	return items, usage, nil
}

func addUsage(total *wire.ModelUsage, u wire.ModelUsage) {
	total.InputTokens += u.InputTokens
	total.OutputTokens += u.OutputTokens
	total.Requests += u.Requests
}

// modelError is a model call's failure in the owner's words.
func modelError(s state, err error) error {
	switch errCode(err) {
	case "model_unavailable":
		return errors.New(s.t("model_unavailable"))
	case "permission_denied":
		return errors.New(s.t("need_scope", i18n.Args{"scope": "models"}))
	}
	return errors.New(s.t("model_failed", i18n.Args{"why": clean.Clip(err.Error(), 200)}))
}

type groupIn struct {
	ID       string `json:"id"`
	Date     string `json:"date"`
	Label    string `json:"label"`
	Surface  string `json:"surface,omitempty"`
	Language string `json:"language,omitempty"`
	Said     string `json:"said"`
}

type groupOut struct {
	Groups []struct {
		Rule      string   `json:"rule"`
		Dimension string   `json:"dimension"`
		Surface   string   `json:"surface"`
		Language  string   `json:"language"`
		Evidence  []string `json:"evidence"`
		Opposes   []int    `json:"opposes"`
		Question  string   `json:"question"`
		Existing  int      `json:"existing"`
		Against   int      `json:"against"`
	} `json:"groups"`
	Examples []cards.Example `json:"examples"`
}

// group asks the strong model to group statements into candidate rules (and, with existing rules, to map them).
func group(ctx context.Context, s state, scrub *clean.Scrubber, items []weigh.Item, existing []string, memory string) ([]weigh.Group, []cards.Example, wire.ModelUsage, error) {
	var style []weigh.Item
	for _, it := range items {
		if it.Label != weigh.None && it.Label != weigh.ContentComplaint {
			style = append(style, it)
		}
	}
	if len(style) > maxGroupItems {
		style = style[len(style)-maxGroupItems:] // the newest
	}
	if len(style) == 0 {
		return nil, nil, wire.ModelUsage{}, nil
	}
	in := make([]groupIn, len(style))
	byRef := map[string]weigh.Item{}
	for i, it := range style {
		ref := fmt.Sprintf("e%d", i)
		byRef[ref] = it
		in[i] = groupIn{ID: ref, Date: it.Date, Label: string(it.Label), Surface: it.Surface, Language: it.Language, Said: it.Text}
	}
	system := withLang(groupSystem, s.lang)
	payload := map[string]any{"statements": in}
	if len(existing) > 0 {
		system += groupExisting
		numbered := make([]string, len(existing))
		for i, r := range existing {
			numbered[i] = fmt.Sprintf("R%d: %s", i, scrub.Rule(r))
		}
		payload["existing_rules"] = numbered
	} else {
		system += groupNoExisting
	}
	if strings.TrimSpace(memory) != "" {
		system += groupMemory
		payload["memory"] = clean.Clip(scrub.Text(memory), 4000)
	}
	raw, _ := json.Marshal(payload)
	var out groupOut
	usage, err := completeJSON(ctx, s.hub, wire.ModelCompleteParams{
		System: system, Messages: []wire.ModelMessage{{Role: "user", Content: string(raw)}},
		MaxTokens: 6000, TimeoutSeconds: draftTimeout, Label: "persona.group", Models: s.cfg.StrongModels,
	}, groupSchema, &out)
	if err != nil {
		return nil, nil, usage, modelError(s, err)
	}
	var groups []weigh.Group
	for _, g := range out.Groups {
		rule := strings.TrimSpace(scrub.Rule(g.Rule))
		if rule == "" {
			continue
		}
		wg := weigh.Group{Rule: rule, Dimension: g.Dimension, Surface: g.Surface, Language: g.Language,
			Opposes: g.Opposes, Question: strings.TrimSpace(scrub.Rule(g.Question)), Existing: -1, Against: -1}
		if g.Existing >= 0 && g.Existing < len(existing) {
			wg.Existing = g.Existing
		}
		if g.Against >= 0 && g.Against < len(existing) {
			wg.Against = g.Against
		}
		seen := map[string]bool{}
		for _, ref := range g.Evidence {
			if it, ok := byRef[ref]; ok && !seen[ref] {
				seen[ref] = true
				wg.Items = append(wg.Items, it)
			}
		}
		groups = append(groups, wg)
	}
	// The model's opposes index the groups it wrote; drop the ones that named nothing usable.
	var kept []weigh.Group
	index := map[int]int{}
	for i, g := range groups {
		if len(g.Items) == 0 {
			continue
		}
		index[i] = len(kept)
		kept = append(kept, g)
	}
	for i := range kept {
		var opp []int
		for _, j := range kept[i].Opposes {
			if k, ok := index[j]; ok {
				opp = append(opp, k)
			}
		}
		kept[i].Opposes = opp
	}
	var examples []cards.Example
	for _, e := range out.Examples {
		examples = append(examples, cards.Example{Lang: e.Lang, Text: scrub.Rule(e.Text)})
	}
	return kept, cards.CleanExamples(examples), usage, nil
}

// draftToOwner writes "to me" from the classified statements.
func draftToOwner(ctx context.Context, s state, scrub *clean.Scrubber, items []weigh.Item, now time.Time) (*cards.Draft, wire.ModelUsage, error) {
	memory := ""
	if s.granted["assistant.memory.read"] {
		memory = memoryNotes(ctx, s.hub)
	}
	groups, examples, usage, err := group(ctx, s, scrub, items, nil, memory)
	if err != nil {
		return nil, usage, err
	}
	out := weigh.Decide(groups, weigh.DefaultPolicy(now))
	d := &cards.Draft{Key: cards.ToOwner, Name: cards.NameOf(cards.ToOwner, s.lang), Lang: string(s.lang), Source: "from_history",
		DefaultUse: cards.DefaultUseOf(cards.ToOwner), Examples: examples, At: now}
	for _, r := range out.Rules {
		d.Rules = append(d.Rules, ruleOf(r))
	}
	for _, r := range out.Watching {
		d.Watching = append(d.Watching, ruleOf(r))
	}
	for i, c := range out.Conflicts {
		q := c.Question
		if q == "" {
			q = s.t("question_conflict", i18n.Args{"a": c.A.Rule, "b": c.B.Rule})
		}
		d.Questions = append(d.Questions, cards.Question{ID: fmt.Sprintf("q%d", i+1), Kind: "conflict", Text: q,
			Quotes: append(firstQuote(c.A.Quotes), firstQuote(c.B.Quotes)...)})
	}
	return d, usage, nil
}

// firstQuote is a group's best quote, if it has one.
func firstQuote(items []weigh.Item) []cards.Quote {
	q := quotesOf(items)
	if len(q) > 1 {
		q = q[:1]
	}
	return q
}

// ruleOf is a counted group as a card rule.
func ruleOf(r weigh.Scored) cards.Rule {
	return cards.Rule{
		ID: ruleID(r.Rule, r.Surface, r.Language, ""), Text: r.Rule, Surface: anyEmpty(r.Surface), Language: anyEmpty(r.Language),
		Dimension: r.Dimension, Strength: r.Strength, Days: r.Days, Score: r.Score, FirstSeen: r.FirstSeen, LastSeen: r.LastSeen,
		Since: r.Since, Previously: r.Previously, Why: r.Why, Quotes: quotesOf(r.Quotes),
	}
}

func anyEmpty(s string) string {
	if s == "any" {
		return ""
	}
	return s
}

func quotesOf(items []weigh.Item) []cards.Quote {
	var out []cards.Quote
	for _, it := range items {
		out = append(out, cards.Quote{Text: clean.Clip(it.Text, cards.MaxQuoteRunes), Date: it.Date, Source: it.Source})
		if len(out) == cards.MaxQuotes {
			break
		}
	}
	return out
}

// ruleID is a rule's stable id: its normalized text and scope.
func ruleID(text, surface, language, setting string) string {
	return "r" + shortHash(clean.Normalize(text)+"|"+anyEmpty(surface)+"|"+anyEmpty(language)+"|"+anyEmpty(setting))
}

type voiceOut struct {
	Traits []struct {
		Rule     string   `json:"rule"`
		Language string   `json:"language"`
		Quotes   []string `json:"quotes"`
	} `json:"traits"`
	Examples []struct {
		Lang string `json:"lang"`
		Text string `json:"text"`
	} `json:"examples"`
	Never []string `json:"never"`
}

// draftOutward writes the outward cards from the owner's own lines, split by the setting each chat resolved to
// (familiar for the casual card, formal for the formal one; an unknown setting is formal). Each card gets its own
// held-out lines, local statistics, stratified sample and model call, and its quotes are checked against its own
// setting's lines only: a line written among people the owner knows well never becomes evidence for the formal
// card, and the other way round.
func draftOutward(ctx context.Context, s state, scrub *clean.Scrubber, lines []ownerLine, tiers []string, now time.Time, rep *scanReport) ([]*cards.Draft, wire.ModelUsage, error) {
	var total wire.ModelUsage
	bySetting, hold := sampleLines(scrub, lines)
	rep.count("held_out", len(hold.Lines))
	if err := s.st.Save(store.Holdout, hold); err != nil {
		return nil, total, err
	}
	var out []*cards.Draft
	var firstErr error
	for _, key := range tiers {
		tier := cards.TierOf(key)
		sl := bySetting[tier]
		rep.count("lines_"+tier, len(sl))
		profiles := profilesOf(sl)
		sample := stratified(sl)
		if err := s.st.Save(store.Evidence(key), asOwnerEvidence{Lines: sample, Profiles: profiles}); err != nil {
			return out, total, err
		}
		d := &cards.Draft{Key: key, Name: cards.NameOf(key, s.lang), Lang: string(s.lang), Source: "from_history",
			DefaultUse: cards.DefaultUseOf(key), Baseline: true, At: now}
		if len(sample) > 0 {
			res, usage, err := describeVoice(ctx, s, tier, sample, profiles, nil)
			addUsage(&total, usage)
			if err != nil {
				if firstErr == nil {
					firstErr = err
				}
				continue
			}
			d.Rules, d.Watching = verifyTraits(scrub, res, sample, tier)
			d.Examples = voiceExamples(scrub, res, sample)
		}
		out = append(out, d)
	}
	if len(out) == 0 && firstErr != nil {
		return nil, total, firstErr
	}
	return out, total, nil
}

// sampleLines scrubs the owner's lines, splits them by setting (familiar or formal) and holds about one in ten back
// for the blind test (at most maxHoldout per setting).
func sampleLines(scrub *clean.Scrubber, lines []ownerLine) (map[string][]stats.Line, holdout) {
	out := map[string][]stats.Line{}
	var hold holdout
	held := map[string]int{}
	for _, l := range lines {
		text := scrub.Text(l.Text)
		lang := clean.Lang(text)
		if lang == "" {
			continue
		}
		setting := l.Setting
		if setting != "familiar" {
			setting = "formal"
		}
		if held[setting] < maxHoldout && heldOut(text) {
			held[setting]++
			hold.Lines = append(hold.Lines, holdLine{Text: text, Prev: scrub.Text(l.Prev), Kind: l.Kind, Setting: setting, Lang: lang, Date: l.Day})
			continue
		}
		out[setting] = append(out[setting], stats.Line{Text: text, Date: l.Day, Kind: l.Kind, Setting: setting, Lang: lang, Source: l.Source})
	}
	return out, hold
}

// profilesOf measures all lines and each register × language group.
func profilesOf(lines []stats.Line) map[string]stats.Profile {
	groups := map[string][]stats.Line{"all": lines}
	for _, l := range lines {
		k := groupKey(l)
		groups[k] = append(groups[k], l)
	}
	out := map[string]stats.Profile{}
	for k, ls := range groups {
		out[k] = stats.Compute(ls)
	}
	return out
}

func groupKey(l stats.Line) string {
	setting := l.Setting
	if setting == "" {
		setting = "unknown"
	}
	lang := l.Lang
	if lang == "ja" {
		lang = "zh" // grouped with the CJK lines for the sample
	}
	return setting + "/" + lang
}

// stratified is the sample the model reads (design 7.1): direct chats, groups, English and the longest lines, at
// most maxSampleLines, newest first in each stratum.
func stratified(lines []stats.Line) []stats.Line {
	sorted := slices.Clone(lines)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].Date > sorted[j].Date })
	picked := map[int]bool{}
	var out []stats.Line
	take := func(n int, ok func(stats.Line) bool) {
		for i, l := range sorted {
			if n == 0 {
				return
			}
			if !picked[i] && ok(l) {
				picked[i] = true
				out = append(out, l)
				n--
			}
		}
	}
	take(100, func(l stats.Line) bool { return l.Kind == "dm" && l.Lang != "en" })
	take(100, func(l stats.Line) bool { return l.Kind == "group" && l.Lang != "en" })
	take(50, func(l stats.Line) bool { return l.Lang == "en" })
	byLen := slices.Clone(sorted)
	sort.SliceStable(byLen, func(i, j int) bool { return len([]rune(byLen[i].Text)) > len([]rune(byLen[j].Text)) })
	n := 0
	for _, l := range byLen {
		if n == 50 || len(out) >= maxSampleLines {
			break
		}
		if i := slices.IndexFunc(sorted, func(x stats.Line) bool { return x == l }); i >= 0 && !picked[i] {
			picked[i] = true
			out = append(out, l)
			n++
		}
	}
	if len(out) > maxSampleLines {
		out = out[:maxSampleLines]
	}
	return out
}

type sampleIn struct {
	Lang string `json:"lang"`
	Kind string `json:"kind"`
	Text string `json:"text"`
}

// describeVoice is B-1 over one setting's sample and measurements, with existing rules for the weekly proposals.
func describeVoice(ctx context.Context, s state, tier string, sample []stats.Line, profiles map[string]stats.Profile, existing []string) (voiceOut, wire.ModelUsage, error) {
	in := make([]sampleIn, len(sample))
	for i, l := range sample {
		in[i] = sampleIn{Lang: l.Lang, Kind: l.Kind, Text: l.Text}
	}
	measured := map[string]string{}
	for k, p := range profiles {
		measured[k] = p.Summary()
	}
	system := withLang(voiceSystem, s.lang)
	payload := map[string]any{"setting": tier, "messages": in, "stats": measured}
	if len(existing) > 0 {
		system += voiceExisting
		numbered := make([]string, len(existing))
		for i, r := range existing {
			numbered[i] = fmt.Sprintf("R%d: %s", i, r)
		}
		payload["existing_rules"] = numbered
	}
	raw, _ := json.Marshal(payload)
	var out voiceOut
	usage, err := completeJSON(ctx, s.hub, wire.ModelCompleteParams{
		System: system, Messages: []wire.ModelMessage{{Role: "user", Content: string(raw)}},
		MaxTokens: 6000, TimeoutSeconds: draftTimeout, Label: "persona.voice", Models: s.cfg.StrongModels,
	}, voiceSchema, &out)
	if err != nil {
		return out, usage, modelError(s, err)
	}
	return out, usage, nil
}

// verifyTraits keeps a trait as a rule only when a quote it gives is really in this setting's sample (the quote then
// carries that line's date, source and setting); the others, and the "never" list, wait on the watching list. The
// card is bound to its setting, so a rule names no setting of its own.
func verifyTraits(scrub *clean.Scrubber, out voiceOut, sample []stats.Line, tier string) (rules, watching []cards.Rule) {
	for _, t := range out.Traits {
		text := strings.TrimSpace(scrub.Rule(t.Rule))
		if text == "" {
			continue
		}
		r := cards.Rule{ID: ruleID(text, "", t.Language, tier), Text: text, Language: anyEmpty(t.Language), Strength: "inferred"}
		days := map[string]bool{}
		for _, q := range t.Quotes {
			nq := clean.Normalize(q)
			if nq == "" {
				continue
			}
			for _, l := range sample {
				if l.Setting != tier || !strings.Contains(clean.Normalize(l.Text), nq) {
					continue
				}
				if days[l.Date] {
					break
				}
				days[l.Date] = true
				r.Quotes = append(r.Quotes, cards.Quote{Text: clean.Clip(scrub.Text(q), cards.MaxQuoteRunes), Date: l.Date, Source: "chat:" + l.Source, Setting: tier})
				if r.LastSeen == "" || l.Date > r.LastSeen {
					r.LastSeen = l.Date
				}
				if r.FirstSeen == "" || l.Date < r.FirstSeen {
					r.FirstSeen = l.Date
				}
				break
			}
			if len(r.Quotes) == cards.MaxQuotes {
				break
			}
		}
		r.Days = len(days)
		if r.Days >= 2 {
			r.Strength = "repeated"
		}
		if len(r.Quotes) == 0 {
			r.Why = weigh.WhyNoQuote
			watching = append(watching, r)
			continue
		}
		if len(rules) == cards.MaxRules {
			r.Why = weigh.WhyOverLimit
			watching = append(watching, r)
			continue
		}
		rules = append(rules, r)
	}
	for _, n := range out.Never {
		text := strings.TrimSpace(scrub.Rule(n))
		if text == "" {
			continue
		}
		watching = append(watching, cards.Rule{ID: ruleID(text, "", "", "never-"+tier), Text: text, Strength: "inferred", Why: "never"})
	}
	return rules, watching
}

// voiceExamples keeps the model's new sentences, refusing any that copies a sampled line (a run of 10 characters or
// the same text).
func voiceExamples(scrub *clean.Scrubber, out voiceOut, sample []stats.Line) []cards.Example {
	var ex []cards.Example
	for _, e := range out.Examples {
		text := strings.TrimSpace(scrub.Rule(e.Text))
		if text == "" || copies(text, sample) {
			continue
		}
		ex = append(ex, cards.Example{Lang: e.Lang, Text: text})
	}
	return cards.CleanExamples(ex)
}

// copies says whether text repeats a sampled line: the same text, or a shared run of 10 characters.
func copies(text string, sample []stats.Line) bool {
	const run = 10
	t := []rune(clean.Normalize(text))
	for _, l := range sample {
		n := clean.Normalize(l.Text)
		if string(t) == n {
			return true
		}
		for i := 0; i+run <= len(t); i++ {
			if strings.Contains(n, string(t[i:i+run])) {
				return true
			}
		}
	}
	return false
}

// askQuestions keeps at most three questions over all drafts: conflicts first, then the gaps (how to address the
// owner and emoji for "to me"; how the owner writes in a setting whose card found no rule), each only when no rule
// covers it.
// reachUnknown says some chats' reach was unknown (no internal_sources for their source): an empty casual card then
// asks which sources are internal, since nothing could be filed as familiar.
func askQuestions(drafts []*cards.Draft, l i18n.Lang, reachUnknown bool) {
	total := 0
	for _, d := range drafts {
		if len(d.Questions) > cards.MaxQuestions-total {
			d.Questions = d.Questions[:cards.MaxQuestions-total]
		}
		total += len(d.Questions)
	}
	has := func(d *cards.Draft, dim string) bool {
		return slices.ContainsFunc(d.Rules, func(r cards.Rule) bool { return r.Dimension == dim })
	}
	for _, d := range drafts {
		var gaps []string
		switch d.Key {
		case cards.ToOwner:
			if !has(d, "address") {
				gaps = append(gaps, "gap_address")
			}
			if !has(d, "emoji") {
				gaps = append(gaps, "gap_emoji")
			}
		case cards.AsOwnerCasual:
			switch {
			case len(d.Rules) > 0:
			case reachUnknown:
				gaps = append(gaps, "gap_internal_sources")
			default:
				gaps = append(gaps, "gap_"+d.Key)
			}
		case cards.AsOwnerFormal:
			if len(d.Rules) == 0 {
				gaps = append(gaps, "gap_"+d.Key)
			}
		}
		for _, g := range gaps {
			if total >= cards.MaxQuestions {
				return
			}
			d.Questions = append(d.Questions, cards.Question{ID: g, Kind: "gap", Text: i18n.T(l, g)})
			total++
		}
	}
}
