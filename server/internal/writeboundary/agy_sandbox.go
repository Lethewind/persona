package writeboundary

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/writeboundary/ossandbox"
)

// AgyReadonlySandboxSupported reports whether the host OS can enforce an Antigravity write sandbox.
func AgyReadonlySandboxSupported() bool {
	if !ossandbox.Supported() {
		return false
	}
	probeDir, err := os.MkdirTemp("", "persona-agy-ro-probe-*")
	if err != nil {
		return false
	}
	defer func() { _ = os.RemoveAll(probeDir) }()
	cmd, err := ossandbox.Prefix("/bin/true", []string{probeDir})
	return err == nil && len(cmd) > 0
}

// AgyChannelExtraDirs extracts writable Antigravity profile directories from a channel env map.
func AgyChannelExtraDirs(env map[string]string) []string {
	if cfgDir := strings.TrimSpace(env["ANTIGRAVITY_CLI_CONFIG_DIR"]); cfgDir != "" {
		return []string{cfgDir}
	}
	return nil
}

// AgyReadonlySandboxPrefix builds an OS write-denial sandbox prefix for an Antigravity companion
// running an enforced read-only dispatch: only Persona's private agy state dirs and an out-of-workspace
// temp dir are writable.
func AgyReadonlySandboxPrefix(bin, dir, home string, agyDirs, extra []string) ([]string, error) {
	if !ossandbox.Supported() {
		return nil, errors.New("Antigravity read-only sandbox is unavailable on this host")
	}
	tmp := ""
	switch {
	case dir != "":
		tmp = filepath.Join(dir, "agy-readonly-tmp")
	case home != "":
		tmp = filepath.Join(home, ".persona", "agy-readonly-tmp")
	default:
		var err error
		tmp, err = os.MkdirTemp("", "persona-agy-readonly-tmp-*")
		if err != nil {
			return nil, fmt.Errorf("prepare Antigravity read-only temp dir: %w", err)
		}
	}
	roots := append(append([]string{}, agyDirs...), tmp)
	for _, extraDir := range extra {
		if expanded := proto.ExpandHome(strings.TrimSpace(extraDir), home); expanded != "" && filepath.IsAbs(expanded) {
			roots = append(roots, filepath.Clean(expanded))
		}
	}
	canonical := CanonicalRoots(home, roots)
	if len(canonical) == 0 {
		return nil, errors.New("Antigravity read-only sandbox has no state directories")
	}
	for _, root := range canonical {
		if err := os.MkdirAll(root, 0o700); err != nil {
			return nil, fmt.Errorf("prepare Antigravity read-only sandbox: %w", err)
		}
	}
	canonicalTmp := tmp
	if realTmp, err := filepath.EvalSymlinks(tmp); err == nil && filepath.IsAbs(realTmp) {
		canonicalTmp = realTmp
	}
	prefix, err := ossandbox.Prefix(bin, canonical)
	if err != nil {
		return nil, err
	}
	return append([]string{"/usr/bin/env", "TMPDIR=" + canonicalTmp}, prefix...), nil
}
