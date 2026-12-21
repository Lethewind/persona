package node

import (
	"cmp"
	"io"
	"os"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/agentexec/agy/profile"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/shellcmd"
)

// Managed Antigravity profile registry constants and the thin node-side adapter.
// The registry format, validation, home preparation, login/status and remove
// state machine live in agentexec/agy/profile; the node root keeps the
// *Node launch wiring and injects the local socket drain and CLI finder.

const (
	agyProfileDir      = profile.Dir
	agyProfileRegistry = profile.Registry
	agyProfileSource   = proto.AgyProfileSource
	agyProfilePrefix   = profile.Prefix
)

// agyProfile is the registered profile record. The leaf owns the shape; the
// alias keeps the root call sites and white-box tests on the old name.
type agyProfile = profile.Profile

func init() {
	// The leaf's remove/login flows call back into this node's platform seams.
	profile.LocalDrain = drainLocalAgyProfile
	profile.FindExecutable = findAgyExecutable
}

func validAgyProfileID(id string) bool { return profile.ValidID(id) }

func validAgyProfileName(name string) bool { return profile.ValidName(name) }

func validNodeLauncherName(name string) bool {
	id, isProfile := strings.CutPrefix(name, agyProfilePrefix)
	if isProfile {
		return validAgyProfileID(id)
	}
	return shellcmd.NameRe.MatchString(name)
}

func agyProfileScope(id string) string { return profile.Scope(id) }

func openAgyProfileRegistry(home string, create bool) (*os.Root, error) {
	return profile.OpenRegistry(home, create)
}

func readAgyProfiles(root *os.Root) ([]agyProfile, error) {
	return profile.ReadRegistry(root)
}

func writeAgyProfiles(root *os.Root, profiles []agyProfile) error {
	return profile.WriteRegistry(root, profiles)
}

func writeAgyProfileFile(root *os.Root, name string, value any) error {
	return profile.WriteFile(root, name, value)
}

func lockAgyProfiles(root *os.Root, name string) (*os.File, error) {
	return profile.LockRegistry(root, name)
}

func loadAgyProfiles(home string) ([]agyProfile, error) {
	return profile.Load(home)
}

// AddAgyProfile registers a profile and prepares its private HOME.
func AddAgyProfile(home, id, name string, priority int) error {
	return profile.AddAgyProfile(home, id, name, priority)
}

// RemoveAgyProfile unregisters a profile. Purge also removes its local data.
func RemoveAgyProfile(home, id string, purge bool) error {
	return profile.Remove(home, id, purge)
}

func removeAgyProfile(home, id string, drain func(string) error, cleanup func(*os.Root, string) error, allowUnregistered bool) error {
	return profile.RemoveWith(home, id, drain, cleanup, allowUnregistered)
}

// WriteAgyProfileStatus writes registry metadata and a digest of the sign-in for one or all profiles.
func WriteAgyProfileStatus(home, id string, asJSON bool, out io.Writer) error {
	return profile.WriteStatus(home, id, asJSON, out)
}

// withAgyProfileLaunchers replaces any native agy@ launchers with enabled
// managed profiles, sorted by priority then id.
func (n *Node) withAgyProfileLaunchers(list []proto.Launcher) []proto.Launcher {
	profiles, err := loadAgyProfiles(n.home)
	if err != nil || len(profiles) == 0 {
		return list
	}
	slices.SortFunc(profiles, func(a, b agyProfile) int {
		return cmp.Or(cmp.Compare(a.Priority, b.Priority), cmp.Compare(a.ID, b.ID))
	})
	out := slices.DeleteFunc(slices.Clone(list), func(l proto.Launcher) bool {
		return strings.HasPrefix(l.Name, agyProfilePrefix)
	})
	canEnforceReadonly := n.runtimes != nil && n.runtimes.supportsEnforcedReadonly(agyAgent)
	for _, p := range profiles {
		if p.Enabled {
			out = append(out, proto.Launcher{
				Name: agyProfilePrefix + p.ID, Agent: agyAgent, Source: agyProfileSource,
				DisplayName: p.DisplayName, ProfileID: proto.AgyProfileID(p.ID), IsolationMode: "file",
				QuotaScope: agyProfileScope(p.ID), Assistant: true, SupervisionPolicy: true, ModelRun: true,
				EnforceReadonly: canEnforceReadonly,
			})
		}
	}
	return out
}
