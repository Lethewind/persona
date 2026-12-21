package updateprogram

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/update"
)

// What runs the programs a self-update swaps beside personad (docs/operations/hub-update.md "Programs swapped
// together"). A release without one of them for this platform leaves that file as it was. A service that runs it would
// go on starting the old build beside the new personad, so the hub does not install such a release (unreplaced). When
// nothing runs it, the update goes ahead and leaves the old file.

// UnitScope is the directories one systemd manager (the user's or the machine's) loads units from, the one whose unit
// wins over a unit of the same name first.
type UnitScope struct {
	user bool
	dirs []string
}

// NewUnitScope builds a systemd scope.
func NewUnitScope(user bool, dirs ...string) UnitScope { return UnitScope{user: user, dirs: dirs} }

// User reports whether this is the user's systemd manager.
func (s UnitScope) User() bool { return s.user }

// Dirs returns the scope's unit directories in precedence order.
func (s UnitScope) Dirs() []string { return s.dirs }

// Finder looks for what runs a program: the systemd units of each scope and the launchd property lists in plists,
// and the systemd unit this process runs in (unit). home is what %h stands for. state says whether systemd runs a
// unit (enabled, or active now); known is false when systemd cannot be asked, and the unit then counts. The tests
// replace the hooks. Every field is unexported so the application package introduces no exported-field record;
// NewFinder builds it and the root adapts the hooks through WithState.
type Finder struct {
	scopes []UnitScope
	plists []string
	home   string
	unit   func() (name string, user bool)
	state  func(user bool, name string) (on, known bool)
}

// NewFinder builds a service finder over the given scopes, launchd directories and home. The cgroup and
// systemd-state probes stay nil so callers (and white-box tests) inject them; a nil state probe counts every unit
// as running, matching the historical literal construction. SystemServices installs the real probes.
func NewFinder(home string, scopes []UnitScope, plists []string) Finder {
	return Finder{scopes: scopes, plists: plists, home: home}
}

// WithUnit returns a copy whose own-unit probe is unit (tests).
func (f Finder) WithUnit(unit func() (string, bool)) Finder { f.unit = unit; return f }

// WithState returns a copy whose systemd-state probe is state (tests).
func (f Finder) WithState(state func(user bool, name string) (on, known bool)) Finder {
	f.state = state
	return f
}

// Scopes returns the systemd scopes in precedence order.
func (f Finder) Scopes() []UnitScope { return f.scopes }

// Plists returns the launchd directories.
func (f Finder) Plists() []string { return f.plists }

// Home returns the home directory behind %h and ~.
func (f Finder) Home() string { return f.home }

// SystemServices looks where the hub's setup, hub-systemd.sh, packages and an administrator put services: the user's
// systemd units and the machine's, or the user's launchd agents and the machine's agents and daemons.
func SystemServices() Finder {
	home, _ := os.UserHomeDir()
	f := NewFinder(home, nil, nil)
	f.unit, f.state = OwnUnit, SystemdState
	switch runtime.GOOS {
	case "linux":
		config, data := os.Getenv("XDG_CONFIG_HOME"), os.Getenv("XDG_DATA_HOME")
		if config == "" {
			config = filepath.Join(home, ".config")
		}
		if data == "" {
			data = filepath.Join(home, ".local", "share")
		}
		f.scopes = []UnitScope{
			NewUnitScope(true, filepath.Join(config, "systemd", "user"), "/etc/systemd/user", filepath.Join(data, "systemd", "user"), "/usr/lib/systemd/user"),
			NewUnitScope(false, "/etc/systemd/system", "/usr/lib/systemd/system"),
		}
	case "darwin":
		f.plists = []string{filepath.Join(home, "Library", "LaunchAgents"), "/Library/LaunchAgents", "/Library/LaunchDaemons"}
	}
	return f
}

// OwnUnit is the systemd service this process runs in, from its cgroup ("…/personad.service"); "" when it runs in
// none (started by hand, from a login session or a terminal).
func OwnUnit() (string, bool) {
	b, err := os.ReadFile("/proc/self/cgroup")
	if err != nil {
		return "", false
	}
	return CgroupUnit(string(b))
}

// CgroupUnit is the systemd service in a /proc/<pid>/cgroup (cgroup v1 or v2), "" when there is none; user says it
// is one of the user's own units (under user@<uid>.service).
func CgroupUnit(cgroup string) (name string, user bool) {
	for _, line := range strings.Split(strings.TrimSpace(cgroup), "\n") {
		parts := strings.SplitN(line, ":", 3)
		if len(parts) != 3 {
			continue
		}
		name := filepath.Base(parts[2])
		if strings.HasSuffix(name, ".service") && !strings.HasPrefix(name, "user@") {
			return name, strings.Contains(parts[2], "/user@")
		}
	}
	return "", false
}

// SystemdState asks systemd whether it runs a unit: on when the unit is enabled (or static, generated…: started without
// being asked for) or active now; known is false when systemctl does not answer (no user manager to ask, say).
func SystemdState(user bool, name string) (on, known bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	args := []string{"show", "-p", "UnitFileState", "-p", "ActiveState", "--", name}
	if user {
		args = append([]string{"--user"}, args...)
	}
	out, err := exec.CommandContext(ctx, "systemctl", args...).Output()
	if err != nil {
		return false, false
	}
	return UnitOn(string(out))
}

// UnitOn reads `systemctl show -p UnitFileState -p ActiveState`.
func UnitOn(show string) (on, known bool) {
	props := map[string]string{}
	for _, line := range strings.Split(show, "\n") {
		if k, v, ok := strings.Cut(strings.TrimSpace(line), "="); ok {
			props[k] = v
		}
	}
	file, okFile := props["UnitFileState"]
	active, okActive := props["ActiveState"]
	if !okFile && !okActive {
		return false, false
	}
	switch file {
	case "enabled", "enabled-runtime", "static", "alias", "indirect", "generated", "transient":
		return true, true
	}
	switch active {
	case "active", "activating", "reloading", "refreshing", "deactivating":
		return true, true
	}
	return false, true
}

// UnitFile is a service as systemd loads it: the file from the first directory of its scope that has one by its name,
// then its drop-ins (<name>.d/*.conf from every directory of the scope; of two with the same file name, the first
// directory's) in file-name order.
type UnitFile struct {
	path    string
	dropins []string
}

// Path returns the unit file path.
func (u UnitFile) Path() string { return u.path }

// Dropins returns the ordered drop-in paths.
func (u UnitFile) Dropins() []string { return u.dropins }

// Units are the scope's services by name.
func (s UnitScope) Units() map[string]UnitFile {
	units := map[string]UnitFile{}
	for _, dir := range s.dirs {
		entries, _ := os.ReadDir(dir)
		for _, e := range entries {
			if name := e.Name(); strings.HasSuffix(name, ".service") && !e.IsDir() {
				if _, ok := units[name]; !ok {
					units[name] = UnitFile{path: filepath.Join(dir, name)}
				}
			}
		}
	}
	for name, u := range units {
		byName := map[string]string{}
		for _, dir := range s.dirs {
			entries, _ := os.ReadDir(filepath.Join(dir, name+".d"))
			for _, e := range entries {
				if _, ok := byName[e.Name()]; !ok && strings.HasSuffix(e.Name(), ".conf") {
					byName[e.Name()] = filepath.Join(dir, name+".d", e.Name())
				}
			}
		}
		for _, conf := range SortedKeys(byName) {
			u.dropins = append(u.dropins, byName[conf])
		}
		units[name] = u
	}
	return units
}

// Runs says whether the unit's program is one of programs (resolved paths).
func (u UnitFile) Runs(home string, programs ...string) bool {
	for _, p := range UnitPrograms(u.path, u.dropins, home) {
		for _, want := range programs {
			if ResolvePath(p) == want {
				return true
			}
		}
	}
	return false
}

// Running is what runs the program at path:
//   - a systemd unit whose program it is, one systemd runs (counts);
//   - a launchd job whose program it is, unless it says Disabled;
//   - the unit this process runs in, when this process is that program and the unit's own program is it or target (a
//     hub switched to it inside a unit that runs personad). In any other unit (a terminal multiplexer's, systemd-run's)
//     it was started by hand.
//
// ok is false when nothing does.
func (f Finder) Running(path, self, target string) (by string, ok bool) {
	want := ResolvePath(path)
	units := make([]map[string]UnitFile, len(f.scopes))
	for i, s := range f.scopes {
		units[i] = s.Units()
	}
	if self != "" && ResolvePath(self) == want && f.unit != nil {
		if name, user := f.unit(); name != "" {
			for i, s := range f.scopes {
				if u, ok := units[i][name]; ok && s.user == user && u.Runs(f.home, want, ResolvePath(target)) {
					return u.path, true
				}
			}
		}
	}
	for i, s := range f.scopes {
		for _, name := range SortedKeys(units[i]) {
			if u := units[i][name]; u.Runs(f.home, want) && f.Counts(s.user, name) {
				return u.path, true
			}
		}
	}
	for _, dir := range f.plists {
		entries, _ := os.ReadDir(dir)
		for _, e := range entries {
			if filepath.Ext(e.Name()) != ".plist" {
				continue
			}
			file := filepath.Join(dir, e.Name())
			if job, ok := ReadLaunchdJob(file); ok && !job.disabled && len(job.args) > 0 &&
				ResolvePath(HomePath(strings.TrimSpace(job.args[0]), f.home)) == want {
				return file, true
			}
		}
	}
	return "", false
}

// Counts says whether systemd runs a unit, or cannot say.
func (f Finder) Counts(user bool, name string) bool {
	if f.state == nil {
		return true
	}
	on, known := f.state(user, name)
	return on || !known
}

// UnitPrograms are the programs a systemd unit starts: the first word of each ExecStart in its [Service] (key and value
// trimmed), the drop-ins read after the unit file, where an empty ExecStart= clears the ones before (systemd's order).
// hub-systemd.sh reads a unit the same way (unit_program; scripts/test/test_hub_switch_deploy.py runs it over
// testdata/exec_start.json, as TestExecProgramFromFixture does here).
func UnitPrograms(file string, dropins []string, home string) []string {
	starts := UnitExecStarts(file, dropins)
	programs := make([]string, 0, len(starts))
	for _, s := range starts {
		if p := ExecProgram(s, home); p != "" {
			programs = append(programs, p)
		}
	}
	return programs
}

func UnitExecStarts(file string, dropins []string) []string {
	var starts []string
	for _, path := range append([]string{file}, dropins...) {
		b, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		section := ""
		for _, line := range strings.Split(strings.ReplaceAll(string(b), "\\\n", " "), "\n") {
			line = strings.TrimSpace(line)
			if strings.HasPrefix(line, "[") {
				section = line
				continue
			}
			key, value, ok := strings.Cut(line, "=")
			if !ok || section != "[Service]" || strings.TrimSpace(key) != "ExecStart" {
				continue
			}
			if value = strings.TrimSpace(value); value == "" {
				starts = nil
			} else {
				starts = append(starts, value)
			}
		}
	}
	return starts
}

// ExecProgram is the first word of an ExecStart value, unquoted, with the specifiers systemd replaces in a path (%h,
// %%, $$); "" when that is not an absolute path (systemd looks a bare name up in PATH, and does not expand ~).
func ExecProgram(value, home string) string {
	value = strings.TrimLeft(value, "-@:+!")
	var word string
	if q := value[:min(len(value), 1)]; q == `"` || q == "'" {
		var b strings.Builder
		for i := 1; i < len(value) && value[i] != q[0]; i++ {
			if value[i] == '\\' && i+1 < len(value) {
				i++
			}
			b.WriteByte(value[i])
		}
		word = b.String()
	} else if fields := strings.Fields(value); len(fields) > 0 {
		word = fields[0]
	}
	word = strings.NewReplacer("%%", "%", "%h", home, "$$", "$").Replace(word)
	if !strings.HasPrefix(word, "/") {
		return ""
	}
	return word
}

// Unreplaced is why release m must not be installed over target, or nil: a split program (update.SplitPrograms) is
// beside target, m has no build of it for this platform, and a service runs it (Finder.Running). self is the program
// this hub runs as.
func Unreplaced(m *update.Manifest, target, self string, services Finder) error {
	plat := runtime.GOOS + "-" + runtime.GOARCH
	for _, name := range update.SplitPrograms {
		if _, ok := m.Programs[name][plat]; ok {
			continue
		}
		path := filepath.Join(filepath.Dir(target), name)
		if _, err := os.Stat(path); err != nil {
			continue
		}
		if by, ok := services.Running(path, self, target); ok {
			return i18n.Err("hub-selfupdate.err_program_unreplaced", i18n.Args{"version": m.Version, "program": name,
				"platform": runtime.GOOS + "/" + runtime.GOARCH, "service": by})
		}
	}
	return nil
}
