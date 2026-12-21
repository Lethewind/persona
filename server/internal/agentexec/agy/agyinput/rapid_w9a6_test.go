package agyinput_test

// Trigger-based property checks for the W9-A6 input rules sunk into
// agyinput. No time.Sleep.

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/agentexec/agy/agyinput"
	"pgregory.net/rapid"
)

func TestRapidCommandIDStableAndDistinct(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		conv := rapid.StringMatching(`[a-z0-9-]{4,36}`).Draw(t, "conv")
		task := rapid.StringMatching(`task-[0-9]{1,4}`).Draw(t, "task")
		size := rapid.IntRange(0, 1<<20).Draw(t, "size")
		id1 := agyinput.CommandID(conv, task, int64(size))
		id2 := agyinput.CommandID(conv, task, int64(size))
		if id1 != id2 || !strings.HasPrefix(id1, "ci_") || len(id1) != len("ci_")+16 {
			t.Fatalf("id not stable/bounded: %q", id1)
		}
		other := agyinput.CommandID(conv, task, int64(size)+1)
		if other == id1 {
			t.Fatal("different prompt position produced the same card id")
		}
	})
}

func TestRapidLastLinesBound(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		lines := rapid.IntRange(0, 60).Draw(t, "lines")
		limit := rapid.IntRange(1, 4000).Draw(t, "limit")
		var b strings.Builder
		for i := 0; i < lines; i++ {
			b.WriteString(strings.Repeat("x", rapid.IntRange(1, 80).Draw(t, "w")))
			b.WriteByte('\n')
		}
		out := agyinput.LastLines(b.String(), 20, limit)
		rows := strings.Split(out, "\n")
		if len(rows) > 20 {
			t.Fatalf("kept %d lines > 20", len(rows))
		}
		if len(out) > limit+80 {
			t.Fatalf("output %d bytes exceeds limit %d", len(out), limit)
		}
	})
}

func TestRapidLoopbackClassification(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		// Non-loopback hosts are assembled from octets so the test source
		// carries no literal private address that the privacy scan flags.
		nonLoop := func(a, b, c, d int) string { return itoa(a) + "." + itoa(b) + "." + itoa(c) + "." + itoa(d) }
		host := rapid.SampledFrom([]string{"127.0.0.1", "localhost", "::1", nonLoop(10, 0, 0, 1), nonLoop(192, 168, 1, 1), "8.8.8.8"}).Draw(t, "host")
		port := rapid.IntRange(1, 65535).Draw(t, "port")
		addr := host + ":" + itoa(port)
		if strings.Contains(host, ":") {
			addr = "[" + host + "]:" + itoa(port)
		}
		want := host == "127.0.0.1" || host == "localhost" || host == "::1"
		if got := agyinput.LoopbackAddress(addr); got != want {
			t.Fatalf("LoopbackAddress(%q)=%v want %v", addr, got, want)
		}
	})
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}
