package stance

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
)

// LockFile is the cross-process advisory lock file coordinating writers
// (daemon daily pass and CLI stance-backfill) to stances-state.json.
const LockFile = "stances-state.lock"

// processLocks serializes goroutines inside the same process alongside flock
// (since flock on separate file descriptors within one process blocks across
// open file descriptions on Unix, an in-process mutex per canonical lock path
// guarantees strict fairness and clean -race synchronization).
var processLocks sync.Map // string -> *sync.Mutex

func lockMutexFor(path string) *sync.Mutex {
	v, _ := processLocks.LoadOrStore(path, &sync.Mutex{})
	return v.(*sync.Mutex)
}

// LockPath returns the path to stances-state.lock under dir.
func LockPath(dir string) string {
	return filepath.Join(strings.TrimSpace(dir), LockFile)
}

// AcquireFileLock acquires both an in-process mutex and an OS-level exclusive
// advisory file lock (flock LOCK_EX) on <dir>/stances-state.lock. Callers must
// invoke the returned release function when done and should NEVER hold this
// lock across slow model calls.
func AcquireFileLock(dir string) (func(), error) {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return nil, errors.New("stance lock dir is empty")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("mkdir %s for stance lock: %w", dir, err)
	}
	lockPath := LockPath(dir)
	if abs, err := filepath.Abs(lockPath); err == nil {
		lockPath = abs
	}
	mu := lockMutexFor(lockPath)
	mu.Lock()

	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		mu.Unlock()
		return nil, fmt.Errorf("open %s: %w", LockFile, err)
	}
	for {
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX)
		if err == nil {
			break
		}
		if errors.Is(err, syscall.EINTR) {
			continue
		}
		_ = f.Close()
		mu.Unlock()
		return nil, fmt.Errorf("flock %s: %w", LockFile, err)
	}

	var once sync.Once
	release := func() {
		once.Do(func() {
			_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
			_ = f.Close()
			mu.Unlock()
		})
	}
	return release, nil
}

// WithLock acquires the cross-process lock on <dir>/stances-state.lock, reloads
// the latest stances-state.json from disk, runs fn(st), and atomically saves st
// back to disk when fn returns dirty=true and err==nil.
func WithLock(dir string, fn func(*State) (dirty bool, err error)) error {
	release, err := AcquireFileLock(dir)
	if err != nil {
		return err
	}
	defer release()

	st, err := Load(dir)
	if err != nil {
		return err
	}
	dirty, err := fn(st)
	if err != nil {
		return err
	}
	if dirty {
		return SaveAtomic(dir, st)
	}
	return nil
}
