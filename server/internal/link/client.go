// Package link connects a computer’s resident node to its hub over authenticated active or passive streams.
package link

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/i18n"
)

// NodeDownMarker identifies the legacy node_service_down diagnostic to the hub.
const NodeDownMarker = "常驻 node 没在运行" // i18n-ignore: the hub recognizes this exact peer-facing marker

// NodeDownSelf marks the computer name the hub substitutes when displaying NodeDownMarker.
const NodeDownSelf = "本机的" // i18n-ignore: the manager recognizes this exact peer-facing prefix

// nodeMissing includes recovery instructions for the resident node's operating system.
func nodeMissing(goos, target string) error {
	switch goos {
	case "windows", "darwin", "linux":
	default:
		goos = "other"
	}
	how := "link-errors.node_how_" + goos
	return NewTextError("link-errors.node_missing", nil, i18n.Args{
		"self": NewTextError("link-errors.node_down_self", nil), "marker": NewTextError("link-errors.node_down_marker", nil),
		"target": target, "how": NewTextError(how, nil),
	})
}

// These are settings, not measurements.
const (
	stagger     = 300 * time.Millisecond // ordinary candidate head start (docs/operations/link.md "Route selection")
	dialTimeout = 8 * time.Second        // one candidate: TCP, TLS and the WebSocket handshake
	checkPing   = 3 * time.Second        // a ping after the network changed
	refusedWait = 5 * time.Minute        // after the hub refused the credential, unless link.json changes
	replaceWait = 30 * time.Second       // after another persona-link of this machine took over
	pairCheck   = 2 * time.Second        // how often a connected link looks whether link.json was paired again
)

// A concurrent pairing invalidates writes from this link.
var errPairedAgain = errors.New("paired again meanwhile")

var (
	errPin               = NewTextError("link-errors.pin_mismatch", nil)
	errRedial            = NewTextError("link-errors.manual_reconnect", nil)
	errCredentialRefused = errors.New("hub refused the link credential")
	// errRepaired: link.json was paired again while the link was up; it reconnects at once with the new pairing.
	errRepaired = NewTextError("link-errors.repaired", nil)
	// serve transfers the accepted direct socket only when this cause wins cancellation.
	errDirectReady = NewTextError("link-errors.direct_ready", nil)
)

// Options are what Run needs from its caller.
type Options struct {
	Path    string // link.json
	Target  string // the resident node's socket
	Version string
	Status  func(Status)
	// Check: look at the link now (the network changed). Redial: drop it and connect again.
	Check, Redial <-chan struct{}
	Logf          func(string, ...any)
	// Presence is the menu bar app's presence, Confirms the cards it rang for (presence.go); nil without the app.
	Presence *PresenceBox
	Confirms *Confirms
	// The peer's negotiated heartbeat takes precedence over these local defaults.
	PingEvery, PingTimeout time.Duration
	// DirectRetryEvery, PairCheck and SSHBin replace the defaults in tests.
	DirectRetryEvery time.Duration
	PairCheck        time.Duration
	SSHBin           string
	// directReady observes candidate publication in package tests; production leaves it nil.
	directReady chan *directHandoff
	// routeAddrs replaces the local address lookup for route memory tests.
	routeAddrs func() ([]net.Addr, error)
	// directRecheckEvery replaces the automatic direct measurement interval in tests.
	directRecheckEvery time.Duration
	// limiter replaces passive mode's (tests).
	limiter *authLimiter
}

// httpError is a refused handshake: 401 / 403 mean the credential is no good, 429 that the hub wants a pause.
type httpError struct {
	status int
	retry  time.Duration
}

func (e *httpError) Error() string { return "HTTP " + strconv.Itoa(e.status) }

func (e *httpError) Is(target error) bool {
	return target == errCredentialRefused && (e.status == http.StatusUnauthorized || e.status == http.StatusForbidden)
}

func handshakeError(resp *http.Response, err error) error {
	if resp == nil || resp.StatusCode == http.StatusSwitchingProtocols {
		return err
	}
	he := &httpError{status: resp.StatusCode}
	if s, perr := strconv.Atoi(resp.Header.Get("Retry-After")); perr == nil {
		he.retry = time.Duration(s) * time.Second
	}
	return he
}

// retryWait suppresses recovery probes when a route returns 429, including within joined errors: the hub, or an
// entry hub at its per-network tunnel limit (each probe through it would take one more).
func retryWait(err error, wait time.Duration) (time.Duration, bool) {
	switch e := err.(type) {
	case *httpError:
		if e.status == http.StatusTooManyRequests {
			return max(wait, e.retry), false
		}
	case *proxyError:
		if e.key == "link-errors.entry_busy" {
			return max(wait, e.retry), false
		}
		return retryWait(e.cause, wait)
	case interface{ Unwrap() []error }:
		probe := true
		for _, child := range e.Unwrap() {
			delay, childProbe := retryWait(child, wait)
			wait, probe = delay, probe && childProbe
		}
		return wait, probe
	case interface{ Unwrap() error }:
		return retryWait(e.Unwrap(), wait)
	}
	return wait, true
}

// Backoff doubles to a minute with up to half the delay removed by jitter.
type backoff struct{ n int }

// plannedRedialJitter bounds the wait after the hub closed the link with 1001 (it is stopping for a planned restart or
// a slot switch, hub/restart.go): the link tries again at once, spread over this much so the computers do not all
// arrive in the same millisecond, and the backoff starts over. The hub edge queues the connection while the next slot
// activates (docs/operations/hub-restart.md), so an immediate redial is answered as soon as it is up instead of a
// second or more later. A link that broke any other way keeps the exponential backoff.
const plannedRedialJitter = 250 * time.Millisecond

// plannedRedial is the wait before redialing a hub that said it is going away: 0 to plannedRedialJitter.
func plannedRedial() time.Duration { return rand.N(plannedRedialJitter + 1) }

// plannedStop: the link ended because the hub closed it with 1001 (going away), the close it sends on a planned stop.
func plannedStop(end error) bool { return websocket.CloseStatus(end) == websocket.StatusGoingAway }

func (b *backoff) next() time.Duration {
	d := min(time.Second<<b.n, time.Minute)
	if d < time.Minute {
		b.n++
	}
	return d/2 + rand.N(d/2+1)
}

// reporter keeps the status and hands every change to Options.Status, saying which mode it is about.
type reporter struct {
	mu   sync.Mutex
	st   Status
	out  func(Status)
	mode string
	// Seed the connection generation with Unix milliseconds so tray confirmations survive process restarts.
	links uint64
}

// switchTo starts reporting about mode.
func (r *reporter) switchTo(mode string) {
	r.mu.Lock()
	r.mode = mode
	r.mu.Unlock()
}

// set serializes mutation and delivery. Callbacks must not reenter the reporter or acquire the passive lock.
func (r *reporter) set(change func(*Status)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	change(&r.st)
	r.publishLocked()
}

func (r *reporter) replace(st Status) { r.set(func(s *Status) { *s = st }) }

func (c *Config) activeStatus(state string) Status {
	return Status{State: state, Machine: c.Machine, HubName: c.HubName, MachineName: c.MachineName,
		Trust: trustOf(c), Endpoints: Ranked(c.Endpoints), SSH: cloneSSH(c.SSH)}
}

func (r *reporter) publishLocked() {
	r.st.Mode = r.mode
	if r.out != nil {
		r.out(r.st)
	}
}

// An open_failed write may finish after this control connection has been replaced.
func (r *reporter) streamFailure(ctx context.Context, generation uint64, detail string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if ctx.Err() == nil && r.st.State == "connected" && r.st.Conn == generation {
		r.st.Node, r.st.NodeError = "offline", detail
		r.publishLocked()
	}
}

// Run follows the configured mode until cancellation and reports status as the connection changes.
func Run(ctx context.Context, o Options) error {
	ctx = context.WithValue(ctx, diagnosticLogKey{}, o.Logf)
	if o.Logf == nil {
		o.Logf = func(string, ...any) {}
	}
	if o.PingEvery <= 0 || o.PingTimeout <= 0 {
		o.PingEvery, o.PingTimeout = PingEvery, PingTimeout
	}
	rep := &reporter{out: o.Status, links: uint64(time.Now().UnixMilli())}
	for ctx.Err() == nil {
		mode := currentMode(o.Path)
		mctx, cancel := context.WithCancel(ctx)
		go watchMode(mctx, o.Path, mode, cancel)
		if mode == ModePassive {
			runPassive(mctx, o, rep)
		} else {
			runActive(mctx, o, rep, backoff{})
		}
		cancel()
		if ctx.Err() == nil {
			o.Logf("mode: %s → %s", mode, currentMode(o.Path))
		}
	}
	return nil
}

func currentMode(path string) string {
	c, _ := Read(path)
	return c.CurrentMode()
}

// modeCheck is how often Run looks whether link.json switched modes (a setting).
const modeCheck = time.Second

// watchMode ends the mode being run (cancel) once link.json says another.
func watchMode(ctx context.Context, path, mode string, cancel context.CancelFunc) {
	was := stampOf(path)
	tick := time.NewTicker(modeCheck)
	defer tick.Stop()
	for currentMode(path) == mode {
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
			if now := stampOf(path); now != was {
				was = now
				break
			}
		}
	}
	cancel()
}

// runActive keeps the link to the hub up until ctx ends, starting with backoff b.
func runActive(ctx context.Context, o Options, rep *reporter, b backoff) {
	rep.switchTo(ModeActive)
	memory := routeMemory{path: o.Path, addresses: o.routeAddrs, network: systemDirectNetwork}
	if memory.addresses == nil {
		memory.addresses = net.InterfaceAddrs
	} else {
		memory.network = func() string { return routeNetwork(o.routeAddrs()) }
	}
	for ctx.Err() == nil {
		was := stampOf(o.Path) // a change from here on (paired again, an address added) cuts the wait below short
		c, err := Load(o.Path)
		if err != nil {
			memory.clear()
			memory.direct = directRouteMemory{}
			if errors.Is(err, os.ErrNotExist) {
				rep.replace(Status{State: "unpaired"})
			} else {
				rep.replace(Status{State: "waiting", Error: err.Error()})
			}
			o.waitWithProbe(ctx, time.Hour, was, nil)
			continue
		}
		rep.replace(c.activeStatus("connecting"))
		last := memory.beforeDial(c)
		l, end := dialActive(ctx, c, o.SSHBin, last, &memory)
		state := "waiting"
		if end == nil {
			for {
				start := time.Now()
				rep.links++
				l.gen = rep.links
				var handoff *directHandoff
				handoff, end = l.serve(ctx, c, o, rep, &memory)
				if c.FP != "" {
					if fp, fpNext := l.pins.get(); fp != "" {
						c.FP, c.FPNext = fp, fpNext
					}
				}
				if time.Since(start) > time.Minute {
					b = backoff{}
				}
				if handoff == nil {
					break
				}
				if ctx.Err() != nil {
					// The handoff owns an accepted socket even when the run is canceled.
					handoff.candidate.closeNow()
					return
				}
				// Adopt the already validated socket so recovery cannot drop a working SSH link.
				l, c = handoff.candidate, handoff.config
				memory.clear()
				b = backoff{}
			}
			// Ignore the link's own name and endpoint writes. Sample the stamp before rechecking the pairing.
			now := stampOf(o.Path)
			if f, err := Read(o.Path); err != nil || (f.Token == c.Token && f.SSH.Equal(c.SSH) && f.Proxy == c.Proxy &&
				f.ProxyAlways == c.ProxyAlways && f.ProxyFirst == c.ProxyFirst) {
				was = now
			}
		}
		if ctx.Err() != nil {
			return
		}
		wait := b.next()
		rateWait, canProbe := retryWait(end, wait)
		var reach func(context.Context) bool
		switch {
		case errors.Is(end, errDirectReady):
			memory.clear()
			b, wait = backoff{}, 0
		case errors.Is(end, errRedial), errors.Is(end, errRepaired):
			b, wait = backoff{}, 0
		case plannedStop(end):
			// A planned restart or slot switch: come back at once (plannedRedialJitter); should the hub not answer yet,
			// the next failure backs off from the start again.
			b, wait = backoff{}, plannedRedial()
		case errors.Is(end, errCredentialRefused):
			state, wait = "refused", refusedWait
			end = NewTextError("link-errors.credential_refused", nil)
		case !canProbe:
			wait = rateWait
		case websocket.CloseStatus(end) == CloseReplaced:
			wait = replaceWait
			end = NewTextError("link-errors.replaced", nil)
		case websocket.CloseStatus(end) == CloseRevoked:
			state, wait = "refused", refusedWait
			end = NewTextError("link-errors.credential_revoked", nil)
		case wait > probeOver:
			reach = hubProbe(c)
		}
		retry := time.Now().Add(wait)
		o.Logf("link: %s; next attempt in %s", ErrorText(i18n.En, end), wait.Round(time.Second))
		status := c.activeStatus(state)
		status.Error, status.SSHError, status.Retry = summary(end), sshStatusOf(end), &retry
		rep.replace(status)
		o.waitWithProbe(ctx, wait, was, reach)
	}
}

// waitWithProbe also wakes when an initially unreachable hub recovers.
func (o Options) waitWithProbe(ctx context.Context, d time.Duration, was fileStamp, reach func(context.Context) bool) {
	start, reason := time.Now(), "timer"
	defer func() {
		if o.Logf != nil {
			o.Logf("link: retry_wait planned_us=%d actual_us=%d wake=%s", max(d, 0).Microseconds(), time.Since(start).Microseconds(), reason)
		}
	}()
	timer := time.NewTimer(d)
	defer timer.Stop()
	poll := time.NewTicker(cmp.Or(o.PairCheck, pairCheck))
	defer poll.Stop()
	var recovered <-chan struct{}
	if reach != nil && d > probeOver {
		probeCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		recovered = probeRecovery(probeCtx, reach)
	}
	for {
		select {
		case <-ctx.Done():
			reason = "canceled"
			return
		case <-timer.C:
			return
		case <-o.Check:
			reason = "network_check"
			return
		case <-o.Redial:
			reason = "redial"
			return
		case <-recovered:
			reason = "hub_reachable"
			if o.Logf != nil {
				o.Logf("link: the hub answers again; trying now")
			}
			return
		case <-poll.C:
			if !stampOf(o.Path).Equal(was) {
				reason = "config_changed"
				return
			}
		}
	}
}

// fileStamp detects replacements even when the file's modification time is unchanged.
type fileStamp struct {
	mod time.Time
	sum [sha256.Size]byte
}

// Equal: the file was not written in between, or written back the same.
func (s fileStamp) Equal(o fileStamp) bool { return s == o }

// A content hash distinguishes config replacements with identical filesystem timestamps (#13331).
func stampOf(path string) fileStamp {
	fi, err := os.Stat(path)
	if err != nil {
		return fileStamp{}
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return fileStamp{mod: fi.ModTime()}
	}
	return fileStamp{mod: fi.ModTime(), sum: sha256.Sum256(b)}
}

const (
	probeOver  = 3 * time.Second
	probeEvery = 2 * time.Second
	healthPath = "/api/v1/health"
)

// Only a down-to-up transition may shorten this retry. An initially healthy hub keeps its backoff.
func probeRecovery(ctx context.Context, reach func(context.Context) bool) <-chan struct{} {
	recovered := make(chan struct{})
	go func() {
		tick := time.NewTicker(probeEvery)
		defer tick.Stop()
		for first := true; ctx.Err() == nil; first = false {
			if reach(ctx) {
				if !first {
					close(recovered)
				}
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
		}
	}()
	return recovered
}

// hubProbe samples fresh HTTPS connections on permitted routes. SSH-only pairings skip probing.
func hubProbe(c *Config) func(context.Context) bool {
	if len(c.Endpoints) == 0 || (c.SSH != nil && c.SSH.Always) {
		return nil
	}
	type target struct {
		client *http.Client
		req    *http.Request
	}
	var targets []target
	addTargets := func(eps []Endpoint, route *url.URL) {
		if len(eps) == 0 {
			return
		}
		client := hubClient(c, route, nil)
		client.Transport.(*http.Transport).DisableKeepAlives = true
		for _, ep := range eps {
			req, err := http.NewRequest(http.MethodGet, ep.URL+healthPath, nil)
			if err == nil && req.URL.Scheme == "https" && req.URL.Host != "" {
				req.URL.User = nil // health probes must never carry a candidate's credentials
				targets = append(targets, target{client, req})
			}
		}
	}
	if !c.ProxyAlways {
		addTargets(Ranked(c.Endpoints), nil)
	}
	p, eps, _ := proxied(c)
	addTargets(eps, p)
	if hub, entries := entryRoute(c); !c.ProxyAlways && len(entries) > 0 {
		for _, e := range entries {
			client := entryClient(c, e, nil)
			client.Transport.(*http.Transport).DisableKeepAlives = true // one tunnel a probe: an entry hub counts them
			if req, err := http.NewRequest(http.MethodGet, hub+healthPath, nil); err == nil {
				targets = append(targets, target{client, req})
			}
		}
	}

	if len(targets) == 0 {
		return nil
	}
	return scheduleProbes(len(targets), func(ctx context.Context, i int) bool {
		t := targets[i]
		return hubHealthy(t.client, t.req.WithContext(ctx))
	})
}

// A lane with queued routes gives each an early observation during the baseline.
// A slow response still gets its full health timeout after the queue has been sampled.
func scheduleProbes(count int, probe func(context.Context, int) bool) func(context.Context) bool {
	workers := min(count, maxParallelDials)
	var cursor atomic.Uint64
	return func(ctx context.Context) bool {
		ctx, cancel := context.WithCancel(ctx)
		defer cancel()
		offset := cursor.Add(uint64(workers)) - uint64(workers)
		start := int(offset % uint64(count))
		check := func(i int, limit time.Duration) (healthy, timedOut bool) {
			attempt, stop := context.WithTimeout(ctx, limit)
			defer stop()
			healthy = probe(attempt, (start+i)%count)
			if healthy {
				cancel()
			}
			return healthy, attempt.Err() == context.DeadlineExceeded
		}
		results := make(chan bool, workers)
		for worker := range workers {
			go func() {
				var retry []int
				for i := worker; i < count && ctx.Err() == nil; i += workers {
					limit := probeEvery
					if offset == 0 && i+workers < count {
						limit = stagger / time.Duration((count-1)/workers)
					}
					ok, timedOut := check(i, limit)
					if ok {
						results <- true
						return
					}
					if timedOut && limit < probeEvery {
						retry = append(retry, i)
					}
				}
				for _, i := range retry {
					if ctx.Err() != nil {
						break
					}
					if ok, _ := check(i, probeEvery); ok {
						results <- true
						return
					}
				}
				results <- false
			}()
		}
		healthy := false
		for range workers {
			healthy = <-results || healthy
		}
		return healthy
	}
}

func hubHealthy(client *http.Client, req *http.Request) bool {
	defer client.CloseIdleConnections() // release detached transport dials after cancellation
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return false
	}
	var health struct {
		OK bool `json:"ok"`
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&health) == nil && health.OK
}

// parsePairLink accepts machine-specific connector links and app links that leave the machine to the caller.
func parsePairLink(raw string) (token string, c Config, err error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || !pairScheme(u.Scheme) || (u.Host != "link" && u.Host != "pair") {
		return "", c, NewTextError("link-errors.pair_link_invalid", nil)
	}
	q := u.Query()
	token, c.Hub, c.FP, c.Machine = q.Get("token"), q.Get("hub"), q.Get("fp"), q.Get("machine")
	if fpNext := strings.TrimSpace(q.Get("fp_next")); c.FP != "" && fpNext != "" && fpNext != c.FP && ValidPin(fpNext) {
		c.FPNext = fpNext
	}
	if token == "" {
		return "", c, NewTextError("link-errors.pair_token_missing", nil)
	}
	if c.FP != "" {
		// The hub's own TLS port, pinned: url names the host, tls the port (the hub serves the API at its root).
		port := q.Get("tls")
		if port == "" {
			return "", c, NewTextError("link-errors.pair_pin_without_tls", nil)
		}
		if base, err := url.Parse(q.Get("url")); err == nil && base.Hostname() != "" {
			c.Endpoints = append(c.Endpoints, pairingEndpoint(base.Hostname(), port))
		}
	} else {
		// No pin: the hub has no TLS of its own and url is the HTTPS reverse proxy in front of it, path and all.
		e, err := urlEndpoint(strings.TrimSpace(q.Get("url")), true)
		if err != nil {
			return "", c, NewTextError("link-errors.pair_tls_required", nil)
		}
		c.Trust = TrustSystem
		c.Endpoints = append(c.Endpoints, e)
	}
	c.Endpoints = appendAlternates(c.Endpoints, q)
	if len(c.Endpoints) == 0 {
		return "", c, NewTextError("link-errors.pair_no_addresses", nil)
	}
	c.Via = viaOfPairLink(q)
	return token, c, nil
}

func pairingEndpoint(host, port string) Endpoint {
	raw := "https://" + net.JoinHostPort(host, port)
	return Endpoint{URL: raw, Kind: KindOf(raw)}
}

func appendAlternates(eps []Endpoint, q url.Values) []Endpoint {
	for _, alt := range q["alt"] {
		if e, err := normalize(alt, nil); err == nil {
			e.Manual = false
			eps = append(eps, e)
		}
	}
	return eps
}

// Pair redeems a pairing link and saves this computer's credential.
func Pair(ctx context.Context, raw, machine, name, path string) (*Config, error) {
	return PairWithSSH(ctx, raw, machine, name, path, nil)
}

// PairWithSSH also saves and uses the optional tunnel according to its routing policy.
func PairWithSSH(ctx context.Context, raw, machine, name, path string, ssh *SSH, sshBin ...string) (*Config, error) {
	token, c, err := parsePairLink(raw)
	if err != nil {
		return nil, err
	}
	if existing, err := Read(path); err == nil {
		c.Proxy, c.ProxyAlways = existing.Proxy, existing.ProxyAlways
		c.ProxyFirst = existing.ProxyFirst
		c.SSH = existing.SSH
	}
	if c.Machine != "" && machine != "" && machine != c.Machine {
		return nil, NewTextError("link-errors.pair_machine_mismatch", nil, i18n.Args{"expected": strconv.Quote(c.Machine), "actual": strconv.Quote(machine)})
	}
	c.Machine = cmp.Or(c.Machine, machine)
	if c.Machine == "" {
		return nil, NewTextError("link-errors.pair_machine_required", nil)
	}
	var bin string
	if len(sshBin) > 0 {
		bin = sshBin[0]
	}
	if err := c.setSSH(cmp.Or(ssh, c.SSH)); err != nil {
		return nil, err
	}
	// An unnamed hub entry takes its display name from this computer.
	body, _ := json.Marshal(map[string]string{"name": name, "kind": "link", "machine": c.Machine, "system_name": SystemName()})
	redeemOne := func(ctx context.Context, client *http.Client, baseURL string) (string, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+"/api/v1/auth/tokens", bytes.NewReader(body))
		if err != nil {
			return "", err
		}
		req.Header = bearer(token)
		req.Header.Set("Content-Type", "application/json")
		resp, err := client.Do(req)
		if err != nil {
			return "", err
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		if resp.StatusCode != http.StatusOK {
			// With the cause a localized summary moved to detail (as apierr.Describe, #5728).
			var e struct {
				Error  string `json:"error"`
				Detail any    `json:"detail"`
			}
			_ = json.Unmarshal(b, &e)
			why := e.Error
			detail, _ := e.Detail.(string)
			if detail != "" && why != "" && why != detail {
				why = defaultText("link-errors.hub_rejection_detail", i18n.Args{"error": why, "detail": detail})
			}
			why = cmp.Or(why, detail, resp.Status)
			return "", NewTextError("link-errors.hub_rejected", errHubRejected, i18n.Args{"error": why})
		}
		var out struct {
			Token string `json:"token"`
			Role  string `json:"role"`
		}
		if err := json.Unmarshal(b, &out); err != nil || out.Token == "" || out.Role != "link" {
			return "", NewTextError("link-errors.hub_no_credential", nil)
		}
		return out.Token, nil
	}
	// redeemVia races eps, straight to the hub or through outbound proxy p when it is set.
	redeemVia := func(eps []Endpoint, p *url.URL) (string, error) {
		client := hubClient(&c, p, nil)
		defer client.CloseIdleConnections()
		got, _, err := race(ctx, eps, func(ctx context.Context, ep Endpoint) (string, error) {
			return redeemOne(ctx, client, ep.URL)
		}, nil)
		return got, err
	}
	// redeemEntry races the hub's entry hubs, each tunneling to the hub's own address.
	redeemEntry := func() (string, error) {
		target, entries := entryRoute(&c)
		got, _, err := raceCandidates(ctx, entryCandidates(entries), false, nil, nil, func(ctx context.Context, _ Endpoint, ordinal int) (string, error) {
			client := entryClient(&c, entries[ordinal-1], nil)
			defer client.CloseIdleConnections()
			got, err := redeemOne(ctx, client, target)
			return got, entryHopError(err)
		}, nil)
		return got, err
	}
	redeemSSH := func() (string, error) {
		return withSSHTunnel(&c, *c.SSH, bin, false, func(_ *sshTunnel, client *http.Client, base string, _ int) (string, error) {
			actx, cancel := context.WithTimeout(ctx, dialTimeout)
			defer cancel()
			got, err := redeemOne(actx, client, base)
			return got, sshAttemptError(c.SSH.Server, err)
		})
	}
	got, err := dialRoutes(&c, "", redeemVia, redeemEntry, redeemSSH, func(err error) bool { return ctx.Err() != nil || pairAnswered(err) })
	if err != nil {
		return nil, NewTextError("link-errors.pair_failed", err)
	}
	c.Token = got
	err = Update(path, func(old *Config) error {
		var manual []Endpoint
		if old.Hub == c.Hub {
			manual = manualEndpoints(old.Endpoints)
		}
		keep := c
		keep.Endpoints = append(manual, c.Endpoints...)
		keep.Proxy, keep.ProxyAlways = old.Proxy, old.ProxyAlways // the computer's network setting, not the pairing's
		keep.ProxyFirst = old.ProxyFirst
		if err := keep.setSSH(cmp.Or(ssh, old.SSH)); err != nil {
			return err
		}
		c.SSH = keep.SSH
		// Pairing with a hub's link means dialing it; what passive mode had stays for switching back.
		keep.Mode, keep.Passive = ModeActive, old.Passive
		*old = keep
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &c, nil
}

var errHubRejected = errors.New("hub rejected pairing")

// pairAnswered recognizes a definitive rejection that another route cannot resolve.
func pairAnswered(err error) bool {
	return errors.Is(err, errPin) || errors.Is(err, errHubRejected)
}

// SystemName supplies the pairing display name. Prefer the macOS Computer Name, then the hostname without .local.
func SystemName() string {
	if runtime.GOOS == "darwin" {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		out, err := exec.CommandContext(ctx, "/usr/sbin/scutil", "--get", "ComputerName").Output()
		cancel()
		if name := clipText(string(out), MaxMachineName); err == nil && name != "" {
			return name
		}
	}
	host, err := os.Hostname()
	if err != nil {
		return ""
	}
	return clipText(strings.TrimSuffix(host, ".local"), MaxMachineName)
}
