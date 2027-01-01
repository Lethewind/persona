package proto

import (
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"regexp"
	"slices"
	"strings"
	"sync"
)

// IsAgySignInRefusal accepts the code sent by older Antigravity nodes during rolling upgrades.
func IsAgySignInRefusal(code string) bool {
	return code == CodeAgyNotLoggedIn || code == "auth_required"
}

var signInLauncherName = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9@._-]{0,63}$`)
})

// SignInLauncher returns the first plain profile identifier, excluding paths and raw provider diagnostics.
func SignInLauncher(names ...string) string {
	for _, name := range names {
		if name = strings.TrimSpace(name); name != "" && signInLauncherName().MatchString(name) {
			return name
		}
	}
	return ""
}

// sessionJSON avoids recursion into Session's custom codec.
type sessionJSON Session

// Embed by pointer to avoid copying the row. A nil hierarchy writes nothing.
type sessionWire struct {
	*sessionJSON
	*SessionHierarchy
	// CurrentSummary is derived from the row while encoding: it is not stored on Session and costs the row no size.
	CurrentSummary string `json:"current_summary,omitempty"`
}

// wireOf is s as sent (sessionWire).
func wireOf(s *sessionJSON) *sessionWire {
	return &sessionWire{sessionJSON: s, SessionHierarchy: s.Hierarchy,
		CurrentSummary: currentSummary((*Session)(s))}
}

func (s Session) MarshalJSON() ([]byte, error) {
	if b, ok := appendSession(make([]byte, 0, 1024), &s); ok {
		return b, nil
	}
	return json.Marshal(wireOf((*sessionJSON)(&s)))
}

// MarshalJSONTo writes MarshalJSON's bytes straight into the encoder that asked: the hub encodes every session of a
// list on each push, and MarshalJSON's bytes were then checked and copied again by that encoder. On a pointer, so the
// session is not copied either; encoding/json calls it for an addressable session (a pointer, a slice element) and
// MarshalJSON for the rest. Encoded with encoding/json's options, as MarshalJSON is, so an encoder that does not
// escape HTML still gets it escaped; the caller's indentation applies, as it did to MarshalJSON's output. Its bytes are
// appendSession's when the encoder writes them as they are (writesRawAsIs), as encoding/json's encoders do.
func (s *Session) MarshalJSONTo(enc *jsontext.Encoder) error {
	if writesRawAsIs(enc.Options()) {
		buf := sessionScratch.Get().(*[]byte)
		defer sessionScratch.Put(buf)
		if b, ok := appendSession((*buf)[:0], s); ok {
			if cap(b) <= 64<<10 { // a rare huge session's buffer is not kept
				*buf = b
			}
			return enc.WriteValue(b)
		}
	}
	return jsonv2.MarshalEncode(enc, wireOf((*sessionJSON)(s)), json.DefaultOptionsV1())
}

// sessionScratch holds the buffers MarshalJSONTo writes a session into before the encoder copies it. Not the encoder's
// AvailableBuffer: that is sized by the values the encoder wrote since it was reset, and encoding/json resets its
// pooled encoder for each value, so a session would often regrow it.
var sessionScratch = sync.Pool{New: func() any { return new([]byte) }}

// writesRawAsIs reports whether an encoder with these options writes appendSession's bytes as the reflect encoder
// would have written the session: it keeps escapes as written (another one would turn them back into characters), keeps
// keys in their order and numbers as they are, and has no marshalers of the caller's own (the reflect encoder would
// call them on the session's fields). Its whitespace applies to both alike. encoding/json's encoders are such.
func writesRawAsIs(o jsonv2.Options) bool {
	raw, _ := jsonv2.GetOption(o, jsontext.PreserveRawStrings)
	reorder, _ := jsonv2.GetOption(o, jsontext.ReorderRawObjects)
	ints, _ := jsonv2.GetOption(o, jsontext.CanonicalizeRawInts)
	floats, _ := jsonv2.GetOption(o, jsontext.CanonicalizeRawFloats)
	marshalers, _ := jsonv2.GetOption(o, jsonv2.WithMarshalers)
	return raw && !reorder && !ints && !floats && marshalers == nil
}

// Keep the last occurrence of the source flag. A missing or null flag leaves
// an existing row unchanged, even when it follows a boolean in the same object.
type sessionWireIn struct {
	*sessionJSON
	*SessionHierarchy
	Started startedKey `json:"started_by_persona"`
}

// Decode the last source value without allocating a pointer per session.
// Keep malformed values only until we know whether a later key supersedes them.
type startedKey struct {
	kind  jsontext.Kind
	other []byte
}

func (k *startedKey) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	val, err := dec.ReadValue()
	if err != nil {
		return err
	}
	*k = startedKey{kind: val.Kind()} // the last of a repeated key counts
	if k.kind != 't' && k.kind != 'f' && k.kind != 'n' {
		k.other = slices.Clone(val)
	}
	return nil
}

// UnmarshalJSONFrom decodes a session straight from the caller's decoder, into the session itself: the hub and the
// manager decode every session of every list a node or a manager sends. UnmarshalJSON, which encoding/json called
// before, got each session's bytes read out, then decoded them again into a copy of the session. Decoded with
// encoding/json's options, as UnmarshalJSON was; a session that fails to decode is left as it was, as before (its
// error names the field's whole path now).
func (s *Session) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	was := *s
	if p := s.SessionPending; p != nil {
		// Decode into copies so merging a row cannot change another copy of it.
		cp := *p
		if p.PendingPermissionMode != nil {
			mode := *p.PendingPermissionMode
			cp.PendingPermissionMode = &mode
		}
		if p.PendingSwitch != nil {
			sw := *p.PendingSwitch
			cp.PendingSwitch = &sw
		}
		if p.PendingModel != nil {
			model := *p.PendingModel
			cp.PendingModel = &model
		}
		s.SessionPending = &cp
	}
	in := sessionWireIn{sessionJSON: (*sessionJSON)(s)}
	if s.Hierarchy != nil {
		h := s.deepHierarchy() // decoded into a copy: the one s holds is shared with its other copies
		in.SessionHierarchy = &h
	}
	if err := jsonv2.UnmarshalDecode(dec, &in, json.DefaultOptionsV1()); err != nil {
		*s = was
		return err
	}
	if s.Hierarchy = in.SessionHierarchy; s.Hierarchy != nil && s.Hierarchy.empty() {
		s.Hierarchy = nil
	}
	if p := s.SessionPending; p != nil && *p == (SessionPending{}) {
		s.SessionPending = nil
	}
	key := in.Started
	switch key.kind {
	case 0, 'n': // absent or null: left as it was
	case 't', 'f':
		s.StartedByPersona = key.kind == 't'
	default:
		if err := json.Unmarshal(key.other, &s.StartedByPersona); err != nil {
			*s = was
			return err
		}
	}
	return nil
}

func (s *Session) UnmarshalJSON(data []byte) error {
	return jsonv2.Unmarshal(data, s, json.DefaultOptionsV1())
}

// Only the managed-launcher enum is projected; focus-source IDs and arbitrary
// extension source strings do not pass through this adapter.
const legacyLauncherSource = "jarvis"

// legacyMCPServer is the Persona MCP server's former name: a tool an older node or Agent still calls through it is
// mcp__<legacyMCPServer>__<tool> (compat.MCPServer is the same name; proto cannot import compat).
const legacyMCPServer = "jarvis"

// Managed launcher source is a wire enum, independent of the MCP namespace.
func CanonicalLauncherSource(value string) string {
	if value == legacyLauncherSource {
		return "persona"
	}
	return value
}
func LegacyLauncherSource(value string) string {
	if value == "persona" {
		return legacyLauncherSource
	}
	return value
}

// LauncherEnvelope is an explicit transport projection. Launcher itself has no
// JSON methods: embedding it must not hide health, agent-type or other siblings.
type LauncherEnvelope Launcher

func (v LauncherEnvelope) MarshalJSON() ([]byte, error) {
	copy := Launcher(v)
	copy.Source = LegacyLauncherSource(copy.Source)
	return json.Marshal(copy)
}
func (v *LauncherEnvelope) UnmarshalJSON(raw []byte) error {
	copy := Launcher(*v)
	if err := json.Unmarshal(raw, &copy); err != nil {
		return err
	}
	copy.Source = CanonicalLauncherSource(copy.Source)
	*v = LauncherEnvelope(copy)
	return nil
}
