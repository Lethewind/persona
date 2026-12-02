package botcard

import (
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// The parts every card is drawn with (docs/extensions/bots.md "Cards"): the header's color is the state, its
// title the matter in one line, its subtitle who or where and its tags the card's kind; the body opens with the point,
// then one line of small facts (Meta), the details folded (Panel); one row of actions — one primary, at most two more,
// the rest in a "more" menu (Overflow); a press that cannot be taken back asks first (Confirm); a list is rows that are
// pressed whole (Row). Card JSON 2.0 refuses a card for one field it does not know, so only documented ones are used.

// headerTagsMost is how many tags Feishu shows on a header.
const headerTagsMost = 3

// Subtitle puts a line under the title: who or where, what the title leaves out. An empty one, or a card without a
// header, changes nothing.
func (c *Card) Subtitle(s string) *Card {
	if s = strings.TrimSpace(s); s != "" && c.Header != nil {
		p := text(clipRunes(oneLine(s), 60))
		c.Header.Subtitle = &p
	}
	return c
}

// Tag adds a tag on the right of the title (Feishu shows the first three; a card without a header has none).
func (c *Card) Tag(label, color string) *Card {
	if label = strings.TrimSpace(label); label == "" || c.Header == nil || len(c.Header.TextTagList) >= headerTagsMost {
		return c
	}
	c.Header.TextTagList = append(c.Header.TextTagList, map[string]any{"tag": "text_tag", "text": text(clipRunes(label, 12)), "color": color})
	return c
}

// InlineTag is a colored tag inside Markdown text (a state at the start of a line).
func InlineTag(label, color string) string {
	return "<text_tag color='" + color + "'>" + EscapeMarkdown(label) + "</text_tag>"
}

// Confirm makes a press ask first, in Feishu's own dialog: for what cannot be taken back (a message sent as the owner,
// a permission that stays). A nil button stays nil.
func Confirm(b Button, title, body string) Button {
	if len(b) == 0 {
		return b
	}
	b["confirm"] = map[string]any{"title": text(title), "text": text(body)}
	return b
}

// TextBtn is a small button of plain text: a way somewhere beside the card's actions, not one of them.
func TextBtn(label string, value map[string]any) Button {
	b := Btn(label, "text", value)
	b["size"] = "small"
	return b
}

// MenuItem is one callback entry of a card's "more" menu: picked, it calls back with the menu's base value merged with
// its own Value. URL actions must NOT be placed in Overflow: in Feishu Card JSON 2.0, component-level callback
// behaviors on an overflow cause Feishu to ignore option-level multi_url and emit dead "_open" callbacks. Use LinkBtn
// or PageBtn (open_url behavior) or Markdown links instead.
type MenuItem struct {
	Label string
	Value map[string]any
}

const (
	// menuKey marks the value of a "more" menu, whose picked entry comes back as action.option and is merged into it
	// when the press is read (CardAction.UnmarshalJSON).
	menuKey = "_menu"
	// menuOpen is the legacy option value from cards sent before URL options were removed from Overflow; kept only so
	// CardAction.UnmarshalJSON still maps presses on already-sent cards to {"a": "nop"}.
	menuOpen = "_open"
)

// Overflow is a callback-only "more" menu, the last column of a row of buttons: base is what every entry calls back
// with, and each entry adds its own Value (sent as the option, Feishu's overflow carrying one string). Nil when no
// entry is left (Buttons leaves it out).
func Overflow(base map[string]any, items ...MenuItem) Button {
	var opts []any
	for _, it := range items {
		if strings.TrimSpace(it.Label) == "" {
			continue
		}
		q := url.Values{}
		for k, v := range it.Value {
			q.Set(k, anyString(v))
		}
		opts = append(opts, map[string]any{"text": text(clipRunes(it.Label, 20)), "value": q.Encode()})
	}
	if len(opts) == 0 {
		return nil
	}
	value := map[string]any{menuKey: "1"}
	for k, v := range base {
		value[k] = v
	}
	return Button{"tag": "overflow", "width": "default", "options": opts, "behaviors": []any{map[string]any{"type": "callback", "value": value}}}
}

// ValidateOverflowActions checks a rendered Feishu Card JSON 2.0 document and returns an error if any overflow element
// carries option-level url/multi_url, legacy "_open" values, or an open_url behavior (especially alongside
// component-level callback behaviors, which Feishu Card JSON 2.0 renders as dead buttons).
func ValidateOverflowActions(cardJSON string) error {
	var root any
	if err := json.Unmarshal([]byte(cardJSON), &root); err != nil {
		return fmt.Errorf("invalid card JSON: %w", err)
	}
	return walkOverflowActions(root)
}

func walkOverflowActions(node any) error {
	switch v := node.(type) {
	case map[string]any:
		if v["tag"] == "overflow" {
			hasCallback := false
			if behs, ok := v["behaviors"].([]any); ok {
				for _, raw := range behs {
					m, ok := raw.(map[string]any)
					if !ok {
						continue
					}
					switch m["type"] {
					case "callback":
						hasCallback = true
					case "open_url":
						return fmt.Errorf("overflow uses open_url behavior; use LinkBtn/PageBtn open_url instead")
					}
				}
			}
			opts, _ := v["options"].([]any)
			for _, raw := range opts {
				o, ok := raw.(map[string]any)
				if !ok {
					continue
				}
				_, hasMultiURL := o["multi_url"]
				_, hasURL := o["url"]
				val, _ := o["value"].(string)
				if hasMultiURL || hasURL || val == menuOpen {
					if hasCallback {
						return fmt.Errorf("overflow combines component-level callback behavior with option url/multi_url/%q", menuOpen)
					}
					return fmt.Errorf("overflow uses option url/multi_url/%q; use LinkBtn/PageBtn open_url instead", menuOpen)
				}
			}
		}
		for _, child := range v {
			if err := walkOverflowActions(child); err != nil {
				return err
			}
		}
	case []any:
		for _, child := range v {
			if err := walkOverflowActions(child); err != nil {
				return err
			}
		}
	}
	return nil
}

// UnmarshalJSON reads a press, a "more" menu's picked entry merged into its value: the hub and the assistant read the
// same event, so both see the press as if it were a button of its own. For backwards-compatibility with already-sent
// legacy cards that put URLs in Overflow, a "_open" option maps to {"a": "nop"}, which nothing acts on.
func (a *CardAction) UnmarshalJSON(b []byte) error {
	type plainAction CardAction
	var p plainAction
	if err := json.Unmarshal(b, &p); err != nil {
		return err
	}
	*a = CardAction(p)
	if a.Action.Value[menuKey] == nil || a.Action.Option == "" {
		return nil
	}
	if a.Action.Option == menuOpen {
		a.Action.Value = map[string]any{"a": "nop"}
		return nil
	}
	q, err := url.ParseQuery(a.Action.Option)
	if err != nil {
		return nil
	}
	v := make(map[string]any, len(a.Action.Value)+len(q))
	for k, x := range a.Action.Value {
		if k != menuKey {
			v[k] = x
		}
	}
	for k := range q {
		v[k] = q.Get(k)
	}
	a.Action.Value = v
	return nil
}

// maxOpenURLLen caps the URL carried in a Feishu open_url button (each button repeats the URL across 4 platform
// fields). Longer URLs stay readable in Markdown prose instead of risking card validation failure or blowing up the
// card JSON byte budget.
const maxOpenURLLen = 2048

// linkOK: u is a whitespace-free http(s) address with a non-empty hostname that can be safely normalized for a
// Feishu open_url button (within maxOpenURLLen).
func linkOK(u string) bool {
	_, ok := normalizeOpenURL(u)
	return ok
}

// normalizeOpenURL validates and normalizes u for Feishu Card JSON 2.0 open_url fields.
// It rejects empty, whitespace/control-containing, non-http(s), hostless, or overly long URLs. In the query string,
// parameter order and valid %XX escapes are preserved (avoiding double-encoding) while unencoded reserved/special
// characters — such as nested "https://" URLs inside a query parameter value — and non-ASCII bytes are percent-encoded.
func normalizeOpenURL(raw string) (string, bool) {
	if raw == "" || len(raw) > maxOpenURLLen*2 {
		return "", false
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] <= 0x20 || raw[i] == 0x7f {
			return "", false
		}
	}
	p, err := url.Parse(raw)
	if err != nil {
		return "", false
	}
	scheme := strings.ToLower(p.Scheme)
	if (scheme != "http" && scheme != "https") || p.Hostname() == "" {
		return "", false
	}

	var b strings.Builder
	b.Grow(len(raw) + 16)
	b.WriteString(scheme)
	b.WriteString("://")
	if p.User != nil {
		b.WriteString(p.User.String())
		b.WriteByte('@')
	}
	b.WriteString(p.Host)

	rawPath := p.RawPath
	if rawPath == "" {
		rawPath = p.EscapedPath()
	}
	if rawPath != "" {
		b.WriteString(percentEncodePreservingEscapes(rawPath, isSafePathByte))
	}

	if p.ForceQuery || p.RawQuery != "" {
		b.WriteByte('?')
		if p.RawQuery != "" {
			b.WriteString(normalizeURLQuery(p.RawQuery))
		}
	}

	if hash := strings.IndexByte(raw, '#'); hash >= 0 {
		b.WriteByte('#')
		b.WriteString(percentEncodePreservingEscapes(raw[hash+1:], isSafeFragmentByte))
	}

	out := b.String()
	if len(out) > maxOpenURLLen {
		return "", false
	}
	p2, err := url.Parse(out)
	if err != nil || (p2.Scheme != "http" && p2.Scheme != "https") || p2.Hostname() == "" {
		return "", false
	}
	return out, true
}

// normalizeURLQuery percent-encodes unsafe characters (including unencoded nested "https://" schemes) in each query
// parameter while preserving parameter order, valueless flags (e.g. "&authuser"), and existing valid %XX escapes.
func normalizeURLQuery(rawQuery string) string {
	segs := strings.Split(rawQuery, "&")
	for i, seg := range segs {
		if eq := strings.IndexByte(seg, '='); eq >= 0 {
			segs[i] = percentEncodePreservingEscapes(seg[:eq], isSafeQueryByte) + "=" +
				percentEncodePreservingEscapes(seg[eq+1:], isSafeQueryByte)
		} else {
			segs[i] = percentEncodePreservingEscapes(seg, isSafeQueryByte)
		}
	}
	return strings.Join(segs, "&")
}

func percentEncodePreservingEscapes(s string, safe func(byte) bool) string {
	const hex = "0123456789ABCDEF"
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '%' && i+2 < len(s) && isHexByte(s[i+1]) && isHexByte(s[i+2]) {
			if b.Len() > 0 {
				b.WriteString(s[i : i+3])
			}
			i += 2
			continue
		}
		if safe(c) {
			if b.Len() > 0 {
				b.WriteByte(c)
			}
			continue
		}
		if b.Len() == 0 {
			b.Grow(len(s) + 16)
			b.WriteString(s[:i])
		}
		b.WriteByte('%')
		b.WriteByte(hex[c>>4])
		b.WriteByte(hex[c&0x0f])
	}
	if b.Len() == 0 {
		return s
	}
	return b.String()
}

func isHexByte(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F'
}

func isUnreservedByte(c byte) bool {
	return c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' ||
		c == '-' || c == '.' || c == '_' || c == '~'
}

func isSafePathByte(c byte) bool {
	if isUnreservedByte(c) {
		return true
	}
	switch c {
	case '/', '!', '$', '&', '\'', '(', ')', '*', '+', ',', ';', '=', ':', '@':
		return true
	}
	return false
}

func isSafeQueryByte(c byte) bool {
	return isUnreservedByte(c) || c == '+'
}

func isSafeFragmentByte(c byte) bool {
	if isUnreservedByte(c) {
		return true
	}
	switch c {
	case '/', '?', '!', '$', '&', '\'', '(', ')', '*', '+', ',', ';', '=', ':', '@':
		return true
	}
	return false
}

// rowContainer is a list row pressed whole: an interactive container around md.
func rowContainer(md string, behavior map[string]any) map[string]any {
	return map[string]any{"tag": "interactive_container", "width": "fill", "height": "auto", "background_style": "default",
		"has_border": true, "border_color": "grey", "corner_radius": "8px", "padding": "8px 12px 8px 12px",
		"behaviors": []any{behavior}, "elements": []any{map[string]any{"tag": "markdown", "content": md}}}
}

// Row adds a list row that calls back with value when pressed anywhere on it.
func (c *Card) Row(value map[string]any, md string) *Card {
	if strings.TrimSpace(md) == "" {
		return c
	}
	c.Body.Elements = append(c.Body.Elements, rowContainer(md, map[string]any{"type": "callback", "value": value}))
	return c
}

// LinkRow adds a list row that opens u when pressed; a link a card cannot take leaves it out.
func (c *Card) LinkRow(u, md string) *Card {
	norm, ok := normalizeOpenURL(u)
	if strings.TrimSpace(md) == "" || !ok {
		return c
	}
	open := map[string]any{"type": "open_url", "default_url": norm, "pc_url": norm, "android_url": norm, "ios_url": norm}
	c.Body.Elements = append(c.Body.Elements, rowContainer(md, open))
	return c
}

// Meta adds one line of small grey facts (who · where · when), the empty ones left out; parts are card Markdown.
func (c *Card) Meta(parts ...string) *Card {
	parts = slices.DeleteFunc(slices.Clone(parts), func(s string) bool { return strings.TrimSpace(s) == "" })
	if len(parts) == 0 {
		return c
	}
	c.Body.Elements = append(c.Body.Elements, map[string]any{"tag": "markdown", "text_size": "notation",
		"content": "<font color='grey'>" + strings.Join(parts, " · ") + "</font>"})
	return c
}

// LocalTime is t in the reader's own zone and language (card Markdown): the clock when it is the same day as now in
// now's zone, the date before it too. "" for a zero time.
func LocalTime(t, now time.Time) string {
	if t.IsZero() {
		return ""
	}
	ms := t.UnixMilli()
	clock := fmt.Sprintf("<local_datetime millisecond='%d' format_type='time'></local_datetime>", ms)
	day := t.In(now.Location())
	if day.Year() == now.Year() && day.YearDay() == now.YearDay() {
		return clock
	}
	return fmt.Sprintf("<local_datetime millisecond='%d' format_type='date_short'></local_datetime> ", ms) + clock
}

// Panel adds a folded panel with a border, title on its header (card Markdown) and md inside, open when expanded.
// A form cannot go inside one.
func (c *Card) Panel(title string, expanded bool, md string) *Card {
	if strings.TrimSpace(md) == "" {
		return c
	}
	c.Body.Elements = append(c.Body.Elements, map[string]any{"tag": "collapsible_panel", "expanded": expanded,
		"header": map[string]any{"title": map[string]any{"tag": "markdown", "content": title}, "vertical_align": "center",
			"icon":          map[string]any{"tag": "standard_icon", "token": "down-small-ccm_outlined", "size": "16px 16px"},
			"icon_position": "right", "icon_expanded_angle": -180},
		"border": map[string]any{"color": "grey", "corner_radius": "6px"}, "vertical_spacing": "8px",
		"padding": "8px 12px 8px 12px", "elements": []any{map[string]any{"tag": "markdown", "content": md}}})
	return c
}

// MarkdownID adds a block of card Markdown with an element id (what a streaming card writes into), empty or not.
func (c *Card) MarkdownID(id, s string) *Card {
	c.Body.Elements = append(c.Body.Elements, map[string]any{"tag": "markdown", "content": s, "element_id": id})
	return c
}

// Streaming makes the card one that CardKit streams text into (feishubot's CardStream): its text comes in letter by
// letter, and the chat list shows its summary meanwhile.
func (c *Card) Streaming() *Card {
	c.Config.StreamingMode = true
	c.Config.StreamingConfig = &assistantwire.BotCardStreaming{
		PrintFrequencyMS: assistantwire.BotCardPrintDefault{Default: 50},
		PrintStep:        assistantwire.BotCardPrintDefault{Default: 2},
		PrintStrategy:    "fast",
	}
	return c
}

// Clone is a copy of c to change without changing c (a card sent two ways: as an entity, else as a message).
func (c *Card) Clone() *Card {
	var cp Card
	_ = json.Unmarshal([]byte(c.JSON()), &cp)
	if cp.Config == nil {
		cp.Config = &assistantwire.BotCardConfig{}
	}
	if cp.Body.Elements == nil {
		cp.Body.Elements = []any{}
	}
	return &cp
}

// EndStreaming takes the streaming settings off again (a card written whole).
func (c *Card) EndStreaming() *Card {
	if c.Config != nil {
		c.Config.StreamingMode = false
		c.Config.StreamingConfig = nil
	}
	return c
}
