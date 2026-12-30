// Package hubrelay is a manager's relay to the hub's API for its extensions (docs/assistant/managers.md "Extensions and the
// hub's API"). A manager may run anywhere and reach the hub only at its manager.json's hub, maybe across the internet
// with a key it pins, which its extensions know nothing of. So it serves them the hub's API on its own loopback and
// passes each request on with its own client: only the hub's API (/api/, no "." or ".." segment that would lead
// elsewhere), only with a live token of one of its own extensions (read as the hub reads it), as the extension sent
// it, without cookies or forwarding headers, adding only its proof that the request came through it
// (extwire.HeaderManagerProof), never a credential of its own. It logs neither the token nor the proof.
package hubrelay

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/osproc"
)

// Options are the relay's.
type Options struct {
	// Hub is the hub's base URL as the manager reaches it (http(s)://host:port).
	Hub string
	// Transport reaches it (the manager's, which pins the hub's key); nil: http.DefaultTransport, as the bus dials.
	Transport http.RoundTripper
	// Manager is the manager's id, and ProofKey its proof's key (extwire.ProofKey of its bus token); "": no proof.
	Manager, ProofKey string
	// Knows says whether token is a live token of one of the manager's extensions.
	Knows func(token string) bool
	// Ready says whether the manager is on the hub's bus now (nil: always). While it is not, the relay answers 503
	// itself and sends nothing on: the hub could not ask the manager whose a token is, and would count every call
	// against the manager's address.
	Ready func() bool
	// Connection is the manager's bus connection now: a comparable value that is another one for each connection
	// whose handshake went through (nil: none known). When the hub's auth layer refuses a live token on that connection
	// (401 or 503 manager_offline), the relay holds requests until Connection is another one, up to suspendMost.
	// A 401 marked manager_offline also gets a 503 answer; a plain token 401 (a revoked or unknown token) passes on.
	Connection func() any
	Logf       func(format string, args ...any)
	// Now is the clock (tests); nil: time.Now.
	Now func() time.Time
}

// errManagerAway tells ErrorHandler that ModifyResponse saw a retryable hub auth 401 for a manager still in its
// roster but off its bus. The extension gets 503 manager_offline instead of a terminal-looking token refusal.
var errManagerAway = errors.New("the hub's manager is away")

// Handler is the relay.
func Handler(o Options) (http.Handler, error) {
	target, err := url.Parse(strings.TrimRight(o.Hub, "/"))
	// The hub's address is an origin, not a URL prefix. The proof signs the path the manager sends and the hub serves
	// the API at /api/, so a base path or query would either be stripped by an edge proxy (breaking the proof) or
	// merged into every request (changing the route). Userinfo belongs nowhere in a bus address; the bus token is
	// separate. An absent port means the scheme's default.
	if err != nil || (target.Scheme != "http" && target.Scheme != "https") || target.Hostname() == "" ||
		target.User != nil || target.Path != "" || target.RawPath != "" || target.RawQuery != "" || target.ForceQuery ||
		target.Fragment != "" {
		return nil, errors.New("the hub's address is not http(s)://host:port")
	}
	if p := target.Port(); p != "" {
		n, perr := strconv.Atoi(p)
		if perr != nil || n < 1 || n > 65535 {
			return nil, errors.New("the hub's address has an invalid port")
		}
	}
	if o.Knows == nil {
		return nil, errors.New("no way to tell its extensions' tokens")
	}
	if o.Logf == nil {
		o.Logf = func(string, ...any) {}
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Ready == nil {
		o.Ready = func() bool { return true }
	}
	if o.Connection == nil {
		o.Connection = func() any { return nil }
	}
	held := &suspension{}
	var transport http.RoundTripper = http.DefaultTransport
	if o.Transport != nil {
		transport = o.Transport
	}
	if o.ProofKey != "" {
		transport = signer{next: transport, o: o}
	}
	skew := &clockSkew{}
	proxy := &httputil.ReverseProxy{
		// Rewrite (not Director): the extension's X-Forwarded-* and Forwarded are dropped, and none are added. It runs
		// after the hop-by-hop headers are gone, and the proof is set later still, as each request goes (signer).
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(target)
			// Restore Authorization after ReverseProxy strips Connection-listed hop-by-hop headers so a caller
			// cannot strip the validated credential and fall back to an unchecked ?token=.
			if auths := pr.In.Header.Values("Authorization"); len(auths) == 1 {
				pr.Out.Header["Authorization"] = []string{auths[0]}
			} else {
				pr.Out.Header.Del("Authorization")
			}
			pr.Out.Header.Del("Cookie") // the hub's admin session is no business of an extension's
			pr.Out.Header.Del(extwire.HeaderManagerProof)
		},
		Transport:     transport,
		FlushInterval: -1, // streams (a chat's feed, events) as they come
		ModifyResponse: func(res *http.Response) error {
			skew.check(res, o)
			// A token the relay no longer knows went with its extension. Pass that refusal through without a hold.
			if !refused(res) || !o.Knows(tokenOf(res.Request)) {
				return nil
			}
			// A refusal that came back after a reconnect holds nothing on the new connection.
			sentOn, _ := res.Request.Context().Value(connKey{}).(connAt)
			if sentOn.conn == o.Connection() && held.hold(sentOn.conn, o.Now()) {
				o.Logf("the hub's API: the hub does not know this manager on its bus connection now: its extensions' " +
					"requests wait for the next connection")
			}
			if res.StatusCode == http.StatusUnauthorized &&
				res.Header.Get(extwire.HeaderAuthRefused) == extwire.RefusedManagerOffline {
				return errManagerAway
			}
			return nil
		},
		ErrorLog: log.New(io.Discard, "", 0),
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			if errors.Is(err, errManagerAway) {
				answerManagerOffline(w)
				return
			}
			if r.Context().Err() == nil {
				// The method only: a path or query may hold what the extension put there, an error may quote it.
				o.Logf("the hub's API: a %s through the relay failed: %s", r.Method,
					redact(err.Error(), tokenOf(r), o.ProofKey))
			}
			apierr.WriteCode(w, http.StatusBadGateway, "hub_unreachable", errors.New("the manager could not reach the hub"))
		},
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if p := r.URL.EscapedPath(); !strings.HasPrefix(p, "/api/") || dotSegment(p) {
			apierr.WriteCode(w, http.StatusNotFound, "not_found", errors.New("only the hub's API (/api/) is passed on"))
			return
		}
		if tok, ok := requestToken(r); !ok || !o.Knows(tok) {
			apierr.WriteCode(w, http.StatusUnauthorized, "unauthorized", errors.New("not a token of this manager's extensions"))
			return
		}
		conn := o.Connection()
		if !o.Ready() || held.held(conn, o.Now()) {
			answerManagerOffline(w)
			return
		}
		_ = http.NewResponseController(w).EnableFullDuplex()
		proxy.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), connKey{}, connAt{conn})))
	}), nil
}

// answerManagerOffline sends 503 manager_offline with a 5-second retry delay when the manager is off the hub's bus or on hold.
func answerManagerOffline(w http.ResponseWriter) {
	w.Header().Set("Retry-After", "5")
	apierr.WriteCode(w, http.StatusServiceUnavailable, extwire.CodeManagerOffline,
		errors.New("the manager is not connected to the hub right now: try again shortly"))
}

// Start serves the relay on the loopback, on a port the system picks, until ctx ends: its base URL.
func Start(ctx context.Context, o Options) (string, error) {
	h, err := Handler(o)
	if err != nil {
		return "", err
	}
	ln, err := osproc.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		if ln, err = osproc.Listen("tcp", "[::1]:0"); err != nil {
			return "", err
		}
	}
	srv := &http.Server{Handler: h, ReadHeaderTimeout: 30 * time.Second, ErrorLog: log.New(io.Discard, "", 0)}
	go func() { _ = srv.Serve(ln) }()
	context.AfterFunc(ctx, func() { _ = srv.Close() })
	return "http://" + ln.Addr().String(), nil
}

// signer sets the manager's proof on each request as it goes. A bodiless GET or HEAD the hub refused as sent before
// (403 proof_replayed: the transport may send a request again, nonce and all, on a connection that dropped) is sent
// once more with a new proof.
type signer struct {
	next http.RoundTripper
	o    Options
}

func (s signer) RoundTrip(req *http.Request) (*http.Response, error) {
	res, err := s.next.RoundTrip(s.signed(req))
	if err != nil || res.StatusCode != http.StatusForbidden || !replayable(req) {
		return res, err
	}
	if codeOf(res) != extwire.CodeProofReplayed {
		return res, nil
	}
	_ = res.Body.Close()
	return s.next.RoundTrip(s.signed(req))
}

// codeOf is the code of the hub's JSON error in res ("" for none), leaving res's body as it was for whoever reads it.
func codeOf(res *http.Response) string {
	head, _ := io.ReadAll(io.LimitReader(res.Body, 4<<10))
	res.Body = readCloser{io.MultiReader(bytes.NewReader(head), res.Body), res.Body}
	var e struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(head, &e)
	return e.Code
}

// refused says whether res is the hub's auth layer refusing the token it was sent with as nobody's (401 token), or
// saying its manager is not on its bus (503 manager_offline, or a retryable 401 manager_offline):
// extwire.HeaderAuthRefused, which the hub puts on those and takes off any other response. Both kinds of 401 start a
// hold, but only manager_offline is rewritten to 503; token stays a terminal 401 for revocation and unknown tokens.
// A 401 from further on (a route whose own upstream refused its token) passes through and holds nothing.
func refused(res *http.Response) bool {
	switch v := res.Header.Get(extwire.HeaderAuthRefused); res.StatusCode {
	case http.StatusUnauthorized:
		return v == extwire.RefusedToken || v == extwire.RefusedManagerOffline
	case http.StatusServiceUnavailable:
		return v == extwire.RefusedManagerOffline
	}
	return false
}

// connKey is the manager's bus connection a request was sent on (connAt), in its context.
type connKey struct{}

type connAt struct{ conn any }

// suspendMost bounds how long the relay holds its extensions' requests after the hub refused one: past it, it tries
// again (one request a minute at most reaches a hub that still does not know the manager).
const suspendMost = time.Minute

// suspension is the relay holding its extensions' requests: since the hub refused one on connection conn.
type suspension struct {
	mu    sync.Mutex
	on    bool
	conn  any
	until time.Time
}

// hold holds the requests on connection conn, and says whether they were not held already.
func (s *suspension) hold(conn any, now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	was := s.on && conn == s.conn && now.Before(s.until)
	s.on, s.conn, s.until = true, conn, now.Add(suspendMost)
	return !was
}

// held says whether requests are held now, on connection conn: not once it is another one, nor past until.
func (s *suspension) held(conn any, now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.on && (conn != s.conn || !now.Before(s.until)) {
		s.on = false
	}
	return s.on
}

// signed is req with a new proof (a copy: a RoundTripper leaves its request as it came).
func (s signer) signed(req *http.Request) *http.Request {
	out := req.Clone(req.Context())
	out.Header.Set(extwire.HeaderManagerProof, extwire.SignProof(s.o.ProofKey, s.o.Manager, out.Method, out.URL.RequestURI(),
		tokenOf(out), s.o.Now()))
	return out
}

// replayable says whether req may be sent again as it is: a GET or HEAD with no body, not an upgrade.
func replayable(req *http.Request) bool {
	return (req.Method == http.MethodGet || req.Method == http.MethodHead) && (req.Body == nil || req.Body == http.NoBody) &&
		req.Header.Get("Upgrade") == ""
}

type readCloser struct {
	io.Reader
	io.Closer
}

// clockSkew says in the log, at most every ten minutes, that the hub's clock (its answers' Date) and this computer's
// are far enough apart that the hub refuses the proofs, or soon will (403 clock_skew).
type clockSkew struct {
	mu   sync.Mutex
	said time.Time
}

func (c *clockSkew) check(res *http.Response, o Options) {
	at, err := http.ParseTime(res.Header.Get("Date"))
	if err != nil || o.ProofKey == "" {
		return
	}
	now := o.Now()
	d := now.Sub(at).Round(time.Second)
	if d < 0 {
		d = -d
	}
	if d < extwire.ProofWindow/2 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.said.IsZero() && now.Sub(c.said) < 10*time.Minute {
		return
	}
	c.said = now
	o.Logf("the hub's clock and this computer's are %s apart: past %s the hub refuses this manager's extensions' "+
		"requests from the internet (clock_skew); set the clock right", d, extwire.ProofWindow)
}

// requestToken extracts the request's token as the relay validates it: a single "Bearer <token>" Authorization
// header, or ?token= only when no Authorization header is present. Any ambiguous, non-Bearer, or empty/whitespace-only
// Authorization header fails closed without falling back to ?token=.
func requestToken(r *http.Request) (string, bool) {
	if r == nil || r.URL == nil {
		return "", false
	}
	auths := r.Header.Values("Authorization")
	if len(auths) > 1 {
		return "", false
	}
	if len(auths) == 1 {
		tok, ok := strings.CutPrefix(auths[0], "Bearer ")
		if !ok || strings.TrimSpace(tok) == "" {
			return "", false
		}
		return tok, true
	}
	tok := r.URL.Query().Get("token")
	if strings.TrimSpace(tok) == "" {
		return "", false
	}
	return tok, true
}

// tokenOf is the request's token as the relay validates it, or "" if absent or invalid.
func tokenOf(r *http.Request) string {
	tok, ok := requestToken(r)
	if !ok {
		return ""
	}
	return tok
}

// dotSegment says whether path has a "." or ".." segment, before or after unescaping percent-encoded slashes.
func dotSegment(path string) bool {
	for _, seg := range strings.Split(path, "/") {
		s, err := url.PathUnescape(seg)
		if err != nil {
			return true
		}
		for _, part := range strings.Split(s, "/") {
			if part == "." || part == ".." {
				return true
			}
		}
	}
	return false
}

// redact is s without any of secrets.
func redact(s string, secrets ...string) string {
	for _, x := range secrets {
		if x != "" {
			s = strings.ReplaceAll(s, x, "<redacted>")
		}
	}
	return s
}
