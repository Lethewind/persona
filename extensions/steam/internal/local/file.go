package local

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"syscall"
)

const (
	Directory = "steam-store-v1"
	Version   = 1
	MaxSize   = 16 << 20
)

// Each dataset has its own file and writer lock. Disk readers see either complete version
// of an atomic replacement. An empty data directory uses a mutex-protected in-memory map.
type File[T any] struct {
	path string
	mu   sync.Mutex
	mem  map[string]T
}

type Record[T any] struct {
	Version int          `json:"version"`
	Entries map[string]T `json:"entries"`
}

func New[T any](dataDir, name string) *File[T] {
	s := &File[T]{}
	if dataDir != "" {
		s.path = filepath.Join(dataDir, Directory, name+".json")
	}
	return s
}

func (s *File[T]) View(read func(map[string]T)) error {
	if s.path == "" {
		s.mu.Lock()
		defer s.mu.Unlock()
		read(s.mem)
		return nil
	}
	entries, err := s.load()
	if err != nil {
		return err
	}
	read(entries)
	return nil
}

func (s *File[T]) Update(change func(map[string]T) (bool, error)) error {
	if s.path == "" {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.mem == nil {
			s.mem = make(map[string]T)
		}
		_, err := change(s.mem)
		return err
	}

	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if err := CheckDirectory(dir); err != nil {
		return err
	}
	lock, err := lockSnapshot(s.path + ".lock")
	if err != nil {
		return err
	}
	defer lock.Close()

	entries, err := s.load()
	if err != nil {
		return err
	}
	if entries == nil {
		entries = make(map[string]T)
	}
	changed, err := change(entries)
	if err != nil || !changed {
		return err
	}
	raw, err := json.Marshal(Record[T]{Version: Version, Entries: entries})
	if err != nil {
		return err
	}
	if len(raw) > MaxSize {
		return fmt.Errorf("Steam snapshot %s exceeds the size limit", filepath.Base(s.path))
	}
	return replaceSnapshot(s.path, raw)
}

func CheckDirectory(dir string) error {
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return errors.New("Steam snapshot directory must be a directory")
	}
	return nil
}

func lockSnapshot(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0o600)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err == nil && !info.Mode().IsRegular() {
		err = errors.New("Steam snapshot lock must be a regular file")
	}
	if err == nil {
		for {
			err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX)
			if !errors.Is(err, syscall.EINTR) {
				break
			}
		}
	}
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	return f, nil
}

func (s *File[T]) load() (map[string]T, error) {
	if err := CheckDirectory(filepath.Dir(s.path)); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	info, err := os.Lstat(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	badFile := fmt.Errorf("Steam snapshot %s must be a regular file within the size limit", filepath.Base(s.path))
	if !info.Mode().IsRegular() || info.Size() > MaxSize {
		return nil, badFile
	}
	f, err := os.OpenFile(s.path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err = f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > MaxSize {
		return nil, badFile
	}
	raw, err := io.ReadAll(io.LimitReader(f, MaxSize+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > MaxSize {
		return nil, badFile
	}
	var record Record[T]
	if err := json.Unmarshal(raw, &record); err != nil {
		return nil, fmt.Errorf("decode Steam snapshot %s: %w", filepath.Base(s.path), err)
	}
	if record.Version != Version || record.Entries == nil {
		return nil, fmt.Errorf("unsupported Steam snapshot format in %s", filepath.Base(s.path))
	}
	return record.Entries, nil
}

func replaceSnapshot(path string, raw []byte) error {
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, ".snapshot-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(raw); err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if err := os.Rename(f.Name(), path); err != nil {
		return err
	}
	if dirFile, err := os.Open(dir); err == nil {
		// Some file systems cannot sync directories. The replacement has already succeeded.
		_ = dirFile.Sync()
		_ = dirFile.Close()
	}
	return nil
}

func (s *File[T]) ClearMemory() {
	s.mu.Lock()
	defer s.mu.Unlock()
	clear(s.mem)
}
