// Package store keeps the extension's state as JSON files in its data directory: the drafts (cards/), the local
// version log, the evidence (evidence/), the scan watermarks, the weekly proposals, the saves waiting for the
// owner's confirmation and the blind tests. Every write replaces a file whole (written beside it, then renamed), so a
// crash never leaves half a file.
package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// The files the extension keeps, relative to its data directory.
const (
	Versions   = "versions.json"
	Watermarks = "watermarks.json"
	Proposals  = "proposals.json"
	Pending    = "pending.json"
	Scan       = "scan.json"
	Holdout    = "evidence/holdout.json"
)

// Card is a draft's file.
func Card(key string) string { return "cards/" + key + ".json" }

// Evidence is a draft's evidence file.
func Evidence(key string) string { return "evidence/" + key + ".json" }

// Blind is a blind test's file.
func Blind(id string) string { return "blind/" + id + ".json" }

// Store is the data directory.
type Store struct {
	dir string
	mu  sync.Mutex
}

// Open is the store in dir, made when missing.
func Open(dir string) (*Store, error) {
	if strings.TrimSpace(dir) == "" {
		return nil, errors.New("no data directory")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	return &Store{dir: dir}, nil
}

// Dir is the data directory.
func (s *Store) Dir() string { return s.dir }

func (s *Store) path(name string) (string, error) {
	clean := filepath.Clean(filepath.FromSlash(name))
	if clean == "." || filepath.IsAbs(clean) || strings.HasPrefix(clean, "..") {
		return "", fmt.Errorf("bad file name %q", name)
	}
	return filepath.Join(s.dir, clean), nil
}

// Load reads name into v. A missing file leaves v as it is and is no error.
func (s *Store) Load(name string, v any) error {
	p, err := s.path(name)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	raw, err := os.ReadFile(p)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := json.Unmarshal(raw, v); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	return nil
}

// Save writes v to name whole.
func (s *Store) Save(name string, v any) error {
	p, err := s.path(name)
	if err != nil {
		return err
	}
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(p), "."+filepath.Base(p)+".*")
	if err != nil {
		return err
	}
	if _, err := tmp.Write(append(raw, '\n')); err != nil {
		tmp.Close()
		os.Remove(tmp.Name())
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	if err := os.Chmod(tmp.Name(), 0o600); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	return os.Rename(tmp.Name(), p)
}

// Remove deletes name; a missing file is no error.
func (s *Store) Remove(name string) error {
	p, err := s.path(name)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}
