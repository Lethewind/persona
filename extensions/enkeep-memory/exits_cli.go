package main

// Offline exit compile and look-up on a copy of the state (0.2.0-beta.37): what the per-turn block, the skills and the
// project blocks would hold, and what enkeep_recall answers, without a hub or a model. Lines already rewritten are
// reused; an entry without one goes out with its own text when it passes the check. Nothing is written to a hub.

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	exits "github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/export"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/graph"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/opsterms"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/overview"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/people"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/portrait"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/profile"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/recall"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func readState(path string) (*store.State, error) {
	// Streamed and interned (store.Load), with a cold tier beside the file merged back: never the whole file in memory
	// beside its decoded state.
	return store.Load(path)
}

// exitsCmd: enkeep-memory exits -state <state.json> -out <dir> [-claims-read off|shadow|on] [-projects <json: [{"id","name","aliases"}]>] [-lang zh] [-list legacy|applicability|core15] [-resident-bytes N]
func exitsCmd(args []string) error {
	fs := flag.NewFlagSet("exits", flag.ContinueOnError)
	statePath := fs.String("state", "", "a copy of state.json (read only)")
	claimsReadFlag := fs.String("claims-read", "", "claims reading mode: off, shadow, or on (default: off; overrides ENKEEP_CLAIMS_READ)")
	out := fs.String("out", "", "an empty directory for the exit files")
	projects := fs.String("projects", "", "the knowledge base's projects as JSON [{\"id\",\"name\",\"aliases\"}]; empty: the list kept in the state")
	lang := fs.String("lang", "zh-Hans", "language of the fixed wording")
	listFlag := fs.String("list", "", "optional per-turn standing list to compile into standing-per-turn.md: legacy, applicability, or core15 (deprecated)")
	residentBytesFlag := fs.Int("resident-bytes", 0, "optional per-turn standing budget in bytes when -list is set (up to 16384 for legacy, up to 32768 for applicability)")
	todayFlag := fs.String("today", "", "optional as-of day YYYY-MM-DD when -list is set (default: latest active day)")
	nonMainVerified := fs.Bool("non-main-recall-verified", false, "with -list applicability, move non-sensitive personal details out of standing once non-main entity recall is verified")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *statePath == "" || *out == "" {
		return fmt.Errorf("-state and -out are required")
	}
	var listMode string
	var listRoom int
	if strings.TrimSpace(*listFlag) != "" {
		var err error
		listMode, err = exitAuditAllocMode(*listFlag)
		if err != nil {
			return err
		}
		if *residentBytesFlag < 0 {
			return fmt.Errorf("-resident-bytes %d: must not be negative", *residentBytesFlag)
		}
		switch {
		case listMode == memsrc.StandingProfileApplicability:
			if *residentBytesFlag == 0 {
				listRoom = memsrc.ApplicabilityMaxResidentBytes
			} else {
				listRoom = memsrc.ClampResidentBytesForProfile(*residentBytesFlag, memsrc.StandingProfileApplicability)
			}
		case *residentBytesFlag > 0:
			listRoom = memsrc.ClampResidentBytes(*residentBytesFlag)
		case listMode == memsrc.StandingProfileCore15:
			listRoom = memsrc.Core15TotalBudgetBytes
		default:
			listRoom = memsrc.ResidentBytes
		}
	} else if *residentBytesFlag < 0 {
		return fmt.Errorf("-resident-bytes %d: must not be negative", *residentBytesFlag)
	}
	claimsRead, claimsReadSource, err := resolveOfflineClaimsReadFlag(*claimsReadFlag, curate.ClaimsReadOff)
	if err != nil {
		return err
	}
	st, err := readState(*statePath)
	if err != nil {
		return err
	}
	stateDir := *statePath
	if info, serr := os.Stat(*statePath); serr == nil && !info.IsDir() {
		stateDir = filepath.Dir(*statePath)
	}
	claimsIn := buildSharedClaimsInput(st, stateDir, claimsRead, nil, nil, false)
	attachCarrierAliasesToClaimsInput(&claimsIn, st, offlineExitSources{}, false, true)
	defer attachScopedClaimsCaches(st, &claimsIn)()
	var ps []entry.KBProject
	if *projects != "" {
		raw, err := os.ReadFile(*projects)
		if err != nil {
			return err
		}
		if err := json.Unmarshal(raw, &ps); err != nil {
			return err
		}
	} else if st.Exits != nil {
		ps = st.Exits.Projects
	}
	st.Exits = nil // a fresh manifest in out: every file is written
	if err := os.MkdirAll(*out, 0o700); err != nil {
		return err
	}
	rep, err := exits.Compile(context.Background(), st, exits.Options{
		Dir:          *out,
		Lang:         *lang,
		Loc:          time.Local,
		Projects:     ps,
		ClaimsSource: claimsIn.Source,
		ClaimsBase:   claimsIn.Base,
	})
	if err != nil {
		return err
	}
	fmt.Printf("claims_read: %s (source: %s)\n", claimsRead, claimsReadSource)
	paths := make([]string, 0, len(rep.Files))
	for p := range rep.Files {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	for _, p := range paths {
		f := rep.Files[p]
		fmt.Printf("%s\t%s\t%d bytes\t%d entries\n", f.Exit, p, f.Bytes, f.Entries)
	}
	var secs []string
	for _, s := range exits.SectionOrder {
		secs = append(secs, fmt.Sprintf("%s %dB/%d lines", s, rep.Sections[s], rep.SecLines[s]))
	}
	fmt.Println("exit A sections: " + strings.Join(secs, "; "))
	skills, _ := filepath.Glob(filepath.Join(*out, exits.SkillsDir, "*"))
	fmt.Printf("skills: %d\n", len(skills))
	if strings.TrimSpace(*listFlag) != "" {
		today := strings.TrimSpace(*todayFlag)
		if today == "" {
			if len(st.ActiveDays) > 0 {
				today = st.ActiveDays[len(st.ActiveDays)-1]
			} else {
				today = time.Now().Format("2006-01-02")
			}
		}
		src, err := loadOfflineExitSources(stateDir)
		if err != nil {
			return err
		}
		isApp := listMode == memsrc.StandingProfileApplicability || listMode == memsrc.StandingProfileNucleus4K
		if isApp {
			attachActivePairs(stateDir, &claimsIn)
		}
		extras := offlineExitExtrasWithOptions(st, src, offlinePersonPortraitsWithClaims(st, nil, today, *lang, claimsIn, nil), today, ledger.DefaultPolicy(), isApp, isApp, claimsIn)
		compileOpts := newResidentCompileOptions(today, listMode, claimsIn)
		var yieldStats memsrc.StandingYieldStats
		if isApp {
			refTime := time.Now().UTC()
			if parsedDay, perr := time.Parse("2006-01-02", today); perr == nil {
				refTime = parsedDay.Add(24 * time.Hour)
			}
			wirePlaces, _, _ := loadWirePlacesSidecarStatusAt(stateDir, refTime)
			placeIdx := buildOfflineWirePlaceIndex(st, ps, wirePlaces)
			compileOpts.UnifiedLine = true
			compileOpts.WireApplicabilityActive = true
			compileOpts.WireFoldOptions = buildResidentWireFoldOptions(st, today, true, true, "", claimsIn, placeIdx, nil, "")
			compileOpts.NonMainEntityRecallVerified = *nonMainVerified
			compileOpts.YieldStats = &yieldStats
		}
		cands, _ := memsrc.CompileResidentWithOptions(st, extras, listRoom, compileOpts)
		var b strings.Builder
		for _, c := range cands {
			b.WriteString("- ")
			b.WriteString(c.Text)
			b.WriteByte('\n')
		}
		standPath := filepath.Join(*out, "standing-per-turn.md")
		if err := writeFileAtomic0600(standPath, []byte(b.String())); err != nil {
			return err
		}
		listName := listMode
		if listName == "" {
			listName = memsrc.StandingProfileLegacy
		}
		wireBytes := memsrc.StandingWireBytes(cands)
		if isApp {
			if yieldStats.WireNoSend > 0 {
				fmt.Printf("standing (%s): %d lines, %d/%d bytes (yielded: primarily_elsewhere=%d no_evidence_here=%d evidence_here=%d wire_no_send=%d)\n",
					listName, len(cands), wireBytes, listRoom,
					yieldStats.PrimarilyElsewhere, yieldStats.NoEvidenceHere, yieldStats.EvidenceHere, yieldStats.WireNoSend)
			} else {
				fmt.Printf("standing (%s): %d lines, %d/%d bytes (yielded: primarily_elsewhere=%d no_evidence_here=%d evidence_here=%d)\n",
					listName, len(cands), wireBytes, listRoom,
					yieldStats.PrimarilyElsewhere, yieldStats.NoEvidenceHere, yieldStats.EvidenceHere)
			}
		} else {
			fmt.Printf("standing (%s): %d lines, %d/%d bytes\n", listName, len(cands), wireBytes, listRoom)
		}
	}
	return nil
}

// ErrExitGateFailed is returned by exitGateCmd when one or more hard exit-gate
// checks fail; main maps any command error to exit code 1.
var ErrExitGateFailed = errors.New("exit gate checks failed")

// exitGateCmd: enkeep-memory exit-gate -state <state dir|state.json> [-claims-read off|shadow|on] [-promote-mode shadow|active] [-lang en|zh-Hans] [-today YYYY-MM-DD]
//
// Deterministic exit audit: compiles the same self-card and atlas surface that the
// selfcard_atlas read path serves (self card from settle core slots, the
// value-free atlas with its no-value-leak defense, and the <=15-rule core nucleus) and
// runs the four hard checks. It prints the structured JSON report and returns
// ErrExitGateFailed (non-zero process exit) when any check fails, with the
// failing item details inside the report's checks[].failures. Read-only: no
// state, ledger or freeze sidecar is written by the audit.
func exitGateCmd(args []string) error {
	fs := flag.NewFlagSet("exit-gate", flag.ContinueOnError)
	statePath := fs.String("state", "", "state directory containing state.json, or a state.json file (read only)")
	claimsReadFlag := fs.String("claims-read", "", "claims reading mode: off, shadow, or on (default: on; overrides ENKEEP_CLAIMS_READ)")
	promoteModeFlag := addPromoteModeFlag(fs)
	lang := fs.String("lang", "en", "language for the self-card surface wording: en or zh-Hans")
	today := fs.String("today", "", "as-of day YYYY-MM-DD (default: latest active day)")
	verifyNoLossFrom := fs.String("verify-noloss-from", "", "optional baseline standing JSON path to verify <=4 KB nucleus4k zero-loss coverage")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if strings.TrimSpace(*statePath) == "" {
		return fmt.Errorf("-state is required")
	}
	promoteMode, err := resolvePromoteMode(*promoteModeFlag)
	if err != nil {
		return err
	}
	pol := ledgerPolicyFor(promoteMode)
	if strings.TrimSpace(*verifyNoLossFrom) != "" {
		noLossRep, err := verifyZeroLossFromBaselineWithPolicy(*verifyNoLossFrom, *statePath, *claimsReadFlag, *lang, *today, pol)
		if err != nil {
			return err
		}
		b, err := json.MarshalIndent(noLossRep, "", "  ")
		if err != nil {
			return err
		}
		fmt.Println(string(b))
		if !noLossRep.Pass {
			return ErrExitGateFailed
		}
		return nil
	}
	rep, err := runExitGateWithClaimsAndPolicy(*statePath, *claimsReadFlag, *lang, *today, pol)
	if err != nil {
		return err
	}
	b, err := json.MarshalIndent(rep, "", "  ")
	if err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "audited with claims_read=%s (source: %s)\n", rep.ClaimsRead, rep.ClaimsReadSource)
	fmt.Println(string(b))
	if !rep.Pass {
		return ErrExitGateFailed
	}
	return nil
}

// verifyZeroLossFromBaseline loads a baseline standing snapshot JSON (supporting
// []memsrc.Entry, memsrc.Result, {entries: [...]}, {standing_ids: [...]}, or
// {candidates: [{id}]}) and verifies all four zero-loss invariants against the
// full paginated nucleus4k memory.entries pool compiled from statePath.
func verifyZeroLossFromBaseline(baselinePath, statePath, claimsReadFlag, lang, today string) (*memsrc.NoLossReport, error) {
	return verifyZeroLossFromBaselineWithPolicy(baselinePath, statePath, claimsReadFlag, lang, today, ledger.DefaultPolicy())
}

func verifyZeroLossFromBaselineWithPolicy(baselinePath, statePath, claimsReadFlag, lang, today string, pol ledger.Policy) (*memsrc.NoLossReport, error) {
	raw, err := os.ReadFile(baselinePath)
	if err != nil {
		return nil, fmt.Errorf("read baseline %s: %w", baselinePath, err)
	}
	baselineIDs, err := parseBaselineStandingIDs(raw)
	if err != nil {
		return nil, fmt.Errorf("parse baseline %s: %w", baselinePath, err)
	}
	claimsRead, _, err := resolveOfflineClaimsReadFlag(claimsReadFlag, curate.ClaimsReadOn)
	if err != nil {
		return nil, err
	}
	stPath := statePath
	dir := statePath
	if info, err := os.Stat(statePath); err == nil && !info.IsDir() {
		dir = filepath.Dir(statePath)
	} else {
		stPath = filepath.Join(statePath, "state.json")
	}
	st, err := readState(stPath)
	if err != nil {
		return nil, fmt.Errorf("read state: %w", err)
	}
	if strings.TrimSpace(today) == "" {
		if len(st.ActiveDays) > 0 {
			today = st.ActiveDays[len(st.ActiveDays)-1]
		} else {
			today = time.Now().Format("2006-01-02")
		}
	}
	if strings.TrimSpace(lang) == "" {
		lang = "en"
	}
	src, err := loadOfflineExitSources(dir)
	if err != nil {
		return nil, err
	}
	claimsIn := buildSharedClaimsInput(st, dir, claimsRead, nil, nil, false)
	attachCarrierAliasesToClaimsInput(&claimsIn, st, src, false, true)
	defer attachScopedClaimsCaches(st, &claimsIn)()
	extras := offlineExitExtras(st, src, offlinePersonPortraitsWithClaims(st, nil, today, lang, claimsIn, nil), today, pol.Normalized())
	activeSources := buildActiveSourcesForOfflineState(dir, st)

	var all []memsrc.Entry
	after := ""
	for page := 0; page < 500; page++ {
		res, _, err := memsrc.HubPageWith(st, nil, extras, memsrc.Params{
			Contribution:      memorySourceID,
			Limit:             memsrc.MaxLimit,
			After:             after,
			AsOfDay:           today,
			StandingProfile:   memsrc.StandingProfileNucleus4K,
			ResidentBytes:     memsrc.Nucleus4KContentBudgetBytes,
			UnifiedLine:       true,
			ClaimsSource:      claimsIn.Source,
			ActiveSources:     activeSources,
			WireApplicability: true,
			WireSource:        claimsIn.Source,
			WireBase: memsrc.WireReadingBase{
				KnownProjects:    claimsIn.Base.KnownProjects,
				KnownProjectSet:  claimsIn.Base.KnownProjectSet,
				MainSpaceNames:   claimsIn.Base.MainSpaceNames,
				MainSpaceNameSet: claimsIn.Base.MainSpaceNameSet,
				TodoClosed:       claimsIn.Base.TodoClosed,
			},
		})
		if err != nil {
			return nil, fmt.Errorf("compile nucleus4k page %d: %w", page, err)
		}
		all = append(all, res.Entries...)
		if !res.HasMore || res.After == "" {
			break
		}
		after = res.After
	}
	rep := memsrc.VerifyZeroLossPool(baselineIDs, all, activeSources)
	return &rep, nil
}

func parseBaselineStandingIDs(raw []byte) ([]string, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return nil, fmt.Errorf("empty baseline JSON")
	}
	var strArr []string
	if json.Unmarshal(raw, &strArr) == nil && len(strArr) > 0 {
		out := make([]string, 0, len(strArr))
		for _, id := range strArr {
			if id = strings.TrimSpace(id); id != "" {
				out = append(out, id)
			}
		}
		if len(out) == 0 {
			return nil, fmt.Errorf("baseline contains 0 standing IDs")
		}
		return out, nil
	}
	var arr []memsrc.Entry
	if json.Unmarshal(raw, &arr) == nil && len(arr) > 0 {
		out := make([]string, 0, len(arr))
		for _, e := range arr {
			if id := strings.TrimSpace(e.ID); id != "" && e.Standing {
				out = append(out, id)
			}
		}
		if len(out) == 0 {
			return nil, fmt.Errorf("baseline array contains 0 standing entries")
		}
		return out, nil
	}
	var obj struct {
		StandingIDs []string       `json:"standing_ids"`
		Entries     []memsrc.Entry `json:"entries"`
		Candidates  []struct {
			ID string `json:"id"`
		} `json:"candidates"`
	}
	if err := json.Unmarshal(raw, &obj); err != nil {
		return nil, err
	}
	if len(obj.StandingIDs) > 0 {
		out := make([]string, 0, len(obj.StandingIDs))
		for _, id := range obj.StandingIDs {
			if id = strings.TrimSpace(id); id != "" {
				out = append(out, id)
			}
		}
		if len(out) == 0 {
			return nil, fmt.Errorf("baseline standing_ids contains 0 non-empty IDs")
		}
		return out, nil
	}
	if len(obj.Entries) > 0 {
		out := make([]string, 0, len(obj.Entries))
		for _, e := range obj.Entries {
			if id := strings.TrimSpace(e.ID); id != "" && e.Standing {
				out = append(out, id)
			}
		}
		if len(out) == 0 {
			return nil, fmt.Errorf("baseline entries contains 0 standing entries")
		}
		return out, nil
	}
	if len(obj.Candidates) > 0 {
		out := make([]string, 0, len(obj.Candidates))
		for _, c := range obj.Candidates {
			if id := strings.TrimSpace(c.ID); id != "" {
				out = append(out, id)
			}
		}
		if len(out) == 0 {
			return nil, fmt.Errorf("baseline candidates contains 0 non-empty IDs")
		}
		return out, nil
	}
	return nil, fmt.Errorf("baseline contains 0 standing IDs (unrecognized or empty snapshot)")
}

// exitGateCandidatesWithClaims compiles the core15 candidates the gate checks
// from the extras every offline command shares, exactly as the offline review
// bundle assembles them (the service path additionally merges the Hub rulebook
// cache and shared tombstones; the gate audits the extension-local projection).
func exitGateCandidatesWithClaims(st *store.State, src offlineExitSources, today, lang string, claimsIn sharedClaimsInput) []memsrc.Candidate {
	return exitGateCandidatesWithClaimsAndPolicy(st, src, today, lang, claimsIn, ledger.DefaultPolicy())
}

func exitGateCandidatesWithClaimsAndPolicy(st *store.State, src offlineExitSources, today, lang string, claimsIn sharedClaimsInput, pol ledger.Policy) []memsrc.Candidate {
	extras := offlineExitExtras(st, src, offlinePersonPortraitsWithClaims(st, nil, today, lang, claimsIn, nil), today, pol.Normalized())
	cands, _ := memsrc.CompileResidentWithOptions(st, extras, memsrc.Core15TotalBudgetBytes, newResidentCompileOptions(today, memsrc.StandingProfileCore15, claimsIn))
	return cands
}

// runExitGateWithClaims loads a state directory/file, assembles the self-card and atlas surface
// with the same projections as the service path and returns the exit-gate report.
func runExitGateWithClaims(statePath, claimsReadFlag, lang, today string) (*memsrc.ExitGateReport, error) {
	return runExitGateWithClaimsAndPolicy(statePath, claimsReadFlag, lang, today, ledger.DefaultPolicy())
}

func runExitGateWithClaimsAndPolicy(statePath, claimsReadFlag, lang, today string, pol ledger.Policy) (*memsrc.ExitGateReport, error) {
	claimsRead, claimsReadSource, err := resolveOfflineClaimsReadFlag(claimsReadFlag, curate.ClaimsReadOn)
	if err != nil {
		return nil, err
	}
	stPath := statePath
	dir := statePath
	if info, err := os.Stat(statePath); err == nil && !info.IsDir() {
		dir = filepath.Dir(statePath)
	} else {
		stPath = filepath.Join(statePath, "state.json")
	}
	st, err := readState(stPath)
	if err != nil {
		return nil, fmt.Errorf("read state: %w", err)
	}
	if strings.TrimSpace(today) == "" {
		if len(st.ActiveDays) > 0 {
			today = st.ActiveDays[len(st.ActiveDays)-1]
		} else {
			today = time.Now().Format("2006-01-02")
		}
	}
	if strings.TrimSpace(lang) == "" {
		lang = "en"
	}

	src, err := loadOfflineExitSources(dir)
	if err != nil {
		return nil, err
	}
	ov, ledState := src.Overview, src.Ledger

	claimsIn := buildSharedClaimsInput(st, dir, claimsRead, nil, nil, false)
	attachCarrierAliasesToClaimsInput(&claimsIn, st, src, false, true)
	defer attachScopedClaimsCaches(st, &claimsIn)()
	coreCands := exitGateCandidatesWithClaimsAndPolicy(st, src, today, lang, claimsIn, pol)
	slotInputs := selfCardSlotInputsFromStateWithSharedClaims(st, dir, today, claimsIn, nil)
	atlasIn := buildSelfCardAtlasInput(st, ov, ledState, lang)
	surf := memsrc.CompileSelfCardSurface(memsrc.SurfaceCompileInput{
		AsOfDay:        today,
		Lang:           lang,
		SlotInputs:     slotInputs,
		Atlas:          atlasIn,
		CoreCandidates: coreCands,
	})
	rep := memsrc.RunExitGate(surf)
	rep.ClaimsRead = claimsRead
	rep.ClaimsReadSource = claimsReadSource
	return &rep, nil
}

// recallCmd: enkeep-memory recall -state <state.json> -q <query> [-facets a,b] [-limit n]
func recallCmd(args []string) error {
	fs := flag.NewFlagSet("recall", flag.ContinueOnError)
	statePath := fs.String("state", "", "a copy of state.json (read only)")
	q := fs.String("q", "", "the query")
	facets := fs.String("facets", "", "comma-separated facets")
	limit := fs.Int("limit", recall.DefaultLimit, "most lines")
	if err := fs.Parse(args); err != nil {
		return err
	}
	st, err := readState(*statePath)
	if err != nil {
		return err
	}
	query := recall.Query{Text: *q, Limit: *limit}
	for _, f := range strings.Split(*facets, ",") {
		if strings.TrimSpace(f) == "" {
			continue
		}
		x, ok := recall.FacetOf(f)
		if !ok {
			return fmt.Errorf("unknown facet %q", f)
		}
		query.Facets = append(query.Facets, x)
	}
	res := recall.Search(st, query)
	fmt.Printf("%d hit(s) of %d entries (%d entity skeleton(s))\n", len(res.Hits), res.Pool, len(res.Entities))
	for _, ec := range res.Entities {
		fmt.Print(recall.FormatEntity(ec))
	}
	for _, h := range res.Hits {
		fmt.Print(recall.Format(h))
	}
	return nil
}

// exitTraceIDsFile is the text-free full-candidate trace written by review-bundle.
const exitTraceIDsFile = "exit-trace-ids.jsonl"

// ExitTraceIDLine is one text-free exit-trace record. Do not add text, quote, summary,
// title, preview, or other free-form content fields.
type ExitTraceIDLine struct {
	ID            string `json:"id"`
	Kind          string `json:"kind"`
	Disposition   string `json:"disposition"`
	Slot          string `json:"slot,omitempty"`
	ExcludeReason string `json:"exclude_reason,omitempty"`
	CoveredBy     string `json:"covered_by,omitempty"`
	WireBytes     int    `json:"wire_bytes,omitempty"`
}

// makeExitTraceIDLines converts every trace without carrying its text preview. Standing
// candidates get their per-line wire size; non-standing traces leave it zero.
func makeExitTraceIDLines(traces []entry.ExitTraceItem, cands []memsrc.Candidate) []ExitTraceIDLine {
	wireByID := make(map[string]int, len(cands))
	for _, c := range cands {
		wireByID[c.ID] = len(c.Text) + 3 // the leading "- " and trailing newline
	}
	lines := make([]ExitTraceIDLine, 0, len(traces))
	for _, tr := range traces {
		lines = append(lines, ExitTraceIDLine{
			ID:            tr.ID,
			Kind:          tr.Kind,
			Disposition:   tr.Disposition,
			Slot:          tr.Slot,
			ExcludeReason: tr.ExcludeReason,
			CoveredBy:     tr.CoveredBy,
			WireBytes:     wireByID[tr.ID],
		})
	}
	return lines
}

func marshalExitTraceIDLines(lines []ExitTraceIDLine) ([]byte, error) {
	var b strings.Builder
	for _, line := range lines {
		raw, err := json.Marshal(line)
		if err != nil {
			return nil, err
		}
		b.Write(raw)
		b.WriteByte('\n')
	}
	return []byte(b.String()), nil
}

func writeExitTraceIDLines(path string, lines []ExitTraceIDLine) error {
	data, err := marshalExitTraceIDLines(lines)
	if err != nil {
		return err
	}
	return writeFileAtomic0600(path, data)
}

// refreshOverviewInMemory runs the light overview refresh on a deep copy. It never
// supplies a sidecar directory, so refresh cannot persist state or shadow snapshots.
func refreshOverviewInMemory(st *store.State, ov *overview.State, day string) *overview.State {
	if ov == nil {
		return nil
	}
	now := time.Now().UTC()
	if t, err := time.Parse("2006-01-02", day); err == nil {
		now = t
	}
	cp := ov.Clone()
	overview.RefreshWithOptions(st, cp, now, overview.RefreshOptions{
		ApplicabilityMerge: overview.ApplicabilityMergeOff,
		ClaimsRead:         curate.ClaimsReadOff,
	})
	return cp
}

// ReviewBundleSummary captures machine-checkable acceptance metrics for the 6 bundle artifacts.
type ReviewBundleSummary struct {
	StateDir                   string         `json:"state_dir"`
	OutDir                     string         `json:"out_dir"`
	Today                      string         `json:"today"`
	ClaimsRead                 string         `json:"claims_read,omitempty"`
	ClaimsReadSource           string         `json:"claims_read_source,omitempty"`
	ResidentBytesLimit         int            `json:"resident_bytes_limit"`
	ResidentBytesActual        int            `json:"resident_bytes_actual"`
	ResidentLines              int            `json:"resident_lines"`
	ResidentHotLines           int            `json:"resident_hot_lines"`
	ResidentProfileLines       int            `json:"resident_profile_lines"`
	ResidentPrincipleLines     int            `json:"resident_principle_lines"`
	ResidentContractLines      int            `json:"resident_contract_lines"`
	ResidentOpsHits            int            `json:"resident_ops_hits"`
	ResidentS6Hits             int            `json:"resident_s6_hits"`
	ResidentIncidentHits       int            `json:"resident_incident_hits"`
	ResidentSensitiveHits      int            `json:"resident_sensitive_hits"`
	ResidentDuplicates         int            `json:"resident_duplicates"`
	ResidentTruncatedLines     int            `json:"resident_truncated_lines"`
	ProfileCoreUsed            int            `json:"profile_core_used"`
	PrinciplesUsed             int            `json:"principles_used"`
	PrinciplesTotal            int            `json:"principles_total"`
	PrinciplesWithPoles        int            `json:"principles_with_poles"`
	ContractsUsed              int            `json:"contracts_used"`
	OpsRunbooksUsed            int            `json:"ops_runbooks_used"`
	ProfileSupervisorHits      int            `json:"profile_supervisor_hits"`
	ProfileEmoWorkHits         int            `json:"profile_emotion_work_hits"`
	ProfileHealthWorkHits      int            `json:"profile_health_work_hits"`
	ProfileSensitivePeopleHits int            `json:"profile_sensitive_people_hits"`
	ProfileWorldPeopleLines    int            `json:"profile_world_people_lines"`
	ProfileWorldMaxPerPerson   int            `json:"profile_world_max_per_person"`
	ProfileLowConfidenceHits   int            `json:"profile_low_confidence_hits"`
	ProfileSensitiveWorkHits   int            `json:"profile_sensitive_work_hits"`
	GraphNodesTotal            int            `json:"graph_nodes_total"`
	GraphNodesActive           int            `json:"graph_nodes_active"`
	GraphTasksArchived         int            `json:"graph_tasks_archived"`
	GraphTasksActive           int            `json:"graph_tasks_active"`
	GraphAboutArchived         int            `json:"graph_about_archived"`
	GraphAboutActive           int            `json:"graph_about_active"`
	GraphMerges                int            `json:"graph_merges"`
	GraphCollabMirrors         int            `json:"graph_collab_mirrors"`
	ContactsShown              int            `json:"contacts_shown"`
	SensitiveByCat             map[string]int `json:"sensitive_by_cat"`
	ColdstartLines             int            `json:"coldstart_lines"`
	ColdstartBytes             int            `json:"coldstart_bytes"`
	ColdstartProfileLines      int            `json:"coldstart_profile_lines"`
	ColdstartPrincipleLines    int            `json:"coldstart_principle_lines"`
	ColdstartContractLines     int            `json:"coldstart_contract_lines"`
	LedgerRulesTotal           int            `json:"ledger_rules_total,omitempty"`
	LedgerRulesHard            int            `json:"ledger_rules_hard,omitempty"`
	LedgerRulesActive          int            `json:"ledger_rules_active,omitempty"`
	LedgerGuardrailsActive     int            `json:"ledger_guardrails_active,omitempty"`
	PortraitConfirmed          int            `json:"portrait_confirmed,omitempty"`
	PortraitGuardrails         int            `json:"portrait_guardrails,omitempty"`
	PortraitProposed           int            `json:"portrait_proposed,omitempty"`
	PortraitSensitive          int            `json:"portrait_sensitive,omitempty"`
	FocusPeopleCount           int            `json:"focus_people_count,omitempty"`
	PersonPortraitsExported    int            `json:"person_portraits_exported,omitempty"`
	ExitTraceTotal             int            `json:"exit_trace_total,omitempty"`
	ExitTraceStanding          int            `json:"exit_trace_standing,omitempty"`
	ExitTraceExcludedTop       int            `json:"exit_trace_excluded_top,omitempty"`
	Files                      []string       `json:"files"`

	// exitTraceLines is artifact data, not summary JSON; keeping it out of Files and
	// the exported fields preserves the legacy summary bytes.
	exitTraceLines []ExitTraceIDLine
}

// reviewBundleCmd: enkeep-memory review-bundle -state <dir> -out <dir> [-lang zh-Hans] [-resident-bytes 4096] [-list legacy|applicability|nucleus4k|core15] [-today YYYY-MM-DD] [-audit-ops-terms a,b]
func reviewBundleCmd(args []string) error {
	fs := flag.NewFlagSet("review-bundle", flag.ContinueOnError)
	stateDir := fs.String("state", "", "state directory containing state.json, overview-state.json, profile-summary.json")
	outDir := fs.String("out", "", "output directory for the 6 v0.4.0 review artifacts")
	lang := fs.String("lang", "zh-Hans", "language for rendering")
	residentBytes := fs.Int("resident-bytes", 4096, "resident budget in bytes (800-16384 for legacy; up to 32768 with -list applicability; clamped to 3800 with -list nucleus4k)")
	listFlag := fs.String("list", memsrc.StandingProfileLegacy, "per-turn standing profile: legacy (default), applicability, nucleus4k, or core15 (deprecated)")
	today := fs.String("today", "", "reference date YYYY-MM-DD (default: latest active day)")
	auditOpsTerms := fs.String("audit-ops-terms", "", "optional comma-separated ops terms for the resident audit, merged with "+opsterms.EnvTerms+", "+opsterms.EnvTermsFile+" and <state>/"+opsterms.LocalFileName+" (none by default)")
	promoteModeFlag := addPromoteModeFlag(fs)
	withRefresh := fs.Bool("with-refresh", false, "run the light overview refresh on an in-memory copy without writing state or sidecars")
	if err := fs.Parse(args); err != nil {
		return err
	}
	listMode, err := exitAuditAllocMode(*listFlag)
	if err != nil {
		return err
	}
	promoteMode, err := resolvePromoteMode(*promoteModeFlag)
	if err != nil {
		return err
	}
	if strings.TrimSpace(*stateDir) == "" || strings.TrimSpace(*outDir) == "" {
		return fmt.Errorf("-state and -out are required")
	}
	sum, err := generateReviewBundleWithProfileOptions(*stateDir, *outDir, *lang, *residentBytes, *today, *auditOpsTerms, promoteMode, listMode, *withRefresh)
	if err != nil {
		return err
	}
	fmt.Printf("review-bundle written to %s (%d files)\n", *outDir, len(sum.Files))
	fmt.Printf("  resident: %d/%dB, %d lines (ops=%d s6=%d incident=%d sens=%d dup=%d)\n",
		sum.ResidentBytesActual, sum.ResidentBytesLimit, sum.ResidentLines,
		sum.ResidentOpsHits, sum.ResidentS6Hits, sum.ResidentIncidentHits, sum.ResidentSensitiveHits, sum.ResidentDuplicates)
	fmt.Printf("  principles: used=%d/%d (with_poles=%d), contracts_used=%d\n",
		sum.PrinciplesUsed, sum.PrinciplesTotal, sum.PrinciplesWithPoles, sum.ContractsUsed)
	fmt.Printf("  graph: merges=%d active_nodes=%d/%d tasks_archived=%d about_archived=%d collab_mirrors=%d\n",
		sum.GraphMerges, sum.GraphNodesActive, sum.GraphNodesTotal, sum.GraphTasksArchived, sum.GraphAboutArchived, sum.GraphCollabMirrors)
	fmt.Printf("  coldstart: %d lines, %dB\n", sum.ColdstartLines, sum.ColdstartBytes)
	fmt.Printf("  v0.5: ledger=%d(hard=%d active=%d guardrails=%d) portrait=%d/%d/%d focus_people=%d(exported=%d) exit_trace=%d(standing=%d top_excl=%d)\n",
		sum.LedgerRulesTotal, sum.LedgerRulesHard, sum.LedgerRulesActive, sum.LedgerGuardrailsActive,
		sum.PortraitConfirmed, sum.PortraitProposed, sum.PortraitSensitive,
		sum.FocusPeopleCount, sum.PersonPortraitsExported,
		sum.ExitTraceTotal, sum.ExitTraceStanding, sum.ExitTraceExcludedTop)
	return nil
}

// EnvAuditOpsTerms names the environment variable holding extra resident-audit ops terms (see internal/opsterms).
const EnvAuditOpsTerms = opsterms.EnvTerms

var (
	// auditIncidentShellRe flags a standing line that still carries a one-off "verified on <environment>" incident
	// shell instead of a reusable rule. Generic wording only; no product, host or service names.
	auditIncidentShellRe = regexp.MustCompile(`(?i)在\s*\S{0,24}\s*上验证(?:成功|通过)|\bverified\s+(?:working\s+)?on\s+\S+`)
	// auditProfileSupRe flags an agent role assignment ("担任…主管", "…平台主管") leaking into the user profile.
	auditProfileSupRe = regexp.MustCompile(`担任.{0,10}主管|(?:平台|网关|方向)主管`)
)

// activeAuditOpsResidentRe compiles the resident ops-audit matcher from the deployment-local term list: the
// environment (ENKEEP_AUDIT_OPS_TERMS, ENKEEP_AUDIT_OPS_TERMS_FILE), dataDir's audit-ops-terms.local.txt and
// extraLists. The extension ships no terms, so with nothing configured it returns nil and nothing is flagged.
func activeAuditOpsResidentRe(dataDir string, extraLists ...string) (*regexp.Regexp, error) {
	terms, err := opsterms.Load(dataDir, extraLists...)
	return opsterms.Compile(terms), err
}

// isResidentOpsEntry reports whether a standing line names a configured ops term; a nil matcher never matches.
func isResidentOpsEntry(re *regexp.Regexp, text string) bool {
	return re != nil && re.MatchString(text)
}

// GenerateReviewBundle generates the 6 v0.4.0 human-review Markdown artifacts plus summary-v04.json into outDir.
func GenerateReviewBundle(stateDir, outDir, lang string, residentBytes int, today string) (*ReviewBundleSummary, error) {
	return generateReviewBundle(stateDir, outDir, lang, residentBytes, today, "", defaultPromoteMode())
}

func generateReviewBundle(stateDir, outDir, lang string, residentBytes int, today string, extraOpsTerms string, promoteMode string) (*ReviewBundleSummary, error) {
	return generateReviewBundleWithProfile(stateDir, outDir, lang, residentBytes, today, extraOpsTerms, promoteMode, "")
}

func generateReviewBundleWithProfile(stateDir, outDir, lang string, residentBytes int, today string, extraOpsTerms string, promoteMode string, standingProfile string) (*ReviewBundleSummary, error) {
	return generateReviewBundleWithProfileOptions(stateDir, outDir, lang, residentBytes, today, extraOpsTerms, promoteMode, standingProfile, false)
}

func generateReviewBundleWithProfileOptions(stateDir, outDir, lang string, residentBytes int, today string, extraOpsTerms string, promoteMode string, standingProfile string, withRefresh bool) (*ReviewBundleSummary, error) {
	// The ledger projects exactly as the service's memory_source.go does: with the state backing rule provenance,
	// the latest ledger day, and the standing_auto_promote policy under review.
	pol := ledgerPolicyFor(promoteMode)
	standingProfile = memsrc.NormalizeStandingProfile(standingProfile)
	isApp := standingProfile == memsrc.StandingProfileApplicability || standingProfile == memsrc.StandingProfileNucleus4K
	if residentBytes <= 0 {
		if standingProfile == memsrc.StandingProfileNucleus4K {
			residentBytes = memsrc.Nucleus4KContentBudgetBytes
		} else if isApp {
			residentBytes = memsrc.ApplicabilityMaxResidentBytes
		} else {
			residentBytes = 4096
		}
	}
	residentBytes = memsrc.ClampResidentBytesForProfile(residentBytes, standingProfile)
	if lang == "" {
		lang = "zh-Hans"
	}
	stPath := stateDir
	dir := stateDir
	if info, err := os.Stat(stateDir); err == nil && info.IsDir() {
		stPath = filepath.Join(stateDir, "state.json")
	} else {
		dir = filepath.Dir(stateDir)
	}
	st, err := readState(stPath)
	if err != nil {
		return nil, fmt.Errorf("read state: %w", err)
	}
	st.Digests = nil
	if today == "" {
		if len(st.ActiveDays) > 0 {
			today = st.ActiveDays[len(st.ActiveDays)-1]
		} else {
			today = time.Now().Format("2006-01-02")
		}
	}
	// The overview, ledger and portrait sidecars load as for every offline
	// command (missing files never error and preserve exact v0.4 standing
	// output).
	src, err := loadOfflineExitSources(dir)
	if err != nil {
		return nil, err
	}
	ov, ledState, ptExisting := src.Overview, src.Ledger, src.Portrait
	if withRefresh {
		ov = refreshOverviewInMemory(st, ov, today)
		src.Overview = ov
	}

	prof, err := profile.Load(dir)
	if err != nil {
		return nil, fmt.Errorf("load profile: %w", err)
	}
	if prof == nil {
		refTime := time.Now()
		if t, perr := time.Parse("2006-01-02", today); perr == nil {
			refTime = t
		}
		prof = profile.BuildWith(st, overview.OverviewBackedProvider{Snapshot: func() *overview.State { return ov }}, refTime, lang)
	}

	claimsRead, claimsReadSource, err := resolveOfflineClaimsReadFlag("", curate.ClaimsReadOff)
	if err != nil {
		return nil, err
	}
	claimsIn := buildSharedClaimsInput(st, dir, claimsRead, nil, nil, false)
	attachCarrierAliasesToClaimsInput(&claimsIn, st, src, isApp, true)
	if isApp {
		attachActivePairs(dir, &claimsIn)
	}
	defer attachScopedClaimsCaches(st, &claimsIn)()

	cardIdx := people.NewCardIndex(offlinePeopleInputWithClaims(st, today, claimsIn, nil))
	ppExports := offlinePersonPortraitsWithClaims(st, cardIdx, today, lang, claimsIn, nil)

	v05Extras := offlineExitExtrasWithOptions(st, src, ppExports, today, pol, isApp, isApp, claimsIn)

	if err := os.MkdirAll(outDir, 0o700); err != nil {
		return nil, err
	}

	sum := &ReviewBundleSummary{
		StateDir:           dir,
		OutDir:             outDir,
		Today:              today,
		ClaimsRead:         claimsRead,
		ClaimsReadSource:   claimsReadSource,
		ResidentBytesLimit: residentBytes,
		SensitiveByCat:     map[string]int{},
	}

	// 1. resident-v04.md
	opsRe, err := activeAuditOpsResidentRe(stateDir, extraOpsTerms)
	if err != nil {
		return nil, fmt.Errorf("read audit ops terms: %w", err)
	}
	residentMD, err := renderResidentV04WithProfile(st, ov, prof, v05Extras, residentBytes, standingProfile, opsRe, sum, today, claimsIn)
	if err != nil {
		return nil, fmt.Errorf("render resident-v04.md: %w", err)
	}
	// 2. principles-v04.md
	principlesMD := renderPrinciplesV04(ov, sum)
	// 3. profile-v04.md
	profileMD := renderProfileV04(st, ov, prof, sum)
	// 4. entities-v04.md
	entitiesMD := renderEntitiesV04(st, cardIdx, today, sum)
	// 5. sensitive-v04.md
	sensitiveMD := renderSensitiveV04(st, sum)
	// 6. coldstart-v04.md
	coldstartMD, err := renderColdstartV04(st, residentBytes, lang, today, sum)
	if err != nil {
		return nil, fmt.Errorf("render coldstart-v04.md: %w", err)
	}
	// 7. v05-acceptance.md (Ledger + Portrait + Focus People + ExitTrace Top-20)
	v05MD := renderV05AcceptanceWithClaims(st, ov, ledState, ptExisting, ppExports, residentBytes, standingProfile, lang, today, pol, sum, claimsIn)

	artifacts := []struct {
		name string
		body string
	}{
		{"resident-v04.md", residentMD},
		{"principles-v04.md", principlesMD},
		{"profile-v04.md", profileMD},
		{"entities-v04.md", entitiesMD},
		{"sensitive-v04.md", sensitiveMD},
		{"coldstart-v04.md", coldstartMD},
		{"v05-acceptance.md", v05MD},
	}
	for _, a := range artifacts {
		p := filepath.Join(outDir, a.name)
		if err := writeFileAtomic0600(p, []byte(a.body)); err != nil {
			return nil, err
		}
		sum.Files = append(sum.Files, p)
	}
	sumPath := filepath.Join(outDir, "summary-v04.json")
	if err := writeMigrateJSON(sumPath, sum); err != nil {
		return nil, err
	}
	// This is intentionally not appended to sum.Files: the legacy summary bytes and
	// reported artifact count stay unchanged when no new option is requested.
	if err := writeExitTraceIDLines(filepath.Join(outDir, exitTraceIDsFile), sum.exitTraceLines); err != nil {
		return nil, err
	}
	return sum, nil
}

func collectStandingEntries(st *store.State, ov *overview.State, prof *profile.Summary, residentBytes int) ([]memsrc.Entry, error) {
	return collectStandingEntriesWithExtrasAndClaims(st, prof, overview.ExitsWithState(overview.ExitStateFor(st, false), ov), residentBytes, "", sharedClaimsInput{})
}

func collectStandingEntriesWithExtrasAndClaims(st *store.State, prof *profile.Summary, extras []memsrc.Extra, residentBytes int, asOfDay string, claimsIn sharedClaimsInput) ([]memsrc.Entry, error) {
	return collectStandingEntriesWithProfile(st, prof, extras, residentBytes, memsrc.StandingProfileLegacy, asOfDay, claimsIn)
}

func collectStandingEntriesWithProfile(st *store.State, prof *profile.Summary, extras []memsrc.Extra, residentBytes int, standingProfile string, asOfDay string, claimsIn sharedClaimsInput) ([]memsrc.Entry, error) {
	standingProfile = memsrc.NormalizeStandingProfile(standingProfile)
	isApp := standingProfile == memsrc.StandingProfileApplicability || standingProfile == memsrc.StandingProfileNucleus4K
	return memsrc.StandingEntriesWith(st, prof, extras, memsrc.Params{
		Contribution:      memorySourceID,
		Limit:             memsrc.MaxLimit,
		ResidentBytes:     residentBytes,
		AsOfDay:           asOfDay,
		StandingProfile:   standingProfile,
		UnifiedLine:       isApp,
		ClaimsSource:      claimsIn.Source,
		WireApplicability: isApp,
		WireSource:        claimsIn.Source,
		WireBase: memsrc.WireReadingBase{
			KnownProjects:    claimsIn.Base.KnownProjects,
			KnownProjectSet:  claimsIn.Base.KnownProjectSet,
			MainSpaceNames:   claimsIn.Base.MainSpaceNames,
			MainSpaceNameSet: claimsIn.Base.MainSpaceNameSet,
			TodoClosed:       claimsIn.Base.TodoClosed,
		},
	})
}

func classifyStandingSection(e memsrc.Entry, ov *overview.State) string {
	// Standing ranks above the highest non-hot standing rank (989) are Band 0 picks, ledger rules included.
	if e.Rank > 989 {
		return memsrc.BucketHot
	}
	if strings.HasPrefix(e.ID, "portrait:") || strings.HasPrefix(e.ID, "lg-") || strings.HasPrefix(e.ID, "lp-") {
		return memsrc.BucketProfile
	}
	if strings.HasPrefix(e.ID, "lr-") {
		return memsrc.BucketContract
	}
	if strings.HasPrefix(e.ID, "ov:profile:") {
		return memsrc.BucketProfile
	}
	if hexID, ok := strings.CutPrefix(e.ID, "ov:pattern:"); ok && ov != nil {
		p := ov.Patterns["ov:"+hexID]
		if p == nil {
			p = ov.Patterns[hexID]
		}
		if p != nil {
			switch p.KindOf() {
			case overview.KindProfileCore:
				return memsrc.BucketProfile
			case overview.KindPrinciple:
				return memsrc.BucketPrinciple
			case overview.KindContract:
				return memsrc.BucketContract
			}
		}
	}
	switch e.Facet {
	case string(entry.Persona):
		return memsrc.BucketProfile
	case string(entry.Interaction), string(entry.Tools):
		return memsrc.BucketContract
	default:
		return memsrc.BucketPrinciple
	}
}

func renderResidentV04WithClaims(st *store.State, ov *overview.State, prof *profile.Summary, extras []memsrc.Extra, residentBytes int, opsRe *regexp.Regexp, sum *ReviewBundleSummary, today string, claimsIn sharedClaimsInput) (string, error) {
	return renderResidentV04WithProfile(st, ov, prof, extras, residentBytes, memsrc.StandingProfileLegacy, opsRe, sum, today, claimsIn)
}

func renderResidentV04WithProfile(st *store.State, ov *overview.State, prof *profile.Summary, extras []memsrc.Extra, residentBytes int, standingProfile string, opsRe *regexp.Regexp, sum *ReviewBundleSummary, today string, claimsIn sharedClaimsInput) (string, error) {
	standing, err := collectStandingEntriesWithProfile(st, prof, extras, residentBytes, standingProfile, today, claimsIn)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "# 新版 %s 常驻全文（resident-v04）\n\n", residentRoomLabel(residentBytes))
	b.WriteString("> 以下编号、条目 ID 与字节标注仅用于审阅，不占用实际注入的常驻字节；每条实际注入的就是正文本身（hub 另加行首「- 」与换行）。\n\n")

	totalBytes := 0
	seenText := map[string]bool{}
	grouped := map[string][]memsrc.Entry{}
	secBytes := map[string]int{}
	for _, e := range standing {
		sz := len(e.Text) + 3 // "- " + "\n"
		totalBytes += sz
		sec := classifyStandingSection(e, ov)
		grouped[sec] = append(grouped[sec], e)
		secBytes[sec] += sz

		if isResidentOpsEntry(opsRe, e.Text) {
			sum.ResidentOpsHits++
		}
		if auditIncidentShellRe.MatchString(e.Text) {
			sum.ResidentIncidentHits++
		}
		if len(e.Categories) > 0 {
			sum.ResidentSensitiveHits++
		}
		if raw := st.Entries[e.ID]; raw != nil && entry.IsAssistantNote(raw.Origin) {
			sum.ResidentS6Hits++
		}
		if strings.Contains(e.Text, "…") {
			sum.ResidentTruncatedLines++
		}
		key := strings.TrimSpace(strings.ToLower(e.Text))
		if seenText[key] {
			sum.ResidentDuplicates++
		}
		seenText[key] = true
	}
	sum.ResidentLines = len(standing)
	sum.ResidentBytesActual = totalBytes
	sum.ResidentHotLines = len(grouped[memsrc.BucketHot])
	sum.ResidentProfileLines = len(grouped[memsrc.BucketProfile])
	sum.ResidentPrincipleLines = len(grouped[memsrc.BucketPrinciple])
	sum.ResidentContractLines = len(grouped[memsrc.BucketContract])

	fmt.Fprintf(&b, "- 总条数：%d（热槽 %d | 画像与防误读 %d | 核心认知原则 %d | 通用协作契约 %d）\n",
		len(standing), sum.ResidentHotLines, sum.ResidentProfileLines, sum.ResidentPrincipleLines, sum.ResidentContractLines)
	fmt.Fprintf(&b, "- 总字节数：%d / %d B（超限：%t；热槽 %dB | 画像 %dB | 原则 %dB | 契约 %dB）\n",
		totalBytes, residentBytes, totalBytes > residentBytes,
		secBytes[memsrc.BucketHot], secBytes[memsrc.BucketProfile], secBytes[memsrc.BucketPrinciple], secBytes[memsrc.BucketContract])
	fmt.Fprintf(&b, "- 红线审计：ops_runbook=%d | S6直通=%d | 单次事件外壳=%d | 敏感条目=%d | 重复=%d | 截断=%d\n\n",
		sum.ResidentOpsHits, sum.ResidentS6Hits, sum.ResidentIncidentHits, sum.ResidentSensitiveHits, sum.ResidentDuplicates, sum.ResidentTruncatedLines)

	sections := []struct {
		key   string
		title string
	}{
		{memsrc.BucketHot, "热槽（0–10%）"},
		{memsrc.BucketProfile, fmt.Sprintf("第 1 段 · 关于你与防误读边界（约 %.0f%%）", memsrc.ProfileShare*100)},
		{memsrc.BucketPrinciple, fmt.Sprintf("第 2 段 · 核心认知与决策原则（约 %.0f%%）", memsrc.PrincipleShare*100)},
		{memsrc.BucketContract, fmt.Sprintf("第 3 段 · 通用协作契约（约 %.0f%%）", memsrc.ContractShare*100)},
	}
	for _, s := range sections {
		items := grouped[s.key]
		fmt.Fprintf(&b, "## %s（%d 条 / %dB）\n\n", s.title, len(items), secBytes[s.key])
		if len(items) == 0 {
			b.WriteString("_（空）_\n\n")
			continue
		}
		for i, e := range items {
			fmt.Fprintf(&b, "%d. %s　〔%s · %s · %d 字节〕\n", i+1, e.Text, facetNameZH(e.Facet), e.ID, len(e.Text))
		}
		b.WriteString("\n")
	}
	return b.String(), nil
}

// residentRoomLabel names a resident room for a report title: "4 KB" for 4096, "1400 B" otherwise.
func residentRoomLabel(n int) string {
	if n%1024 == 0 {
		return fmt.Sprintf("%d KB", n/1024)
	}
	return fmt.Sprintf("%d B", n)
}

// facetNameZH is a facet's short Chinese name for review reports.
func facetNameZH(f string) string {
	switch entry.Facet(f) {
	case entry.Interaction:
		return "协作"
	case entry.Tools:
		return "工具"
	case entry.Judgement:
		return "判断"
	case entry.Workflow:
		return "做事"
	case entry.World:
		return "人和事"
	case entry.People:
		return "人物"
	case entry.Persona:
		return "画像"
	}
	return f
}

func renderPrinciplesV04(ov *overview.State, sum *ReviewBundleSummary) string {
	var b strings.Builder
	b.WriteString("# 全部 L1 核心原理清单（principles-v04）\n\n")

	var used, other []*overview.Pattern
	for _, p := range ov.Sorted(nil) {
		if p == nil {
			continue
		}
		switch p.KindOf() {
		case overview.KindProfileCore:
			if p.Used() {
				sum.ProfileCoreUsed++
			}
			continue
		case overview.KindContract:
			if p.Used() {
				sum.ContractsUsed++
			}
			continue
		case overview.KindOpsRunbook:
			if p.Used() {
				sum.OpsRunbooksUsed++
			}
			continue
		}
		sum.PrinciplesTotal++
		if p.Used() {
			used = append(used, p)
			if len(p.Poles) > 0 {
				sum.PrinciplesWithPoles++
			}
		} else {
			other = append(other, p)
		}
	}
	sum.PrinciplesUsed = len(used)

	fmt.Fprintf(&b, "- 活跃核心原理（A2 Principle）：%d 条（带张力 Poles：%d 条）\n", len(used), sum.PrinciplesWithPoles)
	fmt.Fprintf(&b, "- 其余原理（Candidate/Drifting/Retired）：%d 条\n", len(other))
	fmt.Fprintf(&b, "- 同批 L1 参考计数：画像核（A1）=%d 条 | 通用契约（B）=%d 条 | 运维手册（C，仅按需召回）=%d 条\n\n",
		sum.ProfileCoreUsed, sum.ContractsUsed, sum.OpsRunbooksUsed)

	b.WriteString("## 活跃核心原理\n\n")
	if len(used) == 0 {
		b.WriteString("_（无活跃原理）_\n\n")
	}
	for i, p := range used {
		fmt.Fprintf(&b, "### %d. `%s` [%s / %s / rooted=%t]\n", i+1, p.ID, p.Facet, p.Lifecycle, p.Rooted)
		fmt.Fprintf(&b, "- **表述**：%s\n", p.Text)
		if p.Dimension != "" {
			fmt.Fprintf(&b, "- **维度**：%s\n", p.Dimension)
		}
		if len(p.Poles) > 0 {
			b.WriteString("- **张力两端（Poles）**：\n")
			for _, pole := range p.Poles {
				fmt.Fprintf(&b, "  - 当「%s」→ %s\n", pole.When, pole.Choice)
			}
		}
		if p.Exception != "" {
			fmt.Fprintf(&b, "- **例外**：%s\n", p.Exception)
		}
		fmt.Fprintf(&b, "- **支撑**：scenes=%d, sources=%d, unique_quotes=%d, weeks=%d, counter_ratio=%.2f\n\n",
			p.ScenesCount, p.SourcesCount, p.UniqueQuotes, len(p.ActiveWeeks), p.CounterRatio)
	}

	if len(other) > 0 {
		b.WriteString("## 非活跃原理（供核查）\n\n")
		for _, p := range other {
			fmt.Fprintf(&b, "- `%s` [%s / %s / gate=%s] %s\n", p.ID, p.Facet, p.Lifecycle, p.Gate, p.Text)
		}
	}
	return b.String()
}

// isSensitiveProfileWorkLeak reports whether a point placed inside profile.Sensitive is actually an ops_runbook or a
// non-privacy work-methodology principle/contract that should never appear in profile:cat:*.
func isSensitiveProfileWorkLeak(st *store.State, ov *overview.State, pt profile.Point) bool {
	if strings.HasPrefix(pt.ID, "ov:runbook:") {
		return true
	}
	if ov != nil {
		pid := pt.ID
		if hexID, ok := strings.CutPrefix(pid, "ov:pattern:"); ok {
			pid = "ov:" + hexID
		} else if hexID, ok := strings.CutPrefix(pid, "ov:profile:"); ok {
			pid = "ov:" + hexID
		}
		if p := ov.Patterns[pid]; p != nil {
			if p.IsOpsRunbook() {
				return true
			}
			f := entry.Facet(p.Facet)
			if entry.IsWorkMethodFacet(f) && len(entry.PayloadCategories(f, p.Text, p.Situation, p.Choice, p.Exception)) == 0 {
				return true
			}
			return false
		}
	}
	if st != nil {
		if e := st.Entries[pt.ID]; e != nil {
			if entry.IsOpsRunbookEntry(e) {
				return true
			}
			if entry.IsWorkMethodFacet(e.Facet) {
				for _, c := range e.Categories {
					if c.By == entry.ByUser {
						return false
					}
				}
				return len(entry.PayloadCategories(e.Facet, e.PayloadTexts()...)) == 0
			}
			return false
		}
	}
	for _, pfx := range []string{"i-", "t-", "j-", "w-"} {
		if strings.HasPrefix(pt.ID, pfx) && len(entry.PayloadCategories(entry.Interaction, pt.Text)) == 0 {
			return true
		}
	}
	return false
}

func renderProfileV04(st *store.State, ov *overview.State, prof *profile.Summary, sum *ReviewBundleSummary) string {
	var b strings.Builder
	b.WriteString("# 新版用户侧写（profile-v04）\n\n")
	if prof == nil {
		b.WriteString("_（无侧写产物）_\n")
		return b.String()
	}

	checkSup := func(s string) {
		if auditProfileSupRe.MatchString(s) {
			sum.ProfileSupervisorHits++
		}
	}
	checkSup(prof.Overview)
	for _, r := range prof.Recent {
		checkSup(r)
	}
	for _, sec := range prof.Sections {
		checkSup(sec.Summary)
		for _, pt := range sec.Points {
			checkSup(pt.Text)
		}
	}
	for _, ssec := range prof.Sensitive {
		for _, pt := range ssec.Points {
			if isSensitiveProfileWorkLeak(st, ov, pt) {
				sum.ProfileSensitiveWorkHits++
				if ssec.Category == entry.CatEmotion {
					sum.ProfileEmoWorkHits++
				}
				if ssec.Category == entry.CatHealth {
					sum.ProfileHealthWorkHits++
				}
			}
		}
	}

	// Someone else's records in the sensitive sections, people lines in the world section (and the most of any one
	// person), and LOW_CONFIDENCE / one-off misreads anywhere in the profile.
	raw := func(id string) *entry.Entry {
		if st == nil {
			return nil
		}
		return st.Entries[id]
	}
	for _, ssec := range prof.Sensitive {
		for _, pt := range ssec.Points {
			if e := raw(pt.ID); e != nil && e.Facet == entry.People {
				sum.ProfileSensitivePeopleHits++
			}
		}
	}
	perPerson := map[string]int{}
	for _, sec := range prof.Sections {
		for _, pt := range sec.Points {
			e := raw(pt.ID)
			if e == nil {
				continue
			}
			if entry.IsUnreliableOneOff(e) {
				sum.ProfileLowConfidenceHits++
			}
			if sec.Facet != entry.World {
				continue
			}
			var names []string
			if e.Facet == entry.People {
				names = []string{e.Person}
			} else if strings.HasPrefix(e.Subject, "person:") {
				names = []string{e.Subject}
				if strings.HasPrefix(e.Target, "person:") {
					names = append(names, e.Target)
				}
			}
			if len(names) > 0 {
				sum.ProfileWorldPeopleLines++
			}
			for _, n := range names {
				perPerson[n]++
				sum.ProfileWorldMaxPerPerson = max(sum.ProfileWorldMaxPerPerson, perPerson[n])
			}
		}
	}
	for _, ssec := range prof.Sensitive {
		for _, pt := range ssec.Points {
			if e := raw(pt.ID); e != nil && entry.IsUnreliableOneOff(e) {
				sum.ProfileLowConfidenceHits++
			}
		}
	}

	fmt.Fprintf(&b, "- 模式：%s | 语言：%s | 日期：%s | 覆盖源条目：%d/%d\n",
		prof.Mode, prof.Lang, prof.Day, prof.CoveredCount, prof.SourceCount)
	fmt.Fprintf(&b, "- 红线审计：AI主管幻觉=%d | 敏感区混入工作规矩/手册=%d（emotion=%d, health=%d）| 敏感区混入他人记录=%d | 低置信/孤立误抽=%d\n",
		sum.ProfileSupervisorHits, sum.ProfileSensitiveWorkHits, sum.ProfileEmoWorkHits, sum.ProfileHealthWorkHits,
		sum.ProfileSensitivePeopleHits, sum.ProfileLowConfidenceHits)
	fmt.Fprintf(&b, "- 人和事分区：他人人物卡片与他人关系 %d 条（单人最多 %d 条）\n\n", sum.ProfileWorldPeopleLines, sum.ProfileWorldMaxPerPerson)

	if prof.Overview != "" {
		b.WriteString("## 总览\n\n")
		b.WriteString(prof.Overview + "\n\n")
	}
	if len(prof.Recent) > 0 {
		b.WriteString("## 近期关注\n\n")
		for _, r := range prof.Recent {
			fmt.Fprintf(&b, "- %s\n", r)
		}
		b.WriteString("\n")
	}
	b.WriteString("## 通用侧写分区\n\n")
	for _, sec := range prof.Sections {
		fmt.Fprintf(&b, "### %s（%d 条）\n\n", sec.Facet, len(sec.Points))
		if sec.Summary != "" {
			fmt.Fprintf(&b, "> %s\n\n", sec.Summary)
		}
		for _, pt := range sec.Points {
			fmt.Fprintf(&b, "- `[%s]` (%s) %s\n", pt.ID, pt.Last, pt.Text)
		}
		b.WriteString("\n")
	}
	b.WriteString("## 敏感侧写分区（严格隔离）\n\n")
	if len(prof.Sensitive) == 0 {
		b.WriteString("_（无敏感侧写条目）_\n")
	}
	for _, ssec := range prof.Sensitive {
		fmt.Fprintf(&b, "### profile:cat:%s（space=%s，%d 条）\n\n", ssec.Category, ssec.OriginSpace, len(ssec.Points))
		for _, pt := range ssec.Points {
			fmt.Fprintf(&b, "- `[%s]` (%s) %s\n", pt.ID, pt.Last, pt.Text)
		}
		b.WriteString("\n")
	}
	return b.String()
}

func renderEntitiesV04(st *store.State, cardIdx *people.CardIndex, today string, sum *ReviewBundleSummary) string {
	var b strings.Builder
	b.WriteString("# 合并后的人/事档案与图谱报告（entities-v04）\n\n")

	if st.Graph != nil {
		g := st.Graph
		sum.GraphNodesTotal = len(g.Nodes)
		sum.GraphMerges = len(g.Merges)
		for _, n := range g.Nodes {
			if n == nil {
				continue
			}
			if n.Type == "task" {
				if n.Status == "archived" {
					sum.GraphTasksArchived++
				} else if n.MergedInto == "" && n.Status != "not_entity" {
					sum.GraphTasksActive++
				}
			}
			if n.MergedInto == "" && n.Status != "archived" && n.Status != "not_entity" {
				sum.GraphNodesActive++
			}
		}
		collabSeen := map[string]bool{}
		for _, a := range g.Assertions {
			if a == nil {
				continue
			}
			p := graph.TypeName(a.P)
			if p == "about" {
				if a.Status == "archived" {
					sum.GraphAboutArchived++
				} else if a.Status != "retracted" && a.Status != "rejected" {
					sum.GraphAboutActive++
				}
			}
			if p == "collaborates_with" && a.Status != "archived" && a.Status != "retracted" && a.Status != "rejected" {
				s, o := g.Resolve(a.S), g.Resolve(a.O)
				if s != o {
					if collabSeen[o+"->"+s] {
						sum.GraphCollabMirrors++
					}
					collabSeen[s+"->"+o] = true
				}
			}
		}

		b.WriteString("## 图谱健康指标\n\n")
		fmt.Fprintf(&b, "- 节点总数：%d（活跃：%d）\n", sum.GraphNodesTotal, sum.GraphNodesActive)
		fmt.Fprintf(&b, "- 一次性 `task` 节点：已归档=%d，残余活跃=%d\n", sum.GraphTasksArchived, sum.GraphTasksActive)
		fmt.Fprintf(&b, "- 噪音 `about` 边：已归档=%d，残余活跃=%d\n", sum.GraphAboutArchived, sum.GraphAboutActive)
		fmt.Fprintf(&b, "- 双向 `collaborates_with` 镜像对：%d\n", sum.GraphCollabMirrors)
		fmt.Fprintf(&b, "- 实体归并记录（`graph.merges`）：%d\n\n", sum.GraphMerges)

		b.WriteString("## 实体归并明细（最多展示前 100 条）\n\n")
		if len(g.Merges) == 0 {
			b.WriteString("_（无归并记录）_\n\n")
		} else {
			limit := min(len(g.Merges), 100)
			for i := 0; i < limit; i++ {
				mr := g.Merges[i]
				fromName, intoName := mr.From, mr.Into
				if fn := g.Nodes[mr.From]; fn != nil && fn.Name != "" {
					fromName = fmt.Sprintf("%s (%s)", fn.Name, mr.From)
				}
				if tn := g.Nodes[mr.Into]; tn != nil && tn.Name != "" {
					intoName = fmt.Sprintf("%s (%s)", tn.Name, mr.Into)
				}
				fmt.Fprintf(&b, "%d. %s → %s (`%s`, %s)\n", i+1, fromName, intoName, mr.Proposal, mr.At)
			}
			b.WriteString("\n")
		}
	}

	b.WriteString("## 核心联系人档案抽检（前 20 位）\n\n")
	ranked := people.Ranked(st.Contacts)
	if cardIdx == nil {
		cardIdx = people.NewCardIndex(offlinePeopleInputWithClaims(st, today, sharedClaimsInput{}, nil))
	}
	seenKey := map[string]bool{}
	shown := 0
	for _, ct := range ranked {
		if ct == nil || entry.IsGenericPersonName(ct.Name) {
			continue
		}
		key := cardIdx.Key(ct.Person)
		if seenKey[key] {
			continue
		}
		card := cardIdx.BuildCard(ct.Person)
		if card == nil || seenKey[card.Person] {
			continue
		}
		seenKey[key] = true
		seenKey[card.Person] = true
		shown++
		fmt.Fprintf(&b, "### %d. %s (`%s`, score=%d)\n", shown, card.Name, card.Person, ct.Score)
		lines := 0
		for _, sec := range people.Sections {
			for _, ln := range card.Parts[sec] {
				fmt.Fprintf(&b, "- [%s] %s\n", sec, ln.Text)
				lines++
				if lines >= 8 {
					break
				}
			}
			if lines >= 8 {
				break
			}
		}
		if lines == 0 {
			b.WriteString("- _（无持久化卡片条目）_\n")
		}
		b.WriteString("\n")
		if shown >= 20 {
			break
		}
	}
	sum.ContactsShown = shown
	return b.String()
}

func renderSensitiveV04(st *store.State, sum *ReviewBundleSummary) string {
	var b strings.Builder
	b.WriteString("# 敏感分类全量清单（sensitive-v04）\n\n")

	byCat := map[string][]*entry.Entry{}
	for _, e := range st.Entries {
		if e == nil || !e.Live() || e.Status != entry.Stable || !e.IsSensitive() {
			continue
		}
		for _, c := range e.Cats() {
			byCat[c] = append(byCat[c], e)
		}
	}

	total := 0
	for _, cat := range entry.CategoryNames {
		list := byCat[cat]
		sum.SensitiveByCat[cat] = len(list)
		total += len(list)
	}
	fmt.Fprintf(&b, "- 在用（Live + Stable）敏感条目总计：%d\n", total)
	fmt.Fprintf(&b, "- 常驻 4 KB 敏感条目泄漏数：%d\n\n", sum.ResidentSensitiveHits)

	for _, cat := range entry.CategoryNames {
		list := byCat[cat]
		sort.Slice(list, func(i, j int) bool {
			if list[i].Facet != list[j].Facet {
				return list[i].Facet < list[j].Facet
			}
			return list[i].ID < list[j].ID
		})
		fmt.Fprintf(&b, "## %s（%d 条）\n\n", cat, len(list))
		if len(list) == 0 {
			b.WriteString("_（无）_\n\n")
			continue
		}
		for _, e := range list {
			by := "legacy"
			for _, c := range e.Categories {
				if entry.CategoryOf(c.Name) == cat {
					by = c.By
					break
				}
			}
			fmt.Fprintf(&b, "- `[%s]` (facet=%s, by=%s, space=%s) %s\n", e.ID, e.Facet, by, e.OriginSpace, e.Shown())
		}
		b.WriteString("\n")
	}
	return b.String()
}

func renderColdstartV04(st *store.State, residentBytes int, lang, today string, sum *ReviewBundleSummary) (string, error) {
	// Shallow-copy state with a filtered Entries map excluding all S6 assistant notes, passing ov=nil and prof=nil
	// to genuinely simulate a blank new user with 0 S6 notes + 0 L1 patterns without a 100+ MB JSON deep clone.
	cloneVal := *st
	cloneVal.Entries = make(map[string]*entry.Entry, len(st.Entries))
	strippedS6 := 0
	for id, e := range st.Entries {
		if e == nil {
			continue
		}
		if entry.IsAssistantNote(e.Origin) {
			strippedS6++
			continue
		}
		cloneVal.Entries[id] = e
	}
	clone := &cloneVal

	standing, err := collectStandingEntries(clone, nil, nil, residentBytes)
	if err != nil {
		return "", err
	}

	totalBytes := 0
	coldGrouped := map[string][]memsrc.Entry{}
	for _, e := range standing {
		totalBytes += len(e.Text) + 3
		sec := classifyStandingSection(e, nil)
		coldGrouped[sec] = append(coldGrouped[sec], e)
	}
	sum.ColdstartLines = len(standing)
	sum.ColdstartBytes = totalBytes
	sum.ColdstartProfileLines = len(coldGrouped[memsrc.BucketProfile])
	sum.ColdstartPrincipleLines = len(coldGrouped[memsrc.BucketPrinciple])
	sum.ColdstartContractLines = len(coldGrouped[memsrc.BucketContract])

	var b strings.Builder
	b.WriteString("# 空白新用户冷启动仿真产物（0 S6 + 0 L1 纯行为冷启动仿真 · coldstart-v04）\n\n")
	fmt.Fprintf(&b, "- 仿真条件：0 S6 + 0 L1 纯行为冷启动仿真——剔除全部 S6 笔记（共移除 %d 条），置空全部 L1 Overview（`ov=nil`）与 `profile-summary`，仅凭 T0/T1 L0 行为数据通过三段回退编译常驻\n", strippedS6)
	fmt.Fprintf(&b, "- 产出条数：%d 条（画像 %d | 原则 %d | 契约 %d | 热槽 %d）| 总字节数：%d / %d B | 语言：%s\n\n",
		len(standing), sum.ColdstartProfileLines, sum.ColdstartPrincipleLines, sum.ColdstartContractLines,
		len(coldGrouped[memsrc.BucketHot]), totalBytes, residentBytes, lang)

	b.WriteString("## 冷启动常驻全文\n\n")
	if len(standing) == 0 {
		b.WriteString("_（空）_\n")
	}
	for i, e := range standing {
		sec := classifyStandingSection(e, nil)
		fmt.Fprintf(&b, "%d. `[%s]` (section=%s, facet=%s, rank=%d) %s\n", i+1, e.ID, sec, e.Facet, e.Rank, e.Text)
	}
	return b.String(), nil
}

func renderV05AcceptanceWithClaims(st *store.State, ov *overview.State, ls *ledger.State, ptExisting *portrait.Portrait, ppExports []entry.PersonPortraitExport, residentBytes int, standingProfile, lang, today string, pol ledger.Policy, sum *ReviewBundleSummary, claimsIn sharedClaimsInput) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# v0.5 全链路验收报告（v05-acceptance · %s）\n\n", residentRoomLabel(residentBytes))

	if ls == nil {
		ls = ledger.NewState()
	}
	allRules := ls.Sorted(func(r *ledger.LedgerRule) bool { return r.MergedInto == "" && r.Status != ledger.StatusRetired })
	for _, r := range allRules {
		sum.LedgerRulesTotal++
		switch r.Status {
		case ledger.StatusHard:
			sum.LedgerRulesHard++
		case ledger.StatusActive:
			sum.LedgerRulesActive++
		}
		if r.Kind == ledger.KindGuardrail && r.Status.StandingEligible() {
			sum.LedgerGuardrailsActive++
		}
	}

	pt := ptExisting
	if pt == nil {
		refTime := time.Now()
		if t, err := time.Parse("2006-01-02", today); err == nil {
			refTime = t
		}
		pt = portrait.Build(st, portrait.BuildOptions{
			Now:         refTime,
			Lang:        lang,
			DataThrough: today,
			LedgerItems: ls.ExportResidentWithPolicy(st, today, pol),
		})
	}
	if pt != nil {
		sum.PortraitConfirmed = pt.ConfirmedCount
		sum.PortraitGuardrails = pt.GuardrailCount
		sum.PortraitProposed = pt.ProposedCount
		sum.PortraitSensitive = pt.SensitiveCount
	}

	focus := people.FocusRoster(st.Contacts, people.DefaultFocusLimit, today)
	sum.FocusPeopleCount = len(focus)
	sum.PersonPortraitsExported = len(ppExports)

	standingProfile = memsrc.NormalizeStandingProfile(standingProfile)
	isApp := standingProfile == memsrc.StandingProfileApplicability || standingProfile == memsrc.StandingProfileNucleus4K

	var traceExtras []memsrc.Extra
	if isApp {
		traceExtras = overview.ExitsWithOptions(overview.ExitStateFor(st, true), ov, overview.ExitOptions{
			UnifiedLine:  true,
			ClaimsCtx:    claimsIn.Base,
			ClaimsSource: claimsIn.Source,
		})
	} else {
		traceExtras = overview.ExitsWithState(overview.ExitStateFor(st, false), ov)
	}
	{
		var carrier memsrc.Extra
		if isApp {
			lOpts := ledger.ExportOptions{
				UnifiedLine:              true,
				PreserveCoreProfileClass: true,
				ClaimsCtx:                claimsIn.Base,
				ClaimsSource:             claimsIn.Source,
			}
			if items := ls.ExportAllWithOptions(st, today, pol, lOpts); len(items) > 0 {
				carrier.LedgerItems = items
			}
		} else if items := ls.ExportAllWithPolicy(st, today, pol); len(items) > 0 {
			carrier.LedgerItems = items
		}
		if pt != nil {
			var pv entry.PortraitExportView
			if isApp {
				pv = pt.ExportViewWithOptions(st, portrait.ExportOptions{
					UnifiedLine:  true,
					ClaimsCtx:    claimsIn.Base,
					ClaimsSource: claimsIn.Source,
				})
			} else {
				pv = pt.ExportView()
			}
			if pv.BioOverview != "" || len(pv.Claims) > 0 {
				carrier.Portrait = &pv
			}
		}
		if len(ppExports) > 0 {
			carrier.PersonPortraits = ppExports
		}
		if len(carrier.LedgerItems) > 0 || carrier.Portrait != nil || len(carrier.PersonPortraits) > 0 {
			traceExtras = append(traceExtras, carrier)
		}
	}
	allocMode := ""
	switch standingProfile {
	case memsrc.StandingProfileCore15:
		allocMode = memsrc.StandingProfileCore15
	case memsrc.StandingProfileApplicability:
		allocMode = memsrc.StandingProfileApplicability
	case memsrc.StandingProfileNucleus4K:
		allocMode = memsrc.StandingProfileNucleus4K
	}
	compileOpts := newResidentCompileOptions(today, allocMode, claimsIn)
	if isApp {
		placeIdx := buildOfflineWirePlaceIndex(st, nil, nil)
		compileOpts.UnifiedLine = true
		compileOpts.WireApplicabilityActive = true
		compileOpts.WireFoldOptions = buildResidentWireFoldOptions(st, today, true, true, "", claimsIn, placeIdx, nil, "")
	}
	cands, traces := memsrc.CompileResidentWithOptions(st, traceExtras, residentBytes, compileOpts)
	topExcl := memsrc.TopExcludedTraces(traces, 20)
	if sum != nil {
		sum.exitTraceLines = makeExitTraceIDLines(traces, cands)
	}
	sum.ExitTraceTotal = len(traces)
	sum.ExitTraceStanding = len(cands)
	sum.ExitTraceExcludedTop = len(topExcl)

	fmt.Fprintf(&b, "- 规则与边界账本：活跃/候选共 %d 条（硬规则 %d · 生效 %d · 防误读边界生效 %d）\n",
		sum.LedgerRulesTotal, sum.LedgerRulesHard, sum.LedgerRulesActive, sum.LedgerGuardrailsActive)
	fmt.Fprintf(&b, "- 我的画像（10 维）：已确认 %d（防误读边界 %d）· 待确认 %d · 私人维度 %d（模式：%s）\n",
		sum.PortraitConfirmed, sum.PortraitGuardrails, sum.PortraitProposed, sum.PortraitSensitive, pt.Mode)
	fmt.Fprintf(&b, "- 重点人物（Focus Roster）：%d 人 · 双通道导出 %d 人\n",
		sum.FocusPeopleCount, sum.PersonPortraitsExported)
	fmt.Fprintf(&b, "- ExitTrace 审计：追踪 %d 条 · 常驻入选 %d 条 · Top-20 未进常驻重要条目 %d 条\n\n",
		sum.ExitTraceTotal, sum.ExitTraceStanding, sum.ExitTraceExcludedTop)

	b.WriteString("## 1. 规则与边界账本（ledger-state.json）\n\n")
	if len(allRules) == 0 {
		b.WriteString("_（空）_\n\n")
	} else {
		for i, r := range allRules {
			if i >= 40 {
				fmt.Fprintf(&b, "- …其余 %d 条\n", len(allRules)-i)
				break
			}
			fmt.Fprintf(&b, "%d. `[%s]` (%s / %s / scope=%s) ev=%d viol=%d(14d=%d) ctr=%d — %s\n",
				i+1, r.ID, r.Kind, r.Status, r.Scope, r.EvidenceCount, r.ViolationCount, r.RecentViol14d, r.CounterCount, r.EffectiveText())
		}
		b.WriteString("\n")
	}

	b.WriteString("## 2. 我的画像（portrait.json）\n\n")
	if pt.BioOverview != "" {
		fmt.Fprintf(&b, "### 我是谁（总览）\n\n%s\n\n", pt.BioOverview)
	}
	for _, spec := range portrait.Dimensions {
		sec, ok := pt.Section(spec.Key)
		if !ok || len(sec.Claims) == 0 {
			continue
		}
		fmt.Fprintf(&b, "### %s（%s · %d 条）\n\n", spec.TitleZH, spec.Group, len(sec.Claims))
		for _, cl := range sec.Claims {
			if cl.Status == entry.PortraitStatusRejected {
				continue
			}
			fmt.Fprintf(&b, "- `[%s]` (%s/%s) %s\n", cl.ID, cl.Status, cl.SourceKind, cl.Shown())
		}
		b.WriteString("\n")
	}

	b.WriteString("## 3. 重点人物双通道出口（Focus Roster）\n\n")
	if len(ppExports) == 0 {
		b.WriteString("_（无重点人物导出）_\n\n")
	} else {
		for i, pp := range ppExports {
			if i >= 25 {
				break
			}
			fmt.Fprintf(&b, "%d. **%s** (`%s`, tier=%s, local=%t, aliases=%v)\n", i+1, pp.Name, pp.Person, pp.PortraitTier, pp.LocalOnly, pp.Aliases)
			if pp.PortraitSummary != "" {
				fmt.Fprintf(&b, "   - 画像总览：%s\n", pp.PortraitSummary)
			}
			fmt.Fprintf(&b, "   - 通道1(客观)：facts=%d commitments=%d advice=%t | 通道2(私密/relationships)：inferred=%d evals=%d reported=%d\n",
				len(pp.Facts), len(pp.Commitments), pp.Advice != "", len(pp.Inferred), len(pp.UserEvals), len(pp.ReportedMentions))
		}
		b.WriteString("\n")
	}

	b.WriteString("## 4. ExitTrace · Top-20 未进常驻重要条目及原因\n\n")
	if len(topExcl) == 0 {
		b.WriteString("_（无未进常驻条目）_\n")
	} else {
		for i, tr := range topExcl {
			cov := ""
			if tr.CoveredBy != "" {
				cov = " covered_by=" + tr.CoveredBy
			}
			fmt.Fprintf(&b, "%d. `[%s]` (%s | disp=%s | reason=%s%s) %s\n",
				i+1, tr.ID, tr.Kind, tr.Disposition, tr.ExcludeReason, cov, tr.Text)
		}
	}
	return b.String()
}
