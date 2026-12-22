package agents

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/sessionlist"
)

func TestPagedSourceFailureDropsStaleRows(t *testing.T) {
	a := &memSource{name: "first", sessions: []AgentSession{{SessionKey: "a"}}}
	b := &memSource{name: "second", sessions: []AgentSession{{SessionKey: "b"}}}
	s := NewService(nil, nil, nil, a, b)
	first, err := s.ListPage(context.Background(), sessionlist.Options{})
	if err != nil || first.Total != 2 {
		t.Fatalf("baseline: %+v %v", first, err)
	}
	b.fail = errors.New("demo source unavailable")
	s.Updated("second", nil)
	page, err := s.ListPage(context.Background(), sessionlist.Options{Since: first.Revision})
	if err != nil || page.Total != 1 || len(page.Remove) != 1 || page.Remove[0] != "second:b" {
		t.Fatalf("failed source: %+v %v", page, err)
	}
}

func TestPagedCanceledRequestKeepsIndexedRows(t *testing.T) {
	var logs []string
	logf := func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }
	a := &memSource{name: "first", sessions: []AgentSession{{SessionKey: "a"}}}
	b := &memSource{name: "second", sessions: []AgentSession{{SessionKey: "b"}}}
	s := NewService(nil, nil, logf, a, b)
	first, err := s.ListPage(context.Background(), sessionlist.Options{})
	if err != nil || first.Total != 2 {
		t.Fatalf("baseline: %+v %v", first, err)
	}
	b.fail = context.Canceled
	s.cache.invalidate("second", nil)
	if _, err := s.ListPage(context.Background(), sessionlist.Options{Since: first.Revision}); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled ListPage: %v", err)
	}
	if _, err := s.ListCounts(context.Background(), sessionlist.Options{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled ListCounts: %v", err)
	}
	if _, err := s.Sessions(context.Background(), "", ""); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled Sessions: %v", err)
	}
	if _, err := s.Search(context.Background(), "", "a"); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled Search: %v", err)
	}
	if len(logs) != 0 {
		t.Fatalf("canceled requests logged as source failures: %v", logs)
	}
	b.fail = nil
	page, err := s.ListPage(context.Background(), sessionlist.Options{Since: first.Revision})
	if err != nil || page.Total != 2 || len(page.Remove) != 0 || page.Revision != first.Revision {
		t.Fatalf("indexed rows dropped on cancel: %+v %v (was %s)", page, err, first.Revision)
	}
}

func TestReturnedSourceFailureIsLogged(t *testing.T) {
	var logs []string
	logf := func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }
	lone := &memSource{name: "lone", sessions: []AgentSession{{SessionKey: "a"}}}
	s := NewService(nil, nil, logf, lone)
	if _, err := s.ListPage(context.Background(), sessionlist.Options{}); err != nil {
		t.Fatal(err)
	}
	down := errors.New("gateway unreachable")
	lone.fail = down
	s.cache.invalidate("lone", nil)
	if _, err := s.ListPage(context.Background(), sessionlist.Options{}); !errors.Is(err, down) {
		t.Fatalf("ListPage: %v", err)
	}
	if _, err := s.Sessions(context.Background(), "", ""); !errors.Is(err, down) {
		t.Fatalf("Sessions: %v", err)
	}
	if _, err := s.Search(context.Background(), "", "a"); !errors.Is(err, down) {
		t.Fatalf("Search: %v", err)
	}
	for _, want := range []string{
		"agents: lone: paginated sessions: gateway unreachable",
		"agents: lone: sessions: gateway unreachable",
		"agents: lone: search: gateway unreachable",
	} {
		if !strings.Contains(strings.Join(logs, "\n"), want) {
			t.Fatalf("missing log %q in %v", want, logs)
		}
	}
}

func TestPagedLateInvalidatedSourceDoesNotResurrect(t *testing.T) {
	source := &memSource{name: "demo", sessions: []AgentSession{{SessionKey: "stale"}}}
	s := NewService(nil, nil, nil, source)
	source.during = func() { s.Updated("demo", nil) }
	page, err := s.ListPage(context.Background(), sessionlist.Options{})
	if err != nil || page.Total != 0 {
		t.Fatalf("stale list published: %+v %v", page, err)
	}
	source.during = nil
	source.sessions = []AgentSession{{SessionKey: "fresh"}}
	page, err = s.ListPage(context.Background(), sessionlist.Options{})
	if err != nil || page.Total != 1 {
		t.Fatalf("fresh list missing: %+v %v", page, err)
	}
}

func TestPagedRemovedSourceDoesNotResurrect(t *testing.T) {
	a := &memSource{name: "first", sessions: []AgentSession{{SessionKey: "a"}}}
	b := &memSource{name: "second", sessions: []AgentSession{{SessionKey: "b"}}}
	s := NewService(nil, nil, nil, a, b)
	a.during = func() { s.Remove("second") }
	page, err := s.ListPage(context.Background(), sessionlist.Options{})
	if err != nil || page.Total != 1 {
		t.Fatalf("removed source listed: %+v %v", page, err)
	}
	a.during = nil
	counts, err := s.ListCounts(context.Background(), sessionlist.Options{})
	if err != nil || counts.Total != 1 {
		t.Fatalf("removed source counted: %+v %v", counts, err)
	}
}

// The runtime palette's grammar is not a new spelling for a personal source's
// message search. Reject it before a provider is consulted instead of pretending
// its title-only index implements runtime operators and match evidence.
func TestPersonalAgentsRejectRuntimeSearch(t *testing.T) {
	source := &memSource{name: "example", fail: errors.New("provider should not be called")}
	service := NewService(nil, nil, nil, source)
	opts := sessionlist.Options{Search: "is:pinned needle"}
	for _, read := range []func() error{
		func() error { _, err := service.ListPage(context.Background(), opts); return err },
		func() error { _, err := service.ListPageWithCounts(context.Background(), opts); return err },
		func() error { _, err := service.ListCounts(context.Background(), opts); return err },
	} {
		var typed *sessionlist.Error
		if err := read(); !errors.As(err, &typed) || typed.Code != "invalid_query" {
			t.Fatalf("runtime search reached personal provider: %v", err)
		}
	}
}

type hookKV struct {
	KV
	mu        sync.Mutex
	onSetting func(key string)
}

func (h *hookKV) Setting(ctx context.Context, key string, out any) (bool, error) {
	h.mu.Lock()
	fn := h.onSetting
	h.mu.Unlock()
	if fn != nil {
		fn(key)
	}
	return h.KV.Setting(ctx, key, out)
}

func TestRefreshListIndexDoesNotWipeFreshlyCachedSource(t *testing.T) {
	ctx := context.Background()
	a := &memSource{name: "first", sessions: []AgentSession{{SessionKey: "a"}}}
	b := &memSource{name: "second", sessions: []AgentSession{{SessionKey: "b"}}, fail: errors.New("transient timeout")}
	var s *Service
	recovered := false
	logf := func(format string, args ...any) {
		if recovered || !strings.Contains(format, "paginated sessions") {
			return
		}
		recovered = true
		b.fail = nil
		s.PollOnce(ctx)
	}
	s = NewService(nil, nil, logf, a, b)
	if _, err := s.ListPage(ctx, sessionlist.Options{}); err != nil {
		t.Fatalf("initial ListPage: %v", err)
	}
	if !recovered {
		t.Fatal("expected recovery hook to run during failed refresh")
	}
	page, err := s.ListPage(ctx, sessionlist.Options{})
	if err != nil {
		t.Fatalf("subsequent ListPage: %v", err)
	}
	if page.Total != 2 {
		t.Fatalf("healthy cached source wiped from listIndex: got total=%d, want 2", page.Total)
	}
	counts, err := s.ListCounts(ctx, sessionlist.Options{})
	if err != nil || counts.Total != 2 {
		t.Fatalf("healthy cached source missing from ListCounts: %+v %v", counts, err)
	}
}

func TestHideReindexDoesNotResurrectRemovedSource(t *testing.T) {
	ctx := context.Background()
	old := time.Now().Add(-time.Hour).UnixMilli()
	src := &memSource{name: "gw", sessions: []AgentSession{
		{SessionKey: "a", RankTimeMs: old},
		{SessionKey: "b", RankTimeMs: old},
	}}
	kv := &hookKV{KV: &memKV{m: map[string][]byte{}}}
	s := NewService(kv, nil, nil, src)
	if _, err := s.ListPage(ctx, sessionlist.Options{}); err != nil {
		t.Fatal(err)
	}
	removeDone := make(chan struct{})
	var once sync.Once
	kv.mu.Lock()
	kv.onSetting = func(key string) {
		if key != prefsKey {
			return
		}
		// Wait until Hide's prefs.update has persisted the hidden entry so this fires during reindex -> indexSessions.
		var saved Prefs
		ok, err := kv.KV.Setting(ctx, prefsKey, &saved)
		if err != nil || !ok || len(saved.Hidden) == 0 {
			return
		}
		once.Do(func() {
			go func() {
				s.Remove("gw")
				close(removeDone)
			}()
			timer := time.NewTimer(50 * time.Millisecond)
			defer timer.Stop()
			select {
			case <-removeDone:
			case <-timer.C:
			}
		})
	}
	kv.mu.Unlock()

	if _, err := s.Hide(ctx, "gw:a"); err != nil {
		t.Fatal(err)
	}
	<-removeDone
	page, err := s.ListPage(ctx, sessionlist.Options{})
	if err != nil || page.Total != 0 {
		t.Fatalf("removed source resurrected in listIndex: %+v %v", page, err)
	}
}

func TestUnhideReindexesAfterCacheTTLExpires(t *testing.T) {
	ctx := context.Background()
	old := time.Now().Add(-time.Hour).UnixMilli()
	src := &memSource{name: "gw", sessions: []AgentSession{
		{SessionKey: "a", RankTimeMs: old},
		{SessionKey: "b", RankTimeMs: old},
	}}
	s := NewService(&memKV{m: map[string][]byte{}}, nil, nil, src)
	if _, err := s.ListPage(ctx, sessionlist.Options{}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Hide(ctx, "gw:a"); err != nil {
		t.Fatal(err)
	}
	// Simulate the user remaining on the page past cache.ttl (20s) before calling Unhide.
	s.cache.mu.Lock()
	e := s.cache.sessions["gw"]
	e.at = time.Now().Add(-time.Minute)
	s.cache.sessions["gw"] = e
	s.cache.mu.Unlock()

	if _, err := s.Unhide(ctx, "gw:a"); err != nil {
		t.Fatal(err)
	}
	page, err := s.listIndex.Query(sessionlist.Options{})
	if err != nil || page.Total != 2 {
		t.Fatalf("listIndex stayed stale after Unhide past cache TTL: got total=%d, want 2 err=%v", page.Total, err)
	}
}
