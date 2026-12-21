package link

import (
	"bufio"
	"cmp"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
)

// Passive TLS renews its certificate under the same pinned ECDSA P-256 key.

// tlsName avoids disclosing the host's name or addresses to unauthenticated peers.
const tlsName = "connector.persona.invalid"

// Settings, not measurements: how long a certificate is valid and how long before its end it is renewed.
const (
	certLife  = 365 * 24 * time.Hour
	certRenew = 30 * 24 * time.Hour
)

// TLSDir is where the connector of the link.json at path keeps its identity: link-tls/ beside it.
func TLSDir(path string) string { return filepath.Join(filepath.Dir(path), "link-tls") }

// Pin is the fingerprint of a certificate's key.
func Pin(cert *x509.Certificate) string {
	sum := sha256.Sum256(cert.RawSubjectPublicKeyInfo)
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// identity is the key and certificate in dir, renewed when it is about to run out (a listener lives that long).
type identity struct {
	dir string
	mu  sync.Mutex
	key *ecdsa.PrivateKey
	crt *tls.Certificate
	fp  string
}

// Identity loads the connector's identity from dir, making the key the first time; fp is its pin.
func Identity(dir string) (fp string, err error) {
	id, err := loadIdentity(dir, time.Now())
	if err != nil {
		return "", err
	}
	return id.fp, nil
}

// ReadPin returns the public certificate's pin without creating an identity.
func ReadPin(dir string) string {
	if leaf := readCertificate(filepath.Join(dir, "link.crt")); leaf != nil {
		return Pin(leaf)
	}
	return ""
}

func readCertificate(path string) *x509.Certificate {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	block, _ := pem.Decode(b)
	if block == nil {
		return nil
	}
	leaf, _ := x509.ParseCertificate(block.Bytes)
	return leaf
}

func loadIdentity(dir string, now time.Time) (*identity, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return nil, err
	}
	key, err := loadOrMakeKey(filepath.Join(dir, "link.key"))
	if err != nil {
		return nil, err
	}
	id := &identity{dir: dir, key: key}
	if err := id.renew(now); err != nil {
		return nil, err
	}
	return id, nil
}

func loadOrMakeKey(file string) (*ecdsa.PrivateKey, error) {
	b, err := os.ReadFile(file)
	if errors.Is(err, os.ErrNotExist) {
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			return nil, err
		}
		der, err := x509.MarshalPKCS8PrivateKey(key)
		if err != nil {
			return nil, err
		}
		// Linked into place, never over an existing key: two processes making one at once end up with the same.
		if err := WritePrivate(file, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), false); err != nil && !os.IsExist(err) {
			return nil, err
		}
		if b, err = os.ReadFile(file); err != nil {
			return nil, err
		}
	} else if err != nil {
		return nil, err
	}
	if err := os.Chmod(file, 0o600); err != nil {
		return nil, err
	}
	block, _ := pem.Decode(b)
	if block == nil {
		return nil, fmt.Errorf("%s: not a PEM key", file)
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	key, ok := parsed.(*ecdsa.PrivateKey)
	if !ok || key.Curve != elliptic.P256() {
		return nil, fmt.Errorf("%s: the identity key must be ECDSA P-256", file)
	}
	return key, nil
}

// renew reuses a valid certificate for this key or issues its replacement.
func (id *identity) renew(now time.Time) error {
	file := filepath.Join(id.dir, "link.crt")
	leaf := readCertificate(file)
	if leaf == nil || leaf.PublicKey == nil || !id.key.PublicKey.Equal(leaf.PublicKey) ||
		now.Before(leaf.NotBefore) || !leaf.NotAfter.After(now.Add(certRenew)) {
		var err error
		leaf, err = id.issueCertificate(file, now)
		if err != nil {
			return err
		}
	}
	id.crt = &tls.Certificate{Certificate: [][]byte{leaf.Raw}, PrivateKey: id.key, Leaf: leaf}
	id.fp = Pin(leaf)
	return nil
}

func (id *identity) issueCertificate(file string, now time.Time) (*x509.Certificate, error) {

	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return nil, err
	}
	tmpl := &x509.Certificate{
		SerialNumber: serial, Subject: pkix.Name{CommonName: "Persona connector"},
		NotBefore: now.Add(-5 * time.Minute), NotAfter: now.Add(certLife),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true, DNSNames: []string{tlsName},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &id.key.PublicKey, id.key)
	if err != nil {
		return nil, err
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, err
	}
	return leaf, WritePrivate(file, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), true)

}

// certificate is the certificate to serve now, renewed first when it is running out.
func (id *identity) certificate(now time.Time) (*tls.Certificate, error) {
	id.mu.Lock()
	defer id.mu.Unlock()
	if id.crt == nil || !id.crt.Leaf.NotAfter.After(now.Add(certRenew)) {
		if err := id.renew(now); err != nil {
			return nil, err
		}
	}
	return id.crt, nil
}

// WritePrivate publishes a complete 0600 file. With replace false, the first concurrent writer wins.
func WritePrivate(path string, data []byte, replace bool) error {
	return publishPrivate(path, data, replace, true)
}

func publishPrivate(path string, data []byte, replace, durable bool) error {
	f, err := os.CreateTemp(filepath.Dir(path), stagePrefix(path)+"*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	if err := f.Chmod(0o600); err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		return err
	}
	if durable {
		if err := f.Sync(); err != nil {
			return err
		}
	}
	if err := f.Close(); err != nil {
		return err
	}
	if replace {
		return os.Rename(f.Name(), path)
	}
	return os.Link(f.Name(), path)
}

// decodePin decodes a canonical 43-character unpadded base64url SHA-256 SPKI pin.
func decodePin(fp string) ([sha256.Size]byte, bool) {
	var want [sha256.Size]byte
	encoding := base64.RawURLEncoding.Strict()
	if len(fp) != encoding.EncodedLen(len(want)) {
		return want, false
	}
	n, err := encoding.Decode(want[:], []byte(fp))
	return want, err == nil && n == len(want)
}

// ValidPin reports whether fp is a canonical 43-character unpadded base64url SHA-256 SPKI pin.
func ValidPin(fp string) bool {
	_, ok := decodePin(fp)
	return ok
}

// MatchPin verifies cert's SPKI SHA-256 digest against any valid non-empty pin in pins using constant-time comparison.
func MatchPin(cert *x509.Certificate, pins ...string) bool {
	if cert == nil {
		return false
	}
	got := sha256.Sum256(cert.RawSubjectPublicKeyInfo)
	matched := 0
	for _, raw := range pins {
		if raw == "" {
			continue
		}
		want, ok := decodePin(raw)
		if !ok {
			continue
		}
		matched |= subtle.ConstantTimeCompare(got[:], want[:])
	}
	return matched == 1
}

// ApplyPinAnnouncement applies an authenticated (fp, fp_next) announcement from a hub or mesh peer.
// It accepts announcedFP only when it matches curFP (updating fp_next) or curFPNext (promoting curFPNext -> fp).
// Unknown announcedFP values are strictly rejected to prevent MITM pin downgrade or hijacking.
// When curFP is a canonical SPKI pin, malformed announcedFP or non-empty malformed announcedFPNext leaves state unchanged.
func ApplyPinAnnouncement(curFP, curFPNext, announcedFP, announcedFPNext string) (fp, fpNext string, changed bool) {
	curFP = strings.TrimSpace(curFP)
	curFPNext = strings.TrimSpace(curFPNext)
	announcedFP = strings.TrimSpace(announcedFP)
	announcedFPNext = strings.TrimSpace(announcedFPNext)
	if curFP == "" || announcedFP == "" {
		return curFP, curFPNext, false
	}
	if ValidPin(curFP) {
		if !ValidPin(announcedFP) {
			return curFP, curFPNext, false
		}
		if announcedFPNext != "" && !ValidPin(announcedFPNext) {
			return curFP, curFPNext, false
		}
	}
	if announcedFPNext == announcedFP {
		announcedFPNext = ""
	}
	if subtle.ConstantTimeCompare([]byte(announcedFP), []byte(curFP)) == 1 {
		return curFP, announcedFPNext, announcedFPNext != curFPNext
	}
	if curFPNext != "" && subtle.ConstantTimeCompare([]byte(announcedFP), []byte(curFPNext)) == 1 {
		return curFPNext, announcedFPNext, true
	}
	return curFP, curFPNext, false
}

// PinContinues reports whether an incoming active pin newFP is authorized by an existing pairing's
// (oldFP, oldFPNext). Unlike PinsIntersect, it is strictly unidirectional: an incoming {fp: unknown, fp_next: oldFP}
// can never satisfy continuity against oldFP.
func PinContinues(oldFP, oldFPNext, newFP string) bool {
	oldFP = strings.TrimSpace(oldFP)
	oldFPNext = strings.TrimSpace(oldFPNext)
	newFP = strings.TrimSpace(newFP)
	if oldFP == "" {
		return newFP == ""
	}
	if newFP == "" {
		return false
	}
	if len(oldFP) == len(newFP) && subtle.ConstantTimeCompare([]byte(oldFP), []byte(newFP)) == 1 {
		return true
	}
	if oldFPNext != "" && len(oldFPNext) == len(newFP) && subtle.ConstantTimeCompare([]byte(oldFPNext), []byte(newFP)) == 1 {
		return true
	}
	return false
}

// PinsIntersect reports whether the non-empty pin sets {a1, a2} and {b1, b2} share a pin (or are both empty).
func PinsIntersect(a1, a2, b1, b2 string) bool {
	var as, bs []string
	for _, p := range []string{strings.TrimSpace(a1), strings.TrimSpace(a2)} {
		if p != "" {
			as = append(as, p)
		}
	}
	for _, p := range []string{strings.TrimSpace(b1), strings.TrimSpace(b2)} {
		if p != "" {
			bs = append(bs, p)
		}
	}
	if len(as) == 0 && len(bs) == 0 {
		return true
	}
	if len(as) == 0 || len(bs) == 0 {
		return false
	}
	matched := 0
	for _, a := range as {
		for _, b := range bs {
			if len(a) == len(b) {
				matched |= subtle.ConstantTimeCompare([]byte(a), []byte(b))
			}
		}
	}
	return matched == 1
}

// Pinned creates an HTTP/1.1 client that authenticates the hub by its SPKI hash(es).
func Pinned(fp string, fpNext ...string) *http.Client {
	pins := append([]string{fp}, fpNext...)
	return tlsClient(PinnedTLSConfig(pins...), directDial(nil), nil)
}

// PinnedLive creates an HTTP/1.1 client whose TLS handshake verifies the hub leaf SPKI against a
// live (fp, fp_next) pin pair, together with an apply function that validates authenticated
// announcements via ApplyPinAnnouncement, updates the live pins, closes idle pooled connections
// when the active pin promotes, and reports the updated (fp, fpNext, changed).
func PinnedLive(fp, fpNext string) (client *http.Client, apply func(announcedFP, announcedFPNext string) (newFP, newFPNext string, changed bool)) {
	fp = strings.TrimSpace(fp)
	fpNext = strings.TrimSpace(fpNext)
	if fpNext == fp || (ValidPin(fp) && fpNext != "" && !ValidPin(fpNext)) {
		fpNext = ""
	}
	var pins livePins
	pins.set(fp, fpNext)
	client = tlsClient(livePinnedTLSConfig(pins.get), directDial(nil), nil)
	var applyMu sync.Mutex
	apply = func(announcedFP, announcedFPNext string) (string, string, bool) {
		applyMu.Lock()
		defer applyMu.Unlock()
		curFP, curFPNext := pins.get()
		nextFP, nextFPNext, changed := ApplyPinAnnouncement(curFP, curFPNext, announcedFP, announcedFPNext)
		if !changed {
			return curFP, curFPNext, false
		}
		pins.set(nextFP, nextFPNext)
		pinRemoved := nextFP != curFP || (curFPNext != "" && curFPNext != nextFP && curFPNext != nextFPNext)
		if pinRemoved {
			client.CloseIdleConnections()
		}
		return nextFP, nextFPNext, true
	}
	return client, apply
}

// PinnedTLSConfig returns a TLS config verifying the server leaf SPKI against any valid non-empty pin in pins.
func PinnedTLSConfig(pins ...string) *tls.Config {
	var wants [][sha256.Size]byte
	for _, raw := range pins {
		if raw == "" {
			continue
		}
		if want, ok := decodePin(raw); ok {
			wants = append(wants, want)
		}
	}
	return &tls.Config{MinVersion: tls.VersionTLS12, NextProtos: []string{"http/1.1"},
		InsecureSkipVerify: true, // the pin check below authenticates the peer
		VerifyConnection: func(cs tls.ConnectionState) error {
			if len(wants) == 0 || len(cs.PeerCertificates) == 0 {
				return errPin
			}
			got := sha256.Sum256(cs.PeerCertificates[0].RawSubjectPublicKeyInfo)
			matched := 0
			for _, want := range wants {
				matched |= subtle.ConstantTimeCompare(got[:], want[:])
			}
			if matched != 1 {
				return errPin
			}
			return nil
		}}
}

func pinnedTLSConfig(pins ...string) *tls.Config {
	return PinnedTLSConfig(pins...)
}

// livePinnedTLSConfig evaluates the live active/staged pins on each TLS handshake so long-lived links
// can open new streams seamlessly across SPKI rotation commits without reconnecting.
func livePinnedTLSConfig(get func() (fp, fpNext string)) *tls.Config {
	return &tls.Config{MinVersion: tls.VersionTLS12, NextProtos: []string{"http/1.1"},
		InsecureSkipVerify: true, // the pin check below authenticates the peer
		VerifyConnection: func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) == 0 {
				return errPin
			}
			fp, fpNext := get()
			if !MatchPin(cs.PeerCertificates[0], fp, fpNext) {
				return errPin
			}
			return nil
		}}
}

// systemRoots replaces the system's CAs for systemTLSConfig and an https proxy (UseRootsForTesting); nil means the system's.
var systemRoots atomic.Pointer[x509.CertPool]

// UseRootsForTesting temporarily supplies test CAs for system trust.
func UseRootsForTesting(pool *x509.CertPool) (restore func()) {
	old := systemRoots.Swap(pool)
	return func() { systemRoots.Store(old) }
}

// systemTLSConfig verifies the HTTPS reverse proxy against system roots and the requested hostname.
func systemTLSConfig() *tls.Config {
	return &tls.Config{MinVersion: tls.VersionTLS12, NextProtos: []string{"http/1.1"}, RootCAs: systemRoots.Load()}
}

// tlsClient applies the hub's TLS policy after dialing its route and bounds each handshake.
func tlsClient(cfg *tls.Config, dial func(context.Context, string, string) (net.Conn, error), tunnel *sshTunnel) *http.Client {
	maxIdle := 1
	if tunnel != nil {
		maxIdle = 2
	}
	return &http.Client{
		Transport: &http.Transport{
			Proxy: nil, // an outbound proxy is dial's (proxyDial), never one the transport picks itself
			// HTTPS uses DialTLSContext. Refuse plaintext requests before opening any socket.
			DialContext: func(context.Context, string, string) (net.Conn, error) {
				return nil, errors.New("link: HTTPS required")
			},
			DialTLSContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
				raw, err := dial(ctx, network, addr)
				if err != nil {
					return nil, err
				}
				host, _, _ := net.SplitHostPort(addr)
				tlsCfg := cfg.Clone()
				if tlsCfg.ServerName == "" {
					tlsCfg.ServerName = host
				}
				c := tls.Client(raw, tlsCfg)
				hctx, cancel := tunnel.dialBudget(ctx)
				defer cancel()
				stop := context.AfterFunc(hctx, func() { _ = raw.Close() })
				err = tracedHandshake(hctx, c)
				if !stop() {
					err = hctx.Err()
				}
				if err != nil {
					raw.Close()
					if tunnel != nil {
						err = tunnel.wrapHandshakeError(ctx, err)
					}
					return nil, err
				}
				return c, nil
			},
			TLSHandshakeTimeout:   dialTimeout, // the transport dials under a context a given-up request does not end
			ResponseHeaderTimeout: dialTimeout,
			MaxIdleConns:          maxIdle,
			IdleConnTimeout:       30 * time.Second,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// testDial, when set, opens every TCP connection Link makes to the hub, a proxy or an entry hub (UseDialerForTesting).
var testDial atomic.Pointer[func(context.Context, string, string) (net.Conn, error)]

// UseDialerForTesting temporarily replaces how Link opens its TCP connections to the hub, an outbound proxy or an
// entry hub: tests put the computer on a network that reaches only some of them, under the names a hub advertises.
func UseDialerForTesting(dial func(ctx context.Context, network, addr string) (net.Conn, error)) (restore func()) {
	old := testDial.Swap(&dial)
	return func() { testDial.Store(old) }
}

// tcpDial opens one TCP connection of Link's.
func tcpDial() func(context.Context, string, string) (net.Conn, error) {
	if hook := testDial.Load(); hook != nil {
		return *hook
	}
	return (&net.Dialer{Timeout: dialTimeout, KeepAlive: 30 * time.Second}).DialContext
}

// directDial dials the hub straight; onConn sees each new connection.
func directDial(onConn func(net.Conn)) func(context.Context, string, string) (net.Conn, error) {
	dial := tcpDial()
	if onConn == nil {
		return dial
	}
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		raw, err := dial(ctx, network, addr)
		if err == nil {
			onConn(raw)
		}
		return raw, err
	}
}

// hubTLSConfig gives a configured pin precedence over system trust.
func hubTLSConfig(c *Config) *tls.Config {
	if c.FP != "" {
		return PinnedTLSConfig(c.FP, c.FPNext)
	}
	return systemTLSConfig()
}

func hubTLSConfigLive(c *Config, pins *livePins) *tls.Config {
	if c.FP != "" {
		if pins != nil {
			return livePinnedTLSConfig(pins.get)
		}
		return PinnedTLSConfig(c.FP, c.FPNext)
	}
	return systemTLSConfig()
}

// hubClient applies the same hub identity check on direct and CONNECT routes.
func hubClient(c *Config, p *url.URL, onConn func(net.Conn)) *http.Client {
	return hubClientLive(c, p, onConn, nil)
}

func hubClientLive(c *Config, p *url.URL, onConn func(net.Conn), pins *livePins) *http.Client {
	cfg := hubTLSConfigLive(c, pins)
	if p != nil {
		return tlsClient(cfg, proxyDial(p, onConn), nil)
	}
	return tlsClient(cfg, directDial(onConn), nil)
}

// trustOf is Status.Trust for c.
func trustOf(c *Config) string {
	if c.FP == "" {
		return TrustSystem
	}
	return ""
}

// wsURL joins path under base: base keeps the path a reverse proxy puts the hub under.
func wsURL(base, path string) string {
	return "wss" + strings.TrimPrefix(base, "https") + path
}

func bearer(token string) http.Header { return http.Header{"Authorization": {"Bearer " + token}} }

type diagnosticLogKey struct{}
type diagnosticTLSKey struct{}

var dialSequence atomic.Uint64

// diagnosticDial logs only bounded categories and durations, even when a peer returns sensitive text.
func diagnosticDial(ctx context.Context, url string, options *websocket.DialOptions, role, kind string, ordinal int) (*websocket.Conn, *http.Response, error) {
	logf, _ := ctx.Value(diagnosticLogKey{}).(func(string, ...any))
	if logf == nil {
		return websocket.Dial(ctx, url, options)
	}
	switch kind {
	case "lan", "ipv6", "ipv4", "name", KindSSH, KindProxy, KindEntry:
	default:
		kind = "other"
	}
	if role != "stream" {
		role = "control"
	}
	id, start := dialSequence.Add(1), time.Now()
	var mu sync.Mutex
	var dnsStart, tlsStart, upgradeStart time.Time
	tcpStarts := make(map[[2]string]time.Time)
	var dns, tcp, tlsTime, upgrade time.Duration
	var tlsDone bool
	phase := "dial"
	trace := &httptrace.ClientTrace{
		DNSStart: func(httptrace.DNSStartInfo) {
			mu.Lock()
			dnsStart = time.Now()
			if phase == "dial" {
				phase = "dns"
			}
			mu.Unlock()
		},
		DNSDone: func(httptrace.DNSDoneInfo) { mu.Lock(); dns += time.Since(dnsStart); mu.Unlock() },
		ConnectStart: func(network, addr string) {
			mu.Lock()
			tcpStarts[[2]string{network, addr}] = time.Now()
			if phase == "dial" || phase == "dns" || phase == "tcp" {
				phase = "tcp"
			}
			mu.Unlock()
		},
		ConnectDone: func(network, addr string, _ error) {
			mu.Lock()
			key := [2]string{network, addr}
			if start, ok := tcpStarts[key]; ok {
				tcp += time.Since(start)
				delete(tcpStarts, key)
			}
			mu.Unlock()
		},
		TLSHandshakeStart: func() {
			mu.Lock()
			// net/http may announce the already-complete custom handshake again.
			if tlsStart.IsZero() {
				tlsStart = time.Now()
				if phase != "upgrade" {
					phase = "tls"
				}
			}
			mu.Unlock()
		},
		TLSHandshakeDone: func(tls.ConnectionState, error) {
			mu.Lock()
			if !tlsDone && !tlsStart.IsZero() {
				tlsTime = time.Since(tlsStart)
				tlsDone = true
			}
			mu.Unlock()
		},
		GotConn: func(httptrace.GotConnInfo) { mu.Lock(); upgradeStart = time.Now(); phase = "upgrade"; mu.Unlock() },
	}
	// WithClientTrace composes hooks in place. Keep the custom handshake observer private to avoid double callbacks.
	tlsTrace := &httptrace.ClientTrace{
		TLSHandshakeStart: trace.TLSHandshakeStart,
		TLSHandshakeDone:  trace.TLSHandshakeDone,
	}
	ctx = context.WithValue(ctx, diagnosticTLSKey{}, tlsTrace)
	conn, resp, err := websocket.Dial(httptrace.WithClientTrace(ctx, trace), url, options)
	mu.Lock()
	now := time.Now()
	// Include elapsed time for phases interrupted before their Done callback.
	if phase == "dns" && dns == 0 && !dnsStart.IsZero() {
		dns = now.Sub(dnsStart)
	}
	for _, start := range tcpStarts {
		tcp += now.Sub(start)
	}
	if phase == "tls" && tlsTime == 0 && !tlsStart.IsZero() {
		tlsTime = now.Sub(tlsStart)
	}
	if !upgradeStart.IsZero() {
		upgrade = now.Sub(upgradeStart)
	}
	outcome := "success"
	if err != nil {
		outcome = "error"
		var ne net.Error
		switch {
		case errors.Is(err, context.DeadlineExceeded), errors.As(err, &ne) && ne.Timeout():
			outcome = "timeout"
		case errors.Is(err, context.Canceled):
			outcome = "canceled"
		case resp != nil:
			outcome = "http_refused"
		}
	}
	line := fmt.Sprintf("link: dial attempt=%d role=%s candidate=%d kind=%s phase=%s outcome=%s dns_us=%d tcp_us=%d tls_us=%d upgrade_us=%d total_us=%d", id, role, ordinal, kind, phase, outcome, dns.Microseconds(), tcp.Microseconds(), tlsTime.Microseconds(), upgrade.Microseconds(), now.Sub(start).Microseconds())
	mu.Unlock()
	logf("%s", line)
	return conn, resp, err
}

// Observe the real custom handshake, including failures before net/http receives a connection.
func tracedHandshake(ctx context.Context, c *tls.Conn) error {
	trace, _ := ctx.Value(diagnosticTLSKey{}).(*httptrace.ClientTrace)
	if trace == nil {
		return c.HandshakeContext(ctx)
	}
	trace.TLSHandshakeStart()
	err := c.HandshakeContext(ctx)
	trace.TLSHandshakeDone(c.ConnectionState(), err)
	return err
}

// proxyDial verifies an HTTPS proxy separately from the inner hub connection.
func proxyDial(p *url.URL, onConn func(net.Conn)) func(context.Context, string, string) (net.Conn, error) {
	defaultPort := "80"
	var secure *tls.Config // an https proxy's check; its session cache spares each stream a full handshake
	if p.Scheme == "https" {
		defaultPort = "443"
		secure = &tls.Config{MinVersion: tls.VersionTLS12, ServerName: p.Hostname(), RootCAs: systemRoots.Load(),
			ClientSessionCache: tls.NewLRUClientSessionCache(4)}
	}
	at := net.JoinHostPort(p.Hostname(), cmp.Or(p.Port(), defaultPort))
	var authorization string
	if p.User != nil {
		password, _ := p.User.Password()
		authorization = "Basic " + base64.StdEncoding.EncodeToString([]byte(p.User.Username()+":"+password))
	}
	return connectDial(at, secure, authorization, false, onConn)
}

// connectDial reaches at, checks it with secure when set, and asks it for a CONNECT to the address the transport
// dials. entry: at is an entry hub, not the computer's outbound proxy (hopError).
func connectDial(at string, secure *tls.Config, authorization string, entry bool, onConn func(net.Conn)) func(context.Context, string, string) (net.Conn, error) {
	dial := tcpDial()
	return func(ctx context.Context, _, addr string) (net.Conn, error) {
		raw, err := dial(ctx, "tcp", at)
		if err != nil {
			return nil, hopError(entry, "unreachable", err)
		}
		// Canceling the dial closes the outer socket, including a stalled CONNECT handshake.
		stop := context.AfterFunc(ctx, func() { _ = raw.Close() })
		conn, err := connectThrough(ctx, raw, authorization, secure, addr, entry)
		if !stop() {
			return nil, hopError(entry, "unreachable", ctx.Err())
		}
		if err != nil {
			_ = raw.Close()
			return nil, err
		}
		if onConn != nil {
			onConn(raw)
		}
		return tunnel{conn}, nil
	}
}

// hopError is a failure of the CONNECT hop, worded for the computer's outbound proxy or for an entry hub (entry).
func hopError(entry bool, what string, cause error) *proxyError {
	if entry {
		return &proxyError{key: "link-errors.entry_" + what, cause: cause}
	}
	return &proxyError{key: "link-errors.proxy_" + what, cause: cause}
}

// refusedError is a CONNECT answered with another status than 200. An entry hub's answers say which hop failed: 429
// is its limit on tunnels from one network, 502 and 503 that it cannot reach the hub (or is full).
func refusedError(entry bool, status int) *proxyError {
	if !entry {
		return &proxyError{key: "link-errors.proxy_rejected", status: status}
	}
	switch status {
	case http.StatusTooManyRequests:
		return &proxyError{key: "link-errors.entry_busy", status: status}
	case http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return &proxyError{key: "link-errors.entry_no_hub", status: status}
	}
	return &proxyError{key: "link-errors.entry_rejected", status: status}
}

// connectThrough completes proxy TLS and HTTP CONNECT under the outer socket deadline.
func connectThrough(ctx context.Context, raw net.Conn, authorization string, secure *tls.Config, addr string, entry bool) (net.Conn, error) {
	_ = raw.SetDeadline(time.Now().Add(dialTimeout))
	conn := raw
	if secure != nil {
		t := tls.Client(raw, secure)
		if err := t.HandshakeContext(ctx); err != nil {
			what := "tls_handshake" // not TLS at all (an http:// proxy given as https://), say
			var cv *tls.CertificateVerificationError
			var ne net.Error
			switch {
			case errors.Is(err, errPin):
				// An entry hub's key is not the one the hub named. Not errPin: that would say the hub is someone else.
				return nil, hopError(entry, "tls_failed", nil)
			case errors.As(err, &cv):
				what = "tls_failed"
			case errors.As(err, &ne) && ne.Timeout():
				what = "unreachable"
			}
			return nil, hopError(entry, what, err)
		}
		conn = t
	}
	req := &http.Request{Method: http.MethodConnect, URL: &url.URL{Opaque: addr}, Host: addr, Header: http.Header{}}
	if authorization != "" {
		req.Header.Set("Proxy-Authorization", authorization)
	}
	if err := req.Write(conn); err != nil {
		return nil, hopError(entry, "connect_failed", err)
	}
	br := bufio.NewReader(io.LimitReader(conn, 16<<10))
	resp, err := http.ReadResponse(br, req)
	if err != nil {
		return nil, hopError(entry, "connect_failed", err)
	}
	if resp.StatusCode != http.StatusOK {
		refused := refusedError(entry, resp.StatusCode)
		if s, err := strconv.Atoi(resp.Header.Get("Retry-After")); err == nil && s > 0 && refused.key == "link-errors.entry_busy" {
			refused.retry = time.Duration(min(s, 60)) * time.Second // a relay holds the link no longer than the longest backoff
		}
		return nil, refused
	}
	// The hub's TLS starts with this side's hello: a proxy that already sent tunnel bytes is not one to trust.
	if br.Buffered() != 0 {
		return nil, hopError(entry, "connect_failed", nil)
	}
	_ = raw.SetDeadline(time.Time{})
	return conn, nil
}

// tunnel preserves network error causes while hiding proxy addresses.
type tunnel struct{ net.Conn }

func (t tunnel) Read(b []byte) (int, error) {
	n, err := t.Conn.Read(b)
	return n, withoutAddrs(err)
}

func (t tunnel) Write(b []byte) (int, error) {
	n, err := t.Conn.Write(b)
	return n, withoutAddrs(err)
}

func withoutAddrs(err error) error {
	if err == nil {
		return nil
	}
	var oe *net.OpError
	if errors.As(err, &oe) && (oe.Source != nil || oe.Addr != nil) {
		return &net.OpError{Op: oe.Op, Net: oe.Net, Err: oe.Err}
	}
	return err
}
