//go:build !assistant_shard || assistant_conversation

package assistant

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/dbpools/pooltest"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/searchindex"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

type poolSearchStore struct {
	searchindex.IndexStore
	roles *pooltest.Roles
}

func (s poolSearchStore) SearchReset(ctx context.Context) (int64, error) {
	if err := s.roles.Record(ctx, "SearchReset"); err != nil {
		return 0, err
	}
	return s.IndexStore.SearchReset(ctx)
}

func (s poolSearchStore) SearchCursors(ctx context.Context) ([]db.SearchCursorRow, error) {
	if err := s.roles.Record(ctx, "SearchCursors"); err != nil {
		return nil, err
	}
	return s.IndexStore.SearchCursors(ctx)
}

func (s poolSearchStore) PutSearchItems(ctx context.Context, machine, session, history string, after int, rows []db.SearchItemRow, reset bool) error {
	if err := s.roles.Record(ctx, "PutSearchItems"); err != nil {
		return err
	}
	return s.IndexStore.PutSearchItems(ctx, machine, session, history, after, rows, reset)
}

func (s poolSearchStore) SearchAssistantItems(ctx context.Context, machines, sessions, words []string, per int) ([]db.SearchHitRow, error) {
	if err := s.roles.Record(ctx, "SearchAssistantItems"); err != nil {
		return nil, err
	}
	return s.IndexStore.SearchAssistantItems(ctx, machines, sessions, words, per)
}

func backgroundSearchService(t *testing.T, st Store, index searchindex.IndexStore) *Service {
	t.Helper()
	if st == nil {
		st = &platformtest.MemStore{}
	}
	f := newFakeHub().withMachine()
	f.setSessions("server", proto.Session{MachineID: "server", SessionID: "chat", Assistant: true, Rev: 1, Status: proto.StatusIdle, UpdatedAt: time.Now()})
	s := newServiceOn(t, f, st)
	s.searchIndex().UseIndexFakes((&chatFeed{items: map[string][]proto.Item{"chat": {msg(1, "user", "hello background pool")}}}).fetch, index)
	return s
}

func TestSearchLoopUsesBackgroundPoolWhenForegroundSaturated(t *testing.T) {
	t.Run("role-checked store", func(t *testing.T) {
		store := newMemSearch()
		roles := pooltest.NewRoles()
		s := backgroundSearchService(t, nil, poolSearchStore{store, roles})
		pooltest.StartLoop(t, s.searchIndex().Loop)
		waitFor(t, "background index write", func() bool {
			rows, err := store.SearchCursors(t.Context())
			return err == nil && len(rows) == 1
		})
		roles.Require(t, db.PoolBackground, "SearchReset", "SearchCursors", "PutSearchItems")
		roles.AllowForeground()
		if ans := s.searchIndex().AnswerQuery(db.WithRole(t.Context(), db.PoolForeground), "hello"); len(ans.Results) != 1 {
			t.Fatalf("foreground search results = %+v", ans.Results)
		}
		roles.Require(t, db.PoolForeground, "SearchAssistantItems")
	})

	t.Run("postgres pool", func(t *testing.T) {
		database := pooltest.OpenManager(t)
		s := backgroundSearchService(t, database, database)
		s.logicalHistory().SetIndexReadTimeout(50 * time.Millisecond) // the sweep's logical index read waits out the held foreground pool, 2 s
		pooltest.HoldForeground(t, database)
		pooltest.StartLoop(t, s.searchIndex().Loop)
		waitFor(t, "committed background index entry", func() bool {
			hits, err := database.SearchAssistantItems(db.Background(t.Context()), []string{"server"}, []string{"chat"}, []string{"hello"}, 5)
			return err == nil && len(hits) == 1
		})
	})
}

type poolSourceSyncExt struct {
	ExtensionTools
	pooltest.SourceSync
}

func backgroundSourceSyncService(t *testing.T, st Store, outbox OutboxStore, roles *pooltest.Roles) *Service {
	t.Helper()
	b := NewBusHub(BusOptions{Outbox: outbox})
	s := newServiceOnOpts(t, newFakeHub(), st, Options{Hub: b})
	s.SetExtensions(poolSourceSyncExt{SourceSync: pooltest.SourceSync{Roles: roles}})
	b.svc = s
	close(b.helloed)
	return s
}

func TestSourceSyncLoopUsesBackgroundPoolWhenForegroundSaturated(t *testing.T) {
	t.Run("role-checked store", func(t *testing.T) {
		roles := pooltest.NewRoles()
		s := backgroundSourceSyncService(t, nil, pooltest.SourceOutbox{Roles: roles}, roles)
		pooltest.StartLoop(t, s.sourceSyncLoop)
		// A dropped push can precede the count refresh in the same sweep.
		waitFor(t, "source sync outbox count refresh", func() bool { return roles.Saw("OutboxCount") })
		roles.Require(t, db.PoolBackground, "OutboxDropSourcePushes", "OutboxCount", "SourceSyncIncidents", "QueueSourceSyncNotices")
		roles.AllowForeground()
		if _, err := s.readSourceSyncFacts(db.WithRole(t.Context(), db.PoolForeground), time.Now(), "en", false); err != nil {
			t.Fatal(err)
		}
		roles.Require(t, db.PoolForeground, "SourceSyncIncidents")
	})

	t.Run("postgres pool", func(t *testing.T) {
		database := pooltest.OpenManager(t)
		roles := pooltest.NewRoles()
		s := backgroundSourceSyncService(t, database, database, roles)
		at := time.Now().Add(-time.Minute)
		if err := database.OutboxAdd(t.Context(), db.OutboxItem{ID: connectorwire.SyncNoticePrefix + "obsolete", Kind: outboxPush, Body: []byte(`{}`), CreatedAt: at}, 1, at); err != nil {
			t.Fatal(err)
		}
		pooltest.HoldForeground(t, database)
		pooltest.StartLoop(t, s.sourceSyncLoop)
		waitFor(t, "source sync PostgreSQL sweep", func() bool {
			count, err := database.OutboxCount(db.Background(t.Context()))
			return err == nil && count == 0 && roles.Saw("QueueSourceSyncNotices")
		})
		roles.Require(t, db.PoolBackground, "SourceSyncIncidents", "QueueSourceSyncNotices")
	})
}

func TestSuperviseLoopUsesBackgroundPoolWhenForegroundSaturated(t *testing.T) {
	m, roles := newFleetMem(), pooltest.NewRoles()
	st := &fleetOver{fleetMem: m, setting: func(ctx context.Context, key string, out any) (bool, error) {
		if err := roles.Record(ctx, "Setting:"+key); err != nil {
			return false, err
		}
		return m.Setting(ctx, key, out)
	}, putSetting: func(ctx context.Context, key string, v any) error {
		if err := roles.Record(ctx, "PutSetting:"+key); err != nil {
			return err
		}
		return m.PutSetting(ctx, key, v)
	}}
	roles.AllowForeground()
	s := newServiceOn(t, newFakeHub(), st)
	roles.HoldForeground()
	pooltest.StartLoop(t, s.superviseLoop)
	waitFor(t, "supervision ledger write", func() bool { return roles.Saw("PutSetting:" + taskTurnsKey) })
	roles.Require(t, db.PoolBackground, "Setting:"+taskTurnsKey, "PutSetting:"+taskTurnsKey)
}
