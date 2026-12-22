package cache

import (
	"cmp"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona-extensions/extensions/steam/internal/local"
)

type Kind struct {
	Group string
	Files int
	Size  int64
}

func kindName(name string) string {
	kind, _, _ := strings.Cut(name, "/")
	return kind
}

func KeyedName(kind, key string) string {
	return fmt.Sprintf("%s/%x", kind, sha256.Sum256([]byte(key)))
}

type diskEntry struct {
	name string
	size int64
	at   time.Time
}

// Disk owns only the rebuildable cache directory. File modification times
// preserve LRU order across runs. Record timestamps live inside the files.
type Disk struct {
	mu      sync.Mutex
	root    string
	Limit   int64
	kinds   map[string]Kind
	epoch   atomic.Uint64
	files   map[string]diskEntry
	size    int64
	lastUse time.Time
}

func NewDisk(root string, limit int64, kinds map[string]Kind) *Disk {
	d := &Disk{root: root, Limit: limit, kinds: kinds, files: make(map[string]diskEntry)}
	if root == "" {
		return d
	}
	if local.CheckDirectory(d.root) == nil {
		d.scan(d.root, "")
		for kind := range d.kinds {
			d.makeRoom(kind, "", 0)
		}
	}
	return d
}

func (d *Disk) scan(dir, kind string) {
	entries, _ := os.ReadDir(dir)
	for _, entry := range entries {
		name := entry.Name()
		path := filepath.Join(dir, name)
		if entry.IsDir() {
			if kind == "" && d.kinds[name].Files > 1 {
				d.scan(path, name)
			}
			continue
		}
		if strings.HasPrefix(name, ".cache-") {
			_ = os.Remove(path)
			continue
		}
		if kind != "" {
			name = kind + "/" + name
		}
		spec := d.kinds[kindName(name)]
		if spec.Files == 0 {
			continue
		}
		info, err := entry.Info()
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		if info.Size() > spec.Size {
			_ = os.Remove(path)
			continue
		}
		d.files[name] = diskEntry{name, info.Size(), info.ModTime()}
		d.size += info.Size()
		if info.ModTime().After(d.lastUse) {
			d.lastUse = info.ModTime()
		}
	}
}

func (d *Disk) Generation() uint64 {
	if d == nil {
		return 0
	}
	return d.epoch.Load()
}

func (d *Disk) Read(name string, epoch uint64) []byte {
	return d.readFile(name, epoch, true)
}

func (d *Disk) readFile(name string, epoch uint64, touch bool) []byte {
	if d == nil || d.root == "" {
		return nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	entry, ok := d.files[name]
	if !ok || d.Generation() != epoch {
		return nil
	}
	raw := ReadFile(filepath.Join(d.root, name), d.kinds[kindName(name)].Size)
	if raw == nil {
		d.removeLocked(name)
		return nil
	}
	if touch {
		d.touchLocked(entry)
	}
	return raw
}

func (d *Disk) names(kind string) []string {
	if d == nil {
		return nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	var names []string
	for name := range d.files {
		if kindName(name) == kind {
			names = append(names, name)
		}
	}
	return names
}

func ReadFile(path string, limit int64) []byte {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > limit {
		return nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || int64(len(raw)) > limit {
		return nil
	}
	return raw
}

func (d *Disk) Touch(name string, epoch uint64) {
	if d == nil || d.root == "" {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if entry, ok := d.files[name]; ok && d.Generation() == epoch {
		d.touchLocked(entry)
	}
}

func (d *Disk) touchLocked(entry diskEntry) {
	if !entry.at.Equal(d.lastUse) {
		at := d.useTime()
		if os.Chtimes(filepath.Join(d.root, entry.name), at, at) == nil {
			entry.at = at
			d.files[entry.name] = entry
		}
	}
}

func (d *Disk) useTime() time.Time {
	at := time.Now()
	if !at.After(d.lastUse) {
		at = d.lastUse.Add(time.Nanosecond)
	}
	d.lastUse = at
	return at
}

func (d *Disk) Write(name string, epoch uint64, raw []byte) {
	if d == nil || d.root == "" {
		return
	}
	spec := d.kinds[kindName(name)]
	size := int64(len(raw))
	if size > spec.Size || size > d.Limit {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if epoch != d.Generation() || !d.makeRoom(kindName(name), name, size) {
		return
	}
	path := filepath.Join(d.root, name)
	if os.MkdirAll(d.root, 0o700) != nil || local.CheckDirectory(d.root) != nil ||
		os.MkdirAll(filepath.Dir(path), 0o700) != nil || local.CheckDirectory(filepath.Dir(path)) != nil {
		return
	}
	if writeCacheFile(path, raw) == nil {
		d.size += size - d.files[name].size
		at := d.useTime()
		_ = os.Chtimes(path, at, at)
		d.files[name] = diskEntry{name, size, at}
	}
}

func writeCacheFile(path string, raw []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".cache-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, writeErr := f.Write(raw)
	if err := errors.Join(writeErr, f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

// makeRoom evicts the oldest files of an overflowing kind and then the oldest
// files across all kinds until the shared byte budget can fit the new record.
func (d *Disk) makeRoom(kind, name string, size int64) bool {
	maxFiles := d.kinds[kind].Files
	count := 0
	if name != "" {
		count++
	}
	for other := range d.files {
		if other != name && kindName(other) == kind {
			count++
		}
	}
	oldSize := d.files[name].size
	if count <= maxFiles && d.size-oldSize+size <= d.Limit {
		return true
	}
	var oldest []diskEntry
	for _, entry := range d.files {
		if entry.name != name {
			oldest = append(oldest, entry)
		}
	}
	slices.SortFunc(oldest, func(a, b diskEntry) int {
		if order := a.at.Compare(b.at); order != 0 {
			return order
		}
		return cmp.Compare(a.name, b.name)
	})
	for _, entry := range oldest {
		if count <= maxFiles {
			break
		}
		if kindName(entry.name) == kind && d.removeLocked(entry.name) {
			count--
		}
	}
	for _, entry := range oldest {
		if d.size-oldSize+size <= d.Limit {
			break
		}
		d.removeLocked(entry.name)
	}
	return count <= maxFiles && d.size-oldSize+size <= d.Limit
}

func (d *Disk) Remove(name string, epoch uint64) {
	if d == nil || d.root == "" {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.Generation() == epoch {
		d.removeLocked(name)
	}
}

func (d *Disk) removeLocked(name string) bool {
	entry, ok := d.files[name]
	if ok {
		if err := os.Remove(filepath.Join(d.root, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return false
		}
		delete(d.files, name)
		d.size -= entry.size
	}
	return ok
}

func (d *Disk) Clear() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.root != "" {
		if err := os.RemoveAll(d.root); err != nil {
			return err
		}
	}
	d.epoch.Add(1)
	clear(d.files)
	d.size, d.lastUse = 0, time.Time{}
	return nil
}

func (d *Disk) Size() int64 {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.size
}

func (d *Disk) Visit(visit func(name, path, group string, size int64)) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for name, file := range d.files {
		visit(name, filepath.Join(d.root, name), d.kinds[kindName(name)].Group, file.size)
	}
}
