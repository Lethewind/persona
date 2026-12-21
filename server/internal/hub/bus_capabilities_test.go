package hub

import (
	"bytes"
	"fmt"
	"log"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// Keep room in a real manager hello for the next capability.
func TestManagerHelloCapabilitiesFit(t *testing.T) {
	h, server, _ := newBusHub(t)
	dialAssistant(t, h, server.URL, false)
	var n int
	var feedTail bool
	eventually(t, 5*time.Second, "the manager's hello", func() bool {
		h.bus.mu.Lock()
		defer h.bus.mu.Unlock()
		for _, c := range h.bus.current {
			if c != nil && len(c.presence.Capabilities) > 0 {
				n = len(c.presence.Capabilities)
				feedTail = slices.Contains(c.presence.Capabilities, assistantwire.CapabilityFeedTail)
				return true
			}
		}
		return false
	})
	requireThat(t, n+8 <= maxManagerCapabilities, "the manager's hello has %d capabilities and the hub keeps %d: raise maxManagerCapabilities", n, maxManagerCapabilities)
	requireThat(t, feedTail, "the manager's hello is missing %s", assistantwire.CapabilityFeedTail)
}

// Accept an oversized hello and log the discarded names.
func TestManagerHelloLogsCutCapabilities(t *testing.T) {
	h, srv, _ := newBusHub(t)
	var logMu sync.Mutex
	var logs bytes.Buffer
	h.logger = log.New(lockedWriter{mu: &logMu, w: &logs}, "", 0)
	m := connectStateManager(t, h, srv, "m-cut")
	caps := []string{assistantwire.CapabilityConfigOwn}
	for i := range maxManagerCapabilities + 1 {
		caps = append(caps, fmt.Sprintf("cap.%d", i))
	}
	features := caps[1:]
	requireNoError(t, m.call(t, busHello, map[string]any{"id": m.id, "capabilities": caps, "features": features}, nil))
	logMu.Lock()
	got := logs.String()
	logMu.Unlock()
	want := fmt.Sprintf("bus: [m-cut] hello names %d capabilities and the hub keeps %d: dropped cap.%d, cap.%d",
		maxManagerCapabilities+2, maxManagerCapabilities, maxManagerCapabilities-1, maxManagerCapabilities)
	requireThat(t, strings.Contains(got, want), "log %q lacks %q", got, want)
	// the hello's module features go through the same bound, and their cut is told the same way
	want = fmt.Sprintf("bus: [m-cut] hello names %d features and the hub keeps %d: dropped cap.%d",
		maxManagerCapabilities+1, maxManagerCapabilities, maxManagerCapabilities)
	requireThat(t, strings.Contains(got, want), "log %q lacks %q", got, want)

	logMu.Lock()
	logs.Reset()
	logMu.Unlock()
	requireNoError(t, m.call(t, busHello, map[string]any{"id": m.id, "capabilities": caps[:3]}, nil))
	logMu.Lock()
	got = logs.String()
	logMu.Unlock()
	requireThat(t, !strings.Contains(got, "dropped"), "a hello within the limit logged a cut: %q", got)
}
