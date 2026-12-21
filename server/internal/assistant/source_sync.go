package assistant

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/externalsources"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/deeplink"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
)

type sourceSyncReader interface {
	SourceSyncIncidents(context.Context) ([]connectorwire.SyncIncident, error)
}

// sourceSyncFacts reads live state outside the cached conversation snapshot.
// A source that recovered should never be present in the next turn's context.
func (s *Service) sourceSyncFacts(ctx context.Context, now time.Time, lang i18n.Lang, brief bool) []string {
	lines, _ := s.readSourceSyncFacts(ctx, now, lang, brief)
	return lines
}

func (s *Service) readSourceSyncFacts(ctx context.Context, now time.Time, lang i18n.Lang, brief bool) ([]string, error) {
	source, ok := s.ext.(sourceSyncReader)
	if !ok {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	incidents, err := source.SourceSyncIncidents(ctx)
	var lines []string
	web, webLoaded := "", false
	for _, incident := range incidents {
		if !incident.Health.AlertableAt(now) || brief && incident.Health.State != connectorwire.SyncReconnect && !incident.SustainedFor(now, time.Hour) {
			continue
		}
		if !webLoaded {
			web, webLoaded = s.webBase(ctx), true
		}
		lines = append(lines, externalsources.Copy(lang, incident, web))
	}
	slices.Sort(lines)
	return slices.Compact(lines), err
}

func (s *Service) addSourceSyncToSnapshot(ctx context.Context, snapshot *prompts.Snapshot) {
	lang := s.lang(ctx)
	snapshot.SourceSync = s.sourceSyncFacts(ctx, snapshot.Now, lang, false)
	if len(snapshot.SourceSync) > 0 {
		snapshot.SourceSyncHeading = i18n.T(lang, "source-sync.heading")
	}
}

const sourceSyncTick = 30 * time.Second

type sourceSyncQueue interface {
	sourceSyncReader
	QueueSourceSyncNotices(context.Context, time.Time, func(connectorwire.SyncNotice) assistantwire.Notification) error
}

type sourceSyncCleanup interface {
	OutboxDropSourcePushes(context.Context, string, time.Time, []string) error
}

// Sweep on its own clock so an hour or day threshold can elapse between source
// runs. The briefing can be off and cannot change the push thresholds.
func (s *Service) sourceSyncLoop(ctx context.Context) {
	ctx = db.Background(ctx)
	b, ok := s.currentHub().(*BusHub)
	if !ok || b.out == nil {
		return
	}
	source, canQueue := s.ext.(sourceSyncQueue)
	store, canClean := b.out.store.(sourceSyncCleanup)
	if !canQueue || !canClean {
		return
	}
	var stopped <-chan struct{}
	if host, ok := source.(interface {
		Started() <-chan struct{}
		Stopped() <-chan struct{}
	}); ok {
		stopped = host.Stopped()
		select {
		case <-ctx.Done():
			return
		case <-stopped:
			return
		case <-host.Started():
		}
	}
	tick := time.NewTicker(sourceSyncTick)
	defer tick.Stop()
	for {
		if err := s.sweepSourceSync(ctx, b, source, store); err != nil && ctx.Err() == nil {
			s.logf("source sync: could not queue or reconcile notices")
		}
		select {
		case <-ctx.Done():
			return
		case <-stopped:
			return
		case <-tick.C:
		}
	}
}

func (s *Service) sweepSourceSync(ctx context.Context, b *BusHub, source sourceSyncQueue, store sourceSyncCleanup) error {
	if b.drQuarantined() {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	at := time.Now().UTC().Truncate(time.Microsecond)
	lang := s.lang(ctx)
	web := s.webBase(ctx)
	// Reconcile canceled rows even while the hub is offline. handOver does the
	// same check again against current health before sending.
	incidents, cleanupErr := source.SourceSyncIncidents(ctx)
	if cleanupErr == nil {
		var keep []string
		for _, n := range connectorwire.SyncNotices(incidents, at, false) {
			keep = append(keep, n.ID())
		}
		cleanupErr = store.OutboxDropSourcePushes(ctx, connectorwire.SyncNoticePrefix, at, keep)
	}
	queueErr := source.QueueSourceSyncNotices(ctx, at, func(n connectorwire.SyncNotice) assistantwire.Notification {
		level := assistantwire.LevelP1
		if n.Level == connectorwire.SyncNoticeUrgent {
			level = assistantwire.LevelP0
		}
		return Notification{ID: n.ID(), Kind: NotifyPush, Level: level, RelatedKey: n.RelatedKey(),
			Title: i18n.T(lang, "source-sync.heading"), Body: externalsources.Copy(lang, n.Incident, web),
			// PushLinkOK permits only a bare in-app path; the absolute repair
			// destination remains in Body for clients rendering message text.
			Link: deeplink.Settings("", "")}
	})
	// Each source transaction is independent. Earlier commits still need a
	// wake-up when a later source could not be read or written.
	b.refreshOutboxCount(ctx)
	b.wakeOutbox()
	return errors.Join(cleanupErr, queueErr)
}
