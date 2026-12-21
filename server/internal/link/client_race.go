package link

import (
	"cmp"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"maps"
	"math/rand/v2"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unicode"

	"github.com/coder/websocket"
	"golang.org/x/net/http/httpproxy"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/netaddr"
	"github.com/nwverse/persona/server/internal/osproc"
)

// KindOf says what kind of address a hub URL is: the link tries lan first (docs/operations/link.md "Route selection").
func KindOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return "name"
	}
	return hostKind(u.Hostname())
}

func hostKind(host string) string {
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return "name"
	}
	switch ip = ip.Unmap(); {
	case ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLoopback():
		return "lan"
	case ip.Is6():
		return "ipv6"
	default:
		return "ipv4"
	}
}

func endpointPriority(e Endpoint) int {
	priority := 6
	switch e.Kind {
	case "lan":
		priority = 0
	case "ipv6":
		priority = 2
	case "name":
		priority = 4
	}
	if !e.Manual {
		priority++
	}
	return priority
}

// Ranked deduplicates candidates and stably orders them by route kind, then manual preference.
func Ranked(eps []Endpoint) []Endpoint {
	out := make([]Endpoint, 0, len(eps))
	seen := map[string]bool{}
	for _, e := range eps {
		if !seen[e.URL] {
			seen[e.URL] = true
			out = append(out, e)
		}
	}
	slices.SortStableFunc(out, func(a, b Endpoint) int {
		return endpointPriority(a) - endpointPriority(b)

	})
	return out
}

// normalize accepts an HTTPS URL or a host with an explicit or inherited TLS port.
func normalize(raw string, have []Endpoint) (Endpoint, error) {
	raw = strings.TrimSpace(raw)
	if !strings.Contains(raw, "://") {
		host, port := raw, ""
		if h, p, err := net.SplitHostPort(raw); err == nil {
			host, port = h, p
		}
		if port == "" {
			for _, e := range have {
				if u, err := url.Parse(e.URL); err == nil && u.Port() != "" {
					port = u.Port()
					break
				}
			}
		}
		if port == "" {
			return Endpoint{}, NewTextError("link-errors.address_port_missing", nil, i18n.Args{"address": strconv.Quote(raw)})
		}
		raw = "https://" + net.JoinHostPort(strings.Trim(host, "[]"), port)
	}
	return urlEndpoint(raw, false)
}

func urlEndpoint(raw string, reverseProxy bool) (Endpoint, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return Endpoint{}, NewTextError("link-errors.address_https_required", nil, i18n.Args{"address": strconv.Quote(raw)})
	}
	if port := u.Port(); port != "" && !validPort(port) {
		return Endpoint{}, NewTextError("link-errors.address_port_invalid", nil, i18n.Args{"address": strconv.Quote(raw)})
	}
	u.Path = strings.TrimRight(u.Path, "/")
	if reverseProxy {
		if u.Port() == "" {
			u.Host = net.JoinHostPort(u.Hostname(), "443")
		}
		u.Host = strings.ToLower(u.Host)
	}
	return Endpoint{URL: u.String(), Kind: hostKind(u.Hostname()), Manual: !reverseProxy}, nil
}

// Bound cooperative dials even when the faster stagger fills the window.
const maxParallelDials = 32

// race staggers ranked candidates. A nil drop collects an issued credential even on cancellation.
func race[T any](ctx context.Context, eps []Endpoint, try func(context.Context, Endpoint) (T, error), drop func(T)) (T, Endpoint, error) {
	return raceRanked(ctx, Ranked(eps), false, func(ctx context.Context, ep Endpoint, _ int) (T, error) { return try(ctx, ep) }, drop)
}

// Only control dials advance on definitive failure. Redemption keeps its stagger for the single-use token.
func raceRanked[T any](ctx context.Context, eps []Endpoint, advance bool, try func(context.Context, Endpoint, int) (T, error), drop func(T)) (T, Endpoint, error) {
	return raceCandidates(ctx, eps, advance, nil, nil, try, drop)
}

const directStagger = 200 * time.Millisecond

// Positive group IDs identify consecutive equivalent automatic direct candidates.
// The first success closes the field to new starts, then only its overlapping group can compete.
func raceCandidates[T any](ctx context.Context, eps []Endpoint, advance bool, groups []int, observe func(Endpoint, time.Duration), try func(context.Context, Endpoint, int) (T, error), drop func(T)) (T, Endpoint, error) {
	var zero T
	if len(eps) == 0 {
		return zero, Endpoint{}, NewTextError("link-errors.no_candidates", nil)
	}
	if err := ctx.Err(); err != nil {
		return zero, Endpoint{}, err
	}
	ctx, cancel := context.WithCancel(ctx)
	type result struct {
		v       T
		index   int
		elapsed time.Duration
		err     error
	}
	group := func(i int) int {
		if groups == nil {
			return 0
		}
		return groups[i]
	}
	results := make(chan result, min(len(eps), maxParallelDials))
	timer := time.NewTimer(0)
	defer timer.Stop()
	tick := timer.C
	var errs []error
	var pending, next int
	var best *result
	var compareUntil time.Time
	var active map[int]time.Time
	if groups != nil {
		active = make(map[int]time.Time)
	}
	// Each started worker sends once. Transfer late successes to the drainer.
	defer func() {
		cancel()
		if best != nil {
			drop(best.v)
		}
		if pending > 0 && drop != nil {
			go func(n int) {
				for range n {
					if late := <-results; late.err == nil {
						drop(late.v)
					}
				}
			}(pending)
		}
	}()
	done := ctx.Done()
raceLoop:
	for pending != 0 || next < len(eps) {
		select {
		case <-done:
			if drop != nil {
				break raceLoop
			}
			// Redemption consumes a single-use invite. Finish the canceled attempts already in flight.
			done, tick, next = nil, nil, len(eps)
		case <-tick:
			if ctx.Err() != nil {
				continue
			}
			if best != nil {
				break raceLoop
			}
			i := next
			next++
			pending++
			var start time.Time
			if group(i) != 0 {
				start = time.Now()
				active[i] = start
			}
			go func() {
				actx, stop := context.WithTimeout(ctx, dialTimeout)
				defer stop()
				v, err := try(actx, eps[i], i+1)
				var elapsed time.Duration
				if !start.IsZero() {
					elapsed = time.Since(start)
				}
				results <- result{v, i, elapsed, err}
			}()
			if next == len(eps) || pending == maxParallelDials {
				tick = nil
			} else {
				delay := stagger
				if group(i) != 0 && group(i) == group(next) {
					delay = directStagger
				}
				timer.Reset(delay)
			}
		case r := <-results:
			pending--
			delete(active, r.index)
			ep, id := eps[r.index], group(r.index)
			switch {
			case r.err == nil:
				if drop == nil {
					return r.v, ep, nil
				}
				if ctx.Err() != nil {
					drop(r.v)
					break raceLoop
				}
				if best == nil && id == 0 {
					return r.v, ep, nil
				}
				if id != 0 && observe != nil {
					observe(ep, r.elapsed)
				}
				if best == nil {
					best, compareUntil = &r, time.Now().Add(directStagger)
				} else if id == group(best.index) && (r.elapsed < best.elapsed || r.elapsed == best.elapsed && r.index < best.index) {
					drop(best.v)
					best = &r
				} else {
					drop(r.v)
				}
			case !errors.Is(r.err, context.Canceled):
				errs = append(errs, &attemptError{ep, r.err})
			}
			if best != nil {
				var lastPossible time.Time
				for i, start := range active {
					if group(i) == group(best.index) && start.After(lastPossible) {
						lastPossible = start
					}
				}
				deadline := lastPossible.Add(best.elapsed)
				if compareUntil.Before(deadline) {
					deadline = compareUntil
				}
				if wait := time.Until(deadline); wait > 0 {
					timer.Reset(wait)
					tick = timer.C
				} else {
					break raceLoop
				}
			} else if next < len(eps) && (tick == nil || advance && pending == 0 && definitiveDialFailure(r.err)) {
				timer.Reset(0)
				tick = timer.C
			}
		}
	}
	if best != nil && ctx.Err() == nil {
		winner := best
		best = nil // ownership passed to the caller
		return winner.v, eps[winner.index], nil
	}
	return zero, Endpoint{}, cmp.Or(errors.Join(errs...), ctx.Err(), context.Canceled)
}

func definitiveDialFailure(err error) bool {
	return errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, syscall.ENETUNREACH) || errors.Is(err, syscall.EHOSTUNREACH)
}

// attemptError is how one candidate failed in a race.
type attemptError struct {
	ep  Endpoint
	err error
}

func (e *attemptError) Error() string { return e.ep.URL + ": " + e.err.Error() }
func (e *attemptError) Unwrap() error { return e.err }
func (e *attemptError) Text(l i18n.Lang) string {
	return e.ep.URL + ": " + ErrorText(l, e.err)
}

// ErrorText localizes a terminal diagnostic while preserving unknown peer text and joined-error order.
func ErrorText(l i18n.Lang, err error) string {
	if err == nil {
		return ""
	}
	if text, ok := err.(interface{ Text(i18n.Lang) string }); ok {
		return text.Text(l)
	}
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		parts := []string{}
		for _, part := range joined.Unwrap() {
			parts = append(parts, ErrorText(l, part))
		}
		return strings.Join(parts, "\n")
	}
	if l == i18n.Default {
		return err.Error()
	}
	return StatusErrorText(l, err.Error())
}

// kindText is an endpoint kind in the language of the report being rendered.
func kindText(l i18n.Lang, kind string) string {
	switch kind {
	case KindSSH:
		return "SSH"
	case "lan", "ipv6", "name", "ipv4", KindProxy, KindEntry:
	default:
		kind = "address"
	}
	return i18n.T(l, "link-errors.kind_"+kind)
}

// textKinds are the kinds kindText names ("other" for the rest).
var textKinds = []string{"lan", "ipv6", "name", "ipv4", KindSSH, KindProxy, KindEntry, "other"}

// summary says in one line why the link failed, in the canonical language saved for other processes.
func summary(err error) string { return summaryText(i18n.Default, err) }

func summaryText(l i18n.Lang, err error) string {
	if err == nil {
		return ""
	}
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		var parts []string
		for _, e := range joined.Unwrap() {
			parts = append(parts, summaryText(l, e))
		}
		return strings.Join(parts, i18n.T(l, "link-errors.error_separator"))
	}
	var ae *attemptError
	if errors.As(err, &ae) {
		host := ae.ep.URL
		if u, err := url.Parse(ae.ep.URL); err == nil {
			host = u.Host + u.Path // a reverse proxy's path says which hub
		}
		return i18n.T(l, "link-errors.attempt", i18n.Args{
			"kind": kindText(l, ae.ep.Kind), "host": host, "error": describeText(l, ae.err),
		})
	}
	switch websocket.CloseStatus(err) {
	case websocket.StatusGoingAway:
		return i18n.T(l, "link-errors.hub_restarted")
	case CloseRefused:
		return i18n.T(l, "link-errors.hello_refused")
	}
	return ErrorText(l, err)
}

func describe(err error) string { return describeText(i18n.Default, err) }

// Cache fixed catalog labels in the three shipped languages.
type fixedLabel struct {
	key        string
	en, ja, zh atomic.Pointer[string]
}

func (f *fixedLabel) text(l i18n.Lang) string {
	var slot *atomic.Pointer[string]
	switch l {
	case i18n.En:
		slot = &f.en
	case i18n.Ja:
		slot = &f.ja
	case i18n.ZhHans:
		slot = &f.zh
	default:
		return i18n.T(l, f.key)
	}
	if text := slot.Load(); text != nil {
		return *text
	}
	text := i18n.T(l, f.key)
	slot.Store(&text)
	return text
}

var (
	timeoutLabel     = fixedLabel{key: "link-errors.timeout"}
	refusedLabel     = fixedLabel{key: "link-errors.connection_refused"}
	unreachableLabel = fixedLabel{key: "link-errors.unreachable"}
)

func describeText(l i18n.Lang, err error) string {
	if err == context.DeadlineExceeded {
		return timeoutLabel.text(l)
	}
	// Recognize the standard dial error chain without unwrapping a proxy's redacted diagnostic.
	cause := err
	if op, ok := cause.(*net.OpError); ok {
		cause = op.Err
	}
	if call, ok := cause.(*os.SyscallError); ok {
		cause = call.Err
	}
	if errno, ok := cause.(syscall.Errno); ok {
		switch errno {
		case syscall.ECONNREFUSED:
			return refusedLabel.text(l)
		case syscall.EHOSTUNREACH, syscall.ENETUNREACH, syscall.EADDRNOTAVAIL:
			return unreachableLabel.text(l)
		}
	}
	if pe, ok := errors.AsType[*proxyError](err); ok {
		return pe.Text(l)
	}
	if he, ok := errors.AsType[*httpError](err); ok {
		return i18n.T(l, "link-errors.http_response", i18n.Args{"error": he.Error()})
	}
	if key := certificateErrorKey(err); key != "" {
		return i18n.T(l, key)
	}

	if ne, ok := errors.AsType[net.Error](err); errors.Is(err, context.DeadlineExceeded) || ok && ne.Timeout() {
		return timeoutLabel.text(l)
	}
	if errors.Is(err, syscall.ECONNREFUSED) {
		return refusedLabel.text(l)
	}
	if errors.Is(err, syscall.EHOSTUNREACH) || errors.Is(err, syscall.ENETUNREACH) || errors.Is(err, syscall.EADDRNOTAVAIL) {
		return unreachableLabel.text(l)
	}
	if hasErrorType[*net.DNSError](err) {
		return i18n.T(l, "link-errors.dns_failed")
	}
	return ErrorText(l, err)
}

// Match old canonical status strings against the fixed catalog before translating their arguments.
type savedForm struct {
	key, prefix, middle, suffix string
	first, second               string
}

type savedIndex struct {
	exact map[string]*fixedLabel
	forms []savedForm
	kinds map[string]string
}

var savedCatalog = sync.OnceValue(func() *savedIndex {
	index := &savedIndex{exact: make(map[string]*fixedLabel), kinds: make(map[string]string)}
	retired := i18n.Retired(i18n.Default)
	for _, kind := range textKinds {
		index.kinds[kindText(i18n.Default, kind)+" "] = kind
	}
	for _, group := range []struct{ prefix, names string }{
		{"link-errors.", `node_down_self node_down_marker node_how_windows node_how_darwin node_how_linux node_how_other pin_mismatch
proxy_invalid proxy_unreachable proxy_tls_failed proxy_tls_handshake proxy_connect_failed proxy_rejected
proxy_only_none entry_unreachable entry_tls_failed entry_tls_handshake entry_connect_failed entry_rejected entry_busy
entry_no_hub entry_hub_silent manual_reconnect repaired direct_ready credential_refused replaced credential_revoked
heartbeat_timeout heartbeat_after_network_change network_address_gone stream_open_failed no_candidates
hub_restarted hello_refused http_response hostname_mismatch certificate_untrusted timeout connection_refused
unreachable dns_failed pair_link_invalid pair_token_missing pair_pin_without_tls pair_tls_required
pair_no_addresses pair_machine_mismatch pair_machine_required hub_rejected hub_no_credential pair_failed
not_paired address_port_missing address_https_required address_port_invalid running listen_invalid
listen_port_invalid listen_host_invalid address_port_required address_invalid address_zone no_local_address
local_addresses_failed tls_identity connector_link_invalid connector_link_incomplete mode_invalid
listen_permission listen_in_use listen_address_missing config_incomplete`},
		{"link-cli.", `systemd_unavailable_detail systemd_not_linux systemctl_missing systemd_not_booted`},
		{"link-tray.", `ssh_error_no_ssh ssh_error_auth_refused ssh_error_host_key ssh_error_forward_refused
ssh_error_target_unreachable ssh_error_ssh_unreachable ssh_error_invalid`},
	} {
		for name := range strings.FieldsSeq(group.names) {
			key := group.prefix + name
			// The current wording, then the earlier ones an older persona-link may have stored or sent (#29207).
			for _, canonical := range append([]string{defaultText(key)}, retired[key]...) {
				index.add(key, canonical)
			}
		}
	}
	// A specific wrapper precedes a more open-ended one.
	fixed := func(f savedForm) int { return len(f.prefix) + len(f.middle) + len(f.suffix) }
	slices.SortStableFunc(index.forms, func(a, b savedForm) int { return fixed(b) - fixed(a) })
	return index
})

// add indexes one canonical wording of key: a fixed text as is, a template by its fixed parts around one or two
// placeholders.
func (index *savedIndex) add(key, canonical string) {
	prefix, tail, hasArgs := strings.Cut(canonical, "{")
	if !hasArgs {
		index.exact[canonical] = &fixedLabel{key: key}
		return
	}
	first, tail, _ := strings.Cut(tail, "}")
	middle, tail, two := strings.Cut(tail, "{")
	f := savedForm{key: key, prefix: prefix, first: first, suffix: middle}
	if two {
		f.middle = middle
		f.second, f.suffix, _ = strings.Cut(tail, "}")
	}
	index.forms = append(index.forms, f)
}

// StatusErrorText renders old canonical status text too. Unknown peer and operating-system text is opaque.
func StatusErrorText(l i18n.Lang, text string) string { return statusErrorText(l, text, 0) }

func statusErrorText(l i18n.Lang, text string, depth int) string {
	if text == "" || l == i18n.Default || depth >= 8 {
		return text
	}
	catalog := savedCatalog()
	if label := catalog.exact[text]; label != nil {
		return label.text(l)
	}
	if localized, ok := nodeMissingErrorText(l, text); ok {
		return localized
	}
	// The default-language colon separates both listener and candidate diagnostics.
	const separator = "：" // i18n-ignore: canonical listener and candidate separator
	if pos := strings.LastIndex(text, separator); pos >= 0 {
		left, reason := text[:pos], text[pos+len(separator):]
		if label := catalog.exact[reason]; label != nil {
			switch label.key {
			case "link-errors.listen_permission", "link-errors.listen_in_use", "link-errors.listen_address_missing":
				if _, _, err := net.SplitHostPort(left); err == nil {
					return i18n.T(l, "link-errors.listen_failed", i18n.Args{"listen": left, "error": label.text(l)})
				}
			}
		}
	}
	for _, f := range catalog.forms {
		body, ok := strings.CutPrefix(text, f.prefix)
		if !ok {
			continue
		}
		body, ok = strings.CutSuffix(body, f.suffix)
		if !ok || body == "" {
			continue
		}
		args := i18n.Args{}
		if f.second != "" {
			// Both captures must be nonempty even when the value starts with the separator.
			left, right, found := strings.Cut(body[1:], f.middle)
			if !found || right == "" {
				continue
			}
			args[f.second] = right
			body = body[:1+len(left)]
		}
		if f.first == "error" {
			body = statusErrorText(l, body, depth+1)
		}
		args[f.first] = body
		return i18n.T(l, f.key, args)
	}
	if left, detail, ok := strings.Cut(text, separator); ok && detail != "" {
		for prefix, kind := range catalog.kinds {
			if host, found := strings.CutPrefix(left, prefix); found {
				if hostOnly, _, _ := strings.Cut(host, "/"); savedHost(kind, hostOnly) {
					return i18n.T(l, "link-errors.attempt", i18n.Args{"kind": kindText(l, kind), "host": host, "error": statusErrorText(l, detail, depth+1)})
				}
			}
		}
	}
	return text
}

// savedHost: host, as a saved attempt line of kind names it, is an address. host:port; or, for an entry hub, which
// goes by its URL and so without the port on 443, a public name (it has a dot) or a bracketed IPv6 literal alone.
func savedHost(kind, host string) bool {
	if _, _, err := net.SplitHostPort(host); err == nil {
		return true
	}
	if kind != KindEntry || !strings.ContainsAny(host, ".[") ||
		strings.ContainsFunc(host, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) {
		return false
	}
	u, err := url.Parse("https://" + host)
	return err == nil && u.User == nil && u.Host == host && u.Hostname() != "" && u.Port() == "" && !strings.HasSuffix(host, ":")
}

// nodeMissingErrorText recognizes the adjacent placeholders in the canonical node-down diagnostic.
func nodeMissingErrorText(l i18n.Lang, text string) (string, bool) {
	rest, found := strings.CutPrefix(text, NodeDownSelf+NodeDownMarker+"（") // i18n-ignore: parses the canonical node-down prefix
	if !found {
		return "", false
	}
	boundary := strings.LastIndex(rest, " 连不上）：") // i18n-ignore: parses the canonical node-down target suffix
	if boundary < 0 {
		return "", false
	}
	target, how := rest[:boundary], rest[boundary+len(" 连不上）："):] // i18n-ignore: parses the canonical node-down target suffix
	if label := savedCatalog().exact[how]; label != nil && strings.HasPrefix(label.key, "link-errors.node_how_") {
		return i18n.T(l, "link-errors.node_missing", i18n.Args{
			"self": i18n.T(l, "link-errors.node_down_self"), "marker": i18n.T(l, "link-errors.node_down_marker"),
			"target": target, "how": label.text(l),
		}), true
	}
	return "", false
}

// defaultText produces the canonical text stored on disk and sent to peers.
func defaultText(key string, args ...i18n.Args) string { return i18n.T(i18n.Default, key, args...) }

// textError retains the translation key and wrapped cause for terminal rendering.
type textError struct {
	key   string
	args  i18n.Args
	cause error
}

// NewTextError keeps the catalog key and cause for localized display and errors.Is.
func NewTextError(key string, cause error, args ...i18n.Args) error {
	e := &textError{key: key, cause: cause}
	if len(args) > 0 {
		e.args = args[0]
	}
	if _, named := e.args["error"]; cause != nil && !named {
		withCause := i18n.Args{}
		maps.Copy(withCause, e.args)
		withCause["error"] = cause
		e.args = withCause
	}
	return e
}

func (e *textError) Error() string { return e.Text(i18n.Default) }
func (e *textError) Unwrap() error { return e.cause }
func (e *textError) Text(l i18n.Lang) string {
	if len(e.args) == 0 {
		return i18n.T(l, e.key)
	}
	args := i18n.Args{}
	for name, value := range e.args {
		switch value := value.(type) {
		case error:
			args[name] = ErrorText(l, value)
		case interface{ Text(i18n.Lang) string }:
			args[name] = value.Text(l)
		default:
			args[name] = value
		}
	}
	return i18n.T(l, e.key, args)
}

// StatusText identifies a saved fragment that StatusErrorText can translate.
type StatusText string

// Text renders only the marked fragment, never arbitrary surrounding peer or OS text.
func (s StatusText) Text(l i18n.Lang) string { return StatusErrorText(l, string(s)) }

// KindProxy identifies an outbound HTTP CONNECT route in status and errors.
const KindProxy = "proxy"

// ProxyOff as Config.Proxy turns the environment's proxy off.
const ProxyOff = "off"

// proxyError exposes the CONNECT failure category and keeps sensitive addresses out of its text.
type proxyError struct {
	key    string
	status int
	retry  time.Duration // an entry hub's 429: its Retry-After
	cause  error
}

func (e *proxyError) Error() string { return e.Text(i18n.Default) }
func (e *proxyError) Unwrap() error { return e.cause }
func (e *proxyError) Text(l i18n.Lang) string {
	if e.status != 0 {
		return i18n.T(l, e.key, i18n.Args{"status": e.status})
	}
	return i18n.T(l, e.key)
}

var errProxyInvalid = &proxyError{key: "link-errors.proxy_invalid"}

// A proxy-only configuration must have an eligible route.
var errProxyOnlyNone = &proxyError{key: "link-errors.proxy_only_none"}

// Why SetProxyAlways refuses to turn proxy-only mode on.
var (
	ErrProxyAlwaysNeedsURL  = NewTextError("link-errors.proxy_always_needs_url", nil)
	ErrProxyFirstNeedsURL   = NewTextError("link-errors.proxy_first_needs_url", nil)
	ErrProxyFirstSSHAlways  = NewTextError("link-errors.proxy_first_ssh_always", nil)
	ErrProxyAlwaysSSHAlways = NewTextError("link-errors.proxy_always_ssh_always", nil)
	ErrSSHAlwaysProxyAlways = NewTextError("link-errors.ssh_always_proxy_always", nil)
)

// proxySettings selects the proxy and bypass list used for both dialing and route memory.
func proxySettings(c *Config) (raw, noProxy string) {
	env := httpproxy.FromEnvironment() // https_proxy and no_proxy, lower case first, as Go's net/http reads them
	return cmp.Or(c.Proxy, env.HTTPSProxy, os.Getenv("all_proxy"), os.Getenv("ALL_PROXY")), env.NoProxy
}

// proxied filters bypassed candidates and puts LAN routes last. Invalid environment proxies are ignored.
func proxied(c *Config) (*url.URL, []Endpoint, error) {
	raw, noProxy := proxySettings(c)
	if raw == "" || raw == ProxyOff {
		return nil, nil, nil
	}
	// Only NO_PROXY's answer is wanted here: the stand-in keeps the real URL (and its credentials) out of httpproxy.
	use := (&httpproxy.Config{HTTPSProxy: "http://proxy.invalid", NoProxy: noProxy}).ProxyFunc()
	var eps, lan []Endpoint
	for _, ep := range Ranked(c.Endpoints) {
		u, err := url.Parse(ep.URL)
		if err != nil {
			continue
		}
		if via, _ := use(u); via == nil {
			continue
		}
		if e := (Endpoint{URL: ep.URL, Kind: KindProxy, Manual: ep.Manual}); ep.Kind == "lan" {
			lan = append(lan, e)
		} else {
			eps = append(eps, e)
		}
	}
	if eps = append(eps, lan...); len(eps) == 0 {
		return nil, nil, nil
	}
	p, err := ParseProxy(raw)
	switch {
	case err != nil && c.Proxy == "":
		return nil, nil, nil
	case err != nil:
		return nil, nil, err
	}
	return p, eps, nil
}

// proxyRoute reports an unusable exclusive proxy as a route failure.
func proxyRoute(c *Config) (*url.URL, []Endpoint, error) {
	p, eps, err := proxied(c)
	if c.ProxyAlways && p == nil && err == nil {
		err = errProxyOnlyNone
	}
	return p, eps, err
}

// KindSSH is the route kind reported in Status when the link runs through the SSH tunnel.
const KindSSH = "ssh"

// DirectRetryEvery bounds normal direct recovery probes on an optional SSH tunnel.
const DirectRetryEvery = 2 * time.Minute

// DefaultTargetPort is the hub setup TLS port used when the endpoints supply none.
const DefaultTargetPort = "18662"

// SSH configures a shared local forward that carries end-to-end TLS to the hub.
type SSH struct {
	// Server is [user@]host[:port], or a host alias from ~/.ssh/config.
	Server string `json:"server"`
	// Target is host:port of the hub as Server sees it (default 127.0.0.1:<TLS port>).
	Target string `json:"target"`
	// Always: only the tunnel is used; direct hub addresses are not tried.
	Always bool `json:"always,omitempty"`
}

// Equal reports whether a and b describe the same SSH tunnel settings.
func (a *SSH) Equal(b *SSH) bool {
	return a == b || (a != nil && b != nil && *a == *b)
}

func cloneSSH(s *SSH) *SSH {
	if s == nil {
		return nil
	}
	return new(*s)
}

// Codes for SSHError and SSHStatusError.
const (
	SSHNoBinary          = "no_ssh"
	SSHAuthRefused       = "auth_refused"
	SSHHostKey           = "host_key"
	SSHForwardRefused    = "forward_refused"
	SSHTargetUnreachable = "target_unreachable"
	SSHUnreachable       = "ssh_unreachable"
	SSHInvalid           = "invalid"
)

// SSHStatusError carries the structured failure rendered by the tray and CLI.
type SSHStatusError struct {
	Code   string `json:"code"`
	Server string `json:"server,omitempty"`
	Target string `json:"target,omitempty"`
}

// Text formats the SSH failure in language l.
func (e SSHStatusError) Text(l i18n.Lang) string {
	code := e.Code
	switch code {
	case SSHNoBinary, SSHAuthRefused, SSHHostKey, SSHForwardRefused, SSHTargetUnreachable, SSHInvalid:
	default:
		code = SSHUnreachable
	}
	args := i18n.Args{"server": e.Server, "target": e.Target}
	if code == SSHHostKey {
		args["cmd"] = SSHLoginCommand(e.Server)
	}
	return i18n.T(l, "link-tray.ssh_error_"+code, args)
}

// SSHError is a failure of the SSH tunnel, rendered as one plain sentence per failure mode.
type SSHError struct {
	Code   string
	Server string
	Target string
	Err    error
}

func (e *SSHError) Error() string { return e.Text(i18n.Default) }
func (e *SSHError) Unwrap() error { return e.Err }

// Text returns the single-sentence explanation in language l.
func (e *SSHError) Text(l i18n.Lang) string {
	return SSHStatusError{Code: e.Code, Server: e.Server, Target: e.Target}.Text(l)
}

// StatusError turns an *SSHError anywhere inside err into Status.SSHError, or nil when none failed.
func sshStatusOf(err error) *SSHStatusError {
	se, ok := errors.AsType[*SSHError](err)
	if !ok {
		return nil
	}
	return &SSHStatusError{Code: se.Code, Server: se.Server, Target: se.Target}
}

// SSHLoginCommand is the terminal command shown when the server's host key is not in known_hosts yet.
func SSHLoginCommand(server string) string {
	dest, port, _, err := parseSSHServer(server)
	if err != nil || dest == "" {
		return "ssh " + strings.TrimSpace(server)
	}
	if port != "" {
		return "ssh -p " + port + " " + dest
	}
	return "ssh " + dest
}

// stderrCapture keeps up to 4 KB of ssh's stderr and wakes waiters whenever bytes arrive.
type stderrCapture struct {
	mu     sync.Mutex
	b      []byte
	notify chan struct{}
}

func (s *stderrCapture) Write(p []byte) (int, error) {
	s.mu.Lock()
	s.b = append(s.b, p...)
	if len(s.b) > 4096 {
		s.b = s.b[len(s.b)-4096:]
	}
	ch := s.notify
	s.notify = make(chan struct{})
	s.mu.Unlock()
	close(ch)
	return len(p), nil
}

func (s *stderrCapture) String() string {
	text, _ := s.snapshot()
	return text
}

func (s *stderrCapture) snapshot() (string, <-chan struct{}) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return string(s.b), s.notify
}

// sshTunnel is one running `ssh -N -L` process carrying both the link and any streams opened on it.
type sshTunnel struct {
	cfg       SSH
	localAddr string
	cmd       *exec.Cmd
	stderr    *stderrCapture
	done      chan struct{}
	closing   chan struct{}
	waitErr   error
	once      sync.Once

	diagnosticDeadline time.Time // TestSSH's request budget, also used by detached transport dials
}

func (t *sshTunnel) dialBudget(ctx context.Context) (context.Context, context.CancelFunc) {
	if t != nil && !t.diagnosticDeadline.IsZero() {
		return context.WithDeadline(ctx, t.diagnosticDeadline)
	}
	return context.WithTimeout(ctx, dialTimeout)
}

const (
	sshForwardPortMin    = 49152
	sshForwardPortMax    = 65535
	sshForwardPortProbes = 16
)

// freeLoopbackAddr picks a free loopback TCP address for the local forward.
// Probing random dynamic ports avoids OS bind(0) allocators (such as Linux's
// first-free odd-port scan) handing the just-closed port right back to a
// concurrent listener while the tunnel starts and authenticates.
func freeLoopbackAddr() (string, error) {
	for range sshForwardPortProbes {
		port := sshForwardPortMin + rand.N(sshForwardPortMax-sshForwardPortMin+1)
		ln, err := osproc.Listen("tcp", "127.0.0.1:"+strconv.Itoa(port))
		if err != nil {
			continue
		}
		addr := ln.Addr().String()
		_ = ln.Close()
		return addr, nil
	}
	ln, err := osproc.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", err
	}
	defer ln.Close()
	return ln.Addr().String(), nil
}

// startSSHTunnel starts a local forward. Its caller retries a port collision once.
func startSSHTunnel(sshBin string, cfg SSH) (*sshTunnel, error) {
	bin := strings.TrimSpace(sshBin)
	if bin == "" {
		bin = "ssh"
	}
	resolved, err := exec.LookPath(bin)
	if err != nil {
		return nil, cfg.failure(SSHNoBinary, err)
	}
	dest, port, canonServer, err := parseSSHServer(cfg.Server)
	if err != nil {
		return nil, err
	}
	target, err := parseSSHTarget(cfg.Target, nil)
	if err != nil {
		return nil, err
	}
	cfg.Server, cfg.Target = canonServer, target

	localAddr, err := freeLoopbackAddr()
	if err != nil {
		return nil, err
	}
	args := []string{
		"-o", "BatchMode=yes", "-o", "ExitOnForwardFailure=yes", "-o", "ConnectTimeout=10",
		"-o", "ServerAliveInterval=15", "-o", "ServerAliveCountMax=3",
		"-N", "-L", localAddr + ":" + target,
	}
	if port != "" {
		args = append(args, "-p", port)
	}
	args = append(args, "--", dest)

	stderr := &stderrCapture{notify: make(chan struct{})}
	cmd := exec.Command(resolved, args...)
	cmd.Stdout = io.Discard
	cmd.Stderr = stderr
	cmd.SysProcAttr = sshProcAttr()
	if err := cmd.Start(); err != nil {
		if errors.Is(err, exec.ErrNotFound) || errors.Is(err, os.ErrNotExist) {
			return nil, cfg.failure(SSHNoBinary, err)
		}
		return nil, cfg.failure(SSHUnreachable, err)
	}
	t := &sshTunnel{
		cfg: cfg, localAddr: localAddr, cmd: cmd, stderr: stderr,
		done: make(chan struct{}), closing: make(chan struct{}),
	}
	go func() {
		t.waitErr = cmd.Wait()
		close(t.done)
	}()
	return t, nil
}

func channelClosed(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

func (t *sshTunnel) close() {
	if t == nil {
		return
	}
	t.once.Do(func() {
		close(t.closing)
		if t.cmd != nil && t.cmd.Process != nil {
			pid := t.cmd.Process.Pid
			_ = osproc.StopGroup(pid, true)
			_ = osproc.Kill(pid)
			<-t.done
			osproc.SweepGroup(pid, 200*time.Millisecond)
		}
	})
}

func (t *sshTunnel) localBindBusy() bool {
	low := strings.ToLower(t.stderr.String())
	return strings.Contains(low, "address already in use") || strings.Contains(low, "only one usage of each socket address")
}

// dialTCP connects to ssh's local -L listener, waiting briefly while ssh finishes authenticating and binds the port.
func (t *sshTunnel) dialTCP(ctx context.Context) (net.Conn, error) {
	d := &net.Dialer{Timeout: 2 * time.Second, KeepAlive: 30 * time.Second}
	for {
		if channelClosed(t.done) {
			return nil, t.classifyExit(t.waitErr)
		}
		raw, err := d.DialContext(ctx, "tcp", t.localAddr)
		if channelClosed(t.done) {
			if raw != nil {
				raw.Close()
			}
			return nil, t.classifyExit(t.waitErr)
		}
		if err == nil {
			return raw, nil
		}
		select {
		case <-ctx.Done():
			if channelClosed(t.closing) {
				return nil, ctx.Err()
			}
			if channelClosed(t.done) {
				return nil, t.classifyExit(t.waitErr)
			}
			return nil, t.cfg.failure(SSHUnreachable, ctx.Err())
		case <-t.done:
			return nil, t.classifyExit(t.waitErr)
		case <-time.After(20 * time.Millisecond):
		}
	}
}

func classifyStderrCode(stderr string) string {
	text := strings.ToLower(stderr)
	if strings.Contains(text, "host key") && strings.Contains(text, "not known") {
		return SSHHostKey
	}
	for _, group := range []struct {
		code     string
		messages []string
	}{
		{SSHHostKey, []string{"host key verification failed", "remote host identification has changed", "authenticity of host"}},
		{SSHAuthRefused, []string{"permission denied", "authentication failed", "too many authentication failures", "no more authentication methods"}},
		{SSHForwardRefused, []string{"administratively prohibited", "forwarding is disabled", "port forwarding failed", "forwarding disabled"}},
		{SSHTargetUnreachable, []string{"connect failed", "open failed"}},
	} {
		for _, msg := range group.messages {
			if strings.Contains(text, msg) {
				return group.code
			}
		}
	}
	return ""
}

func (s SSH) failure(code string, err error) *SSHError {
	return &SSHError{Code: code, Server: s.Server, Target: s.Target, Err: err}
}

func (t *sshTunnel) classifyExit(fallback error) error {
	stderr := t.stderr.String()
	return t.cfg.failure(cmp.Or(classifyStderrCode(stderr), SSHUnreachable), cmp.Or(fallback, errors.New(strings.TrimSpace(stderr))))
}

func hasErrorType[T error](err error) bool {
	_, ok := errors.AsType[T](err)
	return ok
}

func certificateErrorKey(err error) string {
	switch {
	case errors.Is(err, errPin):
		return "link-errors.pin_mismatch"
	case hasErrorType[x509.HostnameError](err):
		return "link-errors.hostname_mismatch"
	case hasErrorType[x509.UnknownAuthorityError](err), hasErrorType[*tls.CertificateVerificationError](err):
		return "link-errors.certificate_untrusted"
	}
	return ""
}

func isCertError(err error) bool { return certificateErrorKey(err) != "" }

// wrapHandshakeError preserves certificate failures and classifies other errors from the SSH channel.
func (t *sshTunnel) wrapHandshakeError(ctx context.Context, err error) error {
	if isCertError(err) {
		return err
	}
	if channelClosed(t.closing) {
		return cmp.Or(ctx.Err(), err)
	}
	// The socket may close just before SSH writes its channel failure to stderr.
	deadline := time.NewTimer(100 * time.Millisecond)
	defer deadline.Stop()
	for {
		stderr, ch := t.stderr.snapshot()
		if code := classifyStderrCode(stderr); code != "" {
			return t.cfg.failure(code, err)
		}
		if channelClosed(t.done) {
			return t.classifyExit(err)
		}
		select {
		case <-ch:
		case <-t.done:
			return t.classifyExit(err)
		case <-deadline.C:
			return t.cfg.failure(SSHTargetUnreachable, err)
		case <-ctx.Done():
			return t.cfg.failure(cmp.Or(classifyStderrCode(t.stderr.String()), SSHTargetUnreachable), err)
		}
	}
}

// tunnelBaseURL retains the hub hostname and reverse-proxy prefix inside the tunnel.
func tunnelBaseURL(c *Config, cfg SSH) string {
	if c != nil {
		for _, e := range c.Endpoints {
			if strings.HasPrefix(e.URL, "https://") {
				return e.URL
			}
		}
	}
	return "https://" + cfg.Target
}

// Run the hub's TLS policy over the local SSH forward. Only the credential-free TestSSH probe can use nil c.
func tunnelClient(c *Config, t *sshTunnel) *http.Client {
	return tunnelClientLive(c, t, nil)
}

func tunnelClientLive(c *Config, t *sshTunnel, pins *livePins) *http.Client {
	var cfg *tls.Config
	if c == nil {
		// Only the credential-free TestSSH health request may use an unpaired tunnel.
		cfg = systemTLSConfig()
		cfg.InsecureSkipVerify = true
	} else {
		cfg = hubTLSConfigLive(c, pins)
	}
	return tlsClient(cfg, func(ctx context.Context, _, _ string) (net.Conn, error) {
		ctx, cancel := t.dialBudget(ctx)
		defer cancel()
		return t.dialTCP(ctx)
	}, t)
}

// withSSHTunnel retries a bind collision once and transfers ownership only to a successful control link.
func withSSHTunnel[T any](c *Config, cfg SSH, bin string, keep bool, run func(*sshTunnel, *http.Client, string, int) (T, error)) (T, error) {
	for attempt := 1; ; attempt++ {
		t, err := startSSHTunnel(bin, cfg)
		if err != nil {
			var zero T
			return zero, err
		}
		client := tunnelClient(c, t)
		result, err := run(t, client, tunnelBaseURL(c, cfg), attempt)
		if keep && err == nil {
			return result, nil
		}
		retry := err != nil && attempt == 1 && t.localBindBusy()
		client.CloseIdleConnections()
		t.close()
		if !retry {
			return result, err
		}
	}
}

func sshAttemptError(server string, err error) error {
	if err == nil {
		return nil
	}
	if se, ok := errors.AsType[*SSHError](err); ok {
		return se
	}
	return &attemptError{Endpoint{URL: server, Kind: KindSSH}, err}
}

// dialSSH hands the control connection and its tunnel to the active run.
func dialSSH(ctx context.Context, c *Config, sshBin string) (*link, error) {
	if c.SSH == nil {
		return nil, errors.New("no ssh tunnel configured")
	}
	cfg, err := NormalizeSSH(c.SSH.Server, c.SSH.Target, c.SSH.Always, c.Endpoints)
	if err != nil {
		return nil, err
	}
	return withSSHTunnel(c, *cfg, sshBin, true, func(t *sshTunnel, client *http.Client, base string, ordinal int) (*link, error) {
		actx, cancel := context.WithTimeout(ctx, dialTimeout)
		defer cancel()
		conn, err := controlSocket(actx, client, base, c.Token, KindSSH, ordinal)
		if err != nil {
			return nil, sshAttemptError(cfg.Server, err)
		}
		l := &link{conn: conn, ep: Endpoint{URL: cfg.Server, Kind: KindSSH}, baseURL: base,
			tunnel: t, token: c.Token}
		l.pins.set(c.FP, c.FPNext)
		client.CloseIdleConnections()
		l.streams = tunnelClientLive(c, t, &l.pins)
		return l, nil
	})
}

// TestSSH completes an HTTPS request over the tunnel using the supplied pairing's trust policy.
func TestSSH(ctx context.Context, sshCfg SSH, rawLink string, c *Config, sshBin string) (*SSH, error) {
	var eps []Endpoint
	var checkCfg *Config
	if strings.TrimSpace(rawLink) != "" {
		if _, parsed, err := parsePairLink(rawLink); err == nil {
			eps = parsed.Endpoints
			checkCfg = &parsed
		} else if defTarget, _, ok := PairSSHDefaults(rawLink); ok && sshCfg.Target == "" {
			sshCfg.Target = defTarget
		}
	}
	if checkCfg == nil && c != nil && (c.FP != "" || c.SystemTrust()) {
		checkCfg = c
		eps = c.Endpoints
	} else if len(eps) == 0 && c != nil {
		eps = c.Endpoints
	}
	norm, err := NormalizeSSH(sshCfg.Server, sshCfg.Target, sshCfg.Always, eps)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	return withSSHTunnel(checkCfg, *norm, sshBin, false, func(t *sshTunnel, client *http.Client, base string, _ int) (*SSH, error) {
		t.diagnosticDeadline, _ = ctx.Deadline()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+healthPath, nil)
		if err == nil {
			var resp *http.Response
			resp, err = client.Do(req)
			if err == nil {
				defer resp.Body.Close()
				_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
				return norm, nil
			}
		}
		if se, ok := errors.AsType[*SSHError](err); ok {
			return norm, se
		}
		if errors.Is(err, errPin) {
			return norm, errPin
		}
		if isCertError(err) {
			return norm, errors.New(describe(err))
		}
		return norm, norm.failure(SSHTargetUnreachable, err)
	})
}

// dialActive stops trying routes when the pinned hub refuses the credential.
func dialActive(ctx context.Context, c *Config, sshBin string, last string, memory *routeMemory) (*link, error) {
	l, err := dialRoutes(c, last, func(eps []Endpoint, p *url.URL) (*link, error) {
		return dialViaNetwork(ctx, c, eps, p, memory)
	}, func() (*link, error) { return dialEntry(ctx, c) }, func() (*link, error) { return dialSSH(ctx, c, sshBin) }, func(err error) bool {
		return ctx.Err() != nil || (c.FP != "" && errors.Is(err, errCredentialRefused)) || terminalControlClose(err) != nil
	})
	if closeErr := terminalControlClose(err); closeErr != nil {
		return nil, closeErr
	}
	return l, err
}

// Failed readiness checks happen after authentication and upgrade. Keep the active loop's
// planned redial and refusal handling even when another address failed differently.
func terminalControlClose(err error) error {
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		for _, failure := range joined.Unwrap() {
			if closeErr := terminalControlClose(failure); closeErr != nil {
				return closeErr
			}
		}
		return nil
	}
	switch websocket.CloseStatus(err) {
	case websocket.StatusGoingAway, CloseRevoked, CloseReplaced:
		return err
	default:
		return nil
	}
}

func dialRoutes[T any](c *Config, last string, via func([]Endpoint, *url.URL) (T, error), entry, ssh func() (T, error), stop func(error) bool) (T, error) {
	p, eps, perr := proxyRoute(c)
	return tryRoutes(routeOrder(c, p != nil || perr != nil, last), func(kind string) (T, error) {
		switch kind {
		case KindSSH:
			return ssh()
		case KindEntry:
			return entry()
		case KindProxy:
			if perr != nil {
				var zero T
				return zero, perr
			}
			return via(eps, p)
		default:
			return via(c.Endpoints, nil)
		}
	}, stop)
}

// routeOrder honors exclusive routes first, then the last successful route. The hub's entry hubs come after the
// computer's own proxy, which the last route never moves them ahead of, and before the SSH tunnel.
func routeOrder(c *Config, proxy bool, last string) []string {
	if c.SSH != nil && c.SSH.Always {
		return []string{KindSSH}
	}
	if c.ProxyAlways {
		return []string{KindProxy}
	}
	_, entries := entryRoute(c)
	fallbacks := func(order ...string) []string {
		if len(entries) > 0 {
			order = append(order, KindEntry)
		}
		if c.SSH != nil {
			order = append(order, KindSSH)
		}
		return order
	}
	if c.ProxyFirst && proxy {
		return fallbacks(KindProxy, "")
	}
	if c.SSH != nil && len(c.Endpoints) == 0 {
		return []string{KindSSH}
	}
	order := []string{""}
	if proxy {
		order = append(order, KindProxy)
	}
	order = fallbacks(order...)
	if last == KindEntry && proxy && c.Proxy != "" {
		return order // a proxy set on this computer stays ahead of the hub's entry hubs
	}
	if i := slices.Index(order, last); i > 0 {
		order = slices.Insert(slices.Delete(order, i, i+1), 0, last)
	}
	return order
}

// tryRoutes preserves failure order and stops on a definitive result.
func tryRoutes[T any](order []string, try func(kind string) (T, error), stop func(error) bool) (T, error) {
	var errs []error
	for _, kind := range order {
		v, err := try(kind)
		if err == nil {
			return v, nil
		}
		errs = append(errs, err)
		if stop(err) {
			break
		}
	}
	var zero T
	if len(errs) == 1 {
		return zero, errs[0]
	}
	return zero, errors.Join(errs...)
}

// localAddrs lists this computer's addresses (tests replace it).
var localAddrs = netaddr.List

// ListenCandidates prefers eligible physical interfaces and falls back to virtual ones.
func ListenCandidates(listen string) ([]string, error) {
	host, port, err := net.SplitHostPort(listen)
	if err != nil {
		return nil, err
	}
	if host != "" {
		if ip, err := netip.ParseAddr(host); err == nil && !ip.IsUnspecified() {
			return []string{net.JoinHostPort(ip.String(), port)}, nil
		}
	}
	only4 := host == netip.IPv4Unspecified().String()
	addrs, err := localAddrs()
	if err != nil {
		return nil, err
	}
	out := candidates(addrs, port, only4, false)
	if len(out) == 0 {
		out = candidates(addrs, port, only4, true)
	}
	return out, nil
}

// tunnelOrBridge: interfaces whose addresses another computer cannot use to reach this one (by their usual names).
func tunnelOrBridge(name string) bool {
	name = strings.ToLower(name)
	for _, prefix := range []string{"lo", "docker", "veth", "br-", "virbr", "bridge", "tun", "tap", "utun", "tailscale", "wg", "zt",
		"ipsec", "vmnet", "vboxnet", "awdl", "llw", "anpi", "gif", "stf"} {
		if strings.HasPrefix(name, prefix) {
			return true
		}
	}
	return false
}

func candidates(addrs []netaddr.Addr, port string, only4, virtual bool) []string {
	var eps []Endpoint
	for _, a := range addrs {
		ip := a.IP.Unmap().WithZone("")
		if (a.Virtual && (!virtual || tunnelOrBridge(a.Interface))) || a.InterfaceFlags&net.FlagUp == 0 ||
			a.InterfaceFlags&net.FlagLoopback != 0 || (only4 && !ip.Is4()) {
			continue
		}
		var kind string
		switch netaddr.Classify(ip) {
		case netaddr.PrivateIPv4, netaddr.ULA:
			kind = "lan"
		case netaddr.GlobalIPv6:
			if a.FlagsKnown && !netaddr.Stable(a) { // temporary, deprecated, tentative: gone soon
				continue
			}
			kind = "ipv6"
		case netaddr.PublicIPv4:
			kind = "ipv4"
		default:
			continue
		}
		eps = append(eps, Endpoint{URL: net.JoinHostPort(ip.String(), port), Kind: kind})
	}
	var out []string
	for _, e := range Ranked(eps) {
		out = append(out, e.URL)
	}
	return out
}
