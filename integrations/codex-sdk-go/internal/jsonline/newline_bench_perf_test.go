package jsonline

import (
	"bytes"
	"io"
	"testing"
)

func BenchmarkNextNewline(b *testing.B) {
	cases := []struct {
		name string
		size int
	}{
		{"Line8", 8},
		{"Line4M", 4 << 20},
	}
	for _, bc := range cases {
		b.Run(bc.name, func(b *testing.B) {
			line := append(bytes.Repeat([]byte("x"), bc.size-1), '\n')
			data := bytes.Repeat(line, max(1, (1<<20)/bc.size))
			b.SetBytes(int64(len(data)))
			b.ReportAllocs()
			for b.Loop() {
				r := New(bytes.NewReader(data))
				var err error
				for err == nil {
					_, err = r.Next()
				}
				if err != io.EOF {
					b.Fatal(err)
				}
			}
		})
	}
}
