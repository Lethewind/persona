//go:build linux

package nodeupdate

import "os"

// selfCgroup is the file that names the running process's own cgroup. It is a plain string so that the fixture
// programs the tests build from testdata can set it with -ldflags -X: a fixture models a node in a user unit, whatever
// cgroup (a container, a CI runner's system service) the test itself runs in.
var selfCgroup = "/proc/self/cgroup"

// currentSystemdScope classifies the running process's own cgroup. It is a var so tests can exercise the system-level
// branch without running as root or inside a system unit.
var currentSystemdScope = func() string {
	b, err := os.ReadFile(selfCgroup)
	if err != nil {
		return systemdScopeUnknown
	}
	return classifySystemdScope(string(b))
}

// currentEuid reports the process's effective user id.
var currentEuid = os.Geteuid
