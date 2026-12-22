package main

// The state-rehydrate subcommand merges a split state directory back into one state.json that a binary predating the
// split layout reads:
//
//	enkeep-memory state-rehydrate -state DIR [-dry-run] [-report FILE]
//
// Every ledger sidecar and the complete evidence go back inline, min_reader_version returns to what the state had
// before it was split, the result is read back and must hold every entry the split state held (the fingerprints,
// live entries included, must be equal), and split-manifest.json, ledger/ and evidence/ are removed. -dry-run only
// reports. The serve lock is taken exclusively: the extension must not run on the directory meanwhile.

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func stateRehydrateCmd(args []string) error {
	fs := flag.NewFlagSet("state-rehydrate", flag.ContinueOnError)
	stateDir := fs.String("state", "", "state directory")
	dry := fs.Bool("dry-run", false, "report only; write nothing")
	targetVersion := fs.Int("target-version", store.CurrentReaderVersion,
		"target layout version: 2 (single state.json, default), 3 (v3 split), or 4 (v4 split)")
	report := fs.String("report", "", "write the report (JSON) here")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *stateDir == "" {
		return errors.New("-state is required")
	}
	if _, err := os.Stat(filepath.Join(*stateDir, "state.json")); err != nil {
		return err
	}
	if !*dry {
		lock, err := acquireServeExclusiveLock(*stateDir)
		if err != nil {
			return err
		}
		defer releaseServeLock(lock)
	}
	rep, err := store.RehydrateSplitWithOptions(*stateDir, store.SplitRehydrateOptions{
		DryRun:        *dry,
		TargetVersion: *targetVersion,
	})
	if rep != nil {
		b, merr := json.MarshalIndent(rep, "", "  ")
		if merr == nil {
			if *report != "" {
				if werr := os.WriteFile(*report, append(b, '\n'), 0o600); werr != nil && err == nil {
					err = werr
				}
			}
			fmt.Println(stateRehydrateSummary(rep))
		}
	}
	return err
}

func stateRehydrateSummary(rep *store.SplitRehydrateReport) string {
	targetDesc := "one state.json"
	if rep != nil {
		switch rep.TargetVersion {
		case store.SplitV3ReaderVersion:
			targetDesc = "split layout v3"
		case store.SplitV4ReaderVersion:
			targetDesc = "split layout v4"
		}
	}
	switch {
	case !rep.Split:
		return "state-rehydrate: the state is a single state.json already; nothing to do"
	case rep.DryRun:
		n, live := 0, 0
		if rep.Before != nil {
			n, live = rep.Before.Entries, rep.Before.LiveEntries
		}
		return fmt.Sprintf("state-rehydrate (dry run): %d entries (%d live) would move to %s", n, live, targetDesc)
	case rep.Rehydrated:
		n, live := 0, 0
		if rep.After != nil {
			n, live = rep.After.Entries, rep.After.LiveEntries
		}
		return fmt.Sprintf("state-rehydrate: %s (%d -> %d bytes), %d entries (%d live), fingerprints equal, min_reader_version %d",
			targetDesc, rep.StateBytesBefore, rep.StateBytesAfter, n, live, rep.MinReaderVersion)
	}
	return "state-rehydrate: not completed"
}

// stateSplitMinBytesDefault is the state.json size from which a serving start moves to the split layout.
const stateSplitMinBytesDefault = 4 << 20

// needsStateSplitMigration reports whether dir's serving store should migrate to the split layout (or upgrade
// an older v3/v4 split layout to v5) on start, together with a concise reason when skipped (empty when needed).
func needsStateSplitMigration(st *store.Store, dir string) (bool, string) {
	if st == nil || dir == "" {
		return false, "no_store_or_dir"
	}
	mode := strings.ToLower(strings.TrimSpace(os.Getenv("ENKEEP_STATE_SPLIT")))
	if mode == "off" || mode == "0" || mode == "false" {
		return false, "disabled"
	}
	if st.SplitActive() {
		if st.SplitNeedsUpgrade() {
			return true, ""
		}
		return false, "already_split"
	}
	if mode == "force" {
		return true, ""
	}
	minBytes := int64(stateSplitMinBytesDefault)
	if v := strings.TrimSpace(os.Getenv("ENKEEP_STATE_SPLIT_MIN_BYTES")); v != "" {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil && n >= 0 {
			minBytes = n
		}
	}
	fi, err := os.Stat(filepath.Join(dir, "state.json"))
	if err != nil {
		return false, "missing_state"
	}
	if fi.Size() < minBytes {
		return false, "below_threshold"
	}
	return true, ""
}

// maybeMigrateStateSplit moves a serving store to the split layout (ENKEEP_STATE_SPLIT: "off" never,
// "force" whatever the size; otherwise once state.json reaches ENKEEP_STATE_SPLIT_MIN_BYTES, or whenever
// an older v3/v4 split directory is upgraded to v5). A failed migration leaves the existing layout in use.
func maybeMigrateStateSplit(st *store.Store, dir string) {
	maybeMigrateStateSplitWith(st, dir, store.SplitMigrateOptions{})
}

func maybeMigrateStateSplitWith(st *store.Store, dir string, opts store.SplitMigrateOptions) bool {
	need, reason := needsStateSplitMigration(st, dir)
	if !need {
		if reason != "" {
			log.Printf("enkeep-memory: state split: skipped (%s)", reason)
		}
		return false
	}
	if opts.Context != nil && opts.Context.Err() != nil {
		log.Printf("enkeep-memory: state split: skipped (cancelled before start: %v)", opts.Context.Err())
		return false
	}
	var stateBytes int64
	if fi, err := os.Stat(filepath.Join(dir, "state.json")); err == nil {
		stateBytes = fi.Size()
	}
	started := time.Now()
	fromVer := st.SplitReaderVersionOnDisk()
	if fromVer > 0 {
		log.Printf("enkeep-memory: state split: starting upgrade v%d -> v%d (state_bytes=%d)", fromVer, store.SplitReaderVersion, stateBytes)
	} else {
		log.Printf("enkeep-memory: state split: starting migration (state_bytes=%d)", stateBytes)
	}
	st.Lock()
	if st.SplitActive() && !st.SplitNeedsUpgrade() {
		st.Unlock()
		log.Printf("enkeep-memory: state split: skipped (already_split)")
		return false
	}
	if opts.Context != nil && opts.Context.Err() != nil {
		st.Unlock()
		log.Printf("enkeep-memory: state split: skipped (cancelled before lock: %v)", opts.Context.Err())
		return false
	}
	rep, err := st.MigrateToSplit(opts)
	st.Unlock()
	if err != nil {
		log.Printf("enkeep-memory: state split not applied, previous layout stays in use (elapsed=%dms): %v",
			time.Since(started).Milliseconds(), err)
		return false
	}
	if rep == nil || !rep.Migrated {
		if rep != nil && rep.AlreadySplit {
			log.Printf("enkeep-memory: state split: skipped (already_split)")
		}
		return false
	}
	entries, live := 0, 0
	if rep.Fingerprint != nil {
		entries, live = rep.Fingerprint.Entries, rep.Fingerprint.LiveEntries
	}
	log.Printf("enkeep-memory: state split (v%d): state.json %d -> %d bytes, %d entries (%d live), %d with external evidence, stances unchanged %v, %d ms",
		store.SplitReaderVersion, rep.StateBytesBefore, rep.StateBytesAfter, entries, live, rep.EvidenceEntries, rep.StancesUnchanged, rep.DurationMS)
	return true
}

// refuseSplitLayout stops a command that reads or rewrites state.json as one file when dir is in the split layout.
func refuseSplitLayout(dir, what string) error {
	if !store.SplitManifestExists(dir) {
		return nil
	}
	// A manifest beside a single-file state.json is what an interrupted migration leaves: still one file.
	if split, err := store.StateFileIsSplit(filepath.Join(dir, "state.json")); err == nil && split {
		return fmt.Errorf("%s works on a single state.json; this directory uses the split layout (run state-rehydrate first)", what)
	}
	return nil
}
