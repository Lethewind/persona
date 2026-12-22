package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

const prefsSchemaVersion = 1

type phonePrefs struct {
	Version         int    `json:"version"`
	DefaultDeviceID string `json:"default_device_id,omitempty"`
}

// prefsStore persists only non-secret user preferences (default_device_id) in DataDir.
// No device URLs, IP addresses, or Bearer tokens are ever stored or accepted.
type prefsStore struct {
	mu    sync.RWMutex
	path  string
	prefs phonePrefs
}

func newPrefsStore(path string) *prefsStore {
	return &prefsStore{
		path:  path,
		prefs: phonePrefs{Version: prefsSchemaVersion},
	}
}

func openPrefsStore(dir string) (*prefsStore, error) {
	if strings.TrimSpace(dir) == "" {
		return newPrefsStore(""), nil
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	s := newPrefsStore(filepath.Join(dir, "preferences.json"))
	data, err := os.ReadFile(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	if len(data) == 0 {
		return s, nil
	}
	if len(data) > 64<<10 {
		return nil, errors.New("Persona Phone preferences file is oversized")
	}
	var loaded phonePrefs
	if err := json.Unmarshal(data, &loaded); err != nil {
		return nil, errors.New("Persona Phone preferences file is invalid")
	}
	if loaded.DefaultDeviceID != "" && !validDeviceID(loaded.DefaultDeviceID) {
		loaded.DefaultDeviceID = ""
	}
	loaded.Version = prefsSchemaVersion
	s.prefs = loaded
	return s, nil
}

func (s *prefsStore) DefaultDeviceID() string {
	if s == nil {
		return ""
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.prefs.DefaultDeviceID
}

func (s *prefsStore) SetDefaultDeviceID(deviceID string) error {
	id := strings.TrimSpace(deviceID)
	if id != "" && !validDeviceID(id) {
		return errors.New("invalid default device_id")
	}
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	next := phonePrefs{
		Version:         prefsSchemaVersion,
		DefaultDeviceID: id,
	}
	if err := s.writeLocked(next); err != nil {
		return err
	}
	s.prefs = next
	return nil
}

func (s *prefsStore) writeLocked(p phonePrefs) error {
	if s.path == "" {
		return nil
	}
	data, err := json.Marshal(p)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(s.path), ".prefs-*")
	if err != nil {
		return err
	}
	name := f.Name()
	defer os.Remove(name)
	if err := f.Chmod(0600); err != nil {
		f.Close()
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(name, s.path)
}
