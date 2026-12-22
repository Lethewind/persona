package writeboundary

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"sync"
)

// ConfinementKey returns a canonical fingerprint for an active OS-sandboxed write policy.
// Two policies produce the same non-empty key only when both are active with OS sandboxing
// enabled and resolve to the exact same canonical writable roots.
func ConfinementKey(home string, active, osSandbox bool, writableRoots []string) string {
	if !active || !osSandbox {
		return ""
	}
	roots := CanonicalRoots(home, writableRoots)
	if len(roots) == 0 {
		return ""
	}
	slices.Sort(roots)
	raw, _ := json.Marshal(roots)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// LoadConfinement reads the recorded OS confinement key for session from m.
func LoadConfinement(m *sync.Map, session string) string {
	v, _ := m.Load(session)
	key, _ := v.(string)
	return key
}

// StoreConfinement updates a session's recorded OS confinement key in m, deleting it when empty.
func StoreConfinement(m *sync.Map, session, key string) {
	if key != "" {
		m.Store(session, key)
	} else {
		m.Delete(session)
	}
}

// SyncConfinementMap reconciles recorded confinement keys against the latest live-worker snapshot.
func SyncConfinementMap(m *sync.Map, allow bool, pids map[string]int, reported map[string]bool, profiles map[string]string, validSession func(string) bool) {
	m.Range(func(k, _ any) bool {
		if id, _ := k.(string); !allow || !reported[id] || profiles[id] == "" || pids[id] <= 0 {
			m.Delete(k)
		}
		return true
	})
	for id, key := range profiles {
		if allow && reported[id] && key != "" && pids[id] > 0 && validSession(id) {
			m.Store(id, key)
		}
	}
}

// RuntimeProfile is the write-boundary authority the Node injects into a runtime RPC. Fields are
// private so the domain rule treats this as a value built only through NewRuntimeProfile; the wire
// mapping lives in ApplyRuntimeProfile.
type RuntimeProfile struct {
	active     bool
	generation int64
	sandbox    []string
	profileKey string
}

// NewRuntimeProfile builds the profile. An unverified policy (seed record, unfetched or invalidated
// snapshot) carries no generation, so a cold-restart companion cannot mistake a stale seed for
// fresh verified authority.
func NewRuntimeProfile(active, verified bool, generation int64, sandbox []string) RuntimeProfile {
	if !verified {
		generation = 0
	}
	return RuntimeProfile{active: active, generation: generation, sandbox: sandbox}
}

// WithConfinementKey attaches the canonical OS-sandbox confinement key for an active sandboxed profile.
func (p RuntimeProfile) WithConfinementKey(key string) RuntimeProfile {
	if p.Sandboxed() {
		p.profileKey = key
	} else {
		p.profileKey = ""
	}
	return p
}

// ConfinementKey returns the canonical confinement key when the profile is actively sandboxed.
func (p RuntimeProfile) ConfinementKey() string {
	if !p.Sandboxed() {
		return ""
	}
	return p.profileKey
}

// Sandboxed reports whether the profile carries an active OS write sandbox prefix.
func (p RuntimeProfile) Sandboxed() bool { return p.active && len(p.sandbox) > 0 }

// ApplyRuntimeProfile merges the profile into one runtime RPC params map. The generation is sent
// only to runtimes advertising the write-profiles capability; the sandbox is sent whenever
// present because the active path already proved the older write-boundary capability.
func ApplyRuntimeProfile(params map[string]any, p RuntimeProfile, profilesSupported bool) {
	params["assistant_write_boundary"] = p.active
	if len(p.sandbox) > 0 {
		params["assistant_sandbox"] = p.sandbox
	}
	if key := p.ConfinementKey(); key != "" {
		params["assistant_write_profile"] = key
	}
	if profilesSupported && p.generation > 0 {
		params["assistant_write_generation"] = p.generation
	}
}
