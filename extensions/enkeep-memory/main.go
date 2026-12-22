// enkeep-memory: the user's memory, and the Persona knowledge base curated daily and weekly, in the manner of a
// provenance-checked pipeline.
// Every source goes through one triage; admitted material is digested into facts, practices and knowledge with
// citations a program checks; a typed entity graph is built alongside; changes to the knowledge base are proposals
// that a person (or, once proven, the curator itself) applies, each one logged and undoable.
//
//	enkeep-memory serve                       the extension program (the hub starts it)
//	enkeep-memory dryrun -fixture DIR -from YYYY-MM-DD -to YYYY-MM-DD [-week] [-out DIR] [-state DIR]
//	                                       run the pipeline over a synthetic knowledge base with the stub model;
//	                                       nothing is written anywhere but -out and -state
//	enkeep-memory clean-sources -state DIR -kb DIR [-dry] [-keep 3] [-reject-others]
//	                                       drop from an existing state what does not rest on the user's own words
//	                                       (backs state.json up first); with the extension stopped;
//	                                       -reject-others also marks what rests only on other people's words rejected
//	enkeep-memory migrate -state DIR       move the old judgement layer (judgements, patterns, traits, rules) into
//	                                       entries, with the extension stopped (backs state.json up first; idempotent)
//	enkeep-memory offline -kb DIR [-conversations DIR] -from YYYY-MM-DD [-to YYYY-MM-DD] -state DIR -out DIR [-week]
//	                                       rerun the curation on a read-only copy of a knowledge base with a real
//	                                       model through a local command line, for evaluation (README)
//	enkeep-memory accept -state DIR -out DIR [-day YYYY-MM-DD] [-kb DIR] [-judge pi|none] [-model M] [-save]
//	                                       the acceptance readings and samples of one state: R1…R8,
//	                                       R4.<type>, F1, U1…U8, the empty-talk and abstract checks, the F1 and
//	                                       speaker samples, pre-judged by a non-Anthropic model
//	enkeep-memory smoke -agents-dir DIR -from D -to D -state DIR -out DIR
//	                                       the regression smoke: questions drawn by position from the user's
//	                                       answered cards, predicted without and with the curated results
//	enkeep-memory compact-events -state DIR [-dry] [-keep-orphan-runs=false]
//	                                       losslessly convert legacy v1 events to v2, separate orphan weekly runs,
//	                                       and archive events by month/16 MiB gzip segments with backup & verification
//	enkeep-memory compact-state -state DIR [-dry]
//	                                       apply hot/cold tiering to state.json (done-index.jsonl + archive/*) with
//	                                       pre-compaction backup and Live Entries SHA-256 verification
//	enkeep-memory rulebook-import -rulebook SLUG -input FILE [-dry | -apply] [-render-out PATH]
//	                                       idempotently validate, preview, or import rules into a hub-managed rulebook
//	enkeep-memory migrate-v06 -state DIR [-dry [-out-dir DIR] | -apply | -rollback] [-promote shadow|active]
//	                                       idempotent v0.6 migration with a shadow promotion manifest, and the
//	                                       lossless rollback to 0.5.4 semantics (migrate_v06.go)
//	enkeep-memory migrate-v07 -state DIR [-dry | -apply] [-report FILE] [-resident-bytes 4096,16384]
//	                                       deterministic v0.7 overview single-source migration with the shadow
//	                                       standing diff and the invariant checks (migrate_v07.go)
//	enkeep-memory history-status -state DIR [-config FILE]
//	                                       structured History Lane queue/done/archive counts and config summary
//	enkeep-memory history-purge -state DIR [-dry-run]
//	                                       one-click rollback of era=history pilot entries (raw archives/done kept)
//	enkeep-memory history-replay -state DIR -month YYYY-MM [-dry-run] [-as-of YYYY-MM-DD]
//	                                       zero-model re-settlement of one archived month
//	enkeep-memory stance-backfill -state DIR (-units FILE | -kb DIR) [-days 30] [-refs R1,R2] [-dry-run]
//	                                       rate-limited, memory-guarded, non-GPT backfill of stances-state.json
//	enkeep-memory stance-status -state DIR [-config FILE]
//	                                       structured content-free summary of stances-state.json and stance_layer mode
//	enkeep-memory stance-audit -state DIR [-strict=true]
//	                                       verify anti-mixing, speaker verifiability, and supersedes invariants
//	enkeep-memory state-digest -state DIR -day YYYY-MM-DD -exec-day YYYY-MM-DD [-runs-since YYYY-MM-DD] -out FILE
//	                                       stream a content-free verification digest from read-only state files
//	                                       (128 MiB / GOGC=50 soft limit unless ENKEEP_MEMORY_LIMIT_MIB is set;
//	                                        element buffer bounded, total digest memory scales with entries + corrections)
//	enkeep-memory state-digest-diff -before FILE -after FILE
//	                                       compare two state-digest files and check zero-regression invariants
//	                                       (loads both digest files into memory; same soft limit and env override)
//	enkeep-memory session-backfill -state DIR [-dry-run] [-observations FILE] [-recompute-provenance=true] [-json]
//	                                       idempotent SeenSessions classification backfill and provenance-cache recompute
//	                                       (content-free output; never modifies Entry.Evidence)
//	enkeep-memory backfill-cold-claims -state DIR [-dry-run | -check] [-force] [-json]
//	                                       idempotent backfill of MemberSummary.ColdClaims on hot containers without
//	                                       altering cold-tier partitioning (atomic state.json write only on change)
//	enkeep-memory hard-violation-shadow -state DIR [-as-of YYYY-MM-DD] [-promote shadow|active] [-json=true]
//	                                       read-only, content-free in-memory recomputation of hot-tier ledger violations
//	                                       under correction-only semantics and core15 seat diffing (zero disk writes)
//	enkeep-memory backfill-rule-meta -state DIR [-apply | -dry-run] [-batch-size 25] [-limit N] [-effort minimal]
//	                                       [-cache FILE] [-model M] [-json]
//	                                       one-off content-hash-checkpointed backfill of ledger situation/scenario tags
//	                                       and vague compact wording plus stable unmapped workflow/judgement entry metadata;
//	                                       preview by default, user-edited wording is never overwritten
//	enkeep-memory daily-status -state DIR [-json]
//	                                       read-only cutover probe over the daily checkpoints: stage, units done,
//	                                       safe_to_cutover and estimated_drain_ms (no lock, no state read)
package main

import (
	_ "embed"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memguard"
	"github.com/nwverse/persona/sdk/go/ext"
)

//go:embed persona-extension.json
var authorManifest []byte

var manifest = packagedManifest(authorManifest)

// packagedManifest is the runtime manifest: without the source-only catalog metadata strict older hubs refuse.
func packagedManifest(raw []byte) []byte {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		panic(err)
	}
	delete(fields, "icon")
	delete(fields, "tags")
	delete(fields, "replaces")
	data, err := json.Marshal(fields)
	if err != nil {
		panic(err)
	}
	return data
}

// isServeArgs reports whether CLI arguments (os.Args[1:]) invoke daemon/serve or manifest mode
// rather than an offline batch CLI subcommand.
func isServeArgs(args []string) bool {
	if len(args) == 0 {
		return true
	}
	switch args[0] {
	case "serve", "manifest":
		return true
	default:
		return false
	}
}

// memguardConfigForArgs selects the 320 MiB daemon guardrail for serve/manifest mode and the
// min(1536 MiB, 50% hostRAM) / GOGC=100 tier for offline batch CLI subcommands (hardeval, migrate-*, replay, etc.).
// ENKEEP_MEMORY_LIMIT_MIB continues to override both tiers inside memguard.Apply.
func memguardConfigForArgs(args []string, logf func(format string, args ...any)) memguard.Config {
	if isServeArgs(args) {
		return memguard.Config{Logf: logf}
	}
	if len(args) > 0 && (args[0] == "state-digest" || args[0] == "state-digest-diff") {
		return memguard.Config{
			LimitMiB: memguard.MinLimitMiB,
			GOGC:     memguard.DefaultGOGC,
			Logf:     logf,
		}
	}
	return memguard.OfflineConfig(logf)
}

func main() {
	memguard.Apply(memguardConfigForArgs(os.Args[1:], func(f string, args ...any) {
		log.Printf("enkeep-memory: "+f, args...)
	}))
	if len(os.Args) > 1 { // an offline command: the environment's ops terms (migrate-v04/v05 add the state's own file)
		installOpsTerms("")
	}
	if len(os.Args) > 1 && os.Args[1] == "compact-events" {
		if err := compactEventsCmd(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, "enkeep-memory compact-events:", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "compact-state" {
		if err := compactStateCmd(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, "enkeep-memory compact-state:", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "daily-status" {
		if err := dailyStatusCmd(os.Args[2:], os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, "enkeep-memory daily-status:", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "state-rehydrate" {
		if err := stateRehydrateCmd(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, "enkeep-memory state-rehydrate:", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "tier-cold" {
		if err := tierColdCmd(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, "enkeep-memory tier-cold:", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "rulebook-import" {
		if err := rulebookImportCmd(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, "enkeep-memory rulebook-import:", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "applicability-import" {
		if err := applicabilityImportCmd(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, "enkeep-memory applicability-import:", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "applicability-strip-import" {
		if err := applicabilityStripCmd(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, "enkeep-memory applicability-strip-import:", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "exit-audit" {
		if err := exitAuditCmd(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, "enkeep-memory exit-audit:", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "state-digest" {
		if err := stateDigestCmd(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, "enkeep-memory state-digest:", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "state-digest-diff" {
		if err := stateDigestDiffCmd(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, "enkeep-memory state-digest-diff:", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "session-backfill" {
		if err := sessionBackfillCmd(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, "enkeep-memory session-backfill:", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "backfill-cold-claims" {
		if err := backfillColdClaimsCmd(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, "enkeep-memory backfill-cold-claims:", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "backfill-rule-meta" {
		if err := ruleBackfillCmd(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, "enkeep-memory backfill-rule-meta:", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "hard-violation-shadow" {
		if err := hardViolationShadowCmd(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, "enkeep-memory hard-violation-shadow:", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "portrait-refresh" {
		if err := portraitRefreshCmd(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, "enkeep-memory portrait-refresh:", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "page" {
		if err := pageCmd(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, "enkeep-memory page:", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "hardeval" {
		if err := hardevalCmd(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, "enkeep-memory hardeval:", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "memprof" {
		if err := memprofCmd(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, "enkeep-memory memprof:", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "audit-secrets" {
		if err := auditSecretsCmd(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, "enkeep-memory audit-secrets:", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "dryrun" {
		if err := dryrun(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, "enkeep-memory dryrun:", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "offline" {
		if err := offline(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, "enkeep-memory offline:", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "review" {
		if err := review(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, "enkeep-memory review:", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "accept" {
		if err := acceptCmd(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, "enkeep-memory accept:", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && (os.Args[1] == "exits" || os.Args[1] == "recall" || os.Args[1] == "review-bundle" || os.Args[1] == "exit-gate") {
		cmd := map[string]func([]string) error{
			"exits":         exitsCmd,
			"recall":        recallCmd,
			"review-bundle": reviewBundleCmd,
			"exit-gate":     exitGateCmd,
		}[os.Args[1]]
		if err := cmd(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, "enkeep-memory "+os.Args[1]+":", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && (os.Args[1] == "stance-backfill" || os.Args[1] == "stance-status" || os.Args[1] == "stance-audit") {
		cmd := map[string]func([]string) error{
			"stance-backfill": stanceBackfillCmd,
			"stance-status":   stanceStatusCmd,
			"stance-audit":    stanceAuditCmd,
		}[os.Args[1]]
		if err := cmd(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, "enkeep-memory "+os.Args[1]+":", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && (os.Args[1] == "stancev2-status" || os.Args[1] == "stancev2-audit" || os.Args[1] == "stancev2-tension-brief" || os.Args[1] == "stancev2-report") {
		cmd := map[string]func([]string) error{
			"stancev2-status":        stanceV2StatusCmd,
			"stancev2-audit":         stanceV2AuditCmd,
			"stancev2-tension-brief": stanceV2TensionBriefCmd,
			"stancev2-report":        stanceV2ReportCmd,
		}[os.Args[1]]
		if err := cmd(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, "enkeep-memory "+os.Args[1]+":", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && (os.Args[1] == "history-status" || os.Args[1] == "history-purge" || os.Args[1] == "history-replay") {
		cmd := map[string]func([]string) error{
			"history-status": historyStatusCmd,
			"history-purge":  historyPurgeCmd,
			"history-replay": historyReplayCmd,
		}[os.Args[1]]
		if err := cmd(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, "enkeep-memory "+os.Args[1]+":", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "smoke" {
		if err := smokeCmd(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, "enkeep-memory smoke:", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "clean-sources" {
		if err := cleanSources(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, "enkeep-memory clean-sources:", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "migrate" {
		if err := migrate(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, "enkeep-memory migrate:", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "migrate-v04" {
		if err := migrateV04Cmd(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, "enkeep-memory migrate-v04:", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "migrate-v05" {
		if err := migrateV05Cmd(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, "enkeep-memory migrate-v05:", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "migrate-v06" {
		if err := migrateV06Cmd(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, "enkeep-memory migrate-v06:", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "migrate-v07" {
		if err := migrateV07Cmd(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, "enkeep-memory migrate-v07:", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && (os.Args[1] == "hard-restore" || os.Args[1] == "hard-review") {
		cmd := map[string]func([]string) error{"hard-restore": hardRestoreCmd, "hard-review": hardReviewCmd}[os.Args[1]]
		if err := cmd(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, "enkeep-memory "+os.Args[1]+":", err)
			os.Exit(1)
		}
		return
	}
	a := newApp()
	if len(os.Args) > 1 && os.Args[1] == "serve" {
		fs := flag.NewFlagSet("serve", flag.ContinueOnError)
		asOf := fs.String("as-of", "", "explicit as-of evaluation day (YYYY-MM-DD); empty uses yesterday in local timezone")
		if err := fs.Parse(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, "enkeep-memory serve:", err)
			os.Exit(2)
		}
		if d := strings.TrimSpace(*asOf); d != "" {
			if _, err := time.Parse("2006-01-02", d); err != nil {
				fmt.Fprintf(os.Stderr, "enkeep-memory serve: invalid -as-of %q (want YYYY-MM-DD): %v\n", d, err)
				os.Exit(2)
			}
			a.asOfDay = d
			a.readOnly = true
		}
	}
	// Keep SIGINT/SIGTERM registered past ext.Main's own signal cleanup so a signal
	// arriving while a.Close() drains within its total deadline does not terminate
	// mid-flush; release masking immediately once a.Close() returns.
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	ext.Main(program(a))
	a.Close()
	signal.Stop(sigCh)
}

func program(a *app) ext.Program {
	var m struct{ ID, Version string }
	_ = json.Unmarshal(manifest, &m)
	return ext.Program{
		ID: m.ID, Version: m.Version, Manifest: manifest,
		Init:       a.init,
		Drain:      a.handleDrain,
		Namespaces: map[string]ext.Handler{"event": a.event, "connector": a.connector, "memory": a.memory},
		UI: map[string]ext.Page{
			"enkeep-memory":        {Render: a.home, Action: a.homeAction},
			"enkeep-memory-today":  {Render: a.today},
			"enkeep-memory-health": {Render: a.health, Action: a.healthAction},
		},
	}
}
