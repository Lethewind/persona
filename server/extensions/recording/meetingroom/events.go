package meetingroom

import (
	"sync"
	"time"
)

// meetingEvent is the coalesced meeting_live event payload.
type meetingEvent struct {
	Type        string
	RecordingID string
	Changed     []string
	Revs        map[string]int64
}

// MeetingEvent is the exported alias.
type MeetingEvent = meetingEvent

// eventCoalescer merges part-change notifications per recording into at most
// one event per coalesceWindow (the legacy liveEvery = 1s), unioning parts.
// It is timer-free in its pure form: Flush(now) decides whether an event is
// due; the host's scheduler calls it. Tests drive it with a fake clock and
// channel barriers, never time.Sleep.
type eventCoalescer struct {
	mu      sync.Mutex
	pending map[string]map[string]bool
	last    map[string]time.Time
	window  time.Duration
	now     func() time.Time
}

func newEventCoalescer(now Clock) *eventCoalescer {
	n := time.Now
	if now != nil {
		n = now.Now
	}
	return &eventCoalescer{
		pending: map[string]map[string]bool{},
		last:    map[string]time.Time{},
		window:  time.Second,
		now:     n,
	}
}

// SetWindow overrides the coalesce window.
func (c *eventCoalescer) SetWindow(d time.Duration) { c.window = d }

// Mark records changed parts for recording. It returns the time at which the
// next flush is due (zero when one is already scheduled/last event recent).
func (c *eventCoalescer) Mark(id string, parts ...string) time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.pending[id] == nil {
		c.pending[id] = map[string]bool{}
	}
	for _, p := range parts {
		c.pending[id][p] = true
	}
	now := c.now()
	if last := c.last[id]; !last.IsZero() && now.Sub(last) < c.window {
		return last.Add(c.window)
	}
	return now
}

// Due reports whether a flush is due at now for id.
func (c *eventCoalescer) Due(id string, now time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.pending[id]) == 0 {
		return false
	}
	last := c.last[id]
	return last.IsZero() || !now.Before(last.Add(c.window))
}

// Flush takes the pending parts for id and builds the event with the supplied
// revision map. It returns ok=false when nothing is pending or the window has
// not elapsed.
func (c *eventCoalescer) Flush(id string, revs map[string]int64, now time.Time) (meetingEvent, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	partsSet := c.pending[id]
	if len(partsSet) == 0 {
		return meetingEvent{}, false
	}
	last := c.last[id]
	if !last.IsZero() && now.Before(last.Add(c.window)) {
		return meetingEvent{}, false
	}
	parts := make([]string, 0, len(partsSet))
	for p := range partsSet {
		parts = append(parts, p)
	}
	delete(c.pending, id)
	c.last[id] = now
	revCopy := map[string]int64{}
	for k, v := range revs {
		revCopy[k] = v
	}
	return meetingEvent{Type: EventMeetingLive, RecordingID: id, Changed: parts, Revs: revCopy}, true
}

// Pending reports the pending part count (tests).
func (c *eventCoalescer) Pending(id string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.pending[id])
}
