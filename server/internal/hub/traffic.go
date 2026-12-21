package hub

import (
	"cmp"
	"crypto/sha256"
	"fmt"
	"net/http"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/hubhealth"
	"github.com/nwverse/persona/server/internal/telemetry"
)

// trafficLog keeps bounded minute totals keyed by route templates and opaque identity hashes.
type trafficLog struct {
	mu      sync.Mutex
	rows    map[trafficKey]trafficCount
	timer   *time.Timer
	stopped bool
}

type trafficKey struct {
	minute                                                 time.Time
	identity, registration, platform, route, event, action string
	source, platformBasis, sourceBasis                     string
	status                                                 int
}

type trafficCount struct {
	count, bytes, elapsedMS int64
	maxBytes                int64
}

const trafficMaxBuckets = 4096

// trafficIdentity never hashes a bearer token or emits a device's name.
func trafficIdentity(id string) string {
	if id == "" {
		return "unbound"
	}
	sum := sha256.Sum256([]byte("persona-traffic\x00" + id))
	return fmt.Sprintf("%x", sum[:8])
}

func trafficPlatform(platform string) string {
	if len(platform) > 128 {
		return "unknown"
	}
	parts := strings.FieldsFunc(strings.ToLower(strings.TrimSpace(platform)), func(r rune) bool { return r == '-' || r == '_' || r == '.' })
	if len(parts) == 0 {
		return "unknown"
	}
	switch parts[0] {
	case "ios", "iphone":
		return "ios"
	case "watchos", "watch":
		return "watchos"
	case "macos", "mac":
		return "macos"
	case "android", "harmony", "web", "visionos":
		return parts[0]
	default:
		return "unknown"
	}
}

func (h *Hub) recordTraffic(key trafficKey, bytes int64, elapsed time.Duration) {
	h.mergeTraffic(key, trafficCount{count: 1, bytes: bytes, maxBytes: bytes, elapsedMS: elapsed.Milliseconds()})
}

func (h *Hub) mergeTraffic(key trafficKey, delta trafficCount) {
	if h.logger == nil {
		return
	}
	key.minute = key.minute.UTC().Truncate(time.Minute)
	key.source = cmp.Or(key.source, "unknown")
	key.platformBasis = cmp.Or(key.platformBasis, "unknown")
	key.sourceBasis = cmp.Or(key.sourceBasis, "unknown")
	h.traffic.mu.Lock()
	defer h.traffic.mu.Unlock()
	if h.traffic.stopped {
		return
	}
	if h.traffic.rows == nil {
		h.traffic.rows = make(map[trafficKey]trafficCount)
	}
	if _, exists := h.traffic.rows[key]; !exists && len(h.traffic.rows) >= trafficMaxBuckets {
		// Keep accounting at a bounded cardinality even with many authenticated devices.
		key.identity, key.registration, key.platform, key.route, key.event, key.action, key.status = "overflow", "overflow", "unknown", "overflow", "overflow", "overflow", 0
		key.source, key.platformBasis, key.sourceBasis = "unknown", "unknown", "unknown"
	}
	row := h.traffic.rows[key]
	row.count += delta.count
	row.bytes += delta.bytes
	row.maxBytes = max(row.maxBytes, delta.maxBytes)
	row.elapsedMS += delta.elapsedMS
	h.traffic.rows[key] = row
	if h.traffic.timer == nil {
		h.traffic.timer = time.AfterFunc(time.Minute, func() { h.flushTraffic(time.Now(), false) })
	}
}

func (h *Hub) flushTraffic(now time.Time, stop bool) {
	h.traffic.mu.Lock()
	if h.traffic.timer != nil {
		h.traffic.timer.Stop()
		h.traffic.timer = nil
	}
	h.traffic.stopped = h.traffic.stopped || stop
	rows := make(map[trafficKey]trafficCount)
	for key, row := range h.traffic.rows {
		if stop || key.minute.Before(now.UTC().Truncate(time.Minute)) {
			rows[key] = row
			delete(h.traffic.rows, key)
		}
	}
	if !h.traffic.stopped && len(h.traffic.rows) > 0 {
		h.traffic.timer = time.AfterFunc(time.Minute, func() { h.flushTraffic(time.Now(), false) })
	}
	h.traffic.mu.Unlock()
	for key, row := range rows {
		h.logf("INFO traffic minute=%s identity=%s registration=%s platform=%s source=%s platform_basis=%s source_basis=%s route=%q event=%s action=%s status=%d count=%d body_bytes=%d max_body_bytes=%d elapsed_ms=%d", key.minute.Format(time.RFC3339), key.identity, key.registration, key.platform, key.source, key.platformBasis, key.sourceBasis, key.route, key.event, key.action, key.status, row.count, row.bytes, row.maxBytes, row.elapsedMS)
	}
}

type trafficWriter struct {
	http.ResponseWriter
	status int
	bytes  int64
}

func (w *trafficWriter) WriteHeader(status int) {
	if (status >= 200 || status == http.StatusSwitchingProtocols) && w.status == 0 {
		w.status = status
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *trafficWriter) Write(body []byte) (int, error) {
	w.status = cmp.Or(w.status, http.StatusOK)
	n, err := w.ResponseWriter.Write(body)
	w.bytes += int64(n)
	return n, err
}

func (w *trafficWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
func (w *trafficWriter) FlushError() error {
	w.status = cmp.Or(w.status, http.StatusOK)
	return http.NewResponseController(w.ResponseWriter).Flush()
}

// observeClientRequest attributes authenticated app traffic without inspecting bodies.
func (h *Hub) observeClientRequest(next http.Handler, w http.ResponseWriter, r *http.Request, p principal) {
	if p.ID == "" || (p.Role != roleFull && p.Role != roleAnswer) {
		next.ServeHTTP(w, r)
		return
	}
	start := time.Now()
	pattern := "unmatched"
	if h.apiMux != nil {
		_, matched := h.apiMux.Handler(r)
		pattern = cmp.Or(matched, pattern)
	}
	a := h.requestTrafficAttribution(r, p)
	key := trafficKey{minute: start, identity: trafficIdentity(p.ID), registration: "none", platform: a.platform, source: a.source, platformBasis: a.platformBasis, sourceBasis: a.sourceBasis, route: pattern, event: "http", action: "started"}
	if r.URL.Path == "/api/v1/ws" {
		key.event = "websocket"
	}
	h.recordTraffic(key, 0, 0)
	writer := &trafficWriter{ResponseWriter: w}
	own := ownDevice(r, p)
	hubhealth.AdoptRequestTrace(w, r, own, pattern)
	r, traced := telemetry.Request(r, own, pattern)
	next.ServeHTTP(writer, r)
	key.minute = time.Now()
	key.action = "completed"
	key.status = cmp.Or(writer.status, http.StatusOK)
	contentType, _, _ := strings.Cut(writer.Header().Get("Content-Type"), ";")
	if strings.TrimSpace(contentType) == "text/event-stream" {
		key.event = "sse"
	}
	if r.URL.Path == "/api/v1/ws" && key.status == http.StatusSwitchingProtocols {
		key.event = "websocket"
	}
	h.recordTraffic(key, writer.bytes, time.Since(start))
	traced(key.status)
}

// ownDevice is the device r comes straight from when it is one of the user's own full devices (a credential of its
// own: not the master token, a pairing code, an extension, a signed URL or a linked hub's request) and r ends rather
// than stays open: the only requests whose trace the hub continues (telemetry.Request). "" for every other.
func ownDevice(r *http.Request, p principal) string {
	if _, forwarded := forwardedOf(r); forwarded || longLived(r) || p.Role != roleFull || !p.registeredDevice ||
		p.PairHash != "" || p.Extension != "" || p.signed != nil {
		return ""
	}
	return p.ID
}

// Rotate both single-producer buckets under one lock and wait for any in-flight frame before merging.
type socketTraffic struct {
	identity      string
	mu            sync.Mutex // rotations on a hello and on the minute tick
	key           atomic.Pointer[trafficKey]
	read, written socketFrameDirection
}

// An odd sequence marks a frame in flight. Rotation waits only for that sequence.
type socketFrameDirection struct {
	bucket   atomic.Pointer[socketFrameBucket]
	sequence atomic.Uint64
	next     uint64 // producer-owned
	client   *client
}

type socketFrameBucket struct {
	key   trafficKey
	until int64 // exclusive end of the UTC minute, Unix seconds
	total trafficCount
}

func (c *client) startSocketTraffic() {
	if c.device != "" && c.hub != nil && c.hub.logger != nil {
		c.meter = &socketTraffic{identity: trafficIdentity(c.device)}
		c.meter.read.client, c.meter.written.client = c, c
		c.rotateSocketTraffic(time.Now(), false)
	}
}

func (c *client) rotateSocketTraffic(now time.Time, closing bool) {
	m := c.meter
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	c.mu.Lock()
	a := c.traffic
	if p := trafficPlatform(c.meta.Platform); p != "unknown" {
		a.platform, a.platformBasis = p, "client-hello"
	}
	c.mu.Unlock()
	a.platform = cmp.Or(a.platform, "unknown")
	key := trafficKey{minute: now.UTC().Truncate(time.Minute), identity: m.identity, registration: "none", platform: a.platform, source: a.source, platformBasis: a.platformBasis, sourceBasis: a.sourceBasis, route: "/api/v1/ws"}
	if old := m.key.Load(); old != nil {
		if key.minute.Before(old.minute) {
			key.minute = old.minute
		}
		if !closing && *old == key {
			return
		}
	}
	m.key.Store(&key)
	for _, d := range []struct {
		slot   *socketFrameDirection
		action string
	}{{&m.read, "received"}, {&m.written, "written"}} {
		var next *socketFrameBucket
		if !closing {
			next = &socketFrameBucket{key: key, until: key.minute.Unix() + 60}
			next.key.event, next.key.action = "websocket_frame", d.action
		}
		old := d.slot.bucket.Swap(next)
		if old != nil {
			v := d.slot.sequence.Load()
			for v&1 != 0 && d.slot.sequence.Load() == v {
				runtime.Gosched()
			}
			if old.total.count != 0 {
				c.hub.mergeTraffic(old.key, old.total)
			}
		}
	}
}

func (m *socketFrameDirection) add(size int64) {
	m.sequence.Store(m.next + 1)
	b := m.bucket.Load()
	now := time.Now()
	if sec := now.Unix(); sec >= b.until || sec < b.until-60 {
		key := b.key
		m.next += 2
		m.sequence.Store(m.next)
		// Another producer or a delayed timer may already have advanced the
		// installed bucket. Record this boundary frame at its own completion.
		key.minute = now
		m.client.hub.recordTraffic(key, size, 0)
		m.client.rotateSocketTraffic(now, false)
		return
	}
	b.total.count++
	b.total.bytes += size
	b.total.maxBytes = max(b.total.maxBytes, size)
	m.next += 2
	m.sequence.Store(m.next)
}

func (c *client) recordSocketTraffic(event, action string, size int64, elapsed time.Duration) {
	if c.meter != nil {
		key := *c.meter.key.Load()
		key.minute, key.event, key.action = time.Now(), event, action
		c.hub.recordTraffic(key, size, elapsed)
	}
}

// notePush records one logical outcome across retries using only fixed classifications and hashes.
func (p *Pusher) notePush(d Device, payload map[string]any, kind, route, action string, status int, bytes int64, elapsed time.Duration) {
	if p.traffic == nil {
		return
	}
	event := trafficPushEvent(payload, kind)
	source := "app"
	if strings.HasPrefix(event, "liveactivity") {
		source = "liveactivity"
	} else if event == "background_widget" {
		source = "widget"
	}
	p.traffic(trafficKey{minute: time.Now(), identity: trafficIdentity(d.CredentialID), registration: trafficIdentity(d.DeviceID), platform: trafficPlatform(d.Kind), source: source, platformBasis: "push-registration", sourceBasis: "push-kind", route: route, event: event, action: action, status: status}, bytes, elapsed)
}

// Classify the payload before asynchronous delivery releases it.
func trafficPushEvent(payload map[string]any, kind string) string {
	event := kind
	if kind == "liveactivity" {
		aps, _ := payload["aps"].(map[string]any)
		name, _ := aps["event"].(string)
		switch name {
		case "start", "update", "end":
			event += "_" + name
		default:
			event += "_unknown"
		}
	}
	if kind == "background" {
		wake, _ := payload["persona_wake"].(string)
		switch {
		case payload["resolved_interaction_ids"] != nil:
			event += "_withdraw"
		case payload["extension_widget"] != nil || strings.HasPrefix(wake, "widget"):
			event += "_widget"
		case payload["persona_wake"] != nil:
			event += "_wake"
		default:
			event += "_other"
		}
	}
	return event
}

func (p *Pusher) noteRelayResult(d Device, payload map[string]any, kind string, err error, gone bool, bytes int64, elapsed time.Duration) {
	status := 200
	if gone {
		status = 410
	}
	p.noteSendResult(d, payload, kind, "relay", err, status, bytes, elapsed)
}

func (p *Pusher) noteDirectResult(d Device, payload map[string]any, kind string, err error, status int, bytes int64, elapsed time.Duration) {
	p.noteSendResult(d, payload, kind, "apns", err, status, bytes, elapsed)
}

func (p *Pusher) noteSendResult(d Device, payload map[string]any, kind, route string, err error, status int, bytes int64, elapsed time.Duration) {
	action := "accepted"
	if err != nil {
		action, status = "failed", 0
	} else if status != 200 {
		action = "failed"
	}
	p.notePush(d, payload, kind, route, action, status, bytes, elapsed)
}
