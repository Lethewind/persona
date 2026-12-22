package entry

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	xnorm "golang.org/x/text/unicode/norm"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
)

// This file is the claims v1 store: every sighting of an entry is kept in a
// group keyed by how it was said, so the three applicability readings can be
// computed at read time per group instead of being merged into one entry-level
// value. It holds only pure data operations: types, normalization, the
// canonical key and group id, the sighting digest, applying one observation
// (the same function replays the event-log patch), forgetting one unit or one
// day of a unit, and merging two stores. Nothing here is wired into the curator
// yet; the Entry.Claims field, the event-log patch fields and every caller
// belong to a later change.
//
// Layout (two layers per group):
//   - p, the coordinate layer: the distinct evidence coordinates, sorted.
//   - u, the unit layer: one record per unit (Evidence.Ref) holding, for each
//     coordinate the unit touched, the set of days it was seen there, and the
//     set of days a sighting carried the change mark.
//
// Every write is a set insertion, so writes are idempotent and commute: the
// same sighting applied twice, a batch applied in any order, and a merge with
// itself all give the same bytes. Counts and days are derived from the sets:
// a group's sightings are its truncated legacy count plus its distinct
// (unit, day) pairs, and first and last days come from the day sets. The
// readings need those days, so the unit layer always stays on the entry.

// Claims format constants.
const (
	// ClaimsVersion is the claims format version this code reads and writes.
	ClaimsVersion = 1
	// ClaimGroupIDPrefix prefixes every group id.
	ClaimGroupIDPrefix = "g1-"
	// ClaimsSeenPrefix prefixes the evidence digest stored in Claims.Seen.
	ClaimsSeenPrefix = "e1-"
)

// Scope-statement values of ClaimKey.Ss.
const (
	// ClaimStated: the scope was written by the extraction (daily/21 and later),
	// or it holds no global.
	ClaimStated = "stated"
	// ClaimDefaulted: daily/21 or later left the scope empty and code filled it.
	ClaimDefaulted = "defaulted"
	// ClaimPre21: the birth sighting came from a daily/20 or older answer and
	// its scope holds a global, which may have been the old code default.
	ClaimPre21 = "pre21"
	// ClaimLegacy: a group frozen from entry-level fields.
	ClaimLegacy = "legacy"
)

// Raw birth channels of ClaimKey.B. They carry no condition; the reading
// decides what a channel is worth.
const (
	ClaimBornAboutMe       = "about_me"
	ClaimBornOnboarding    = "onboarding"
	ClaimBornSeedConfirmed = "seed_confirmed"
	ClaimBornSeedOther     = "seed_other"
)

// Reasons ReadableFor gives for not trusting the stored groups.
const (
	ClaimsUnreadableAbsent  = "absent"
	ClaimsUnreadableVersion = "version"
	ClaimsUnreadableSeen    = "seen_mismatch"
	// ClaimsUnreadableRejected: a sighting of the entry was refused because a
	// key value was out of its domain (see ClaimsSeenRejected).
	ClaimsUnreadableRejected = "key_rejected"
	// ClaimsUnreadableGroups: the groups are not in strict id order, repeat an
	// id, or a group fails the integrity check (claimGroupWellFormed: a key
	// outside its domain or not hashing to the id, unsorted or orphan
	// coordinates, a day set not in its unique form, ...). Nothing is repaired.
	ClaimsUnreadableGroups = "groups_corrupt"
)

// ClaimsSeenRejected is the sticky value of Claims.Seen once a sighting was
// refused: the entry is read through the legacy adapter from then on, and the
// exit audit counts it by ClaimsUnreadableRejected. It never equals a digest.
const ClaimsSeenRejected = "rejected"

// ErrClaimKeyDomain is returned for a key value outside its domain: a
// statement status other than the four values (the empty string included), a
// date that is not YYYY, YYYY-MM or YYYY-MM-DD (a date-time is cut to its
// date), or a condition digest that is not empty or 16 lower-case hex digits.
// Such a sighting joins no group; the writer marks the store with Reject.
var ErrClaimKeyDomain = errors.New("claims: key value out of domain")

// ErrClaimsNil is returned by a write to a nil store.
var ErrClaimsNil = errors.New("claims: nil store")

// ErrClaimsVersion is returned by a write to a store of a version this code
// does not know: it is never rewritten.
var ErrClaimsVersion = errors.New("claims: store version not supported")

// Claims is the per-entry group store.
type Claims struct {
	V    int          `json:"v"`
	Seen string       `json:"seen"`
	G    []ClaimGroup `json:"g"`
}

// ClaimGroup is every sighting said the same way.
type ClaimGroup struct {
	ID string   `json:"id"`
	K  ClaimKey `json:"k"`
	// SN holds the original spelling of each K.Sc name, parallel to K.Sc;
	// empty for a global. Omitted when every name equals its key form. SN, Sit
	// and Exc are the opening texts: of all sightings, the one whose texts sort
	// first bytewise (so they do not depend on the order of writes).
	SN  []string     `json:"sn,omitempty"`
	Sit string       `json:"sit,omitempty"`
	Exc string       `json:"exc,omitempty"`
	P   []ClaimCoord `json:"p"`
	U   []ClaimUnit  `json:"u"`
	// Tr counts legacy sightings truncated before the freeze (no unit known).
	// It is written once by the freeze; a merge keeps the larger value.
	Tr int `json:"tr,omitempty"`
	// Dg marks a legacy group that lost a sighting to forgetting. It only
	// ever turns on.
	Dg bool `json:"dg,omitempty"`
}

// ClaimScope is one scope of a key: K is one of the four entry.Scope kinds,
// N the normalized name (empty for a global).
type ClaimScope struct {
	K string `json:"k"`
	N string `json:"n,omitempty"`
}

// ClaimTime is the time stance of a key.
type ClaimTime struct {
	F    string `json:"f,omitempty"`
	U    string `json:"u,omitempty"`
	Todo string `json:"todo,omitempty"`
	Lt   bool   `json:"lt,omitempty"`
	H    string `json:"h,omitempty"`
}

// ClaimKey is how one sighting was said. Field order is the canonical order.
type ClaimKey struct {
	Sc []ClaimScope `json:"sc,omitempty"`
	Ss string       `json:"ss,omitempty"`
	D  bool         `json:"d,omitempty"`
	B  string       `json:"b,omitempty"`
	R  string       `json:"r,omitempty"`
	To []string     `json:"to,omitempty"`
	T  *ClaimTime   `json:"t,omitempty"`
	C  string       `json:"c,omitempty"`
}

// ClaimCoord is one distinct evidence coordinate of a group. A group's
// coordinates are sorted by claimCoordSortKey.
type ClaimCoord struct {
	S   string `json:"s,omitempty"`
	RK  string `json:"rk,omitempty"`
	T   string `json:"t,omitempty"`
	Sp  string `json:"sp,omitempty"`
	Ws  string `json:"ws,omitempty"`
	Cls string `json:"cls,omitempty"`
	Au  string `json:"au,omitempty"`
	Ro  string `json:"ro,omitempty"`
	Era string `json:"era,omitempty"`
}

// ClaimUnit is one unit's share of a group.
type ClaimUnit struct {
	R string `json:"r"`
	// X lists, ascending by coordinate index, the days the unit was seen at
	// each coordinate it touched (never empty).
	X []ClaimUnitCoord `json:"x"`
	// C is the day set of the unit's sightings that carried the change mark
	// (a subset of the unit's days).
	C string `json:"c,omitempty"`
}

// ClaimUnitCoord is one coordinate a unit touched and its day set.
type ClaimUnitCoord struct {
	I int    `json:"i"`
	D string `json:"d"`
}

// ClaimObs is one sighting, and also the event-log increment that replays it.
// K, SN, Sit and Exc are present when the sighting opens its group or its
// texts become the group's opening texts.
type ClaimObs struct {
	G    string       `json:"g"`
	K    *ClaimKey    `json:"k,omitempty"`
	SN   []string     `json:"sn,omitempty"`
	Sit  string       `json:"sit,omitempty"`
	Exc  string       `json:"exc,omitempty"`
	R    string       `json:"r"`
	Day  string       `json:"day"`
	Cg   string       `json:"cg,omitempty"`
	Rows []ClaimCoord `json:"rows"`
}

// NewClaims returns an empty v1 store.
func NewClaims() *Claims {
	return &Claims{V: ClaimsVersion, G: []ClaimGroup{}}
}

// ClaimName is the key form of a scope name: NFC, then trimmed, lower-cased
// and inner white space collapsed (the same steps as settle.normCoord, which
// the applicability readings use for coordinates).
func ClaimName(s string) string {
	s = xnorm.NFC.String(s)
	return strings.Join(strings.Fields(strings.ToLower(strings.TrimSpace(s))), " ")
}

// ClaimCond is the condition digest of a situation/exception pair: the first
// 16 hex digits of SHA-256 over norm.Q(sit) + "\x1f" + norm.Q(exc), or "" when
// both cells are empty after normalization.
func ClaimCond(sit, exc string) string {
	a, b := norm.Q(sit), norm.Q(exc)
	if a == "" && b == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(a + "\x1f" + b))
	return hex.EncodeToString(sum[:])[:16]
}

// ClaimRefKind is the reference prefix kept on a coordinate, lower-cased: the
// first path segment, or "seed/<origin>" for a seed reference. Every reading
// of the prefix (SystemOfSource and the birth channel test) ignores case, so
// "Chats/x" and "chats/x" share one coordinate.
func ClaimRefKind(ref string) string {
	ref = strings.ToLower(strings.TrimSpace(ref))
	if ref == "" {
		return ""
	}
	parts := strings.SplitN(ref, "/", 3)
	if parts[0] == "seed" && len(parts) >= 2 {
		return parts[0] + "/" + parts[1]
	}
	return parts[0]
}

// ClaimsSeenDigest digests the evidence rows of an entry: "e1-" plus the first
// 16 hex digits of SHA-256 over one line per row (source, ref and day trimmed,
// n, seq, joined by "\x1f"), the lines sorted bytewise and joined by "\n".
// Reordering the rows or padding a field with white space keeps the digest.
func ClaimsSeenDigest(ev []Evidence) string {
	var hexBuf [16]byte
	if len(ev) == 0 {
		sum := sha256.Sum256(nil)
		hex.Encode(hexBuf[:], sum[:8])
		return ClaimsSeenPrefix + string(hexBuf[:])
	}
	if len(ev) == 1 {
		e := ev[0]
		var stack [256]byte
		b := stack[:0]
		b = append(b, strings.TrimSpace(e.Source)...)
		b = append(b, '\x1f')
		b = append(b, strings.TrimSpace(e.Ref)...)
		b = append(b, '\x1f')
		b = append(b, strings.TrimSpace(e.Day)...)
		b = append(b, '\x1f')
		b = strconv.AppendInt(b, int64(e.N), 10)
		b = append(b, '\x1f')
		b = strconv.AppendInt(b, int64(e.Seq), 10)
		sum := sha256.Sum256(b)
		hex.Encode(hexBuf[:], sum[:8])
		return ClaimsSeenPrefix + string(hexBuf[:])
	}
	lines := make([]string, 0, len(ev))
	for _, e := range ev {
		lines = append(lines, strings.TrimSpace(e.Source)+"\x1f"+strings.TrimSpace(e.Ref)+"\x1f"+
			strings.TrimSpace(e.Day)+"\x1f"+strconv.Itoa(e.N)+"\x1f"+strconv.Itoa(e.Seq))
	}
	sort.Strings(lines)
	sum := sha256.Sum256([]byte(strings.Join(lines, "\n")))
	hex.Encode(hexBuf[:], sum[:8])
	return ClaimsSeenPrefix + string(hexBuf[:])
}

// ReadableFor reports whether the stored groups may be read for an entry with
// these evidence rows. A false result means the caller reads the entry through
// the legacy adapter and reports the reason.
func (c *Claims) ReadableFor(ev []Evidence) (bool, string) {
	return c.ReadableForDigest(ClaimsSeenDigest(ev))
}

// ReadableForDigest reports whether the stored groups may be read for an entry
// whose full evidence rows have the precomputed seenDigest (ClaimsSeenDigest).
func (c *Claims) ReadableForDigest(seenDigest string) (bool, string) {
	if c == nil {
		return false, ClaimsUnreadableAbsent
	}
	if c.Seen == ClaimsSeenRejected {
		return false, ClaimsUnreadableRejected
	}
	if c.V < 1 || c.V > ClaimsVersion {
		return false, ClaimsUnreadableVersion
	}
	if c.Seen != seenDigest {
		return false, ClaimsUnreadableSeen
	}
	if !c.GroupsWellFormed() {
		return false, ClaimsUnreadableGroups
	}
	return true, ""
}

// GroupsWellFormed reports whether every group passes the integrity check and
// the groups are in strict id order (the group part of ReadableFor, for a
// store read without its entry's evidence).
func (c *Claims) GroupsWellFormed() bool {
	if c == nil {
		return false
	}
	for i, g := range c.G {
		if i > 0 && c.G[i-1].ID >= g.ID {
			return false
		}
		if !claimGroupWellFormed(g) {
			return false
		}
	}
	return true
}

// Reject marks the store after a refused sighting. The mark is sticky:
// SetSeen and MergeClaims keep it, so the entry stays on the legacy adapter.
func (c *Claims) Reject() {
	if c != nil {
		c.Seen = ClaimsSeenRejected
	}
}

// Rejected reports whether a sighting of the entry was ever refused.
func (c *Claims) Rejected() bool { return c != nil && c.Seen == ClaimsSeenRejected }

// SetSeen records the digest of the entry's evidence rows after a write,
// unless the store was rejected.
func (c *Claims) SetSeen(ev []Evidence) {
	if c != nil && !c.Rejected() {
		c.Seen = ClaimsSeenDigest(ev)
	}
}

// claimKeyDate checks a key date: "" stays empty; YYYY, YYYY-MM and
// YYYY-MM-DD are kept; a YYYY-MM-DD followed by 'T' or a space (a date-time)
// is cut to its date; anything else is out of the domain.
func claimKeyDate(s string) (string, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", true
	}
	if len(s) > 10 && (s[10] == 'T' || s[10] == ' ') && claimDateShape(s[:10]) {
		return s[:10], true
	}
	if claimDateShape(s) {
		return s, true
	}
	return "", false
}

func claimDateShape(s string) bool {
	digits := func(t string) bool {
		for i := 0; i < len(t); i++ {
			if t[i] < '0' || t[i] > '9' {
				return false
			}
		}
		return true
	}
	switch len(s) {
	case 4:
		return digits(s)
	case 7:
		return digits(s[:4]) && s[4] == '-' && digits(s[5:]) && s[5:] >= "01" && s[5:] <= "12"
	case 10:
		return claimDateShape(s[:7]) && s[7] == '-' && digits(s[8:]) && s[8:] >= "01" && s[8:] <= "31"
	}
	return false
}

func claimCondShape(c string) bool {
	if c == "" {
		return true
	}
	if len(c) != 16 {
		return false
	}
	for i := 0; i < len(c); i++ {
		if !(c[i] >= '0' && c[i] <= '9' || c[i] >= 'a' && c[i] <= 'f') {
			return false
		}
	}
	return true
}

func claimStatusKnown(ss string) bool {
	switch ss {
	case ClaimStated, ClaimDefaulted, ClaimPre21, ClaimLegacy:
		return true
	}
	return false
}

// claimDay keeps a date at day precision: longer values are cut to 10
// characters; "YYYY" and "YYYY-MM" stay as they are.
func claimDay(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 10 {
		s = s[:10]
	}
	return s
}

func claimScopeKindKnown(k string) bool {
	switch k {
	case ScopeGlobal, ScopeRuntime, ScopeProject, ScopeObject:
		return true
	}
	return false
}

// NormalizeClaimKey returns the key form of k for a sighting on day, and the
// original spelling of each kept scope name (trimmed, otherwise as written;
// nil when all equal their key form). It is idempotent. A value outside its
// domain is refused with an error wrapping ErrClaimKeyDomain; nothing is
// guessed or dropped from ss, t.f, t.u or c.
func NormalizeClaimKey(k ClaimKey, day string) (ClaimKey, []string, error) {
	out := ClaimKey{
		Ss: strings.ToLower(strings.TrimSpace(k.Ss)),
		D:  k.D,
		C:  strings.TrimSpace(k.C),
	}
	if !claimStatusKnown(out.Ss) {
		return ClaimKey{}, nil, fmt.Errorf("%w: ss %q", ErrClaimKeyDomain, k.Ss)
	}
	if !claimCondShape(out.C) {
		return ClaimKey{}, nil, fmt.Errorf("%w: c %q", ErrClaimKeyDomain, k.C)
	}
	switch b := strings.ToLower(strings.TrimSpace(k.B)); b {
	case ClaimBornAboutMe, ClaimBornOnboarding, ClaimBornSeedConfirmed, ClaimBornSeedOther:
		out.B = b
	}
	switch r := ClaimName(k.R); r {
	case ReachOneOff, ReachProject:
		out.R = r
	}

	type named struct {
		s    ClaimScope
		orig string
	}
	var scopes []named
	if len(k.Sc) > 0 {
		scopes = make([]named, 0, len(k.Sc))
		var seen map[ClaimScope]bool
		if len(k.Sc) > 1 {
			seen = make(map[ClaimScope]bool, len(k.Sc))
		}
		for _, sc := range k.Sc {
			kind := ClaimName(sc.K)
			if !claimScopeKindKnown(kind) {
				continue
			}
			s := ClaimScope{K: kind}
			orig := ""
			if kind != ScopeGlobal {
				s.N = ClaimName(sc.N)
				if s.N == "" {
					continue
				}
				orig = strings.TrimSpace(sc.N)
			}
			if seen != nil {
				if seen[s] {
					continue
				}
				seen[s] = true
			}
			scopes = append(scopes, named{s, orig})
		}
		if len(scopes) > 1 {
			sort.SliceStable(scopes, func(i, j int) bool {
				if scopes[i].s.K != scopes[j].s.K {
					return scopes[i].s.K < scopes[j].s.K
				}
				return scopes[i].s.N < scopes[j].s.N
			})
		}
	}
	var names []string
	differs := false
	if len(scopes) > 0 {
		out.Sc = make([]ClaimScope, 0, len(scopes))
		for _, n := range scopes {
			out.Sc = append(out.Sc, n.s)
			if n.orig != n.s.N {
				differs = true
			}
		}
		if differs {
			names = make([]string, len(scopes))
			for i, n := range scopes {
				names[i] = n.orig
			}
		}
	}

	if len(k.To) > 0 {
		var roles [4]bool
		for _, r := range k.To {
			switch ClaimName(r) {
			case "background":
				roles[0] = true
			case "leader":
				roles[1] = true
			case "main":
				roles[2] = true
			case "worker":
				roles[3] = true
			}
		}
		roleNames := [4]string{"background", "leader", "main", "worker"}
		for i, ok := range roles {
			if ok {
				out.To = append(out.To, roleNames[i])
			}
		}
	}

	if k.T != nil {
		f, okF := claimKeyDate(k.T.F)
		u, okU := claimKeyDate(k.T.U)
		if !okF || !okU {
			return ClaimKey{}, nil, fmt.Errorf("%w: t %q..%q", ErrClaimKeyDomain, k.T.F, k.T.U)
		}
		t := ClaimTime{
			F:    f,
			U:    u,
			Todo: strings.TrimSpace(k.T.Todo),
			Lt:   k.T.Lt,
		}
		if d := claimDay(day); t.F != "" && d != "" && t.F <= d {
			t.F = ""
		}
		switch h := ClaimName(k.T.H); h {
		case "days", "weeks", "months", "lasting":
			t.H = h
		}
		if t != (ClaimTime{}) {
			out.T = &t
		}
	}
	return out, names, nil
}

// CanonicalClaimKey is the canonical JSON of a normalized key, written by hand
// so that no library's escaping choices reach the id: fields
// in canonical order, empty values omitted, no white space; strings escaped
// by writeClaimString.
func CanonicalClaimKey(k ClaimKey) []byte {
	var b bytes.Buffer
	b.WriteByte('{')
	n := 0
	field := func(name string) {
		if n > 0 {
			b.WriteByte(',')
		}
		n++
		writeClaimString(&b, name)
		b.WriteByte(':')
	}
	str := func(name, v string) {
		if v != "" {
			field(name)
			writeClaimString(&b, v)
		}
	}
	if len(k.Sc) > 0 {
		field("sc")
		b.WriteByte('[')
		for i, sc := range k.Sc {
			if i > 0 {
				b.WriteByte(',')
			}
			b.WriteString(`{"k":`)
			writeClaimString(&b, sc.K)
			if sc.N != "" {
				b.WriteString(`,"n":`)
				writeClaimString(&b, sc.N)
			}
			b.WriteByte('}')
		}
		b.WriteByte(']')
	}
	str("ss", k.Ss)
	if k.D {
		field("d")
		b.WriteString("true")
	}
	str("b", k.B)
	str("r", k.R)
	if len(k.To) > 0 {
		field("to")
		b.WriteByte('[')
		for i, r := range k.To {
			if i > 0 {
				b.WriteByte(',')
			}
			writeClaimString(&b, r)
		}
		b.WriteByte(']')
	}
	if k.T != nil {
		field("t")
		b.WriteByte('{')
		tn := 0
		tstr := func(name, v string) {
			if v == "" {
				return
			}
			if tn > 0 {
				b.WriteByte(',')
			}
			tn++
			writeClaimString(&b, name)
			b.WriteByte(':')
			writeClaimString(&b, v)
		}
		tstr("f", k.T.F)
		tstr("u", k.T.U)
		tstr("todo", k.T.Todo)
		if k.T.Lt {
			if tn > 0 {
				b.WriteByte(',')
			}
			tn++
			b.WriteString(`"lt":true`)
		}
		tstr("h", k.T.H)
		b.WriteByte('}')
	}
	str("c", k.C)
	b.WriteByte('}')
	return b.Bytes()
}

// writeClaimString writes one JSON string by this escape table: '"',
// '\\', newline, carriage return, tab, backspace and form feed as short
// escapes; every other U+0000-U+001F as \u00xx in lower-case hex;
// U+2028 and U+2029 as \u2028 and \u2029; a byte that is not valid UTF-8 as
// U+FFFD written as it is; everything else (HTML characters, DEL, non-ASCII)
// as it is.
func writeClaimString(b *bytes.Buffer, s string) {
	const hexDigits = "0123456789abcdef"
	b.WriteByte('"')
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		switch {
		case r == utf8.RuneError && size == 1:
			b.WriteString("\uFFFD")
		case r == '"':
			b.WriteString(`\"`)
		case r == '\\':
			b.WriteString(`\\`)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\r':
			b.WriteString(`\r`)
		case r == '\t':
			b.WriteString(`\t`)
		case r == '\b':
			b.WriteString(`\b`)
		case r == '\f':
			b.WriteString(`\f`)
		case r < 0x20:
			b.WriteString(`\u00`)
			b.WriteByte(hexDigits[r>>4])
			b.WriteByte(hexDigits[r&0xf])
		case r == '\u2028':
			b.WriteString(`\u2028`)
		case r == '\u2029':
			b.WriteString(`\u2029`)
		default:
			b.WriteString(s[i : i+size])
		}
		i += size
	}
	b.WriteByte('"')
}

// ClaimGroupID is the id of a normalized key.
func ClaimGroupID(k ClaimKey) string {
	sum := sha256.Sum256(CanonicalClaimKey(k))
	var hexBuf [16]byte
	hex.Encode(hexBuf[:], sum[:8])
	return ClaimGroupIDPrefix + string(hexBuf[:])
}

func cleanClaimCoord(c ClaimCoord) ClaimCoord {
	return ClaimCoord{
		S:   strings.TrimSpace(c.S),
		RK:  strings.ToLower(strings.TrimSpace(c.RK)),
		T:   strings.TrimSpace(c.T),
		Sp:  strings.TrimSpace(c.Sp),
		Ws:  strings.TrimSpace(c.Ws),
		Cls: strings.TrimSpace(c.Cls),
		Au:  strings.TrimSpace(c.Au),
		Ro:  strings.TrimSpace(c.Ro),
		Era: strings.TrimSpace(c.Era),
	}
}

// claimCoordSortKey orders a group's coordinates.
func claimCoordSortKey(c ClaimCoord) string {
	return strings.Join([]string{c.S, c.RK, c.T, c.Sp, c.Ws, c.Cls, c.Au, c.Ro, c.Era}, "\x1f")
}

// --- Day sets ---
//
// A day set is written "<first day>:<runs>": the first day as YYYY-MM-DD and
// the days as runs of offsets from it, "a" for one day and "a-b" (a < b) for
// consecutive days, comma separated. The form is unique: the first run starts
// at 0, runs are ascending, and two runs are at least one day apart (touching
// runs are merged). The empty set is "". Example: 2026-12-01, 12-02, 12-03 and
// 12-06 are "2026-12-01:0-2,5".

const claimDayLayout = "2006-01-02"

func claimDaysInMonth(y, m int) int {
	switch m {
	case 2:
		if y%4 == 0 && (y%100 != 0 || y%400 == 0) {
			return 29
		}
		return 28
	case 4, 6, 9, 11:
		return 30
	default:
		return 31
	}
}

// claimDayNum is the day number (days since 1970-01-01) of a calendar day;
// ok is false for anything that is not a valid YYYY-MM-DD.
func claimDayNum(s string) (int, bool) {
	if len(s) != 10 || s[4] != '-' || s[7] != '-' {
		return 0, false
	}
	for _, idx := range [8]int{0, 1, 2, 3, 5, 6, 8, 9} {
		if s[idx] < '0' || s[idx] > '9' {
			return 0, false
		}
	}
	y := int(s[0]-'0')*1000 + int(s[1]-'0')*100 + int(s[2]-'0')*10 + int(s[3]-'0')
	m := int(s[5]-'0')*10 + int(s[6]-'0')
	d := int(s[8]-'0')*10 + int(s[9]-'0')
	if m < 1 || m > 12 || d < 1 || d > claimDaysInMonth(y, m) {
		return 0, false
	}
	if m <= 2 {
		y--
	}
	var era int
	if y >= 0 {
		era = y / 400
	} else {
		era = (y - 399) / 400
	}
	yoe := y - era*400
	var mp int
	if m > 2 {
		mp = m - 3
	} else {
		mp = m + 9
	}
	doy := (153*mp+2)/5 + d - 1
	doe := yoe*365 + yoe/4 - yoe/100 + doy
	return era*146097 + doe - 719468, true
}

func claimDayOf(n int) string {
	z := n + 719468
	var era int
	if z >= 0 {
		era = z / 146097
	} else {
		era = (z - 146096) / 146097
	}
	doe := z - era*146097
	yoe := (doe - doe/1460 + doe/36524 - doe/146096) / 365
	y := yoe + era*400
	doy := doe - (365*yoe + yoe/4 - yoe/100)
	mp := (5*doy + 2) / 153
	d := doy - (153*mp+2)/5 + 1
	var m int
	if mp < 10 {
		m = mp + 3
	} else {
		m = mp - 9
	}
	if m <= 2 {
		y++
	}
	if y >= 0 && y <= 9999 {
		var buf [10]byte
		buf[0] = byte('0' + (y/1000)%10)
		buf[1] = byte('0' + (y/100)%10)
		buf[2] = byte('0' + (y/10)%10)
		buf[3] = byte('0' + y%10)
		buf[4] = '-'
		buf[5] = byte('0' + m/10)
		buf[6] = byte('0' + m%10)
		buf[7] = '-'
		buf[8] = byte('0' + d/10)
		buf[9] = byte('0' + d%10)
		return string(buf[:])
	}
	return fmt.Sprintf("%04d-%02d-%02d", y, m, d)
}

// claimMaxDayNum is 9999-12-31, the last day a day set may hold.
var claimMaxDayNum, _ = claimDayNum("9999-12-31")

// claimDays is a day set as sorted, disjoint, non-touching runs of day numbers.
type claimDays [][2]int

func (d claimDays) normalize() claimDays {
	if len(d) == 0 {
		return nil
	}
	in := append(claimDays(nil), d...)
	sort.Slice(in, func(i, j int) bool { return in[i][0] < in[j][0] })
	out := claimDays{in[0]}
	for _, r := range in[1:] {
		last := &out[len(out)-1]
		if r[0] <= last[1]+1 {
			if r[1] > last[1] {
				last[1] = r[1]
			}
			continue
		}
		out = append(out, r)
	}
	return out
}

func (d claimDays) add(day int) claimDays { return append(d, [2]int{day, day}).normalize() }

func (d claimDays) union(e claimDays) claimDays {
	return append(append(claimDays(nil), d...), e...).normalize()
}

func (d claimDays) remove(day int) claimDays {
	var out claimDays
	for _, r := range d {
		switch {
		case day < r[0] || day > r[1]:
			out = append(out, r)
		default:
			if r[0] < day {
				out = append(out, [2]int{r[0], day - 1})
			}
			if day < r[1] {
				out = append(out, [2]int{day + 1, r[1]})
			}
		}
	}
	return out
}

func (d claimDays) has(day int) bool {
	for _, r := range d {
		if r[0] <= day && day <= r[1] {
			return true
		}
	}
	return false
}

func (d claimDays) count() int {
	n := 0
	for _, r := range d {
		n += r[1] - r[0] + 1
	}
	return n
}

// subsetOf reports whether every day of d is in e.
func (d claimDays) subsetOf(e claimDays) bool {
	for _, r := range d {
		ok := false
		for _, q := range e {
			if q[0] <= r[0] && r[1] <= q[1] {
				ok = true
				break
			}
		}
		if !ok {
			return false
		}
	}
	return true
}

func (d claimDays) encode() string {
	if len(d) == 0 {
		return ""
	}
	base := d[0][0]
	var b strings.Builder
	b.WriteString(claimDayOf(base))
	b.WriteByte(':')
	for i, r := range d {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(strconv.Itoa(r[0] - base))
		if r[1] > r[0] {
			b.WriteByte('-')
			b.WriteString(strconv.Itoa(r[1] - base))
		}
	}
	return b.String()
}

// claimOffset parses one canonical offset: decimal digits, no sign and no
// leading zero (except "0").
func claimOffset(s string) (int, bool) {
	if s == "" || len(s) > 7 || (len(s) > 1 && s[0] == '0') {
		return 0, false
	}
	n := 0
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, false
		}
		n = n*10 + int(s[i]-'0')
	}
	return n, true
}

// decodeClaimDays parses a day set in its unique form only: anything else
// (a first run not at 0, unsorted, overlapping or touching runs, a run "a-a",
// a non-calendar first day, a day past 9999-12-31) is refused, never repaired.
func decodeClaimDays(s string) (claimDays, bool) {
	if s == "" {
		return nil, true
	}
	head, tail, ok := strings.Cut(s, ":")
	if !ok || tail == "" {
		return nil, false
	}
	base, ok := claimDayNum(head)
	if !ok {
		return nil, false
	}
	var out claimDays
	prevEnd := -2
	rest := tail
	for i := 0; ; i++ {
		var run string
		comma := strings.IndexByte(rest, ',')
		if comma < 0 {
			run = rest
		} else {
			run = rest[:comma]
		}
		a, b := run, ""
		ranged := false
		if x, y, cut := strings.Cut(run, "-"); cut {
			a, b, ranged = x, y, true
		}
		lo, ok := claimOffset(a)
		if !ok {
			return nil, false
		}
		hi := lo
		if ranged {
			if hi, ok = claimOffset(b); !ok || hi <= lo {
				return nil, false
			}
		}
		if (i == 0 && lo != 0) || (i > 0 && lo <= prevEnd+1) {
			return nil, false
		}
		if base+hi > claimMaxDayNum {
			return nil, false
		}
		out = append(out, [2]int{base + lo, base + hi})
		prevEnd = hi
		if comma < 0 {
			break
		}
		rest = rest[comma+1:]
	}
	return out, true
}

// claimDaysBounds validates a canonical day set with zero allocations and
// returns its (first, last) day numbers when non-empty.
func claimDaysBounds(s string) (first, last int, nonEmpty bool) {
	if s == "" {
		return 0, 0, false
	}
	head, tail, ok := strings.Cut(s, ":")
	if !ok || tail == "" {
		return 0, 0, false
	}
	base, ok := claimDayNum(head)
	if !ok {
		return 0, 0, false
	}
	if tail == "0" {
		if base > claimMaxDayNum {
			return 0, 0, false
		}
		return base, base, true
	}
	prevEnd := -2
	rest := tail
	for i := 0; ; i++ {
		var run string
		comma := strings.IndexByte(rest, ',')
		if comma < 0 {
			run = rest
		} else {
			run = rest[:comma]
		}
		a, b := run, ""
		ranged := false
		if x, y, cut := strings.Cut(run, "-"); cut {
			a, b, ranged = x, y, true
		}
		lo, ok := claimOffset(a)
		if !ok {
			return 0, 0, false
		}
		hi := lo
		if ranged {
			if hi, ok = claimOffset(b); !ok || hi <= lo {
				return 0, 0, false
			}
		}
		if (i == 0 && lo != 0) || (i > 0 && lo <= prevEnd+1) {
			return 0, 0, false
		}
		if base+hi > claimMaxDayNum {
			return 0, 0, false
		}
		prevEnd = hi
		if comma < 0 {
			break
		}
		rest = rest[comma+1:]
	}
	return base, base + prevEnd, true
}

// mustClaimDays decodes a day set a write path relies on; a malformed one
// reads as empty (ReadableFor refuses such a store before any reading).
func mustClaimDays(s string) claimDays {
	d, _ := decodeClaimDays(s)
	return d
}

// NewClaimObs builds one sighting from a raw key, the situation and exception
// texts, the unit, the day, whether a line carried the change mark, and the
// coordinates of its evidence lines (one per line; RK and T are filled here).
// The key's condition digest is computed from sit and exc. The day must be a
// calendar day (a date-time is cut to its date).
func NewClaimObs(raw ClaimKey, sit, exc, unit, day string, chg bool, rows []ClaimCoord) (ClaimObs, error) {
	unit = strings.TrimSpace(unit)
	day = claimDay(day)
	if unit == "" {
		return ClaimObs{}, errors.New("claims: observation without a unit")
	}
	if _, ok := claimDayNum(day); !ok {
		return ClaimObs{}, errors.New("claims: observation day is not a calendar day")
	}
	if len(rows) == 0 {
		return ClaimObs{}, errors.New("claims: observation without evidence lines")
	}
	raw.C = ClaimCond(sit, exc)
	k, names, err := NormalizeClaimKey(raw, day)
	if err != nil {
		return ClaimObs{}, err
	}
	o := ClaimObs{G: ClaimGroupID(k), K: &k, SN: names, Sit: sit, Exc: exc, R: unit, Day: day}
	if chg {
		o.Cg = day
	}
	rk := ClaimRefKind(unit)
	for _, r := range rows {
		c := cleanClaimCoord(r)
		c.RK = rk
		c.T = ""
		if (c.Sp == "" && c.Ws == "") || k.R == ReachOneOff {
			c.T = unit
		}
		o.Rows = append(o.Rows, c)
	}
	return o, nil
}

// Group returns the group with this id, or nil.
func (c *Claims) Group(id string) *ClaimGroup {
	if c == nil {
		return nil
	}
	i := sort.Search(len(c.G), func(i int) bool { return c.G[i].ID >= id })
	if i < len(c.G) && c.G[i].ID == id {
		return &c.G[i]
	}
	return nil
}

// unitDays is the union of a unit's day sets.
func unitDays(u ClaimUnit) claimDays {
	var d claimDays
	for _, x := range u.X {
		d = d.union(mustClaimDays(x.D))
	}
	return d
}

// Sightings is the group's sighting count: the truncated legacy sightings plus
// the distinct (unit, day) pairs. Every count of sightings goes through it.
func (g *ClaimGroup) Sightings() int {
	n := g.Tr
	for _, u := range g.U {
		n += unitDays(u).count()
	}
	return n
}

// LastDay is the latest day the group was seen ("" when it has none).
func (g *ClaimGroup) LastDay() string {
	has := false
	best := 0
	singleDayStr := ""
	for _, u := range g.U {
		for _, x := range u.X {
			lo, hi, ok := claimDaysBounds(x.D)
			if !ok {
				continue
			}
			if !has || hi > best {
				has = true
				best = hi
				if lo == hi && len(x.D) >= 10 {
					singleDayStr = x.D[:10]
				} else {
					singleDayStr = ""
				}
			}
		}
	}
	if !has {
		return ""
	}
	if singleDayStr != "" {
		return singleDayStr
	}
	return claimDayOf(best)
}

// FirstDay is the earliest day the group was seen ("" when it has none).
func (g *ClaimGroup) FirstDay() string {
	has := false
	best := 0
	bestStr := ""
	for _, u := range g.U {
		for _, x := range u.X {
			lo, _, ok := claimDaysBounds(x.D)
			if !ok {
				continue
			}
			if !has || lo < best {
				has = true
				best = lo
				if len(x.D) >= 10 {
					bestStr = x.D[:10]
				} else {
					bestStr = ""
				}
			}
		}
	}
	if !has {
		return ""
	}
	if bestStr != "" {
		return bestStr
	}
	return claimDayOf(best)
}

// CoordDays are the first and last days coordinate i was seen ("" when none).
func (g *ClaimGroup) CoordDays(i int) (string, string) {
	has := false
	minD, maxD := 0, 0
	minStr, maxStr := "", ""
	for _, u := range g.U {
		for _, x := range u.X {
			if x.I != i {
				continue
			}
			lo, hi, ok := claimDaysBounds(x.D)
			if !ok {
				continue
			}
			if !has {
				has = true
				minD, maxD = lo, hi
				if len(x.D) >= 10 {
					minStr = x.D[:10]
					if lo == hi {
						maxStr = minStr
					}
				}
				continue
			}
			if lo < minD {
				minD = lo
				if len(x.D) >= 10 {
					minStr = x.D[:10]
				} else {
					minStr = ""
				}
			}
			if hi > maxD {
				maxD = hi
				if lo == hi && len(x.D) >= 10 {
					maxStr = x.D[:10]
				} else {
					maxStr = ""
				}
			}
		}
	}
	if !has {
		return "", ""
	}
	if minStr == "" {
		minStr = claimDayOf(minD)
	}
	if maxD == minD {
		return minStr, minStr
	}
	if maxStr == "" {
		maxStr = claimDayOf(maxD)
	}
	return minStr, maxStr
}

// ChangeDay is the earliest day a sighting of the group carried the change
// mark ("" when none did).
func (g *ClaimGroup) ChangeDay() string {
	has := false
	best := 0
	bestStr := ""
	for _, u := range g.U {
		if u.C == "" {
			continue
		}
		lo, _, ok := claimDaysBounds(u.C)
		if !ok {
			continue
		}
		if !has || lo < best {
			has = true
			best = lo
			if len(u.C) >= 10 {
				bestStr = u.C[:10]
			} else {
				bestStr = ""
			}
		}
	}
	if !has {
		return ""
	}
	if bestStr != "" {
		return bestStr
	}
	return claimDayOf(best)
}

func minDay(a, b string) string {
	switch {
	case a == "":
		return b
	case b == "":
		return a
	case b < a:
		return b
	}
	return a
}

// claimOpenLess reports whether opening texts a sort before b (situation,
// exception, then the joined names).
func claimOpenLess(aSN []string, aSit, aExc string, bSN []string, bSit, bExc string) bool {
	ka := aSit + "\x1f" + aExc + "\x1f" + strings.Join(aSN, "\x1e")
	kb := bSit + "\x1f" + bExc + "\x1f" + strings.Join(bSN, "\x1e")
	return ka < kb
}

func cloneNames(sn []string) []string {
	if len(sn) == 0 {
		return nil
	}
	return append([]string(nil), sn...)
}

// ensureCoord returns the index of coordinate c, inserting it in sort order
// and renumbering the units' indexes when it is new.
func (g *ClaimGroup) ensureCoord(c ClaimCoord) int {
	key := claimCoordSortKey(c)
	i := sort.Search(len(g.P), func(i int) bool { return claimCoordSortKey(g.P[i]) >= key })
	if i < len(g.P) && claimCoordSortKey(g.P[i]) == key {
		return i
	}
	g.P = append(g.P, ClaimCoord{})
	copy(g.P[i+1:], g.P[i:])
	g.P[i] = c
	for ui := range g.U {
		for xi := range g.U[ui].X {
			if g.U[ui].X[xi].I >= i {
				g.U[ui].X[xi].I++
			}
		}
	}
	return i
}

// ensureUnit returns the index of unit ref, inserting it in sort order.
func (g *ClaimGroup) ensureUnit(ref string) int {
	i := sort.Search(len(g.U), func(i int) bool { return g.U[i].R >= ref })
	if i == len(g.U) || g.U[i].R != ref {
		g.U = append(g.U, ClaimUnit{})
		copy(g.U[i+1:], g.U[i:])
		g.U[i] = ClaimUnit{R: ref, X: []ClaimUnitCoord{}}
	}
	return i
}

// addUnitDays adds days to unit ui at coordinate ci.
func (g *ClaimGroup) addUnitDays(ui, ci int, d claimDays) {
	u := &g.U[ui]
	xi := sort.Search(len(u.X), func(i int) bool { return u.X[i].I >= ci })
	if xi == len(u.X) || u.X[xi].I != ci {
		u.X = append(u.X, ClaimUnitCoord{})
		copy(u.X[xi+1:], u.X[xi:])
		u.X[xi] = ClaimUnitCoord{I: ci}
	}
	u.X[xi].D = mustClaimDays(u.X[xi].D).union(d).encode()
}

// addSighting inserts one sighting of unit ref on day at the coordinates rows.
func (g *ClaimGroup) addSighting(ref string, day int, chg bool, rows []ClaimCoord) {
	ui := g.ensureUnit(ref)
	one := claimDays{{day, day}}
	for _, r := range rows {
		ci := g.ensureCoord(cleanClaimCoord(r))
		g.addUnitDays(ui, ci, one)
	}
	if chg {
		g.U[ui].C = mustClaimDays(g.U[ui].C).add(day).encode()
	}
}

// claimWritable checks a store before a write.
func claimWritable(c *Claims) error {
	if c == nil {
		return ErrClaimsNil
	}
	if c.V < 1 || c.V > ClaimsVersion {
		return ErrClaimsVersion
	}
	return nil
}

// cleanObs trims the unit and cuts the days to their date.
func cleanObs(o ClaimObs) ClaimObs {
	o.R, o.Day, o.Cg = strings.TrimSpace(o.R), claimDay(o.Day), claimDay(o.Cg)
	return o
}

// Observe applies one sighting and returns the patch that replays it (the
// sighting with its unit and days cleaned): the opening fields are dropped
// when the group exists and its opening texts already sort first.
//
// Writes are set insertions: observing the same sighting again changes
// nothing, and the order of observations does not matter.
func (c *Claims) Observe(o ClaimObs) (ClaimObs, error) {
	if err := claimWritable(c); err != nil {
		return ClaimObs{}, err
	}
	o = cleanObs(o)
	if g := c.Group(o.G); g != nil && !claimOpenLess(o.SN, o.Sit, o.Exc, g.SN, g.Sit, g.Exc) {
		o.K, o.SN, o.Sit, o.Exc = nil, nil, "", ""
	}
	if err := c.Apply(o); err != nil {
		return ClaimObs{}, err
	}
	return o, nil
}

// Apply replays one sighting patch (a set insertion, see Observe). The unit
// is trimmed and the days cut to their date before they are stored; the day
// must be a calendar day, and a change day, when present, is that day.
func (c *Claims) Apply(o ClaimObs) error {
	if err := claimWritable(c); err != nil {
		return err
	}
	o = cleanObs(o)
	if o.R == "" || o.Day == "" || len(o.Rows) == 0 {
		return errors.New("claims: incomplete observation patch")
	}
	day, ok := claimDayNum(o.Day)
	if !ok {
		return errors.New("claims: observation day is not a calendar day")
	}
	if o.Cg != "" && o.Cg != o.Day {
		return errors.New("claims: change day differs from the observation day")
	}
	if o.K != nil {
		if nk, _, err := NormalizeClaimKey(*o.K, ""); err != nil || ClaimGroupID(nk) != o.G {
			return fmt.Errorf("claims: patch key for %s is not a normalized key in its domain", o.G)
		}
		if id := ClaimGroupID(*o.K); id != o.G {
			return fmt.Errorf("claims: key hashes to %s, patch names %s", id, o.G)
		}
	}
	g := c.Group(o.G)
	if g == nil {
		if o.K == nil {
			return fmt.Errorf("claims: patch for unknown group %s carries no key", o.G)
		}
		ng := ClaimGroup{ID: o.G, K: cloneClaimKey(*o.K), SN: cloneNames(o.SN), Sit: o.Sit, Exc: o.Exc, P: []ClaimCoord{}, U: []ClaimUnit{}}
		i := sort.Search(len(c.G), func(i int) bool { return c.G[i].ID >= o.G })
		c.G = append(c.G, ClaimGroup{})
		copy(c.G[i+1:], c.G[i:])
		c.G[i] = ng
		g = &c.G[i]
	} else if o.K != nil && claimOpenLess(o.SN, o.Sit, o.Exc, g.SN, g.Sit, g.Exc) {
		g.SN, g.Sit, g.Exc = cloneNames(o.SN), o.Sit, o.Exc
	}
	g.addSighting(o.R, day, o.Cg != "", o.Rows)
	return nil
}

// ForgetUnit removes every trace of one unit: its days leave the coordinates
// they touched, coordinates no unit points at are dropped, and a group with no
// unit and no truncated sighting is deleted. A legacy group that loses a
// sighting is marked degraded. It equals ForgetDay for each of the unit's days.
func (c *Claims) ForgetUnit(unit string) (bool, error) {
	return c.forget(strings.TrimSpace(unit), 0, false)
}

// ForgetDay removes one day of one unit in every group: from each of the
// unit's coordinate day sets and from its change days. A unit, coordinate or
// group left empty is removed as by ForgetUnit.
func (c *Claims) ForgetDay(unit, day string) (bool, error) {
	n, ok := claimDayNum(claimDay(day))
	if !ok {
		return false, errors.New("claims: forget day is not a calendar day")
	}
	return c.forget(strings.TrimSpace(unit), n, true)
}

func (c *Claims) forget(unit string, day int, oneDay bool) (bool, error) {
	if c == nil {
		return false, nil
	}
	if c.V < 1 || c.V > ClaimsVersion {
		return false, ErrClaimsVersion
	}
	changed := false
	kept := c.G[:0]
	for _, g := range c.G {
		ui := sort.Search(len(g.U), func(i int) bool { return g.U[i].R >= unit })
		if ui == len(g.U) || g.U[ui].R != unit {
			kept = append(kept, g)
			continue
		}
		touched := false
		if oneDay {
			u := g.U[ui]
			nx := make([]ClaimUnitCoord, 0, len(u.X))
			for _, x := range u.X {
				d := mustClaimDays(x.D)
				if d.has(day) {
					touched = true
					d = d.remove(day)
				}
				if len(d) > 0 {
					nx = append(nx, ClaimUnitCoord{I: x.I, D: d.encode()})
				}
			}
			if cd := mustClaimDays(u.C); cd.has(day) {
				touched = true
				u.C = cd.remove(day).encode()
			}
			u.X = nx
			if len(nx) == 0 {
				g.U = append(g.U[:ui:ui], g.U[ui+1:]...)
			} else {
				g.U[ui] = u
			}
		} else {
			touched = true
			g.U = append(g.U[:ui:ui], g.U[ui+1:]...)
		}
		if !touched {
			kept = append(kept, g)
			continue
		}
		changed = true
		g = compactGroup(g)
		if g.K.Ss == ClaimLegacy {
			g.Dg = true
		}
		if len(g.U) == 0 && g.Tr == 0 {
			continue
		}
		kept = append(kept, g)
	}
	c.G = kept
	return changed, nil
}

// compactGroup drops the coordinates no unit points at and renumbers the
// units' indexes (the coordinates keep their order).
func compactGroup(g ClaimGroup) ClaimGroup {
	used := make([]bool, len(g.P))
	for _, u := range g.U {
		for _, x := range u.X {
			if x.I >= 0 && x.I < len(used) {
				used[x.I] = true
			}
		}
	}
	remap := make([]int, len(g.P))
	np := make([]ClaimCoord, 0, len(g.P))
	for i, p := range g.P {
		if !used[i] {
			remap[i] = -1
			continue
		}
		remap[i] = len(np)
		np = append(np, p)
	}
	for ui := range g.U {
		u := &g.U[ui]
		nx := make([]ClaimUnitCoord, 0, len(u.X))
		for _, x := range u.X {
			if x.I < 0 || x.I >= len(remap) || remap[x.I] < 0 {
				continue
			}
			nx = append(nx, ClaimUnitCoord{I: remap[x.I], D: x.D})
		}
		u.X = nx
	}
	g.P = np
	return g
}

func cloneGroup(g ClaimGroup) ClaimGroup {
	out := g
	out.K = cloneClaimKey(g.K)
	out.SN = cloneNames(g.SN)
	out.P = append([]ClaimCoord{}, g.P...)
	out.U = make([]ClaimUnit, len(g.U))
	for i, u := range g.U {
		out.U[i] = u
		out.U[i].X = append([]ClaimUnitCoord{}, u.X...)
	}
	return out
}

func cloneClaimKey(k ClaimKey) ClaimKey {
	out := k
	if k.Sc != nil {
		out.Sc = append([]ClaimScope{}, k.Sc...)
	}
	if k.To != nil {
		out.To = append([]string{}, k.To...)
	}
	if k.T != nil {
		t := *k.T
		out.T = &t
	}
	return out
}

// Clone returns a deep copy.
func (c *Claims) Clone() *Claims {
	if c == nil {
		return nil
	}
	out := &Claims{V: c.V, Seen: c.Seen, G: make([]ClaimGroup, len(c.G))}
	for i, g := range c.G {
		out.G[i] = cloneGroup(g)
	}
	return out
}

// MergeClaims unions two stores (dedup merge of two entries). Groups merge by
// id; within a group coordinates and units are unioned and each unit's day
// sets are unioned per coordinate, the opening texts that sort first win, Tr
// keeps the larger value and Dg is or-ed. The merge is idempotent, commutative
// and associative. Groups are never compared or folded across ids. The
// result's Seen is empty (the caller sets it for the merged entry) unless
// either store was rejected.
func MergeClaims(a, b *Claims) (*Claims, error) {
	for _, c := range []*Claims{a, b} {
		if c == nil {
			continue
		}
		if c.V < 1 || c.V > ClaimsVersion {
			return nil, fmt.Errorf("%w: cannot merge version %d", ErrClaimsVersion, c.V)
		}
	}
	out := NewClaims()
	if a != nil {
		out = a.Clone()
		out.V = ClaimsVersion
		if out.G == nil {
			out.G = []ClaimGroup{}
		}
	}
	out.Seen = ""
	if a.Rejected() || b.Rejected() {
		out.Seen = ClaimsSeenRejected
	}
	if b == nil {
		return out, nil
	}
	for _, bg := range b.G {
		g := out.Group(bg.ID)
		if g == nil {
			ng := cloneGroup(bg)
			i := sort.Search(len(out.G), func(i int) bool { return out.G[i].ID >= bg.ID })
			out.G = append(out.G, ClaimGroup{})
			copy(out.G[i+1:], out.G[i:])
			out.G[i] = ng
			continue
		}
		mergeGroupInto(g, bg)
	}
	return out, nil
}

func mergeGroupInto(g *ClaimGroup, b ClaimGroup) {
	if claimOpenLess(b.SN, b.Sit, b.Exc, g.SN, g.Sit, g.Exc) {
		g.SN, g.Sit, g.Exc = cloneNames(b.SN), b.Sit, b.Exc
	}
	for _, bu := range b.U {
		ui := g.ensureUnit(bu.R)
		for _, x := range bu.X {
			if x.I < 0 || x.I >= len(b.P) {
				continue
			}
			ci := g.ensureCoord(cleanClaimCoord(b.P[x.I]))
			ui = g.ensureUnit(bu.R)
			g.addUnitDays(ui, ci, mustClaimDays(x.D))
		}
		if c := mustClaimDays(bu.C); len(c) > 0 {
			g.U[ui].C = mustClaimDays(g.U[ui].C).union(c).encode()
		}
	}
	if b.Tr > g.Tr {
		g.Tr = b.Tr
	}
	g.Dg = g.Dg || b.Dg
}

// claimGroupWellFormed is the integrity check of one stored group: the key is
// a normalized key in its domain and hashes to the id; coordinates are clean,
// strictly sorted and each one is pointed at; units are strictly sorted by a
// non-empty reference, each with at least one coordinate, coordinate indexes
// strictly ascending and in range, every day set non-empty and in its unique
// form, and the change days a subset of the unit's days; Tr is not negative.
func claimGroupWellFormed(g ClaimGroup) bool {
	nk, _, err := NormalizeClaimKey(g.K, "")
	if err != nil {
		return false
	}
	if !claimKeyEqual(nk, g.K) {
		if ClaimGroupID(nk) != g.ID || g.ID != ClaimGroupID(g.K) {
			return false
		}
	} else if ClaimGroupID(nk) != g.ID {
		return false
	}
	if g.Tr < 0 {
		return false
	}
	for i, p := range g.P {
		if cleanClaimCoord(p) != p {
			return false
		}
		if i > 0 && claimCoordSortKey(g.P[i-1]) >= claimCoordSortKey(p) {
			return false
		}
	}
	used := make([]bool, len(g.P))
	for i, u := range g.U {
		if u.R == "" || strings.TrimSpace(u.R) != u.R || len(u.X) == 0 {
			return false
		}
		if i > 0 && g.U[i-1].R >= u.R {
			return false
		}
		var all claimDays
		for j, x := range u.X {
			if x.I < 0 || x.I >= len(g.P) || (j > 0 && u.X[j-1].I >= x.I) {
				return false
			}
			d, ok := decodeClaimDays(x.D)
			if !ok || len(d) == 0 {
				return false
			}
			used[x.I] = true
			all = all.union(d)
		}
		c, ok := decodeClaimDays(u.C)
		if !ok || !c.subsetOf(all) {
			return false
		}
	}
	for _, ok := range used {
		if !ok {
			return false
		}
	}
	return true
}

// ClaimBornRowsOnly reports whether every evidence row of an entry comes from
// the birth channel born: an about-me row has a unit ref under
// "about/" (or no ref and source S7), a first-run answer a ref under
// "onboarding/", a seed row a ref under "seed/" (or no ref and source "seed").
// History-era rows are judged the same way: a history row passes only when it
// is itself from the channel. It answers false for an entry without rows,
// when a row's channel cannot be told, and for an unknown channel, so a merged
// entry whose global may have come from a behaviour row never reads as a
// channel global.
func ClaimBornRowsOnly(born string, ev []Evidence) bool {
	if len(ev) == 0 {
		return false
	}
	for _, e := range ev {
		if !claimRowFromBorn(born, e) {
			return false
		}
	}
	return true
}

func claimRowFromBorn(born string, e Evidence) bool {
	ref := strings.ToLower(strings.TrimSpace(e.Ref))
	src := strings.TrimSpace(e.Source)
	switch born {
	case ClaimBornAboutMe:
		return strings.HasPrefix(ref, "about/") || (ref == "" && strings.EqualFold(src, SrcAbout))
	case ClaimBornOnboarding:
		return strings.HasPrefix(ref, "onboarding/")
	case ClaimBornSeedConfirmed, ClaimBornSeedOther:
		return strings.HasPrefix(ref, "seed/") || (ref == "" && strings.EqualFold(src, "seed"))
	}
	return false
}

// LegacyClaims freezes an entry's entry-level fields into one legacy group
// born is the host's raw birth channel (one of the ClaimBorn* values,
// computed by the caller); it is written only when ClaimBornRowsOnly holds for
// the entry's evidence, no sighting was truncated and no row was skipped for a
// missing unit or calendar day. The result's Seen digests the entry's evidence. Entry.Count
// supplies the truncated sighting count.
func LegacyClaims(e *Entry, born string) (*Claims, error) {
	if e == nil {
		return nil, errors.New("claims: nil entry")
	}
	return LegacyClaimsWithEvidence(e, e.Evidence, born)
}

// LegacyClaimsWithEvidence is the lazy-evidence-aware equivalent of LegacyClaims.
func LegacyClaimsWithEvidence(e *Entry, evs []Evidence, born string) (*Claims, error) {
	if e == nil {
		return nil, errors.New("claims: nil entry")
	}
	raw := ClaimKey{Ss: ClaimLegacy}
	for _, s := range e.Scopes {
		raw.Sc = append(raw.Sc, ClaimScope{K: s.Kind, N: s.Name})
	}
	if e.Leverage != nil {
		raw.R = e.Leverage.Reach
	}
	t := ClaimTime{}
	if e.Vt != nil {
		t.F, t.U = e.Vt.F, e.Vt.T
	} else {
		t.F, t.U = e.ValidFrom, e.ValidTo
	}
	if e.Leverage != nil {
		t.H = e.Leverage.Horizon
	}
	raw.T = &t
	raw.C = ClaimCond(e.Situation, e.Exception)

	firstDay := ""
	for _, ev := range evs {
		firstDay = minDay(firstDay, claimDay(ev.Day))
	}
	k, names, err := NormalizeClaimKey(raw, firstDay)
	if err != nil {
		// A legacy date outside the domain is not guessed; the caller reads
		// the entry's own fields as before.
		return nil, err
	}

	g := ClaimGroup{SN: cloneNames(names), Sit: e.Situation, Exc: e.Exception, P: []ClaimCoord{}, U: []ClaimUnit{}}
	liveDays := map[string]bool{}
	hasLiveRow := false
	allBorn := ClaimBornRowsOnly(born, evs)
	skipped := false
	for _, ev := range evs {
		isHistory := strings.TrimSpace(ev.Era) == EraHistory
		if !isHistory {
			hasLiveRow = true
		}
		ref := strings.TrimSpace(ev.Ref)
		day := claimDay(ev.Day)
		dn, okDay := claimDayNum(day)
		if ref == "" || !okDay {
			// A row without a unit or a calendar day cannot be held by a
			// unit. Whatever its era, the group cannot prove it saw every
			// sighting, so it keeps no channel.
			skipped = true
			continue
		}
		if !isHistory {
			liveDays[ref+"\x1f"+day] = true
		}
		row := cleanClaimCoord(ClaimCoord{
			S: ev.Source, Sp: ev.Space, Ws: ev.Workspace,
			Cls: string(ev.SessionClass), Au: string(ev.Authority), Ro: ev.Role, Era: ev.Era,
		})
		row.RK = ClaimRefKind(ref)
		if (row.Sp == "" && row.Ws == "") || k.R == ReachOneOff {
			row.T = ref
		}
		g.addSighting(ref, dn, ev.Chg, []ClaimCoord{row})
	}
	// Count holds the live (non-history) sightings only (curate's
	// HistoryFreeOccurrences), so only live unit-days answer for it: a history
	// row never hides a truncated live sighting. Pure history-lane entries whose
	// legacy Count was populated from history evidence rows (Count <= len(Evidence))
	// must not be mistaken for truncated live sightings (Tr), while any entry with
	// Count > len(Evidence) (including entries carrying history markers whose live
	// rows were pruned) keeps its truncated live sighting count in Tr.
	allHistory := len(evs) > 0 && !hasLiveRow
	historyOnlyCount := allHistory && e.Count <= len(evs)
	if sum := len(liveDays); !historyOnlyCount && e.Count > sum {
		g.Tr = e.Count - sum
	}
	if allBorn && g.Tr == 0 && !skipped {
		k.B = born
		k, _, _ = NormalizeClaimKey(k, firstDay)
	} else {
		k.B = ""
	}
	g.K = k
	g.ID = ClaimGroupID(k)
	return &Claims{V: ClaimsVersion, Seen: ClaimsSeenDigest(evs), G: []ClaimGroup{g}}, nil
}
