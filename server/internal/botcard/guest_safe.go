package botcard

import (
	"net"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"unicode"

	"golang.org/x/net/idna"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/lazyre"
)

// GuestSafeText is text as it may be shown to people who are not the owner: local paths and links into the owner's
// hub are replaced, Lark's mention tags (<at user_id="all">) are taken out so a guest cannot make the bot ping the
// group, control characters dropped. Idempotent.
func GuestSafeText(text string, privateHosts []string) string {
	if text == "" {
		return ""
	}
	// Drop control characters first so they cannot split <at> tags, local paths, or private URLs and reconstruct
	// them on exit.
	text = strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return r
		}
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, text)
	// Strip <at> tags to a fixed point so nested tags cannot re-form a live mention tag.
	for {
		next := guestAt.ReplaceAllString(text, "")
		if next == text {
			break
		}
		text = next
	}
	// Links first, each kept whole or replaced whole: a path inside a public link is part of that link.
	var b strings.Builder
	last := 0
	for _, m := range guestURL.FindAllStringIndex(text, -1) {
		b.WriteString(guestPath.ReplaceAllString(text[last:m[0]], "[path]"))
		raw := text[m[0]:m[1]]
		core := strings.TrimRight(raw, ".,;:!?")
		suffix := raw[len(core):]
		if core != "" && guestURLPrivate(core, privateHosts) {
			b.WriteString("[link]")
			b.WriteString(suffix)
		} else {
			b.WriteString(raw)
		}
		last = m[1]
	}
	b.WriteString(guestPath.ReplaceAllString(text[last:], "[path]"))
	return b.String()
}

// GuestSafeToolName is a tool's name as a guest may see it: lower-case letters, digits and "_", at most 40.
func GuestSafeToolName(name string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(name) {
		if b.Len() >= 40 {
			break
		}
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '_':
			b.WriteRune(r)
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			continue // anything else is dropped, never shown
		default:
			continue
		}
	}
	out := b.String()
	if out == "" {
		return "tool"
	}
	return out
}

// i18n-ignore: the full-width brackets and punctuation of CJK prose that end a path or URL; matched in messages, never shown.
const guestCJKDelim = `（）【】，。；：、！？「」『』《》`

// guestPath matches an absolute path under a home or temp root case-insensitively, up to the next whitespace,
// closing bracket, quote, backtick, or CJK punctuation.
var guestPath = lazyre.New(`(?i)(?:~[/\\]|(?:[A-Za-z]:)?(?:\\|/)+(?:Users|home|root|private|var[/\\]+folders|tmp|opt|etc|Volumes)[/\\])[^\s"'\])>` + "`" + guestCJKDelim + `]*`)

// guestAt matches a Lark mention tag, opening or closing.
var guestAt = lazyre.New(`(?i)<\s*/?\s*at\b[^>]*>`)

// guestURL matches a URL with a scheme (including bracketed IPv6 hosts) and stops at prose delimiters.
// Its host is checked afterwards: only the owner's own are replaced.
var guestURL = lazyre.New(`[A-Za-z][A-Za-z0-9+.-]*://(?:(?:[^\s"'<>()\[\]` + "`" + `/?#]*@)?\[[^\]\s"'<>]+\])?[^\s"'\[\])><` + "`" + guestCJKDelim + `]*`)

// guestURLPrivate says whether the URL is one a guest must not see: the owner's hub, a machine on the local network,
// or the app's own deep link.
func guestURLPrivate(raw string, privateHosts []string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		// Fall back to scheme://authority so malformed paths (for example unescaped '%') cannot bypass host checks;
		// fail closed if the authority itself cannot be parsed.
		scheme, rest, ok := strings.Cut(raw, "://")
		if !ok || scheme == "" {
			return true
		}
		if isPrivateScheme(scheme) {
			return true
		}
		auth := rest
		if i := strings.IndexAny(auth, "/?#"); i >= 0 {
			auth = auth[:i]
		}
		u, err = url.Parse(scheme + "://" + auth)
		if err != nil {
			return true
		}
	}
	if u.Host == "" && u.Scheme == "" {
		return false
	}
	if isPrivateScheme(u.Scheme) {
		return true
	}
	host := normalizeHost(u.Hostname())
	if host == "" {
		return true // file:///Users/…: a link to no host is a link into a machine
	}
	for _, h := range privateHosts {
		if ph := hostOnly(h); ph != "" && strings.EqualFold(host, ph) {
			return true
		}
	}
	if host == "localhost" || strings.HasSuffix(host, ".localhost") ||
		strings.HasSuffix(host, ".local") || strings.HasSuffix(host, ".ts.net") {
		return true
	}
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return false
	}
	addr = addr.WithZone("").Unmap()
	return addr.IsLoopback() || addr.IsPrivate() || addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast() ||
		addr.IsUnspecified() || guestCGNAT.Contains(addr)
}

// guestCGNAT is the shared address space (100.64/10) mesh VPNs hand out to machines.
var guestCGNAT = netip.PrefixFrom(netip.AddrFrom4([4]byte{100, 64, 0, 0}), 10)

func isPrivateScheme(scheme string) bool {
	s := strings.ToLower(scheme)
	return s == "file" || compat.IsAppScheme(s)
}

func normalizeHost(h string) string {
	h = strings.TrimSpace(h)
	if h == "" {
		return ""
	}
	if addr, err := netip.ParseAddr(h); err == nil {
		return addr.WithZone("").Unmap().String()
	}
	if !isASCII(h) {
		ascii, err := idna.Lookup.ToASCII(h)
		if err != nil {
			return ""
		}
		h = ascii
	}
	h = strings.TrimRight(strings.ToLower(h), ".")
	if h == "" {
		return ""
	}
	if addr, err := netip.ParseAddr(h); err == nil {
		return addr.WithZone("").Unmap().String()
	}
	if addr, ok := parseLooseIPv4(h); ok {
		return addr.String()
	}
	return h
}

func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

// parseLooseIPv4 parses WHATWG URL / inet_aton non-canonical IPv4 host literals:
// 1 to 4 dot-separated parts in decimal, octal (leading 0), or hexadecimal (0x).
func parseLooseIPv4(h string) (netip.Addr, bool) {
	parts := strings.Split(h, ".")
	if len(parts) == 0 || len(parts) > 4 {
		return netip.Addr{}, false
	}
	var nums [4]uint64
	for i, p := range parts {
		if p == "" {
			return netip.Addr{}, false
		}
		var (
			v   uint64
			err error
		)
		switch {
		case strings.HasPrefix(p, "0x"):
			if len(p) == 2 {
				v = 0
			} else {
				v, err = strconv.ParseUint(p[2:], 16, 64)
			}
		case len(p) > 1 && p[0] == '0':
			v, err = strconv.ParseUint(p[1:], 8, 64)
		default:
			v, err = strconv.ParseUint(p, 10, 64)
		}
		if err != nil {
			return netip.Addr{}, false
		}
		nums[i] = v
	}
	last := len(parts) - 1
	for i := 0; i < last; i++ {
		if nums[i] > 255 {
			return netip.Addr{}, false
		}
	}
	if nums[last] >= uint64(1)<<(8*(4-last)) {
		return netip.Addr{}, false
	}
	var ip uint32
	for i := 0; i < last; i++ {
		ip |= uint32(nums[i]) << (24 - 8*i)
	}
	ip |= uint32(nums[last])
	return netip.AddrFrom4([4]byte{byte(ip >> 24), byte(ip >> 16), byte(ip >> 8), byte(ip)}), true
}

// hostOnly is a host with its port taken off, as the hub's public URL may carry one.
func hostOnly(h string) string {
	h = strings.TrimSpace(h)
	if h == "" {
		return ""
	}
	if strings.Contains(h, "://") {
		if u, err := url.Parse(h); err == nil && u.Hostname() != "" {
			return normalizeHost(u.Hostname())
		}
	}
	if host, _, err := net.SplitHostPort(h); err == nil {
		return normalizeHost(host)
	}
	if strings.HasPrefix(h, "[") && strings.HasSuffix(h, "]") {
		return normalizeHost(h[1 : len(h)-1])
	}
	if i := strings.IndexAny(h, "/?#"); i >= 0 {
		h = h[:i]
		if host, _, err := net.SplitHostPort(h); err == nil {
			return normalizeHost(host)
		}
		if strings.HasPrefix(h, "[") && strings.HasSuffix(h, "]") {
			return normalizeHost(h[1 : len(h)-1])
		}
	}
	return normalizeHost(h)
}
