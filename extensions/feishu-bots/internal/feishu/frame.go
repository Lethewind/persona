// Package feishu implements Feishu / Lark Open Platform bot transport:
// protobuf long-connection frames, WebSocket event/card dispatch, REST messaging,
// Card JSON 2.0 builders, and VC meeting APIs.
package feishu

import (
	"errors"
	"math"
	"strconv"
)

const (
	FrameControl int32 = 0
	FrameData    int32 = 1
)

// Header is one key/value header on a Feishu long-connection protobuf frame.
type Header struct {
	Key   string
	Value string
}

// Frame matches Feishu's pbbp2.Frame wire schema without pulling in gogo/protobuf.
type Frame struct {
	SeqID           uint64
	LogID           uint64
	Service         int32
	Method          int32
	Headers         []Header
	PayloadEncoding string
	PayloadType     string
	Payload         []byte
	LogIDNew        string
}

// Header returns the value of key, or empty string when absent.
func (f *Frame) Header(key string) string {
	for _, h := range f.Headers {
		if h.Key == key {
			return h.Value
		}
	}
	return ""
}

// HeaderInt parses a decimal header value.
func (f *Frame) HeaderInt(key string) (int, bool) {
	n, err := strconv.Atoi(f.Header(key))
	return n, err == nil
}

// Marshal encodes f in the exact field order expected by Feishu's WebSocket gateway.
func (f *Frame) Marshal() []byte {
	var b []byte
	b = appendVarintField(b, 1, f.SeqID)
	b = appendVarintField(b, 2, f.LogID)
	b = appendVarintField(b, 3, uint64(int64(f.Service)))
	b = appendVarintField(b, 4, uint64(int64(f.Method)))
	for _, h := range f.Headers {
		var hb []byte
		hb = appendBytesField(hb, 1, []byte(h.Key))
		hb = appendBytesField(hb, 2, []byte(h.Value))
		b = appendBytesField(b, 5, hb)
	}
	b = appendBytesField(b, 6, []byte(f.PayloadEncoding))
	b = appendBytesField(b, 7, []byte(f.PayloadType))
	if f.Payload != nil {
		b = appendBytesField(b, 8, f.Payload)
	}
	b = appendBytesField(b, 9, []byte(f.LogIDNew))
	return b
}

var errMalformedFrame = errors.New("feishu: malformed protobuf frame")

// UnmarshalFrame decodes a Feishu long-connection protobuf frame.
func UnmarshalFrame(b []byte) (*Frame, error) {
	f := &Frame{}
	err := eachField(b, func(num int, v uint64, data []byte) error {
		switch num {
		case 1:
			f.SeqID = v
		case 2:
			f.LogID = v
		case 3:
			f.Service = int32(v)
		case 4:
			f.Method = int32(v)
		case 5:
			var h Header
			if err := eachField(data, func(num int, _ uint64, data []byte) error {
				switch num {
				case 1:
					h.Key = string(data)
				case 2:
					h.Value = string(data)
				}
				return nil
			}); err != nil {
				return err
			}
			f.Headers = append(f.Headers, h)
		case 6:
			f.PayloadEncoding = string(data)
		case 7:
			f.PayloadType = string(data)
		case 8:
			f.Payload = append([]byte(nil), data...)
		case 9:
			f.LogIDNew = string(data)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return f, nil
}

func eachField(b []byte, fn func(num int, v uint64, data []byte) error) error {
	for len(b) > 0 {
		key, n := readVarint(b)
		if n == 0 {
			return errMalformedFrame
		}
		b = b[n:]
		num := int(key >> 3)
		wireType := key & 7
		if num <= 0 {
			return errMalformedFrame
		}
		switch wireType {
		case 0:
			v, n := readVarint(b)
			if n == 0 {
				return errMalformedFrame
			}
			b = b[n:]
			if err := fn(num, v, nil); err != nil {
				return err
			}
		case 1:
			if len(b) < 8 {
				return errMalformedFrame
			}
			b = b[8:]
		case 2:
			size, n := readVarint(b)
			if n == 0 || size > uint64(len(b)-n) {
				return errMalformedFrame
			}
			b = b[n:]
			data := b[:size]
			b = b[size:]
			if err := fn(num, 0, data); err != nil {
				return err
			}
		case 5:
			if len(b) < 4 {
				return errMalformedFrame
			}
			b = b[4:]
		default:
			return errMalformedFrame
		}
	}
	return nil
}

func appendVarintField(b []byte, num int, v uint64) []byte {
	b = appendVarint(b, uint64(num)<<3)
	return appendVarint(b, v)
}

func appendBytesField(b []byte, num int, data []byte) []byte {
	b = appendVarint(b, uint64(num)<<3|2)
	b = appendVarint(b, uint64(len(data)))
	return append(b, data...)
}

func appendVarint(b []byte, v uint64) []byte {
	for v >= 0x80 {
		b = append(b, byte(v)|0x80)
		v >>= 7
	}
	return append(b, byte(v))
}

func readVarint(b []byte) (uint64, int) {
	var v uint64
	for i := 0; i < len(b) && i < 10; i++ {
		c := b[i]
		if i == 9 && c > 1 {
			return 0, 0
		}
		v |= uint64(c&0x7f) << (7 * i)
		if c < 0x80 {
			if v > math.MaxUint64 {
				return 0, 0
			}
			return v, i + 1
		}
	}
	return 0, 0
}
