package turnerr

import (
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestTurnErrorCodeAnswersTheSameWhenKept(t *testing.T) {
	texts := []string{"", "  ", "Not logged in", "There's an issue with the selected model", "429 Too Many Requests",
		"503 service unavailable", "prompt length 9 exceeds max length 8", "something else", "API Error: 401 invalid api key"}
	for range 2 {
		for _, text := range texts {
			if got, want := TurnErrorCode(text), turnErrorCode(text); got != want {
				t.Errorf("TurnErrorCode(%q) = %q, want %q", text, got, want)
			}
		}
	}
	if TurnErrorCode("Not logged in") != proto.TurnErrorNotLoggedIn {
		t.Error("a kept answer lost its code")
	}
}

func TestCodeMemoIsBounded(t *testing.T) {
	var m codeMemo
	calls := 0
	classify := func(s string) string { calls++; return s[:1] }
	m.of("a", classify)
	m.of("a", classify)
	if calls != 1 {
		t.Fatalf("classified a kept text %d times", calls)
	}
	long := strings.Repeat("x", codeMemoBytes+1)
	m.of(long, classify)
	m.of(long, classify)
	if calls != 3 || len(m.codes) != 1 {
		t.Fatalf("a long text was kept: %d calls, %d texts", calls, len(m.codes))
	}
	for i := range 3 * codeMemoTexts {
		m.of(fmt.Sprint(i), classify)
		if len(m.codes) > codeMemoTexts {
			t.Fatalf("%d texts kept", len(m.codes))
		}
	}
}

func TestCodeMemoConcurrent(t *testing.T) {
	var m codeMemo
	var wg sync.WaitGroup
	for g := range 8 {
		wg.Go(func() {
			for i := range 2000 {
				text := fmt.Sprint((i * (g + 1)) % 900)
				if got := m.of(text, func(s string) string { return "c" + s }); got != "c"+text {
					t.Errorf("of(%q) = %q", text, got)
					return
				}
			}
		})
	}
	wg.Wait()
}

func BenchmarkTurnErrorCode(b *testing.B) {
	text := "API Error: 400 " + strings.Repeat("the request could not be completed by the service at this time; ", 12)
	b.Run("classified", func(b *testing.B) {
		for b.Loop() {
			turnErrorCode(text)
		}
	})
	b.Run("kept", func(b *testing.B) {
		for b.Loop() {
			TurnErrorCode(text)
		}
	})
}
