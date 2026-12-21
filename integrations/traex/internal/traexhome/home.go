// Package traexhome resolves the TRAE CLI state directory and the writer-lock
// metadata the CLI leaves under it.
//
// The layout is the Codex-family one modeled by codex-sdk-go/paths:
// <home>/sessions/YYYY/MM/DD/rollout-*.jsonl, <home>/history.jsonl,
// <home>/session_index.jsonl and <home>/thread-writer-locks/<thread>.owner.json.
package traexhome

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	codexpaths "github.com/nwverse/persona/integrations/codex-sdk-go/paths"
)

// Config configures home resolution and CLI discovery.
type Config struct {
	// Home is an explicit TRAE home (--home). Empty resolves TRAE_HOME then
	// the built-in ~/.trae/cli brand directory.
	Home string
	// Bin is the configured TRAE executable (--bin / TRAEX_BIN). Empty falls
	// back to PATH lookup of "traex" and then "trae".
	Bin string
}

// ResolveHome resolves the effective TRAE home.
func (c Config) ResolveHome() string {
	return codexpaths.Trae.HomeFrom(c.Home)
}

// ResolveBin returns the executable path to spawn. An explicit Bin is used
// verbatim; otherwise TRAEX_BIN/TRAE_BIN env and PATH are consulted. It does
// not verify executability (the process boundary reports that).
func (c Config) ResolveBin() string {
	if strings.TrimSpace(c.Bin) != "" {
		return c.Bin
	}
	for _, key := range []string{"TRAEX_BIN", "TRAE_BIN"} {
		if v := strings.TrimSpace(os.Getenv(key)); v != "" {
			return v
		}
	}
	if p, err := lookPath("traex"); err == nil && p != "" {
		return p
	}
	if p, err := lookPath("trae"); err == nil && p != "" {
		return p
	}
	return "traex"
}

// Owner is one thread-writer lock file's metadata.
type Owner struct {
	Thread      string `json:"-"`
	PID         int    `json:"pid"`
	ProcessName string `json:"process_name"`
}

// OwnerFile is the on-disk shape of <thread>.owner.json.
type ownerFile struct {
	PID         int    `json:"pid"`
	ProcessName string `json:"process_name"`
}

// WriterOwners reads every thread-writer lock under home. Files that are
// unreadable or malformed are skipped; the caller decides whether a PID is
// alive. The returned map is keyed by canonical thread id.
func WriterOwners(home string) map[string]Owner {
	dir := filepath.Join(home, "thread-writer-locks")
	entries, err := filepath.Glob(filepath.Join(dir, "*.owner.json"))
	if err != nil {
		return map[string]Owner{}
	}
	out := make(map[string]Owner, len(entries))
	for _, f := range entries {
		base := filepath.Base(f)
		thread := strings.TrimSuffix(base, ".owner.json")
		if !codexpaths.IsUUID(thread) {
			continue
		}
		raw, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		var o ownerFile
		if err := json.Unmarshal(raw, &o); err != nil || o.PID <= 0 {
			continue
		}
		out[thread] = Owner{Thread: thread, PID: o.PID, ProcessName: o.ProcessName}
	}
	return out
}

// OwnerAlive reports whether an owner lock still names a live process. A dead
// writer is metadata only and must not mark a session working.
func (o Owner) Alive() bool {
	return o.PID > 0 && ProcessAlive(o.PID)
}

// WritersQuiet checks all native writer records, including new turns with
// no rollout yet. An unreadable record is not proof that its owner exited.
func WritersQuiet(home string) bool {
	dir := filepath.Join(home, "thread-writer-locks")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return os.IsNotExist(err)
	}
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".owner.json") {
			continue
		}
		var o ownerFile
		raw, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil || json.Unmarshal(raw, &o) != nil || o.PID <= 0 || ProcessAlive(o.PID) {
			return false
		}
	}
	return true
}
