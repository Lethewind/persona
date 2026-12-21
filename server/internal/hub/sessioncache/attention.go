package sessioncache

import (
	"bytes"
	"encoding/json"
	"encoding/json/jsontext"
	"io"
	"strings"
	"sync"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// A manager may have already translated the node's reason into the account
// language. Accept only exact renderings of the two first-message notices.
var eligibilityKeys = sync.OnceValue(func() map[string]string {
	keys := make(map[string]string)
	for _, lang := range i18n.Langs {
		for _, key := range []string{"rpc-errors.agy_eligibility", "hub-transcript_text.agy_first_eligibility"} {
			keys[i18n.T(lang, key)] = key
		}
	}
	return keys
})

// AttentionReason translates a known notice for the current reader.
func AttentionReason(lang i18n.Lang, reason string) string {
	if reason != "" {
		if key, ok := eligibilityKeys()[reason]; ok {
			return i18n.T(lang, key)
		}
	}
	return reason
}

// AttentionChanged reports whether a new client locale needs a fresh snapshot.
func AttentionChanged(rows []proto.Session, before, after i18n.Lang) bool {
	for i := range rows {
		reason := rows[i].AttentionReason
		if reason != "" && AttentionReason(before, reason) != AttentionReason(after, reason) {
			return true
		}
	}
	return false
}

// LocalizePage updates only the page's own row slots. The frozen index and
// history cursor still refer to the original bytes.
func LocalizePage(lang i18n.Lang, rows []any) {
	for i, row := range rows {
		if raw, ok := row.(json.RawMessage); ok && bytes.Contains(raw, attentionField) {
			if localized := localizeAttention(lang, raw, false); localized != nil {
				rows[i] = json.RawMessage(localized)
			}
		}
	}
}

var attentionField = []byte(`"attention_reason"`)

// AttentionFrames shares a projection within one broadcast, after compatibility
// projection and delta comparison. Each input slice stays immutable.
type AttentionFrames struct {
	cache map[attentionFrame][]byte
}

type attentionFrame struct {
	start *byte
	size  int
	lang  i18n.Lang
}

// For returns a full list or delta in the reader's language. Ordinary payloads
// require no parsing. Different delta baselines can have different upserts.
func (f *AttentionFrames) For(lang i18n.Lang, frame []byte) []byte {
	if !bytes.Contains(frame, attentionField) {
		return frame
	}
	k := attentionFrame{&frame[0], len(frame), lang}
	if out, ok := f.cache[k]; ok {
		return out
	}
	out := localizeAttention(lang, frame, true)
	if out == nil {
		out = frame
	}
	if f.cache == nil {
		f.cache = make(map[attentionFrame][]byte)
	}
	f.cache[k] = out
	return out
}

// Patch only a direct field of a session row. Leave nested tool payloads,
// user-authored text, unknown fields and the order of the encoding untouched.
// A nil result means that the caller should reuse the original bytes.
func localizeAttention(lang i18n.Lang, raw []byte, frame bool) []byte {
	d := jsontext.NewDecoder(bytes.NewReader(raw))
	var out []byte
	last := 0
	for {
		tok, err := d.ReadToken()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil
		}
		if tok.Kind() != '"' || tok.String() != "attention_reason" {
			continue
		}
		depth := d.StackDepth()
		kind, n := d.StackIndex(depth)
		if kind != '{' || n%2 == 0 {
			continue
		}
		if frame {
			if depth != 3 {
				continue
			}
			array, _ := d.StackIndex(2)
			path := string(d.StackPointer())
			if array != '[' || !(strings.HasPrefix(path, "/sessions/") || strings.HasPrefix(path, "/upsert/")) {
				continue
			}
		} else if depth != 1 {
			continue
		}
		value, err := d.ReadValue()
		if err != nil {
			return nil
		}
		var reason string
		if json.Unmarshal(value, &reason) != nil {
			continue
		}
		localized := AttentionReason(lang, reason)
		if localized == reason {
			continue
		}
		end := int(d.InputOffset())
		if out == nil {
			out = make([]byte, 0, len(raw))
		}
		out = append(out, raw[last:end-len(value)]...)
		encoded, _ := json.Marshal(localized)
		out = append(out, encoded...)
		last = end
	}
	if out == nil {
		return nil
	}
	return append(out, raw[last:]...)
}
