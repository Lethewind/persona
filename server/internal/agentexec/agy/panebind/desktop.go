package panebind

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// DesktopHub is a live Antigravity Desktop local hub descriptor.
type DesktopHub = desktopHub

type desktopHub struct {
	Dir       string
	PID       int
	HTTPPort  int
	CSRFToken string
}

// HubDescriptor is the JSON payload of daemon/hub_<port>.json. The
// unexported struct behind the alias keeps the library record count at zero.
type HubDescriptor = hubDescriptor

type hubDescriptor struct {
	PID       int    `json:"pid"`
	HTTPPort  int    `json:"httpPort"`
	CSRFToken string `json:"csrfToken"`
}

// ParseHubDescriptor validates one hub descriptor against its file name and
// the process/port range. The alive check is supplied by the node (process
// ownership plus TCP dial).
func ParseHubDescriptor(raw []byte, name string, alive func(pid, port int) bool) (DesktopHub, bool) {
	var hub HubDescriptor
	if json.Unmarshal(raw, &hub) != nil {
		return DesktopHub{}, false
	}
	if hub.PID <= 1 || hub.HTTPPort < 1 || hub.HTTPPort > 65535 || strings.TrimSpace(hub.CSRFToken) == "" {
		return DesktopHub{}, false
	}
	if name != fmt.Sprintf("hub_%d.json", hub.HTTPPort) {
		return DesktopHub{}, false
	}
	if alive != nil && !alive(hub.PID, hub.HTTPPort) {
		return DesktopHub{}, false
	}
	return DesktopHub{PID: hub.PID, HTTPPort: hub.HTTPPort, CSRFToken: hub.CSRFToken}, true
}

// SelectHub chooses the newest live descriptor: newest mtime wins, and for
// equal mtimes the highest HTTP port.
func SelectHub(current DesktopHub, currentModified time.Time, candidate DesktopHub, modified time.Time) (DesktopHub, time.Time) {
	if current.HTTPPort == 0 || modified.After(currentModified) ||
		(modified.Equal(currentModified) && candidate.HTTPPort > current.HTTPPort) {
		return candidate, modified
	}
	return current, currentModified
}

// HubFileName reports whether name is a hub descriptor file.
func HubFileName(name string) bool {
	return strings.HasPrefix(name, "hub_") && strings.HasSuffix(name, ".json")
}

// ReadHubFileBytes reads a hub file after the same-file/regular/size checks
// the desktop companion uses. Ownership is checked by the node port.
func ReadHubFileBytes(path string, linfo os.FileInfo, sameFile func(os.FileInfo, os.FileInfo) bool, owned func(os.FileInfo) bool) ([]byte, bool) {
	f, err := os.Open(path)
	if err != nil {
		return nil, false
	}
	defer f.Close()
	finfo, err := f.Stat()
	if err != nil || !sameFile(linfo, finfo) || !finfo.Mode().IsRegular() || finfo.Size() <= 0 || finfo.Size() > 16384 {
		return nil, false
	}
	if owned != nil && !owned(finfo) {
		return nil, false
	}
	raw, err := io.ReadAll(io.LimitReader(f, 16385))
	if err != nil || len(raw) == 0 || len(raw) > 16384 {
		return nil, false
	}
	return raw, true
}

// DesktopDataDirs returns the Antigravity Desktop data directories, honoring
// ANTIGRAVITY_APP_DATA_DIR first. home is supplied by the node user-home port.
func DesktopDataDirs(appDataEnv, home string) []string {
	if dir := strings.TrimSpace(appDataEnv); dir != "" {
		return []string{dir}
	}
	if home == "" {
		return nil
	}
	return []string{
		filepath.Join(home, ".gemini", "antigravity"),
		filepath.Join(home, ".gemini", "antigravity-ide"),
	}
}

// ReadLiveDesktopHub scans <dir>/daemon/hub_<port>.json and returns the newest live desktop hub descriptor.
func ReadLiveDesktopHub(dir string, owned func(os.FileInfo) bool, alive func(pid, port int) bool) (DesktopHub, bool) {
	if dir == "" {
		return DesktopHub{}, false
	}
	daemonDir := filepath.Join(dir, "daemon")
	entries, err := os.ReadDir(daemonDir)
	if err != nil {
		return DesktopHub{}, false
	}
	var selected DesktopHub
	var modified time.Time
	for _, entry := range entries {
		name := entry.Name()
		if !HubFileName(name) {
			continue
		}
		path := filepath.Join(daemonDir, name)
		linfo, err := os.Lstat(path)
		if err != nil || !linfo.Mode().IsRegular() || linfo.Size() <= 0 || linfo.Size() > 16384 {
			continue
		}
		if owned != nil && !owned(linfo) {
			continue
		}
		raw, ok := ReadHubFileBytes(path, linfo, os.SameFile, owned)
		if !ok {
			continue
		}
		live, ok := ParseHubDescriptor(raw, name, alive)
		if !ok {
			continue
		}
		chosen, at := SelectHub(selected, modified, live, linfo.ModTime())
		selected, modified = DesktopHub{Dir: dir, PID: chosen.PID, HTTPPort: chosen.HTTPPort, CSRFToken: chosen.CSRFToken}, at
	}
	return selected, selected.HTTPPort != 0
}
