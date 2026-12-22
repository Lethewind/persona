package nodebrowser

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/browsersite"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type browserCallParams struct {
	Session      string                   `json:"session"`
	Script       string                   `json:"script"`
	Look         bool                     `json:"look"`
	Full         bool                     `json:"full"`
	Screenshot   bool                     `json:"screenshot"`
	TimeoutMS    int                      `json:"timeout_ms"`
	SitePolicy   string                   `json:"site_policy"`
	AllowedSites []string                 `json:"allowed_sites"`
	Probe        bool                     `json:"probe"`
	Secrets      *proto.BrowserSecretFill `json:"secrets"`
}

func parseBrowserCallParams(params json.RawMessage) (browserCallParams, error) {
	var p browserCallParams
	if err := json.Unmarshal(params, &p); err != nil {
		return p, err
	}
	if p.Session == "" || (!p.Look && !p.Probe && strings.TrimSpace(p.Script) == "") {
		return p, errors.New("browser.call: need a session and a script")
	}
	if p.Secrets != nil && (p.Look || p.Probe) {
		return p, errors.New("browser.call: secrets go with a script")
	}
	switch p.SitePolicy {
	case "", "legacy":
	case "allowlist":
		if len(p.AllowedSites) == 0 {
			return p, errors.New("browser.call: site_policy allowlist needs allowed_sites")
		}
		sites := make([]string, 0, len(p.AllowedSites))
		for _, raw := range p.AllowedSites {
			origin, err := browsersite.ParseOrigin(raw)
			if err != nil {
				return p, fmt.Errorf("browser.call: allowed_sites %q: %w", raw, err)
			}
			if slices.Contains(sites, origin) {
				continue
			}
			sites = append(sites, origin)
		}
		p.AllowedSites = sites
	default:
		return p, errors.New("browser.call: site_policy must be legacy or allowlist")
	}
	return p, nil
}

// cdpBrowserCall executes browser.call on Linux via native pure-Go WebSocket CDP against the configured loopback
// Chromium instance.
func cdpBrowserCall(ctx context.Context, params json.RawMessage) (*proto.ComputerResult, error) {
	p, err := parseBrowserCallParams(params)
	if err != nil {
		return nil, err
	}
	if p.Secrets != nil {
		return nil, errors.New("browser.call: op:// secret fill is only supported on macOS ego lite")
	}

	timeout := time.Duration(p.TimeoutMS) * time.Millisecond
	if timeout <= 0 || timeout > 2*time.Minute {
		timeout = time.Minute
	}
	cctx, cancel := context.WithTimeout(ctx, timeout+10*time.Second)
	defer cancel()

	client, _, err := cdpConnect(cctx)
	if err != nil {
		return nil, err
	}
	defer client.close()

	var dlDir string
	if !p.Look && !p.Probe {
		dlDir, err = ensureBrowserDownloadsDir()
		if err != nil {
			return nil, err
		}
	}

	guard := newCDPSiteGuard(client, p.SitePolicy, p.AllowedSites)
	defer guard.cleanup(ctx)

	tabs := newCDPCallTabs(p.Session, client, guard, dlDir)
	unsubTabs := client.subscribe(tabs.onEvent)
	defer unsubTabs()

	p1SessionID, err := tabs.sessionFor(cctx, "p1")
	if err != nil {
		if cctx.Err() == nil {
			var coded *rpc.Error
			if !errors.As(err, &coded) {
				invalidateCDPCache()
			}
		}
		return nil, err
	}

	if p.Probe {
		u, title := cdpReadPageMeta(cctx, client, p1SessionID)
		if denied := guard.denied(); denied != "" {
			return nil, siteDeniedError(denied)
		}
		if u != "" && u != "about:blank" {
			if _, err := guard.checkNavigate(u, ""); err != nil {
				return nil, err
			}
		}
		raw, _ := json.Marshal(map[string]any{"url": u, "title": title})
		return &proto.ComputerResult{Output: json.RawMessage(raw)}, nil
	}

	dir, err := os.MkdirTemp("", "persona-cdp-browser-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	shotPath := filepath.Join(dir, "page.png")

	result := map[string]any{}
	if p.Look {
		snap, snapErr := cdpEvalString(cctx, client, p1SessionID, cdpSnapshotExpr(p.Full))
		if snapErr != nil {
			result["error"] = snapErr.Error()
		} else {
			result["snapshot"] = snap
		}
		u, title := cdpReadPageMeta(cctx, client, p1SessionID)
		if denied := guard.denied(); denied != "" {
			return nil, siteDeniedError(denied)
		}
		if u != "" && u != "about:blank" {
			if _, err := guard.checkNavigate(u, ""); err != nil {
				return nil, err
			}
		}
		result["url"] = u
		result["title"] = title
		cdpAnnotateNeedsLogin(cctx, client, p1SessionID, result)
		cdpCaptureScreenshot(cctx, client, p1SessionID, shotPath)
		uAfter, _ := cdpReadPageMeta(cctx, client, p1SessionID)
		if denied := guard.denied(); denied != "" {
			return nil, siteDeniedError(denied)
		}
		if uAfter != "" && uAfter != "about:blank" {
			if _, err := guard.checkNavigate(uAfter, ""); err != nil {
				return nil, err
			}
		}
		raw, _ := json.Marshal(result)
		res := &proto.ComputerResult{Output: json.RawMessage(clipJSON(raw))}
		res.Image = nodekit.ScreenshotImage(shotPath)
		return res, nil
	}

	// Script execution inside an isolated ephemeral about:blank runner target.
	runRes, consoleOut, err := cdpRunScript(cctx, client, tabs, p.Script, timeout)
	if err != nil {
		if denied := guard.denied(); denied != "" {
			return nil, siteDeniedError(denied)
		}
		var coded *rpc.Error
		if errors.As(err, &coded) {
			return nil, coded
		}
		if errors.Is(err, context.DeadlineExceeded) || cctx.Err() != nil {
			return nil, fmt.Errorf("browser script timed out (%s)", timeout)
		}
		return nil, err
	}

	// Keep guard active (via defer guard.cleanup(ctx)) through metadata read and screenshot capture so post-return
	// async navigations or non-network navigations cannot leak screenshots/content from disallowed origins.
	if denied := guard.denied(); denied != "" {
		return nil, siteDeniedError(denied)
	}
	if code, _ := runRes["code"].(string); code == browsersite.CodeDenied {
		origin, _ := runRes["origin"].(string)
		return nil, siteDeniedError(origin)
	}
	for k, v := range runRes {
		if k == "code" || k == "origin" {
			if s, _ := v.(string); s == "" {
				continue
			}
		}
		result[k] = v
	}
	if consoleOut != "" {
		result["console"] = clipOutput(consoleOut, browserMost/4)
	}
	if msg, ok := result["error"].(string); ok && msg != "" {
		result["error"] = withStaleRefHint(msg)
	}
	curP1SID := tabs.currentSession("p1", p1SessionID)
	u, title := cdpReadPageMeta(cctx, client, curP1SID)
	if denied := guard.denied(); denied != "" {
		return nil, siteDeniedError(denied)
	}
	if u != "" && u != "about:blank" {
		if _, err := guard.checkNavigate(u, ""); err != nil {
			return nil, err
		}
	}
	result["url"] = u
	result["title"] = title
	cdpAnnotateNeedsLogin(cctx, client, curP1SID, result)
	if p.Screenshot {
		cdpCaptureScreenshot(cctx, client, curP1SID, shotPath)
		uAfter, _ := cdpReadPageMeta(cctx, client, curP1SID)
		if denied := guard.denied(); denied != "" {
			return nil, siteDeniedError(denied)
		}
		if uAfter != "" && uAfter != "about:blank" {
			if _, err := guard.checkNavigate(uAfter, ""); err != nil {
				return nil, err
			}
		}
	}
	raw, _ := json.Marshal(result)
	res := &proto.ComputerResult{Output: json.RawMessage(clipJSON(raw))}
	if p.Screenshot {
		res.Image = nodekit.ScreenshotImage(shotPath)
	}
	return res, nil
}

func cdpConfigureDownloads(ctx context.Context, client *cdpClient, tabSessionID, dlDir string) {
	if err := client.call(ctx, "", "Browser.setDownloadBehavior", map[string]any{
		"behavior":      "allow",
		"downloadPath":  dlDir,
		"eventsEnabled": true,
	}, nil); err != nil {
		_ = client.call(ctx, tabSessionID, "Page.setDownloadBehavior", map[string]any{
			"behavior":     "allow",
			"downloadPath": dlDir,
		}, nil)
	}
}

type cdpEvalResponse struct {
	Result struct {
		Type        string          `json:"type"`
		Value       json.RawMessage `json:"value"`
		Description string          `json:"description"`
	} `json:"result"`
	ExceptionDetails *struct {
		Text      string `json:"text"`
		Exception *struct {
			Description string `json:"description"`
		} `json:"exception"`
	} `json:"exceptionDetails"`
}

func cdpEval(ctx context.Context, client *cdpClient, sessionID, expr string, awaitPromise bool) (json.RawMessage, error) {
	var resp cdpEvalResponse
	err := client.call(ctx, sessionID, "Runtime.evaluate", map[string]any{
		"expression":    expr,
		"returnByValue": true,
		"awaitPromise":  awaitPromise,
	}, &resp)
	if err != nil {
		return nil, err
	}
	if resp.ExceptionDetails != nil {
		if resp.ExceptionDetails.Exception != nil && resp.ExceptionDetails.Exception.Description != "" {
			return nil, errors.New(resp.ExceptionDetails.Exception.Description)
		}
		if resp.ExceptionDetails.Text != "" {
			return nil, errors.New(resp.ExceptionDetails.Text)
		}
		return nil, errors.New("JavaScript evaluation threw an exception")
	}
	return resp.Result.Value, nil
}

func cdpEvalString(ctx context.Context, client *cdpClient, sessionID, expr string) (string, error) {
	raw, err := cdpEval(ctx, client, sessionID, expr, false)
	if err != nil {
		return "", err
	}
	var s string
	if len(raw) == 0 {
		return "", nil
	}
	if err := json.Unmarshal(raw, &s); err != nil {
		return strings.TrimSpace(string(raw)), nil
	}
	return s, nil
}

func cdpReadPageMeta(ctx context.Context, client *cdpClient, sessionID string) (pageURL, title string) {
	raw, err := cdpEval(ctx, client, sessionID, `({url: String(location.href || ""), title: String(document.title || "")})`, false)
	if err != nil || len(raw) == 0 {
		return "", ""
	}
	var meta struct {
		URL   string `json:"url"`
		Title string `json:"title"`
	}
	if json.Unmarshal(raw, &meta) == nil {
		return meta.URL, meta.Title
	}
	return "", ""
}

func cdpAnnotateNeedsLogin(ctx context.Context, client *cdpClient, sessionID string, result map[string]any) {
	raw, err := cdpEval(ctx, client, sessionID, cdpNeedsLoginExpr, false)
	if err != nil || len(raw) == 0 {
		return
	}
	var sig struct {
		NeedsLogin bool   `json:"needs_login"`
		Reason     string `json:"reason"`
	}
	if json.Unmarshal(raw, &sig) == nil && sig.NeedsLogin {
		result["needs_login"] = true
		if sig.Reason != "" {
			result["takeover_reason"] = sig.Reason
		}
	}
}

func cdpCaptureScreenshot(ctx context.Context, client *cdpClient, sessionID, shotPath string) {
	var resp struct {
		Data string `json:"data"`
	}
	if err := client.call(ctx, sessionID, "Page.captureScreenshot", map[string]any{"format": "png"}, &resp); err != nil || resp.Data == "" {
		return
	}
	imgBytes, err := base64.StdEncoding.DecodeString(resp.Data)
	if err != nil || len(imgBytes) == 0 {
		return
	}
	_ = os.WriteFile(shotPath, imgBytes, 0o600)
}

const maxTrackedDetached = 512

type cdpCallTabs struct {
	session string
	client  *cdpClient
	guard   *cdpSiteGuard
	dlDir   string

	attachMu         sync.Mutex // serializes first-time alias attach inside a single call
	mu               sync.Mutex
	byAlias          map[string]string   // alias -> explicit cdpSessionID
	targetByAlias    map[string]string   // alias -> Chromium targetId
	aliasBySession   map[string]string   // explicit cdpSessionID -> alias (never includes auto-attached sessions)
	detachedSessions map[string]struct{} // early Target.detachedFromTarget sessionIds seen before registerSession
	detachedOrder    []string
	destroyedTargets map[string]struct{} // Target.targetDestroyed targetIds seen during this call
	destroyedOrder   []string
}

func newCDPCallTabs(session string, client *cdpClient, guard *cdpSiteGuard, dlDir string) *cdpCallTabs {
	return &cdpCallTabs{
		session:          session,
		client:           client,
		guard:            guard,
		dlDir:            dlDir,
		byAlias:          map[string]string{},
		targetByAlias:    map[string]string{},
		aliasBySession:   map[string]string{},
		detachedSessions: map[string]struct{}{},
		destroyedTargets: map[string]struct{}{},
	}
}

func recordBoundedSet(set map[string]struct{}, order *[]string, val string) {
	if val == "" {
		return
	}
	if _, exists := set[val]; exists {
		return
	}
	if len(*order) >= maxTrackedDetached {
		oldest := (*order)[0]
		*order = (*order)[1:]
		delete(set, oldest)
	}
	set[val] = struct{}{}
	*order = append(*order, val)
}

// onEvent tracks real Chromium target detachments and destructions.
// Real Chromium unconditionally emits Target.detachedFromTarget (even without Target.setDiscoverTargets) for targets
// attached via Target.attachToTarget({flatten: true}). Matching strictly by explicit sessionId in aliasBySession
// ensures ephemeral Target.setAutoAttach detachments (autoSID for an existing live p1) never evict a live tab.
func (t *cdpCallTabs) onEvent(ev cdpEvent) {
	switch ev.Method {
	case "Target.detachedFromTarget":
		var dp struct {
			SessionID string `json:"sessionId"`
			TargetID  string `json:"targetId"`
		}
		if json.Unmarshal(ev.Params, &dp) != nil || dp.SessionID == "" {
			return
		}
		var removeTID string
		t.mu.Lock()
		if alias, owned := t.aliasBySession[dp.SessionID]; owned {
			delete(t.aliasBySession, dp.SessionID)
			if t.byAlias[alias] == dp.SessionID {
				removeTID = t.targetByAlias[alias]
				delete(t.byAlias, alias)
				delete(t.targetByAlias, alias)
			}
		} else {
			recordBoundedSet(t.detachedSessions, &t.detachedOrder, dp.SessionID)
		}
		t.mu.Unlock()
		if removeTID != "" {
			cdpSessions.removeTarget(removeTID)
		}

	case "Target.targetDestroyed":
		var dp struct {
			TargetID string `json:"targetId"`
		}
		if json.Unmarshal(ev.Params, &dp) != nil || dp.TargetID == "" {
			return
		}
		t.mu.Lock()
		recordBoundedSet(t.destroyedTargets, &t.destroyedOrder, dp.TargetID)
		for alias, tid := range t.targetByAlias {
			if tid == dp.TargetID {
				sid := t.byAlias[alias]
				delete(t.byAlias, alias)
				delete(t.targetByAlias, alias)
				if sid != "" {
					delete(t.aliasBySession, sid)
				}
			}
		}
		t.mu.Unlock()
		cdpSessions.removeTarget(dp.TargetID)
	}
}

func (t *cdpCallTabs) currentSession(alias, fallback string) string {
	t.mu.Lock()
	sid := t.byAlias[alias]
	t.mu.Unlock()
	if sid != "" {
		return sid
	}
	return fallback
}

// dropPruned removes aliases only when their recorded targetID still matches the pruned targetID, preventing a
// concurrent reconciliation from evicting a newly recreated tab under the same alias.
func (t *cdpCallTabs) dropPruned(pruned map[string]string) {
	if len(pruned) == 0 {
		return
	}
	t.mu.Lock()
	for alias, prunedTID := range pruned {
		if t.targetByAlias[alias] == prunedTID {
			sid := t.byAlias[alias]
			delete(t.byAlias, alias)
			delete(t.targetByAlias, alias)
			if sid != "" {
				delete(t.aliasBySession, sid)
			}
		}
	}
	t.mu.Unlock()
}

// registerSession binds an explicitly attached (alias, tid, sid) unless sid was already detached or tid was already
// destroyed during the setup window between Target.attachToTarget and registration.
func (t *cdpCallTabs) registerSession(alias, tid, sid string) bool {
	t.mu.Lock()
	_, sidDetached := t.detachedSessions[sid]
	if sidDetached {
		delete(t.detachedSessions, sid)
	}
	_, tidDestroyed := t.destroyedTargets[tid]
	if sidDetached || tidDestroyed {
		t.mu.Unlock()
		cdpSessions.removeTarget(tid)
		return false
	}
	if oldSID := t.byAlias[alias]; oldSID != "" && oldSID != sid {
		delete(t.aliasBySession, oldSID)
	}
	t.byAlias[alias] = sid
	t.targetByAlias[alias] = tid
	t.aliasBySession[sid] = alias
	t.mu.Unlock()
	return true
}

func (t *cdpCallTabs) reapIfDetached(tid, sid string) {
	t.mu.Lock()
	_, sidDetached := t.detachedSessions[sid]
	if sidDetached {
		delete(t.detachedSessions, sid)
	}
	_, tidDestroyed := t.destroyedTargets[tid]
	t.mu.Unlock()
	if sidDetached || tidDestroyed {
		cdpSessions.removeTarget(tid)
	}
}

func (t *cdpCallTabs) sessionFor(ctx context.Context, alias string) (string, error) {
	if alias == "" {
		alias = "p1"
	}
	t.mu.Lock()
	sid := t.byAlias[alias]
	t.mu.Unlock()
	if sid != "" {
		return sid, nil
	}
	t.attachMu.Lock()
	defer t.attachMu.Unlock()
	t.mu.Lock()
	sid = t.byAlias[alias]
	t.mu.Unlock()
	if sid != "" {
		return sid, nil
	}
	tid, sid, pruned, err := cdpSessions.attachOrCreateTarget(ctx, t.client, t.guard, t.session, alias)
	t.dropPruned(pruned)
	if err != nil {
		return "", err
	}
	t.guard.markKnownTarget(tid)
	_ = t.client.call(ctx, sid, "Page.enable", map[string]any{}, nil)
	_ = t.client.call(ctx, sid, "Runtime.enable", map[string]any{}, nil)
	if t.dlDir != "" {
		cdpConfigureDownloads(ctx, t.client, sid, t.dlDir)
	}
	if err := t.guard.attachTab(ctx, sid); err != nil {
		t.reapIfDetached(tid, sid)
		return "", err
	}
	if !t.registerSession(alias, tid, sid) {
		return "", fmt.Errorf("browser tab %s closed before initialization completed", alias)
	}
	return sid, nil
}

func (t *cdpCallTabs) newPage(ctx context.Context) (string, error) {
	alias, tid, sid, pruned, err := cdpSessions.createNewPage(ctx, t.client, t.guard, t.session)
	t.dropPruned(pruned)
	if err != nil {
		return "", err
	}
	t.guard.markKnownTarget(tid)
	_ = t.client.call(ctx, sid, "Page.enable", map[string]any{}, nil)
	_ = t.client.call(ctx, sid, "Runtime.enable", map[string]any{}, nil)
	if t.dlDir != "" {
		cdpConfigureDownloads(ctx, t.client, sid, t.dlDir)
	}
	if err := t.guard.attachTab(ctx, sid); err != nil {
		t.reapIfDetached(tid, sid)
		return "", err
	}
	if !t.registerSession(alias, tid, sid) {
		return "", fmt.Errorf("browser tab %s closed before initialization completed", alias)
	}
	return alias, nil
}

func cdpRunScript(ctx context.Context, client *cdpClient, tabs *cdpCallTabs, userScript string, timeout time.Duration) (map[string]any, string, error) {
	var created struct {
		TargetID string `json:"targetId"`
	}
	tabs.guard.beginCreateTarget()
	err := client.call(ctx, "", "Target.createTarget", map[string]any{"url": "about:blank"}, &created)
	tabs.guard.endCreateTarget()
	if err != nil {
		return nil, "", fmt.Errorf("create script runner target: %w", err)
	}
	if created.TargetID == "" {
		return nil, "", errors.New("create script runner target: empty targetId")
	}
	tabs.guard.markKnownTarget(created.TargetID)
	defer func() {
		cleanCtx, cleanCancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cleanCancel()
		_ = client.call(cleanCtx, "", "Target.closeTarget", map[string]any{"targetId": created.TargetID}, nil)
	}()

	var attach struct {
		SessionID string `json:"sessionId"`
	}
	tabs.guard.beginAttachTarget(created.TargetID)
	err = client.call(ctx, "", "Target.attachToTarget", map[string]any{
		"targetId": created.TargetID,
		"flatten":  true,
	}, &attach)
	tabs.guard.endAttachTarget(created.TargetID, attach.SessionID)
	if err != nil {
		return nil, "", fmt.Errorf("attach script runner target: %w", err)
	}
	runnerSessionID := attach.SessionID
	tabs.guard.setRunner(created.TargetID, runnerSessionID)
	if err := client.call(ctx, runnerSessionID, "Page.enable", map[string]any{}, nil); err != nil {
		return nil, "", fmt.Errorf("enable runner Page: %w", err)
	}
	if err := client.call(ctx, runnerSessionID, "Runtime.enable", map[string]any{}, nil); err != nil {
		return nil, "", fmt.Errorf("enable runner Runtime: %w", err)
	}
	if err := client.call(ctx, runnerSessionID, "Runtime.addBinding", map[string]any{"name": "__personaCdpHost"}, nil); err != nil {
		return nil, "", fmt.Errorf("register __personaCdpHost binding: %w", err)
	}
	// Block ALL network requests from the ephemeral about:blank runner tab so scripts cannot bypass site_policy via
	// fetch()/XMLHttpRequest/location.href inside the runner target itself.
	if err := client.call(ctx, runnerSessionID, "Fetch.enable", map[string]any{
		"patterns": []map[string]any{{"urlPattern": "*"}},
	}, nil); err != nil {
		return nil, "", fmt.Errorf("lock down runner network (Fetch.enable): %w", err)
	}
	// Enable popup auto-attach interception AFTER creating the runner target so only script-spawned popups are caught.
	if err := tabs.guard.enableAutoAttach(ctx); err != nil {
		return nil, "", err
	}

	var consoleMu sync.Mutex
	consoleBuf := osproc.NewBoundedOutput(browserHeadMost, browserTailMost)
	var bindingMu sync.Mutex
	var bindingClosed bool
	var wg sync.WaitGroup
	sctx, scancel := context.WithTimeout(ctx, timeout)
	defer scancel()

	unsub := client.subscribe(func(ev cdpEvent) {
		if ev.SessionID != runnerSessionID {
			return
		}
		switch ev.Method {
		case "Fetch.requestPaused":
			bindingMu.Lock()
			if bindingClosed {
				bindingMu.Unlock()
				return
			}
			wg.Add(1)
			bindingMu.Unlock()
			go func(rawParams json.RawMessage) {
				defer wg.Done()
				var p struct {
					RequestID string `json:"requestId"`
					Request   struct {
						URL string `json:"url"`
					} `json:"request"`
				}
				if json.Unmarshal(rawParams, &p) != nil || p.RequestID == "" {
					return
				}
				if tabs.guard.enabled && p.Request.URL != "" && p.Request.URL != "about:blank" {
					tabs.guard.recordDenied(originLabel(p.Request.URL))
				}
				hctx, hcancel := context.WithTimeout(context.Background(), 3*time.Second)
				defer hcancel()
				_ = client.call(hctx, runnerSessionID, "Fetch.failRequest", map[string]any{
					"requestId":   p.RequestID,
					"errorReason": "BlockedByClient",
				}, nil)
			}(ev.Params)

		case "Runtime.consoleAPICalled":
			var p struct {
				Args []struct {
					Value       json.RawMessage `json:"value"`
					Description string          `json:"description"`
				} `json:"args"`
			}
			if json.Unmarshal(ev.Params, &p) == nil && len(p.Args) > 0 {
				parts := make([]string, 0, len(p.Args))
				for _, a := range p.Args {
					var s string
					if len(a.Value) > 0 && json.Unmarshal(a.Value, &s) == nil {
						parts = append(parts, s)
					} else if len(a.Value) > 0 {
						parts = append(parts, string(a.Value))
					} else if a.Description != "" {
						parts = append(parts, a.Description)
					}
				}
				if len(parts) > 0 {
					consoleMu.Lock()
					_, _ = consoleBuf.Write([]byte(strings.Join(parts, " ") + "\n"))
					consoleMu.Unlock()
				}
			}
		case "Runtime.bindingCalled":
			var p struct {
				Name    string `json:"name"`
				Payload string `json:"payload"`
			}
			if json.Unmarshal(ev.Params, &p) != nil || p.Name != "__personaCdpHost" {
				return
			}
			bindingMu.Lock()
			if bindingClosed {
				bindingMu.Unlock()
				return
			}
			wg.Add(1)
			bindingMu.Unlock()
			go func(rawPayload string) {
				defer wg.Done()
				handleCDPHostBinding(sctx, client, runnerSessionID, tabs, rawPayload)
			}(p.Payload)
		}
	})
	closeBindings := sync.OnceFunc(func() {
		unsub()
		scancel()
		bindingMu.Lock()
		bindingClosed = true
		bindingMu.Unlock()
		wg.Wait()
	})
	defer closeBindings()

	raw, err := cdpEval(sctx, client, runnerSessionID, cdpRunnerWrapperExpr(userScript), true)
	closeBindings()
	consoleMu.Lock()
	consoleText := strings.TrimSpace(consoleBuf.String())
	consoleMu.Unlock()
	if err != nil {
		return nil, consoleText, err
	}
	out := map[string]any{}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &out); err != nil {
			out["value"] = json.RawMessage(raw)
		}
	}
	return out, consoleText, nil
}

type cdpHostReq struct {
	ID   int64             `json:"id"`
	Op   string            `json:"op"`
	Page string            `json:"page"`
	Args []json.RawMessage `json:"args"`
}

func handleCDPHostBinding(ctx context.Context, client *cdpClient, runnerSessionID string, tabs *cdpCallTabs, rawPayload string) {
	var req cdpHostReq
	if err := json.Unmarshal([]byte(rawPayload), &req); err != nil {
		return
	}
	val, err := dispatchCDPHostOp(ctx, client, tabs, req)
	var resolveExpr string
	if err != nil {
		errObj := map[string]any{"message": err.Error()}
		var coded *rpc.Error
		if errors.As(err, &coded) {
			errObj["code"] = coded.Code
			var d struct {
				Origin string `json:"origin"`
			}
			if json.Unmarshal(coded.Data, &d) == nil && d.Origin != "" {
				errObj["origin"] = d.Origin
			}
		}
		errJSON, _ := json.Marshal(errObj)
		resolveExpr = fmt.Sprintf("globalThis.__personaResolve(%d, false, %s)", req.ID, string(errJSON))
	} else {
		valJSON, marshalErr := json.Marshal(val)
		if marshalErr != nil {
			valJSON = []byte("null")
		}
		resolveExpr = fmt.Sprintf("globalThis.__personaResolve(%d, true, %s)", req.ID, string(valJSON))
	}
	_ = client.call(ctx, runnerSessionID, "Runtime.evaluate", map[string]any{
		"expression": resolveExpr,
	}, nil)
}

func dispatchCDPHostOp(ctx context.Context, client *cdpClient, tabs *cdpCallTabs, req cdpHostReq) (any, error) {
	if req.Op == "newPage" {
		return tabs.newPage(ctx)
	}
	tabSID, err := tabs.sessionFor(ctx, req.Page)
	if err != nil {
		return nil, err
	}
	switch req.Op {
	case "goto":
		var targetURL string
		if len(req.Args) > 0 {
			_ = json.Unmarshal(req.Args[0], &targetURL)
		}
		targetURL = strings.TrimSpace(targetURL)
		if targetURL == "" {
			return nil, errors.New("page.goto: url is required")
		}
		curURL, _ := cdpReadPageMeta(ctx, client, tabSID)
		canonical, err := tabs.guard.checkNavigate(targetURL, curURL)
		if err != nil {
			return nil, err
		}
		return cdpNavigateAndWait(ctx, client, tabSID, canonical)

	case "reload":
		curURL, _ := cdpReadPageMeta(ctx, client, tabSID)
		if _, err := tabs.guard.checkNavigate(curURL, ""); err != nil {
			return nil, err
		}
		if err := client.call(ctx, tabSID, "Page.reload", map[string]any{}, nil); err != nil {
			return nil, err
		}
		return map[string]any{"ok": true}, nil

	case "snapshot":
		var opts struct {
			Scope string `json:"scope"`
			Full  bool   `json:"full"`
		}
		if len(req.Args) > 0 {
			_ = json.Unmarshal(req.Args[0], &opts)
		}
		full := opts.Full || opts.Scope == "full_page"
		return cdpEvalString(ctx, client, tabSID, cdpSnapshotExpr(full))

	case "click":
		var target string
		if len(req.Args) > 0 {
			_ = json.Unmarshal(req.Args[0], &target)
		}
		raw, err := cdpEval(ctx, client, tabSID, cdpClickExpr(target), false)
		if err != nil {
			return nil, err
		}
		var out struct {
			OK      bool    `json:"ok"`
			Clicked bool    `json:"clicked"`
			X       float64 `json:"x"`
			Y       float64 `json:"y"`
			Error   string  `json:"error"`
		}
		if err := json.Unmarshal(raw, &out); err != nil {
			return nil, err
		}
		if out.Error != "" {
			return nil, errors.New(out.Error)
		}
		if !out.Clicked {
			if err := cdpMouseClick(ctx, client, tabSID, out.X, out.Y); err != nil {
				return nil, err
			}
		}
		return map[string]any{"ok": true}, nil

	case "fill":
		var target string
		if len(req.Args) > 0 {
			_ = json.Unmarshal(req.Args[0], &target)
		}
		if len(req.Args) < 2 {
			return nil, errors.New("page.fill: value is required")
		}
		var secretObj struct {
			Secret string `json:"secret"`
		}
		if json.Unmarshal(req.Args[1], &secretObj) == nil && strings.TrimSpace(secretObj.Secret) != "" {
			return nil, errors.New("page.fill: op:// secret fill is only supported on macOS ego lite")
		}
		var val string
		if err := json.Unmarshal(req.Args[1], &val); err != nil {
			return nil, errors.New("page.fill: value must be a string")
		}
		raw, err := cdpEval(ctx, client, tabSID, cdpFillExpr(target, val), false)
		if err != nil {
			return nil, err
		}
		var out struct {
			OK    bool   `json:"ok"`
			Error string `json:"error"`
		}
		if err := json.Unmarshal(raw, &out); err != nil {
			return nil, err
		}
		if out.Error != "" {
			return nil, errors.New(out.Error)
		}
		return map[string]any{"ok": true}, nil

	case "press":
		var key string
		if len(req.Args) > 0 {
			_ = json.Unmarshal(req.Args[0], &key)
		}
		if err := cdpPressKey(ctx, client, tabSID, key); err != nil {
			return nil, err
		}
		return map[string]any{"ok": true}, nil

	case "keyboard.type":
		var text string
		if len(req.Args) > 0 {
			_ = json.Unmarshal(req.Args[0], &text)
		}
		if err := client.call(ctx, tabSID, "Input.insertText", map[string]any{"text": text}, nil); err != nil {
			return nil, err
		}
		return map[string]any{"ok": true}, nil

	case "mouse.click":
		var x, y float64
		if len(req.Args) > 0 {
			_ = json.Unmarshal(req.Args[0], &x)
		}
		if len(req.Args) > 1 {
			_ = json.Unmarshal(req.Args[1], &y)
		}
		if err := cdpMouseClick(ctx, client, tabSID, x, y); err != nil {
			return nil, err
		}
		return map[string]any{"ok": true}, nil

	case "title":
		_, title := cdpReadPageMeta(ctx, client, tabSID)
		return title, nil

	case "url":
		u, _ := cdpReadPageMeta(ctx, client, tabSID)
		return u, nil

	case "evaluate":
		var fnSrc string
		var arg json.RawMessage = json.RawMessage("null")
		var isFunc bool
		if len(req.Args) > 0 {
			_ = json.Unmarshal(req.Args[0], &fnSrc)
		}
		if len(req.Args) > 1 && len(req.Args[1]) > 0 {
			arg = req.Args[1]
		}
		if len(req.Args) > 2 {
			_ = json.Unmarshal(req.Args[2], &isFunc)
		}
		var expr string
		if isFunc {
			expr = fmt.Sprintf("(%s)(%s)", fnSrc, string(arg))
		} else {
			expr = fnSrc
		}
		raw, err := cdpEval(ctx, client, tabSID, expr, true)
		if err != nil {
			return nil, err
		}
		if len(raw) == 0 {
			return nil, nil
		}
		return json.RawMessage(raw), nil

	case "waitForURL":
		return cdpWaitForURL(ctx, client, tabSID, req.Args)

	case "waitForSelector":
		return cdpWaitForSelector(ctx, client, tabSID, req.Args)

	case "cdp":
		var method string
		if len(req.Args) > 0 {
			_ = json.Unmarshal(req.Args[0], &method)
		}
		if blocked, reason := isCDPMethodBlocked(method, tabs.guard.enabled); blocked {
			return nil, errors.New(reason)
		}
		params := map[string]any{}
		if len(req.Args) > 1 && len(req.Args[1]) > 0 {
			_ = json.Unmarshal(req.Args[1], &params)
		}
		if strings.EqualFold(strings.TrimSpace(method), "Page.navigate") {
			targetURL, _ := params["url"].(string)
			curURL, _ := cdpReadPageMeta(ctx, client, tabSID)
			canonical, err := tabs.guard.checkNavigate(targetURL, curURL)
			if err != nil {
				return nil, err
			}
			params["url"] = canonical
		}
		var raw json.RawMessage
		if err := client.call(ctx, tabSID, strings.TrimSpace(method), params, &raw); err != nil {
			return nil, err
		}
		if len(raw) == 0 {
			return map[string]any{}, nil
		}
		return json.RawMessage(raw), nil

	default:
		return nil, fmt.Errorf("unsupported browser operation: %s", req.Op)
	}
}

func cdpNavigateAndWait(ctx context.Context, client *cdpClient, tabSID, targetURL string) (map[string]any, error) {
	loaded := make(chan struct{}, 1)
	unsub := client.subscribe(func(ev cdpEvent) {
		if ev.SessionID == tabSID && ev.Method == "Page.loadEventFired" {
			select {
			case loaded <- struct{}{}:
			default:
			}
		}
	})
	defer unsub()

	var nav struct {
		FrameID   string `json:"frameId"`
		ErrorText string `json:"errorText"`
	}
	if err := client.call(ctx, tabSID, "Page.navigate", map[string]any{"url": targetURL}, &nav); err != nil {
		return nil, err
	}
	if nav.ErrorText != "" {
		return nil, fmt.Errorf("navigation failed: %s", nav.ErrorText)
	}
	if targetURL != "about:blank" {
		timer := time.NewTimer(15 * time.Second)
		defer timer.Stop()
		select {
		case <-loaded:
		case <-timer.C:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	u, _ := cdpReadPageMeta(ctx, client, tabSID)
	return map[string]any{"url": u}, nil
}

func cdpMouseClick(ctx context.Context, client *cdpClient, tabSID string, x, y float64) error {
	for _, ev := range []map[string]any{
		{"type": "mouseMoved", "x": x, "y": y},
		{"type": "mousePressed", "x": x, "y": y, "button": "left", "clickCount": 1},
		{"type": "mouseReleased", "x": x, "y": y, "button": "left", "clickCount": 1},
	} {
		if err := client.call(ctx, tabSID, "Input.dispatchMouseEvent", ev, nil); err != nil {
			return err
		}
	}
	return nil
}

func cdpPressKey(ctx context.Context, client *cdpClient, tabSID, key string) error {
	key = strings.TrimSpace(key)
	if key == "" {
		return errors.New("page.press: key is required")
	}
	text := ""
	if key == "Enter" {
		text = "\r"
	} else if len([]rune(key)) == 1 {
		text = key
	}
	down := map[string]any{"type": "keyDown", "key": key}
	if text != "" {
		down["text"] = text
	}
	if err := client.call(ctx, tabSID, "Input.dispatchKeyEvent", down, nil); err != nil {
		return err
	}
	return client.call(ctx, tabSID, "Input.dispatchKeyEvent", map[string]any{"type": "keyUp", "key": key}, nil)
}

func cdpWaitForURL(ctx context.Context, client *cdpClient, tabSID string, args []json.RawMessage) (any, error) {
	if len(args) == 0 {
		return nil, errors.New("page.waitForURL: pattern is required")
	}
	var opts struct {
		Timeout int `json:"timeout"`
	}
	if len(args) > 1 {
		_ = json.Unmarshal(args[1], &opts)
	}
	wait := 15 * time.Second
	if opts.Timeout > 0 && opts.Timeout <= 60000 {
		wait = time.Duration(opts.Timeout) * time.Millisecond
	}
	var match func(string) bool
	var regexArg struct {
		Regex string `json:"regex"`
		Flags string `json:"flags"`
	}
	var strPattern string
	if json.Unmarshal(args[0], &strPattern) == nil {
		if strings.TrimSpace(strPattern) == "" {
			return nil, errors.New("page.waitForURL: pattern must not be empty")
		}
		match = func(u string) bool { return strings.Contains(u, strPattern) }
	} else if json.Unmarshal(args[0], &regexArg) == nil && regexArg.Regex != "" {
		expr := regexArg.Regex
		if strings.Contains(regexArg.Flags, "i") {
			expr = "(?i)" + expr
		}
		re, err := regexp.Compile(expr)
		if err != nil {
			return nil, fmt.Errorf("page.waitForURL: invalid regex: %w", err)
		}
		match = re.MatchString
	} else {
		return nil, errors.New("page.waitForURL: pattern must be a string or RegExp")
	}

	deadline := time.NewTimer(wait)
	defer deadline.Stop()
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		u, _ := cdpReadPageMeta(ctx, client, tabSID)
		if ctx.Err() == nil && match(u) {
			return u, nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-deadline.C:
			return nil, fmt.Errorf("page.waitForURL timed out waiting on %q", u)
		case <-ticker.C:
		}
	}
}

func cdpWaitForSelector(ctx context.Context, client *cdpClient, tabSID string, args []json.RawMessage) (any, error) {
	var target string
	if len(args) > 0 {
		_ = json.Unmarshal(args[0], &target)
	}
	if strings.TrimSpace(target) == "" {
		return nil, errors.New("page.waitForSelector: target is required")
	}
	var opts struct {
		Timeout int `json:"timeout"`
	}
	if len(args) > 1 {
		_ = json.Unmarshal(args[1], &opts)
	}
	wait := 15 * time.Second
	if opts.Timeout > 0 && opts.Timeout <= 60000 {
		wait = time.Duration(opts.Timeout) * time.Millisecond
	}
	deadline := time.NewTimer(wait)
	defer deadline.Stop()
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		raw, err := cdpEval(ctx, client, tabSID, cdpHasSelectorExpr(target), false)
		if err == nil {
			var found bool
			if json.Unmarshal(raw, &found) == nil && found {
				return true, nil
			}
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-deadline.C:
			return nil, fmt.Errorf("page.waitForSelector timed out waiting for %q", target)
		case <-ticker.C:
		}
	}
}
