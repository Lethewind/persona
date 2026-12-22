package main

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
	"regexp"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/overview"
)

const serveLockFile = "enkeep-memory.serve.lock"

var hardRestoreIDPattern = regexp.MustCompile(`^ov:[0-9a-f]{10}$`)

// acquireServeSharedLock acquires a non-blocking shared flock on enkeep-memory.serve.lock.
// Multiple writable service instances may coexist under LOCK_SH; only hard-restore's LOCK_EX
// conflicts with it.
func acquireServeSharedLock(dir string) (*os.File, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(dir, serveLockFile), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
			return nil, errors.New("offline maintenance (hard-restore) holds exclusive serve lock; retry after it completes")
		}
		return nil, err
	}
	return f, nil
}

// acquireServeExclusiveLock acquires a non-blocking exclusive flock on enkeep-memory.serve.lock.
// It checks lock acquisition only and never treats a leftover lock file on disk as active.
func acquireServeExclusiveLock(dir string) (*os.File, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(dir, serveLockFile), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
			return nil, errors.New("service is running or draining; stop enkeep-memory and retry once exit completes")
		}
		return nil, err
	}
	return f, nil
}

func releaseServeLock(f *os.File) {
	if f == nil {
		return
	}
	_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	_ = f.Close()
}

type hardRestoreSummary struct {
	Mode                      string   `json:"mode"`
	StateFile                 string   `json:"state_file"`
	BackupFile                string   `json:"backup_file,omitempty"`
	SHA256Before              string   `json:"sha256_before"`
	SHA256After               string   `json:"sha256_after"`
	InputCount                int      `json:"input_count"`
	RestoreHardIDs            []string `json:"restore_hard_ids"`
	RestoreCandidateIDs       []string `json:"restore_candidate_ids"`
	RestoreCandidateForcedIDs []string `json:"restore_candidate_forced_ids"`
	AlreadyHardIDs            []string `json:"already_hard_ids"`
	MissingIDs                []string `json:"missing_ids"`
	WouldChange               int      `json:"would_change"`
}

func hardRestoreCmd(args []string) error {
	return hardRestoreCmdWithWriter(args, os.Stdout)
}

func hardRestoreCmdWithWriter(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("hard-restore", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	exportIDs := fs.Bool("export-ids", false, "export hard contract IDs from a backup overview-state.json")
	fromPath := fs.String("from", "", "source overview-state.json for -export-ids")
	outPath := fs.String("out", "", "output IDs file for -export-ids")
	expect := fs.Int("expect", -1, "expected exported ID count for -export-ids (fails if different)")
	stateDir := fs.String("state", "", "state directory containing overview-state.json")
	idsPath := fs.String("ids", "", "path to file containing ov:<10hex> pattern IDs")
	fromBackup := fs.String("from-backup", "", "optional cold backup overview-state.json for candidate lifecycle recovery")
	dryRun := fs.Bool("dry-run", false, "preview changes without writing (default when neither -apply nor -rollback is set)")
	apply := fs.Bool("apply", false, "apply restoration to overview-state.json")
	rollback := fs.Bool("rollback", false, "restore overview-state.json from -backup")
	backupPath := fs.String("backup", "", "backup file path (for -apply output or -rollback input)")
	if err := fs.Parse(args); err != nil {
		return err
	}

	if *exportIDs {
		if *apply || *rollback || *dryRun {
			return errors.New("-export-ids cannot be combined with -apply, -rollback, or -dry-run")
		}
		return hardRestoreExportIDs(*fromPath, *outPath, *expect, out)
	}
	if *rollback {
		if *apply || *dryRun {
			return errors.New("-rollback cannot be combined with -apply or -dry-run")
		}
		return hardRestoreRollback(*stateDir, *backupPath, out)
	}
	if *apply && *dryRun {
		return errors.New("-apply and -dry-run are mutually exclusive")
	}
	return hardRestoreRun(*stateDir, *idsPath, *fromBackup, *backupPath, *apply, out)
}

func hardRestoreExportIDs(fromPath, outPath string, expect int, out io.Writer) error {
	if strings.TrimSpace(fromPath) == "" {
		return errors.New("-export-ids requires -from")
	}
	if strings.TrimSpace(outPath) == "" {
		return errors.New("-export-ids requires -out")
	}
	raw, err := os.ReadFile(fromPath)
	if err != nil {
		return err
	}
	var st overview.State
	if err := json.Unmarshal(raw, &st); err != nil {
		return fmt.Errorf("parse %s: %w", fromPath, err)
	}
	var ids []string
	for id, p := range st.Patterns {
		if p == nil {
			continue
		}
		if p.KindOf() == overview.KindContract && p.Hard && p.Used() {
			if !hardRestoreIDPattern.MatchString(id) {
				return fmt.Errorf("invalid exported pattern id %q (want ov:<10hex>)", id)
			}
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	if expect >= 0 && len(ids) != expect {
		return fmt.Errorf("exported %d hard contract IDs, expected %d", len(ids), expect)
	}
	var buf strings.Builder
	for _, id := range ids {
		buf.WriteString(id)
		buf.WriteByte('\n')
	}
	if err := writeHardRestoreAtomicBytes(outPath, []byte(buf.String())); err != nil {
		return err
	}
	summary := map[string]any{
		"mode":   "export-ids",
		"from":   fromPath,
		"out":    outPath,
		"count":  len(ids),
		"expect": expect,
	}
	b, _ := json.Marshal(summary)
	_, err = fmt.Fprintln(out, string(b))
	return err
}

func hardRestoreRollback(stateDir, backupPath string, out io.Writer) error {
	if strings.TrimSpace(stateDir) == "" {
		return errors.New("-rollback requires -state")
	}
	if fi, err := os.Stat(stateDir); err != nil || !fi.IsDir() {
		return fmt.Errorf("-state %s must be an existing directory", stateDir)
	}
	if strings.TrimSpace(backupPath) == "" {
		return errors.New("-rollback requires -backup")
	}
	lock, err := acquireServeExclusiveLock(stateDir)
	if err != nil {
		return err
	}
	defer releaseServeLock(lock)

	backupRaw, err := os.ReadFile(backupPath)
	if err != nil {
		return err
	}
	var check overview.State
	if err := json.Unmarshal(backupRaw, &check); err != nil {
		return fmt.Errorf("validate backup %s: %w", backupPath, err)
	}
	if check.Version == 0 && len(check.Patterns) == 0 {
		return fmt.Errorf("backup %s appears empty (version=0, patterns=0); refusing rollback", backupPath)
	}
	stateFile := filepath.Join(stateDir, overview.File)
	beforeSHA := ""
	if curRaw, err := os.ReadFile(stateFile); err == nil {
		beforeSHA = sha256Hex(curRaw)
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	afterSHA := sha256Hex(backupRaw)
	if err := writeHardRestoreAtomicBytes(stateFile, backupRaw); err != nil {
		return err
	}
	summary := hardRestoreSummary{
		Mode:                      "rollback",
		StateFile:                 stateFile,
		BackupFile:                backupPath,
		SHA256Before:              beforeSHA,
		SHA256After:               afterSHA,
		RestoreHardIDs:            []string{},
		RestoreCandidateIDs:       []string{},
		RestoreCandidateForcedIDs: []string{},
		AlreadyHardIDs:            []string{},
		MissingIDs:                []string{},
		WouldChange:               0,
	}
	if beforeSHA != afterSHA {
		summary.WouldChange = 1
	}
	b, _ := json.Marshal(summary)
	_, err = fmt.Fprintln(out, string(b))
	return err
}

func hardRestoreRun(stateDir, idsPath, fromBackupPath, backupPath string, apply bool, out io.Writer) error {
	if strings.TrimSpace(stateDir) == "" {
		return errors.New("-state is required")
	}
	if fi, err := os.Stat(stateDir); err != nil || !fi.IsDir() {
		return fmt.Errorf("-state %s must be an existing directory", stateDir)
	}
	if strings.TrimSpace(idsPath) == "" {
		return errors.New("-ids is required")
	}
	ids, err := parseHardRestoreIDsFile(idsPath)
	if err != nil {
		return err
	}
	if apply {
		lock, err := acquireServeExclusiveLock(stateDir)
		if err != nil {
			return err
		}
		defer releaseServeLock(lock)
	}
	stateFile := filepath.Join(stateDir, overview.File)
	raw, err := os.ReadFile(stateFile)
	if err != nil {
		return err
	}
	var st overview.State
	if err := json.Unmarshal(raw, &st); err != nil {
		return fmt.Errorf("parse %s: %w", stateFile, err)
	}
	if st.Patterns == nil {
		st.Patterns = map[string]*overview.Pattern{}
	}
	var backupSt *overview.State
	if strings.TrimSpace(fromBackupPath) != "" {
		braw, err := os.ReadFile(fromBackupPath)
		if err != nil {
			return fmt.Errorf("read -from-backup %s: %w", fromBackupPath, err)
		}
		var bs overview.State
		if err := json.Unmarshal(braw, &bs); err != nil {
			return fmt.Errorf("parse -from-backup %s: %w", fromBackupPath, err)
		}
		backupSt = &bs
	}

	summary := hardRestoreSummary{
		Mode:                      "dry-run",
		StateFile:                 stateFile,
		SHA256Before:              sha256Hex(raw),
		SHA256After:               sha256Hex(raw),
		InputCount:                len(ids),
		RestoreHardIDs:            []string{},
		RestoreCandidateIDs:       []string{},
		RestoreCandidateForcedIDs: []string{},
		AlreadyHardIDs:            []string{},
		MissingIDs:                []string{},
	}
	if apply {
		summary.Mode = "apply"
	}

	changedIDs := map[string]bool{}
	for _, id := range ids {
		p := st.Patterns[id]
		if p == nil {
			summary.MissingIDs = append(summary.MissingIDs, id)
			continue
		}
		needHard := !p.Hard || !p.Rooted || p.HardSource == overview.HardSourceNone || p.Kind == overview.KindOpsRunbook
		if needHard {
			p.Hard = true
			p.Rooted = true
			if p.Kind == overview.KindOpsRunbook {
				p.Kind = overview.KindContract
			}
			if p.HardSource == overview.HardSourceNone {
				p.HardSource = overview.HardSourceLegacyGrandfathered
			}
			summary.RestoreHardIDs = append(summary.RestoreHardIDs, id)
			changedIDs[id] = true
		}
		if p.Lifecycle == overview.Candidate {
			if p.Withdrawn != "" {
				p.Lifecycle = p.Withdrawn
				p.Withdrawn = ""
				p.Gate = ""
				summary.RestoreCandidateIDs = append(summary.RestoreCandidateIDs, id)
				changedIDs[id] = true
			} else {
				targetLC := ""
				if backupSt != nil {
					if bp := backupSt.Patterns[id]; bp != nil && bp.Used() {
						targetLC = bp.Lifecycle
					}
				}
				if targetLC == "" {
					if p.Exception != "" || len(p.Poles) >= 2 {
						targetLC = overview.Scoped
					} else {
						targetLC = overview.Core
					}
				}
				p.Lifecycle = targetLC
				p.Gate = ""
				summary.RestoreCandidateForcedIDs = append(summary.RestoreCandidateForcedIDs, id)
				changedIDs[id] = true
			}
		}
		if changedIDs[id] {
			p.Reason = "hard_restore: restored"
		} else {
			summary.AlreadyHardIDs = append(summary.AlreadyHardIDs, id)
		}
	}
	summary.WouldChange = len(changedIDs)

	if summary.WouldChange > 0 {
		newRaw, err := json.MarshalIndent(&st, "", " ")
		if err != nil {
			return err
		}
		summary.SHA256After = sha256Hex(newRaw)
		if apply {
			bp := strings.TrimSpace(backupPath)
			if bp == "" {
				bp = filepath.Join(stateDir, fmt.Sprintf("overview-state.pre-hard-restore-%s.json", time.Now().UTC().Format("20060102T150405Z")))
			}
			if err := writeHardRestoreAtomicBytes(bp, raw); err != nil {
				return fmt.Errorf("write backup %s: %w", bp, err)
			}
			summary.BackupFile = bp
			if err := writeHardRestoreAtomicBytes(stateFile, newRaw); err != nil {
				return fmt.Errorf("write state %s: %w", stateFile, err)
			}
		}
	}

	b, _ := json.Marshal(summary)
	_, err = fmt.Fprintln(out, string(b))
	return err
}

func parseHardRestoreIDsFile(path string) ([]string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var ids []string
	for lineNo, line := range strings.Split(string(raw), "\n") {
		s := strings.TrimSpace(line)
		if s == "" || strings.HasPrefix(s, "#") {
			continue
		}
		if !hardRestoreIDPattern.MatchString(s) {
			return nil, fmt.Errorf("%s:%d: invalid pattern id %q (want ov:<10hex>)", path, lineNo+1, s)
		}
		if !seen[s] {
			seen[s] = true
			ids = append(ids, s)
		}
	}
	if len(ids) == 0 {
		return nil, fmt.Errorf("%s: no valid pattern IDs found", path)
	}
	sort.Strings(ids)
	return ids, nil
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func writeHardRestoreAtomicBytes(path string, b []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".tmp*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	if _, err := f.Write(b); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Chmod(tmp, 0o600); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, path)
}
