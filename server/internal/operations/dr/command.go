package dr

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/clitext"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/operations/backup"
)

const Usage = `  personad dr keygen --output <file> [--force] [--json]
                           generate a mode-0600 32-byte DR backup encryption key and print its fingerprint
  personad dr backup --output <file> (--key-file <file> | --passphrase-env <VAR>) [options]
                           take an online encrypted PSDR0001 backup using PostgreSQL exported snapshots
  personad dr verify --archive <file> (--key-file <file> | --passphrase-env <VAR>) [--record-drill] [options]
                           decrypt and restore an archive into isolated temporary databases and verify watermarks
  personad dr promote --archive <file> (--key-file <file> | --passphrase-env <VAR>) [options]
                           restore an encrypted DR archive, bump epochs/terms, and activate quarantine safe mode
  personad dr uncertain list [--state <state>] [--promote-ref <ref>] [--limit N] [--json] [database options]
                           list uncertain side effects quarantined by DR promotion
  personad dr uncertain resolve --seq <N> --state confirmed_sent|discarded|reconciled [--note <text>] [options]
                           resolve one quarantined uncertain side effect after verification
  personad dr unquarantine --confirm [--force-unresolved] [--force-self-fenced] [options]
                           lift DR quarantine safe mode and notify the running hub to hot-resume
  personad dr status [--limit N] [--json] [database options]
                           read-only DR quarantine state, unresolved uncertain side effects, and recent DR events`

// Run executes `personad dr <keygen|backup|verify|promote|uncertain|unquarantine|status> ...`.
func Run(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		return clitext.UsageError("usage:\n" + Usage)
	}
	if a := args[0]; a == "-h" || a == "--help" || a == "-help" || a == "help" {
		if len(args) > 1 {
			return clitext.UsageError("usage:\n" + Usage)
		}
		fmt.Fprintln(stdout, "usage:\n"+Usage)
		return nil
	}
	switch args[0] {
	case "keygen":
		return runKeygen(args[1:], stdout, stderr)
	case "backup":
		return runBackup(ctx, args[1:], stdout, stderr)
	case "verify":
		return runVerify(ctx, args[1:], stdout, stderr)
	case "promote":
		return runPromote(ctx, args[1:], stdout, stderr)
	case "uncertain":
		return runUncertain(ctx, args[1:], stdout, stderr)
	case "unquarantine":
		return runUnquarantine(ctx, args[1:], stdout, stderr)
	case "status":
		return runStatus(ctx, args[1:], stdout, stderr)
	default:
		return clitext.UsageError(fmt.Sprintf("unknown dr command %q\nusage:\n%s", args[0], Usage))
	}
}

func bindTargetFlags(fs *flag.FlagSet, opts *targetOpts) {
	fs.StringVar(&opts.home, "home", identity.HomeDir(), "Persona runtime directory")
	fs.StringVar(&opts.databaseURL, "database-url", "", "override the hub database URL (never printed)")
	fs.StringVar(&opts.managerDatabaseURL, "manager-database-url", "", "override the built-in manager database URL (never printed)")
	fs.StringVar(&opts.hubContainer, "hub-docker-container", "", "Docker container supplying hub pg_dump/pg_restore")
	fs.StringVar(&opts.managerContainer, "manager-docker-container", "", "Docker container supplying manager pg_dump/pg_restore")
}

func finalizeTargetFlags(fs *flag.FlagSet, opts *targetOpts) {
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "home" {
			opts.homeExplicit = true
		}
	})
}

func runKeygen(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("personad dr keygen", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var output string
	var force, asJSON bool
	fs.StringVar(&output, "output", "", "destination path for the new 32-byte mode-0600 DR key file")
	fs.BoolVar(&force, "force", false, "overwrite an existing key file atomically")
	fs.BoolVar(&asJSON, "json", false, "emit JSON summary")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return clitext.UsageError("usage: personad dr keygen --output <file> [--force] [--json]")
	}
	fp, err := generateKeyFile(output, force)
	if err != nil {
		return err
	}
	if asJSON {
		return writeJSONOut(stdout, struct {
			Output      string `json:"output"`
			Fingerprint string `json:"fingerprint"`
		}{output, fp})
	}
	fmt.Fprintf(stdout, "generated DR key %s (fingerprint %s)\n", output, fp)
	return nil
}

func runBackup(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("personad dr backup", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var opts backupOpts
	var asJSON bool
	bindTargetFlags(fs, &opts.targetOpts)
	fs.StringVar(&opts.output, "output", "", "new encrypted PSDR0001 archive path (never overwritten)")
	fs.StringVar(&opts.key.keyFile, "key-file", "", "path to 32-byte DR encryption key file (HKDF-SHA256)")
	fs.StringVar(&opts.key.passphraseEnv, "passphrase-env", "", "environment variable holding DR backup passphrase (Argon2id)")
	fs.StringVar(&opts.walArchiveDir, "wal-archive-dir", "", "optional WAL archive directory to checksum into manifest")
	fs.DurationVar(&opts.timeout, "timeout", defaultDRTimeout, "overall backup timeout")
	fs.BoolVar(&asJSON, "json", false, "emit JSON summary")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return clitext.UsageError("usage: personad dr backup --output <file> (--key-file <file> | --passphrase-env <VAR>) [options]")
	}
	res, err := createBackup(ctx, opts)
	if err != nil {
		return redactCommandError(err, opts.targetOpts, opts.key)
	}
	if asJSON {
		return writeJSONOut(stdout, res)
	}
	fmt.Fprintf(stdout, "created encrypted DR backup %s (%d bytes, sha256=%s, databases=%s)\n",
		res.Output, res.ArchiveBytes, res.ArchiveSHA256, strings.Join(res.Databases, ","))
	return nil
}

func runVerify(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("personad dr verify", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var opts verifyOpts
	var asJSON bool
	bindTargetFlags(fs, &opts.targetOpts)
	fs.StringVar(&opts.archive, "archive", "", "encrypted PSDR0001 DR archive path")
	fs.StringVar(&opts.key.keyFile, "key-file", "", "path to 32-byte DR decryption key file")
	fs.StringVar(&opts.key.passphraseEnv, "passphrase-env", "", "environment variable holding DR decryption passphrase")
	fs.BoolVar(&opts.recordDrill, "record-drill", false, "record verify outcome in live DR events for drill freshness")
	fs.StringVar(&opts.operator, "operator", "", "operator label recorded when --record-drill is set")
	fs.DurationVar(&opts.timeout, "timeout", defaultDRTimeout, "overall verification timeout")
	fs.BoolVar(&asJSON, "json", false, "emit JSON summary")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return clitext.UsageError("usage: personad dr verify --archive <file> (--key-file <file> | --passphrase-env <VAR>) [--record-drill] [options]")
	}
	res, err := verifyArchive(ctx, opts)
	if err != nil {
		return redactCommandError(err, opts.targetOpts, opts.key)
	}
	if asJSON {
		return writeJSONOut(stdout, res)
	}
	fmt.Fprintf(stdout, "verified DR archive %s (sha256=%s, databases=%s, hub_tail_seq=%d, drill_recorded=%t)\n",
		res.Archive, res.ArchiveSHA256, strings.Join(res.Databases, ","), res.HubTailSeq, res.DrillRecorded)
	return nil
}

func runPromote(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("personad dr promote", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var opts promoteOpts
	var asJSON bool
	bindTargetFlags(fs, &opts.targetOpts)
	fs.StringVar(&opts.archive, "archive", "", "encrypted PSDR0001 DR archive path")
	fs.StringVar(&opts.key.keyFile, "key-file", "", "path to 32-byte DR decryption key file")
	fs.StringVar(&opts.key.passphraseEnv, "passphrase-env", "", "environment variable holding DR decryption passphrase")
	fs.StringVar(&opts.selfHubID, "self-hub-id", "", "hub_id to seed/bump in mesh_group if not already present")
	fs.StringVar(&opts.promoteRef, "promote-ref", "", "explicit DR promotion reference identifier")
	fs.StringVar(&opts.operator, "operator", "", "operator label recorded in DR quarantine and events")
	fs.StringVar(&opts.reason, "reason", "", "reason recorded in DR quarantine")
	fs.StringVar(&opts.tlsCert, "tls-cert", "", "replacement TLS certificate PEM path")
	fs.StringVar(&opts.tlsKey, "tls-key", "", "replacement TLS private key PEM path")
	fs.BoolVar(&opts.promoteNextTLS, "promote-next-tls", false, "promote tls/hub.next.{crt,key} to tls/hub.{crt,key}")
	fs.DurationVar(&opts.timeout, "timeout", defaultDRTimeout, "overall promotion timeout")
	fs.BoolVar(&asJSON, "json", false, "emit JSON summary")
	if err := fs.Parse(args); err != nil {
		return err
	}
	finalizeTargetFlags(fs, &opts.targetOpts)
	if fs.NArg() != 0 {
		return clitext.UsageError("usage: personad dr promote --archive <file> (--key-file <file> | --passphrase-env <VAR>) [options]")
	}
	if opts.databaseURL != "" && !opts.homeExplicit {
		opts.home = ""
	}
	res, err := promoteArchive(ctx, opts)
	if err != nil {
		return redactCommandError(err, opts.targetOpts, opts.key)
	}
	if asJSON {
		return writeJSONOut(stdout, res)
	}
	fmt.Fprintf(stdout, "promoted DR archive %s (promote_ref=%s, databases=%s, mesh_term=%d, bus_epoch=%d, unresolved_uncertain=%d, quarantine=active)\n",
		res.Archive, res.PromoteRef, strings.Join(res.Databases, ","), res.Hub.MeshTerm, res.Hub.MaxBusEpoch, res.UnresolvedUncertain)
	return nil
}

func runUncertain(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		return clitext.UsageError("usage: personad dr uncertain <list|resolve> [options]")
	}
	if a := args[0]; a == "-h" || a == "--help" || a == "-help" || a == "help" {
		if len(args) > 1 {
			return clitext.UsageError("usage: personad dr uncertain <list|resolve> [options]")
		}
		fmt.Fprintln(stdout, "usage:\n  personad dr uncertain list [--state <state>] [--promote-ref <ref>] [--limit N] [--json] [database options]\n  personad dr uncertain resolve --seq <N> --state confirmed_sent|discarded|reconciled [--note <text>] [options]")
		return nil
	}
	switch args[0] {
	case "list":
		return runUncertainList(ctx, args[1:], stdout, stderr)
	case "resolve":
		return runUncertainResolve(ctx, args[1:], stdout, stderr)
	default:
		return clitext.UsageError(fmt.Sprintf("unknown dr uncertain subcommand %q (expected list or resolve)", args[0]))
	}
}

func runUncertainList(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("personad dr uncertain list", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var opts uncertainListOpts
	var asJSON bool
	bindTargetFlags(fs, &opts.targetOpts)
	fs.StringVar(&opts.state, "state", "", "filter by state (uncertain|confirmed_sent|discarded|reconciled)")
	fs.StringVar(&opts.promoteRef, "promote-ref", "", "filter by promote_ref")
	fs.IntVar(&opts.limit, "limit", 100, "maximum rows to return")
	fs.BoolVar(&asJSON, "json", false, "emit JSON summary")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return clitext.UsageError("usage: personad dr uncertain list [--state <state>] [--promote-ref <ref>] [--limit N] [--json]")
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	res, err := listUncertainSideEffects(ctx, opts)
	if err != nil {
		return redactCommandError(err, opts.targetOpts, keySpec{})
	}
	if asJSON {
		return writeJSONOut(stdout, res)
	}
	fmt.Fprintf(stdout, "uncertain side effects (%s): total=%d unresolved=%d\n", res.Database, len(res.Items), res.Unresolved)
	for _, it := range res.Items {
		fmt.Fprintf(stdout, "  #%d [%s] %s %s.%s ref=%s %s\n", it.Seq, it.Resolution, it.Category, it.SourceTable, it.RowKey, it.PromoteRef, it.Summary)
	}
	return nil
}

func runUncertainResolve(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("personad dr uncertain resolve", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var opts uncertainResolveOpts
	var asJSON bool
	bindTargetFlags(fs, &opts.targetOpts)
	fs.Int64Var(&opts.seq, "seq", 0, "sequence number of the uncertain side effect to resolve")
	fs.StringVar(&opts.state, "state", "", "resolution state: confirmed_sent, discarded, or reconciled")
	fs.StringVar(&opts.operator, "operator", "", "operator label recorded in resolution note")
	fs.StringVar(&opts.note, "note", "", "verification note explaining the resolution")
	fs.BoolVar(&asJSON, "json", false, "emit JSON summary")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return clitext.UsageError("usage: personad dr uncertain resolve --seq <N> --state confirmed_sent|discarded|reconciled [--note <text>] [--json]")
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	res, err := resolveUncertainSideEffect(ctx, opts)
	if err != nil {
		return redactCommandError(err, opts.targetOpts, keySpec{})
	}
	if asJSON {
		return writeJSONOut(stdout, res)
	}
	fmt.Fprintf(stdout, "resolved uncertain side effect #%d -> %s (remaining unresolved=%d)\n", res.Seq, res.State, res.Unresolved)
	return nil
}

func runUnquarantine(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("personad dr unquarantine", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var opts unquarantineOpts
	var asJSON bool
	bindTargetFlags(fs, &opts.targetOpts)
	fs.BoolVar(&opts.confirm, "confirm", false, "explicitly confirm lifting DR quarantine safe mode")
	fs.StringVar(&opts.operator, "operator", "", "operator label recorded in DR events")
	fs.BoolVar(&opts.forceUnresolved, "force-unresolved", false, "allow lifting quarantine while unresolved uncertain side effects remain")
	fs.BoolVar(&opts.forceSelfFenced, "force-self-fenced", false, "allow lifting self_fenced quarantine after verifying stale primary isolation")
	fs.StringVar(&opts.hubURL, "hub-url", "", "running hub base URL to notify for hot recovery")
	fs.StringVar(&opts.token, "token", "", "hub master token for --hub-url notification (never printed)")
	fs.BoolVar(&asJSON, "json", false, "emit JSON summary")
	if err := fs.Parse(args); err != nil {
		return err
	}
	finalizeTargetFlags(fs, &opts.targetOpts)
	if fs.NArg() != 0 {
		return clitext.UsageError("usage: personad dr unquarantine --confirm [--operator <name>] [--force-unresolved] [--force-self-fenced] [--hub-url <url> --token <tok>] [--json]")
	}
	if (opts.databaseURL != "" || opts.managerDatabaseURL != "") && !opts.homeExplicit {
		opts.home = ""
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	res, err := runUnquarantineOp(ctx, opts)
	if err != nil {
		redacted := redactCommandError(err, opts.targetOpts, keySpec{})
		extra := []string{}
		for _, secret := range []string{opts.token, strings.TrimSpace(opts.token), opts.hubURL, strings.TrimSpace(opts.hubURL)} {
			if secret != "" {
				extra = append(extra, secret)
			}
		}
		if len(extra) > 0 {
			redacted = errors.New(backup.RedactTarget(redacted.Error(), nil, extra...))
		}
		return redacted
	}
	if asJSON {
		return writeJSONOut(stdout, res)
	}
	fmt.Fprintf(stdout, "DR quarantine lifted (hub_cleared=%t manager_cleared=%t unresolved=%d hub_notified=%t)\n",
		res.HubCleared, res.ManagerCleared, res.UnresolvedUncertain, res.HubNotified)
	return nil
}

type drPartStatus struct {
	Database            string          `json:"database"`
	SchemaReady         bool            `json:"schema_ready"`
	Quarantine          db.DRQuarantine `json:"quarantine"`
	UnresolvedUncertain int64           `json:"unresolved_uncertain,omitempty"`
	LatestVerifyAt      time.Time       `json:"latest_verify_at,omitzero"`
	RecentEvents        []db.DREvent    `json:"recent_events,omitempty"`
}

type drStatusReport struct {
	Hub     drPartStatus  `json:"hub"`
	Manager *drPartStatus `json:"manager,omitempty"`
}

func runStatus(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("personad dr status", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var tOpts targetOpts
	var limit int
	var asJSON bool
	bindTargetFlags(fs, &tOpts)
	fs.IntVar(&limit, "limit", 10, "maximum recent DR events per database")
	fs.BoolVar(&asJSON, "json", false, "emit JSON summary")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return clitext.UsageError("usage: personad dr status [--limit N] [--json] [database options]")
	}
	limit = min(max(limit, 1), 200)
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	hubTarget, mgrTarget, hasMgr, err := resolveTargets(tOpts)
	if err != nil {
		return redactCommandError(err, tOpts, keySpec{})
	}
	var report drStatusReport
	if report.Hub, err = readDRPartStatus(ctx, hubTarget, false, limit); err != nil {
		return redactCommandError(err, tOpts, keySpec{})
	}
	if hasMgr {
		mgrSt, mErr := readDRPartStatus(ctx, mgrTarget, true, limit)
		if mErr != nil {
			return redactCommandError(mErr, tOpts, keySpec{})
		}
		report.Manager = &mgrSt
	} else if combined, cErr := hasManagerDRTables(ctx, hubTarget, hubTarget.Database); cErr == nil && combined {
		combinedTarget := hubTarget
		combinedTarget.Part = "manager"
		mgrSt, mErr := readDRPartStatus(ctx, combinedTarget, true, limit)
		if mErr != nil {
			return redactCommandError(mErr, tOpts, keySpec{})
		}
		report.Manager = &mgrSt
	}
	if asJSON {
		return writeJSONOut(stdout, report)
	}
	printPart := func(label string, p drPartStatus, showUncertain bool) {
		fmt.Fprintf(stdout, "%s (%s): schema_ready=%t quarantine=%t", label, p.Database, p.SchemaReady, p.Quarantine.Active)
		if p.Quarantine.Active {
			fmt.Fprintf(stdout, " cause=%s promote_ref=%s local_term=%d", p.Quarantine.Cause, p.Quarantine.PromoteRef, p.Quarantine.LocalTerm)
		}
		if showUncertain {
			fmt.Fprintf(stdout, " unresolved_uncertain=%d", p.UnresolvedUncertain)
		}
		if !p.LatestVerifyAt.IsZero() {
			fmt.Fprintf(stdout, " latest_verify=%s\n", p.LatestVerifyAt.Format(time.RFC3339))
		} else {
			fmt.Fprintln(stdout, " latest_verify=none")
		}
		for _, ev := range p.RecentEvents {
			fmt.Fprintf(stdout, "  #%d %s %s %s ref=%s operator=%s\n", ev.Seq, ev.CreatedAt.Format(time.RFC3339), ev.Event, ev.Outcome, ev.PromoteRef, ev.Operator)
		}
	}
	printPart("hub", report.Hub, false)
	if report.Manager != nil {
		printPart("manager", *report.Manager, true)
	}
	return nil
}

func readDRPartStatus(ctx context.Context, target backup.Target, includeUncertain bool, limit int) (drPartStatus, error) {
	qTable, err := db.DRQuarantineTable(target.Part)
	if err != nil {
		return drPartStatus{}, err
	}
	eTable, err := db.DREventsTable(target.Part)
	if err != nil {
		return drPartStatus{}, err
	}
	conn, err := backup.Connect(ctx, target, target.Database, "personad-dr-status")
	if err != nil {
		return drPartStatus{}, err
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()

	st := drPartStatus{Database: target.Database}
	err = pgx.BeginTxFunc(ctx, conn, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		var hasQ, hasE bool
		if err := tx.QueryRow(ctx, `SELECT to_regclass('public.`+qTable+`') IS NOT NULL, to_regclass('public.`+eTable+`') IS NOT NULL`).Scan(&hasQ, &hasE); err != nil || !hasQ || !hasE {
			return err
		}
		st.SchemaReady = true
		var act, lift sql.NullTime
		if qErr := tx.QueryRow(ctx, `SELECT active, cause, promote_ref, local_term, observed_term, observed_from,
			reason, operator, activated_at, lifted_at, updated_at FROM `+qTable+` WHERE singleton = 1`).Scan(
			&st.Quarantine.Active, &st.Quarantine.Cause, &st.Quarantine.PromoteRef, &st.Quarantine.LocalTerm,
			&st.Quarantine.ObservedTerm, &st.Quarantine.ObservedFrom, &st.Quarantine.Reason, &st.Quarantine.Operator,
			&act, &lift, &st.Quarantine.UpdatedAt); qErr != nil && !errors.Is(qErr, pgx.ErrNoRows) {
			return qErr
		} else if qErr == nil {
			if act.Valid {
				st.Quarantine.ActivatedAt = act.Time.UTC()
			}
			if lift.Valid {
				st.Quarantine.LiftedAt = lift.Time.UTC()
			}
			st.Quarantine.UpdatedAt = st.Quarantine.UpdatedAt.UTC()
		}
		if includeUncertain {
			var hasU bool
			if err := tx.QueryRow(ctx, `SELECT to_regclass('public.dr_uncertain_side_effects') IS NOT NULL`).Scan(&hasU); err != nil {
				return err
			}
			if hasU {
				if err := tx.QueryRow(ctx, `SELECT count(*) FROM dr_uncertain_side_effects WHERE state = 'uncertain'`).Scan(&st.UnresolvedUncertain); err != nil {
					return err
				}
			}
		}
		var latest sql.NullTime
		if err := tx.QueryRow(ctx, `SELECT created_at FROM `+eTable+` WHERE kind = 'verify' AND outcome = 'ok' ORDER BY seq DESC LIMIT 1`).Scan(&latest); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if latest.Valid {
			st.LatestVerifyAt = latest.Time.UTC()
		}
		rows, err := tx.Query(ctx, `SELECT seq, kind, outcome, promote_ref, operator, detail::text, created_at FROM `+eTable+` ORDER BY seq DESC LIMIT $1`, limit)
		if err != nil {
			return err
		}
		st.RecentEvents, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (db.DREvent, error) {
			var ev db.DREvent
			var detail string
			if err := r.Scan(&ev.Seq, &ev.Event, &ev.Outcome, &ev.PromoteRef, &ev.Operator, &detail, &ev.CreatedAt); err != nil {
				return db.DREvent{}, err
			}
			if strings.TrimSpace(detail) == "" {
				ev.Detail = json.RawMessage(`{}`)
			} else {
				ev.Detail = json.RawMessage(detail)
			}
			ev.CreatedAt = ev.CreatedAt.UTC()
			return ev, nil
		})
		return err
	})
	return st, err
}

func writeJSONOut(stdout io.Writer, v any) error {
	enc := json.NewEncoder(stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}
