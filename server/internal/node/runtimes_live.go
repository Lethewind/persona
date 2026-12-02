package node

import (
	"encoding/json"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

const (
	maxRuntimeLiveVerbRunes       = 120
	maxRuntimeLiveRetryErrorRunes = 256
	// liveAtMillis formats timestamps with millisecond precision so Web token-rate
	// measuring uses the runtime's generation clock even when nanoseconds happen to be 0.
	liveAtMillis = "2006-01-02T15:04:05.000Z"
)

// runtimeLiveEntry tracks the last live status pushed to the hub for a watched runtime session.
type runtimeLiveEntry struct {
	host *runtimeConn
	live *proto.SessionLive
}

// runtimeLiveEvent handles a runtime's "session.live" push for one of its working, watched sessions.
// Claude terminal panes remain owned by claudestatus.go and ignore runtime live pushes.
func (n *Node) runtimeLiveEvent(h *runtimeConn, params json.RawMessage) {
	var p struct {
		SessionID string             `json:"session_id"`
		Live      *proto.SessionLive `json:"live"`
	}
	if json.Unmarshal(params, &p) != nil || p.SessionID == "" {
		return
	}
	if !n.runtimes.owns(h, p.SessionID) || n.livePane(p.SessionID) != "" {
		return
	}
	sanitized := sanitizeRuntimeLive(p.Live, time.Now())
	if out, send := n.runtimes.setLive(h, p.SessionID, sanitized); send {
		n.pushLive(p.SessionID, out)
	}
}

func sanitizeRuntimeLive(in *proto.SessionLive, now time.Time) *proto.SessionLive {
	if in == nil {
		return nil
	}
	cp := *in
	cp.Verb = clipLiveLine(cp.Verb, maxRuntimeLiveVerbRunes)
	cp.RetryError = clipLiveLine(cp.RetryError, maxRuntimeLiveRetryErrorRunes)
	if cp.ElapsedS < 0 {
		cp.ElapsedS = 0
	}
	if cp.TokensDown < 0 {
		cp.TokensDown = 0
	}
	if cp.ThoughtS < 0 {
		cp.ThoughtS = 0
	}
	if cp.RetryAttempt < 0 {
		cp.RetryAttempt = 0
	}
	if cp.RetryMax < 0 {
		cp.RetryMax = 0
	}
	if cp.Verb == "" && cp.ElapsedS == 0 && cp.TokensDown == 0 && !cp.Thinking && cp.ThoughtS == 0 && !cp.Paused &&
		cp.RetryError == "" && cp.RetryAttempt == 0 && cp.RetryMax == 0 {
		return nil
	}
	cp.At = formatRuntimeLiveAt(cp.At, now)
	return &cp
}

func formatRuntimeLiveAt(raw string, now time.Time) string {
	t := now
	if s := strings.TrimSpace(raw); s != "" {
		if parsed, err := time.Parse(time.RFC3339Nano, s); err == nil {
			t = parsed
		}
	}
	t = t.UTC()
	if t.Nanosecond() == 0 {
		return t.Format(liveAtMillis)
	}
	return t.Format(time.RFC3339Nano)
}

func clipLiveLine(s string, maxRunes int) string {
	s = strings.TrimSpace(strings.Join(strings.Fields(s), " "))
	if s == "" {
		return ""
	}
	if r := []rune(s); len(r) > maxRunes {
		return string(r[:maxRunes])
	}
	return s
}

// setLive records a runtime's live status for a watched working session and reports whether the hub should be notified.
func (b *runtimeRegistry) setLive(h *runtimeConn, id string, live *proto.SessionLive) (*proto.SessionLive, bool) {
	if b == nil || h == nil || id == "" {
		return nil, false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if live == nil {
		prev, ok := b.live[id]
		if !ok || prev.host != h {
			return nil, false
		}
		delete(b.live, id)
		return nil, true
	}
	if b.conns[h.serial] != h || b.owner[id] != h {
		return nil, false
	}
	if _, watching := b.watching[id]; !watching {
		return nil, false
	}
	h.mu.Lock()
	watched := h.watched[id]
	row, hasRow := h.rowLocked(id)
	h.mu.Unlock()
	if !watched || !hasRow || row.Status != proto.StatusWorking {
		return nil, false
	}
	if prev, ok := b.live[id]; ok && prev.host == h && sameLive(prev.live, live) {
		return nil, false
	}
	if b.live == nil {
		b.live = map[string]runtimeLiveEntry{}
	}
	b.live[id] = runtimeLiveEntry{host: h, live: live}
	return live, true
}

// clearLive drops any cached live status for id and reports whether a non-nil status had been pushed.
func (b *runtimeRegistry) clearLive(id string) bool {
	if b == nil || id == "" {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, ok := b.live[id]; !ok {
		return false
	}
	delete(b.live, id)
	return true
}

// reconcileLive drops cached live entries whose session is no longer owned by the same connected runtime,
// is no longer watched, or is no longer working, returning the session IDs that need a live: null push.
func (b *runtimeRegistry) reconcileLive() []string {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.live) == 0 {
		return nil
	}
	var cleared []string
	for id, entry := range b.live {
		keep := false
		if entry.host != nil && b.conns[entry.host.serial] == entry.host && b.owner[id] == entry.host {
			if _, watching := b.watching[id]; watching {
				entry.host.mu.Lock()
				watched := entry.host.watched[id]
				row, hasRow := entry.host.rowLocked(id)
				entry.host.mu.Unlock()
				keep = watched && hasRow && row.Status == proto.StatusWorking
			}
		}
		if !keep {
			delete(b.live, id)
			cleared = append(cleared, id)
		}
	}
	return cleared
}
