package hub

import (
	"github.com/nwverse/persona/server/internal/hub/updateprogram"
	"github.com/nwverse/persona/server/internal/update"
)

// Service discovery and program-replacement rules now live in hub/updateprogram (services.go and paths.go). The
// root keeps the *updater-bound adapter and the lowercase seam names the remaining root call sites and tests use.

type (
	serviceFinder = updateprogram.Finder
	unitScope     = updateprogram.UnitScope
	unitFile      = updateprogram.UnitFile
)

// systemServices builds the machine's default service finder.
func systemServices() serviceFinder { return updateprogram.SystemServices() }

func sortedKeys[V any](m map[string]V) []string { return updateprogram.SortedKeys(m) }

func unitPrograms(file string, dropins []string, home string) []string {
	return updateprogram.UnitPrograms(file, dropins, home)
}

func homePath(p, home string) string { return updateprogram.HomePath(p, home) }

// readLaunchdJob reads a launchd property list (XML or binary plist via plutil) into the root's shared plistJob
// alias that setup_service.go and the local-node adapters read.
func readLaunchdJob(file string) (plistJob, bool) { return updateprogram.ReadLaunchdJob(file) }

// unreplaced is why release m must not be installed over target, or nil.
func unreplaced(m *update.Manifest, target, self string, services serviceFinder) error {
	return updateprogram.Unreplaced(m, target, self, services)
}

// unreplaced is unreplaced for this hub, nil for a release that is not newer (not installed anyway) and when the hub
// does not know where it runs from (the update fails on that itself).
func (u *updater) unreplaced(m *update.Manifest) error {
	if !u.h.build.Newer(m.Build) {
		return nil
	}
	target, err := u.target()
	if err != nil {
		return nil
	}
	self, _ := u.self()
	return unreplaced(m, target, self, u.services)
}
