package nodebrowser

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

const (
	cdpProbeTTL     = 30 * time.Second
	cdpProbeTimeout = 5 * time.Second
)

type cdpVersionInfo struct {
	Browser              string `json:"Browser"`
	ProtocolVersion      string `json:"Protocol-Version"`
	WebSocketDebuggerURL string `json:"webSocketDebuggerUrl"`
}

var (
	cdpNow = time.Now

	cdpProbeCache struct {
		mu      sync.Mutex
		baseURL string
		at      time.Time
		ok      bool
		info    cdpVersionInfo
		note    string
	}
)

func invalidateCDPCache() {
	cdpProbeCache.mu.Lock()
	cdpProbeCache.at = time.Time{}
	cdpProbeCache.baseURL = ""
	cdpProbeCache.ok = false
	cdpProbeCache.info = cdpVersionInfo{}
	cdpProbeCache.note = ""
	cdpProbeCache.mu.Unlock()
}

// discoverCDP performs a read-only GET /json/version against the validated loopback CDP endpoint.
func discoverCDP(ctx context.Context, cfg cdpConfig) (cdpVersionInfo, error) {
	pctx, cancel := context.WithTimeout(ctx, cdpProbeTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(pctx, http.MethodGet, cfg.BaseURL+"/json/version", nil)
	if err != nil {
		return cdpVersionInfo{}, err
	}
	client := newLoopbackHTTPClient(cdpProbeTimeout)
	defer client.CloseIdleConnections()
	resp, err := client.Do(req)
	if err != nil {
		return cdpVersionInfo{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return cdpVersionInfo{}, fmt.Errorf("CDP /json/version returned HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, cdpVersionMaxBytes+1))
	if err != nil {
		return cdpVersionInfo{}, fmt.Errorf("read CDP /json/version: %w", err)
	}
	if len(body) > cdpVersionMaxBytes {
		return cdpVersionInfo{}, fmt.Errorf("CDP /json/version response exceeds %d bytes", cdpVersionMaxBytes)
	}
	var info cdpVersionInfo
	if err := json.Unmarshal(body, &info); err != nil {
		return cdpVersionInfo{}, fmt.Errorf("parse CDP /json/version: %w", err)
	}
	u, err := validateLoopbackWSURL(info.WebSocketDebuggerURL, cfg.Port)
	if err != nil {
		return cdpVersionInfo{}, err
	}
	info.WebSocketDebuggerURL = u.String()
	info.Browser = strings.TrimSpace(info.Browser)
	return info, nil
}

func probeCDP(ctx context.Context, cfg cdpConfig) (bool, cdpVersionInfo, string) {
	cdpProbeCache.mu.Lock()
	defer cdpProbeCache.mu.Unlock()
	now := cdpNow()
	if cdpProbeCache.baseURL == cfg.BaseURL && !cdpProbeCache.at.IsZero() && now.Sub(cdpProbeCache.at) < cdpProbeTTL {
		return cdpProbeCache.ok, cdpProbeCache.info, cdpProbeCache.note
	}
	info, err := discoverCDP(ctx, cfg)
	if err != nil {
		note := fmt.Sprintf(
			"Local Chromium CDP at %s is unreachable (%s). Start Chromium with --remote-debugging-port=%d --remote-debugging-address=127.0.0.1 and recheck.",
			cfg.BaseURL, err.Error(), cfg.Port,
		)
		// Do not poison the status cache when the caller canceled/timed out its own context.
		if ctx.Err() != nil {
			return false, cdpVersionInfo{}, note
		}
		cdpProbeCache.baseURL = cfg.BaseURL
		cdpProbeCache.at = cdpNow()
		cdpProbeCache.ok = false
		cdpProbeCache.info = cdpVersionInfo{}
		cdpProbeCache.note = note
		return false, cdpVersionInfo{}, note
	}
	cdpProbeCache.baseURL = cfg.BaseURL
	cdpProbeCache.at = cdpNow()
	cdpProbeCache.ok = true
	cdpProbeCache.info = info
	cdpProbeCache.note = ""
	return true, info, ""
}

// cdpStatus answers browser.status on Linux nodes.
// When neither PERSONA_BROWSER_CDP_URL nor PERSONA_BROWSER_CDP_PORT is set, it returns a zero proto.Browser immediately
// without opening any sockets.
func cdpStatus(ctx context.Context) proto.Browser {
	cfg, configured, err := loadCDPConfig()
	if !configured {
		return proto.Browser{}
	}
	if err != nil {
		return proto.Browser{
			Backend:   cdpBackendName,
			Installed: true,
			SetUp:     true,
			Analytics: "off",
			Ready:     false,
			Note:      "Invalid Linux Chromium CDP configuration: " + err.Error(),
		}
	}
	ok, info, note := probeCDP(ctx, cfg)
	return proto.Browser{
		Backend:   cdpBackendName,
		Installed: true,
		SetUp:     true,
		Analytics: "off",
		Ready:     ok,
		Version:   info.Browser,
		Note:      note,
	}
}

var errLinuxCDPLifecycle = errors.New("Linux nodes use a local loopback Chromium CDP browser configured via PERSONA_BROWSER_CDP_PORT or PERSONA_BROWSER_CDP_URL, not ego lite installation")
