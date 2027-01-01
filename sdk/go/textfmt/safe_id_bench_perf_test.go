package textfmt

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

var safeIDSink string

func BenchmarkSafeID(b *testing.B) {
	for _, c := range []struct{ name, in string }{
		{"clean_chat_id", "oc_5ad11d72b830411d72b836c20a1b2c3d"},
		{"clean_slug", "persona-knowledge-base"},
		{"mail_id", "<CAF9y3xk2Q+abc.def@mail.example.com>"},
		{"cjk_spaces", "\u6bcf\u5468 \u4ea7\u54c1 \u8bc4\u5ba1 \u4f1a\u8bae\uff08\u7b2c 12 \u6b21\uff09"},
		{"unsafe_run", strings.Repeat("\U0001f642", 30)},
		{"alternating_100k", strings.Repeat("a ", 50_000)},
	} {
		b.Run(c.name, func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				safeIDSink = SafeID(c.in)
			}
		})
	}
}

func BenchmarkSafeIDSort500(b *testing.B) {
	ids := make([]string, 500)
	for i := range ids {
		ids[i] = fmt.Sprintf("rec_%08x5ad11d72b830", uint32(i)*2654435761)
	}
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		slices.SortFunc(slices.Clone(ids), func(x, y string) int { return strings.Compare(SafeID(x), SafeID(y)) })
	}
}
