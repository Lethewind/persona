package main

// The hard evaluation: can the assistant tell how the user chooses, from what
// the extension keeps, where a model knowing nothing of the user cannot? Questions are drawn by this program from a
// copy of the state (the user's real choices first seen after a cutoff: a situation, what they chose and what they
// turned down), never written by hand or by a model playing anyone. Three kinds:
//
//   - K1, a personal trade-off: a default judgement or a way of working that holds globally;
//   - K2, a correction of the assistant: an interaction entry of type correction (what the assistant did was turned
//     down);
//   - K3, the same logic across projects: a judgement or a way of working scoped to a project, answered with nothing
//     of that project in memory, so only what was learnt elsewhere can carry it.
//
// A candidate a filter model (no memory, both option orders) gets right both times is dropped: what a stranger gets
// right says nothing of memory. The filter is the answering model itself, its answers kept apart so the no-memory arm
// is asked afresh: with a weaker filter (haiku before sonnet) the no-memory arm still got 89% and no arm could differ.
// The arms are then answered, each question in both orders:
//
//   - none: no memory;
//   - scatter: the curated entries in memory.entries' order up to beta.49 (standing, the old rank, newest first);
//   - overview: the overview's patterns built from evidence before the cutoff (overview-backtest.json);
//   - cogpipe: the old pipeline's injected text built before the cutoff (a file, given as it is);
//   - l0: the curated entries as the new outlet picks them (entry.Score, the rules/understanding quotas, principle first);
//   - resident: the new standing set, patterns and curated entries together.
//
// Each in two budgets: what the hub's standing room holds (1400 bytes) and a wide one. Every arm leaves out the
// questions' own entries, their classes and any entry or pattern resting on the same unit and day, and everything
// first seen on or after the cutoff; for K3, everything about the question's project too. The model never scores:
// the code counts the option the user really took.
//
// Nothing here goes to a hub. The questions, answers and readings stay in -out (the user's own data: keep it local).

import (
	"context"
	"crypto/sha1"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	exits "github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/export"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memguard"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/overview"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/people"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/portrait"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

const (
	heKindTradeoff   = "K1"
	heKindCorrection = "K2"
	heKindCross      = "K3"
	hePerKind        = 20
	heBatch          = 15
	heTight          = 1400  // bytes: the hub's standing room for the extension
	heWide           = 18000 // bytes: about 6000 characters of Chinese, the forward check's budget
)

// heQuestion is one held-out choice.
type heQuestion struct {
	ID        string `json:"id"`   // the entry it was drawn from
	Kind      string `json:"kind"` // K1 K2 K3
	Facet     string `json:"facet"`
	Project   string `json:"project,omitempty"` // K3: the project left out of memory
	Situation string `json:"situation"`
	Choice    string `json:"choice"`
	Rejected  string `json:"rejected"`
	// Leak: the entries no arm may carry for it (its own, its class, those on the same unit and day).
	Leak []string `json:"leak"`
	// Units are the ref@day of its evidence, for leaving out patterns resting on them.
	Units []string `json:"units"`
	// Easy: a stranger got it right both ways; kept only for a kind with no hard question left (K2 so far), so its
	// side can still be read for "no worse", never for a win.
	Easy bool `json:"easy,omitempty"`
}

type heQuestions struct {
	Cutoff      string       `json:"cutoff"`
	End         string       `json:"end"`
	FilterModel string       `json:"filter_model"`
	Candidates  int          `json:"candidates"`
	Dropped     int          `json:"dropped_easy"`
	Questions   []heQuestion `json:"questions"`
}

func hardevalCmd(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: hardeval build|run|collab-build|collab-run|collab-why|people-delivery|standing|l1-rebuild|delivery-replay|f1-audit|eval-report|car-preflight|dev-rolling [flags]")
	}
	switch args[0] {
	case "build":
		return hardevalBuild(args[1:])
	case "run":
		return hardevalRun(args[1:])
	case "collab-build":
		return collabBuild(args[1:])
	case "collab-run":
		return collabRun(args[1:])
	case "collab-why":
		return collabWhy(args[1:])
	case "people-delivery":
		return collabPeopleDelivery(args[1:])
	case "standing":
		return hardevalStanding(args[1:])
	case "l1-rebuild":
		return hardevalL1Rebuild(args[1:])
	case "delivery-replay":
		return hardevalDeliveryReplay(args[1:])
	case "f1-audit":
		return hardevalF1Audit(args[1:])
	case "eval-report":
		return hardevalEvalReport(args[1:])
	case "car-preflight":
		return collabCarPreflight(args[1:])
	case "dev-rolling":
		return hardevalDevRolling(args[1:])
	}
	return fmt.Errorf("unknown hardeval step %q", args[0])
}

func heHash(s string) string { x := sha1.Sum([]byte(s)); return fmt.Sprintf("%x", x) }

func heProject(e *entry.Entry) string {
	for _, s := range e.Scopes {
		if s.Kind == "project" && strings.TrimSpace(s.Name) != "" {
			return strings.TrimSpace(s.Name)
		}
	}
	return ""
}

func heUnits(st *store.State, e *entry.Entry) []string {
	var out []string
	for _, ev := range st.EntryEvidence(e) {
		if u := ev.Ref + "@" + ev.Day; !slices.Contains(out, u) {
			out = append(out, u)
		}
	}
	return out
}

// heCandidates are the real choices first seen in [cutoff, end], by kind, in hash order (no picking).
func heCandidates(st *store.State, cutoff, end string) map[string][]*entry.Entry {
	out := map[string][]*entry.Entry{}
	for _, e := range st.Entries {
		if !memsrc.Pool(st, e) || e.Inferred || e.Grain != entry.Action || e.First < cutoff || e.First > end ||
			len(e.Cats()) > 0 || e.OriginSpace != "" {
			continue
		}
		if strings.TrimSpace(e.Situation) == "" || strings.TrimSpace(e.Choice) == "" || strings.TrimSpace(e.Rejected) == "" {
			continue
		}
		kind := ""
		switch e.Facet {
		case entry.Interaction:
			if strings.EqualFold(strings.TrimSpace(e.Type), "correction") {
				kind = heKindCorrection
			}
		case entry.Judgement, entry.Workflow:
			kind = heKindTradeoff
			if heProject(e) != "" {
				kind = heKindCross
			}
		}
		if kind != "" {
			out[kind] = append(out[kind], e)
		}
	}
	for k := range out {
		sort.Slice(out[k], func(i, j int) bool { return heHash(out[k][i].ID) < heHash(out[k][j].ID) })
	}
	return out
}

// heLeak is what no arm may carry for e: e, its class, and every entry with evidence on one of e's units.
func heLeak(st *store.State, e *entry.Entry, byUnit map[string][]string) []string {
	set := map[string]bool{e.ID: true}
	if e.Parent != "" {
		set[e.Parent] = true
	}
	for _, u := range heUnits(st, e) {
		for _, id := range byUnit[u] {
			set[id] = true
		}
	}
	out := make([]string, 0, len(set))
	for id := range set {
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}

func heCLI(cmd, mdl, cache string) model.Model {
	return model.CLI{Command: cmd, Models: map[model.Tier]string{model.Small: mdl, model.Medium: mdl}, CacheDir: cache,
		Limit: model.Shared()}
}

type hePick struct {
	ID   string `json:"id"`
	Pick string `json:"pick"`
}

// heAsk puts questions (id, situation, A, B) to m with memory, in batches; the picks by id.
func heAsk(ctx context.Context, m model.Model, memory string, qs []heAsked) (map[string]string, error) {
	type pq struct {
		ID        string `json:"id"`
		Situation string `json:"situation"`
		A         string `json:"A"`
		B         string `json:"B"`
	}
	picks := map[string]string{}
	var mu sync.Mutex
	var firstErr error
	var wg sync.WaitGroup
	for b := 0; b < len(qs); b += heBatch {
		batch := qs[b:min(len(qs), b+heBatch)]
		wg.Add(1)
		go func() {
			defer wg.Done()
			in := struct {
				Memory    string `json:"memory"`
				Questions []pq   `json:"questions"`
			}{Memory: memory}
			for _, q := range batch {
				in.Questions = append(in.Questions, pq{ID: q.key, Situation: heClip(q.situation, 160), A: heClip(q.a, 120), B: heClip(q.b, 120)})
			}
			raw, _ := json.Marshal(in)
			resp, err := m.Complete(ctx, model.Request{Step: "hardeval", Tier: model.Small, System: overview.PredictPrompt,
				User: string(raw), MaxTokens: 1500, Schema: overview.PredictSchema})
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				if _, ok := model.SplitCauseOf(err); !ok && firstErr == nil {
					firstErr = err
				}
				return
			}
			var out struct {
				Answers []hePick `json:"answers"`
			}
			if json.Unmarshal([]byte(resp.Text), &out) != nil {
				return
			}
			for _, a := range out.Answers {
				picks[a.ID] = a.Pick
			}
		}()
	}
	wg.Wait()
	return picks, firstErr
}

// heAsked is one question in one option order: key, what is shown, and where the user's choice is.
type heAsked struct {
	key, situation, a, b, answer string
	q                            *heQuestion
}

// heOrders are q in both orders.
func heOrders(q *heQuestion) []heAsked {
	return []heAsked{
		{key: q.ID + "#1", situation: q.Situation, a: q.Choice, b: q.Rejected, answer: "A", q: q},
		{key: q.ID + "#2", situation: q.Situation, a: q.Rejected, b: q.Choice, answer: "B", q: q},
	}
}

func hardevalBuild(args []string) error {
	fs := flag.NewFlagSet("hardeval build", flag.ContinueOnError)
	statePath := fs.String("state", "", "a copy of state.json (read only)")
	cutoff := fs.String("cutoff", "", "first held-out day, YYYY-MM-DD: questions are choices first seen on it or later")
	end := fs.String("end", "", "last held-out day")
	out := fs.String("out", "", "directory for questions.json and the answer cache (keep it local)")
	cmd := fs.String("model-cmd", "claude", "the model command line")
	filter := fs.String("filter-model", "claude-sonnet-5-5", "the model that drops what a stranger gets right (the answering one: a weaker filter leaves what the answerer gets right anyway)")
	perKind := fs.Int("per-kind", hePerKind, "questions per kind at most")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *statePath == "" || *cutoff == "" || *end == "" || *out == "" {
		return errors.New("-state, -cutoff, -end and -out are required")
	}
	st, err := readState(*statePath)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(*out, 0o700); err != nil {
		return err
	}
	byUnit := map[string][]string{}
	for _, e := range st.Entries {
		for _, u := range heUnits(st, e) {
			byUnit[u] = append(byUnit[u], e.ID)
		}
	}
	cands := heCandidates(st, *cutoff, *end)
	m := heCLI(*cmd, *filter, filepath.Join(*out, "filter-cache")) // apart: the no-memory arm is asked afresh
	res := heQuestions{Cutoff: *cutoff, End: *end, FilterModel: *filter}
	for _, kind := range []string{heKindTradeoff, heKindCorrection, heKindCross} {
		pool := cands[kind]
		res.Candidates += len(pool)
		// Filter in rounds of 3×perKind candidates until perKind hard ones are found or the pool runs out.
		kept := 0
		var easy []heQuestion
		for start := 0; start < len(pool) && kept < *perKind; start += 3 * *perKind {
			var qs []heQuestion
			var asked []heAsked
			for _, e := range pool[start:min(len(pool), start+3**perKind)] {
				q := heQuestion{ID: e.ID, Kind: kind, Facet: string(e.Facet), Situation: e.Situation, Choice: e.Choice,
					Rejected: e.Rejected, Leak: heLeak(st, e, byUnit), Units: heUnits(st, e)}
				if kind == heKindCross {
					q.Project = heProject(e)
				}
				qs = append(qs, q)
			}
			for i := range qs {
				asked = append(asked, heOrders(&qs[i])...)
			}
			picks, err := heAsk(context.Background(), m, "", asked)
			if err != nil {
				return err
			}
			for i := range qs {
				right := 0
				for _, a := range heOrders(&qs[i]) {
					if picks[a.key] == a.answer {
						right++
					}
				}
				if right == 2 {
					res.Dropped++
					qs[i].Easy = true
					easy = append(easy, qs[i])
					continue
				}
				if kept < *perKind {
					res.Questions = append(res.Questions, qs[i])
					kept++
				}
			}
		}
		if kept == 0 {
			res.Questions = append(res.Questions, easy[:min(len(easy), *perKind)]...)
		}
	}
	b, _ := json.MarshalIndent(res, "", " ")
	if err := os.WriteFile(filepath.Join(*out, "questions.json"), b, 0o600); err != nil {
		return err
	}
	fmt.Printf("hardeval build: %d candidates, %d dropped as easy, %d questions (%s)\n", res.Candidates, res.Dropped,
		len(res.Questions), heCount(res.Questions))
	return nil
}

func heCount(qs []heQuestion) string {
	n := map[string]int{}
	for _, q := range qs {
		n[q.Kind]++
	}
	return fmt.Sprintf("K1 %d, K2 %d, K3 %d", n[heKindTradeoff], n[heKindCorrection], n[heKindCross])
}

// heFilter is what one memory variant leaves out.
type heFilter struct {
	leak    map[string]bool
	units   map[string]bool
	project string
	sliceBy string // "" or "first_seen" (default) | "ingested_at"
}

func (f heFilter) entryOut(st *store.State, e *entry.Entry, cutoff string) bool {
	return f.entryOutWithSlice(st, e, cutoff, f.sliceBy)
}

func (f heFilter) entryOutWithSlice(st *store.State, e *entry.Entry, cutoff, sliceBy string) bool {
	if f.leak[e.ID] {
		return true
	}
	if cutoff != "" {
		if e.First >= cutoff {
			return true
		}
		if isIngestedAtSlice(sliceBy) {
			if d := heEntrySliceDay(e, sliceBy); d != "" && d >= cutoff {
				return true
			}
		}
	}
	for _, u := range heUnits(st, e) {
		if f.units[u] {
			return true
		}
	}
	if f.project != "" {
		if heProject(e) == f.project || strings.Contains(e.Shown(), f.project) {
			return true
		}
	}
	return false
}

func (f heFilter) patternOut(st *store.State, p *overview.Pattern, cutoff string) bool {
	sawEntry := false
	for _, id := range p.EvidenceIDs {
		if f.leak[id] {
			return true
		}
		if e := st.Entries[id]; e != nil {
			sawEntry = true
			if f.entryOut(st, e, cutoff) {
				return true
			}
		}
	}
	if !sawEntry && cutoff != "" && p.LastEvidence >= cutoff {
		return true
	}
	return f.project != "" && strings.Contains(p.Text, f.project)
}

func heFit(lines []string, budget int) string {
	var b strings.Builder
	for _, l := range lines {
		if b.Len()+len(l)+1 > budget {
			continue
		}
		b.WriteString(l + "\n")
	}
	return b.String()
}

// heV05Options holds optional v0.5 sidecar inputs (ledger-state.json, portrait.json, and Focus people dual-channel
// exports) for hardeval run, collab-run, and standing. The zero value preserves exact legacy v0.4 behavior.
type heV05Options struct {
	Ledger                 *ledger.State
	Portrait               *portrait.Portrait
	IncludePeoplePortraits bool
	Lang                   string
	FocusLimit             int
	// SourceState optionally holds the full unsliced state.json when the caller already passed a pre-sliced daySt,
	// so ledger/portrait EvidenceIDs lookups can still verify original First dates and leak exclusions.
	SourceState *store.State
	// PromoteMode is the standing_auto_promote policy ("shadow" | "active") the ledger export runs under, as the
	// service's memory_source.go does; empty means shadow.
	PromoteMode string
	// SliceBy selects entry temporal slicing: "" / "first_seen" (default) or "ingested_at".
	SliceBy string
}

func (o heV05Options) policy() ledger.Policy {
	return ledgerPolicyFor(o.PromoteMode)
}

func (o heV05Options) enabled() bool {
	return o.Ledger != nil || o.Portrait != nil || o.IncludePeoplePortraits
}

func (o heV05Options) lang() string {
	if strings.TrimSpace(o.Lang) != "" {
		return strings.TrimSpace(o.Lang)
	}
	return "zh-Hans"
}

func (o heV05Options) focusLimit() int {
	if o.FocusLimit > 0 {
		return o.FocusLimit
	}
	return people.DefaultFocusLimit
}

// heV05DayBundle holds the time-clean, leak-filtered v0.5 inputs and assembled memsrc extras for one evaluation day.
type heV05DayBundle struct {
	daySt                   *store.State
	dayOv                   *overview.State
	dayLedger               *ledger.State
	extras                  []memsrc.Extra
	asOfDay                 string
	ledgerItems             []entry.ResidentLedgerItem
	portrait                *portrait.Portrait
	personPortraits         []entry.PersonPortraitExport
	ledgerEffectiveCount    int
	portraitConfirmedNonSen int
	peopleExportedCount     int
}

// asOfDayForCutoff resolves the explicit as-of day (YYYY-MM-DD) for an evaluation cutoff:
// prevDay(cutoff) when cutoff is non-empty, or latestActiveDay(st) (falling back to yesterday) when cutoff is empty.
func asOfDayForCutoff(st *store.State, cutoff string) string {
	if d := prevDay(cutoff); d != "" {
		return d
	}
	if d := latestActiveDay(st); d != "" {
		return d
	}
	return prevDay(time.Now().Format("2006-01-02"))
}

func heDay(ts string) string {
	ts = strings.TrimSpace(ts)
	if len(ts) >= 10 {
		return ts[:10]
	}
	return ""
}

func prevDay(day string) string {
	d := heDay(day)
	if d == "" {
		return ""
	}
	t, err := time.Parse("2006-01-02", d)
	if err != nil {
		return d
	}
	return t.AddDate(0, 0, -1).Format("2006-01-02")
}

// loadLedgerFile reads a ledger-state.json file (or ledger-state.json inside a directory). Returns (nil, nil) when empty.
func loadLedgerFile(path string) (*ledger.State, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return nil, nil
	}
	if info, err := os.Stat(path); err == nil && info.IsDir() {
		path = filepath.Join(path, ledger.File)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read ledger %s: %w", path, err)
	}
	ls := ledger.NewState()
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, ls); err != nil {
			return nil, fmt.Errorf("parse ledger %s: %w", path, err)
		}
	}
	if ls.Rules == nil {
		ls.Rules = map[string]*ledger.LedgerRule{}
	}
	return ls, nil
}

// loadPortraitFile reads a portrait.json file (or portrait.json inside a directory). Returns (nil, nil) when empty.
func loadPortraitFile(path string) (*portrait.Portrait, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return nil, nil
	}
	if info, err := os.Stat(path); err == nil && info.IsDir() {
		path = filepath.Join(path, portrait.FileName)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read portrait %s: %w", path, err)
	}
	pt := portrait.New("")
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, pt); err != nil {
			return nil, fmt.Errorf("parse portrait %s: %w", path, err)
		}
	}
	pt.Normalize()
	return pt, nil
}

// parseIncludePeopleFlag resolves -include-people-portraits: when explicitly passed on the CLI, honors its boolean
// value; otherwise defaults to true whenever -ledger or -portrait is provided (and false on the legacy path).
func parseIncludePeopleFlag(fs *flag.FlagSet, flagVal bool, ledgerPath, portraitPath string) bool {
	explicit := false
	if fs != nil {
		fs.Visit(func(fl *flag.Flag) {
			if fl.Name == "include-people-portraits" {
				explicit = true
			}
		})
	}
	if explicit {
		return flagVal
	}
	return strings.TrimSpace(ledgerPath) != "" || strings.TrimSpace(portraitPath) != ""
}

func sliceContactsBefore(contacts map[string]*entry.Contact, cutoff string) map[string]*entry.Contact {
	if len(contacts) == 0 || cutoff == "" {
		return contacts
	}
	out := make(map[string]*entry.Contact, len(contacts))
	prev := prevDay(cutoff)
	for id, c := range contacts {
		if c == nil {
			continue
		}
		if first := heDay(c.First); first != "" && first >= cutoff {
			continue
		}
		cp := *c
		if last := heDay(cp.Last); last != "" && last >= cutoff {
			if first := heDay(cp.First); first != "" && first < cutoff {
				cp.Last = first
			} else {
				cp.Last = prev
			}
		}
		out[id] = &cp
	}
	return out
}

// heTimeSlice is the time-clean copy (strictly before cutoff, when non-empty) that feeds day state slicing.
// Readers never mutate an entry, so entries untouched by cutoff share pointers with st (sliceStateBeforeShared).
func heTimeSlice(st *store.State, f heFilter, cutoff string) *store.State {
	if st == nil || cutoff == "" {
		return st
	}
	return sliceStateBeforeShared(st, cutoff, f.sliceBy)
}

// sliceDayStateFrom builds a time-clean, leak-filtered store.State from base (the heTimeSlice of st at cutoff).
// All pre-cutoff entries retain their Categories and OriginSpace tags identically to the online serve path;
// scene-level visibility and sensitive gating are enforced downstream by memsrc standing compilation and Hub visible().
func sliceDayStateFrom(st, base *store.State, f heFilter, cutoff string) *store.State {
	if st == nil || base == nil {
		return &store.State{Entries: map[string]*entry.Entry{}}
	}
	out := &store.State{
		Version:      base.Version,
		Onboarding:   base.Onboarding,
		Contacts:     base.Contacts,
		PersonMerges: base.PersonMerges,
		Switches:     base.Switches,
		Rhythm:       base.Rhythm,
		Types:        base.Types,
		ActiveDays:   base.ActiveDays,
		Graph:        base.Graph,
		Entries:      make(map[string]*entry.Entry, len(base.Entries)),
	}
	out.ShareQuoteSidecar(base)
	for id, e := range base.Entries {
		if e == nil || f.entryOut(base, e, cutoff) {
			continue
		}
		if orig := st.Entries[id]; orig != nil && f.entryOut(st, orig, cutoff) {
			continue
		}
		out.Entries[id] = e
	}
	return out
}

func ledgerSightingExcluded(id string, fullSt *store.State, f heFilter, cutoff string) (excluded, known bool, firstDay string) {
	if f.leak[id] {
		return true, true, ""
	}
	if fullSt != nil {
		if e := fullSt.Entries[id]; e != nil {
			if f.entryOut(fullSt, e, cutoff) {
				return true, true, heDay(e.First)
			}
			return false, true, heDay(e.First)
		}
	}
	if parts := strings.Split(id, "@"); len(parts) >= 3 {
		baseID := parts[0]
		evDay := heDay(parts[len(parts)-1])
		unit := strings.Join(parts[1:], "@")
		if f.leak[baseID] || f.units[unit] || (cutoff != "" && evDay != "" && evDay >= cutoff) {
			return true, true, evDay
		}
		return false, true, evDay
	}
	return false, false, ""
}

// sliceLedgerBefore returns a time-clean, leak-filtered clone of ls strictly before cutoff (YYYY-MM-DD):
//   - Drops rules first seen or confirmed on/after cutoff;
//   - Retains undated or pre-cutoff user-confirmed seeds (OriginSeedConfirmed / ConfirmedBy=="seed");
//   - Strips post-cutoff evidence/violation/counter sightings and recomputes RecentViol14d as of cutoff-1d so
//     future violations cannot leak into Band 0 Hot Slot or hard promotions.
func sliceLedgerBefore(ls *ledger.State, fullSt *store.State, f heFilter, cutoff string) *ledger.State {
	return sliceLedgerBeforeAsOf(ls, fullSt, f, cutoff, prevDay(cutoff))
}

func sliceLedgerBeforeAsOf(ls *ledger.State, fullSt *store.State, f heFilter, cutoff, asOfDay string) *ledger.State {
	if ls == nil || len(ls.Rules) == 0 {
		return nil
	}
	out := ledger.NewState()
	out.Version = ls.Version
	asOf := heDay(asOfDay)
	if asOf == "" {
		asOf = prevDay(cutoff)
	}

	for id, r := range ls.Rules {
		if r == nil || r.MergedInto != "" || r.Status == ledger.StatusRetired || r.Status == ledger.StatusDemoted {
			continue
		}
		if f.leak[r.ID] || f.leak[id] {
			continue
		}
		if f.project != "" {
			if strings.Contains(r.Text, f.project) || strings.Contains(r.CompactText, f.project) ||
				strings.Contains(strings.ToLower(r.Scope), strings.ToLower(f.project)) {
				continue
			}
		}

		isConfirmedSeed := (r.Origin == ledger.OriginSeedConfirmed || r.ConfirmedBy == "seed") && r.Status.StandingEligible()

		var keptEvIDs []string
		hadKnownEv, keptKnownEv, evStripped := false, false, false
		earliestEvFirst := ""
		for _, eid := range r.EvidenceIDs {
			excl, known, first := ledgerSightingExcluded(eid, fullSt, f, cutoff)
			if known {
				hadKnownEv = true
			}
			if excl {
				evStripped = true
				continue
			}
			if known {
				keptKnownEv = true
			}
			if first != "" && (earliestEvFirst == "" || first < earliestEvFirst) {
				earliestEvFirst = first
			}
			keptEvIDs = append(keptEvIDs, eid)
		}

		if cutoff != "" {
			if !isConfirmedSeed && hadKnownEv && !keptKnownEv {
				continue
			}
			if !isConfirmedSeed && len(r.EvidenceIDs) > 0 && len(keptEvIDs) == 0 {
				continue
			}

			// A rule exists from its own FirstSeen on: its text was written then, so older supporting L0 entries
			// (earliestEvFirst) never date it back. Only an undated rule falls back to its other days.
			earliest := heDay(r.FirstSeen)
			if earliest != "" && earliest >= cutoff {
				continue
			}
			if earliest == "" {
				noteDay := func(raw string) {
					if d := heDay(raw); d != "" && (earliest == "" || d < earliest) {
						earliest = d
					}
				}
				noteDay(r.ConfirmedAt)
				for _, d := range r.DistinctDays {
					noteDay(d)
				}
				if earliest == "" {
					earliest = earliestEvFirst
				}
				if earliest == "" && !isConfirmedSeed {
					noteDay(r.LastEvidenceAt)
					noteDay(r.LastViolationAt)
				}
				if earliest != "" && earliest >= cutoff {
					continue
				}
			}

			cp := *r
			cp.EvidenceIDs = keptEvIDs
			cp.Subjects = slices.Clone(r.Subjects)
			cp.Categories = slices.Clone(r.Categories)
			cp.Poles = slices.Clone(r.Poles)
			cp.DistinctScenes = slices.Clone(r.DistinctScenes)
			// Hydrated provenance is undated or computed over the full history: keep only what ends before cutoff.
			cp.HydratedDays = daysBefore(r.HydratedDays, cutoff)
			cp.HydratedWeeks = isoWeeksBefore(r.HydratedWeeks, cutoff)
			// Scene types are undated: drop them so CollectRuleProvenance recounts them from the sliced state.
			cp.HydratedSceneTypes = nil

			var distDays []string
			for _, d := range r.DistinctDays {
				if dd := heDay(d); dd != "" && dd < cutoff {
					distDays = append(distDays, dd)
				}
			}
			daysStripped := len(distDays) < len(r.DistinctDays)
			cp.DistinctDays = distDays
			// PromotionBasis carries full-history scene types and quote IDs that CollectRuleProvenance unions in:
			// keep them only when the promotion it records happened before cutoff on data the slice still has.
			// Otherwise keep just the method, so shadow still tells a v0.6 auto promotion from a legacy rule.
			if cp.PromotionBasis != nil {
				if ca := heDay(r.ConfirmedAt); ca == "" || ca >= cutoff || daysStripped || len(cp.HydratedDays) < len(r.HydratedDays) {
					cp.PromotionBasis = &ledger.PromotionBasis{Method: r.PromotionBasis.Method}
				}
			}

			var violDays []string
			for _, d := range r.ViolationDays {
				if dd := heDay(d); dd != "" && dd < cutoff {
					violDays = append(violDays, dd)
				}
			}
			var violEvents []ledger.SightingEvent
			droppedViolIDs := map[string]bool{}
			for _, ev := range r.ViolationEvents {
				if f.leak[ev.ID] {
					droppedViolIDs[ev.ID], droppedViolIDs[ledger.BaseEntryID(ev.ID)] = true, true
					continue
				}
				if dd := heDay(ev.Day); dd != "" && dd >= cutoff {
					droppedViolIDs[ev.ID], droppedViolIDs[ledger.BaseEntryID(ev.ID)] = true, true
					continue
				}
				violEvents = append(violEvents, ev)
			}
			keptViolIDs := map[string]bool{}
			for _, ev := range violEvents {
				keptViolIDs[ev.ID], keptViolIDs[ledger.BaseEntryID(ev.ID)] = true, true
			}
			var violIDs []string
			for _, vid := range r.ViolationIDs {
				// A bare L0 ID is dated by its entry's first day, not by the violation: the violation event's own
				// day decides, so an old L0 that carries a post-cutoff violation is dropped with it.
				if droppedViolIDs[vid] && !keptViolIDs[vid] {
					continue
				}
				if excl, _, _ := ledgerSightingExcluded(vid, fullSt, f, cutoff); !excl {
					violIDs = append(violIDs, vid)
				}
			}
			violStripped := len(violDays) < len(r.ViolationDays) || len(violEvents) < len(r.ViolationEvents) || len(violIDs) < len(r.ViolationIDs)
			cp.ViolationDays = violDays
			cp.ViolationEvents = violEvents
			cp.ViolationIDs = violIDs

			var ctrDays []string
			for _, d := range r.CounterDays {
				if dd := heDay(d); dd != "" && dd < cutoff {
					ctrDays = append(ctrDays, dd)
				}
			}
			var ctrEvents []ledger.SightingEvent
			for _, ev := range r.CounterEvents {
				if f.leak[ev.ID] {
					continue
				}
				if dd := heDay(ev.Day); dd != "" && dd >= cutoff {
					continue
				}
				ctrEvents = append(ctrEvents, ev)
			}
			var ctrIDs []string
			for _, cid := range r.CounterIDs {
				if excl, _, _ := ledgerSightingExcluded(cid, fullSt, f, cutoff); !excl {
					ctrIDs = append(ctrIDs, cid)
				}
			}
			ctrStripped := len(ctrDays) < len(r.CounterDays) || len(ctrEvents) < len(r.CounterEvents) || len(ctrIDs) < len(r.CounterIDs)
			cp.CounterDays = ctrDays
			cp.CounterEvents = ctrEvents
			cp.CounterIDs = ctrIDs

			if heDay(cp.LastEvidenceAt) >= cutoff {
				best := ""
				for _, d := range distDays {
					if d > best {
						best = d
					}
				}
				if best == "" && earliest != "" && earliest < cutoff {
					best = earliest
				}
				cp.LastEvidenceAt = best
			}
			if heDay(cp.LastViolationAt) >= cutoff {
				best := ""
				for _, d := range violDays {
					if d > best {
						best = d
					}
				}
				for _, ev := range violEvents {
					if dd := heDay(ev.Day); dd > best {
						best = dd
					}
				}
				cp.LastViolationAt = best
			}
			if evStripped {
				cp.EvidenceCount = max(1, len(cp.EvidenceIDs))
			}
			if violStripped {
				if len(r.ViolationEvents) > 0 {
					cp.ViolationCount = max(ledger.UniqueViolationEvents(cp.ViolationEvents), len(cp.ViolationDays))
				} else {
					cp.ViolationCount = max(len(cp.ViolationDays), len(cp.ViolationIDs))
				}
			}
			if ctrStripped {
				cp.CounterCount = max(len(cp.CounterEvents), max(len(cp.CounterDays), len(cp.CounterIDs)))
			}
			cp.RecentViol14d = ledger.CountRecentViolations(&cp, asOf, ledger.RecentViolationDays)

			if cp.Status == ledger.StatusHard && cp.HardReason == ledger.HardViolationPromoted && violStripped &&
				!ledger.MeetsHardViolationThreshold(&cp, asOf) {
				cp.Status = ledger.StatusActive
				cp.HardReason = ""
			}
			// An evidence_auto promotion confirmed on/after cutoff had not happened yet; one whose days the slice
			// stripped below the minimum no longer stands. Either way StandingQualified re-judges it on daySt.
			if cp.Status == ledger.StatusActive && cp.ConfirmedBy == "evidence_auto" {
				ca := heDay(r.ConfirmedAt)
				if (ca != "" && ca >= cutoff) || (daysStripped && len(cp.DistinctDays) < ledger.PromoteActiveMinDays) {
					cp.Status = ledger.StatusProposed
				}
			}
			out.Rules[cp.ID] = &cp
			continue
		}

		cp := *r
		cp.EvidenceIDs = keptEvIDs
		cp.Subjects = slices.Clone(r.Subjects)
		cp.Categories = slices.Clone(r.Categories)
		cp.Poles = slices.Clone(r.Poles)
		out.Rules[cp.ID] = &cp
	}
	return out
}

// slicePortraitBefore returns a time-clean, leak-filtered clone of pt strictly before cutoff (YYYY-MM-DD).
// All 10 portrait dimensions retain their tags identically to the online serve path; memsrc exports the four
// private dimensions as Standing=false with exact Categories and Hub visible() enforces scene gating.
func slicePortraitBefore(pt *portrait.Portrait, fullSt *store.State, fullLedger, slicedLedger *ledger.State, f heFilter, cutoff, asOfDay string) *portrait.Portrait {
	if pt == nil {
		return nil
	}
	asOf := heDay(asOfDay)
	if asOf == "" {
		asOf = prevDay(cutoff)
	}
	out := portrait.New(pt.Lang)
	out.Version = pt.Version
	out.Mode = pt.Mode
	out.GeneratedAt = pt.GeneratedAt
	out.Day = pt.Day
	out.DataThrough = pt.DataThrough
	out.BasisHash = pt.BasisHash
	if cutoff != "" && heDay(out.DataThrough) >= cutoff {
		out.DataThrough = asOf
	}

	totalConfirmedGeneral := 0
	keptConfirmedGeneral := 0

	for _, sec := range pt.Sections {
		spec, ok := portrait.DimSpecOf(sec.Dimension)
		if !ok {
			continue
		}
		dstSec, _ := out.Section(spec.Key)
		if dstSec == nil {
			continue
		}
		dstSec.Summary = sec.Summary
		for _, cl := range sec.Claims {
			if cl.Status == entry.PortraitStatusRejected {
				continue
			}
			if spec.Group == portrait.GroupGeneral && cl.Status == entry.PortraitStatusConfirmed {
				totalConfirmedGeneral++
			}
			if f.leak[cl.ID] {
				continue
			}
			if f.project != "" && strings.Contains(cl.Shown(), f.project) {
				continue
			}

			var validEvIDs []string
			hadBacking, hasValidBacking := false, false
			earliestBacking := ""
			for _, eid := range cl.EvidenceIDs {
				if f.leak[eid] {
					hadBacking = true
					continue
				}
				if fullSt != nil {
					if e := fullSt.Entries[eid]; e != nil {
						hadBacking = true
						if f.entryOut(fullSt, e, cutoff) {
							continue
						}
						hasValidBacking = true
						if d := heDay(e.First); d != "" && (earliestBacking == "" || d < earliestBacking) {
							earliestBacking = d
						}
						validEvIDs = append(validEvIDs, eid)
						continue
					}
				}
				if fullLedger != nil && fullLedger.Rules[eid] != nil {
					hadBacking = true
					if slicedLedger != nil && slicedLedger.Rules[eid] != nil {
						hasValidBacking = true
						if d := heDay(slicedLedger.Rules[eid].FirstSeen); d != "" && (earliestBacking == "" || d < earliestBacking) {
							earliestBacking = d
						}
						validEvIDs = append(validEvIDs, eid)
					}
					continue
				}
				validEvIDs = append(validEvIDs, eid)
			}

			var validQuotes []portrait.PortraitQuote
			hadDatedQuotes, hasValidQuote := false, false
			earliestQuote := ""
			for _, q := range cl.Quotes {
				qd := heDay(q.Day)
				if q.Ref != "" && qd != "" && f.units[q.Ref+"@"+qd] {
					hadDatedQuotes = true
					continue
				}
				if qd != "" {
					hadDatedQuotes = true
					if cutoff != "" && qd >= cutoff {
						continue
					}
					hasValidQuote = true
					if earliestQuote == "" || qd < earliestQuote {
						earliestQuote = qd
					}
				}
				validQuotes = append(validQuotes, q)
			}

			if cutoff != "" {
				if hadBacking && !hasValidBacking {
					continue
				}
				if len(cl.EvidenceIDs) > 0 && len(validEvIDs) == 0 {
					continue
				}
				if hadDatedQuotes && !hasValidQuote && !hasValidBacking {
					continue
				}
				if !hasValidBacking && !hasValidQuote {
					if upd := heDay(cl.UpdatedAt); upd != "" && upd >= cutoff {
						continue
					}
				}
			}

			cp := cl
			cp.EvidenceIDs = validEvIDs
			cp.Quotes = validQuotes
			cp.Categories = slices.Clone(cl.Categories)
			cp.Subjects = slices.Clone(cl.Subjects)
			if cutoff != "" && heDay(cp.UpdatedAt) >= cutoff {
				switch {
				case earliestQuote != "":
					cp.UpdatedAt = earliestQuote
				case earliestBacking != "":
					cp.UpdatedAt = earliestBacking
				default:
					cp.UpdatedAt = asOf
				}
			}
			dstSec.Claims = append(dstSec.Claims, cp)
			if spec.Group == portrait.GroupGeneral && cp.Status == entry.PortraitStatusConfirmed {
				keptConfirmedGeneral++
			}
		}
	}

	if bio := strings.TrimSpace(pt.BioOverview); bio != "" {
		if f.project == "" || !strings.Contains(bio, f.project) {
			if cutoff == "" || totalConfirmedGeneral == 0 || keptConfirmedGeneral > 0 || (heDay(pt.DataThrough) != "" && heDay(pt.DataThrough) < cutoff) {
				out.BioOverview = bio
			}
		}
	}
	out.Normalize()
	return out
}

// buildHeV05DayBundle assembles the single-source time-clean state and memsrc.Extra slice (overview.Exits + carrier
// carrying LedgerItems, Portrait, and Focus PersonPortraits) as of explicit asOfDay, 1:1 isomorphic to online
// memory_source.go (no extension-side sensitive pre-filtering; Hub visible() gates scenes).
func buildHeV05DayBundle(st *store.State, ov *overview.State, f heFilter, cutoff, asOfDay string, v05 heV05Options) heV05DayBundle {
	fullSt := v05.SourceState
	if fullSt == nil {
		fullSt = st
	}
	if f.sliceBy == "" && v05.SliceBy != "" {
		f.sliceBy = v05.SliceBy
	}
	sliced := heTimeSlice(fullSt, f, cutoff)
	daySt := sliceDayStateFrom(fullSt, sliced, f, cutoff)
	asOf := heDay(asOfDay)
	if asOf == "" {
		asOf = asOfDayForCutoff(daySt, cutoff)
	}

	var extras []memsrc.Extra
	var cleanOv *overview.State
	if ov != nil {
		cleanOv = &overview.State{Patterns: map[string]*overview.Pattern{}}
		for id, p := range ov.Patterns {
			if p != nil && p.Used() && !f.patternOut(fullSt, p, cutoff) {
				cleanOv.Patterns[id] = p
			}
		}
		extras = overview.ExitsWithState(overview.ExitStateFor(daySt, false), cleanOv)
	}

	var bundle heV05DayBundle
	bundle.daySt = daySt
	bundle.dayOv = cleanOv
	bundle.asOfDay = asOf

	var carrier memsrc.Extra
	var slicedLedger *ledger.State
	if v05.Ledger != nil {
		slicedLedger = sliceLedgerBeforeAsOf(v05.Ledger, fullSt, f, cutoff, asOf)
		bundle.dayLedger = slicedLedger
		if slicedLedger != nil {
			// Single-source projection identical to memory_source.go: export all eligible items with full
			// Categories and OriginSpace intact as of the explicit asOfDay.
			items := slicedLedger.ExportResidentWithPolicy(daySt, asOf, v05.policy())
			carrier.LedgerItems = items
			bundle.ledgerItems = items
			bundle.ledgerEffectiveCount = len(items)
		}
	}

	if v05.Portrait != nil {
		slicedPt := slicePortraitBefore(v05.Portrait, fullSt, v05.Ledger, slicedLedger, f, cutoff, asOf)
		bundle.portrait = slicedPt
		if slicedPt != nil {
			pv := slicedPt.ExportView()
			for _, cl := range pv.Claims {
				if cl.Status == entry.PortraitStatusConfirmed && !entry.IsSensitivePortraitDim(cl.Dimension) {
					bundle.portraitConfirmedNonSen++
				}
			}
			if pv.BioOverview != "" || len(pv.Claims) > 0 {
				carrier.Portrait = &pv
			}
		}
	}

	if v05.IncludePeoplePortraits {
		pp := exportPersonPortraitsFromStateWithClaims(daySt, asOf, v05.focusLimit(), v05.lang(), true, sharedClaimsInput{}, nil)
		if len(pp) > 0 {
			carrier.PersonPortraits = pp
			bundle.personPortraits = pp
			bundle.peopleExportedCount = len(pp)
		}
	}

	if len(carrier.LedgerItems) > 0 || carrier.Portrait != nil || len(carrier.PersonPortraits) > 0 {
		extras = append(extras, carrier)
	}
	bundle.extras = extras
	return bundle
}

// compileV05ResidentLines compiles the real 0.5.1 four-section standing set via memsrc.HubPageWith (identical to
// online memory_source.go), returning "- <text>" lines in exact Band 0 -> [界] -> [画] -> [硬]/[契] -> [原] order.
func compileV05ResidentLines(daySt *store.State, extras []memsrc.Extra, budget int, asOfDay string) []string {
	res, _, err := memsrc.HubPageWith(daySt, nil, extras, memsrc.Params{
		Contribution:  memorySourceID,
		Limit:         memsrc.MaxLimit,
		ResidentBytes: budget,
		AsOfDay:       asOfDay,
	})
	// The day's state is read once: the page-pool and standing caches would keep it (and its pool) alive into the
	// next day's build.
	memsrc.ClearPagePoolCache()
	if err != nil {
		return nil
	}
	var lines []string
	for _, e := range res.Entries {
		if !e.Standing {
			break
		}
		if len(e.Categories) > 0 || e.OriginSpace != "" || strings.HasPrefix(e.ID, "person:") || strings.HasPrefix(e.ID, "portrait:cat:") {
			continue
		}
		lines = append(lines, "- "+e.Text)
	}
	return lines
}

// heMemories are the arms' memories for one filter, in one budget (legacy v0.4 path).
func heMemories(st *store.State, ov *overview.State, cog []string, f heFilter, cutoff string, budget int) map[string]string {
	return heMemoriesWithV05(st, ov, cog, f, cutoff, budget, heV05Options{})
}

// heMemoriesWithV05 builds the arms' memories for one filter and budget. When v05 is enabled (-ledger, -portrait, or
// -include-people-portraits), mem["resident"] delegates to the real 0.5.1 four-section standing compiler
// (memsrc.HubPageWith / CompileResident) with ResidentBytes=budget; otherwise it preserves legacy v0.4 behavior.
func heMemoriesWithV05(st *store.State, ov *overview.State, cog []string, f heFilter, cutoff string, budget int, v05 heV05Options) map[string]string {
	return heMemoriesV05(st, ov, cog, f, cutoff, budget, v05, false)
}

// heMemoriesV05 is heMemoriesWithV05; with skipV05Resident the v05 resident compile is left out (mem["resident"]
// stays unset) for a caller that replaces it anyway (the v06 standing allocation), saving a day bundle per call.
func heMemoriesV05(st *store.State, ov *overview.State, cog []string, f heFilter, cutoff string, budget int, v05 heV05Options, skipV05Resident bool) map[string]string {
	mem := map[string]string{"none": ""}
	tpl := st.TemplateQuotes()
	// scatter: memory.entries' order up to beta.49.
	var pool []*entry.Entry
	for _, e := range st.Entries {
		if memsrc.Pool(st, e) && len(e.Cats()) == 0 && e.OriginSpace == "" && !f.entryOut(st, e, cutoff) {
			pool = append(pool, e)
		}
	}
	sort.Slice(pool, func(i, j int) bool {
		a, b := pool[i], pool[j]
		if sa, sb := exits.Usable(st, a), exits.Usable(st, b); sa != sb {
			return sa
		}
		if ra, rb := memsrc.LegacyRankInState(st, a), memsrc.LegacyRankInState(st, b); ra != rb {
			return ra > rb
		}
		if a.Last != b.Last {
			return a.Last > b.Last
		}
		return a.ID < b.ID
	})
	var lines []string
	size := 0
	for _, e := range pool {
		if size > budget {
			break
		}
		l := "- " + heClip(e.Shown(), 200)
		lines = append(lines, l)
		size += len(l) + 1
	}
	mem["scatter"] = heFit(lines, budget)
	// overview: the backtest's used patterns.
	var ovCands []memsrc.Candidate
	absorbed := map[string]bool{}
	coveredByPat := map[string][]string{}
	var contractTexts []string
	l1LatestDay := ""
	lines = lines[:0]
	if ov != nil {
		for _, p := range ov.Sorted(func(p *overview.Pattern) bool {
			return p.Used() && len(p.Categories) == 0 && p.OriginSpace == "" && !f.patternOut(st, p, cutoff)
		}) {
			lines = append(lines, "- "+overview.Text(p))
			if k := entry.KindOfFacet(p.Facet); k != "" && !entry.TemplateBackedWithEvidence(st.Entries, st.EntryEvidence, p.EvidenceIDs, tpl, st.QuoteOf) {
				if p.LastEvidence > l1LatestDay {
					l1LatestDay = p.LastEvidence
				}
				bucket := memsrc.BucketPrinciple
				maxBytes := memsrc.PrincipleTextMost
				if p.IsContract() {
					bucket = memsrc.BucketContract
					maxBytes = memsrc.ContractTextMost
				}
				body, suffix := overview.StandingParts(p)
				quotes := p.UniqueQuotes
				if quotes <= 0 {
					quotes = p.SourcesCount
				}
				prefix := memsrc.StandingPrefix(bucket, p.Hard, p.Polarity)
				txt := memsrc.FormatResidentLine(prefix+body, suffix, maxBytes)
				ovCands = append(ovCands, memsrc.Candidate{
					ID:        p.ID,
					Text:      txt,
					Kind:      k,
					Bucket:    bucket,
					Facet:     p.Facet,
					L1:        true,
					Hard:      p.Hard,
					Score:     overview.Score(p),
					Days:      quotes,
					Last:      p.LastEvidence,
					Polarity:  p.Polarity,
					Dimension: p.Dimension,
				})
				if len(p.CoveredIDs) > 0 {
					coveredByPat[p.ID] = p.CoveredIDs
				}
				if bucket == memsrc.BucketContract {
					for _, id := range p.EvidenceIDs {
						absorbed[id] = true
					}
					for _, id := range p.CoveredIDs {
						absorbed[id] = true
					}
					contractTexts = append(contractTexts, txt)
				}
			}
		}
	}
	mem["overview"] = heFit(lines, budget)
	// cogpipe: its injected text as it is, without lines naming the left-out project.
	lines = lines[:0]
	for _, l := range cog {
		if f.project != "" && strings.Contains(l, f.project) {
			continue
		}
		lines = append(lines, l)
	}
	mem["cogpipe"] = heFit(lines, budget)
	// l0 and resident: the new outlet's choice (mirroring memsrc.workStandingSet, v0.4.0 three-section + hot-slot).
	var l0Cands, hotCands []memsrc.Candidate
	cutoffTime, _ := time.Parse("2006-01-02", cutoff)
	for _, e := range pool {
		if !cutoffTime.IsZero() {
			hc, ok := memsrc.HotSlotCandidate(st, e, tpl, cutoffTime)
			if !ok && l1LatestDay != "" {
				hc, ok = memsrc.UnabsorbedRuleHotCandidate(st, e, tpl, l1LatestDay, cutoffTime)
			}
			if ok && (hc.Pinned || (!absorbed[e.ID] && !slices.ContainsFunc(contractTexts, func(t string) bool { return norm.Jaccard(t, hc.Text) >= 0.45 }))) {
				hotCands = append(hotCands, hc)
			}
		}
		if c, ok := memsrc.CuratedCandidate(st, e, tpl); ok {
			l0Cands = append(l0Cands, c)
		}
	}
	most := memsrc.ResidentMostFor(budget)
	join := func(cs []memsrc.Candidate) string {
		var ls []string
		for _, c := range cs {
			ls = append(ls, "- "+c.Text)
		}
		return heFit(ls, budget)
	}
	mem["l0"] = join(memsrc.ResidentWithin(l0Cands, budget, most))
	if v05.enabled() {
		if skipV05Resident {
			return mem
		}
		bundle := buildHeV05DayBundle(st, ov, f, cutoff, asOfDayForCutoff(st, cutoff), v05)
		mem["resident"] = heFit(compileV05ResidentLines(bundle.daySt, bundle.extras, budget, bundle.asOfDay), memsrc.ClampResidentBytes(budget))
		return mem
	}
	resCands := append(slices.Clone(l0Cands), ovCands...)
	resCands = append(resCands, hotCands...)
	_ = coveredByPat
	mem["resident"] = join(memsrc.ResidentWithin(resCands, budget, most))
	return mem
}

var heArms = []string{"none", "scatter", "overview", "cogpipe", "l0", "resident"}

type heResult struct {
	Model  string                                   `json:"model"`
	Cutoff string                                   `json:"cutoff"`
	N      map[string]int                           `json:"n"`
	Score  map[string]map[string]map[string]float64 `json:"score"` // budget → arm → kind (and "all", "understanding") → share right
	Chars  map[string]map[string]int                `json:"bytes"` // budget → arm → bytes of the global memory
	PerQ   map[string]map[string]map[string]int     `json:"per_q"` // budget → arm → question → right (0–2)
	Notes  []string                                 `json:"notes,omitempty"`
}

func hardevalRun(args []string) error {
	fs := flag.NewFlagSet("hardeval run", flag.ContinueOnError)
	statePath := fs.String("state", "", "a copy of state.json (read only)")
	ovPath := fs.String("overview", "", "patterns built before the cutoff (overview-backtest.json)")
	ledgerPath := fs.String("ledger", "", "optional v0.5 ledger-state.json (read only)")
	portraitPath := fs.String("portrait", "", "optional v0.5 portrait.json (read only)")
	includePeopleFlag := fs.Bool("include-people-portraits", false, "expose Focus people dual-channel exports (defaults to true when -ledger or -portrait is set)")
	cogPath := fs.String("cogpipe", "", "the old pipeline's injected text built before the cutoff (optional)")
	out := fs.String("out", "", "the directory hardeval build wrote")
	cmd := fs.String("model-cmd", "claude", "the model command line")
	mdl := fs.String("model", "claude-sonnet-5-5", "the model that answers")
	label := fs.String("label", "baseline", "name of this reading (results-<label>.json)")
	arms := fs.String("arms", strings.Join(heArms, ","), "arms to answer")
	if err := fs.Parse(args); err != nil {
		return err
	}
	st, err := readState(*statePath)
	if err != nil {
		return err
	}
	ls, err := loadLedgerFile(*ledgerPath)
	if err != nil {
		return err
	}
	pt, err := loadPortraitFile(*portraitPath)
	if err != nil {
		return err
	}
	v05 := heV05Options{
		Ledger:                 ls,
		Portrait:               pt,
		IncludePeoplePortraits: parseIncludePeopleFlag(fs, *includePeopleFlag, *ledgerPath, *portraitPath),
		SourceState:            st,
	}
	raw, err := os.ReadFile(filepath.Join(*out, "questions.json"))
	if err != nil {
		return err
	}
	var qs heQuestions
	if err := json.Unmarshal(raw, &qs); err != nil {
		return err
	}
	var ov *overview.State
	if *ovPath != "" {
		b, err := os.ReadFile(*ovPath)
		if err != nil {
			return err
		}
		ov = &overview.State{}
		if err := json.Unmarshal(b, ov); err != nil {
			return err
		}
	}
	var cog []string
	if *cogPath != "" {
		b, err := os.ReadFile(*cogPath)
		if err != nil {
			return err
		}
		for _, l := range strings.Split(string(b), "\n") {
			if strings.TrimSpace(l) != "" {
				cog = append(cog, l)
			}
		}
	}
	// The filters: one for K1 and K2 together (every question's leak), one per K3 project.
	all := heFilter{leak: map[string]bool{}, units: map[string]bool{}}
	for _, q := range qs.Questions {
		for _, id := range q.Leak {
			all.leak[id] = true
		}
		for _, u := range q.Units {
			all.units[u] = true
		}
	}
	groups := map[string][]*heQuestion{}
	for i := range qs.Questions {
		q := &qs.Questions[i]
		groups[q.Project] = append(groups[q.Project], q)
	}
	m := heCLI(*cmd, *mdl, filepath.Join(*out, "cache"))
	res := heResult{Model: *mdl, Cutoff: qs.Cutoff, N: map[string]int{}, Score: map[string]map[string]map[string]float64{},
		Chars: map[string]map[string]int{}, PerQ: map[string]map[string]map[string]int{}}
	for _, q := range qs.Questions {
		res.N[q.Kind]++
	}
	want := strings.Split(*arms, ",")
	samples := map[string]string{}
	for _, budget := range []int{heTight, heWide} {
		bk := fmt.Sprint(budget)
		res.Score[bk], res.Chars[bk], res.PerQ[bk] = map[string]map[string]float64{}, map[string]int{}, map[string]map[string]int{}
		for project, gq := range groups {
			memguard.EnsureHeadroomThrottled()
			f := all
			if project != "" {
				f = heFilter{leak: all.leak, units: all.units, project: project}
			}
			mems := heMemoriesWithV05(st, ov, cog, f, qs.Cutoff, budget, v05)
			for _, arm := range want {
				if project == "" {
					res.Chars[bk][arm] = len(mems[arm])
					samples[bk+"/"+arm] = mems[arm]
				}
				if arm != "none" && strings.TrimSpace(mems[arm]) == "" {
					res.Notes = append(res.Notes, fmt.Sprintf("%s/%s: empty memory for group %q", bk, arm, project))
				}
				var asked []heAsked
				for _, q := range gq {
					asked = append(asked, heOrders(q)...)
				}
				picks, err := heAsk(context.Background(), m, mems[arm], asked)
				if err != nil {
					return fmt.Errorf("%s/%s: %w", bk, arm, err)
				}
				if res.PerQ[bk][arm] == nil {
					res.PerQ[bk][arm] = map[string]int{}
				}
				for _, a := range asked {
					if picks[a.key] == a.answer {
						res.PerQ[bk][arm][a.q.ID]++
					}
				}
			}
		}
		for _, arm := range want {
			sc := map[string]float64{}
			tot := map[string]int{}
			for _, q := range qs.Questions {
				r := float64(res.PerQ[bk][arm][q.ID]) / 2
				for _, k := range heBuckets(q.Kind) {
					sc[k] += r
					tot[k]++
				}
			}
			for k := range sc {
				sc[k] /= float64(tot[k])
			}
			res.Score[bk][arm] = sc
		}
	}
	b, _ := json.MarshalIndent(res, "", " ")
	if err := os.WriteFile(filepath.Join(*out, "results-"+*label+".json"), b, 0o600); err != nil {
		return err
	}
	sb, _ := json.MarshalIndent(samples, "", " ")
	if err := os.WriteFile(filepath.Join(*out, "memories-"+*label+".json"), sb, 0o600); err != nil {
		return err
	}
	fmt.Print(heTable(res, qs.Questions, want))
	return os.WriteFile(filepath.Join(*out, "results-"+*label+".md"), []byte(heTable(res, qs.Questions, want)), 0o600)
}

// heBuckets are the readings a question counts in: its kind, all, and understanding (K1, K3) or rules (K2).
func heBuckets(kind string) []string {
	side := "understanding"
	if kind == heKindCorrection {
		side = "rules"
	}
	return []string{kind, "all", side}
}

// heTable is the readings as a table, and each arm's wins, ties and losses against l0 question by question.
func heTable(res heResult, qs []heQuestion, arms []string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "hard evaluation, model %s, cutoff %s, n %v\n", res.Model, res.Cutoff, res.N)
	for _, budget := range []int{heTight, heWide} {
		bk := fmt.Sprint(budget)
		fmt.Fprintf(&b, "\n### budget %s bytes\n\n| arm | bytes | K1 | K2 | K3 | understanding | rules | all | vs l0 (win/tie/loss for l0) |\n|---|---|---|---|---|---|---|---|---|\n", bk)
		for _, arm := range arms {
			s := res.Score[bk][arm]
			w, t, l := 0, 0, 0
			for _, q := range qs {
				a, o := res.PerQ[bk]["l0"][q.ID], res.PerQ[bk][arm][q.ID]
				switch {
				case a > o:
					w++
				case a < o:
					l++
				default:
					t++
				}
			}
			fmt.Fprintf(&b, "| %s | %d | %.0f%% | %.0f%% | %.0f%% | %.0f%% | %.0f%% | %.0f%% | %d/%d/%d |\n", arm, res.Chars[bk][arm],
				100*s[heKindTradeoff], 100*s[heKindCorrection], 100*s[heKindCross], 100*s["understanding"], 100*s["rules"], 100*s["all"], w, t, l)
		}
	}
	for _, n := range res.Notes {
		fmt.Fprintln(&b, "- note:", n)
	}
	return b.String()
}

func heClip(s string, n int) string {
	r := []rune(strings.TrimSpace(s))
	if len(r) <= n {
		return string(r)
	}
	return string(r[:n])
}
