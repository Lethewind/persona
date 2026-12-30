package compaction

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/compaction/discussion"
)

const lifetime = 30 * 24 * time.Hour

func path(dir, id string) string {
	return filepath.Join(dir, "cache", "compaction", fmt.Sprintf("%x.json", sha256.Sum256([]byte(id))))
}

// Fixed stripes bound lock memory. Readers share the writer lock on Windows
// where a file held open for reading can prevent replacement.
var stripes [64]struct {
	once  sync.Once
	token chan struct{}
}

func acquire(ctx context.Context, name string) func() {
	s := &stripes[sha256.Sum256([]byte(name))[0]%64]
	s.once.Do(func() { s.token = make(chan struct{}, 1) })
	select {
	case s.token <- struct{}{}:
		return func() { <-s.token }
	case <-ctx.Done():
		return nil
	}
}

func regular(name string) *os.File {
	before, err := os.Lstat(name)
	if err != nil || !before.Mode().IsRegular() {
		return nil
	}
	f, err := os.Open(name)
	if err != nil {
		return nil
	}
	after, err := f.Stat()
	if err != nil || !after.Mode().IsRegular() || !os.SameFile(before, after) {
		f.Close()
		return nil
	}
	return f
}

func cacheOK(dir string, create bool) bool {
	for _, child := range []string{"cache", "compaction"} {
		dir = filepath.Join(dir, child)
		if create {
			if err := os.Mkdir(dir, 0700); err != nil && !os.IsExist(err) {
				return false
			}
		}
		info, err := os.Lstat(dir)
		if err != nil || !info.IsDir() {
			return false
		}
	}
	return true
}

// Skip an entire oversized attachment and resume at the next physical line.
func scan(ctx context.Context, f io.Reader, id string, p CompactionProfile) *discussion.Ledger {
	const maxLine = 16 << 20
	r := bufio.NewReaderSize(f, 64<<10)
	var l discussion.Ledger
	var line []byte
	skip := false
	seq := 0
	for ctx.Err() == nil {
		part, err := r.ReadSlice('\n')
		if len(line)+len(part) > maxLine {
			skip = true
		}
		if !skip {
			line = append(line, part...)
		}
		if err == bufio.ErrBufferFull {
			continue
		}
		if err != nil && err != io.EOF {
			return nil
		}
		seq++
		if !skip && len(line) > 0 {
			l.Collect(ctx, line, id, seq, p)
		}
		if err == io.EOF {
			return &l
		}
		line = line[:0]
		skip = false
	}
	return nil
}

// CaptureForHook stops waiting at the hook's shorter deadline even if a
// filesystem call is still in flight. CaptureSession checks that same
// context before replacing the cache and publishing the session update.
func CaptureForHook(ctx context.Context, capture func(context.Context) bool) bool {
	if ctx.Err() != nil {
		return false
	}
	result := make(chan bool, 1)
	go func() { result <- capture(ctx) }()
	select {
	case ok := <-result:
		return ok && ctx.Err() == nil
	case <-ctx.Done():
		return false
	}
}

// Capture serializes a session's scan, atomic replacement and validation.
func Capture(parent context.Context, dir, id, transcript string, p CompactionProfile) bool {
	return CaptureSession(parent, dir, id, transcript, p, nil, nil)
}

// CaptureSession holds the same stripe through read, merge, durable cache
// replacement and publication. Only a verified fresh scan may authorize idle
// compaction. A previous ledger alone never satisfies that condition.
func CaptureSession(parent context.Context, dir, id, transcript string, p CompactionProfile, load func() string, save func(string) bool) bool {
	if dir == "" || id == "" || filepath.Base(transcript) != id+".jsonl" || parent.Err() != nil {
		return false
	}
	dest := path(dir, id)
	unlock := acquire(parent, dest)
	if unlock == nil {
		return false
	}
	defer unlock()
	ctx, cancel := context.WithTimeout(parent, 2*time.Second)
	defer cancel()
	f := regular(transcript)
	if f == nil {
		return false
	}
	fresh := scan(ctx, f, id, p)
	f.Close()
	if fresh == nil || ctx.Err() != nil {
		return false
	}
	var data []byte
	var saved string
	if p == Discussion() && load != nil && save != nil {
		saved = discussion.Update(id, load(), *fresh)
		data = []byte(saved)
	} else {
		data = fresh.Encode(p.Budget())
	}
	if len(data) == 0 || ctx.Err() != nil || !cacheOK(dir, true) {
		return false
	}
	if st, err := os.Lstat(dest); err == nil && !st.Mode().IsRegular() || err != nil && !os.IsNotExist(err) {
		return false
	}
	tmp, err := os.CreateTemp(filepath.Dir(dest), ".checkpoint-*")
	if err != nil {
		return false
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(data)
	if err == nil {
		err = tmp.Sync()
	}
	if closeErr := tmp.Close(); err != nil || closeErr != nil || ctx.Err() != nil || os.Rename(tmp.Name(), dest) != nil {
		return false
	}
	if got := read(dest); got != string(data) || Restore(discussion.Cached(id, got, p), p) == "" || ctx.Err() != nil {
		return false
	}
	return saved == "" || save(saved)
}

func read(name string) string {
	f := regular(name)
	if f == nil {
		return ""
	}
	defer f.Close()
	maxBytes := int64(Discussion().Budget())
	st, err := f.Stat()
	if err != nil || st.Size() > maxBytes || time.Since(st.ModTime()) > lifetime {
		return ""
	}
	b, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil || int64(len(b)) > maxBytes {
		return ""
	}
	return string(b)
}

// Recovery prefers session state even after the node cache has expired.
func Recovery(dir, id string, p CompactionProfile, saved string) string {
	if p == Discussion() {
		if raw := discussion.Read(id, saved); raw != "" {
			return discussion.ForRecovery(raw, p)
		}
	}
	return discussion.ForRecovery(discussion.Cached(id, load(dir, id), p), p)
}

func Load(dir, id string) string {
	return discussion.Cached(id, load(dir, id), Discussion())
}

// load waits at most 250 ms for a capture of the session to finish, then reports no cache.
func load(dir, id string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
	defer cancel()
	return loadWithin(ctx, dir, id)
}

// loadWithin reads the session's cache once no capture holds its stripe, or "" when ctx ends first.
func loadWithin(ctx context.Context, dir, id string) string {
	if dir == "" || id == "" || !cacheOK(dir, false) {
		return ""
	}
	name := path(dir, id)
	unlock := acquire(ctx, name)
	if unlock == nil {
		return ""
	}
	defer unlock()
	return read(name)
}

func Prune(ctx context.Context, dir string, now time.Time) {
	if dir == "" || !cacheOK(dir, false) {
		return
	}
	root := filepath.Dir(path(dir, ""))
	entries, _ := os.ReadDir(root)
	for _, e := range entries {
		if ctx.Err() != nil {
			return
		}
		base, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok || len(base) != 64 {
			continue
		}
		if _, err := hex.DecodeString(base); err != nil {
			continue
		}
		name := filepath.Join(root, e.Name())
		unlock := acquire(ctx, name)
		if unlock == nil {
			return
		}
		if st, err := os.Lstat(name); err == nil && st.Mode().IsRegular() && now.Sub(st.ModTime()) > lifetime {
			_ = os.Remove(name)
		}
		unlock()
	}
}
