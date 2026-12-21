package link

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/nwverse/persona/server/internal/i18n"
	appidentity "github.com/nwverse/persona/server/internal/identity"
)

// Endpoint identifies a direct or reverse-proxied hub URL and its route kind.
type Endpoint struct {
	URL    string `json:"url"`
	Kind   string `json:"kind"`             // lan | ipv6 | name | ipv4
	Manual bool   `json:"manual,omitempty"` // Manual: added on this computer (persona-link address add); kept when the hub sends its own list
}

// Config is the private link.json. It retains both active credentials and passive pairing across mode switches.
type Config struct {
	Hub     string `json:"hub"`     // the hub's id
	Machine string `json:"machine"` // this computer in the hub's hub.json
	// HubName is what the hub calls itself, as it last said (endpoints); empty until a hub that says it.
	HubName     string     `json:"hub_name,omitempty"`
	MachineName string     `json:"machine_name,omitempty"` // the last display name received from the hub
	FP          string     `json:"fp"`                     // pins the hub's TLS SubjectPublicKeyInfo by its base64url SHA-256 digest
	FPNext      string     `json:"fp_next,omitempty"`      // staged next SPKI pin during zero-downtime TLS rotation
	Trust       string     `json:"trust,omitempty"`        // TrustSystem enables CA and hostname verification only when FP is empty
	Token       string     `json:"token"`
	Endpoints   []Endpoint `json:"endpoints"`
	SSH         *SSH       `json:"ssh,omitempty"`          // the optional SSH tunnel for active mode (docs/operations/link.md "SSH tunnel")
	Proxy       string     `json:"proxy,omitempty"`        // an outbound HTTP(S) CONNECT proxy; "off" disables environment proxies
	ProxyAlways bool       `json:"proxy_always,omitempty"` // SSH.Always takes precedence over ProxyAlways
	ProxyFirst  bool       `json:"proxy_first,omitempty"`
	// Via: the entry hubs the hub named (its pairing link, then its endpoints updates), through which Link reaches it
	// when it does not answer directly (entry.go). An outbound proxy set here comes first.
	Via     []Entry  `json:"via,omitempty"`
	Mode    string   `json:"mode,omitempty"` // ModeActive (also when empty: files from before passive mode) or ModePassive
	Passive *Passive `json:"passive,omitempty"`
}

// The two modes (docs/operations/link.md "Passive mode").
const (
	ModeActive  = "active"  // persona-link dials the hub's /api/v1/link
	ModePassive = "passive" // the hub dials the TLS port persona-link listens on
)

// TrustSystem: the hub is checked with the system's CAs and its host name, not a pin (Config.Trust).
const TrustSystem = "system"

// SystemTrust: c checks the hub with the system's CAs (no pin).
func (c *Config) SystemTrust() bool { return c != nil && c.FP == "" && c.Trust == TrustSystem }

// CurrentMode is the mode c is in.
func (c *Config) CurrentMode() string {
	if c != nil && c.Mode == ModePassive {
		return ModePassive
	}
	return ModeActive
}

// ErrUnpaired also matches os.ErrNotExist when only a passive pairing is present.
var ErrUnpaired = fmt.Errorf("not paired for this mode: %w", os.ErrNotExist)

// DefaultPath is where the credential lives.
func DefaultPath() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(appidentity.DataDir(home), "link.json")
}

// AttachSocket is the resident node's socket (internal/node/attach.go), the one place streams go.
func AttachSocket() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(appidentity.SocketDir(home), "node-attach.sock")
}

// Load reads an active credential and reports ErrUnpaired for a passive-only configuration.
func Load(path string) (*Config, error) {
	c, err := Read(path)
	if err != nil {
		return nil, err
	}
	if c.Token == "" && c.FP == "" && c.Machine == "" {
		return nil, ErrUnpaired
	}
	if c.Token == "" || (c.FP == "" && c.Trust != TrustSystem) || c.Machine == "" {
		return nil, NewTextError("link-errors.config_incomplete", nil, i18n.Args{"path": path})
	}
	return c, nil
}

// Read loads either mode and preserves file errors, including os.ErrNotExist.
func Read(path string) (*Config, error) {
	return readConfig(path, func(err error) error {
		return NewTextError("link-errors.config_read", err, i18n.Args{"path": i18n.Verbatim(path)})
	})
}

func readConfig(path string, decodeError func(error) error) (*Config, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var c Config
	if err := json.Unmarshal(b, &c); err != nil {
		return nil, decodeError(err)
	}
	return &c, nil
}

// Update serializes config edits across the running Link and its CLI.
func Update(path string, change func(*Config) error) error {
	if filepath.Dir(path) == appidentity.HomeDir() {
		home, err := os.UserHomeDir()
		if err != nil {
			return err
		}
		if _, err := appidentity.PrepareHome(home); err != nil {
			return err
		}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	lock, err := LockFileHandle(path+".lock", true)
	if err != nil {
		return err
	}
	defer lock.Close()
	c, err := readConfig(path, func(err error) error { return fmt.Errorf("%s: %w", path, err) })
	if errors.Is(err, os.ErrNotExist) {
		c = &Config{}
	} else if err != nil {
		return err
	}
	if err := change(c); err != nil {
		return err
	}
	return writeIndented(path, c)
}

// The files beside link.json belong to this Link installation.

// RouteHintPath is the disposable active route cache beside link.json.
func RouteHintPath(path string) string {
	return strings.TrimSuffix(path, ".json") + ".route.json"
}

func readRouteHint(path string) routeHint {
	b, err := os.ReadFile(RouteHintPath(path))
	if err != nil {
		return routeHint{}
	}
	var hint routeHint
	if json.Unmarshal(b, &hint) != nil || !isFallbackKind(hint.Kind) || hint.Pairing == "" || hint.Network == "" {
		removeRouteHint(path)
		return routeHint{}
	}
	return hint
}

func writeRouteHint(path string, hint routeHint) error {
	b, err := json.Marshal(hint)
	if err != nil {
		return err
	}
	return publishPrivate(RouteHintPath(path), append(b, '\n'), true, false)
}

func removeRouteHint(path string) {
	_ = os.Remove(RouteHintPath(path))
}

// ErrRunning: another persona-link holds the run lock of this link.json.
var ErrRunning = NewTextError("link-errors.running", nil)

// LockRun grants exclusive ownership of this Link until release or process exit.
func LockRun(path string) (release func(), err error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	f, err := LockFileHandle(path+".run", false)
	if errors.Is(err, ErrLocked) {
		return nil, ErrRunning
	}
	if err != nil {
		return nil, err
	}
	if runtime.GOOS == "windows" {
		// A status reader can observe the mandatory byte lock with a read.
		if _, err := f.WriteAt([]byte{1}, 0); err != nil {
			f.Close()
			return nil, err
		}
	}
	return func() { f.Close() }, nil
}

// ErrLocked: another process holds the lock LockFile was asked for.
var ErrLocked = errors.New("locked")

// LockFile holds an exclusive lock until release and returns ErrLocked when a nonblocking attempt loses.
func LockFile(path string, wait bool) (release func(), err error) {
	f, err := LockFileHandle(path, wait)
	if err != nil {
		return nil, err
	}
	return func() { f.Close() }, nil
}

// LockFileHandle holds the lock until the caller closes f. A duplicated descriptor retains the same lock during exec.
func LockFileHandle(path string, wait bool) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := lockFile(f, wait); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

func stagePrefix(path string) string {
	base := filepath.Base(path)
	// Leave room for CreateTemp's ten decimal digits even at NAME_MAX.
	// Long custom names still stage under the guarded Link credential prefix.
	if len(base)+len(".tmp.link-")+10 > 255 {
		return "link.json.tmp.long-" + sha256Hex([]byte(base)) + "-"
	}
	return base + ".tmp.link-"
}

// Purge removes this installation's files after all earlier config edits finish.
// Keep both lock files: a waiter may already have opened the same inode.
func Purge(path string, files ...string) ([]string, error) {
	run, err := LockRun(path)
	if err != nil {
		return nil, err
	}
	defer run()
	writer, err := LockFile(path+".lock", true)
	if err != nil {
		return nil, err
	}
	defer writer()

	dir := filepath.Dir(path)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var prefixes []string
	for _, target := range []string{path, StatusPath(path), RouteHintPath(path), RenamePath(path)} {
		files = append(files, target, target+".tmp")
		prefixes = append(prefixes, stagePrefix(target))
	}
	for _, entry := range entries {
		if !entry.Type().IsRegular() {
			continue
		}
		for _, prefix := range prefixes {
			suffix, ok := strings.CutPrefix(entry.Name(), prefix)
			if !ok {
				continue
			}
			if n, err := strconv.ParseUint(suffix, 10, 32); err == nil && strconv.FormatUint(n, 10) == suffix {
				files = append(files, filepath.Join(dir, entry.Name()))
			}
			break
		}
	}
	var removed []string
	var errs []error
	for _, name := range files {
		if err := os.Remove(name); err == nil {
			removed = append(removed, name)
		} else if !errors.Is(err, os.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	tls := TLSDir(path)
	if _, err := os.Lstat(tls); !errors.Is(err, os.ErrNotExist) {
		if err == nil {
			err = os.RemoveAll(tls)
		}
		if err != nil {
			errs = append(errs, err)
		} else {
			removed = append(removed, tls)
		}
	}
	return removed, errors.Join(errs...)
}

// Running observes the daemon's lock without competing with a starting daemon.
func Running(path string) bool {
	f, err := os.Open(path + ".run")
	if err != nil {
		return false
	}
	defer f.Close()
	return runLockHeld(f)
}

func writeIndented(path string, value any) error {
	b, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	return publishPrivate(path, append(b, '\n'), true, false)
}

// Unix uses signals for these actions. Windows uses named events.
const (
	PokeCheck  = "recheck"   // the network changed: look at the link now
	PokeRedial = "reconnect" // drop the link and dial again
)

// PokeEventName scopes the Windows event to this configuration and logon session.
func PokeEventName(path, kind string) string {
	abs, err := filepath.Abs(path)
	if err != nil {
		abs = path
	}
	sum := sha256.Sum256([]byte(strings.ToLower(filepath.Clean(abs))))
	return `Local\PersonaLink.` + hex.EncodeToString(sum[:8]) + "." + kind
}

type routeBinding struct {
	Pairing string `json:"pairing"`
	Network string `json:"network"`
}

type routeHint struct {
	Kind string `json:"kind"`
	routeBinding
}

func pairingFingerprint(c *Config) string {
	proxy, noProxy := proxySettings(c)
	// Hash both configured and effective proxies. Omitting a false ProxyAlways preserves old cache keys.
	return routeFingerprint(struct {
		Hub, Machine, Token, FP, Trust, ConfigProxy, Proxy, NoProxy string
		SSH                                                         *SSH
		ProxyAlways                                                 bool `json:",omitempty"`
		ProxyFirst                                                  bool `json:",omitempty"`
	}{
		Hub: c.Hub, Machine: c.Machine, Token: c.Token, FP: c.FP, Trust: c.Trust,
		ConfigProxy: c.Proxy, Proxy: proxy, NoProxy: noProxy, SSH: c.SSH, ProxyAlways: c.ProxyAlways,
		ProxyFirst: c.ProxyFirst,
	})
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func routeFingerprint(value any) string {
	data, _ := json.Marshal(value) // only strings and bools, SSH's included
	return sha256Hex(data)
}

func routeNetwork(addrs []net.Addr, err error) string {
	if err != nil {
		return ""
	}
	ips := make([]string, 0, len(addrs))
	for _, a := range addrs {
		ip := interfaceIP(a)
		if !ip.IsGlobalUnicast() {
			continue
		}
		if ip.Is6() {
			// Temporary IPv6 addresses rotate their interface ID without changing the network prefix.
			ips = append(ips, netip.PrefixFrom(ip, 64).Masked().String())
		} else {
			ips = append(ips, ip.String())
		}
	}
	if len(ips) == 0 {
		return ""
	}
	slices.Sort(ips)
	// IP and prefix strings need no JSON escaping. Retain the original compact array spelling.
	ips = slices.Compact(ips)
	size := 1 + 3*len(ips)
	for _, ip := range ips {
		size += len(ip)
	}
	wire := make([]byte, 1, size)
	wire[0] = '['
	for _, ip := range ips {
		wire = append(wire, '"')
		wire = append(wire, ip...)
		wire = append(wire, '"', ',')
	}
	wire[len(wire)-1] = ']'
	return sha256Hex(wire)
}

func interfaceIP(a net.Addr) netip.Addr {
	if ipnet, ok := a.(*net.IPNet); ok {
		// InterfaceAddrs supplies IPNet values with CIDR masks.
		if ipnet == nil {
			return netip.Addr{}
		}
		ip, _ := netip.AddrFromSlice(ipnet.IP)
		ip = ip.Unmap()
		mask := ipnet.Mask
		if ip.Is4() && len(mask) == net.IPv6len {
			mask = mask[12:]
		}
		if _, bits := mask.Size(); bits == ip.BitLen() {
			return ip
		}
		return netip.Addr{}
	}
	if a == nil {
		return netip.Addr{}
	}
	p, _ := netip.ParsePrefix(a.String())
	return p.Addr().Unmap().WithZone("")
}

func isFallbackKind(kind string) bool {
	return kind == KindProxy || kind == KindSSH || kind == KindEntry
}

// Only the joined network watcher can invalidate the active loop's route hint while serving.
type routeMemory struct {
	path      string
	addresses func() ([]net.Addr, error)
	network   func() string // the interface-aware key used by the in-memory direct cache
	loaded    bool
	hint      routeHint
	binding   routeBinding // the pairing and network at the start of this dial
	direct    directRouteMemory
}

func (m *routeMemory) directNetwork() string {
	if m.network != nil {
		return m.network()
	}
	return ""
}

func (m *routeMemory) beforeDial(c *Config) string {
	if !m.loaded {
		m.hint = readRouteHint(m.path)
		m.loaded = true
	}
	binding := routeBinding{Pairing: pairingFingerprint(c), Network: routeNetwork(m.addresses())}
	if binding.Pairing != m.binding.Pairing {
		m.direct = directRouteMemory{}
	}
	m.binding = binding
	if m.binding.Pairing != m.hint.Pairing {
		m.clear()
	}
	m.invalidateNetwork(m.binding.Network)
	if m.binding.Network == "" && m.hint.Network != "" {
		return "" // use default order until the saved network can be checked
	}
	return m.hint.Kind
}

func (m *routeMemory) connected(kind string) {
	if !isFallbackKind(kind) {
		m.clear()
		return
	}
	network := routeNetwork(m.addresses())
	m.invalidateNetwork(network)
	if network != m.binding.Network || (network == "" && m.hint.Network != "") {
		return // the dial's network is unconfirmed; do not replace a saved hint
	}
	hint := routeHint{Kind: kind, routeBinding: m.binding}
	if hint == m.hint {
		return
	}
	m.hint = hint
	if hint.Network == "" {
		return // within this run only when there is no usable address to match at startup
	}
	// Pairing and route edits use this same lock. Cache updates may be skipped when an edit is in flight.
	release, err := LockFile(m.path+".lock", false)
	if err != nil {
		return
	}
	defer release()
	c, err := Load(m.path)
	if err != nil || c.CurrentMode() != ModeActive || pairingFingerprint(c) != hint.Pairing {
		m.clear()
		return
	}
	_ = writeRouteHint(m.path, hint)
}

func (m *routeMemory) invalidateNetwork(network string) {
	if network != "" && network != m.hint.Network {
		m.clear()
	}
}

func (m *routeMemory) clear() {
	if m.hint.Kind != "" {
		removeRouteHint(m.path)
		m.hint = routeHint{}
	}
}

// AddAddress adds a candidate typed on this computer (a domain name, say); RemoveAddress takes one out again.
func AddAddress(path, raw string) (Endpoint, error) {
	var added Endpoint
	err := Update(path, func(c *Config) error {
		if c.Token == "" {
			return NewTextError("link-errors.not_paired", nil)
		}
		e, err := normalize(raw, c.Endpoints)
		if err != nil {
			return err
		}
		added = e
		c.Endpoints = append([]Endpoint{e}, withoutEndpoint(c.Endpoints, e.URL)...)
		return nil
	})
	return added, err
}

func RemoveAddress(path, raw string) error {
	return Update(path, func(c *Config) error {
		e, err := normalize(raw, c.Endpoints)
		if err != nil {
			return err
		}
		c.Endpoints = withoutEndpoint(c.Endpoints, e.URL)
		return nil
	})
}

func withoutEndpoint(eps []Endpoint, u string) []Endpoint {
	return slices.DeleteFunc(eps, func(e Endpoint) bool { return e.URL == u })
}

// ParseProxy accepts an HTTP(S) CONNECT proxy or a bare authority and redacts parse failures.
func ParseProxy(raw string) (*url.URL, error) {
	raw = strings.TrimSpace(raw)
	u, err := url.Parse(raw)
	if err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host == "" {
		// "https:user:pass@proxy" (no //): read as http://, its credentials would go out in plain text.
		return nil, errProxyInvalid
	}
	if err != nil || u.Scheme == "" || u.Host == "" {
		if v, e := url.Parse("http://" + raw); e == nil {
			u, err = v, nil
		}
	}
	if err != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") ||
		(u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" || (u.Port() != "" && !validPort(u.Port())) {
		return nil, errProxyInvalid
	}
	u.Path = ""
	return u, nil
}

// RedactedProxy strips credentials before displaying the configured proxy.
func RedactedProxy(raw string) string {
	if raw == "" || raw == ProxyOff {
		return raw
	}
	u, err := ParseProxy(raw)
	if err != nil {
		return ""
	}
	u.User = nil
	return u.String()
}

// SetProxy saves the URL and clears proxy-only mode when switching off or to environment settings.
func SetProxy(path, raw string) error {
	raw = strings.TrimSpace(raw)
	if raw != ProxyOff && raw != "" {
		u, err := ParseProxy(raw)
		if err != nil {
			return err
		}
		raw = u.String()
	}
	return Update(path, func(c *Config) error {
		c.Proxy = raw
		if raw == ProxyOff || raw == "" {
			c.ProxyAlways = false
			c.ProxyFirst = false
		}
		return nil
	})
}

// SetProxyAlways requires an explicit proxy and excludes SSH-only mode.
func SetProxyAlways(path string, on bool) error {
	return Update(path, func(c *Config) error {
		if on {
			if c.Proxy == "" || c.Proxy == ProxyOff {
				return ErrProxyAlwaysNeedsURL
			}
			if c.SSH != nil && c.SSH.Always {
				return ErrProxyAlwaysSSHAlways
			}
			c.ProxyFirst = false
		}
		c.ProxyAlways = on
		return nil
	})
}

func SetProxyFirst(path string, on bool) error {
	return Update(path, func(c *Config) error {
		if on {
			if c.Proxy == "" || c.Proxy == ProxyOff {
				return ErrProxyFirstNeedsURL
			}
			if _, err := ParseProxy(c.Proxy); err != nil {
				return err
			}
			if c.SSH != nil && c.SSH.Always {
				return ErrProxyFirstSSHAlways
			}
			c.ProxyAlways = false
		}
		c.ProxyFirst = on
		return nil
	})
}

// parseSSHServer splits [user@]host[:port] or a ~/.ssh/config alias into the destination and optional port for ssh.
func parseSSHServer(raw string) (dest, port, canonical string, err error) {
	s := strings.TrimSpace(raw)
	if s == "" || strings.HasPrefix(s, "-") || strings.ContainsFunc(s, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) {
		return "", "", "", &SSHError{Code: SSHInvalid, Server: raw}
	}
	if strings.HasPrefix(strings.ToLower(s), "ssh://") {
		u, uerr := url.Parse(s)
		if uerr != nil || u.Hostname() == "" || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
			return "", "", "", &SSHError{Code: SSHInvalid, Server: raw}
		}
		host, user, port := u.Hostname(), u.User.Username(), u.Port()
		_, hasPass := u.User.Password()
		if hasPass || (port != "" && !validPort(port)) || strings.HasPrefix(host, "-") || strings.HasPrefix(user, "-") {
			return "", "", "", &SSHError{Code: SSHInvalid, Server: raw}
		}
		return formatSSHDest(user, host, port)
	}
	user, hp := "", s
	if at := strings.LastIndexByte(s, '@'); at >= 0 {
		user, hp = s[:at], s[at+1:]
		if user == "" || strings.HasPrefix(user, "-") {
			return "", "", "", &SSHError{Code: SSHInvalid, Server: raw}
		}
	}
	if hp == "" || strings.ContainsAny(hp, "/?#@") {
		return "", "", "", &SSHError{Code: SSHInvalid, Server: raw}
	}
	var host string
	if ip, iperr := netip.ParseAddr(strings.Trim(hp, "[]")); iperr == nil {
		host = ip.String() // a bare IPv6 address (user@2001:db8::1) as well as a bracketed one
	} else if h, p, serr := net.SplitHostPort(hp); serr == nil {
		if h == "" || !validPort(p) {
			return "", "", "", &SSHError{Code: SSHInvalid, Server: raw}
		}
		host, port = h, p
	} else {
		if strings.ContainsAny(hp, "[]:") {
			return "", "", "", &SSHError{Code: SSHInvalid, Server: raw}
		}
		host = hp
	}
	if host == "" || strings.HasPrefix(host, "-") {
		return "", "", "", &SSHError{Code: SSHInvalid, Server: raw}
	}
	return formatSSHDest(user, host, port)
}

func formatSSHDest(user, host, port string) (dest, outPort, canonical string, err error) {
	prefix := ""
	if user != "" {
		prefix = user + "@"
	}
	canonical = host
	if port != "" {
		canonical = net.JoinHostPort(host, port)
	} else if strings.Contains(host, ":") {
		canonical = "[" + host + "]"
	}
	return prefix + host, port, prefix + canonical, nil
}

func validPort(p string) bool {
	n, err := strconv.Atoi(p)
	return err == nil && n >= 1 && n <= 65535
}

// DefaultSSHTarget returns 127.0.0.1:<TLS port> from the first https endpoint in eps, or "" when eps has none.
func DefaultSSHTarget(eps []Endpoint) string {
	for _, e := range eps {
		u, err := url.Parse(e.URL)
		if err != nil || u.Scheme != "https" || u.Hostname() == "" {
			continue
		}
		port := cmp.Or(u.Port(), "443")
		if validPort(port) {
			return net.JoinHostPort("127.0.0.1", port)
		}
	}
	return ""
}

// AllLoopback reports whether every candidate in a nonempty list points to loopback.
func AllLoopback(eps []Endpoint) bool {
	return len(eps) != 0 && !slices.ContainsFunc(eps, func(e Endpoint) bool { return !isLoopbackURL(e.URL) })
}

func isLoopbackURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	host := strings.TrimSuffix(u.Hostname(), ".")
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip, err := netip.ParseAddr(host)
	return err == nil && ip.Unmap().IsLoopback()
}

// PairSSHDefaults derives the target and loopback-only policy from an unredeemed pairing link.
func PairSSHDefaults(raw string) (target string, always bool, ok bool) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || !pairScheme(strings.ToLower(u.Scheme)) || (strings.ToLower(u.Host) != "link" && strings.ToLower(u.Host) != "pair") {
		return "", false, false
	}
	q := u.Query()
	var eps []Endpoint
	if q.Get("fp") != "" {
		port := q.Get("tls")
		if validPort(port) {
			host := "127.0.0.1"
			if base, berr := url.Parse(q.Get("url")); berr == nil && base.Hostname() != "" {
				host = base.Hostname()
			}
			eps = append(eps, pairingEndpoint(host, port))
		}
	} else if e, perr := urlEndpoint(strings.TrimSpace(q.Get("url")), true); perr == nil {
		eps = append(eps, e)
	}
	eps = appendAlternates(eps, q)
	target = DefaultSSHTarget(eps)
	if target == "" {
		return "", false, false
	}
	return target, AllLoopback(eps), true
}

// parseSSHTarget validates and normalizes target (defaulting from eps when blank).
func parseSSHTarget(raw string, eps []Endpoint) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		s = DefaultSSHTarget(eps)
	}
	s = cmp.Or(s, "127.0.0.1:"+DefaultTargetPort)
	if strings.Contains(s, "://") {
		u, err := url.Parse(s)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
			return "", &SSHError{Code: SSHInvalid, Target: raw}
		}
		port := u.Port()
		if port == "" && u.Scheme == "https" {
			port = "443"
		}
		if port == "" {
			return "", &SSHError{Code: SSHInvalid, Target: raw}
		}
		s = net.JoinHostPort(u.Hostname(), port)
	}
	if strings.ContainsFunc(s, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) {
		return "", &SSHError{Code: SSHInvalid, Target: raw}
	}
	var host, port string
	if h, p, err := net.SplitHostPort(s); err == nil {
		if h == "" {
			h = "127.0.0.1"
		}
		host, port = strings.Trim(h, "[]"), p
	} else if !strings.ContainsAny(s, "[]:") {
		// Host without port: fill the TLS port from eps when known.
		if def := DefaultSSHTarget(eps); def != "" {
			_, p, _ := net.SplitHostPort(def)
			host, port = s, p
		}
	}
	if host == "" || strings.HasPrefix(host, "-") || !validPort(port) {
		return "", &SSHError{Code: SSHInvalid, Target: raw}
	}
	return net.JoinHostPort(host, port), nil
}

// NormalizeSSH validates server and target (filling target from eps when blank) and returns the normalized SSH config.
func NormalizeSSH(server, target string, always bool, eps []Endpoint) (*SSH, error) {
	_, _, canonServer, err := parseSSHServer(server)
	if err != nil {
		return nil, err
	}
	canonTarget, err := parseSSHTarget(target, eps)
	if err != nil {
		var se *SSHError
		if errors.As(err, &se) {
			se.Server = canonServer
		}
		return nil, err
	}
	return &SSH{Server: canonServer, Target: canonTarget, Always: always}, nil
}

func (c *Config) setSSH(ssh *SSH) error {
	if ssh == nil {
		c.SSH = nil
		return nil
	}
	norm, err := NormalizeSSH(ssh.Server, ssh.Target, ssh.Always, c.Endpoints)
	if err != nil {
		return err
	}
	if norm.Always && c.ProxyAlways {
		return ErrSSHAlwaysProxyAlways
	}
	if norm.Always && c.ProxyFirst {
		return ErrProxyFirstSSHAlways
	}
	c.SSH = norm
	return nil
}

// SetSSH normalizes or removes the saved tunnel and enforces exclusive route settings.
func SetSSH(path string, ssh *SSH) (*SSH, error) {
	var saved *SSH
	err := Update(path, func(c *Config) error {
		if err := c.setSSH(ssh); err != nil {
			return err
		}
		saved = c.SSH
		return nil
	})
	return saved, err
}
