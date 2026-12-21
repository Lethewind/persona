package runtimereg

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"os"
	"slices"
	"sync"
)

// ForkLineMost bounds how far back a transcript's line is followed;
// ForkHeadMost how much of a transcript's first record is read for the session
// it was forked from (a first prompt may carry an image, and forkedFrom is its
// last key).
const (
	ForkLineMost = 64
	ForkHeadMost = 8 << 20
)

// ForkLineCache caches each transcript's line (ForkLine), by its path: the
// first records it is read from never change.
type ForkLineCache struct {
	mu  sync.Mutex
	of  map[string][]string
	max int
}

// NewForkLineCache returns a cache that retains at most max entries (0 uses the
// default bound).
func NewForkLineCache(max int) *ForkLineCache {
	if max <= 0 {
		max = 4000
	}
	return &ForkLineCache{of: map[string][]string{}, max: max}
}

// Line is ForkLine for transcript path p, resolving parent transcript paths via
// ownPath (the node maps a session id to its transcript file).
func (c *ForkLineCache) Line(p string, ownPath func(string) string, validID func(string) bool) []string {
	if c == nil || p == "" {
		return nil
	}
	c.mu.Lock()
	line, ok := c.of[p]
	c.mu.Unlock()
	if ok {
		return line
	}
	seen := map[string]bool{p: true}
	for at := p; at != "" && len(line) < ForkLineMost; {
		parent, whole := ForkedFrom(at, validID)
		if !whole {
			return line // being written: not kept
		}
		if parent == "" || seen[parent] {
			break
		}
		seen[parent] = true
		line = append(line, parent)
		at = ownPath(parent)
	}
	c.mu.Lock()
	if len(c.of) > c.max {
		clear(c.of)
	}
	c.of[p] = line
	c.mu.Unlock()
	return line
}

// ForkedFrom is the session the transcript at path was forked from (its first
// record's forkedFrom.sessionId), "" for none; whole is false while that record
// is still being written (no end of line yet, within ForkHeadMost).
func ForkedFrom(path string, validID func(string) bool) (parent string, whole bool) {
	f, err := os.Open(path)
	if err != nil {
		return "", true // nothing to read: the line ends here
	}
	defer f.Close()
	line, err := bufio.NewReaderSize(io.LimitReader(f, ForkHeadMost), 64<<10).ReadBytes('\n')
	if errors.Is(err, io.EOF) {
		return "", len(line) >= ForkHeadMost // past the bound: given up on, not waited for
	}
	if err != nil {
		return "", true
	}
	var r struct {
		ForkedFrom struct {
			SessionID string `json:"sessionId"`
		} `json:"forkedFrom"`
	}
	if json.Unmarshal(line, &r) != nil || !validID(r.ForkedFrom.SessionID) {
		return "", true
	}
	return r.ForkedFrom.SessionID, true
}

// AliasesOf is what the conversation of a runtime's row under id, transcript t
// here, is known by besides id: t, then the sessions t was forked from, newest
// first, back to id or to a session another row lists (listed), where its line
// is another conversation's; then the sessions the row says it ran in before t
// (earlier), but one another row lists.
func AliasesOf(id, t string, earlier []string, listed func(string) bool, forkLine []string) []string {
	out := []string{t}
	for _, s := range forkLine {
		if s == id || listed(s) {
			break
		}
		out = append(out, s)
	}
	for _, s := range earlier {
		if s != id && !listed(s) && !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}
