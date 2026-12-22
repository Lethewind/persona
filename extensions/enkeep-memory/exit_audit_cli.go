package main

// exit-audit: a read-only audit of the exits against the three applicability
// readings and the user's past applicability corrections. It is separate
// from exit-gate: exit-gate checks the self-card surface and decides a
// deployment; exit-audit reports on the per-turn set the hub delivers now (or
// on a candidate list), on the exit files a compile would write, and on the
// applicability correction log. Nothing in the state directory is written.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/exitaudit"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/exitline"
	exits "github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/export"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/overview"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/people"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/profile"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/recall"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona/sdk/go/wire"
)

// ErrExitAuditFailed is returned when one or more of the audit's hard checks
// is not at zero; main maps it to exit code 1.
var ErrExitAuditFailed = errors.New("exit audit checks failed")

// exitAuditPerTurn names the per-turn standing set in the report; the exit
// files are named by their path.
const exitAuditPerTurn = "per_turn"

// exitAuditDefaultWireHubCaps is the default comma-separated Hub capability
// list assumed by offline exit-audit wire evaluation.
const exitAuditDefaultWireHubCaps = wire.HubCapabilityMemoryApplicability + "," + wire.HubCapabilityMemoryApplicabilityReincluded

// exitAuditClaimsReadCacheMaxEntries bounds the shared pass ClaimsReadCache
// during offline exit-audit so hot standing/carrier/container lookups stay
// cached without pinning tens of thousands of one-shot readings on the heap.
const exitAuditClaimsReadCacheMaxEntries = 2048

const (
	probeMissNoLiveBacking     = "no_live_backing"
	probeMissCategoryGated     = "category_gated"
	probeMissStatusNotEligible = "status_not_eligible"
	probeMissPrivatePeople     = "private_people_gated"
	probeMissWorkOnlyLife      = "work_only_life_gated"
	probeMissEphemeralExpired  = "ephemeral_expired"
	probeMissRecallFiltered    = "recall_filtered"
	probeMissNotRankedInTopK   = "not_ranked_in_top_k"
)

// exitAuditOpts are the command's options.
type exitAuditOpts struct {
	State                 string
	ClaimsRead            string
	Today                 string
	Lang                  string
	ResidentBytes         int
	List                  string
	LineStats             string
	WireHubCaps           string
	TraceOut              string
	NonMainRecallVerified bool
	ProbeYieldedRecall    bool
}

// yieldedRecallProbe summarizes text-free recall reachability for standing
// candidates yielded to recall under -list applicability.
type yieldedRecallProbe struct {
	Probed         int            `json:"probed"`
	Hit            int            `json:"hit"`
	MissedIDs      []string       `json:"missed_ids"`
	MissedByReason map[string]int `json:"missed_by_reason,omitempty"`
}

type exitAuditCLIOutput struct {
	*exitaudit.Report
	YieldedRecallProbe *yieldedRecallProbe `json:"yielded_recall_probe,omitempty"`
}

// exitAuditCmd: enkeep-memory exit-audit -state <state dir|state.json> [-claims-read off|shadow|on] [-today YYYY-MM-DD]
// [-lang zh-Hans|en] [-resident-bytes N] [-list legacy|applicability|core15] [-line-stats <file>] [-wire-hub-caps <caps|none>]
// [-probe-yielded-recall]
func exitAuditCmd(args []string) error {
	fs := flag.NewFlagSet("exit-audit", flag.ContinueOnError)
	var o exitAuditOpts
	fs.StringVar(&o.State, "state", "", "state directory containing state.json, or a state.json file (read only)")
	fs.StringVar(&o.ClaimsRead, "claims-read", "", "claims reading mode: off, shadow, or on (default: on; overrides ENKEEP_CLAIMS_READ)")
	fs.StringVar(&o.Today, "today", "", "as-of day YYYY-MM-DD (default: latest active day)")
	fs.StringVar(&o.Lang, "lang", "zh-Hans", "language of the generated lines: zh-Hans or en")
	fs.IntVar(&o.ResidentBytes, "resident-bytes", 0, "per-turn budget in bytes as configured on the hub (up to 16384 for legacy, up to 32768 for applicability; required with -list legacy; applicability defaults to 32768 and core15 to 8192)")
	fs.StringVar(&o.List, "list", memsrc.StandingProfileLegacy, "which per-turn list to audit: legacy (the live default), applicability, or core15 (deprecated)")
	fs.StringVar(&o.LineStats, "line-stats", "", "optional JSON file with the unified line formatter's counts")
	fs.StringVar(&o.WireHubCaps, "wire-hub-caps", exitAuditDefaultWireHubCaps, "comma-separated hub capabilities assumed for offline wire-applicability audit (memory_applicability,memory_applicability_reincluded, or none)")
	fs.StringVar(&o.TraceOut, "trace-out", "", "optional path to write text-free full-candidate exit trace JSONL")
	fs.BoolVar(&o.NonMainRecallVerified, "non-main-recall-verified", false, "with -list applicability, move non-sensitive personal details out of standing once non-main entity recall is verified")
	fs.BoolVar(&o.ProbeYieldedRecall, "probe-yielded-recall", false, "with -list applicability, probe recall reachability for yielded primarily_elsewhere and no_evidence_here IDs and emit a text-free summary")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if strings.TrimSpace(o.State) == "" {
		return fmt.Errorf("-state is required")
	}
	rep, probe, err := runExitAuditWithProbe(o)
	if err != nil {
		return err
	}
	var payload any = rep
	if probe != nil {
		payload = exitAuditCLIOutput{
			Report:             rep,
			YieldedRecallProbe: probe,
		}
	}
	b, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "audited with claims_read=%s (source: %s)\n", rep.ClaimsRead, rep.ClaimsReadSource)
	fmt.Println(string(b))
	if !rep.Pass {
		return ErrExitAuditFailed
	}
	return nil
}

// exitAuditAllocMode maps the -list value onto the compile's selection mode.
func exitAuditAllocMode(list string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(list)) {
	case "", memsrc.StandingProfileLegacy:
		return "", nil
	case memsrc.StandingProfileCore15:
		return memsrc.StandingProfileCore15, nil
	case memsrc.StandingProfileApplicability:
		return memsrc.StandingProfileApplicability, nil
	case memsrc.StandingProfileNucleus4K:
		return memsrc.StandingProfileNucleus4K, nil
	}
	return "", fmt.Errorf("-list %q: want %s, %s, %s, or %s", list, memsrc.StandingProfileLegacy, memsrc.StandingProfileApplicability, memsrc.StandingProfileNucleus4K, memsrc.StandingProfileCore15)
}

// exitAuditRoom is the per-turn room to evaluate against. The legacy list is
// compiled at the budget the hub is configured with, which the state does not
// record: it must be given, never guessed. The applicability list accepts up to
// 32768 bytes (defaulting to 32768 when omitted); nucleus4k defaults to 3800
// (within the 4096-byte ceiling); core15 defaults to 8192.
func exitAuditRoom(mode string, n int) (int, error) {
	switch {
	case n < 0:
		return 0, fmt.Errorf("-resident-bytes %d: must not be negative", n)
	case mode == memsrc.StandingProfileApplicability:
		if n == 0 {
			return memsrc.ApplicabilityMaxResidentBytes, nil
		}
		return memsrc.ClampResidentBytesForProfile(n, memsrc.StandingProfileApplicability), nil
	case mode == memsrc.StandingProfileNucleus4K:
		if n == 0 {
			return memsrc.Nucleus4KContentBudgetBytes, nil
		}
		return memsrc.ClampResidentBytesForProfile(n, memsrc.StandingProfileNucleus4K), nil
	case n > 0:
		return memsrc.ClampResidentBytes(n), nil
	case mode == memsrc.StandingProfileCore15:
		return memsrc.Core15TotalBudgetBytes, nil
	}
	return 0, fmt.Errorf("-resident-bytes is required with -list %s: give the per-turn budget the hub is configured with", memsrc.StandingProfileLegacy)
}

// exitAuditNotSeen is what the exits take into account that an offline
// audit of the state does not see; the report lists it.
var exitAuditNotSeen = []string{
	"live_delta: the hub's in-session additions to the per-turn set",
	"rulebook_dedupe: the hub's rulebook de-duplication",
	"shared_tombstones: entries deleted through the hub's shared tombstones",
	"main_space_names: the main conversation's configured space names (live and offline share the default [\"main\"] until the hub advertises custom names)",
	"todo_closed: to-do close days, for lines that end with a to-do",
	"worker_handoff: what the hub hands a worker",
	"history_lane_projection: history-lane entries carry no post-hoc applicability corrections and use legacy valid-time projection (tracked separately)",
	"snapshot_memory_entries_path: offline audit reads state.json and compiles per-turn candidates via CompileResidentWithOptions (which keeps EvidenceIDs/CoveredIDs for backing-entry checks) rather than paging app.memoryPageCtx/HubPageWith on a live snapshot, so it does not cover HubPageWith wire filters (Pageable/idRe/non-active withholding/HubPoolMost), live profile summary, the compiled self-card and atlas surface, or overview_standing=single",
}

// exitAuditNotSeenLineStats is listed when the line formatter's counts are
// not in the report: with the unified line switch off nothing counts the
// lines left out whole over budget, and none were passed with -line-stats.
const exitAuditNotSeenLineStats = "over_budget_lines: whole lines left out over budget are not counted with the unified line switch off; pass -line-stats to report them"

// exitAuditNotSeenFor is what this audit does not see, given the formatter's
// counts passed in (nil when none) and whether the unified line switch was on
// for the per-turn compile. The audit compiles with it off, as the hub runs.
func exitAuditNotSeenFor(stats *exitline.AuditStats, unifiedLine bool) []string {
	out := append([]string{}, exitAuditNotSeen...)
	if stats == nil && !unifiedLine {
		out = append(out, exitAuditNotSeenLineStats)
	}
	return out
}

// exitAuditExtrasWithClaims assembles the shared offline per-turn extras once
// so both per-turn candidate auditing and offline wire-applicability auditing
// read the exact same projection.
func exitAuditExtrasWithClaims(st *store.State, src offlineExitSources, today, lang string, claimsIn sharedClaimsInput, personAudit *people.ClaimsFilterAudit) []memsrc.Extra {
	return offlineExitExtras(st, src, offlinePersonPortraitsWithClaims(st, nil, today, lang, claimsIn, personAudit), today, ledger.DefaultPolicy())
}

// exitAuditCandidatesWithExtrasAndClaims compiles the per-turn list the audit
// reads from the shared offline extras at the given room and list.
func exitAuditCandidatesWithExtrasAndClaims(st *store.State, extras []memsrc.Extra, today string, room int, mode string, claimsIn sharedClaimsInput) []memsrc.Candidate {
	cands, _ := memsrc.CompileResidentWithOptions(st, extras, room, newResidentCompileOptions(today, mode, claimsIn))
	return cands
}

// parseExitAuditWireHubCaps parses -wire-hub-caps into a canonical capability
// list. Empty input defaults to both memory_applicability and
// memory_applicability_reincluded; "none" means an empty capability set.
func parseExitAuditWireHubCaps(raw string) ([]string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return []string{wire.HubCapabilityMemoryApplicability, wire.HubCapabilityMemoryApplicabilityReincluded}, nil
	}
	if strings.EqualFold(s, "none") {
		return []string{}, nil
	}
	var hasApp, hasReinc bool
	for _, part := range strings.Split(s, ",") {
		tok := strings.TrimSpace(part)
		switch tok {
		case "":
			return nil, fmt.Errorf("-wire-hub-caps %q: empty capability token", raw)
		case wire.HubCapabilityMemoryApplicability:
			hasApp = true
		case wire.HubCapabilityMemoryApplicabilityReincluded:
			hasReinc = true
		default:
			return nil, fmt.Errorf("-wire-hub-caps %q: unknown capability %q (want %s, %s, or none)",
				raw, tok, wire.HubCapabilityMemoryApplicability, wire.HubCapabilityMemoryApplicabilityReincluded)
		}
	}
	caps := make([]string, 0, 2)
	if hasApp {
		caps = append(caps, wire.HubCapabilityMemoryApplicability)
	}
	if hasReinc {
		caps = append(caps, wire.HubCapabilityMemoryApplicabilityReincluded)
	}
	return caps, nil
}

// exitAuditWireHubPage calls memsrc.HubPageWith for offline wire-boundary
// evaluation (overridable in tests to simulate page evaluation errors).
var exitAuditWireHubPage = func(st *store.State, extras []memsrc.Extra, p memsrc.Params) (memsrc.Result, memsrc.Counts, error) {
	return memsrc.HubPageWith(st, nil, extras, p)
}

// exitAuditWireApplicability recomputes wire-applicability omission, degradation,
// and fold self-check violation counts offline through the exact same
// memsrc.HubPageWith wire-boundary function used on the service path, reusing
// the shared offline extras, the shared claims input constructor, and the
// assumed Hub capability list.
func exitAuditWireApplicability(st *store.State, extras []memsrc.Extra, today string, room int, mode string, claimsIn sharedClaimsInput, hubCaps []string) (*exitaudit.WireAssumptions, *memsrc.WireApplicabilityAudit) {
	return exitAuditWireApplicabilityWithPlaces(st, extras, today, room, mode, claimsIn, hubCaps, nil, nil)
}

func exitAuditWireApplicabilityWithPlaces(st *store.State, extras []memsrc.Extra, today string, room int, mode string, claimsIn sharedClaimsInput, hubCaps []string, sidecar *wirePlacesSidecar, carrierAliases map[string][]settle.CorrectionAlias) (*exitaudit.WireAssumptions, *memsrc.WireApplicabilityAudit) {
	return exitAuditWireApplicabilityWithOptions(st, extras, today, room, mode, false, false, claimsIn, hubCaps, sidecar, carrierAliases)
}

func exitAuditWireApplicabilityWithOptions(st *store.State, extras []memsrc.Extra, today string, room int, mode string, unifiedLine, nonMainVerified bool, claimsIn sharedClaimsInput, hubCaps []string, sidecar *wirePlacesSidecar, carrierAliases map[string][]settle.CorrectionAlias) (*exitaudit.WireAssumptions, *memsrc.WireApplicabilityAudit) {
	if !memsrc.HubSupportsWireApplicability(hubCaps) {
		assumptions, audit, _ := exitaudit.ResolveWireEvaluation(hubCaps, nil, nil)
		return assumptions, audit
	}
	defer memsrc.ClearPagePoolCache()
	hubReincluded := memsrc.HubSupportsWireReincluded(hubCaps)
	wireBase := memsrc.WireReadingBase{
		KnownProjects:    claimsIn.Base.KnownProjects,
		KnownProjectSet:  claimsIn.Base.KnownProjectSet,
		MainSpaceNames:   claimsIn.Base.MainSpaceNames,
		MainSpaceNameSet: claimsIn.Base.MainSpaceNameSet,
		TodoClosed:       claimsIn.Base.TodoClosed,
	}
	var projects []entry.KBProject
	if st != nil && st.Exits != nil {
		projects = st.Exits.Projects
	}
	var sessions map[string]memsrc.WireSessionPlace
	var conversations map[string]memsrc.WireConversationPlace
	if sidecar != nil {
		sessions = sidecar.Sessions
		conversations = sidecar.Conversations
	}
	params := memsrc.Params{
		Contribution:                memorySourceID,
		Limit:                       1,
		ResidentBytes:               room,
		AsOfDay:                     today,
		StandingProfile:             mode,
		UnifiedLine:                 unifiedLine,
		NonMainEntityRecallVerified: nonMainVerified,
		ClaimsSource:                claimsIn.Source,
		WireApplicability:           true,
		WireHubReincluded:           hubReincluded,
		WireBase:                    wireBase,
		WireSource:                  claimsIn.Source,
		WirePlaceIndex:              memsrc.BuildWirePlaceIndex(projects, nil, sessions, conversations),
		SkipUnifiedMeta:             true,
	}
	if claimsIn.Mode != curate.ClaimsReadOn && !claimsIn.CorrectionsUnreadable {
		// When claims_read is off or shadow and the correction log read
		// cleanly, ReadingFromEntriesResolved keeps PerEntryCorrections=false
		// on the live path; the offline wire audit still exercises the fold
		// boundary using the loaded correction log. When the correction log is
		// unreadable/incomplete, fail closed and withhold wire triples.
		corrIdx := claimsIn.CorrectionsIndex
		if corrIdx == nil && len(claimsIn.Corrections) > 0 {
			corrIdx = settle.NewApplicabilityCorrectionIndex(claimsIn.Corrections)
		}
		groupOf := settle.DefaultCorrectionGroupID
		if claimsIn.Source != nil && claimsIn.Source.GroupOf != nil {
			groupOf = claimsIn.Source.GroupOf
		}
		aliases := carrierAliases
		if len(aliases) == 0 && claimsIn.Source != nil {
			aliases = claimsIn.Source.CarrierAliases
		}
		selectCorrs := func(id string) []settle.ClaimsCorrection {
			return corrIdx.SelectWithAliases(id, groupOf, aliases)
		}
		params.WireReader = func(_ *exitline.ClaimsSource, id string, backing []*entry.Entry, base settle.ClaimsContext) exitline.ResolvedReading {
			var corrs []settle.ClaimsCorrection
			if len(backing) == 1 && backing[0] != nil {
				corrs = selectCorrs(backing[0].ID)
				if id != "" && id != backing[0].ID {
					seen := make(map[string]bool, len(corrs))
					for _, c := range corrs {
						if c.Event.ID != "" {
							seen[c.Event.ID] = true
						}
					}
					for _, c := range selectCorrs(id) {
						if c.Event.ID != "" && seen[c.Event.ID] {
							continue
						}
						corrs = append(corrs, c)
					}
				}
			} else {
				corrs = selectCorrs(id)
			}
			ctx := base
			ctx.Corrections = corrs
			return exitline.ResolvedReading{
				Reading:             exitline.ReadingFromEntries(id, backing, ctx),
				Corrections:         corrs,
				PerEntryCorrections: true,
			}
		}
	}
	_, counts, err := exitAuditWireHubPage(st, extras, params)
	assumptions, audit, _ := exitaudit.ResolveWireEvaluation(hubCaps, counts.WireAudit, err)
	return assumptions, audit
}

// runExitAudit loads the state read-only, compiles the per-turn standing set,
// reads the applicability correction log and runs the audit.
func runExitAudit(o exitAuditOpts) (*exitaudit.Report, error) {
	rep, _, err := runExitAuditWithProbe(o)
	return rep, err
}

func runExitAuditWithProbe(o exitAuditOpts) (*exitaudit.Report, *yieldedRecallProbe, error) {
	mode, err := exitAuditAllocMode(o.List)
	if err != nil {
		return nil, nil, err
	}
	if _, err := exitAuditRoom(mode, o.ResidentBytes); err != nil {
		return nil, nil, err
	}
	if _, err := parseExitAuditWireHubCaps(o.WireHubCaps); err != nil {
		return nil, nil, err
	}
	if _, _, err := resolveOfflineClaimsReadFlag(o.ClaimsRead, curate.ClaimsReadOn); err != nil {
		return nil, nil, err
	}
	stPath, dir := o.State, o.State
	if info, err := os.Stat(o.State); err == nil && !info.IsDir() {
		dir = filepath.Dir(o.State)
	} else {
		stPath = filepath.Join(o.State, "state.json")
	}
	st, err := readState(stPath)
	if err != nil {
		return nil, nil, fmt.Errorf("read state: %w", err)
	}
	st.Digests = nil
	return runExitAuditWithLoadedState(o, st, dir, true)
}

func runExitAuditWithLoadedState(o exitAuditOpts, st *store.State, dir string, useSharedCaches bool) (*exitaudit.Report, *yieldedRecallProbe, error) {
	mode, err := exitAuditAllocMode(o.List)
	if err != nil {
		return nil, nil, err
	}
	room, err := exitAuditRoom(mode, o.ResidentBytes)
	if err != nil {
		return nil, nil, err
	}
	wireHubCaps, err := parseExitAuditWireHubCaps(o.WireHubCaps)
	if err != nil {
		return nil, nil, err
	}
	claimsRead, claimsReadSource, err := resolveOfflineClaimsReadFlag(o.ClaimsRead, curate.ClaimsReadOn)
	if err != nil {
		return nil, nil, err
	}
	var stats *exitline.AuditStats
	if strings.TrimSpace(o.LineStats) != "" {
		if stats, err = loadExitAuditLineStats(o.LineStats); err != nil {
			return nil, nil, err
		}
	}
	today := strings.TrimSpace(o.Today)
	if today == "" {
		if len(st.ActiveDays) > 0 {
			today = st.ActiveDays[len(st.ActiveDays)-1]
		} else {
			today = time.Now().Format("2006-01-02")
		}
	}
	lang := strings.TrimSpace(o.Lang)
	if lang == "" {
		lang = "zh-Hans"
	}
	src, err := loadOfflineExitSources(dir)
	if err != nil {
		return nil, nil, err
	}
	claimsIn := buildSharedClaimsInput(st, dir, claimsRead, nil, nil, true)
	if claimsIn.CorrectionsErr != nil {
		return nil, nil, fmt.Errorf("read applicability corrections: %w", claimsIn.CorrectionsErr)
	}
	var lookupCache *store.EntryLookupCache
	var lookupFn func(string) *entry.Entry
	var readCache *exitline.ClaimsReadCache
	if useSharedCaches {
		lookupCache = store.NewEntryLookupCache(st)
		defer lookupCache.Close()
		lookupFn = lookupCache.Func()
		readCache = exitline.NewClaimsReadCache(exitAuditClaimsReadCacheMaxEntries)
		defer readCache.Clear()
		if claimsIn.Source != nil {
			claimsIn.Source.Lookup = lookupFn
			claimsIn.Source.LookupUncached = false
			claimsIn.Source.ReadCache = readCache
		}
	}
	log, issues := claimsIn.Corrections, claimsIn.CorrectionsIssues
	isApp := mode == memsrc.StandingProfileApplicability || mode == memsrc.StandingProfileNucleus4K
	wireHubActive := memsrc.HubSupportsWireApplicability(wireHubCaps)
	ovSt := overview.ExitStateFor(st, isApp)
	carrierGroups := collectActiveCarrierGroups(st, ovSt, src)
	var groupOf func(string) string
	if claimsIn.Source != nil {
		groupOf = claimsIn.Source.GroupOf
	}
	carrierTransitions, carrierAliases := resolveCarrierTransitionsAndAliases(log, st, ovSt, src, groupOf)
	carrierAliasFP := carrierAliasesFingerprint(carrierAliases)
	if claimsIn.Mode == curate.ClaimsReadOn && claimsIn.Source != nil {
		claimsIn.Source.AttachCarrierAliases(carrierAliases, carrierAliasFP)
		claimsIn.CorrectionsVersion = claimsIn.Source.CorrectionsVersion
	}
	facts := settle.SessionFacts{
		Place:            settle.Place{System: settle.SystemPersona},
		MainConversation: true,
		Actor:            settle.ActorMain,
		Now:              today,
	}
	var wirePlaces *wirePlacesSidecar
	var wirePlacesStatus string
	var wirePlacesErr error
	if wireHubActive {
		auditRefTime := time.Now().UTC()
		if parsedDay, perr := time.Parse("2006-01-02", today); perr == nil {
			auditRefTime = parsedDay.Add(24 * time.Hour)
		}
		wirePlaces, wirePlacesStatus, wirePlacesErr = loadWirePlacesSidecarStatusAt(dir, auditRefTime)
	}
	var personAudit people.ClaimsFilterAudit
	var extras []memsrc.Extra
	var cands []memsrc.Candidate
	var traces []entry.ExitTraceItem
	var yieldStats *memsrc.StandingYieldStats
	var targetCeiling int
	if isApp {
		attachActivePairs(dir, &claimsIn)
		extras = offlineExitExtrasWithOptions(st, src, offlinePersonPortraitsWithClaims(st, nil, today, lang, claimsIn, &personAudit), today, ledger.DefaultPolicy(), true, true, claimsIn)
		compileRoom := memsrc.ApplicabilityMaxResidentBytes
		targetCeiling = compileRoom
		var ys memsrc.StandingYieldStats
		var lineAudit exitline.AuditStats
		compileOpts := newResidentCompileOptions(today, mode, claimsIn)
		compileOpts.UnifiedLine = true
		compileOpts.WireApplicabilityActive = wireHubActive
		if wireHubActive {
			wirePlaceIdx := buildOfflineWirePlaceIndex(st, nil, wirePlaces)
			compileOpts.WireFoldOptions = buildResidentWireFoldOptions(st, today, true, memsrc.HubSupportsWireReincluded(wireHubCaps), "", claimsIn, wirePlaceIdx, nil, "")
		}
		compileOpts.NonMainEntityRecallVerified = o.NonMainRecallVerified
		compileOpts.ActiveSources = buildActiveSourcesForOfflineState(dir, st)
		compileOpts.YieldStats = &ys
		compileOpts.UnifiedLineAudit = &lineAudit
		uOpts := exitline.Options{
			Now:           today,
			Lang:          lang,
			HubReincluded: memsrc.HubSupportsWireReincluded(wireHubCaps),
		}
		if wireHubActive {
			// Render from the main-conversation perspective; explicit WireFoldOptions
			// above still pre-excludes Hub-level wire NoSend candidates so budget and
			// YieldStats.WireNoSend stay aligned with HubPageWith.
			uOpts.Session = &facts
		}
		compileOpts.UnifiedLineOptions = &uOpts
		cands, traces = memsrc.CompileResidentWithOptions(st, extras, compileRoom, compileOpts)
		yieldStats = &ys
		if stats == nil {
			stats = &lineAudit
		}
	} else {
		extras = exitAuditExtrasWithClaims(st, src, today, lang, claimsIn, &personAudit)
		cands, traces = memsrc.CompileResidentWithOptions(st, extras, room, newResidentCompileOptions(today, mode, claimsIn))
	}
	if tracePath := strings.TrimSpace(o.TraceOut); tracePath != "" {
		if err := writeExitTraceIDLines(tracePath, makeExitTraceIDLines(traces, cands)); err != nil {
			return nil, nil, fmt.Errorf("write exit trace: %w", err)
		}
	}
	traces = nil
	files, skipped, err := exitAuditFilesWithClaims(st, today, lang, claimsIn)
	if err != nil {
		return nil, nil, err
	}
	entries := exitAuditEntriesWithLookup(st, cands, files, log, lookupFn)
	exitAuditLoadCarrierColdEntriesWithLookup(st, entries, carrierGroups, carrierTransitions, log, lookupFn)
	wireRoom := room
	if isApp {
		wireRoom = memsrc.ApplicabilityMaxResidentBytes
	}
	wireAssumptions, wireAudit := exitAuditWireApplicabilityWithOptions(st, extras, today, wireRoom, mode, isApp, o.NonMainRecallVerified, claimsIn, wireHubCaps, wirePlaces, carrierAliases)
	if wireAssumptions != nil && wireHubActive {
		wireAssumptions.PlacesCacheStatus = wirePlacesStatus
		if wirePlacesErr != nil {
			wireAssumptions.PlacesCacheReason = strings.TrimSpace(wirePlacesErr.Error())
		}
	}
	perTurn := exitaudit.Exit{Name: exitAuditPerTurn, Facts: facts, Room: room, Lines: exitAuditLinesWithSources(cands, entries, src)}
	list := mode
	if list == "" {
		list = memsrc.StandingProfileLegacy
	}
	var claimsAudit *exitaudit.ClaimsAuditReport
	switch {
	case claimsRead == curate.ClaimsReadOff:
		claimsAudit = &exitaudit.ClaimsAuditReport{
			Status: exitaudit.ClaimsAuditStatusNotApplicable,
			Reason: "claims_read=" + curate.ClaimsReadOff,
		}
	case claimsIn.CorrectionsUnreadable:
		if claimsRead == curate.ClaimsReadShadow {
			claimsAudit = &exitaudit.ClaimsAuditReport{
				Status: exitaudit.ClaimsAuditStatusNotApplicable,
				Reason: "claims_read=" + curate.ClaimsReadShadow,
			}
		} else {
			claimsAudit = &exitaudit.ClaimsAuditReport{
				Status: exitaudit.ClaimsAuditStatusError,
				Reason: exitaudit.CheckLogUnreadable,
			}
		}
	default:
		auditSrc := claimsIn.Source
		auditClaimsIn := claimsIn
		status := exitaudit.ClaimsAuditStatusEvaluated
		reason := ""
		if claimsRead == curate.ClaimsReadShadow {
			status = exitaudit.ClaimsAuditStatusNotApplicable
			reason = "claims_read=" + curate.ClaimsReadShadow
			// Under shadow, evaluate wire-unavailable, synthesis, and person-card
			// exclusion counts read-only against an on-mode ClaimsSource without
			// altering the byte-identical shadow exits above.
			shadowOn := buildSharedClaimsInputFromLog(st, curate.ClaimsReadOn, log, claimsIn.Base.MainSpaceNames, claimsIn.Base.TodoClosed)
			if shadowOn.Source != nil {
				shadowOn.Source.AttachCarrierAliases(carrierAliases, carrierAliasFP)
				shadowOn.CorrectionsVersion = shadowOn.Source.CorrectionsVersion
				if useSharedCaches {
					shadowOn.Source.Lookup = lookupFn
					shadowOn.Source.LookupUncached = false
					shadowOn.Source.ReadCache = readCache
				}
			}
			auditSrc = shadowOn.Source
			auditClaimsIn = shadowOn
			var shadowPersonAudit people.ClaimsFilterAudit
			_ = offlinePersonPortraitsWithClaims(st, nil, today, lang, shadowOn, &shadowPersonAudit)
			personAudit = shadowPersonAudit
		}
		wuAudit := memsrc.NewWireUnavailableDropAudit(st, today, auditSrc)
		sum := curate.AuditClaimsState(st, log, curate.ClaimsAuditOptions{
			Now:                     today,
			MainSpaceNames:          claimsIn.Base.MainSpaceNames,
			GroupOf:                 claimsIn.Source.GroupOf,
			CarrierAliases:          carrierAliases,
			CarrierAliasFingerprint: carrierAliasFP,
			ClaimsSource:            auditSrc,
			OnEntryEvaluated:        wuAudit.RecordEntry,
		})
		wuTotal, wuByReason, wuIDs := wuAudit.FinishExtras(extras)
		prof, err := profile.Load(dir)
		if err != nil {
			return nil, nil, fmt.Errorf("load profile: %w", err)
		}
		synthAudit := memsrc.AuditSynthesisDrops(st, prof, extras, today, auditSrc)
		var selfCardSynthAudit exitline.SynthesisFilterAudit
		_ = selfCardSlotInputsFromStateWithSharedClaims(st, dir, today, auditClaimsIn, &selfCardSynthAudit)
		synthAudit.Merge(&selfCardSynthAudit)
		synthAudit.Merge(&exitline.SynthesisFilterAudit{
			Total:       personAudit.Total,
			ByReason:    personAudit.ByReason,
			ExcludedIDs: personAudit.ExcludedIDs,
		})
		claimsAudit = &exitaudit.ClaimsAuditReport{
			Status:                              status,
			Reason:                              reason,
			TotalLiveEntries:                    sum.TotalLiveEntries,
			HubSystemMismatch:                   sum.HubSystemMismatch,
			FoldInexactCount:                    sum.FoldInexactCount,
			FoldInexactByReason:                 sum.FoldInexactByReason,
			UserExclusionsOver32Count:           sum.UserExclusionsOver32Count,
			UserExclusionsOver32IDs:             sum.UserExclusionsOver32IDs,
			NoSendCount:                         sum.NoSendCount,
			NoSendIDs:                           sum.NoSendIDs,
			GroupsOver16Count:                   sum.GroupsOver16Count,
			GroupsOver16IDs:                     sum.GroupsOver16IDs,
			VersionOrSeenMismatchCount:          sum.VersionOrSeenMismatchCount,
			VersionOrSeenMismatchIDs:            sum.VersionOrSeenMismatchIDs,
			RejectedClaimsCount:                 sum.RejectedClaimsCount,
			RejectedClaimsIDs:                   sum.RejectedClaimsIDs,
			MalformedGroupsCount:                sum.MalformedGroupsCount,
			MalformedGroupsIDs:                  sum.MalformedGroupsIDs,
			FallbackByReason:                    sum.FallbackByReason,
			MemberExclusionFoldDiffCount:        sum.MemberExclusionFoldDiffCount,
			MemberExclusionFoldDiffIDs:          sum.MemberExclusionFoldDiffIDs,
			MemberWidensDropped:                 sum.MemberWidensDropped,
			LegacyMainSpaceExclusionMissedCount: sum.LegacyMainSpaceExclusionMissedCount,
			LegacyMainSpaceExclusionMissedIDs:   sum.LegacyMainSpaceExclusionMissedIDs,
			ShownDiffCount:                      sum.ShownDiffCount,
			ShownDiffIDs:                        sum.ShownDiffIDs,
			CiteDiffCount:                       sum.CiteDiffCount,
			CiteDiffIDs:                         sum.CiteDiffIDs,
			SettleV2VtMismatchCount:             sum.SettleV2VtMismatchCount,
			SettleV2VtMismatchIDs:               sum.SettleV2VtMismatchIDs,
			UserPartialExclusionCount:           sum.UserPartialExclusionCount,
			UserPartialExclusionByReason:        sum.UserPartialExclusionByReason,
			UserPartialExclusionIDs:             sum.UserPartialExclusionIDs,
			PersonCardFilteredCount:             personAudit.Total,
			PersonCardFilteredByReason:          personAudit.ByReason,
			PersonCardFilteredIDs:               personAudit.ExcludedIDs,
			SynthesisFilteredCount:              synthAudit.Total,
			SynthesisFilteredByReason:           synthAudit.ByReason,
			SynthesisFilteredIDs:                synthAudit.ExcludedIDs,
			WireUnavailableFilteredCount:        wuTotal,
			WireUnavailableFilteredByReason:     wuByReason,
			WireUnavailableFilteredIDs:          wuIDs,
		}
	}
	if readCache != nil {
		readCache.Clear()
	}
	if lookupCache != nil && (!o.ProbeYieldedRecall || !st.HasColdStore()) {
		lookupCache.Close()
		lookupCache = nil
		if claimsIn.Source != nil {
			claimsIn.Source.Lookup = store.EntryLookup(st)
			claimsIn.Source.LookupUncached = true
			claimsIn.Source.ReadCache = nil
		}
	}
	rep := exitaudit.Run(exitaudit.Input{
		Today:              today,
		Exits:              append([]exitaudit.Exit{perTurn}, files...),
		Entries:            entries,
		CarrierGroups:      carrierGroups,
		CarrierAliases:     carrierAliases,
		CarrierTransitions: carrierTransitions,
		Base:               claimsIn.Base,
		Log:                log,
		LogIssues:          issues,
		GroupOf:            claimsIn.Source.GroupOf,
		LineStats:          stats,
		Skipped:            skipped,
		PerTurn: exitaudit.PerTurn{
			List:          list,
			Room:          room,
			TargetCeiling: targetCeiling,
			YieldedByTier: yieldStats,
		},
		NotSeen:          exitAuditNotSeenFor(stats, isApp),
		ClaimsRead:       claimsIn.Mode,
		ClaimsReadSource: claimsReadSource,
		ClaimsAudit:      claimsAudit,
		WireAssumptions:  wireAssumptions,
		WireAudit:        wireAudit,
	})
	rep.ClaimsRead = claimsRead
	rep.ClaimsReadSource = claimsReadSource
	var probe *yieldedRecallProbe
	if o.ProbeYieldedRecall {
		entries = nil
		files = nil
		cands = nil
		extras = nil
		perTurn = exitaudit.Exit{}
		carrierGroups = nil
		carrierTransitions = nil
		carrierAliases = nil
		probe = probeYieldedRecall(st, src, claimsIn, today, yieldStats)
		if lookupCache != nil {
			lookupCache.Close()
			lookupCache = nil
		}
	}
	return &rep, probe, nil
}

// probeYieldedRecall runs recall.Search against every yielded Tier 1
// (primarily_elsewhere, using each item's own LimitedTo project/space context)
// and Tier 2 (no_evidence_here, using a main-conversation query) ID and returns
// a strictly text-free {probed, hit, missed_ids} summary.
func probeYieldedRecall(st *store.State, src offlineExitSources, claimsIn sharedClaimsInput, today string, yieldStats *memsrc.StandingYieldStats) *yieldedRecallProbe {
	out := &yieldedRecallProbe{
		MissedIDs: []string{},
	}
	if st == nil || yieldStats == nil || len(yieldStats.YieldedIDsByTier) == 0 {
		return out
	}

	idx := recall.NewIndex(st)
	seen := map[string]bool{}
	tiers := []string{
		memsrc.YieldTierPrimarilyElsewhere,
		memsrc.YieldTierNoEvidenceHere,
	}
	for _, tierKey := range tiers {
		ids := yieldStats.YieldedIDsByTier[tierKey]
		for _, rawID := range ids {
			id := strings.TrimSpace(rawID)
			if id == "" || seen[id] {
				continue
			}
			seen[id] = true
			out.Probed++

			targetIDs, backing := resolveYieldedProbeBacking(st, id, src)
			matched := false
			if tierKey == memsrc.YieldTierPrimarilyElsewhere {
				places := extractYieldedLimitedPlaces(id, backing, src, claimsIn)
				for _, place := range places {
					res := recall.SearchWithIndex(idx, recall.Query{
						Text:  place,
						Limit: recall.MostLimit,
						Today: today,
					})
					if recallResultHitsAny(res, targetIDs) {
						matched = true
						break
					}
				}
				if !matched {
					cue := probeYieldedTopicCue(id, backing, src)
					if cue != "" {
						if len(places) == 0 {
							res := recall.SearchWithIndex(idx, recall.Query{
								Text:  cue,
								Limit: recall.MostLimit,
								Today: today,
							})
							matched = recallResultHitsAny(res, targetIDs)
						} else {
							for _, place := range places {
								combined := strings.TrimSpace(place + " " + cue)
								if combined == "" || combined == place {
									continue
								}
								res := recall.SearchWithIndex(idx, recall.Query{
									Text:  combined,
									Limit: recall.MostLimit,
									Today: today,
								})
								if recallResultHitsAny(res, targetIDs) {
									matched = true
									break
								}
							}
						}
					}
				}
			} else {
				cue := probeYieldedTopicCue(id, backing, src)
				if cue == "" {
					cue = id
				}
				res := recall.SearchWithIndex(idx, recall.Query{
					Text:  cue,
					Limit: recall.MostLimit,
					Today: today,
				})
				matched = recallResultHitsAny(res, targetIDs)
			}
			if matched {
				out.Hit++
			} else {
				out.MissedIDs = append(out.MissedIDs, id)
				if out.MissedByReason == nil {
					out.MissedByReason = map[string]int{}
				}
				out.MissedByReason[classifyYieldedProbeMissReason(st, backing, today)]++
			}
		}
	}
	sort.Strings(out.MissedIDs)
	if len(out.MissedByReason) == 0 {
		out.MissedByReason = nil
	}
	return out
}

// probeMissReasonForRecallGate maps the shared recall admission gates to the
// strictly text-free audit reason enum.
func probeMissReasonForRecallGate(gate recall.EntryGateReason) string {
	switch gate {
	case recall.EntryGateCategory:
		return probeMissCategoryGated
	case recall.EntryGateStatus:
		return probeMissStatusNotEligible
	case recall.EntryGatePrivatePeople:
		return probeMissPrivatePeople
	case recall.EntryGateWorkOnlyLife:
		return probeMissWorkOnlyLife
	case recall.EntryGateWeakRelation, recall.EntryGateGenericPeopleNoise:
		return probeMissRecallFiltered
	case recall.EntryGateEphemeralExpired:
		return probeMissEphemeralExpired
	default:
		return ""
	}
}

// classifyYieldedProbeMissReason returns a strictly text-free enum reason
// explaining why a yielded candidate was not hit by the offline recall probe.
func classifyYieldedProbeMissReason(st *store.State, backing []*entry.Entry, today string) string {
	if len(backing) == 0 {
		return probeMissNoLiveBacking
	}
	firstGateReason := ""
	hasEligible := false
	for _, e := range backing {
		gate := recall.CheckEntryGate(st, e, recall.Query{Today: today}, today)
		if gate == recall.EntryGateNotLive {
			continue
		}
		if gate == recall.EntryGateAllowed {
			hasEligible = true
			break
		}
		if reason := probeMissReasonForRecallGate(gate); reason != "" && firstGateReason == "" {
			firstGateReason = reason
		}
	}
	if hasEligible {
		return probeMissNotRankedInTopK
	}
	if firstGateReason != "" {
		return firstGateReason
	}
	return probeMissNoLiveBacking
}

func lookupOverviewPattern(ov *overview.State, id string) *overview.Pattern {
	if ov == nil {
		return nil
	}
	if p := ov.Patterns[id]; p != nil {
		return p
	}
	if baseID, _, ok := parseOverviewCarrierID(id); ok && baseID != id {
		return ov.Patterns[baseID]
	}
	return nil
}

func resolveYieldedProbeBacking(st *store.State, id string, src offlineExitSources) (map[string]bool, []*entry.Entry) {
	targetIDs := map[string]bool{}
	var backing []*entry.Entry
	if st == nil {
		return targetIDs, backing
	}
	lookup := func(eid string) *entry.Entry {
		return st.Entries[strings.TrimSpace(eid)]
	}
	addResolved := func(e *entry.Entry) {
		if e == nil {
			return
		}
		resolved, ok := settle.ResolveEntryMergeChain(e, lookup)
		if !ok || resolved == nil || !resolved.Live() {
			return
		}
		rid := strings.TrimSpace(resolved.ID)
		if rid == "" || targetIDs[rid] {
			return
		}
		targetIDs[rid] = true
		backing = append(backing, resolved)
	}
	if e := st.Entries[id]; e != nil {
		addResolved(e)
		return targetIDs, backing
	}
	seen := map[string]bool{}
	for _, bid := range independentLineEntries(id, src) {
		bid = strings.TrimSpace(bid)
		if bid == "" || seen[bid] {
			continue
		}
		seen[bid] = true
		addResolved(st.Entries[bid])
	}
	return targetIDs, backing
}

func recallResultHitsAny(res recall.Result, targetIDs map[string]bool) bool {
	if len(targetIDs) == 0 {
		return false
	}
	for _, h := range res.Hits {
		if targetIDs[h.ID] {
			return true
		}
	}
	for _, ec := range res.Entities {
		for _, h := range ec.Rules {
			if targetIDs[h.ID] {
				return true
			}
		}
	}
	return false
}

func extractYieldedLimitedPlaces(id string, backing []*entry.Entry, src offlineExitSources, claimsIn sharedClaimsInput) []string {
	var places []string
	seen := map[string]bool{}
	mainNames := settle.NormalizeMainSpaceNames(claimsIn.Base.MainSpaceNames)
	isMainSpace := func(sp string) bool {
		sp = strings.ToLower(strings.TrimSpace(sp))
		if sp == "" || sp == "main" {
			return true
		}
		for _, m := range mainNames {
			if strings.EqualFold(strings.TrimSpace(m), sp) {
				return true
			}
		}
		return false
	}
	add := func(s string) {
		s = strings.TrimSpace(s)
		if s == "" {
			return
		}
		k := strings.ToLower(s)
		if seen[k] {
			return
		}
		seen[k] = true
		places = append(places, s)
	}

	if len(backing) > 0 {
		rr := exitline.ReadingFromEntriesResolved(claimsIn.Source, id, backing, claimsIn.Base)
		for _, gr := range rr.Reading.Groups {
			for _, lp := range gr.App.Place.LimitedTo {
				if p := strings.TrimSpace(lp.Project); p != "" {
					add(p)
				}
				if sp := strings.TrimSpace(lp.Space); sp != "" && !isMainSpace(sp) {
					add(sp)
				}
				if strings.TrimSpace(lp.Project) == "" && strings.TrimSpace(lp.Space) == "" {
					if tk := strings.TrimSpace(lp.Task); tk != "" {
						add(tk)
					}
				}
			}
		}
		for _, e := range backing {
			for _, sc := range e.Scopes {
				if strings.EqualFold(sc.Kind, entry.ScopeGlobal) {
					continue
				}
				if name := strings.TrimSpace(sc.Name); name != "" && !isMainSpace(name) {
					add(name)
				}
			}
		}
	}
	if src.Ledger != nil {
		if r := src.Ledger.Rules[id]; r != nil {
			sc := strings.TrimSpace(r.Scope)
			if sc != "" && !strings.EqualFold(sc, "global") {
				for _, pfx := range []string{"project:", "space:", "workspace:"} {
					if _, ok := strings.CutPrefix(strings.ToLower(sc), pfx); ok {
						sc = strings.TrimSpace(sc[len(pfx):])
						break
					}
				}
				if sc != "" && !isMainSpace(sc) {
					add(sc)
				}
			}
		}
	}
	return places
}

func probeYieldedTopicCue(id string, backing []*entry.Entry, src offlineExitSources) string {
	var raw string
	if len(backing) > 0 && backing[0] != nil {
		raw = recall.Line(backing[0])
		if strings.TrimSpace(raw) == "" {
			raw = backing[0].Shown()
		}
	}
	if strings.TrimSpace(raw) == "" && src.Ledger != nil {
		if r := src.Ledger.Rules[id]; r != nil {
			raw = r.Text
		}
	}
	if strings.TrimSpace(raw) == "" {
		if p := lookupOverviewPattern(src.Overview, id); p != nil {
			raw = p.Text
		}
	}
	if strings.TrimSpace(raw) == "" && src.Portrait != nil {
		for _, sec := range src.Portrait.Sections {
			for _, cl := range sec.Claims {
				if strings.TrimSpace(cl.ID) == id {
					raw = cl.Text
					break
				}
			}
		}
	}
	raw = strings.Join(strings.Fields(strings.TrimSpace(raw)), " ")
	runes := []rune(raw)
	if len(runes) > 64 {
		raw = strings.TrimSpace(string(runes[:64]))
	}
	return raw
}

// exitAuditFilesWithClaims are the exit files a compile would write now
// (Preview: nothing is written and no model is called), each with the session
// it serves: the assistant's instructions and context in the main conversation,
// a project's block in that project, the skills at no known place.
func exitAuditFilesWithClaims(st *store.State, today, lang string, claimsIn sharedClaimsInput) ([]exitaudit.Exit, []exitaudit.Skipped, error) {
	var projects []entry.KBProject
	if st.Exits != nil {
		projects = st.Exits.Projects
	}
	at, err := time.ParseInLocation("2006-01-02", today, time.Local)
	if err != nil {
		return nil, nil, fmt.Errorf("-today %q: %w", today, err)
	}
	at = at.Add(12 * time.Hour)
	files, err := exits.Preview(context.Background(), st, exits.Options{
		Lang:         lang,
		Loc:          time.Local,
		Now:          func() time.Time { return at },
		Projects:     projects,
		ClaimsSource: claimsIn.Source,
		ClaimsBase:   claimsIn.Base,
	})
	if errors.Is(err, exits.ErrPreviewPending) {
		return nil, []exitaudit.Skipped{{Name: "exit_files", Why: err.Error()}}, nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("preview exit files: %w", err)
	}
	out := make([]exitaudit.Exit, 0, len(files))
	for _, f := range files {
		x := exitaudit.Exit{Name: f.Path, QuoteList: f.Path == exits.NeverQuotePath}
		switch {
		case f.Exit == "D":
			slug := strings.TrimSuffix(path.Base(f.Path), ".md")
			x.Facts = settle.SessionFacts{Place: settle.Place{System: settle.SystemPersona, Project: slug}, Now: today}
			x.Room = exits.ProjectMax
		case f.Exit == "B":
			x.Facts = settle.SessionFacts{Place: settle.Place{System: settle.SystemPersona}, Now: today}
		default:
			x.Facts = settle.SessionFacts{Place: settle.Place{System: settle.SystemPersona}, MainConversation: true, Actor: settle.ActorMain, Now: today}
			if f.Path == exits.InstructionsPath {
				x.Room = exits.InstructionsMax
			}
		}
		for _, l := range f.Lines {
			xl := exitaudit.Line{ID: l.ID, Text: l.Text}
			if l.ID != "" {
				xl.Entries = []string{l.ID}
			}
			x.Lines = append(x.Lines, xl)
		}
		out = append(out, x)
	}
	return out, nil, nil
}

// exitAuditEntries are the live entries the audit may read: every hot entry,
// plus the cold entries the lines and the log name, and the cold members of
// the class and abstract entries among them (two levels, as they are read).
func exitAuditEntries(st *store.State, cands []memsrc.Candidate, files []exitaudit.Exit, log []settle.ApplicabilityLogEvent) map[string]*entry.Entry {
	return exitAuditEntriesWithLookup(st, cands, files, log, nil)
}

func exitAuditEntriesWithLookup(st *store.State, cands []memsrc.Candidate, files []exitaudit.Exit, log []settle.ApplicabilityLogEvent, lookup func(string) *entry.Entry) map[string]*entry.Entry {
	if st == nil {
		return map[string]*entry.Entry{}
	}
	if !st.HasColdStore() {
		if st.Entries == nil {
			return map[string]*entry.Entry{}
		}
		return st.Entries
	}
	out := make(map[string]*entry.Entry, len(st.Entries))
	for id, e := range st.Entries {
		if e != nil {
			out[id] = e
		}
	}
	want := func(id string) {
		id = strings.TrimSpace(id)
		if id == "" || out[id] != nil {
			return
		}
		var e *entry.Entry
		if lookup != nil {
			e = lookup(id)
		} else {
			e = st.ColdEntryByID(id)
		}
		if e != nil {
			out[id] = e
		}
	}
	for _, c := range cands {
		want(c.ID)
		for _, id := range c.EvidenceIDs {
			want(id)
		}
		for _, id := range c.CoveredIDs {
			want(id)
		}
	}
	for _, x := range files {
		for _, l := range x.Lines {
			want(l.ID)
		}
	}
	for _, ev := range log {
		want(ev.Group)
	}
	for level := 0; level < 2; level++ {
		var members []string
		for _, e := range out {
			if e.Grain == entry.Class || e.Grain == entry.Abstract {
				members = append(members, e.Members...)
			}
		}
		for _, id := range members {
			want(id)
		}
	}
	return out
}

// exitAuditKnownProjects are the knowledge-base projects' ids, names and
// aliases: the project names an entry's scope may resolve to, delegated to the
// single shared stateKnownProjects projection used by live production paths too.
func exitAuditKnownProjects(st *store.State) []string {
	return stateKnownProjects(st)
}

// exitAuditLinesWithSources derives each line's contract-side Entries
// independently from the overview/ledger/portrait state sidecars (without
// flattening class members) and records what the exit itself carried in
// ExitEntries so members_contract_mismatch genuinely tests exit vs contract.
func exitAuditLinesWithSources(cands []memsrc.Candidate, entries map[string]*entry.Entry, src offlineExitSources) []exitaudit.Line {
	lines := make([]exitaudit.Line, 0, len(cands))
	for _, c := range cands {
		id := strings.TrimSpace(c.ID)
		l := exitaudit.Line{ID: c.ID, Text: c.Text}
		if entries[id] != nil {
			l.Entries = []string{id}
		} else {
			ind := independentLineEntries(id, src)
			if len(ind) > 0 {
				l.Entries = ind
			} else if len(c.ReadingIDs) > 0 {
				l.Entries = append([]string{}, c.ReadingIDs...)
			} else {
				l.Entries = append(append([]string{}, c.EvidenceIDs...), c.CoveredIDs...)
			}
			if len(c.ReadingIDs) > 0 {
				l.ExitEntries = append([]string{}, c.ReadingIDs...)
			} else {
				l.ExitEntries = append(append([]string{}, c.EvidenceIDs...), c.CoveredIDs...)
			}
		}
		lines = append(lines, l)
	}
	return lines
}

func independentLineEntries(id string, src offlineExitSources) []string {
	if p := lookupOverviewPattern(src.Overview, id); p != nil {
		out := make([]string, 0, len(p.EvidenceIDs)+len(p.CoveredIDs))
		seen := map[string]bool{}
		for _, list := range [][]string{p.EvidenceIDs, p.CoveredIDs} {
			for _, eid := range list {
				eid = strings.TrimSpace(eid)
				if eid == "" || seen[eid] {
					continue
				}
				seen[eid] = true
				out = append(out, eid)
			}
		}
		if len(out) > 0 {
			return out
		}
	}
	if src.Ledger != nil {
		if r := src.Ledger.Rules[id]; r != nil {
			if base := r.BaseEvidenceIDs(); len(base) > 0 {
				return base
			}
		}
	}
	if src.Portrait != nil {
		for _, sec := range src.Portrait.Sections {
			for _, cl := range sec.Claims {
				if strings.TrimSpace(cl.ID) == id && len(cl.EvidenceIDs) > 0 {
					return append([]string{}, cl.EvidenceIDs...)
				}
			}
		}
	}
	return nil
}

// loadExitAuditLineStats reads the line formatter's counts. A bare null,
// unknown fields, negative counts and trailing data are refused.
func loadExitAuditLineStats(path string) (*exitline.AuditStats, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read line stats: %w", err)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var p *exitline.AuditStats
	if err := dec.Decode(&p); err != nil {
		return nil, fmt.Errorf("decode line stats: %w", err)
	}
	if err := applicabilityDecodeEnd(dec); err != nil {
		return nil, fmt.Errorf("decode line stats: %w", err)
	}
	if p == nil {
		return nil, fmt.Errorf("decode line stats: null")
	}
	for name, n := range map[string]int{
		"Total": p.Total, "Emitted": p.Emitted, "OverBudgetDropped": p.OverBudgetDropped, "Hidden": p.Hidden,
		"EmptyDropped": p.EmptyDropped, "TailTrimmed": p.TailTrimmed, "TailDropped": p.TailDropped,
		"MergedGroups": p.MergedGroups, "MergedItems": p.MergedItems, "FallbackCount": p.FallbackCount,
	} {
		if n < 0 {
			return nil, fmt.Errorf("decode line stats: %s is negative (%d)", name, n)
		}
	}
	return p, nil
}

// exitAuditCarrierGroups builds the active ledger and overview carrier group
// backing map for exitaudit log-group and regression checks by delegating to
// the shared collectActiveCarrierGroups predicate used by applicability-import.
func exitAuditCarrierGroups(st *store.State, src offlineExitSources, unifiedLine ...bool) map[string][]string {
	unified := len(unifiedLine) > 0 && unifiedLine[0]
	return collectActiveCarrierGroups(st, overview.ExitStateFor(st, unified), src)
}

// exitAuditLoadCarrierColdEntries pulls cold backing entries (and up to two
// member levels starting only from entries newly loaded by this function) for
// carrier groups referenced by the correction log so exitaudit treats
// cold-backed carriers the same as hot-backed ones without expanding unrelated
// entries beyond exitAuditEntries' own depth bound.
func exitAuditLoadCarrierColdEntries(st *store.State, entries map[string]*entry.Entry, carrierGroups map[string][]string, log []settle.ApplicabilityLogEvent) {
	exitAuditLoadCarrierColdEntriesWithTransitions(st, entries, carrierGroups, nil, log)
}

func exitAuditLoadCarrierColdEntriesWithTransitions(st *store.State, entries map[string]*entry.Entry, carrierGroups map[string][]string, transitions map[string]exitaudit.CarrierTransition, log []settle.ApplicabilityLogEvent) {
	exitAuditLoadCarrierColdEntriesWithLookup(st, entries, carrierGroups, transitions, log, nil)
}

func exitAuditLoadCarrierColdEntriesWithLookup(st *store.State, entries map[string]*entry.Entry, carrierGroups map[string][]string, transitions map[string]exitaudit.CarrierTransition, log []settle.ApplicabilityLogEvent, lookup func(string) *entry.Entry) {
	if st == nil || !st.HasColdStore() || entries == nil || len(log) == 0 {
		return
	}
	if len(carrierGroups) == 0 && len(transitions) == 0 {
		return
	}
	loadCold := func(id string) *entry.Entry {
		id = strings.TrimSpace(id)
		if id == "" || entries[id] != nil {
			return nil
		}
		var e *entry.Entry
		if lookup != nil {
			e = lookup(id)
		} else {
			e = st.ColdEntryByID(id)
		}
		if e != nil {
			entries[id] = e
		}
		return e
	}
	var frontier []*entry.Entry
	loadGroup := func(g string) {
		for _, eid := range carrierGroups[g] {
			if e := loadCold(eid); e != nil {
				frontier = append(frontier, e)
			}
		}
	}
	for _, ev := range log {
		g := strings.TrimSpace(ev.Group)
		loadGroup(g)
		if tr, ok := transitions[g]; ok && tr.Successor != "" {
			if e := loadCold(tr.Successor); e != nil {
				frontier = append(frontier, e)
			}
			loadGroup(tr.Successor)
		}
	}
	for level := 0; level < 2 && len(frontier) > 0; level++ {
		var next []*entry.Entry
		for _, e := range frontier {
			if e.Grain != entry.Class && e.Grain != entry.Abstract {
				continue
			}
			for _, mid := range e.Members {
				if m := loadCold(mid); m != nil {
					next = append(next, m)
				}
			}
		}
		frontier = next
	}
}
