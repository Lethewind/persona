package cindy

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/nwverse/persona/server/internal/agentexec/agentutil"
	"github.com/nwverse/persona/server/internal/agentjson"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/shellcmd"
)

// The Cindy engine (docs/integrations/engines.md). Cindy runs coding agents (Claude Code, Codex, Pi) in its desktop
// app and loopback host service (`cindy-host`), storing sessions and messages in its profile database and Claude
// transcripts on disk. While the machine's engine is Cindy, the node runs an in-process runtime bridge (runtimes.go)
// that talks to Cindy's loopback host API (`host-endpoint.json` / `CINDY_HOST_API`) or reads its profile database
// (`cindy-<owner>.db`) when only the database is on disk.

// cindyRuntimeID is the runtime id the Cindy bridge registers with (and its sessions' space kind and host).
const RuntimeID = proto.EngineCindy

var (
	// PollInterval is how often the bridge refreshes Cindy's sessions and pending interactions.
	PollInterval = 1500 * time.Millisecond
	// RestartInterval is the wait before the bridge reconnects after its loop ends.
	RestartInterval = 2 * time.Second
	// AskRetry is how long a card the node could not take (no hub connected yet) waits before retrying.
	AskRetry = 5 * time.Second
)

// cindyBridge bridges a Cindy host API or SQLite profile database to the node's runtime protocol.
type cindyBridge struct {
	ep   *cindyEndpoint
	conn io.ReadWriteCloser
	peer *rpc.Peer
	logf func(string, ...any)
	http *http.Client

	mu       sync.Mutex
	cindyOf  map[string]string     // Persona session_id -> Cindy session id
	rowByID  map[string]cindyDBRow // Cindy session id -> latest row
	asks     map[string]*cindyAsk  // prompt key -> active phone interaction
	pushed   string                // last marshalled sessions list
	launches string                // last marshalled launchers list
	watched  map[string]bool       // Persona session_ids being watched

	pollInterval time.Duration // optional override; tests and the node shim set it
}

type cindyAsk struct {
	cindyID  string
	reqID    string
	cancel   context.CancelFunc
	retryAt  time.Time
	decision agentjson.Object
}

type cindyDBRow struct {
	ID              string          `json:"id"`
	Title           string          `json:"title"`
	WorkingDir      string          `json:"workingDir"`
	ProjectDir      string          `json:"projectDir"`
	WorkspaceKind   string          `json:"workspaceKind"`
	WorktreePath    string          `json:"worktreePath"`
	Model           string          `json:"model"`
	Effort          string          `json:"effort"`
	PermissionMode  string          `json:"permissionMode"`
	PlanModeEnabled bool            `json:"planModeEnabled"`
	Status          string          `json:"status"`
	SDKSessionID    string          `json:"sdkSessionId"`
	AgentKind       string          `json:"agentKind"`
	ProviderID      string          `json:"providerId"`
	LastActivityAt  int64           `json:"lastActivityAt"`
	UserSendAt      int64           `json:"userSendAt"`
	UpdatedAt       json.RawMessage `json:"updatedAt"`
	ListPreview     string          `json:"listPreview"`
	ListPreviewRole string          `json:"listPreviewRole"`
}

func newCindyBridge(ep *cindyEndpoint, conn io.ReadWriteCloser, logf func(string, ...any)) *cindyBridge {
	return &cindyBridge{
		ep:      ep,
		conn:    conn,
		logf:    logf,
		http:    &http.Client{Timeout: 10 * time.Second},
		cindyOf: map[string]string{},
		rowByID: map[string]cindyDBRow{},
		asks:    map[string]*cindyAsk{},
		watched: map[string]bool{},
	}
}

func (b *cindyBridge) writable() bool {
	return b.ep != nil && b.ep.BaseURL != "" && b.ep.Token != ""
}

func (b *cindyBridge) run(ctx context.Context, version string) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer b.conn.Close()
	b.peer = rpc.New("c", b.conn)
	b.peer.OnRequest = b.request
	served := make(chan error, 1)
	go func() { served <- b.peer.Serve(ctx, b.conn) }()

	w := b.writable()
	launchers := b.fetchLaunchers(ctx)
	hello := agentjson.Object{
		"runtime":   RuntimeID,
		"name":      proto.EngineNames[proto.EngineCindy],
		"agent":     "claude",
		"version":   version,
		"instance":  agentutil.NewUUID(),
		"caps":      agentjson.Object{"check_idle": true, "send": w, "interrupt": w, "start": w, "resume": w, "close": w, "modes": w, "backend_workspace_root": w},
		"launchers": launchers,
	}
	if err := b.peer.Call(ctx, "runtime.hello", hello, nil); err != nil {
		return fmt.Errorf("hello: %w", err)
	}
	if raw, err := json.Marshal(launchers); err == nil {
		b.launches = string(raw)
	}

	wake := make(chan struct{}, 1)
	if w {
		go b.watchSSE(ctx, wake)
	}
	interval := b.pollInterval
	if interval <= 0 {
		interval = PollInterval
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		if err := b.refresh(ctx); err != nil {
			return err
		}
		select {
		case err := <-served:
			if err == nil {
				err = errors.New("the runtime host closed the connection")
			}
			return err
		case <-ctx.Done():
			return ctx.Err()
		case <-wake:
		case <-t.C:
		}
	}
}

func (b *cindyBridge) watchSSE(ctx context.Context, wake chan<- struct{}) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, b.ep.BaseURL+"/events", nil)
	if err != nil {
		return
	}
	req.Header.Set("Authorization", "Bearer "+b.ep.Token)
	client := &http.Client{}
	resp, err := client.Do(req)
	if err != nil {
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return
	}
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 64<<10), 2<<20)
	for sc.Scan() {
		line := sc.Text()
		data, ok := strings.CutPrefix(line, "data:")
		if !ok {
			continue
		}
		data = strings.TrimSpace(data)
		var ev struct {
			Type      string `json:"type"`
			SessionID string `json:"sessionId"`
			Event     struct {
				Type string `json:"type"`
				Data struct {
					Text    string `json:"text"`
					IsFinal bool   `json:"isFinal"`
				} `json:"data"`
			} `json:"event"`
		}
		if json.Unmarshal([]byte(data), &ev) != nil {
			continue
		}
		if ev.Type == "agent_event" && ev.Event.Type == "text" && !ev.Event.Data.IsFinal && ev.Event.Data.Text != "" {
			if sid := b.personaIDOf(ev.SessionID); sid != "" && b.isWatched(sid) {
				_ = b.peer.Notify("session.delta", agentjson.Object{"session_id": sid, "text": ev.Event.Data.Text})
			}
			continue
		}
		select {
		case wake <- struct{}{}:
		default:
		}
	}
}

func (b *cindyBridge) personaIDOf(cindyID string) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	for pid, cid := range b.cindyOf {
		if cid == cindyID {
			return pid
		}
	}
	return ""
}

func (b *cindyBridge) isWatched(sid string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.watched[sid]
}

func (b *cindyBridge) postJSON(ctx context.Context, path string, in any, out any) error {
	body, err := json.Marshal(in)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, b.ep.BaseURL+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if b.ep.Token != "" {
		req.Header.Set("Authorization", "Bearer "+b.ep.Token)
	}
	resp, err := b.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode >= 400 {
		var errBody struct {
			Error   string `json:"error"`
			Message string `json:"message"`
		}
		_ = json.Unmarshal(raw, &errBody)
		msg := agentutil.FirstNonEmpty(errBody.Message, errBody.Error, strings.TrimSpace(string(raw)))
		return fmt.Errorf("cindy %s (%d): %s", path, resp.StatusCode, msg)
	}
	if out != nil && len(raw) > 0 {
		return json.Unmarshal(raw, out)
	}
	return nil
}

func (b *cindyBridge) fetchLaunchers(ctx context.Context) []agentjson.Object {
	if !b.writable() {
		return nil
	}
	var catalog struct {
		Providers []struct {
			ID        string   `json:"id"`
			Name      string   `json:"name"`
			Connected bool     `json:"connected"`
			Agents    []string `json:"agents"`
			Models    map[string][]struct {
				ID            string   `json:"id"`
				Name          string   `json:"name"`
				Efforts       []string `json:"efforts"`
				DefaultEffort string   `json:"defaultEffort"`
			} `json:"models"`
		} `json:"providers"`
	}
	if err := b.postJSON(ctx, "/api/providers", agentjson.Object{}, &catalog); err != nil {
		return nil
	}
	var out []agentjson.Object
	for _, p := range catalog.Providers {
		if !p.Connected {
			continue
		}
		for _, ag := range []struct{ cindyKey, personaAgent, suffix string }{
			{"claude-code", "claude", "claude"},
			{"codex", "codex", "codex"},
			{"pi", "pi", "pi"},
		} {
			ms := p.Models[ag.cindyKey]
			if len(ms) == 0 && !slices.Contains(p.Agents, ag.cindyKey) {
				continue
			}
			name := "cindy-" + ag.suffix
			if p.ID != "" && p.ID != "xd" && shellcmd.NameRe.MatchString("cindy-"+p.ID+"-"+ag.suffix) {
				name = "cindy-" + p.ID + "-" + ag.suffix
			}
			var models []agentjson.Object
			defModel := ""
			for i, m := range ms {
				if m.ID == "" {
					continue
				}
				if i == 0 {
					defModel = agentutil.FirstNonEmpty(m.Name, m.ID)
				}
				entry := agentjson.Object{"id": m.ID, "name": agentutil.FirstNonEmpty(m.Name, m.ID), "default": i == 0}
				if len(m.Efforts) > 0 {
					entry["efforts"] = m.Efforts
				}
				if m.DefaultEffort != "" {
					entry["default_effort"] = m.DefaultEffort
				}
				models = append(models, entry)
			}
			l := agentjson.Object{"name": name, "agent": ag.personaAgent}
			if defModel != "" {
				l["model"] = defModel
			}
			if len(models) > 0 {
				l["models"] = models
			}
			out = append(out, l)
		}
	}
	return out
}

func (b *cindyBridge) refresh(ctx context.Context) error {
	rows, running, aliases, err := b.loadSessions(ctx)
	if err != nil {
		return err
	}
	if b.writable() {
		if ls := b.fetchLaunchers(ctx); ls != nil {
			if raw, err := json.Marshal(ls); err == nil && string(raw) != b.launches {
				if b.peer.Notify("runtime.launchers", agentjson.Object{"launchers": ls}) == nil {
					b.launches = string(raw)
				}
			}
		}
	}
	cindyOf := map[string]string{}
	rowByID := map[string]cindyDBRow{}
	livePrompts := map[string]bool{}
	keepPrompts := map[string]bool{}
	out := make([]agentjson.Object, 0, len(rows))
	for _, r := range rows {
		if r.ID == "" || r.Status == "archived" || r.Status == "deleted" {
			continue
		}
		var pending []cindyPendingInteraction
		pendingErr := false
		if b.writable() {
			if err := b.postJSON(ctx, "/api/interactions/pending", agentjson.Object{"sessionId": r.ID}, &pending); err != nil {
				pendingErr = true
			}
		}
		blocked := len(pending) > 0 || (pendingErr && b.hasAsk(r.ID))
		mapped, sid := mapCindySessionRow(r, running[r.ID], blocked, aliases)
		if sid == "" {
			continue
		}
		out = append(out, mapped)
		cindyOf[sid] = r.ID
		rowByID[r.ID] = r
		if pendingErr {
			keepPrompts[r.ID] = true
		} else if len(pending) > 0 {
			for _, p := range pending {
				if p.RequestID != "" {
					livePrompts[r.ID+"/"+p.RequestID] = true
				}
			}
			b.syncPrompts(ctx, r.ID, sid, pending)
		}
	}
	b.mu.Lock()
	b.cindyOf = cindyOf
	b.rowByID = rowByID
	b.mu.Unlock()
	if raw, err := json.Marshal(out); err == nil && string(raw) != b.pushed {
		if b.peer.Notify("runtime.sessions", agentjson.Object{"sessions": out}) == nil {
			b.pushed = string(raw)
		}
	}
	b.prunePrompts(ctx, livePrompts, keepPrompts)
	return nil
}

func (b *cindyBridge) loadSessions(ctx context.Context) ([]cindyDBRow, map[string]bool, map[string]string, error) {
	running := map[string]bool{}
	aliases := map[string]string{}
	if b.writable() {
		var rows []cindyDBRow
		if err := b.postJSON(ctx, "/api/sessions/list", agentjson.Object{"status": "active", "limit": 300}, &rows); err != nil {
			return nil, nil, nil, err
		}
		var rt []struct {
			SessionID     string `json:"sessionId"`
			IsTurnRunning bool   `json:"isTurnRunning"`
		}
		if b.postJSON(ctx, "/api/runtime/sessions", agentjson.Object{}, &rt) == nil {
			for _, s := range rt {
				if s.IsTurnRunning {
					running[s.SessionID] = true
				}
			}
		}
		var pa []struct {
			ProjectKey string `json:"projectKey"`
			Alias      string `json:"alias"`
		}
		if b.postJSON(ctx, "/api/project-aliases/list", agentjson.Object{}, &pa) == nil {
			for _, a := range pa {
				if a.ProjectKey != "" && a.Alias != "" {
					aliases[a.ProjectKey] = a.Alias
				}
			}
		}
		return rows, running, aliases, nil
	}
	if b.ep != nil && b.ep.DBPath != "" {
		rows, err := readCindySQLiteSessions(ctx, b.ep.DBPath)
		return rows, running, aliases, err
	}
	return nil, nil, nil, errors.New("no Cindy endpoint or database")
}

// The presentation list can fall back to a database or omit live state on
// failure. Only an explicit runtime answer can authorize a handover.
func (b *cindyBridge) checkIdle(ctx context.Context) bool {
	if !b.writable() || b.http == nil {
		return false
	}
	var live []struct {
		ID      string `json:"sessionId"`
		Running *bool  `json:"isTurnRunning"`
	}
	if err := b.postJSON(ctx, "/api/runtime/sessions", agentjson.Object{}, &live); err != nil || live == nil {
		return false
	}
	seen := map[string]bool{}
	for _, r := range live {
		if r.ID == "" || seen[r.ID] || r.Running == nil || *r.Running {
			return false
		}
		seen[r.ID] = true
		var pending []cindyPendingInteraction
		if err := b.postJSON(ctx, "/api/interactions/pending", agentjson.Object{"sessionId": r.ID}, &pending); err != nil || pending == nil || len(pending) != 0 {
			return false
		}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.asks) == 0
}
