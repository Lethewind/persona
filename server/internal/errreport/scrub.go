// Package errreport is the generic error and crash reporting of Persona (docs/extensions/extensions.md "Error reports"): the
// reports of the hub, the manager and the apps are trimmed, scrubbed, fingerprinted, deduplicated and rate limited
// here before an extension with an error_reports contribution is given them. Nothing here knows where they go.
package errreport

import (
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/lazyre"
)

// Limits of one report (longer is cut, more is dropped), as the schema says (ErrorReport).
const (
	MessageMost    = 1024
	ValueMost      = 1024
	NameMost       = 256
	ExceptionsMost = 5
	FramesMost     = 64
	ImagesMost     = 128
	ArchMost       = 16
	CrumbsMost     = 30
	CrumbMost      = 200
	TagsMost       = 16
	TagValueMost   = 64
	FieldMost      = 64
)

// Redacted stands in for what scrubbing took out.
const Redacted = "<redacted>"

// Scrubber takes out of a report what must never leave: user content, secrets, user names in paths, machine names,
// addresses. Names are the machine names and host names to hide (the hub's own, the user's computers).
type Scrubber struct {
	names []string
}

// genericNames are device names that name only the kind of device: what iOS and iPadOS tell an app its device is
// called ("iPhone", "iPad"), so the name an app's token carries. They tell no one apart, and hiding them would take
// the word out of every report.
var genericNames = []string{"iphone", "ipad"}

// NewScrubber hides these machine names and host names (case-insensitive; short ones are left: "a" is no name, and
// so are the generic device names, genericNames).
func NewScrubber(names ...string) *Scrubber {
	s := &Scrubber{}
	for _, n := range names {
		n = strings.TrimSpace(n)
		if utf8.RuneCountInString(n) < 3 || slices.Contains(s.names, strings.ToLower(n)) || slices.Contains(genericNames, strings.ToLower(n)) {
			continue
		}
		s.names = append(s.names, strings.ToLower(n))
		// a host name's first label is the machine's name too ("box" of "box.example.com")
		if label, _, ok := strings.Cut(n, "."); ok {
			low := strings.ToLower(label)
			if utf8.RuneCountInString(label) >= 3 && !slices.Contains(s.names, low) && !slices.Contains(genericNames, low) {
				s.names = append(s.names, low)
			}
		}
	}
	// longest first: "box.example.com" goes before "box"
	slices.SortFunc(s.names, func(a, b string) int { return len(b) - len(a) })
	return s
}

const (
	ipv4Core = `(?:25[0-5]|2[0-4]\d|1?\d?\d)(?:\.(?:25[0-5]|2[0-4]\d|1?\d?\d)){3}`
	ipv6Core = `(?:` +
		`\b(?:[0-9a-f]{1,4}:){6}` + ipv4Core + `\b` +
		`|\b(?:[0-9a-f]{1,4}:){1,5}:(?:[0-9a-f]{1,4}:){0,4}` + ipv4Core + `\b` +
		`|::(?:[0-9a-f]{1,4}:){0,5}` + ipv4Core + `\b` +
		`|\b(?:[0-9a-f]{1,4}:){1,7}(?::[0-9a-f]{1,4}){1,6}\b` +
		`|\b(?:[0-9a-f]{1,4}:){1,7}:` +
		`|::(?:[0-9a-f]{1,4}:){1,6}[0-9a-f]{1,4}\b` +
		`|::1\b` +
		`|\b(?:[0-9a-f]{1,4}:){4,7}[0-9a-f]{1,4}\b` +
		`)`
)

var (
	// secrets with their name: token=x, "password": "x", api_key: x. The names that only name a secret also count
	// after a prefix of words ending in _ or - (db_password, aws_secret_access_key, X-Auth-Token, GITHUB_TOKEN), and
	// the password words after plain letters too (PGPASSWORD); the name has to end in the secret's name (max_tokens,
	// password_file are not secrets). Short or common names (key, auth, sig, sid, cookie) count only on their own:
	// sort_key and monkey are not secrets, and neither is OLDPWD, whose pwd takes only a prefix ending in _ or -.
	namedSecret = lazyre.New(`(?i)\b(` +
		`(?:[a-z0-9]+[_-])*(?:[a-z0-9]*(?:password|passwd|passphrase)|pwd|secret|client_secret|secret[_-]?key|` +
		`secret[_-]?access[_-]?key|token|access_token|refresh_token|id_token|auth[_-]?token|api[_-]?key|apikey|` +
		`private[_-]?key|access[_-]?key(?:[_-]?id)?|credentials?|dsn|session_?id)` +
		`|authorization|proxy-authorization|cookie|set-cookie|sid|auth|key|signature|sig)` +
		`(["']?\s*[:=]\s*["']?)([^\s"'&,;]+)`)
	// a one-time code named before it: "setup code AB12-CD34", a pairing, join or invite code
	codeSecret = lazyre.New(`(?i)\b((?:setup|pairing|join|one-time|invite|verification|recovery) code)(:?\s+)([A-Za-z0-9][A-Za-z0-9-]{3,})`)
	// an auth scheme and its credential: Bearer x, Basic x
	schemeSecret = lazyre.New(`(?i)\b(bearer|basic|token)(\s+)([A-Za-z0-9._~+/\-]{8,}=*)`)
	// tokens by their look: well-known prefixes, JWTs, long hex
	tokenLike = lazyre.New(`\b(pext_|sk-|sk_|ghp_|gho_|ghs_|ghu_|github_pat_|xox[abprs]-|glpat-|AKIA|ya29\.)[A-Za-z0-9._\-]{6,}|\beyJ[A-Za-z0-9_\-]{8,}\.[A-Za-z0-9_\-]{8,}(\.[A-Za-z0-9_\-]*)?|\b[0-9a-fA-F]{24,}\b`)
	// base64-ish blobs: long runs with both digits and letters (an identifier of only letters is code, not a key)
	blob  = lazyre.New(`[A-Za-z0-9+_\-]{32,}={0,2}`)
	email = lazyre.New(`[A-Za-z0-9._%+\-]+@[A-Za-z0-9.\-]+\.[A-Za-z]{2,}`)
	// URLs keep scheme and path; the host, the user info, the query and the fragment go.
	urlRe = lazyre.New(`\b([a-zA-Z][a-zA-Z0-9+.\-]{1,15})://([^/\s"'<>]*)([^\s"'<>?#]*)(\?[^\s"'<>#]*)?(#[^\s"'<>]*)?`)
	// a host written without a scheme, where it can only be a host: before a port ("api.example.com:443/v1/x", whose
	// path stays and whose query and fragment go, as a URL's), after an HTTP method ("GET api.example.com/v1/x") and in
	// a resolver's error ("lookup api.example.com"). A host has dotted labels and ends in letters; a source file's
	// position ("server.go:123") is no host (bareHost).
	hostPort   = lazyre.New(`\b((?:[A-Za-z0-9](?:[A-Za-z0-9-]*[A-Za-z0-9])?\.)+[A-Za-z]{2,63}):(\d{1,5})\b(/[^\s"'<>?#]*)?(\?[^\s"'<>#]*)?(#[^\s"'<>]*)?`)
	hostCalled = lazyre.New(`\b(GET|HEAD|POST|PUT|PATCH|DELETE|OPTIONS|lookup) ((?:[A-Za-z0-9](?:[A-Za-z0-9-]*[A-Za-z0-9])?\.)+[A-Za-z]{2,63})\b(/[^\s"'<>?#]*)?(\?[^\s"'<>#]*)?(#[^\s"'<>]*)?`)
	ipv4       = lazyre.New(`\b` + ipv4Core + `(:\d{1,5})?\b`)
	// IPv6: IPv4-embedded forms (NAT64, ::ffff:, 6-group + IPv4) go first so pure-hex forms do not stop at the first
	// IPv4 octet; :: forms go before the 5..8-group uncompressed form so groups before :: are not matched alone.
	// Bracketed forms match both brackets together, including [::] and [::x].
	ipv6 = lazyre.New(`(?i)\[(?:` + ipv6Core + `|::(?:[0-9a-f]{1,4})?)\]|` + ipv6Core)
	// the user's name in home directories: /Users/x/, /home/x/, /data00/home/x/, C:\Users\x\
	homeDir = lazyre.New(`(?i)(/Users/|/home/|/data\d*/home/|/var/home/|/root\b|[A-Z]:\\Users\\|[A-Z]:/Users/)([^/\\\s"'<>]*)`)
	// quoted spans: what errors carry of the user's content most often. A quoted body may span lines (a message the
	// user wrote); only the single-quote form stays on one line, so apostrophes in prose do not pair across lines.
	// Double- and single-quoted forms treat backslash-escaped quotes (Go %q, JSON) as body text, falling back to raw
	// matching when an unescaped trailing backslash precedes the closing quote.
	quoted = lazyre.New(`"(?:\\[\s\S]|[^"\\])*"|"[^"]*"|“[^”]*”|「[^」]*」|『[^』]*』|` + "`[^`]*`" + `|'(?:\\[^\n]|[^'\\\n]){2,}'|'[^'\n]{2,}'`)
)

// Text scrubs one string of a report.
func (s *Scrubber) Text(v string) string {
	if v == "" {
		return v
	}
	v = strings.ToValidUTF8(v, "")
	v = urlRe.ReplaceAllStringFunc(v, func(m string) string {
		p := urlRe.FindStringSubmatch(m)
		return p[1] + "://<host>" + p[3]
	})
	v = schemeSecret.ReplaceAllString(v, "${1}${2}"+Redacted)
	v = namedSecret.ReplaceAllString(v, "${1}${2}"+Redacted)
	v = codeSecret.ReplaceAllString(v, "${1}${2}"+Redacted)
	v = tokenLike.ReplaceAllString(v, Redacted)
	v = blob.ReplaceAllStringFunc(v, func(m string) string {
		if strings.ContainsAny(m, "0123456789") && strings.IndexFunc(m, unicode.IsLetter) >= 0 {
			return Redacted
		}
		return m
	})
	v = email.ReplaceAllString(v, "<email>")
	v = bareHost(v) // after email: a mail address's domain goes with its user name
	v = homeDir.ReplaceAllString(v, "~")
	v = scrubIPv6(v)
	v = ipv4.ReplaceAllString(v, "<ip>")
	for _, n := range s.names {
		v = outsidePlaceholders(v, func(part string) string { return replaceFold(part, n, "<machine>") })
	}
	return v
}

// placeholder is what scrubbing writes in place of what it took out. A machine's name is not looked for inside one: a
// computer called "mac" would take "<machine>" apart, one called "red" "<redacted>".
var placeholder = lazyre.New(`<(?:machine|redacted|email|host|ip)>`)

// outsidePlaceholders is v with f applied to each part of it between the placeholders, which stay as they are.
func outsidePlaceholders(v string, f func(string) string) string {
	var b strings.Builder
	last := 0
	for _, m := range placeholder.FindAllStringIndex(v, -1) {
		b.WriteString(f(v[last:m[0]]))
		b.WriteString(v[m[0]:m[1]])
		last = m[1]
	}
	b.WriteString(f(v[last:]))
	return b.String()
}

// scrubIPv6 replaces IPv6 literals with <ip>, skipping unbracketed leading-:: pure-hex matches directly after a word
// character or colon so C++/Rust scope paths such as foo::1 or foo::dead:beef stay intact while IPv4-embedded
// literals such as host::ffff:1.2.3.4 are still scrubbed.
func scrubIPv6(v string) string {
	var b strings.Builder
	last := 0
	for _, m := range ipv6.FindAllStringIndex(v, -1) {
		if m[0] > 0 && v[m[0]] == ':' && strings.IndexByte(v[m[0]:m[1]], '.') < 0 {
			prev := v[m[0]-1]
			if prev >= 'a' && prev <= 'z' || prev >= 'A' && prev <= 'Z' || prev >= '0' && prev <= '9' || prev == '_' || prev == ':' {
				continue
			}
		}
		b.WriteString(v[last:m[0]])
		b.WriteString("<ip>")
		last = m[1]
	}
	if last == 0 {
		return v
	}
	b.WriteString(v[last:])
	return b.String()
}

// sourceExt are the last labels of a source or data file's name, which "name.ext:line" writes like a host and port.
var sourceExt = []string{"go", "py", "js", "mjs", "cjs", "ts", "tsx", "jsx", "swift", "kt", "kts", "java", "rs", "cc",
	"cpp", "hpp", "mm", "rb", "php", "sh", "json", "yaml", "yml", "toml", "md", "txt", "log", "html", "css", "sql",
	"proto", "plist", "xml", "gradle", "tmpl", "vue", "dart", "lua", "cs"}

// bareHost is v with every host written without a scheme as <host> (hostPort, hostCalled). A name right after "/",
// "\" or "." is part of a path or a longer name, and one ending in a source file's extension is a file.
func bareHost(v string) string {
	isHost := func(at int, host string) bool {
		if at > 0 && strings.ContainsRune(`/\.`, rune(v[at-1])) {
			return false
		}
		return !slices.Contains(sourceExt, strings.ToLower(host[strings.LastIndexByte(host, '.')+1:]))
	}
	var b strings.Builder
	last := 0
	for _, m := range hostPort.FindAllStringSubmatchIndex(v, -1) {
		if host := v[m[2]:m[3]]; isHost(m[0], host) {
			b.WriteString(v[last:m[0]])
			b.WriteString("<host>:" + v[m[4]:m[5]])
			if m[6] >= 0 {
				b.WriteString(v[m[6]:m[7]])
			}
			last = m[1]
		}
	}
	v = b.String() + v[last:]
	b.Reset()
	last = 0
	for _, m := range hostCalled.FindAllStringSubmatchIndex(v, -1) {
		if host := v[m[4]:m[5]]; isHost(m[4], host) {
			b.WriteString(v[last:m[0]])
			b.WriteString(v[m[2]:m[3]] + " <host>")
			if m[6] >= 0 {
				b.WriteString(v[m[6]:m[7]])
			}
			last = m[1]
		}
	}
	return b.String() + v[last:]
}

// Message scrubs a message or an exception's value: Text, and quoted spans become "<redacted>" (an error that
// quotes what the user wrote must not carry it).
func (s *Scrubber) Message(v string) string {
	v = quoted.ReplaceAllString(v, `"`+Redacted+`"`)
	return s.Text(v)
}

// replaceFold replaces every case-insensitive match of old (lowercase, as strings.ToLower gives it) in s. The match
// runs on the lowercase of s. A rune whose lowercase has another byte length (U+0130, the Kelvin sign) shifts the
// lowercase against s, so outside ASCII every lowercase byte keeps where its rune starts in s.
func replaceFold(s, old, repl string) string {
	if old == "" {
		return s
	}
	lower := strings.ToLower(s)
	if !strings.Contains(lower, old) {
		return s
	}
	var from []int // from[j] is where the rune of lower[j] starts in s; nil for ASCII, where both line up byte for byte
	if !isASCII(s) {
		lower, from = foldMap(s)
	}
	at := func(j int) int { // where lower[j:] starts in s
		if from == nil {
			return j
		}
		return from[j]
	}
	var b strings.Builder
	done, next := 0, 0 // done: s is written up to here; next: lower is searched from here
	for {
		i := strings.Index(lower[next:], old)
		if i < 0 {
			b.WriteString(s[done:])
			return b.String()
		}
		i += next
		b.WriteString(s[done:at(i)])
		b.WriteString(repl)
		next = i + len(old)
		done = at(next)
	}
}

func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= utf8.RuneSelf {
			return false
		}
	}
	return true
}

// foldMap lowercases s rune by rune as strings.ToLower does, and keeps from[j], the offset in s of the rune that gave
// lower[j] (from[len(lower)] is len(s)).
func foldMap(s string) (lower string, from []int) {
	var b strings.Builder
	b.Grow(len(s))
	from = make([]int, 0, len(s)+1)
	for i, r := range s { // an invalid byte comes as utf8.RuneError and is written as U+FFFD, as strings.ToLower does
		n, _ := b.WriteRune(unicode.ToLower(r))
		for range n {
			from = append(from, i)
		}
	}
	return b.String(), append(from, len(s))
}

// Report scrubs and trims r in place: every string a person or a machine could be told by; ids, enums and numbers
// are checked by Normalize.
func (s *Scrubber) Report(r *wire.ErrorReport) {
	r.Message = cut(s.Message(r.Message), MessageMost)
	r.Release = cut(s.Text(r.Release), FieldMost)
	r.Build = cut(s.Text(r.Build), FieldMost)
	r.Commit = cut(s.Text(r.Commit), FieldMost)
	r.OS = cut(s.Text(r.OS), 32)
	r.OSVersion = cut(s.Text(r.OSVersion), FieldMost)
	r.DeviceModel = cut(s.model(r.DeviceModel), FieldMost)
	if len(r.Exceptions) > ExceptionsMost {
		r.Exceptions = r.Exceptions[len(r.Exceptions)-ExceptionsMost:] // the innermost cause is last: keep it
	}
	for i := range r.Exceptions {
		e := &r.Exceptions[i]
		e.Type = cut(s.Text(e.Type), NameMost)
		e.Value = cut(s.Message(e.Value), ValueMost)
		if len(e.Frames) > FramesMost {
			e.Frames = e.Frames[len(e.Frames)-FramesMost:] // innermost last: the frames nearest the error stay
		}
		for j := range e.Frames {
			f := &e.Frames[j]
			f.Function = cut(s.Text(f.Function), NameMost)
			f.Module = cut(s.Text(f.Module), NameMost)
			f.File = cut(s.Text(f.File), NameMost)
			f.Line, f.Column = max(f.Line, 0), max(f.Column, 0)
			f.Address = hexAddress(f.Address)
		}
	}
	r.Images = s.images(r.Images)
	if len(r.Breadcrumbs) > CrumbsMost {
		r.Breadcrumbs = r.Breadcrumbs[len(r.Breadcrumbs)-CrumbsMost:]
	}
	for i := range r.Breadcrumbs {
		c := &r.Breadcrumbs[i]
		c.Category = cut(s.Text(c.Category), 64)
		c.Message = cut(s.Message(c.Message), CrumbMost)
		c.Level = crumbLevel(c.Level)
		c.Time = crumbTime(c.Time)
	}
	if len(r.Tags) > 0 {
		tags := map[string]string{}
		for _, k := range slices.Sorted(mapKeys(r.Tags)) {
			if len(tags) == TagsMost || !tagKey.MatchString(k) {
				continue
			}
			tags[k] = cut(s.Message(r.Tags[k]), TagValueMost)
		}
		r.Tags = tags
	}
}

// modelID is a hardware model identifier as the apps send it (iPhone17,1, iPad16,3, Mac15,3, Watch7,1): the system's
// name for the hardware, never one a person chose.
var modelID = lazyre.New(`^[A-Za-z]+[0-9]+,[0-9]+$`)

// model scrubs a device model: a hardware model identifier stays as it is, anything else is scrubbed as text. A
// machine name that happens to be part of one (a computer called "Mac" and the model "Mac15,3") does not take it apart.
func (s *Scrubber) model(v string) string {
	if modelID.MatchString(v) {
		return v
	}
	return s.Text(v)
}

// Addresses and image UUIDs are kept only in their exact form: they are not text, and the text rules would take a UUID
// for a token. Anything else in those fields is dropped.
var (
	addressForm = lazyre.New(`^0x[0-9a-f]{1,16}$`)
	uuidForm    = lazyre.New(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	archForm    = lazyre.New(`^[a-z0-9_]{1,16}$`)
)

// hexAddress is v as a lowercase hexadecimal address with 0x, or "" when it is not one.
func hexAddress(v string) string {
	v = strings.ToLower(strings.TrimSpace(v))
	if !addressForm.MatchString(v) {
		return ""
	}
	return v
}

// images keeps the first ImagesMost images whose UUID and load address are well formed (lowercased); a name keeps its
// file name only (a path's directories go) and is scrubbed as text, an architecture that is not a plain word goes.
func (s *Scrubber) images(in []wire.ErrorImage) []wire.ErrorImage {
	if len(in) == 0 {
		return nil
	}
	out := make([]wire.ErrorImage, 0, min(len(in), ImagesMost))
	for _, im := range in {
		if len(out) == ImagesMost {
			break
		}
		im.Uuid = strings.ToLower(strings.TrimSpace(im.Uuid))
		im.Address = hexAddress(im.Address)
		if !uuidForm.MatchString(im.Uuid) || im.Address == "" {
			continue
		}
		if i := strings.LastIndexAny(im.Name, `/\`); i >= 0 {
			im.Name = im.Name[i+1:]
		}
		im.Name = cut(s.Text(im.Name), NameMost)
		im.Size = max(im.Size, 0)
		if im.Arch = strings.ToLower(im.Arch); !archForm.MatchString(im.Arch) {
			im.Arch = ""
		}
		out = append(out, im)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// crumbLevels are the levels a breadcrumb may have; any other value is dropped, so the field never carries free text.
var crumbLevels = []string{"debug", "info", "warning", "error", "fatal"}

func crumbLevel(v string) string {
	if v = strings.ToLower(v); slices.Contains(crumbLevels, v) {
		return v
	}
	return ""
}

// crumbTime keeps a breadcrumb's time only as an RFC 3339 time, in UTC; anything else is dropped.
func crumbTime(v string) string {
	t, err := time.Parse(time.RFC3339Nano, v)
	if err != nil {
		return ""
	}
	return t.UTC().Format(time.RFC3339Nano)
}

var tagKey = lazyre.New(`^[a-z][a-z0-9_.]{0,31}$`)

func mapKeys(m map[string]string) func(func(string) bool) {
	return func(yield func(string) bool) {
		for k := range m {
			if !yield(k) {
				return
			}
		}
	}
}

// cut keeps at most n bytes of v, on a rune boundary.
func cut(v string, n int) string {
	if len(v) <= n {
		return v
	}
	for n > 0 && !utf8.RuneStart(v[n]) {
		n--
	}
	return v[:n]
}
