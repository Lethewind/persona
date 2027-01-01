package streams

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"strconv"
	"sync"

	"github.com/nwverse/persona/server/internal/rpc"
)

var chunkBuffers = sync.Pool{New: func() any { return new([chunk]byte) }}

func releaseChunk(b []byte) {
	if cap(b) == chunk {
		chunkBuffers.Put((*[chunk]byte)(b[:chunk]))
	}
}

// chunkQueue owns pending payloads in a power-of-two ring.
type chunkQueue struct {
	slots       [][]byte
	head, count int
}

func (q *chunkQueue) push(b []byte) {
	if q.count == len(q.slots) {
		q.resize(max(4, 2*q.count))
	}
	q.slots[(q.head+q.count)&(len(q.slots)-1)] = b
	q.count++
}

func (q *chunkQueue) pop() []byte {
	b := q.slots[q.head]
	q.slots[q.head] = nil
	q.head = (q.head + 1) & (len(q.slots) - 1)
	q.count--
	if len(q.slots) > window/chunk && q.count == len(q.slots)/8 {
		q.resize(max(window/chunk, 2*q.count))
	}
	return b
}

func (q *chunkQueue) resize(size int) {
	slots := make([][]byte, size)
	n := copy(slots[:q.count], q.slots[q.head:])
	copy(slots[n:q.count], q.slots[:q.head])
	q.slots, q.head = slots, 0
}

// decodeMessage falls back to full JSON for any shape the fast decoder does not recognize.
func decodeMessage(event string, raw []byte, p *dataMsg) bool {
	if (event == EventData || event == EventAck) && decodePayload(event, raw, p) {
		return true
	}
	var decoded dataMsg // only the compatibility path needs a reflection destination
	if json.Unmarshal(raw, &decoded) != nil {
		return false
	}
	*p = decoded
	return true
}

func decodePayload(event string, raw []byte, p *dataMsg) bool {
	body, quoted := bytes.CutSuffix(raw, []byte(`"}`))
	rest, ok := bytes.CutPrefix(body, []byte(`{"id":"`))
	id, fields, _ := bytes.Cut(rest, []byte(`"`))
	data, found := bytes.CutPrefix(fields, []byte(`,"data":"`))
	if !ok { // the hub relays a tunnel's data with the members in name order
		rest, ok = bytes.CutPrefix(body, []byte(`{"data":"`))
		data, id, found = bytes.Cut(rest, []byte(`","id":"`))
	}
	if !ok {
		return false
	}
	for _, c := range id {
		if c < ' ' || c >= 0x7f || c == '"' || c == '\\' {
			return false
		}
	}
	if event == EventAck {
		v, ok := bytes.CutPrefix(fields, []byte(`,"n":`))
		if quoted || !ok || len(v) < 2 || v[0] < '1' || v[0] > '9' || v[len(v)-1] != '}' {
			return false
		}
		n, err := strconv.Atoi(string(v[:len(v)-1]))
		if err != nil {
			return false
		}
		p.N = n
	} else {
		if !quoted || !found || bytes.IndexByte(data, '"') >= 0 {
			return false
		}
		var buf []byte
		n := len(data)
		if n >= base64.StdEncoding.EncodedLen(chunk/2) && (n < base64.StdEncoding.EncodedLen(chunk) ||
			n == base64.StdEncoding.EncodedLen(chunk) && data[n-1] == '=') {
			buf = chunkBuffers.Get().(*[chunk]byte)[:0]
		}
		b, err := base64.StdEncoding.AppendDecode(buf, data)
		// The base64 codec tolerates CR/LF; JSON strings cannot contain a raw newline.
		if err != nil || base64.StdEncoding.EncodedLen(len(b)) != len(data) {
			releaseChunk(buf)
			return false
		}
		p.Data = b
	}
	p.ID = string(id)
	return true
}

// dataPrefix caches only IDs safe under both standard and HTML-escaping JSON encoders.
func dataPrefix(id string) string {
	for i := 0; i < len(id); i++ {
		c := id[i]
		if c < ' ' || c >= 0x7f || c == '"' || c == '\\' || c == '<' || c == '>' || c == '&' {
			return ""
		}
	}
	return `{"id":"` + id + `","data":"`
}

// dataParams owns its bytes so the callback can retain it after the read buffer is reused.
func (s *stream) dataParams(b []byte) any {
	if len(b) < 1024 || s.prefix == "" {
		return dataMsg{ID: s.id, Data: bytes.Clone(b)}
	}
	raw := make([]byte, 0, len(s.prefix)+base64.StdEncoding.EncodedLen(len(b))+2)
	raw = append(raw, s.prefix...)
	raw = base64.StdEncoding.AppendEncode(raw, b)
	return rpc.Marshaled(append(raw, '"', '}'))
}
