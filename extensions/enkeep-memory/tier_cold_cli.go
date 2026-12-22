package main

// The tier-cold subcommand writes, checks or undoes the cold tier of a state directory without a hub:
//
//	enkeep-memory tier-cold -state DIR [-as-of YYYY-MM-DD] [-dry] [-verify] [-report FILE] [-promote-mode MODE]
//	enkeep-memory tier-cold -state DIR -rehydrate
//
// The default writes a cold generation now (what a pass's release does), with the ledger, overview and portrait
// beside the state naming what must stay hot. -dry only reports the selection. -verify fingerprints the exits before
// and after (the resident compile and every hub page at 4K and 16K, the ledger export, a portrait build, the overview
// refresh) and checks the hot and cold tiers together hold every entry, digest body and other field the state held:
// any difference is an error. -rehydrate moves everything back into state.json and removes the cold tier.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/graph"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/overview"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/people"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/portrait"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/profile"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

type tierColdReport struct {
	StateDir       string                    `json:"-"`
	AsOf           string                    `json:"as_of"`
	Dry            bool                      `json:"dry,omitempty"`
	Rehydrated     bool                      `json:"rehydrated,omitempty"`
	StateBytesPre  int64                     `json:"state_bytes_pre"`
	StateBytesPost int64                     `json:"state_bytes_post"`
	Selection      *tierColdSelection        `json:"selection,omitempty"`
	Compact        *store.CompactStateReport `json:"compact,omitempty"`
	Retier         *store.ColdRetierReport   `json:"retier,omitempty"`
	Manifest       *store.ColdManifest       `json:"manifest,omitempty"`
	Verify         *tierColdVerify           `json:"verify,omitempty"`
	Sidecars       map[string]sidecarHashes  `json:"sidecars,omitempty"`
}

type tierColdSelection struct {
	Cold     int            `json:"cold"`
	Hot      int            `json:"hot"`
	ByReason map[string]int `json:"by_reason,omitempty"`
	Kept     map[string]int `json:"kept_hot,omitempty"`
	HotWhy   map[string]int `json:"hot_why,omitempty"`
}

type sidecarHashes struct {
	Pre  string `json:"pre"`
	Post string `json:"post"`
}

type tierColdVerify struct {
	ExitsPre     map[string]string `json:"exits_pre"`
	ExitsPost    map[string]string `json:"exits_post"`
	ExitDiffs    []string          `json:"exit_diffs,omitempty"`
	EntriesPre   int               `json:"entries_pre"`
	EntriesPost  int               `json:"entries_union_post"`
	EntryDiffs   int               `json:"entry_diffs"`
	EntryMissing int               `json:"entry_missing"`
	// ArchivedEarlier counts entries found only in archive/entries-cold.jsonl from an earlier compaction.
	ArchivedEarlier int      `json:"archived_earlier,omitempty"`
	DigestsPre      int      `json:"digest_bodies_pre"`
	DigestDiffs     int      `json:"digest_diffs"`
	FieldDiffs      []string `json:"field_diffs,omitempty"`
	EvidencePre     int      `json:"evidence_pre"`
	EvidencePost    int      `json:"evidence_union_post"`
	QuotesPre       int      `json:"quotes_pre"`
	QuotesPost      int      `json:"quotes_union_post"`
	OK              bool     `json:"ok"`
}

func tierColdCmd(args []string) error {
	fs := flag.NewFlagSet("tier-cold", flag.ContinueOnError)
	stateDir := fs.String("state", "", "the state directory (state.json); changed in place unless -dry")
	asOf := fs.String("as-of", "", "the day the selection is made as of (default: the state's latest active day)")
	dry := fs.Bool("dry", false, "report the selection only; write nothing")
	verify := fs.Bool("verify", false, "fingerprint the exits and the union before and after; any difference fails")
	rehydrate := fs.Bool("rehydrate", false, "move the cold tier back into state.json and remove it")
	compact := fs.Bool("compact", false, "run the weekly compaction (CompactState) as of the same day first")
	reportPath := fs.String("report", "", "write the report as JSON here (0600)")
	promoteMode := fs.String("promote-mode", "active", "ledger promote mode for the exit fingerprints")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *stateDir == "" {
		return errors.New("-state is required")
	}
	statePath := filepath.Join(*stateDir, "state.json")
	fi, err := os.Stat(statePath)
	if err != nil {
		return err
	}
	rep := &tierColdReport{StateDir: *stateDir, AsOf: *asOf, Dry: *dry, StateBytesPre: fi.Size()}
	sidecars := []string{"ledger-state.json", "overview-state.json", "portrait.json", "quotes-v3.jsonl", "items-v3.json", "done-index.jsonl", "profile-summary.json"}
	rep.Sidecars = map[string]sidecarHashes{}
	for _, name := range sidecars {
		rep.Sidecars[name] = sidecarHashes{Pre: tierFileSHA256(filepath.Join(*stateDir, name))}
	}

	var pre *tierColdUnion
	var exitsPre map[string]string
	if *verify && !*rehydrate {
		if exitsPre, err = tierColdExits(*stateDir, *promoteMode); err != nil {
			return fmt.Errorf("exits before: %w", err)
		}
		runtime.GC()
		if pre, err = tierColdUnionOf(statePath); err != nil {
			return fmt.Errorf("union before: %w", err)
		}
		runtime.GC()
	}

	st, err := store.Open(*stateDir)
	if err != nil {
		return err
	}
	st.SetColdKeep(tierColdKeep(*stateDir))
	st.Lock()
	switch {
	case *rehydrate:
		err = st.Rehydrate()
		rep.Rehydrated = err == nil
	case *dry:
		if rel, lerr := st.AcquireCold(); lerr != nil {
			err = lerr
		} else {
			day := *asOf
			if day == "" {
				day = latestActiveDay(st.S)
			}
			rep.AsOf = day
			var keep map[string]bool
			if fn := tierColdKeep(*stateDir); fn != nil {
				keep = fn(st.S)
			}
			sel := store.SelectCold(st.S, day, keep)
			rep.Selection = &tierColdSelection{Cold: len(sel.Cold), Hot: len(st.S.Entries) - len(sel.Cold), ByReason: sel.ByReason, Kept: sel.Kept, HotWhy: sel.HotWhy}
			_ = rel // a dry run never releases: the release would re-tier
		}
	default:
		if *compact {
			day := *asOf
			if day == "" {
				day = latestActiveDay(st.S)
			}
			if rep.Compact, err = st.CompactState(day, false); err != nil {
				break
			}
		}
		err = st.Retier(*asOf)
		rep.Retier = st.LastRetier()
		if rep.Retier != nil {
			rep.AsOf = rep.Retier.AsOf
		}
	}
	rep.Manifest = st.ColdManifest()
	st.Unlock()
	st = nil
	if err != nil {
		return err
	}
	runtime.GC()
	if fi, err := os.Stat(statePath); err == nil {
		rep.StateBytesPost = fi.Size()
	}
	for _, name := range sidecars {
		h := rep.Sidecars[name]
		h.Post = tierFileSHA256(filepath.Join(*stateDir, name))
		rep.Sidecars[name] = h
	}

	var verr error
	if *verify && !*rehydrate {
		v := &tierColdVerify{ExitsPre: exitsPre}
		if v.ExitsPost, err = tierColdExits(*stateDir, *promoteMode); err != nil {
			return fmt.Errorf("exits after: %w", err)
		}
		for _, k := range sortedKeysOf(v.ExitsPre) {
			if v.ExitsPost[k] != v.ExitsPre[k] {
				v.ExitDiffs = append(v.ExitDiffs, k)
			}
		}
		runtime.GC()
		post, err := tierColdUnionOf(statePath)
		if err != nil {
			return fmt.Errorf("union after: %w", err)
		}
		if *compact {
			// The compaction moved history past its hot window to archive/: it counts as kept when it is there.
			arch := &store.Store{Dir: *stateDir}
			archived := map[string][32]byte{}
			_ = arch.StreamArchivedDigests(func(k string, d *store.Digest) error {
				if d != nil {
					archived[k] = digestHash(d) // appended in order: the last copy of a key is the latest
				}
				return nil
			})
			for k, h := range archived {
				if _, ok := post.digests[k]; !ok {
					post.digests[k] = h
				}
			}
			if f, err := os.Open(filepath.Join(*stateDir, "archive", "entries-cold.jsonl")); err == nil {
				dec := json.NewDecoder(f)
				for {
					var e entry.Entry
					if err := dec.Decode(&e); err != nil {
						break
					}
					if _, ok := post.entries[e.ID]; !ok && e.ID != "" {
						post.entries[e.ID] = entryHash(&e, post)
					}
				}
				f.Close()
			}
			for _, k := range []string{"done", "items", "rejections", "digs", "proposals", "runs", "legacy_memory"} {
				delete(pre.fields, k)
				delete(post.fields, k)
			}
		}
		v.EntriesPre, v.EntriesPost = len(pre.entries), len(post.entries)
		for id, h := range pre.entries {
			ph, ok := post.entries[id]
			if !ok {
				v.EntryMissing++
			} else if ph != h {
				v.EntryDiffs++
			}
		}
		v.DigestsPre = len(pre.digests)
		for k, h := range pre.digests {
			if post.digests[k] != h {
				v.DigestDiffs++
			}
		}
		for _, k := range sortedKeysOf(pre.fields) {
			if post.fields[k] != pre.fields[k] {
				v.FieldDiffs = append(v.FieldDiffs, k)
			}
		}
		v.EvidencePre, v.EvidencePost = pre.evidence, post.evidence
		v.QuotesPre, v.QuotesPost = pre.quotes, post.quotes
		for id := range post.entries {
			if _, ok := pre.entries[id]; !ok {
				v.ArchivedEarlier++ // in archive/ from a compaction before this run
			}
		}
		// Every entry is compared by its full content (evidence and quote references included): none missing and
		// none changed is the lossless round trip; the counts must agree once the earlier archive is set apart.
		v.OK = len(v.ExitDiffs) == 0 && v.EntryMissing == 0 && v.EntryDiffs == 0 && v.DigestDiffs == 0 &&
			len(v.FieldDiffs) == 0 && v.EntriesPre == v.EntriesPost-v.ArchivedEarlier &&
			(*compact || (v.EvidencePre == v.EvidencePost && v.QuotesPre == v.QuotesPost))
		for name, h := range rep.Sidecars {
			if *compact && (name == "items-v3.json" || name == "done-index.jsonl" || name == "quotes-v3.jsonl") {
				continue // the compaction's own files: checked by its report and the union
			}
			if h.Pre != h.Post {
				v.OK = false
				v.FieldDiffs = append(v.FieldDiffs, "sidecar:"+name)
			}
		}
		rep.Verify = v
		if !v.OK {
			verr = fmt.Errorf("verify failed: exits %v, entries missing %d changed %d, digests %d, fields %v",
				v.ExitDiffs, v.EntryMissing, v.EntryDiffs, v.DigestDiffs, v.FieldDiffs)
		}
	}
	b, _ := json.MarshalIndent(rep, "", "  ")
	if *reportPath != "" {
		if err := os.WriteFile(*reportPath, append(b, '\n'), 0o600); err != nil {
			return err
		}
	}
	fmt.Println(string(b))
	return verr
}

// tierColdKeep is the keep hook of the service (installColdKeep) over the sidecars on disk.
func tierColdKeep(dir string) store.ColdKeepFunc {
	return func(st *store.State) map[string]bool {
		var ls *ledger.State
		if h, err := ledger.Open(dir); err == nil && h != nil {
			ls = h.Snapshot()
		}
		var ov *overview.State
		if h, err := overview.Open(dir); err == nil && h != nil {
			ov = h.Snapshot()
		}
		pt, _ := portrait.LoadExisting(dir)
		return coldKeepIDs(st, ls, ov, pt, coldKeepLangs("zh-Hans"))
	}
}

// tierColdExits fingerprints what the exits answer from the state directory as the service opens it (hot tier only
// when there is a cold one): the resident compile and every hub page at 4K and 16K with the counts, the ledger
// export, a portrait build and the overview's light refresh, with a fixed clock.
func tierColdExits(dir, promoteMode string) (map[string]string, error) {
	memsrc.ClearPagePoolCache()
	defer memsrc.ClearPagePoolCache()
	st, err := store.Open(dir)
	if err != nil {
		return nil, err
	}
	var led *ledger.State
	if lh, err := ledger.Open(dir); err == nil && lh != nil {
		led = lh.Snapshot()
	}
	var ov *overview.State
	if oh, err := overview.Open(dir); err == nil && oh != nil {
		ov = oh.Snapshot()
	}
	pt, _ := portrait.LoadExisting(dir)
	prof, _ := profile.Load(dir)
	st.Lock()
	proj := st.ReadProjection(time.Now())
	st.Unlock()
	out := map[string]string{}
	day := latestActiveDay(proj)
	now, _ := time.Parse("2006-01-02", day)
	if now.IsZero() {
		now = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	}
	now = now.Add(12 * time.Hour)

	var extras []memsrc.Extra
	if ov != nil {
		extras = overview.ExitsWithState(overview.ExitStateFor(proj, false), ov)
	}
	var carrier memsrc.Extra
	if led != nil {
		carrier.LedgerItems = led.ExportResidentWithPolicy(proj, day, ledgerPolicyFor(promoteMode))
		out["ledger_export"] = jsonSHA256(carrier.LedgerItems)
	}
	if pt != nil {
		pv := pt.ExportView()
		if pv.BioOverview != "" || len(pv.Claims) > 0 {
			carrier.Portrait = &pv
		}
	}
	if len(proj.Contacts) > 0 {
		carrier.PersonPortraits = exportPersonPortraitsFromStateWithClaims(proj, day, 0, "zh-Hans", true, sharedClaimsInput{}, nil)
		out["person_portraits"] = jsonSHA256(carrier.PersonPortraits)
		out["longtail_person_cards"] = hashLongTailPersonCards(proj, day, "zh-Hans")
	}
	if len(carrier.LedgerItems) > 0 || carrier.Portrait != nil || len(carrier.PersonPortraits) > 0 {
		extras = append(extras, carrier)
	}
	out["template_quotes"] = jsonSHA256(sortedKeysOf(proj.TemplateQuotes()))
	for _, budget := range []int{evalBudget4K, evalBudgetMax} {
		cands, _ := memsrc.CompileResidentWithOptions(proj, extras, budget, memsrc.CompileOptions{AsOfDay: day})
		out[fmt.Sprintf("resident_%d", budget)] = jsonSHA256(cands)
		h := sha256.New()
		after := ""
		pages := 0
		var counts memsrc.Counts
		for {
			res, n, err := memsrc.HubPageWith(proj, prof, extras, memsrc.Params{
				Contribution:  memorySourceID,
				Limit:         memsrc.MaxLimit,
				After:         after,
				ResidentBytes: budget,
				AsOfDay:       day,
			})
			if err != nil {
				return nil, err
			}
			counts = n
			b, _ := json.Marshal(res)
			h.Write(b)
			pages++
			if !res.HasMore || res.After == "" || res.After == after || pages > 10000 {
				break
			}
			after = res.After
		}
		out[fmt.Sprintf("hub_pages_%d", budget)] = hex.EncodeToString(h.Sum(nil))
		out[fmt.Sprintf("hub_counts_%d", budget)] = jsonSHA256(counts)
		memsrc.ClearPagePoolCache()
	}
	// The portrait build and overview refresh below get no applicability merge
	// on purpose: they only feed digests that compare the state before and after
	// compaction, so they run off unless ENKEEP_APPLICABILITY_MERGE says
	// otherwise, both sides read the same override, and no state directory is
	// passed, so nothing is written.
	built := portrait.Build(proj, portrait.BuildOptions{
		Now:              now,
		Lang:             "zh-Hans",
		DataThrough:      day,
		LedgerItems:      carrier.LedgerItems,
		Existing:         pt,
		RejectedLineages: rejectedLineagesOf(led),
	})
	built.GeneratedAt = ""
	out["portrait_build"] = jsonSHA256(built)
	if ov != nil {
		var cp overview.State
		if b, err := json.Marshal(ov); err == nil && json.Unmarshal(b, &cp) == nil {
			overview.Refresh(proj, &cp, now)
			out["overview_refresh"] = jsonSHA256(&cp)
		}
	}
	return out, nil
}

func rejectedLineagesOf(ls *ledger.State) []entry.LineageTombstone {
	if ls == nil {
		return nil
	}
	return ls.RejectedLineages
}

// hashLongTailPersonCards builds and renders every non-Focus contact card (reading cold people entries on demand via
// the v2 person_index segment) and returns the SHA-256 of the deterministic concatenation of cards and rendered pages.
func hashLongTailPersonCards(st *store.State, day, lang string) string {
	if st == nil || len(st.Contacts) == 0 {
		return ""
	}
	in := people.Input{
		Entries:         st.Entries,
		Contacts:        st.Contacts,
		Merges:          st.PersonMerges,
		GraphMerges:     graph.PersonMergesFromGraph(st),
		Switches:        st.Switches,
		Rhythm:          st.Rhythm,
		QuoteOf:         st.QuoteOf,
		EvidenceOf:      st.EntryEvidence,
		MemberSummaryOf: st.MemberSummaryOf,
		QuoteHint:       st.QuoteHintLookup(),
		Today:           day,
		ColdForPerson:   st.ColdEntriesForPerson,
		ColdEntryByID:   st.ColdEntryByID,
	}
	if loader := st.NewColdPersonLoader(); loader != nil {
		defer loader.Close()
		in.ColdForPerson = loader.ForPerson
	}
	idx := people.NewCardIndex(in)
	focusKeys := map[string]bool{}
	for _, ct := range people.FocusRoster(st.Contacts, people.DefaultFocusLimit, day) {
		if ct == nil {
			continue
		}
		focusKeys[idx.Key(ct.Person)] = true
	}
	h := sha256.New()
	seen := map[string]bool{}
	for _, ct := range people.Ranked(st.Contacts) {
		if ct == nil {
			continue
		}
		key := idx.Key(ct.Person)
		if focusKeys[key] || seen[key] {
			continue
		}
		seen[key] = true
		card := idx.BuildCard(ct.Person)
		if card == nil {
			continue
		}
		page := people.RenderPage(card, people.Options{Inferred: true, Today: day, Lang: lang})
		// Compare every card field affecting rendered output (Actions counts dead retired entries that
		// CompactState may archive out of state.json; live lines, quotes, pending, hidden, and RenderPage must match 100%).
		cp := *card
		cp.Actions = 0
		b1, _ := json.Marshal(&cp)
		b2, _ := json.Marshal(page)
		h.Write(b1)
		h.Write([]byte{'\n'})
		h.Write(b2)
		h.Write([]byte{'\n'})
	}
	return hex.EncodeToString(h.Sum(nil))
}

// tierColdUnion is the content of a state directory read in full (store.Load: hot and cold merged).
type tierColdUnion struct {
	entries  map[string][32]byte
	digests  map[string][32]byte
	fields   map[string][32]byte
	evidence int
	quotes   int
}

func tierColdUnionOf(statePath string) (*tierColdUnion, error) {
	st, err := store.Load(statePath)
	if err != nil {
		return nil, err
	}
	u := &tierColdUnion{entries: make(map[string][32]byte, len(st.Entries)), digests: map[string][32]byte{}, fields: map[string][32]byte{}}
	for id, e := range st.Entries {
		if e == nil {
			continue
		}
		u.entries[id] = entryHash(e, u)
	}
	for k, d := range st.Digests {
		if d == nil || (len(d.Points) == 0 && len(d.Items) == 0) {
			continue
		}
		u.digests[k] = digestHash(d)
	}
	// Every other field, canonicalized (null, {} and [] alike), so a re-save's normalization is not a difference.
	st.Entries, st.Digests = nil, nil
	raw, err := json.Marshal(st)
	if err != nil {
		return nil, err
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(raw, &top); err != nil {
		return nil, err
	}
	for k, v := range top {
		if k == "entries" || k == "digests" {
			continue
		}
		var x any
		_ = json.Unmarshal(v, &x)
		if isEmptyJSON(x) {
			continue
		}
		b, _ := json.Marshal(x)
		u.fields[k] = sha256.Sum256(b)
	}
	return u, nil
}

// entryHash is e's content hash as state.json writes it (an absent evidence list and an empty one differ), counting
// its evidence into u.
func entryHash(e *entry.Entry, u *tierColdUnion) [32]byte {
	u.evidence += len(e.Evidence)
	for _, ev := range e.Evidence {
		if ev.HasQuote() {
			u.quotes++
		}
	}
	b, _ := json.Marshal(e)
	return sha256.Sum256(b)
}

func digestHash(d *store.Digest) [32]byte {
	b, _ := json.Marshal(struct {
		P []store.Point
		I []string
	}{d.Points, d.Items})
	return sha256.Sum256(b)
}

func isEmptyJSON(x any) bool {
	switch v := x.(type) {
	case nil:
		return true
	case map[string]any:
		return len(v) == 0
	case []any:
		return len(v) == 0
	case string:
		return v == ""
	case float64:
		return v == 0
	case bool:
		return !v
	}
	return false
}

func jsonSHA256(v any) string {
	b, _ := json.Marshal(v)
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

func tierFileSHA256(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return ""
	}
	return hex.EncodeToString(h.Sum(nil))
}

func sortedKeysOf[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
