package nodebrowser

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/browsersite"
	"github.com/nwverse/persona/server/internal/rpc"
)

const maxCDPTabsPerSession = 16

type cdpSessionState struct {
	opMu     sync.Mutex // serializes target creation/re-creation per session to prevent TOCTOU orphan tabs
	mu       sync.Mutex
	pages    map[string]string // alias (e.g. "p1", "p2") -> Chromium targetId
	nextPage int
}

type cdpSessionStore struct {
	mu       sync.Mutex
	sessions map[string]*cdpSessionState
}

func newCDPSessionStore() *cdpSessionStore {
	return &cdpSessionStore{sessions: map[string]*cdpSessionState{}}
}

var cdpSessions = newCDPSessionStore()

func (s *cdpSessionStore) reset() {
	s.mu.Lock()
	s.sessions = map[string]*cdpSessionState{}
	s.mu.Unlock()
}

func (s *cdpSessionStore) get(session string) *cdpSessionState {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.sessions[session]
	if st == nil {
		st = &cdpSessionState{pages: map[string]string{}, nextPage: 1}
		s.sessions[session] = st
	}
	return st
}

// removeTarget drops any alias mapped to targetID across tracked sessions (e.g. on explicit Target.detachedFromTarget
// or Target.targetDestroyed). Never acquires st.opMu, so it is safe to call from the CDP event read loop while an
// operation is in flight.
func (s *cdpSessionStore) removeTarget(targetID string) {
	if targetID == "" {
		return
	}
	s.mu.Lock()
	states := make([]*cdpSessionState, 0, len(s.sessions))
	for _, st := range s.sessions {
		states = append(states, st)
	}
	s.mu.Unlock()
	for _, st := range states {
		st.mu.Lock()
		for alias, tid := range st.pages {
			if tid == targetID {
				delete(st.pages, alias)
			}
		}
		st.mu.Unlock()
	}
}

func mergePrunedTargets(dst, src map[string]string) map[string]string {
	if len(src) == 0 {
		return dst
	}
	if dst == nil {
		dst = make(map[string]string, len(src))
	}
	for alias, tid := range src {
		dst[alias] = tid
	}
	return dst
}

// pruneClosedTargetsLocked reconciles st.pages against Chromium's live target IDs via Target.getTargets,
// removing aliases whose targets were closed via VNC, user UI, or CDP. It returns alias -> prunedTargetID so callers
// only evict matching target mappings, only compares against target IDs already owned by this session, and fails
// closed (pruning nothing) if Target.getTargets errors.
// Caller must hold st.opMu (and not st.mu).
func (s *cdpSessionStore) pruneClosedTargetsLocked(ctx context.Context, client *cdpClient, st *cdpSessionState) map[string]string {
	var resp struct {
		TargetInfos []struct {
			TargetID string `json:"targetId"`
		} `json:"targetInfos"`
	}
	if err := client.call(ctx, "", "Target.getTargets", map[string]any{}, &resp); err != nil {
		return nil
	}
	live := make(map[string]struct{}, len(resp.TargetInfos))
	for _, info := range resp.TargetInfos {
		if info.TargetID != "" {
			live[info.TargetID] = struct{}{}
		}
	}
	var pruned map[string]string
	st.mu.Lock()
	for alias, tid := range st.pages {
		if _, ok := live[tid]; !ok {
			delete(st.pages, alias)
			if pruned == nil {
				pruned = map[string]string{}
			}
			pruned[alias] = tid
		}
	}
	st.mu.Unlock()
	return pruned
}

// attachOrCreateTarget returns the session's own Chromium target for alias, creating a fresh about:blank tab if none
// exists yet or if the previous target was closed. It serializes creation per session, cleans up orphan targets if
// attach fails, and never enumerates or attaches to existing user tabs.
func (s *cdpSessionStore) attachOrCreateTarget(ctx context.Context, client *cdpClient, guard *cdpSiteGuard, session, alias string) (targetID, cdpSessionID string, pruned map[string]string, err error) {
	if alias == "" {
		alias = "p1"
	}
	st := s.get(session)
	st.opMu.Lock()
	defer st.opMu.Unlock()
	return s.attachOrCreateTargetLocked(ctx, client, guard, st, alias)
}

func (s *cdpSessionStore) attachOrCreateTargetLocked(ctx context.Context, client *cdpClient, guard *cdpSiteGuard, st *cdpSessionState, alias string) (targetID, cdpSessionID string, pruned map[string]string, err error) {
	st.mu.Lock()
	existing := st.pages[alias]
	pageCount := len(st.pages)
	st.mu.Unlock()

	if existing != "" {
		var attach struct {
			SessionID string `json:"sessionId"`
		}
		guard.beginAttachTarget(existing)
		err := client.call(ctx, "", "Target.attachToTarget", map[string]any{
			"targetId": existing,
			"flatten":  true,
		}, &attach)
		guard.endAttachTarget(existing, attach.SessionID)
		if err == nil && attach.SessionID != "" {
			return existing, attach.SessionID, nil, nil
		}
		var rpcErr *cdpRPCError
		if err != nil && !errors.As(err, &rpcErr) {
			return "", "", nil, fmt.Errorf("attach browser tab: %w", err)
		}
		// Existing target is gone (closed via VNC, user UI, or CDP); clear stale mapping before recreating.
		st.mu.Lock()
		if st.pages[alias] == existing {
			delete(st.pages, alias)
			pruned = map[string]string{alias: existing}
		}
		st.mu.Unlock()
	} else if pageCount >= maxCDPTabsPerSession {
		pruned = s.pruneClosedTargetsLocked(ctx, client, st)
		st.mu.Lock()
		pageCount = len(st.pages)
		st.mu.Unlock()
		if pageCount >= maxCDPTabsPerSession {
			return "", "", pruned, fmt.Errorf("browser session reached maximum of %d open tabs", maxCDPTabsPerSession)
		}
	}

	var created struct {
		TargetID string `json:"targetId"`
	}
	guard.beginCreateTarget()
	err = client.call(ctx, "", "Target.createTarget", map[string]any{"url": "about:blank"}, &created)
	guard.endCreateTarget()
	if err != nil {
		return "", "", pruned, fmt.Errorf("create browser tab: %w", err)
	}
	if created.TargetID == "" {
		return "", "", pruned, fmt.Errorf("create browser tab: empty targetId")
	}
	guard.markKnownTarget(created.TargetID)
	var attach struct {
		SessionID string `json:"sessionId"`
	}
	guard.beginAttachTarget(created.TargetID)
	err = client.call(ctx, "", "Target.attachToTarget", map[string]any{
		"targetId": created.TargetID,
		"flatten":  true,
	}, &attach)
	guard.endAttachTarget(created.TargetID, attach.SessionID)
	if err != nil || attach.SessionID == "" {
		cleanCtx, cleanCancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		_ = client.call(cleanCtx, "", "Target.closeTarget", map[string]any{"targetId": created.TargetID}, nil)
		cleanCancel()
		if err != nil {
			return "", "", pruned, fmt.Errorf("attach browser tab: %w", err)
		}
		return "", "", pruned, fmt.Errorf("attach browser tab: empty sessionId")
	}
	st.mu.Lock()
	st.pages[alias] = created.TargetID
	st.mu.Unlock()
	return created.TargetID, attach.SessionID, pruned, nil
}

// createNewPage allocates a new isolated about:blank tab inside the session, capped at maxCDPTabsPerSession.
// Before rejecting at the cap, it reconciles st.pages against live Chromium targets so closed tabs immediately free slots.
func (s *cdpSessionStore) createNewPage(ctx context.Context, client *cdpClient, guard *cdpSiteGuard, session string) (alias, targetID, cdpSessionID string, pruned map[string]string, err error) {
	st := s.get(session)
	st.opMu.Lock()
	defer st.opMu.Unlock()

	st.mu.Lock()
	pageCount := len(st.pages)
	st.mu.Unlock()
	if pageCount >= maxCDPTabsPerSession {
		pruned = s.pruneClosedTargetsLocked(ctx, client, st)
		st.mu.Lock()
		pageCount = len(st.pages)
		st.mu.Unlock()
		if pageCount >= maxCDPTabsPerSession {
			return "", "", "", pruned, fmt.Errorf("browser session reached maximum of %d open tabs", maxCDPTabsPerSession)
		}
	}

	st.mu.Lock()
	nextPage := st.nextPage
	for {
		nextPage++
		alias = fmt.Sprintf("p%d", nextPage)
		if _, exists := st.pages[alias]; !exists {
			break
		}
	}
	st.mu.Unlock()

	targetID, cdpSessionID, morePruned, err := s.attachOrCreateTargetLocked(ctx, client, guard, st, alias)
	pruned = mergePrunedTargets(pruned, morePruned)
	if err != nil {
		return "", "", "", pruned, err
	}
	st.mu.Lock()
	if nextPage > st.nextPage {
		st.nextPage = nextPage
	}
	st.mu.Unlock()
	return alias, targetID, cdpSessionID, pruned, nil
}

// cdpResolveAndCheckOrigin resolves rawURL (optionally against baseURL), rejects backslash normalization ambiguity
// between Go net/url and Chromium WHATWG URL, and verifies the HTTPS origin is in allowed.
// about:blank is permitted as an initial empty target.
func cdpResolveAndCheckOrigin(rawURL, baseURL string, allowed []string) (allowedOK bool, origin string, canonicalURL string) {
	text := strings.TrimSpace(rawURL)
	if text == "about:blank" {
		return true, "about:blank", "about:blank"
	}
	if strings.Contains(text, "\\") {
		return false, originLabel(text), ""
	}
	target := text
	if baseURL != "" {
		if bu, err := url.Parse(baseURL); err == nil {
			if ru, err := url.Parse(text); err == nil {
				target = bu.ResolveReference(ru).String()
			}
		}
	}
	if strings.Contains(target, "\\") {
		return false, originLabel(target), ""
	}
	origin = originLabel(target)
	if browsersite.OriginAllowed(target, allowed) {
		return true, origin, target
	}
	return false, origin, ""
}

// cdpOriginAllowed reports whether rawURL (optionally resolved against baseURL) is permitted under allowed HTTPS origins.
func cdpOriginAllowed(rawURL, baseURL string, allowed []string) (bool, string) {
	ok, origin, _ := cdpResolveAndCheckOrigin(rawURL, baseURL, allowed)
	return ok, origin
}

func originLabel(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return strings.TrimSpace(raw)
	}
	if strings.EqualFold(u.Scheme, "https") && u.Host != "" && u.User == nil {
		if canonical, err := browsersite.ParseOrigin("https://" + u.Host); err == nil {
			return canonical
		}
	}
	if u.Scheme != "" && u.Host != "" {
		return strings.ToLower(u.Scheme) + "://" + strings.ToLower(u.Host)
	}
	if u.Scheme != "" {
		return strings.ToLower(u.Scheme) + ":"
	}
	return strings.TrimSpace(raw)
}

func siteDeniedError(origin string) *rpc.Error {
	data, _ := json.Marshal(map[string]string{"origin": origin})
	return &rpc.Error{
		Code:    browsersite.CodeDenied,
		Message: "browser_site_denied: " + origin,
		Data:    data,
	}
}

const (
	pendingPopupTTL  = 10 * time.Second
	maxPendingPopups = 64
)

type cdpGuardedTab struct {
	mainFrameID string
	lastURL     string
}

type pendingPopup struct {
	url        string
	fromRunner bool
	denied     bool
	origin     string
	expiresAt  time.Time
}

// cdpSiteGuard enforces host-side fail-closed site_policy == "allowlist" across every attached session tab and any
// child popup targets owned by this call (window.open / <a target="_blank">) via:
//   - pre-navigation origin checks (with backslash rejection),
//   - CDP Fetch.requestPaused interception on top-level Document (and empty resourceType) requests,
//   - CDP Page.frameNavigated interception for non-network (data:/blob:/file:/chrome:) and bfcache navigations,
//   - CDP Page.windowOpen + Target.setAutoAttach (waitForDebuggerOnStart: true, filtered to page/webview) to intercept
//     popups opened by this call without disturbing pre-existing user tabs or unrelated concurrent targets.
type cdpSiteGuard struct {
	enabled bool
	allowed []string
	client  *cdpClient

	mu   sync.Mutex
	tabs map[string]*cdpGuardedTab // cdpSessionID -> main frame & last known URL
	// knownTargets is monotonically append-only for this single browser.call so a controlled page that opens a
	// disallowed popup and immediately closes itself (window.close()) still matches openerId when the child attaches.
	knownTargets     map[string]bool // targetIds owned by this call (p1, newPage, runner, allowed popups)
	ownedSessions    map[string]bool // cdpSessionIDs explicitly owned by this call
	attachingTargets map[string]int  // targetId -> in-flight Target.attachToTarget count
	autoAttached     []string        // auto-attached popup sessions to detach on cleanup
	creatingTargets  int             // in-flight Target.createTarget count by this call
	runnerTargetID   string
	runnerSessionID  string
	pendingPopups    []pendingPopup
	autoAttachOn     bool
	deniedOrigin     string
	closed           bool
	unsub            func()
	wg               sync.WaitGroup
	cleanupOnce      sync.Once
}

func newCDPSiteGuard(client *cdpClient, sitePolicy string, allowed []string) *cdpSiteGuard {
	g := &cdpSiteGuard{
		enabled:          sitePolicy == "allowlist",
		allowed:          slices.Clone(allowed),
		client:           client,
		tabs:             map[string]*cdpGuardedTab{},
		knownTargets:     map[string]bool{},
		ownedSessions:    map[string]bool{},
		attachingTargets: map[string]int{},
	}
	if g.enabled {
		g.unsub = client.subscribe(g.onEvent)
	}
	return g
}

func (g *cdpSiteGuard) markKnownTarget(targetID string) {
	if g == nil || !g.enabled || targetID == "" {
		return
	}
	g.mu.Lock()
	g.knownTargets[targetID] = true
	g.mu.Unlock()
}

func (g *cdpSiteGuard) setRunner(targetID, sessionID string) {
	if g == nil || !g.enabled {
		return
	}
	g.mu.Lock()
	g.runnerTargetID = targetID
	g.runnerSessionID = sessionID
	if targetID != "" {
		g.knownTargets[targetID] = true
	}
	if sessionID != "" {
		g.ownedSessions[sessionID] = true
	}
	g.mu.Unlock()
}

func (g *cdpSiteGuard) beginCreateTarget() {
	if g == nil || !g.enabled {
		return
	}
	g.mu.Lock()
	g.creatingTargets++
	g.mu.Unlock()
}

func (g *cdpSiteGuard) endCreateTarget() {
	if g == nil || !g.enabled {
		return
	}
	g.mu.Lock()
	if g.creatingTargets > 0 {
		g.creatingTargets--
	}
	g.mu.Unlock()
}

func (g *cdpSiteGuard) beginAttachTarget(targetID string) {
	if g == nil || !g.enabled || targetID == "" {
		return
	}
	g.mu.Lock()
	g.attachingTargets[targetID]++
	g.mu.Unlock()
}

func (g *cdpSiteGuard) endAttachTarget(targetID, sessionID string) {
	if g == nil || !g.enabled {
		return
	}
	g.mu.Lock()
	if sessionID != "" {
		g.ownedSessions[sessionID] = true
	}
	if targetID != "" {
		if n := g.attachingTargets[targetID]; n <= 1 {
			delete(g.attachingTargets, targetID)
		} else {
			g.attachingTargets[targetID] = n - 1
		}
	}
	g.mu.Unlock()
}

func (g *cdpSiteGuard) prunePendingPopupsLocked(now time.Time) {
	n := 0
	for _, e := range g.pendingPopups {
		if now.Before(e.expiresAt) {
			g.pendingPopups[n] = e
			n++
		}
	}
	clear(g.pendingPopups[n:])
	g.pendingPopups = g.pendingPopups[:n]
}

func (g *cdpSiteGuard) addPendingPopupLocked(pp pendingPopup) {
	now := time.Now()
	g.prunePendingPopupsLocked(now)
	pp.expiresAt = now.Add(pendingPopupTTL)
	if len(g.pendingPopups) >= maxPendingPopups {
		g.pendingPopups = g.pendingPopups[1:]
	}
	g.pendingPopups = append(g.pendingPopups, pp)
}

func (g *cdpSiteGuard) consumePendingPopupLocked(targetURL string) (pendingPopup, bool) {
	g.prunePendingPopupsLocked(time.Now())
	if len(g.pendingPopups) == 0 {
		return pendingPopup{}, false
	}
	u := strings.TrimSpace(targetURL)
	if u == "" || u == "about:blank" {
		// Chromium often emits Target.attachedToTarget with initial "" / "about:blank" right after Page.windowOpen.
		e := g.pendingPopups[0]
		g.pendingPopups = slices.Delete(g.pendingPopups, 0, 1)
		return e, true
	}
	for i, e := range g.pendingPopups {
		if e.url == u {
			g.pendingPopups = slices.Delete(g.pendingPopups, i, i+1)
			return e, true
		}
	}
	if uOrig := originLabel(u); uOrig != "" {
		for i, e := range g.pendingPopups {
			if e.url != "" && e.url != "about:blank" && originLabel(e.url) == uOrig {
				g.pendingPopups = slices.Delete(g.pendingPopups, i, i+1)
				return e, true
			}
		}
	}
	return pendingPopup{}, false
}

// enableAutoAttach turns on browser-level Target.setAutoAttach(waitForDebuggerOnStart=true, page/webview filter) so
// popups opened by this call are paused before running, checked against allowed_sites, and either closed or guarded
// before resuming, while pre-existing user tabs and unrelated concurrent targets are detached untouched.
func (g *cdpSiteGuard) enableAutoAttach(ctx context.Context) error {
	if !g.enabled {
		return nil
	}
	if err := g.client.call(ctx, "", "Target.setAutoAttach", map[string]any{
		"autoAttach":             true,
		"waitForDebuggerOnStart": true,
		"flatten":                true,
		"filter": []map[string]any{
			{"type": "page", "exclude": false},
			{"type": "webview", "exclude": false},
		},
	}, nil); err != nil {
		return fmt.Errorf("enable site guard (Target.setAutoAttach): %w", err)
	}
	g.mu.Lock()
	g.autoAttachOn = true
	g.mu.Unlock()
	return nil
}

func (g *cdpSiteGuard) recordDeniedLocked(origin string) {
	if g.deniedOrigin == "" {
		g.deniedOrigin = origin
	}
}

func (g *cdpSiteGuard) recordDenied(origin string) {
	g.mu.Lock()
	g.recordDeniedLocked(origin)
	g.mu.Unlock()
}

func (g *cdpSiteGuard) denied() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.deniedOrigin
}

func (g *cdpSiteGuard) checkNavigate(rawURL, baseURL string) (string, error) {
	if !g.enabled {
		return strings.TrimSpace(rawURL), nil
	}
	ok, origin, canonical := cdpResolveAndCheckOrigin(rawURL, baseURL, g.allowed)
	if !ok {
		g.recordDenied(origin)
		return "", siteDeniedError(origin)
	}
	return canonical, nil
}

// attachTab enables Page + Fetch Document interception on cdpSessionID and verifies its current URL is allowed.
func (g *cdpSiteGuard) attachTab(ctx context.Context, cdpSessionID string) error {
	if !g.enabled {
		return nil
	}
	if err := g.client.call(ctx, cdpSessionID, "Page.enable", map[string]any{}, nil); err != nil {
		return fmt.Errorf("enable site guard (Page.enable): %w", err)
	}
	var tree struct {
		FrameTree struct {
			Frame struct {
				ID  string `json:"id"`
				URL string `json:"url"`
			} `json:"frame"`
		} `json:"frameTree"`
	}
	if err := g.client.call(ctx, cdpSessionID, "Page.getFrameTree", map[string]any{}, &tree); err != nil {
		return fmt.Errorf("enable site guard (Page.getFrameTree): %w", err)
	}
	cur := strings.TrimSpace(tree.FrameTree.Frame.URL)
	g.mu.Lock()
	g.tabs[cdpSessionID] = &cdpGuardedTab{
		mainFrameID: tree.FrameTree.Frame.ID,
		lastURL:     cur,
	}
	g.ownedSessions[cdpSessionID] = true
	g.mu.Unlock()

	if err := g.client.call(ctx, cdpSessionID, "Fetch.enable", map[string]any{
		"patterns": []map[string]any{
			{"urlPattern": "*", "resourceType": "Document", "requestStage": "Request"},
		},
	}, nil); err != nil {
		return fmt.Errorf("enable site guard (Fetch.enable): %w", err)
	}
	if cur != "" && cur != "about:blank" {
		if _, err := g.checkNavigate(cur, ""); err != nil {
			return err
		}
	}
	return nil
}

func (g *cdpSiteGuard) onEvent(ev cdpEvent) {
	switch ev.Method {
	case "Fetch.requestPaused":
		g.mu.Lock()
		tab, tracked := g.tabs[ev.SessionID]
		closed := g.closed
		if !tracked || closed {
			g.mu.Unlock()
			return
		}
		mainFrameID := tab.mainFrameID
		g.wg.Add(1)
		g.mu.Unlock()

		go func() {
			defer g.wg.Done()
			var p struct {
				RequestID    string `json:"requestId"`
				FrameID      string `json:"frameId"`
				ResourceType string `json:"resourceType"`
				Request      struct {
					URL string `json:"url"`
				} `json:"request"`
			}
			if json.Unmarshal(ev.Params, &p) != nil || p.RequestID == "" {
				return
			}
			hctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			topLevel := mainFrameID == "" || p.FrameID == "" || p.FrameID == mainFrameID
			isDoc := p.ResourceType == "Document" || p.ResourceType == ""
			if !isDoc || !topLevel {
				_ = g.client.call(hctx, ev.SessionID, "Fetch.continueRequest", map[string]any{"requestId": p.RequestID}, nil)
				return
			}
			if ok, origin := cdpOriginAllowed(p.Request.URL, "", g.allowed); ok {
				g.mu.Lock()
				if curTab := g.tabs[ev.SessionID]; curTab != nil {
					curTab.lastURL = strings.TrimSpace(p.Request.URL)
				}
				g.mu.Unlock()
				_ = g.client.call(hctx, ev.SessionID, "Fetch.continueRequest", map[string]any{"requestId": p.RequestID}, nil)
				return
			} else {
				g.recordDenied(origin)
				_ = g.client.call(hctx, ev.SessionID, "Fetch.failRequest", map[string]any{
					"requestId":   p.RequestID,
					"errorReason": "BlockedByClient",
				}, nil)
			}
		}()

	case "Page.frameNavigated":
		g.mu.Lock()
		tab, tracked := g.tabs[ev.SessionID]
		closed := g.closed
		if !tracked || closed {
			g.mu.Unlock()
			return
		}
		mainFrameID := tab.mainFrameID
		g.wg.Add(1)
		g.mu.Unlock()

		go func() {
			defer g.wg.Done()
			var p struct {
				Frame struct {
					ID       string `json:"id"`
					ParentID string `json:"parentId"`
					URL      string `json:"url"`
				} `json:"frame"`
			}
			if json.Unmarshal(ev.Params, &p) != nil {
				return
			}
			if p.Frame.ParentID != "" || (mainFrameID != "" && p.Frame.ID != "" && p.Frame.ID != mainFrameID) {
				return
			}
			u := strings.TrimSpace(p.Frame.URL)
			if u == "" || u == "about:blank" {
				return
			}
			if ok, origin := cdpOriginAllowed(u, "", g.allowed); !ok {
				g.recordDenied(origin)
				hctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				_ = g.client.call(hctx, ev.SessionID, "Page.navigate", map[string]any{"url": "about:blank"}, nil)
				return
			}
			g.mu.Lock()
			if curTab := g.tabs[ev.SessionID]; curTab != nil {
				curTab.lastURL = u
			}
			g.mu.Unlock()
		}()

	case "Page.windowOpen":
		var p struct {
			URL string `json:"url"`
		}
		if json.Unmarshal(ev.Params, &p) != nil {
			return
		}
		u := strings.TrimSpace(p.URL)
		g.mu.Lock()
		if g.closed {
			g.mu.Unlock()
			return
		}
		if g.runnerSessionID != "" && ev.SessionID == g.runnerSessionID {
			origin := originLabel(u)
			if origin == "" {
				origin = "about:blank"
			}
			g.recordDeniedLocked(origin)
			g.addPendingPopupLocked(pendingPopup{
				url:        u,
				fromRunner: true,
				denied:     true,
				origin:     origin,
			})
			g.mu.Unlock()
			return
		}
		if tab, tracked := g.tabs[ev.SessionID]; tracked {
			if u != "" && u != "about:blank" {
				if ok, origin := cdpOriginAllowed(u, tab.lastURL, g.allowed); !ok {
					g.recordDeniedLocked(origin)
					g.addPendingPopupLocked(pendingPopup{
						url:    u,
						denied: true,
						origin: origin,
					})
				} else {
					g.addPendingPopupLocked(pendingPopup{
						url:    u,
						denied: false,
					})
				}
			} else {
				g.addPendingPopupLocked(pendingPopup{
					url:    u,
					denied: false,
				})
			}
		}
		g.mu.Unlock()

	case "Target.attachedToTarget":
		var p struct {
			SessionID          string `json:"sessionId"`
			WaitingForDebugger bool   `json:"waitingForDebugger"`
			TargetInfo         struct {
				TargetID string `json:"targetId"`
				Type     string `json:"type"`
				URL      string `json:"url"`
				OpenerID string `json:"openerId"`
			} `json:"targetInfo"`
		}
		if json.Unmarshal(ev.Params, &p) != nil || p.SessionID == "" {
			return
		}
		u := strings.TrimSpace(p.TargetInfo.URL)

		g.mu.Lock()
		if g.closed {
			g.mu.Unlock()
			return
		}

		// Pre-existing targets emitted by Target.setAutoAttach have waitingForDebugger=false: NEVER inspect their URL,
		// NEVER recordDenied, and NEVER close them. Detach any session not explicitly owned/attaching by this call.
		if !p.WaitingForDebugger {
			if g.ownedSessions[p.SessionID] || g.attachingTargets[p.TargetInfo.TargetID] > 0 {
				g.ownedSessions[p.SessionID] = true
				g.mu.Unlock()
				return
			}
			g.wg.Add(1)
			g.mu.Unlock()
			go func() {
				defer g.wg.Done()
				hctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				_ = g.client.call(hctx, "", "Target.detachFromTarget", map[string]any{"sessionId": p.SessionID}, nil)
			}()
			return
		}

		// Non-page/non-webview targets (workers, service workers, etc.): immediately resume and detach untouched.
		if p.TargetInfo.Type != "page" && p.TargetInfo.Type != "webview" {
			g.wg.Add(1)
			g.mu.Unlock()
			go func() {
				defer g.wg.Done()
				hctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				_ = g.client.call(hctx, p.SessionID, "Runtime.runIfWaitingForDebugger", map[string]any{}, nil)
				_ = g.client.call(hctx, "", "Target.detachFromTarget", map[string]any{"sessionId": p.SessionID}, nil)
			}()
			return
		}

		// Determine if this paused page/webview target was opened by THIS call (openerId in knownTargets or matching
		// Page.windowOpen on our runner/tabs). Ignore our own Target.createTarget (task.newPage) and unrelated user
		// Ctrl+T or concurrent session tabs: resume + detach them without closing or denying.
		fromRunnerByOpener := g.runnerTargetID != "" && p.TargetInfo.OpenerID == g.runnerTargetID
		fromKnownOpener := p.TargetInfo.OpenerID != "" && g.knownTargets[p.TargetInfo.OpenerID]
		selfCreate := g.creatingTargets > 0 && p.TargetInfo.OpenerID == "" && (u == "" || u == "about:blank")
		var pp pendingPopup
		var hasPending bool
		if !selfCreate {
			pp, hasPending = g.consumePendingPopupLocked(u)
		}
		owned := fromRunnerByOpener || fromKnownOpener || hasPending
		if !owned {
			g.wg.Add(1)
			g.mu.Unlock()
			go func() {
				defer g.wg.Done()
				hctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				_ = g.client.call(hctx, p.SessionID, "Runtime.runIfWaitingForDebugger", map[string]any{}, nil)
				_ = g.client.call(hctx, "", "Target.detachFromTarget", map[string]any{"sessionId": p.SessionID}, nil)
			}()
			return
		}

		// Owned popup: reject unconditionally if spawned from runner tab, previously flagged denied by Page.windowOpen,
		// or targeting a disallowed origin.
		denyOrigin := ""
		if fromRunnerByOpener || (hasPending && pp.fromRunner) {
			switch {
			case u != "" && u != "about:blank":
				denyOrigin = originLabel(u)
			case hasPending && pp.origin != "":
				denyOrigin = pp.origin
			default:
				denyOrigin = "about:blank"
			}
		} else if hasPending && pp.denied {
			denyOrigin = pp.origin
			if denyOrigin == "" {
				denyOrigin = originLabel(u)
			}
		} else if u != "" && u != "about:blank" {
			if ok, origin := cdpOriginAllowed(u, "", g.allowed); !ok {
				denyOrigin = origin
			}
		}

		if denyOrigin != "" {
			g.recordDeniedLocked(denyOrigin)
			g.wg.Add(1)
			g.mu.Unlock()
			go func() {
				defer g.wg.Done()
				hctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				if p.TargetInfo.TargetID != "" {
					_ = g.client.call(hctx, "", "Target.closeTarget", map[string]any{"targetId": p.TargetInfo.TargetID}, nil)
				} else {
					_ = g.client.call(hctx, "", "Target.detachFromTarget", map[string]any{"sessionId": p.SessionID}, nil)
				}
			}()
			return
		}

		// Owned allowed popup: register as known so nested popups are tracked, attach Fetch+Page guard, then resume.
		if p.TargetInfo.TargetID != "" {
			g.knownTargets[p.TargetInfo.TargetID] = true
		}
		g.ownedSessions[p.SessionID] = true
		g.autoAttached = append(g.autoAttached, p.SessionID)
		g.wg.Add(1)
		g.mu.Unlock()

		go func() {
			defer g.wg.Done()
			hctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := g.attachTab(hctx, p.SessionID); err != nil {
				if g.denied() == "" {
					g.recordDenied(originLabel(u))
				}
				if p.TargetInfo.TargetID != "" {
					_ = g.client.call(hctx, "", "Target.closeTarget", map[string]any{"targetId": p.TargetInfo.TargetID}, nil)
				}
				return
			}
			_ = g.client.call(hctx, p.SessionID, "Runtime.runIfWaitingForDebugger", map[string]any{}, nil)
		}()
	}
}

func (g *cdpSiteGuard) cleanup(ctx context.Context) {
	if !g.enabled {
		return
	}
	g.cleanupOnce.Do(func() {
		g.mu.Lock()
		g.closed = true
		tabs := make([]string, 0, len(g.tabs))
		for sid := range g.tabs {
			tabs = append(tabs, sid)
		}
		autoAttached := slices.Clone(g.autoAttached)
		autoAttach := g.autoAttachOn
		unsub := g.unsub
		g.mu.Unlock()
		if unsub != nil {
			unsub()
		}
		g.wg.Wait()
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer cancel()
		if autoAttach {
			_ = g.client.call(cctx, "", "Target.setAutoAttach", map[string]any{
				"autoAttach":             false,
				"waitForDebuggerOnStart": false,
				"flatten":                true,
			}, nil)
		}
		for _, sid := range tabs {
			_ = g.client.call(cctx, sid, "Fetch.disable", map[string]any{}, nil)
		}
		for _, sid := range autoAttached {
			_ = g.client.call(cctx, "", "Target.detachFromTarget", map[string]any{"sessionId": sid}, nil)
		}
	})
}
