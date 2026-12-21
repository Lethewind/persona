package updateprogram

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/hubedge"
	"github.com/nwverse/persona/server/internal/update"
)

func TestAdmitEdgeSwitchClientCompatOverrideOnlyForWarning(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("candidate fixture uses a Unix shell")
	}
	t.Parallel()
	home := t.TempDir()
	bin := filepath.Join(home, "candidate")
	script := `#!/bin/sh
case "$*" in
  "upgrade check")
    printf 'client_compat_warning\n2 registered devices run apps too old for this Hub build:\n  - Old Phone (ios)\n'
    exit 1
    ;;
  "upgrade check --allow-client-incompat")
    printf 'direct_start\n2 registered devices run apps too old for this Hub build:\n  - Old Phone (ios)\n'
    exit 0
    ;;
  *)
    exit 2
    ;;
esac
`
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(home, "update")
	err := AdmitEdgeSwitch(t.Context(), dir, hubedge.Msg{Binary: bin, Kind: hubedge.KindDeploy})
	if err == nil || err.Error() != "client_compat_warning: 2 registered devices run apps too old for this Hub build" {
		t.Fatalf("default admission err = %v, want client_compat_warning summary without raw device lines", err)
	}
	if err := AdmitEdgeSwitch(t.Context(), dir, hubedge.Msg{Binary: bin, Kind: hubedge.KindDeploy, AllowClientIncompat: true}); err != nil {
		t.Fatalf("allow-client-incompat admission refused warning: %v", err)
	}

	// Bare single-line warning keeps the code without a trailing colon.
	bareBin := filepath.Join(home, "candidate-bare")
	if err := os.WriteFile(bareBin, []byte("#!/bin/sh\nprintf 'client_compat_warning\\n'\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := AdmitEdgeSwitch(t.Context(), dir, hubedge.Msg{Binary: bareBin, Kind: hubedge.KindDeploy}); err == nil || err.Error() != "client_compat_warning" {
		t.Fatalf("bare warning err = %v, want bare client_compat_warning", err)
	}

	// Non-warning verdicts remain blocked even when AllowClientIncompat is set.
	for _, verdict := range []string{
		"recovery_blocked: finish recovery first",
		"requires_controlled_update: use controlled update",
		"incompatible: database generation unsupported",
		"unknown: PostgreSQL unavailable",
	} {
		t.Run(verdict, func(t *testing.T) {
			blockedBin := filepath.Join(t.TempDir(), "candidate")
			body := "#!/bin/sh\n[ \"$*\" = 'upgrade check --allow-client-incompat' ] || exit 2\nprintf '%s\\n' '" + verdict + "'\nexit 1\n"
			if err := os.WriteFile(blockedBin, []byte(body), 0o700); err != nil {
				t.Fatal(err)
			}
			err := AdmitEdgeSwitch(t.Context(), dir, hubedge.Msg{Binary: blockedBin, Kind: hubedge.KindDeploy, AllowClientIncompat: true})
			if err == nil || !strings.Contains(err.Error(), verdict) {
				t.Fatalf("allow-client-incompat bypassed %q: %v", verdict, err)
			}
		})
	}

	// Nonzero exit with direct_start output must still fail closed.
	t.Run("nonzero_direct_start", func(t *testing.T) {
		badBin := filepath.Join(t.TempDir(), "candidate")
		if err := os.WriteFile(badBin, []byte("#!/bin/sh\nprintf 'direct_start\\n'\nexit 1\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := AdmitEdgeSwitch(t.Context(), dir, hubedge.Msg{Binary: badBin, Kind: hubedge.KindDeploy, AllowClientIncompat: true}); err == nil {
			t.Fatal("nonzero direct_start was admitted")
		}
	})
}

func TestAdmitDirectSwitchFormattingAndLegacyCandidateFallback(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("candidate fixture uses a Unix shell")
	}
	t.Parallel()
	home := t.TempDir()

	// CRLF output: direct_start passes and warning summary strips CR + zh-Hans fullwidth colon + neutralizes ESC.
	crlfOK := filepath.Join(home, "crlf-ok")
	if err := os.WriteFile(crlfOK, []byte("#!/bin/sh\nprintf 'direct_start\\r\\n1 device\\r\\n'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := AdmitDirectSwitchAt(t.Context(), home, crlfOK, true); err != nil {
		t.Fatalf("CRLF direct_start refused: %v", err)
	}

	zhESC := filepath.Join(home, "zh-esc")
	if err := os.WriteFile(zhESC, []byte("#!/bin/sh\nprintf 'client_compat_warning\\r\\n有 1 台\\033[31m设备版本过低：\\r\\n  - Phone\\r\\n'\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	err := AdmitDirectSwitchAt(t.Context(), home, zhESC, false)
	wantZH := "client_compat_warning: 有 1 台<ESC>[31m设备版本过低"
	if err == nil || err.Error() != wantZH {
		t.Fatalf("zh-Hans CRLF+ESC err = %q, want %q", err, wantZH)
	}

	// Missing summary line followed by an indented device line must not promote the device line as the reason.
	indentedOnly := filepath.Join(home, "indented-only")
	if err := os.WriteFile(indentedOnly, []byte("#!/bin/sh\nprintf 'client_compat_warning\\n  - Secret Device (ios)\\n'\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	err = AdmitDirectSwitchAt(t.Context(), home, indentedOnly, false)
	if err == nil || err.Error() != "client_compat_warning" {
		t.Fatalf("indented-only err = %q, want bare client_compat_warning", err)
	}

	// Pre-#35813 candidate rejects `--allow-client-incompat` with exit 2 and bare usage on stderr: retry bare check.
	legacyBin := filepath.Join(home, "legacy-candidate")
	legacyScript := `#!/bin/sh
if [ "$*" = "upgrade check" ]; then
  printf 'direct_start\n'
  exit 0
fi
printf 'usage: personad upgrade check\n' >&2
exit 2
`
	if err := os.WriteFile(legacyBin, []byte(legacyScript), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := AdmitDirectSwitchAt(t.Context(), home, legacyBin, true); err != nil {
		t.Fatalf("pre-#35813 candidate fallback failed: %v", err)
	}

	// Unrelated exit 2 without upgrade-check usage must NOT retry and must fail closed.
	brokenBin := filepath.Join(home, "broken-exit2")
	brokenScript := `#!/bin/sh
if [ "$*" = "upgrade check" ]; then
  printf 'direct_start\n'
  exit 0
fi
printf 'internal error\n' >&2
exit 2
`
	if err := os.WriteFile(brokenBin, []byte(brokenScript), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := AdmitDirectSwitchAt(t.Context(), home, brokenBin, true); err == nil {
		t.Fatal("unrelated exit 2 was retried and admitted")
	}
}

func TestAdmitDirectSwitchOverrideRespectsUnfinishedAdoptionFence(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, "update")
	adoption := update.DevelopmentAdoptionPath(dir)
	receipt := update.Pending{ToBuild: 2, InstallComplete: true, Development: &update.DevelopmentCandidate{}}
	if err := update.Save(adoption, receipt); err != nil {
		t.Fatal(err)
	}
	binary := filepath.Join(home, "nonexistent-candidate")
	for _, err := range []error{
		AdmitDirectSwitchAt(t.Context(), home, binary, true),
		AdmitEdgeSwitch(t.Context(), dir, hubedge.Msg{Kind: hubedge.KindDeploy, Binary: binary, AllowClientIncompat: true}),
	} {
		if err == nil || !strings.HasPrefix(err.Error(), BlockedRecovery.Code) || !strings.Contains(err.Error(), adoption) {
			t.Fatalf("allow-client-incompat bypassed unfinished adoption fence: %v", err)
		}
	}
}
