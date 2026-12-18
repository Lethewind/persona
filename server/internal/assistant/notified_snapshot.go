package assistant

import (
	"context"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/notifylog"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
)

// The snapshot's "recently notified" section (#20904). Repeat notifications are held back only at delivery (the same
// related key interrupts at most once in 12 hours, push_decision), so the model itself did not know what it had just
// told the user and could send the same thing again in other words. The section lists the last few notifications
// from the durable log (internal/assistant/notifylog) so it can see them. It carries only what the owner already saw
// in their Notifications list, less: the title (clipped), the level and the time; never the body, never a held-back
// notice's reason, and nothing said in a space other than the main one (what is said there stays there, health.md).
//
// Titles are not all the assistant's own words: a notification record can hold text copied from outside (an external
// watch's mail subject). So the section lists only the records of the sources whose title the assistant or a routine
// wrote (notifiedSource), and renders every title as a quoted, escaped, unmistakably untrusted string.
const (
	notifiedSnapshotWindow = notifylog.SnapshotWindow // the delivery dedup window: older ones no longer suppress anything
	notifiedSnapshotMax    = notifylog.SnapshotMax
	notifiedSnapshotTitle  = notifylog.SnapshotTitle // runes of a title: enough to recognise the matter
	// notifiedColdWait is how long a message waits for the log's first read after a restart before it says the list
	// is unavailable. The read itself runs on, off the message's way.
	notifiedColdWait = 300 * time.Millisecond
)

// notifiedSource says whether a record of this kind and source is one the section lists: what notify_user sent (with
// the two decisions that change its source) and what a routine's run told the owner. Everything else a record can be
// (an external watch's match, a phone notice, a push a gate held for another card) stays out: its title is somebody
// else's text, or it is no notification the assistant chose to send.
func notifiedSource(kind assistantwire.NotificationKind, source string) bool {
	switch kind {
	case assistantwire.NotificationKindNotifyUser:
		return source == cardNotifyUser || source == cardNotifyScheduled || source == cardNotifyOwnerAsked
	case assistantwire.NotificationKindRoutinePush:
		switch source {
		case "routine_done", cardScheduleFailed, cardScheduleSkipped, cardScheduleStreak, cardScheduleRecovered,
			cardScheduleLimitRetry, cardBriefFallback:
			return true
		}
	}
	return false
}

// notifiedView is the log as of its last change, for a turn: it never waits for the log's lock, which a Postgres
// write holds. After a restart the first message starts the read and waits notifiedColdWait for it; ok is false when
// the log is still not in (the list is then unavailable, which is not an empty one: the node reports a section that
// went missing as gone).
func (s *Service) notifiedView(ctx context.Context) ([]assistantwire.NotificationRecord, bool) {
	if v, ok := s.notifyLog().View(); ok {
		return v, true
	}
	done := s.warmNotifications()
	select {
	case <-done:
	case <-time.After(notifiedColdWait):
	case <-ctx.Done():
	}
	return s.notifyLog().View()
}

// warmNotifications reads the log into memory in the background (once at a time) and returns a channel closed when
// that read is over, whether it worked or not (a failed read is tried again by the next message).
func (s *Service) warmNotifications() <-chan struct{} {
	s.notifs.warmMu.Lock()
	defer s.notifs.warmMu.Unlock()
	if ch := s.notifs.warmCh; ch != nil {
		return ch
	}
	ch := make(chan struct{})
	s.notifs.warmCh = ch
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		s.notifs.mu.Lock()
		err := s.notifyLog().LoadLocked(ctx)
		s.notifs.mu.Unlock()
		if err != nil {
			s.logf("assistant: read notifications for the snapshot: %v", err)
		}
		s.notifs.warmMu.Lock()
		s.notifs.warmCh = nil
		s.notifs.warmMu.Unlock()
		close(ch)
	}()
	return ch
}

// snapshotNotified is the notifications the snapshot lists at now (oldest first, at most notifiedSnapshotMax of the
// newest) and how many fell in the window. It reads the in-memory book on every message, not the cached snapshot's
// 45-second-old view: what was sent a moment ago is exactly what must not be sent again. ok is false when the log
// cannot be read yet.
func (s *Service) snapshotNotified(ctx context.Context, now time.Time) (list []prompts.SnapshotNotified, total int, ok bool) {
	if _, ok := s.notifiedView(ctx); !ok {
		return nil, 0, false
	}
	return s.readNotified(ctx, now)
}

// readNotified lists from the view already published; it never waits.
func (s *Service) readNotified(ctx context.Context, now time.Time) ([]prompts.SnapshotNotified, int, bool) {
	v, ok := s.notifyLog().View()
	if !ok {
		return nil, 0, false
	}
	list, total := notifiedForSnapshot(v, now, s.location(ctx))
	return list, total, true
}

// notifiedForSnapshot keeps the root call sites and the combination Filters test on the real root allowlist; the
// filter/window/clip/truncation implementation is the pure notifylog.SnapshotList (B2 extraction).
func notifiedForSnapshot(items []assistantwire.NotificationRecord, now time.Time, loc *time.Location) ([]prompts.SnapshotNotified, int) {
	return notifylog.SnapshotList(items, now, loc, notifiedSource)
}

// contextRevisions numbers the snapshots the hub makes, in the order their live parts were read: a node that has
// already sent a newer one can tell an older answer that came late (assistantwire.ContextResult.Revision). The number
// is a clock reading that never goes back, so it also keeps its order across a hub restart.
type contextRevisions struct {
	mu   sync.Mutex
	last int64
}

// readLive runs read and numbers its result in one step: two snapshots are numbered in the order they read.
func (c *contextRevisions) readLive(read func()) int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	read()
	c.last = max(c.last+1, time.Now().UnixNano())
	return c.last
}
