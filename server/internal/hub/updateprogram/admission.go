package updateprogram

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/clitext"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/hubedge"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/update"
	installupgrade "github.com/nwverse/persona/server/internal/upgrade"
)

// InstallState reads the controlled-install journal rooted at the directory above the update dir.
func InstallState(dir string) installupgrade.InstallState {
	return installupgrade.InstallStateAt(filepath.Dir(dir))
}

// ErrUpgradeRecovery is the localized recovery-blocked error shared by triggers.
var ErrUpgradeRecovery = i18n.Err("hub-selfupdate.broadcast_recovery")

// MatchesAttempt reports whether pending belongs to the install status's controlled attempt.
func MatchesAttempt(status installupgrade.InstallStatus, p update.Pending) bool {
	return p.ControlledAttempt != "" && p.ControlledAttempt == status.AttemptID().String()
}

// LoadAdoption reads the development adoption receipt when it owns a completed controlled install.
func LoadAdoption(dir string) (update.Pending, bool) {
	var p update.Pending
	ok, err := update.Load(update.DevelopmentAdoptionPath(dir), &p)
	return p, err == nil && ok && (p.Development != nil || p.ControlledAttempt != "" && p.InstallComplete)
}

// CommittedHubCandidate returns the pending receipt for a committed cutover status.
func CommittedHubCandidate(dir string, status installupgrade.InstallStatus) (update.Pending, bool) {
	var p update.Pending
	if ok, err := update.Load(update.PendingPath(dir), &p); err == nil && ok && MatchesCutoverCandidate(status, p) {
		return p, true
	}
	p, ok := LoadAdoption(dir)
	return p, ok && p.InstallComplete && MatchesCutoverCandidate(status, p)
}

// MatchesCutoverCandidate reports whether the pending receipt matches the attempt and its cutover build intent.
func MatchesCutoverCandidate(status installupgrade.InstallStatus, p update.Pending) bool {
	return MatchesAttempt(status, p) && status.Intent().IsCutoverBuild(p.ToBuild)
}

// AdoptionUnresolved reports whether a development adoption receipt still exists.
func AdoptionUnresolved(dir string) bool {
	_, err := os.Lstat(update.DevelopmentAdoptionPath(dir))
	return !errors.Is(err, os.ErrNotExist)
}

// UnfinishedInstall reads the same admission fence for direct switch and deploy. A retained adoption receipt owns
// its preimages and staged files until confirmation cleanup completes.
func UnfinishedInstall(dir string) string {
	store := InstallState(dir)
	if status, err := store.Inspect(); err != nil || status.Phase() != installupgrade.NoAttempt() {
		return store.DiagnosticPath()
	}
	if AdoptionUnresolved(dir) {
		return update.DevelopmentAdoptionPath(dir)
	}
	return ""
}

// EdgeStartAdmission is the result of admitting an Edge start of binary at build.
type edgeStartAdmission struct {
	Controlled bool
}

// AdmitEdgeStart decides whether the Edge may start binary against the install journal. The only program allowed to
// start from a prepared attempt is the staged switch's bound candidate; an ordinary start uses just the install
// journal's absent-directory probe.
func AdmitEdgeStart(dir, binary string, build int64) (controlled bool, err error) {
	status, err := InstallState(dir).Inspect()
	if err != nil {
		return false, err
	}
	switch status.Phase() {
	case installupgrade.NoAttempt():
		return false, nil
	case installupgrade.Committed():
		if p, ok := CommittedHubCandidate(dir, status); ok && p.RunPath() == binary && (build == 0 || build == p.ToBuild) {
			return false, nil
		}
	case installupgrade.Prepared(), installupgrade.Quiesced(), installupgrade.RollingBack():
		var p update.Pending
		ok, err := update.Load(update.PendingPath(dir), &p)
		if err == nil && ok && MatchesAttempt(status, p) && p.RunPath() == binary && (build == 0 || p.ToBuild == build) &&
			(status.Intent().Cutover().Empty() || build == 0 || p.ControlledReady && status.Phase() != installupgrade.RollingBack()) {
			return status.Phase() == installupgrade.Quiesced() && !status.Intent().Cutover().Empty() && p.ControlledReady, nil
		}
	}
	return false, installupgrade.ErrInstallState
}

// AdmitEdgeSwitch admits an Edge update/deploy/rollback message.
func AdmitEdgeSwitch(ctx context.Context, dir string, m hubedge.Msg) error {
	if m.Kind == hubedge.KindUpdate && m.Expect != 0 {
		_, err := AdmitEdgeStart(dir, m.Binary, m.Expect)
		return err
	}
	if m.Kind == hubedge.KindDeploy {
		return AdmitDirectSwitchAt(ctx, filepath.Dir(dir), m.Binary, m.AllowClientIncompat)
	}
	status, err := InstallState(dir).Inspect()
	if err != nil {
		return err
	}
	if status.Phase() != installupgrade.NoAttempt() {
		return installupgrade.ErrInstallState
	}
	return nil
}

// ClaimEdgeRollback reads the verdict before the Edge can stop a candidate. A claim on the matching attempt
// excludes a concurrent may_commit transition between this check and the signal to the process.
func ClaimEdgeRollback(dir string, build int64, controlled bool) error {
	store := InstallState(dir)
	status, err := store.Inspect()
	if err != nil || status.BlocksRollback() {
		return errors.Join(installupgrade.ErrInstallState, err)
	}
	if status.Phase() == installupgrade.NoAttempt() && !controlled {
		return nil
	}
	if !status.Intent().IsCutoverBuild(build) {
		return installupgrade.ErrInstallState
	}
	verdict, err := store.ClaimRollback(status.AttemptID())
	if err != nil || verdict != installupgrade.PreviousProgramRollback() {
		return errors.Join(installupgrade.ErrInstallState, err)
	}
	return nil
}

// AdmitDirectSwitch is the CLI entry: it protects an operator using a new CLI against an Edge started by an older
// build, reading the installation's update directory from the current home.
func AdmitDirectSwitch(ctx context.Context, binary string, allowClientIncompat bool) error {
	return AdmitDirectSwitchAt(ctx, filepath.Dir(update.Dir()), binary, allowClientIncompat)
}

// AdmitDirectSwitchAt runs the direct-switch admission against an explicit home directory.
func AdmitDirectSwitchAt(ctx context.Context, home, binary string, allowClientIncompat bool) error {
	if path := UnfinishedInstall(filepath.Join(home, "update")); path != "" {
		return fmt.Errorf("%s: %s", BlockedRecovery.Code, i18n.T(i18n.Terminal(), "upgrade-recovery.check_journal", i18n.Args{"path": path}))
	}
	ctx, cancel := context.WithTimeout(ctx, UpgradeCheckLimit+time.Second)
	defer cancel()
	runCheck := func(args ...string) ([]byte, error) {
		cmd := exec.CommandContext(ctx, binary, args...)
		cmd.Env = append(os.Environ(), "PERSONA_HOME="+home)
		cmd.WaitDelay = time.Second
		return cmd.Output()
	}
	var out []byte
	var err error
	if allowClientIncompat {
		out, err = runCheck("upgrade", "check", "--allow-client-incompat")
		// Older candidates predating --allow-client-incompat reject the flag with exit 2 and bare usage on stderr.
		// Retry once with strict bare `upgrade check`; any build with client-compat enforcement still fails closed.
		var ee *exec.ExitError
		if errors.As(err, &ee) && ee.ExitCode() == 2 && len(strings.TrimSpace(string(out))) == 0 && strings.Contains(string(ee.Stderr), "upgrade check") {
			out, err = runCheck("upgrade", "check")
		}
	} else {
		out, err = runCheck("upgrade", "check")
	}
	// The client-compat verdict prints its code on the first line followed by the device list; read just that line.
	first, rest, _ := strings.Cut(strings.TrimSpace(string(out)), "\n")
	first = strings.TrimRight(first, "\r")
	if err == nil && first == DirectStart.Code {
		return nil
	}
	verdict, reason, _ := strings.Cut(first, ": ")
	switch verdict {
	case ControlledUpdate.Code, IncompatibleStart.Code, BlockedRecovery.Code, UnknownStart.Code, ClientCompatWarning.Code:
		if reason == "" && verdict == ClientCompatWarning.Code {
			if summary, _, _ := strings.Cut(rest, "\n"); summary != "" {
				summary = strings.TrimRight(summary, "\r")
				if strings.TrimSpace(summary) != "" && !strings.HasPrefix(summary, " ") && !strings.HasPrefix(summary, "\t") {
					reason = strings.TrimSuffix(strings.TrimSuffix(strings.TrimSpace(summary), ":"), "：") // i18n-ignore: matched, the colon ending a zh-Hans candidate's summary line
				}
			}
		}
		if reason == "" {
			return fmt.Errorf("%s", verdict)
		}
		return fmt.Errorf("%s: %s", verdict, clitext.Inert(reason))
	default:
		return i18n.Err("upgrade-recovery.check_candidate")
	}
}

// ClientIncompatibility maps a client build/protocol pair to the HTTP code and localized error.
func ClientIncompatibility(minAppBuild, minClientProtocol int, client BuildInfo) (string, error) {
	policy := installupgrade.HubPolicy{}.WithClientFloors(minAppBuild, minClientProtocol)
	result := policy.CheckClient(proto.Protocol, client.Build, client.ClientProtocol, client.MinHubProtocol, installupgrade.ApplyAppBuildFloor(client.Platform))
	var code string
	switch result {
	case installupgrade.ClientCompatible():
		return "", nil
	case installupgrade.HubTooOld():
		code = compat.CodeHubTooOld
	default:
		code = compat.CodeAppTooOld
	}
	// The CLI is a program, not the Persona app, so it receives command-line-specific wording.
	return code, i18n.Err(compat.TooOldMessageKey(code, client.Platform))
}

// BuildInfo is the client version vocabulary the incompatibility rule reads.
type buildInfo struct {
	Platform       string
	Build          int
	ClientProtocol int
	MinHubProtocol int
}

// Exported aliases to the unexported admission/build shapes.
type (
	EdgeStartAdmission = edgeStartAdmission
	BuildInfo          = buildInfo
)
