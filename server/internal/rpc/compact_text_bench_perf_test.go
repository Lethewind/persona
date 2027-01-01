package rpc

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"testing"
)

const (
	plainUnit   = "The build finished without errors and all tests are green. "
	cjkUnit     = "构建已经完成,所有测试都通过了。\n"
	escapesUnit = "\"\\\"\t\n\""
)

func textOf(unit string, size int) string { return strings.Repeat(unit, size/len(unit)+1) }

func compactTextParams(b *testing.B, value any) []byte {
	params, err := Marshal(map[string]any{"seq": 42, "session_id": "s1", "value": value})
	if err != nil {
		b.Fatal(err)
	}
	return params
}

// BenchmarkServeCompactText reads 64 events that carry one value, looking ahead and decoding as a connection does. Plain
// text, numbers and a stop at every other byte are the cases with nothing or little to gain.
func BenchmarkServeCompactText(b *testing.B) {
	const lines = 64
	for _, c := range []struct {
		name  string
		value any
	}{
		{"plain/40B", textOf(plainUnit, 40)},
		{"plain/2KiB", textOf(plainUnit, 2<<10)},
		{"cjk/200B", textOf(cjkUnit, 200)},
		{"cjk/2KiB", textOf(cjkUnit, 2<<10)},
		{"cjk/64KiB", textOf(cjkUnit, 64<<10)},
		{"escapes/2KiB", textOf(escapesUnit, 1<<10)},
		{"integers/2KiB", integers(512)},
	} {
		b.Run(c.name, func(b *testing.B) {
			params := compactTextParams(b, c.value)
			stream := bytes.Repeat(fmt.Appendf(nil, `{"event":"session.delta","params":%s}`+"\n", params), lines)
			b.SetBytes(int64(len(stream)))
			b.ReportAllocs()
			for b.Loop() {
				p, n := New("h", io.Discard), 0
				p.OnEvent = func(_ string, got json.RawMessage) { n += len(got) }
				if err := p.Serve(context.Background(), &socketReads{data: stream}); err != io.EOF || n != lines*len(params) {
					b.Fatal(n, err)
				}
			}
		})
	}
}

func integers(n int) []int {
	v := make([]int, n)
	for i := range v {
		v[i] = i * 7
	}
	return v
}

// BenchmarkNotifyCompactText sends encoded params. A separator at the end is scanned for and then encoded after all.
func BenchmarkNotifyCompactText(b *testing.B) {
	for _, c := range []struct{ name, text string }{
		{"plain/2KiB", textOf(plainUnit, 2<<10)},
		{"cjk/2KiB", textOf(cjkUnit, 2<<10)},
		{"cjk/64KiB", textOf(cjkUnit, 64<<10)},
		{"separator/2KiB", textOf(cjkUnit, 2<<10) + "\u2028"},
	} {
		b.Run(c.name, func(b *testing.B) {
			p, params := New("h", io.Discard), json.RawMessage(compactTextParams(b, c.text))
			params = bytes.ReplaceAll(params, []byte(`\u2028`), []byte("\u2028"))
			b.SetBytes(int64(len(params)))
			b.ReportAllocs()
			for b.Loop() {
				if err := p.Notify("session.delta", params); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
