package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const assistantContributionID = "macro-radar"

type app struct {
	mu          sync.RWMutex
	cfg         Config
	store       *Store
	fetcher     *Fetcher
	hub         *ext.Hub
	loc         *time.Location
	dataDir     string
	token       string
	socket      string
	now         func() time.Time
	disableAuto bool // tests can disable background polling
}

func newApp() *app {
	return &app{
		cfg:     defaultConfig(),
		fetcher: newFetcher(),
		socket:  ext.Env().Socket,
		now:     time.Now,
	}
}

func (a *app) init(ctx context.Context, in *ext.Init, hub *ext.Hub) (map[string]any, error) {
	cfg := defaultConfig()
	if err := in.Config(&cfg); err != nil {
		return nil, err
	}
	cfg = cfg.normalized()

	dir := strings.TrimSpace(in.Info().DataDir)
	if dir == "" {
		dir = strings.TrimSpace(ext.Env().Data)
	}
	if dir == "" {
		return nil, errors.New("扩展数据目录不可用")
	}

	tz := strings.TrimSpace(in.Hub.Timezone)
	loc, err := time.LoadLocation(tz)
	if tz == "" || err != nil {
		loc, err = time.LoadLocation("Asia/Shanghai")
		if err != nil {
			loc = time.Local
		}
	}

	if err := a.setup(dir, loc, cfg, hub); err != nil {
		return nil, err
	}

	// Start background sync loop without blocking initialize or test shutdown.
	if !a.disableAuto && a.fetcher != nil {
		go a.syncLoop(ctx)
	}
	return nil, nil
}

func (a *app) setup(dir string, loc *time.Location, cfg Config, hub *ext.Hub) error {
	st, err := openStore(dir, loc, a.now)
	if err != nil {
		return err
	}
	tok, err := loadOrCreateToken(dir)
	if err != nil {
		return err
	}
	a.mu.Lock()
	a.store = st
	a.dataDir = dir
	a.token = tok
	a.loc = loc
	a.cfg = cfg.normalized()
	a.hub = hub
	a.mu.Unlock()
	return nil
}

func (a *app) getStore() *Store {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.store
}

func (a *app) getConfig() Config {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.cfg
}

func (a *app) getLoc() *time.Location {
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.loc != nil {
		return a.loc
	}
	return time.Local
}

// handleCredentials injects Unix socket path and Bearer token into macro-radar-api for the assistant.
func (a *app) handleCredentials(ctx context.Context, _ ext.Empty) (map[string]any, error) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	env := map[string]string{}
	if a.socket != "" && a.token != "" {
		env["MACRO_RADAR_API_SOCKET"] = a.socket
		env["MACRO_RADAR_API_TOKEN"] = a.token
	}
	return map[string]any{"env": env}, nil
}

func (a *app) syncLoop(ctx context.Context) {
	// Wait briefly before first sync so short-lived conformance tests exit cleanly without triggering network I/O.
	timer := time.NewTimer(2 * time.Second)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return
	case <-timer.C:
	}

	a.syncNow(ctx)

	interval := time.Duration(a.getConfig().SyncIntervalMinutes) * time.Minute
	if interval < 15*time.Minute {
		interval = 15 * time.Minute
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			a.syncNow(ctx)
		}
	}
}

func (a *app) syncNow(ctx context.Context) (int, int, map[string]SourceSync) {
	st := a.getStore()
	if st == nil || a.fetcher == nil {
		return 0, 0, nil
	}
	d := st.Snapshot()
	cfg := a.getConfig()
	now := a.now()
	loc := a.getLoc()

	syncCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()

	fetched, markets, stats := a.fetcher.SyncAll(syncCtx, cfg, d.ThemeRules, now, loc)
	added, updated, err := st.MergeSynced(fetched, markets, stats)
	if err == nil {
		a.notifyUpdated()
	}
	return added, updated, stats
}

func (a *app) notifyUpdated() {
	a.mu.RLock()
	hub := a.hub
	st := a.store
	cfg := a.cfg
	loc := a.loc
	a.mu.RUnlock()
	if hub == nil {
		return
	}
	_ = hub.Invalidate("")
	_ = hub.ConnectorChanged(connectorID, wire.ConnectorScopeInbox)
	if st != nil {
		sum := summarizeData(st.Snapshot(), cfg, a.now(), loc)
		if sum.NextFocusTitle != "" && sum.NextFocusDays >= 0 && sum.NextFocusDays <= cfg.RemindDays {
			tone := wire.ToneCaution
			if sum.NextFocusDays <= 1 {
				tone = wire.ToneDanger
			}
			_ = hub.Badge(uiNavID, strconv.Itoa(max(1, sum.Upcoming7dHighCount)), tone)
		} else {
			_ = hub.Badge(uiNavID, "", "")
		}
	}
}

func loadOrCreateToken(dir string) (string, error) {
	p := filepath.Join(dir, "api-token")
	if raw, err := os.ReadFile(p); err == nil {
		if t := strings.TrimSpace(string(raw)); len(t) >= 32 {
			return t, nil
		}
	}
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	tok := hex.EncodeToString(b)
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, []byte(tok+"\n"), 0o600); err != nil {
		return "", err
	}
	if err := os.Rename(tmp, p); err != nil {
		_ = os.Remove(tmp)
		return "", err
	}
	return tok, nil
}
