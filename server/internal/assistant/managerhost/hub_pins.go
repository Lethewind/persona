package managerhost

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/assistant/reqbody"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/link"
	"github.com/nwverse/persona/server/internal/managerconf"
	"github.com/nwverse/persona/server/internal/rpc"
)

// ExternalHub resolves the hub URL and optional SPKI pin(s) for an assistant process not bound via manager.json.
func ExternalHub(deploy, listen string) (hub, fingerprint, fingerprintNext string, err error) {
	hub = strings.TrimSpace(identity.Getenv("PERSONA_ASSISTANT_HUB"))
	if hub == "" {
		hub = managerconf.LocalHubURL(listen)
	}
	if deploy == "child" {
		return hub, "", "", nil
	}
	fingerprint = strings.TrimSpace(identity.Getenv("PERSONA_ASSISTANT_FINGERPRINT"))
	fingerprintNext = strings.TrimSpace(identity.Getenv("PERSONA_ASSISTANT_FINGERPRINT_NEXT"))
	if fingerprint == "" {
		if fingerprintNext != "" {
			return "", "", "", errors.New("PERSONA_ASSISTANT_FINGERPRINT_NEXT requires PERSONA_ASSISTANT_FINGERPRINT")
		}
		return hub, "", "", nil
	}
	if !link.ValidPin(fingerprint) {
		return "", "", "", errors.New("PERSONA_ASSISTANT_FINGERPRINT is not a hub fingerprint: 43 characters of base64url, " +
			"the fp personad hub pair prints")
	}
	if fingerprintNext != "" && !link.ValidPin(fingerprintNext) {
		return "", "", "", errors.New("PERSONA_ASSISTANT_FINGERPRINT_NEXT is not a hub fingerprint: 43 characters of base64url, " +
			"the fp personad hub pair prints")
	}
	if u, err := url.Parse(hub); err != nil || u.Scheme != "https" {
		return "", "", "", fmt.Errorf("PERSONA_ASSISTANT_FINGERPRINT pins an https hub, and PERSONA_ASSISTANT_HUB is %q", hub)
	}
	if fingerprintNext == fingerprint {
		fingerprintNext = ""
	}
	return hub, fingerprint, fingerprintNext, nil
}

// TokenTaken dials the hub's bus once with token and hangs up without handshaking: bus.ErrRevoked when refused,
// nil when accepted or unreachable.
func TokenTaken(ctx context.Context, hub, token string, client *http.Client, logf func(string, ...any)) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	ws, err := bus.Dial(ctx, hub, token, client)
	switch {
	case err == nil:
		_ = ws.Close(websocket.StatusNormalClosure, "token check")
		return nil
	case errors.Is(err, bus.ErrRevoked), errors.Is(err, bus.ErrRejected):
		return fmt.Errorf("%w (%v)", bus.ErrRevoked, err)
	}
	if logf != nil {
		logf("the hub did not answer (%v): starting; the bus connects when it can", err)
	}
	return nil
}

// PinnedHubClient constructs a live dual-pin HTTP/WS client for a pinned manager and returns a callback that
// validates authenticated (hub_fp, hub_fp_next) announcements, updates the live TLS pin set (closing idle
// connections on promotion), and atomically persists pin updates into configFile when bound.
func PinnedHubClient(hub, token, fp, fpNext, configFile string, logf func(string, ...any)) (*http.Client, func(announcedFP, announcedFPNext string)) {
	fp = strings.TrimSpace(fp)
	fpNext = strings.TrimSpace(fpNext)
	if fp == "" {
		return nil, nil
	}
	if fpNext == fp || (link.ValidPin(fp) && fpNext != "" && !link.ValidPin(fpNext)) {
		fpNext = ""
	}
	client, apply := link.PinnedLive(fp, fpNext)
	var mu sync.Mutex
	liveFP, liveFPNext := fp, fpNext
	persistedFP, persistedFPNext := fp, fpNext
	onPins := func(announcedFP, announcedFPNext string) {
		mu.Lock()
		defer mu.Unlock()
		prevFP := liveFP
		nextFP, nextFPNext, changed := apply(announcedFP, announcedFPNext)
		if changed {
			liveFP, liveFPNext = nextFP, nextFPNext
		}
		if configFile == "" || (liveFP == persistedFP && liveFPNext == persistedFPNext) {
			return
		}
		prevPersistedFP := persistedFP
		verifiedPrev := persistedFP
		if verifiedPrev == "" {
			verifiedPrev = prevFP
		}
		written, err := managerconf.UpdateHubPins(configFile, hub, token, verifiedPrev, liveFP, liveFPNext)
		if err != nil {
			if logf != nil {
				logf("hub TLS pin persist (%s): %v", configFile, err)
			}
			return
		}
		persistedFP, persistedFPNext = liveFP, liveFPNext
		if written && logf != nil {
			switch {
			case prevPersistedFP != liveFP:
				logf("hub TLS pin promoted to %s", liveFP)
			case liveFPNext != "":
				logf("hub TLS rotation staged next pin %s", liveFPNext)
			default:
				logf("hub TLS rotation cleared staged next pin")
			}
		}
	}
	return client, onPins
}

// DecodeDevicesPins extracts (hub_fp, hub_fp_next) from either a manager.hello reply (fromHello=true)
// or a devices.config event payload (fromHello=false).
func DecodeDevicesPins(raw json.RawMessage, fromHello bool) (fp, fpNext string, ok bool) {
	if len(raw) == 0 {
		return "", "", false
	}
	if fromHello {
		var h struct {
			Devices *struct {
				HubFP     string `json:"hub_fp"`
				HubFPNext string `json:"hub_fp_next"`
			} `json:"devices"`
		}
		if json.Unmarshal(raw, &h) != nil || h.Devices == nil || strings.TrimSpace(h.Devices.HubFP) == "" {
			return "", "", false
		}
		return strings.TrimSpace(h.Devices.HubFP), strings.TrimSpace(h.Devices.HubFPNext), true
	}
	var cfg struct {
		HubFP     string `json:"hub_fp"`
		HubFPNext string `json:"hub_fp_next"`
	}
	if json.Unmarshal(raw, &cfg) != nil || strings.TrimSpace(cfg.HubFP) == "" {
		return "", "", false
	}
	return strings.TrimSpace(cfg.HubFP), strings.TrimSpace(cfg.HubFPNext), true
}

// MoveFiles copies the built-in manager's keys from home into its own directory once and logs what happened.
func MoveFiles(home string, logf func(string, ...any)) {
	copied, err := managerconf.MoveFiles(home)
	if len(copied) > 0 {
		logf("files: copied %s from %s into %s (once; the data directory keeps them for an older build)",
			strings.Join(copied, ", "), home, managerconf.DefaultDir(home))
	}
	if err != nil {
		logf("files: %s: %v (a key not copied is read where it was)", managerconf.DefaultDir(home), err)
	}
}

// MoveConfigReport migrates hub.json manager sections into file once and logs every diagnostic notice.
func MoveConfigReport(hubDir, file string, drop []string, notStarting string, logf func(string, ...any)) error {
	rep, err := managerconf.MoveExcept(hubDir, file, drop)
	if err != nil {
		return fmt.Errorf("configuration: %w (%s)", err, notStarting)
	}
	if len(rep.Moved) > 0 {
		logf("configuration: moved %s from hub.json into %s (once; hub.json keeps its copy for an older build, "+
			"which nothing here reads; the sections as they were are in %s)", strings.Join(rep.Moved, ", "), file, rep.Backup)
	}
	if len(rep.Ignored) > 0 {
		logf("configuration: %s: hub.json's copy differs from %s's, which is the one read; hub.json's is not used "+
			"(kept in %s)", strings.Join(rep.Ignored, ", "), file, rep.Backup)
	}
	if len(rep.Stale) > 0 {
		logf("configuration: hub.json's %s changed after they moved to %s, which is the one read: make the change there",
			strings.Join(rep.Stale, ", "), file)
	}
	for _, u := range rep.Untrimmed {
		logf("configuration: could not cut a copy of hub.json down to the moved sections (it may still hold "+
			"hub.json's secrets): %s", u)
	}
	return nil
}

// ReadHubConfigAt reads database_url and listen from home/hub.json with environment overrides.
func ReadHubConfigAt(home string) (databaseURL, listen string, err error) {
	cfg := struct {
		DatabaseURL string `json:"database_url"`
		Listen      string `json:"listen"`
	}{Listen: ":18660"}
	b, rerr := os.ReadFile(filepath.Join(home, "hub.json"))
	switch {
	case rerr == nil:
		if err := json.Unmarshal(b, &cfg); err != nil {
			return "", "", fmt.Errorf("hub.json: %w", err)
		}
	case !os.IsNotExist(rerr):
		return "", "", rerr
	}
	if v := identity.Getenv("PERSONA_DATABASE_URL"); v != "" {
		cfg.DatabaseURL = v
	}
	if v := identity.Getenv("PERSONA_LISTEN"); v != "" {
		cfg.Listen = v
	}
	return cfg.DatabaseURL, cfg.Listen, nil
}

// StartSecretKeyRotation runs secret-key rotation (deferring until stageBReady closes when in Stage-A probation)
// and returns a channel closed once any background old-key watcher finishes.
func StartSecretKeyRotation(
	ctx context.Context,
	enabled bool,
	stageBReady <-chan struct{},
	rotate func(context.Context) (bool, error),
	keepDropping func(context.Context),
	logf func(string, ...any),
) (<-chan struct{}, error) {
	done := make(chan struct{})
	if !enabled {
		close(done)
		return done, nil
	}
	if stageBReady != nil {
		go func() {
			defer close(done)
			select {
			case <-stageBReady:
			case <-ctx.Done():
				return
			}
			if pending, rerr := rotate(ctx); rerr != nil {
				if logf != nil {
					logf("secret key rotation after confirm: %v", rerr)
				}
			} else if pending {
				keepDropping(ctx)
			}
		}()
		return done, nil
	}
	pending, err := rotate(ctx)
	if err != nil {
		close(done)
		return done, err
	}
	if pending {
		go func() {
			defer close(done)
			keepDropping(ctx)
		}()
	} else {
		close(done)
	}
	return done, nil
}

// HubBuild fetches version and commit from the hub's /api/v1/health endpoint.
func HubBuild(ctx context.Context, hubURL string, c *http.Client) (version, commit string, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(hubURL, "/")+"/api/v1/health", nil)
	if err != nil {
		return "", "", err
	}
	if c == nil {
		c = &http.Client{Timeout: 10 * time.Second}
	}
	resp, err := c.Do(req)
	if err != nil {
		return "", "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", "", fmt.Errorf("health answered %d", resp.StatusCode)
	}
	var h struct {
		Version string `json:"version"`
		Commit  string `json:"commit"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&h); err != nil {
		return "", "", err
	}
	return h.Version, h.Commit, nil
}

// ServingBuild fetches the serving build number/label from the hub's /api/v1/health endpoint.
func ServingBuild(ctx context.Context, hubURL string, client *http.Client) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(hubURL, "/")+"/api/v1/health", nil)
	if err != nil {
		return "", err
	}
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}
	response, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return "", fmt.Errorf("health answered %d", response.StatusCode)
	}
	var fields map[string]json.RawMessage
	if err = json.NewDecoder(io.LimitReader(response.Body, 64<<10)).Decode(&fields); err != nil {
		return "", err
	}
	raw := fields["build"]
	if len(raw) == 0 || string(raw) == "null" {
		return "", nil
	}
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return text, nil
	}
	var number json.Number
	if err = json.Unmarshal(raw, &number); err != nil {
		return "", err
	}
	return number.String(), nil
}

// EntryDeadline codes err as devicewire.CodeDeadline when ctx's deadline expired before the node answered.
func EntryDeadline(ctx context.Context, err error) error {
	if err == nil || ctx.Err() == nil || !errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	var re *rpc.Error
	if errors.As(err, &re) {
		return err
	}
	return &rpc.Error{Code: devicewire.CodeDeadline, Message: err.Error()}
}

// ServeRelayedHTTP executes a hub-relayed HTTPRequest against handler s and records the HTTPResponse.
func ServeRelayedHTTP(ctx context.Context, s http.Handler, p assistantwire.HTTPRequest, withLang func(*http.Request) *http.Request, fallback func(context.Context) i18n.Lang) (assistantwire.HTTPResponse, error) {
	target := p.Path
	if p.Query != "" {
		target += "?" + p.Query
	}
	ctx = p.WithContext(ctx)
	r, err := http.NewRequestWithContext(ctx, p.Method, target, bytes.NewReader(p.Body))
	if err != nil {
		return assistantwire.HTTPResponse{}, &rpc.Error{Code: bus.CodeInvalidParams, Message: err.Error()}
	}
	r.Header = p.CanonicalHeader()
	r.ContentLength = int64(len(p.Body))
	if len(p.Body) > 0 {
		r.Body = reqbody.NewRelayed(p.Body)
	}
	if withLang != nil {
		r = withLang(r)
	}
	w := &relayedRecorder{header: http.Header{}, lang: func() i18n.Lang {
		if l := i18n.FromRequest(r); l != "" {
			return l
		}
		if fallback != nil {
			return fallback(ctx)
		}
		return ""
	}}
	s.ServeHTTP(w, r)
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return assistantwire.HTTPResponse{ShareAuthority: w.shareAuthority, AssistantShareAuthority: w.assistantShareAuthority, Status: w.status, Header: w.header, Body: w.body.Bytes()}.WithBodyGzip(p.AcceptBodyGzip), nil
}

type relayedRecorder struct {
	shareAuthority          *devicewire.ShareAuthority
	assistantShareAuthority *devicewire.AssistantShareAuthority
	header                  http.Header
	status                  int
	body                    bytes.Buffer
	lang                    func() i18n.Lang
}

func (w *relayedRecorder) Lang() i18n.Lang {
	if w.lang == nil {
		return ""
	}
	return w.lang()
}
func (w *relayedRecorder) SetShareAuthority(a devicewire.ShareAuthority) { w.shareAuthority = &a }
func (w *relayedRecorder) SetAssistantShareAuthority(a devicewire.AssistantShareAuthority) {
	w.assistantShareAuthority = &a
}
func (w *relayedRecorder) Header() http.Header { return w.header }
func (w *relayedRecorder) Grow(n int)          { w.body.Grow(n) }
func (w *relayedRecorder) Write(p []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.body.Write(p)
}
func (w *relayedRecorder) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
	}
}
