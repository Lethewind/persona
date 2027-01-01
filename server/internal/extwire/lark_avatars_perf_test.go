package extwire

import (
	"regexp"
	"strings"
	"testing"
)

func TestLarkMediaKeyCharacters(t *testing.T) {
	documented := regexp.MustCompile(`^[a-zA-Z0-9_./:+-]{1,500}$`)
	keys := []string{"", "?a", "a\n", "é", strings.Repeat("a", 500), strings.Repeat("a", 501)}
	for c := range 256 {
		keys = append(keys, "a"+string([]byte{byte(c)})+"b")
	}
	for _, key := range keys {
		if got, want := LarkMediaKey(key), documented.MatchString(key); got != want {
			t.Errorf("%q: got %t, want %t", key, got, want)
		}
	}
}

func BenchmarkLarkAvatarURL(b *testing.B) {
	const key = "v3_00ab_1f2e3d4c-5b6a-7988-a7b6-c5d4e3f2a1bg"
	for _, c := range []struct{ name, ref string }{
		{"key", key},
		{"path", "/api/v1/lark/media/" + key + "?ol_account=1"},
		{"cdn", "https://s1-imfile.feishucdn.com/static-resource/v1/" + key + "~?image_size=72x72"},
	} {
		b.Run(c.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if LarkAvatarURL(c.ref, 1) == "" {
					b.Fatal("refused")
				}
			}
		})
	}
}
