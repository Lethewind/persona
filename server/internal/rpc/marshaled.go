package rpc

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"math/bits"
)

// Marshaled holds trusted, compact JSON. Notify can copy it directly into the outgoing envelope.
type Marshaled []byte

const eventHead, eventMid, eventTail = `{"event":"`, `","params":`, "}\n"

// rawEnvelope sizes and starts a canonical envelope before allocating its payload.
type rawEnvelope struct{ head, id, middle, name, field string }

func (e rawEnvelope) size(n int) int {
	return len(e.head) + len(e.id) + len(e.middle) + len(e.name) + len(e.field) + n + len(eventTail)
}

func (e rawEnvelope) begin(size int) []byte {
	return e.appendHead(make([]byte, 0, size))
}

func (e rawEnvelope) appendHead(b []byte) []byte {
	b = append(b, e.head...)
	b = append(b, e.id...)
	b = append(b, e.middle...)
	b = append(b, e.name...)
	return append(b, e.field...)
}

func (e rawEnvelope) withPayload(body []byte, size int) []byte {
	b := append(e.begin(size), body...)
	return append(b, eventTail...)
}

func plain(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if c := s[i]; c < 0x20 || c >= 0x7f || c == '"' || c == '\\' || c == '<' || c == '>' || c == '&' {
			return false
		}
	}
	return true
}

// Appended writes exactly Size bytes of pre-encoded params into the final request buffer.
type Appended struct {
	Size   int
	Append func([]byte) []byte
}

// Marshal encodes RPC payloads with HTML escaping disabled.
func Marshal(v any) ([]byte, error) {
	b, err := jsonv2.Marshal(v, wireJSON)
	if err != nil {
		return nil, err
	}
	return b, nil
}

var wireJSON = jsonv2.JoinOptions(json.DefaultOptionsV1(), jsontext.EscapeForHTML(false))

const callHead, callMid, replyResult = `{"id":"`, `","method":"`, `","result":`

// MarshalJSON is m as it is, as json.RawMessage's: params of a Call or a nested value are not written as base64.
func (m Marshaled) MarshalJSON() ([]byte, error) {
	if m == nil {
		return []byte("null"), nil
	}
	return m, nil
}

// UnmarshalJSON keeps the encoded value, as json.RawMessage does for the same wire field.
func (m *Marshaled) UnmarshalJSON(data []byte) error {
	if m == nil {
		return errors.New("rpc.Marshaled: UnmarshalJSON on nil pointer")
	}
	*m = append((*m)[0:0], data...)
	return nil
}

func encodeLine(v any) ([]byte, error) {
	b, err := Marshal(v)
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

func (p *Peer) prepareCall(id, method, trace string, params any) ([]byte, error) {
	return p.prepareCallWithHeader(id, method, trace, "", 0, params)
}

func (p *Peer) prepareCallWithLineage(id, method, trace string, lineage LineageID, params any) ([]byte, error) {
	return p.prepareCallWithHeader(id, method, trace, lineage, 0, params)
}

func (p *Peer) prepareCallWithHeader(id, method, trace string, lineage LineageID, epoch int64, params any) ([]byte, error) {
	layout := rawEnvelope{head: callHead, id: id, middle: callMid, name: method, field: envelopeFieldWithEpoch(trace, lineage, epoch)}
	limit := p.writeLimit()
	if a, ok := params.(Appended); ok {
		if a.Size > 0 && plain(id) && plain(method) {
			size := layout.size(a.Size)
			if limit > 0 && size > limit {
				return nil, p.writeTooLarge(FrameRequest, method, size, limit)
			}
			return append(a.Append(layout.begin(size)), eventTail...), nil
		}
		params = json.RawMessage(a.Append(make([]byte, 0, a.Size)))
	}
	if raw, ok := params.(Marshaled); ok && limit > 0 && len(raw) > 0 && plain(id) && plain(method) && layout.size(len(raw)) > limit {
		return nil, p.writeTooLarge(FrameRequest, method, layout.size(len(raw)), limit)
	}
	return p.encodeParams(message{ID: MessageID(id), Method: method, Trace: trace, Lineage: lineage, Epoch: epoch}, layout, params)
}

// A streaming marshaler observes the root of its payload, including when nested in a struct.
func (p *Peer) encodeParams(m message, layout rawEnvelope, params any) ([]byte, error) {
	raw, err := Marshal(params)
	if err != nil {
		return nil, err
	}
	if plain(layout.name) && (m.ID == "" || plain(layout.id)) {
		size := layout.size(len(raw))
		if limit := p.writeLimit(); limit > 0 && size > limit {
			label := m.writeLabel("")
			return nil, p.writeTooLarge(label.kind, label.rejectedOp(), size, limit)
		}
		// Marshal owns raw. If its backing array fits the envelope, move the payload once in place.
		if cap(raw) >= size {
			line := raw[:size]
			head := size - len(raw) - len(eventTail)
			copy(line[head:], raw)
			layout.appendHead(line[:0])
			copy(line[head+len(raw):], eventTail)
			return line, nil
		}
		return layout.withPayload(raw, size), nil
	}
	m.Params = raw
	return encodeLine(m)
}

func (p *Peer) notifyRoute(ctx context.Context, event string, params any, r route) error {
	var body []byte
	trusted := false
	switch v := params.(type) {
	case Marshaled:
		body, trusted = v, true
	case json.RawMessage:
		body = v
	}
	if p.BufferNotify != nil && event != "" && event != cancelEvent && p.tryBufferNotify(event, body, params) {
		return nil
	}
	kind := FrameEvent
	if event == "" {
		kind = frameMessage
	}
	trace, lineage, epoch := traceOf(ctx), lineageOf(ctx), p.outboundEpoch(ctx)
	_, err := p.sendPrepared(ctx, r, frameLabel{kind: kind, name: event}, false, func() ([]byte, error) {
		layout := rawEnvelope{head: eventHead, name: event, field: envelopeFieldWithEpoch(trace, lineage, epoch)}
		// U+2028 and U+2029 are all that encoding/json rewrites in a compact RawMessage here.
		if len(body) > 0 && plain(event) && (trusted || compactValue(body, 0) == len(body) &&
			!bytes.Contains(body, []byte("\u2028")) && !bytes.Contains(body, []byte("\u2029"))) {
			size := layout.size(len(body))
			if limit := p.writeLimit(); limit > 0 && size > limit {
				return nil, p.writeTooLarge(FrameEvent, event, size, limit)
			}
			return layout.withPayload(body, size), nil
		}
		if len(body) > 0 {
			return encodeLine(wireMessage[json.RawMessage]{Event: event, Trace: trace, Lineage: lineage, Epoch: epoch, Params: body})
		}
		if trusted {
			params = json.RawMessage(body)
		}
		return p.encodeParams(message{Event: event, Trace: trace, Lineage: lineage, Epoch: epoch}, layout, params)
	})
	return err
}

//go:noinline
func (p *Peer) tryBufferNotify(event string, body []byte, params any) bool {
	return p.BufferNotify(event, func() ([]byte, error) {
		if len(body) > 0 {
			return body, nil
		}
		return json.Marshal(params)
	})
}

type kept struct {
	value []byte // as the decoder handed it on, for in to find in the line
	end   int64  // the offset in the input right after it
}

// UnmarshalJSONFrom takes the next value as json.RawMessage's UnmarshalJSON does, null included, without copying it.
func (k *kept) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	v, err := dec.ReadValue()
	if err != nil {
		return err
	}
	k.value, k.end = v, dec.InputOffset()
	return nil
}

// Borrow the verified decoder span only when it dominates the line; clone smaller fields.
func (k kept) in(line []byte) (json.RawMessage, bool) {
	if k.value == nil {
		return nil, true
	}
	n := int64(len(k.value))
	from := k.end - n
	if n == 0 || from < 0 || k.end > int64(len(line)) || &k.value[0] != &line[from] {
		return nil, false
	}
	if n < int64(len(line))-n {
		return bytes.Clone(line[from:k.end]), true
	}
	return line[from:k.end:k.end], true // capped: appending to it never writes into the line
}

// unmarshalOwned borrows dominant fields from owned lines and leaves m untouched on fallback.
func unmarshalOwned(line []byte, m *message) bool {
	var o wireMessage[kept]
	if err := json.Unmarshal(line, &o); err != nil {
		return false
	}
	params, paramsOK := o.Params.in(line)
	result, resultOK := o.Result.in(line)
	if !paramsOK || !resultOK {
		return false
	}
	*m = message{ID: o.ID, Method: o.Method, Event: o.Event, Trace: o.Trace, Lineage: o.Lineage, Epoch: o.Epoch, Params: Marshaled(params), Result: Marshaled(result), Error: o.Error}
	return true
}

// simpleStringEnd finds an unescaped printable ASCII string's closing quote, eight bytes at a time.
func simpleStringEnd(b []byte) int {
	const ones uint64 = 0x0101010101010101
	const high = ones * 0x80
	i := 0
	for ; len(b)-i >= 8; i += 8 {
		w := binary.LittleEndian.Uint64(b[i:])
		quote, slash := w^(ones*'"'), w^(ones*'\\')
		if (w|(w-ones*0x20)|((quote-ones)&^quote)|((slash-ones)&^slash))&high != 0 {
			break
		}
	}
	for ; i < len(b); i++ {
		switch c := b[i]; {
		case c == '"':
			return i
		case c < 0x20 || c >= 0x80 || c == '\\':
			return -1
		}
	}
	return -1
}

// stringEnd finds the closing quote of a string inside a value. The value stays encoded, so unlike simpleStringEnd it
// takes valid escapes and all non-ASCII bytes: encoding/json does not check UTF-8 in a raw value either.
func stringEnd(b []byte) int {
	const ones uint64 = 0x0101010101010101
	const high = ones * 0x80
	for i := 0; i < len(b); {
		if len(b)-i >= 8 {
			w := binary.LittleEndian.Uint64(b[i:])
			quote, slash := w^(ones*'"'), w^(ones*'\\')
			// A borrow starts at a real stop and only moves up, so the lowest flag is never a false one.
			stop := ((w-ones*0x20)&^w | (quote-ones)&^quote | (slash-ones)&^slash) & high
			if stop == 0 {
				i += 8
				continue
			}
			i += bits.TrailingZeros64(stop) / 8
		}
		switch c := b[i]; {
		case c == '"':
			return i
		case c < 0x20:
			return -1
		case c == '\\' && i+1 < len(b):
			i++
			switch b[i] {
			case '"', '\\', '/', 'b', 'f', 'n', 'r', 't':
			case 'u':
				if len(b)-i < 5 {
					return -1
				}
				for _, c := range b[i+1 : i+5] {
					if (c < '0' || c > '9') && (c|0x20 < 'a' || c|0x20 > 'f') {
						return -1
					}
				}
				i += 4
			default:
				return -1
			}
		}
		i++
	}
	return -1
}

// digits returns the end of the digits starting at i.
func digits(b []byte, i int) int {
	for i < len(b) && b[i] >= '0' && b[i] <= '9' {
		i++
	}
	return i
}

// compactValue recognizes compact JSON; whitespace and deep nesting use encoding/json.
func compactValue(b []byte, depth int) int {
	if len(b) == 0 || depth >= 64 {
		return 0
	}
	switch b[0] {
	case '"':
		if i := stringEnd(b[1:]); i >= 0 {
			return i + 2
		}
	case '{', '[':
		object := b[0] == '{'
		end := byte(']')
		if object {
			end = '}'
		}
		i := 1
		if i < len(b) && b[i] == end {
			return i + 1
		}
		for i < len(b) {
			if object {
				if b[i] != '"' {
					return 0
				}
				j := stringEnd(b[i+1:])
				if j < 0 {
					return 0
				}
				i += j + 2
				if i >= len(b) || b[i] != ':' {
					return 0
				}
				i++
			}
			n := compactValue(b[i:], depth+1)
			if n == 0 {
				return 0
			}
			i += n
			if i == len(b) {
				return 0
			}
			if b[i] == end {
				return i + 1
			}
			if b[i] != ',' {
				return 0
			}
			i++
		}
	case 't':
		if bytes.HasPrefix(b, []byte("true")) {
			return 4
		}
	case 'f':
		if bytes.HasPrefix(b, []byte("false")) {
			return 5
		}
	case 'n':
		if bytes.HasPrefix(b, []byte("null")) {
			return 4
		}
	case '-':
		if len(b) > 1 && b[1] >= '0' && b[1] <= '9' {
			return 1 + compactValue(b[1:], depth) // a broken number leaves its digit, which no caller takes
		}
	default:
		if b[0] < '0' || b[0] > '9' {
			return 0
		}
		i := 1
		if b[0] != '0' {
			i = digits(b, 1)
		}
		if i < len(b) && b[i] == '.' {
			from := i + 1
			if i = digits(b, from); i == from {
				return 0
			}
		}
		if i < len(b) && b[i]|0x20 == 'e' {
			from := i + 1
			if from < len(b) && (b[from] == '+' || b[from] == '-') {
				from++
			}
			if i = digits(b, from); i == from {
				return 0
			}
		}
		return i
	}
	return 0
}

// canonicalEnvelope exposes borrowed spans of a complete canonical event, request or result.
func canonicalEnvelope(b []byte, verified bool) (kind envelope, id, name, value []byte) {
	if len(b) == 0 || b[len(b)-1] != '}' {
		return
	}
	switch {
	case bytes.HasPrefix(b, []byte(eventHead)):
		kind, b = envEvent, b[len(eventHead):]
	case bytes.HasPrefix(b, []byte(callHead)):
		b = b[len(callHead):]
		i := simpleStringEnd(b)
		if i <= 0 {
			return envUnknown, nil, nil, nil
		}
		id, b = b[:i], b[i:]
		switch {
		case bytes.HasPrefix(b, []byte(callMid)):
			kind, b = envRequest, b[len(callMid):]
		case bytes.HasPrefix(b, []byte(replyResult)):
			kind, b = envResult, b[len(replyResult):]
		default:
			return envUnknown, nil, nil, nil
		}
	default:
		return
	}
	if kind != envResult {
		i := simpleStringEnd(b)
		if i > 0 && len(b) == i+2 && b[i+1] == '}' {
			return kind, id, b[:i], nil
		}
		if i <= 0 || !bytes.HasPrefix(b[i:], []byte(eventMid)) {
			return envUnknown, nil, nil, nil
		}
		name, b = b[:i], b[i+len(eventMid):]
	}
	value = b[: len(b)-1 : len(b)-1]
	if len(value) == 0 || !verified && compactValue(value, 0) != len(value) {
		return envUnknown, nil, nil, nil
	}
	return
}

type envelopeDecoder struct {
	event  string // event and exact prefix of the last canonical event with params
	prefix []byte
	name   string // last short verb on this read loop
	spare  []byte // unused space in a small slab of independently owned fields
}

func eventPayload(line, prefix []byte, verified bool) []byte {
	end := len(line) - 1
	if len(prefix) == 0 || end <= len(prefix) || line[end] != '}' || !bytes.HasPrefix(line, prefix) {
		return nil
	}
	raw := line[len(prefix):end:end]
	if verified || compactValue(raw, 0) == len(raw) {
		return raw
	}
	return nil
}

func (d *envelopeDecoder) decodeEnvelope(line []byte, owned, verified bool, m *message) error {
	if value := eventPayload(line, d.prefix, verified); value != nil {
		m.Event, m.Params = d.event, d.field(line, value, owned)
		return nil
	}
	kind, id, name, value := canonicalEnvelope(line, verified)
	if kind == envUnknown {
		if owned && unmarshalOwned(line, m) {
			return nil
		}
		var slow message
		err := json.Unmarshal(line, &slow)
		*m = slow
		return err
	}
	field := d.field(line, value, owned)
	m.ID = MessageID(id)
	var verb string
	if len(name) > 0 {
		if d.name == string(name) {
			verb = d.name
		} else {
			verb = string(name)
			if len(verb) <= 128 {
				d.name = verb
			}
		}
	}
	switch kind {
	case envEvent:
		m.Event, m.Params = verb, field
		if value != nil && len(name) <= 128 && d.event != verb {
			d.event = verb
			d.prefix = append(d.prefix[:0], line[:len(line)-1-len(value)]...)
		}
	case envRequest:
		m.Method, m.Params = verb, field
	case envResult:
		m.Result = field
	}
	return nil
}

func (d *envelopeDecoder) field(line, value []byte, owned bool) Marshaled {
	if !owned && len(value) >= 32 && len(value) <= 256 {
		// Callbacks can append or retain each field independently of its slab neighbors.
		if len(d.spare) < len(value) {
			d.spare = make([]byte, 1024)
		}
		n := copy(d.spare, value)
		value, d.spare = d.spare[:n:n], d.spare[n:]
	} else if !owned || len(value) < len(line)-len(value) {
		value = bytes.Clone(value)
	}
	return value
}
