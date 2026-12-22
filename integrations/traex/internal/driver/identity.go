package driver

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// identityFileName is the driver-private lightweight state file inside the
// TRAE home. It records which conversations this driver started or took over
// (so started_by_persona survives a restart) and the mapping between the
// node-facing session id and the canonical app-server/rollout thread id.
const identityFileName = "persona-ext-traex/state.json"

const identityVersion = 1

// ownedSource records how Persona came to own a conversation.
type ownedSource string

const (
	ownedStarted ownedSource = "started"
	ownedAdopted ownedSource = "adopted"
)

type ownedRecord struct {
	Since  string      `json:"since"`
	Source ownedSource `json:"source"`
}

type persistedIdentity struct {
	Version int                    `json:"version"`
	Owned   map[string]ownedRecord `json:"owned,omitempty"`
	// Aliases maps the node-facing session id to the canonical thread id.
	Aliases map[string]string `json:"aliases,omitempty"`
}

// identityStore is the durable ownership + session-id mapping. It is safe for
// concurrent use. Persistence is best-effort: a write failure never blocks a
// request, and the in-memory maps remain authoritative for the process.
type identityStore struct {
	path string

	mu    sync.Mutex
	state persistedIdentity
}

func loadIdentity(home string) *identityStore {
	st := &identityStore{
		path: filepath.Join(home, identityFileName),
		state: persistedIdentity{
			Version: identityVersion,
			Owned:   map[string]ownedRecord{},
			Aliases: map[string]string{},
		},
	}
	b, err := os.ReadFile(st.path)
	if err != nil {
		return st
	}
	var loaded persistedIdentity
	if err := json.Unmarshal(b, &loaded); err != nil || loaded.Version != identityVersion {
		return st
	}
	if loaded.Owned == nil {
		loaded.Owned = map[string]ownedRecord{}
	}
	if loaded.Aliases == nil {
		loaded.Aliases = map[string]string{}
	}
	st.state = loaded
	return st
}

// Bind records the node session id -> canonical thread id mapping and, when
// owned is true, marks the conversation as started/taken over by Persona.
func (s *identityStore) Bind(nodeSID, threadID string, owned bool, source ownedSource) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if nodeSID != "" && threadID != "" && nodeSID != threadID {
		for alias, thread := range s.state.Aliases {
			if thread == threadID && alias != nodeSID {
				delete(s.state.Aliases, alias)
			}
		}
		s.state.Aliases[nodeSID] = threadID
	}
	if owned && threadID != "" {
		if _, ok := s.state.Owned[threadID]; !ok {
			s.state.Owned[threadID] = ownedRecord{Since: time.Now().UTC().Format(time.RFC3339Nano), Source: source}
		}
		if nodeSID != "" && nodeSID != threadID {
			s.state.Owned[nodeSID] = s.state.Owned[threadID]
		}
	}
	s.persistLocked()
}

// IsOwned reports whether a canonical thread/rollout id (or a node alias) is
// owned by this driver.
func (s *identityStore) IsOwned(id string) bool {
	if s == nil || id == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.state.Owned[id]; ok {
		return true
	}
	for alias, thread := range s.state.Aliases {
		if alias == id {
			if _, ok := s.state.Owned[thread]; ok {
				return true
			}
		}
	}
	return false
}

// ResolveThread maps a node-facing session id to its canonical thread id.
// Unknown ids are returned unchanged; disk UUIDs and raw app-server thread ids
// both pass through.
func (s *identityStore) ResolveThread(sid string) string {
	if s == nil || sid == "" {
		return sid
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if thread, ok := s.state.Aliases[sid]; ok && thread != "" {
		return thread
	}
	return sid
}

// ResolveNodeID maps a canonical thread id back to the node-facing alias. It
// returns the thread id unchanged when no alias exists.
func (s *identityStore) ResolveNodeID(threadID string) string {
	if s == nil || threadID == "" {
		return threadID
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	best := ""
	for alias, thread := range s.state.Aliases {
		if thread == threadID && (best == "" || alias < best) {
			best = alias
		}
	}
	if best != "" {
		return best
	}
	return threadID
}

func (s *identityStore) persistLocked() {
	b, err := json.MarshalIndent(s.state, "", "  ")
	if err != nil {
		return
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return
	}
	_ = os.Rename(tmp, s.path)
}
