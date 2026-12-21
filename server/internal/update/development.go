package update

import (
	"bufio"
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/secretkey"
)

// DevelopmentConfig is trusted installation configuration, never supplied by an
// HTTP request. The source is always this project's main branch.
type DevelopmentConfig struct {
	Backup DevelopmentBackupConfig `json:"backup"`
}

type DevelopmentBackupConfig struct {
	// Quiesce and Resume are the optional advanced override for installations
	// with writers outside the hub's control. When both are empty the hub
	// pauses its own writers (the built-in child manager, background writes and
	// request writes) for the snapshot, and Builtin is set for the helper.
	Quiesce        []string `json:"quiesce,omitempty"`
	Resume         []string `json:"resume,omitempty"`
	ExtraRoots     []string `json:"extra_roots,omitempty"`
	ExtraDatabases []string `json:"extra_databases,omitempty"`
	// Directory is the snapshot store (an absolute path; empty uses the
	// runtime's update/development-backups) and Retain how many verified
	// snapshots are kept (0 uses the default of three).
	Directory string `json:"directory,omitempty"`
	Retain    int    `json:"retain,omitempty"`
	// Builtin is true when the hub itself paused the writers, so the helper
	// must not run quiesce/resume hooks or its own coordination marker.
	Builtin bool `json:"builtin,omitempty"`
}

// ExternalQuiesce reports whether both quiesce and resume hooks are configured.
// A half-configured pair is refused rather than silently replaced by the
// built-in pause.
func (c DevelopmentBackupConfig) ExternalQuiesce() bool {
	return len(c.Quiesce) > 0 && len(c.Resume) > 0
}

// RequiresExternalQuiesce reports whether the backup configuration includes
// extra roots or extra databases that the hub's built-in pause cannot stop or
// verify.
func (c DevelopmentBackupConfig) RequiresExternalQuiesce() bool {
	return len(c.ExtraDatabases) > 0 || len(c.ExtraRoots) > 0
}

// Coordinated reports whether the configured writer coordination is usable:
// both hooks together, or neither (the built-in pause) when no extra databases
// or extra roots are configured.
func (c DevelopmentBackupConfig) Coordinated() bool {
	if len(c.Quiesce) > 0 || len(c.Resume) > 0 {
		return len(c.Quiesce) > 0 && len(c.Resume) > 0
	}
	return !c.RequiresExternalQuiesce()
}

type DevelopmentCandidate struct {
	Branch    string `json:"branch"`
	Commit    string `json:"commit"`
	UpdatedAt string `json:"updated_at,omitempty"` // Pinned commit's committer date, not check time.
	BackupID  string `json:"backup_id,omitempty"`
	// Protocol floors are a best-effort, pre-compilation read of the pinned
	// commit's server/internal/proto/features_protocol.go. They let the Hub run
	// the read-only client-compatibility preview before building; the compiled
	// binary's hub preflight --export remains the authoritative contract. Zero
	// means the lightweight read could not establish the floor.
	Protocol          int `json:"protocol,omitempty"`
	MinClientProtocol int `json:"min_client_protocol,omitempty"`
	MinAppBuild       int `json:"min_app_build,omitempty"`
}

// DevelopmentManifest builds the provisional manifest for a pinned web-dev
// candidate. Its resolve-time floors are best-effort: buildDevelopment replaces
// them with the compiled binary's hub preflight --export declaration.
func DevelopmentManifest(c *DevelopmentCandidate, build int64, edition string) *Manifest {
	return &Manifest{
		Version:           fmt.Sprintf("web-dev-%s-%d", c.Commit[:12], build),
		Build:             build,
		Commit:            c.Commit,
		Released:          time.Now(),
		Edition:           edition,
		Protocol:          c.Protocol,
		MinClientProtocol: c.MinClientProtocol,
		MinAppBuild:       c.MinAppBuild,
	}
}

// DevelopmentPreflightEligible reports whether a web-dev candidate has enough
// contract information for the read-only compatibility preview before its
// binary exists: a compiled local feed, or a resolve-time Hub protocol floor.
// The protocol floor is mandatory for the floor-only preview because it is the
// target Protocol CollectUpgradeClients checks client MinHubProtocol against;
// MinClientProtocol/MinAppBuild alone leave that target at zero and would
// misclassify every newer client as hub_too_old.
func DevelopmentPreflightEligible(r *Published) bool {
	return r != nil && r.Manifest != nil && (r.Source != "" || r.Manifest.Protocol > 0)
}

// RefreshDevelopmentResolveFloors applies a fresh resolve's protocol floors to
// a repeated-check candidate that already retains its attempt identity. The
// floors are refreshed only while the retained candidate is still an unbuilt
// floor-only preview: once it has a compiled Source or an authoritative
// HubPreflight exported by the built binary, those values are authoritative
// and are never overwritten. It returns existing so the caller can adopt it.
func RefreshDevelopmentResolveFloors(existing, fresh *Published) *Published {
	if existing == nil || existing.Manifest == nil || fresh == nil || fresh.Manifest == nil {
		return existing
	}
	if existing.Source != "" || len(existing.Manifest.HubPreflight) != 0 {
		return existing
	}
	existing.Manifest.Protocol = fresh.Manifest.Protocol
	existing.Manifest.MinClientProtocol = fresh.Manifest.MinClientProtocol
	existing.Manifest.MinAppBuild = fresh.Manifest.MinAppBuild
	return existing
}

// DevelopmentResolveFloorPreview reports the pre-build web-dev state: only the
// resolve-time floors are known, with neither a compiled feed nor the binary's
// authoritative preflight declaration. The Hub uses this to limit the preview
// to client compatibility; database and contract verdicts wait for the built
// binary's export.
func DevelopmentResolveFloorPreview(r *Published) bool {
	return r != nil && r.Manifest != nil && r.Development != nil && r.Source == "" && len(r.Manifest.HubPreflight) == 0
}

// DevelopmentVersion describes the programs saved before an update, not its target.
type DevelopmentVersion struct {
	ID        string `json:"id"`
	Version   string `json:"version"`
	Build     int64  `json:"build"`
	Commit    string `json:"commit"`
	UpdatedAt string `json:"updated_at"`
	CreatedAt string `json:"created_at"`
}

type DevelopmentBackup struct {
	ID       string   `json:"id"`
	Retained int      `json:"retained"`
	Pruned   []string `json:"pruned"`
}

// DevelopmentProgress is the latest step in a development phase. Zero counts
// and percentages are meaningful, so unknown metrics are represented by nil.
type DevelopmentProgress struct {
	Phase          string   `json:"phase"`
	Step           string   `json:"step"`
	StepIndex      int      `json:"step_index"`
	StepTotal      int      `json:"step_total"`
	Steps          []string `json:"steps,omitempty"`
	ItemLabel      string   `json:"item_label,omitempty"`
	ItemDone       *int64   `json:"item_done,omitempty"`
	ItemTotal      *int64   `json:"item_total,omitempty"`
	BytesDone      *int64   `json:"bytes_done,omitempty"`
	BytesTotal     *int64   `json:"bytes_total,omitempty"`
	BytesPerSecond *int64   `json:"bytes_per_second,omitempty"`
	Percent        *int64   `json:"percent,omitempty"`
	ElapsedSeconds int64    `json:"elapsed_seconds"`
}

func developmentSteps(operation string) (string, []string) {
	switch operation {
	case "build":
		return "building", []string{"fetch", "npm_install", "web_build", "runtime_packages", "go_build", "manifest"}
	case "preflight":
		return "backing_up", []string{"preflight"}
	case "backup":
		return "backing_up", []string{"preflight", "quiesce", "database_dump", "archive_files", "resume_writers", "archive_programs", "verify_snapshot"}
	case "prepare_backup":
		return "applying_backup", []string{"verify_snapshot", "prepare_artifacts"}
	}
	return "", nil
}

// DevelopmentStep describes a step that can be reported for an operation.
func DevelopmentStep(operation, step string) DevelopmentProgress {
	phase, steps := developmentSteps(operation)
	if i := slices.Index(steps, step); i >= 0 {
		return DevelopmentProgress{Phase: phase, Step: step, StepIndex: i + 1, StepTotal: len(steps), Steps: steps}
	}
	return DevelopmentProgress{}
}

// Progress labels can only name compiled programs and Go's public target
// components. Paths, configuration, filenames and command output are excluded.
var developmentTargetLabel = lazyre.New(`^(personad|persona-(hub|node|manager)) \((aix|android|darwin|dragonfly|freebsd|illumos|ios|js|linux|netbsd|openbsd|plan9|solaris|wasip1|windows)-(386|amd64|arm|arm64|loong64|mips|mipsle|mips64|mips64le|ppc64|ppc64le|riscv64|s390x|wasm)\)$`)

func readDevelopmentProgress(r io.Reader, operation string, report func(DevelopmentProgress)) {
	s := bufio.NewScanner(r)
	s.Buffer(make([]byte, 1024), 4096)
	for s.Scan() {
		var p DevelopmentProgress
		if json.Unmarshal(s.Bytes(), &p) != nil {
			continue
		}
		step := DevelopmentStep(operation, p.Step)
		if step.Phase == "" || p.Phase != step.Phase || p.StepIndex != step.StepIndex || p.StepTotal != step.StepTotal ||
			(p.ItemLabel != "" && (p.Step != "go_build" || !developmentTargetLabel.MatchString(p.ItemLabel))) {
			continue
		}
		if p.ElapsedSeconds < 0 || p.Percent != nil && *p.Percent > 100 {
			continue
		}
		valid := true
		for _, count := range []*int64{p.ItemDone, p.ItemTotal, p.BytesDone, p.BytesTotal, p.BytesPerSecond, p.Percent} {
			valid = valid && (count == nil || *count >= 0)
		}
		if valid {
			p.Steps = step.Steps // Only Hub-defined step names reach clients.
			report(p)
		}
	}
	if s.Err() != nil {
		// Keep consuming after an invalid oversized record so it cannot stall the helper.
		_, _ = io.Copy(io.Discard, r)
	}
}

// The adoption fence reserves the attempt, then becomes a write-ahead recovery
// journal before any live program is replaced. Incomplete older fences remain
// fail-closed: their effects cannot be inferred safely.
func DevelopmentAdoptionPath(dir string) string {
	return filepath.Join(dir, "development", "adopting.json")
}

func BeginDevelopmentAdoption(dir string, p Pending) error {
	path := DevelopmentAdoptionPath(dir)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer f.Close()
	if err = json.NewEncoder(f).Encode(p); err != nil {
		return err
	}
	if err = f.Sync(); err != nil {
		return err
	}
	syncDir(filepath.Dir(path))
	return nil
}

// PrepareDevelopmentAdoption follows BeginDevelopmentAdoption and saves every
// preimage before making the complete recovery record durable. Callers must use
// InstallPrepared afterward: Swap would overwrite the saved preimages.
func PrepareDevelopmentAdoption(dir string, p *Pending) error {
	if err := PrepareProgramRecovery(p); err != nil {
		return err
	}
	return Save(DevelopmentAdoptionPath(dir), p)
}

// PrepareProgramRecovery saves the preimages before an installer journals a replacement.
func PrepareProgramRecovery(p *Pending) error {
	p.Prev = p.Target + ".prev"
	if err := copyFile(p.Target, p.Prev); err != nil {
		return err
	}
	for i := range p.Programs {
		s := &p.Programs[i]
		if _, err := os.Stat(s.Target); errors.Is(err, os.ErrNotExist) {
			continue
		} else if err != nil {
			return err
		}
		s.Prev = s.Target + ".prev"
		if err := copyFile(s.Target, s.Prev); err != nil {
			return err
		}
	}
	p.RecoveryReady = true
	return nil
}

// InstallPrepared atomically replaces a program whose preimage is already in
// the durable adoption journal. It never overwrites the saved preimage.
func InstallPrepared(target, newBin string) error { return copyFile(newBin, target) }

// DetachDevelopmentWeb journals the rename intent before moving the override.
func DetachDevelopmentWeb(dir, web string, p *Pending) error {
	if _, err := os.Lstat(web); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	previous := filepath.Join(dir, "development", fmt.Sprintf("web-previous-%d", p.ToBuild))
	if _, err := os.Lstat(previous); !errors.Is(err, os.ErrNotExist) {
		return errors.New("previous Web recovery directory already exists")
	}
	p.Web, p.WebPrev = web, previous
	if err := Save(DevelopmentAdoptionPath(dir), p); err != nil {
		return err
	}
	if p.ControlledAttempt != "" {
		if err := Save(PendingPath(dir), p); err != nil {
			return err
		}
	}
	if err := os.Rename(web, previous); err != nil {
		return err
	}
	syncDir(filepath.Dir(web))
	syncDir(filepath.Dir(previous))
	return nil
}

// ClaimConfirmation moves pending into the existing adoption journal before resolving a controlled attempt
// or finalizing a Web adoption. A claimed record keeps confirmation recoverable across a restart.
func ClaimConfirmation(dir string) error {
	adoption := DevelopmentAdoptionPath(dir)
	if err := os.MkdirAll(filepath.Dir(adoption), 0700); err != nil {
		return err
	}
	if err := os.Rename(PendingPath(dir), adoption); err != nil {
		return err
	}
	return errors.Join(secretkey.SyncDir(filepath.Dir(adoption)), secretkey.SyncDir(dir))
}

func ClearDevelopmentAdoption(dir string, p Pending) {
	if p.Development == nil {
		return
	}
	ClearAdoption(dir, p)
}

// ClearAdoption retires only the matching installation's adoption or confirmation record.
func ClearAdoption(dir string, p Pending) {
	var fence Pending
	path := DevelopmentAdoptionPath(dir)
	if ok, err := Load(path, &fence); err != nil || !ok || fence.ToBuild != p.ToBuild {
		return
	}
	if p.Development != nil {
		if fence.Development == nil || fence.Development.Commit != p.Development.Commit ||
			fence.ControlledAttempt != "" && fence.ControlledAttempt != p.ControlledAttempt {
			return
		}
	} else if p.ControlledAttempt == "" || !fence.InstallComplete || fence.Development != nil || fence.ControlledAttempt != p.ControlledAttempt {
		return
	}
	_ = os.Remove(path)
	syncDir(filepath.Dir(path))
}

//go:embed webdev.py
var developmentHelper string

//go:embed macsign.py
var developmentMacSigner []byte

type backupFailure struct {
	Reason   string `json:"reason"`
	ExitCode int    `json:"exit_code,omitempty"`
}

func (backupFailure) Error() string { return "development backup failed" }

// DevelopmentBackupReason returns a catalog lookup code and numeric exit
// status. Only a recognized translation may be shown to the user.
func DevelopmentBackupReason(err error) (string, int) {
	var failure backupFailure
	if errors.As(err, &failure) {
		return failure.Reason, failure.ExitCode
	}
	return "", 0
}

// DevelopmentRequest runs one bounded phase in an owned private directory. Raw
// subprocess output stays in log, since tools/hooks may print private details.
func DevelopmentRequest(ctx context.Context, config *DevelopmentConfig, dir, operation string, input map[string]any, result any, resume func(), report func(DevelopmentProgress)) error {
	if config == nil {
		return errors.New("development updates are not configured")
	}
	if runtime.GOOS == "windows" {
		return errors.New("development builds require a Linux or macOS Hub")
	}
	inspection := operation == "backup_scope" || operation == "backup_entries"
	prefix := operation + "-"
	if inspection {
		// Read requests keep even their helper receipts and diagnostics out of
		// the runtime and the snapshot store.
		dir, prefix = "", "persona-"+prefix
	} else if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	work, err := os.MkdirTemp(dir, prefix)
	if err != nil {
		return err
	}
	// Build artifacts remain until the shared installer has downloaded them.
	keep := false
	defer func() {
		if !keep {
			_ = os.RemoveAll(work)
		}
	}()
	if runtime.GOOS == "darwin" && operation == "build" {
		if err := os.WriteFile(filepath.Join(work, "macsign.py"), developmentMacSigner, 0o600); err != nil {
			return err
		}
	}
	logPath := filepath.Join(dir, operation+".log")
	if inspection {
		logPath = filepath.Join(work, "inspection.log")
	} else if operation == "backup" || operation == "build" {
		info, err := os.Lstat(logPath)
		if err == nil && info.Size() > 0 {
			if err := os.Rename(logPath, filepath.Join(dir, operation+".prev.log")); err != nil {
				return err
			}
		} else if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	log, err := os.OpenFile(logPath, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer log.Close()
	if err := log.Chmod(0o600); err != nil {
		return err
	}
	if input == nil {
		input = map[string]any{}
	}
	input["operation"], input["config"], input["work"] = operation, config, work
	input["result"] = filepath.Join(work, "result.json")
	delete(input, "progress_fd")
	var reader, writer *os.File
	if phase, _ := developmentSteps(operation); report != nil && phase != "" {
		reader, writer, err = os.Pipe()
		if err != nil {
			return err
		}
		defer reader.Close()
		defer writer.Close()
		input["progress_fd"] = 3 // the first exec.Cmd.ExtraFiles descriptor
	}
	// Writer coordination is a reliable request/ack pair. Progress events
	// are optional and may be dropped if their pipe fills.
	var extraFiles []*os.File
	if writer != nil {
		extraFiles = append(extraFiles, writer)
	}
	var releaseCapture func()
	delete(input, "capture_fd")
	delete(input, "resumed_fd")
	if operation == "backup" && config.Backup.Builtin && resume != nil {
		captured, notify, err := os.Pipe()
		if err != nil {
			return err
		}
		defer captured.Close()
		defer notify.Close()
		resumed, ack, err := os.Pipe()
		if err != nil {
			return err
		}
		defer resumed.Close()
		defer ack.Close()
		input["capture_fd"], input["resumed_fd"] = 3+len(extraFiles), 4+len(extraFiles)
		extraFiles = append(extraFiles, notify, resumed)
		releaseCapture = func() {
			notify.Close()
			resumed.Close()
			var request [1]byte
			if _, err := io.ReadFull(captured, request[:]); err == nil && request[0] == 'R' {
				resume()
				_, _ = ack.Write(request[:])
			}
			ack.Close() // A helper that lost its acknowledgement cannot publish.
		}
	}
	data, err := json.Marshal(input)
	if err != nil {
		return err
	}
	limit := 45 * time.Minute
	if operation == "resolve" {
		limit = 30 * time.Second
	} else if inspection {
		limit = 2 * time.Minute
	}
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	python, err := developmentPython(ctx)
	if err != nil {
		fmt.Fprintln(log, "Development update helper not started:", err)
		return err
	}
	cmd := exec.CommandContext(ctx, python, "-c", developmentHelper)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = bytes.NewReader(data), log, log
	cmd.ExtraFiles = extraFiles
	if !inspection {
		// Interrupt lets the helper resume writers on cancellation. A killed helper
		// leaves its durable coordination marker; a later attempt fails closed.
		cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
		// Allow child-group escalation (6s) plus a fresh 60s resume deadline and
		// its own escalation, with margin for journal syncing and process exit.
		cmd.WaitDelay = 90 * time.Second
	}
	err = cmd.Start()
	if err == nil {
		var drained chan struct{}
		if writer != nil {
			_ = writer.Close()
			drained = make(chan struct{})
			go func() {
				defer close(drained)
				readDevelopmentProgress(reader, operation, report)
			}()
		}
		if releaseCapture != nil {
			releaseCapture()
		}
		err = cmd.Wait()
		if drained != nil {
			<-drained
		}
	}
	if ctx.Err() != nil {
		return ctx.Err() // The helper and its child group have exited before work is removed.
	}
	if err != nil {
		if inspection {
			return errors.New("development backup inspection failed")
		}
		if operation == "backup" || operation == "preflight" {
			var failure backupFailure
			if ok, readErr := Load(filepath.Join(work, "failure.json"), &failure); ok && readErr == nil {
				return failure
			}
		}
		return fmt.Errorf("development %s failed; inspect update/development/%s.log on the Hub", operation, operation)
	}
	data, err = os.ReadFile(filepath.Join(work, "result.json"))
	if err != nil {
		return err
	}
	err = json.Unmarshal(data, result)
	keep = err == nil && (operation == "build" || operation == "prepare_backup")
	return err
}

// developmentPythons are the interpreters the helper may run with, in order:
// python3 first, then the newest versioned name on PATH. Hosts whose system
// python3 is older than the helper needs often carry a newer one beside it.
var developmentPythons = []string{"python3", "python3.14", "python3.13", "python3.12", "python3.11"}

// developmentPythonProbe exits 0 only on Python 3.11 or later
// (docs/operations/hub-update.md, "Web development updates").
const developmentPythonProbe = "import sys; sys.exit(0 if sys.version_info >= (3, 11) else 1)"

// developmentPython is the first interpreter in developmentPythons on PATH that
// is new enough for the helper, so an old python3 fails here in one plain line
// instead of a minute into the build with a bare exception name.
func developmentPython(ctx context.Context) (string, error) {
	for _, name := range developmentPythons {
		path, err := exec.LookPath(name)
		if err != nil {
			continue
		}
		probe, cancel := context.WithTimeout(ctx, 10*time.Second)
		err = exec.CommandContext(probe, path, "-c", developmentPythonProbe).Run()
		cancel()
		if err == nil {
			return path, nil
		}
	}
	return "", i18n.Err("hub-selfupdate.err_development_python")
}

// DevelopmentNumber keeps the existing rollback marker's monotonic build identity,
// including two commits built in the same minute and an installation with build 0.
func DevelopmentNumber(current int64) int64 {
	now := time.Now().UTC()
	n, _ := strconv.ParseInt(now.Format("200601021504"), 10, 64)
	if n <= current {
		if floor, err := time.Parse("200601021504", strconv.FormatInt(current, 10)); err == nil {
			n, _ = strconv.ParseInt(floor.Add(time.Minute).Format("200601021504"), 10, 64)
		}
	}
	return n
}
