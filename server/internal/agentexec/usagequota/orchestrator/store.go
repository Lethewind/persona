package orchestrator

import (
	"bytes"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/usagequota"
	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/proto"
)

// MaxAge is how long a quiet source keeps its last sample.
const MaxAge = 3 * 24 * time.Hour

// SampleValid reports whether sample is fresh enough to restore/keep: non-zero,
// within MaxAge of now and not more than five minutes in the future.
func SampleValid(sample, now time.Time) bool {
	return !sample.IsZero() && now.Sub(sample) <= MaxAge && !sample.After(now.Add(5*time.Minute))
}

// Store is the persisted windows.json state machine: restore filtering and
// sanitization, dirty comparison, atomic persistence and removal. The node
// root owns the mutex/once/disk ordering around it; this type is the pure
// decision + file-sequence core and performs no locking itself.
type store struct {
	Path string
	// WriteAtomic persists bytes atomically (bound to localpath.WriteAtomic).
	WriteAtomic func(path string, data []byte) error
	// Remove removes the cache file.
	Remove func(path string) error
	// ReadFile reads the cache bytes.
	ReadFile func(path string) ([]byte, error)
	// SanitizeClaude applies the Claude details sanitizer; bound to
	// usagequota.SanitizeClaudeDetailsAccount.
	SanitizeClaude func(*proto.UsageNodeAccount) bool
	// NormalizeAgy titles an AGY account; bound to usagequota.NormalizeAgyUsageTitle.
	NormalizeAgy func(*proto.UsageAccount)
}

// NewStore builds a Store rooted at dir.
func NewStore(dir string) *store {
	return &Store{
		Path:           filepath.Join(dir, "usage", "windows.json"),
		WriteAtomic:    writeAtomicDefault,
		Remove:         os.Remove,
		ReadFile:       os.ReadFile,
		SanitizeClaude: usagequota.SanitizeClaudeDetailsAccount,
		NormalizeAgy:   usagequota.NormalizeAgyUsageTitle,
	}
}

func writeAtomicDefault(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return localpath.WriteAtomic(path, bytes.NewReader(data))
}

// RestoreResult is what a restore produced.
type restoreResult struct {
	Accounts  map[string]proto.UsageNodeAccount
	At        time.Time
	Count     int
	Removed   int
	Sanitized bool
	Usable    bool // the file parsed into a map (even if empty)
}

// Restore reads and filters the cache. Unreadable/missing/corrupt files yield
// Usable=false and no accounts; a valid empty map yields Usable=true.
func (s *store) Restore(now time.Time) RestoreResult {
	res := restoreResult{Accounts: map[string]proto.UsageNodeAccount{}}
	data, err := s.ReadFile(s.Path)
	if err != nil {
		return res
	}
	var accounts map[string]proto.UsageNodeAccount
	if json.Unmarshal(data, &accounts) != nil {
		return res
	}
	res.Usable = true
	res.Count = len(accounts)
	for source, a := range accounts {
		if !SampleValid(a.SampledAt, now) {
			delete(accounts, source)
			res.Removed++
			continue
		}
		if s.SanitizeClaude != nil && s.SanitizeClaude(&a) {
			accounts[source] = a
			res.Sanitized = true
		}
		if a.SampledAt.After(res.At) {
			res.At = a.SampledAt
		}
	}
	res.Accounts = accounts
	return res
}

// SetAccounts applies the historical setAccounts normalization and dirty
// comparison. It returns the new dirty state and whether the map changed.
func (s *store) SetAccounts(kept map[string]proto.UsageNodeAccount, accounts map[string]proto.UsageNodeAccount, at time.Time, dirty bool, builtinInferred bool) (nextDirty bool, nextInferred bool, changed bool) {
	for key, account := range accounts {
		if s.NormalizeAgy != nil {
			s.NormalizeAgy(&account.UsageAccount)
		}
		accounts[key] = account
	}
	changed = !maps.EqualFunc(kept, accounts, func(a, b proto.UsageNodeAccount) bool {
		return reflect.DeepEqual(a, b)
	})
	nextDirty = dirty || changed
	if builtinInferred && !usagequota.HasBuiltinAgyNamedOrKeyedEntry(accounts) {
		nextInferred = false
	} else {
		nextInferred = builtinInferred
	}
	return nextDirty, nextInferred, changed
}

// Write marshals accounts and atomically writes them.
func (s *store) Write(accounts map[string]proto.UsageNodeAccount) error {
	data, err := json.Marshal(accounts)
	if err != nil {
		return err
	}
	return s.WriteAtomic(s.Path, data)
}

// RemoveCache deletes the cache, treating NotExist as success.
func (s *store) RemoveCache() error {
	if err := s.Remove(s.Path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}
