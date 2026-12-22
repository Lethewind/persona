package voice

import (
	"bytes"
	"cmp"
	"encoding/binary"
	"encoding/json"
	"image"
	"image/jpeg"
	"image/png"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// The avatar's poster against docs/assistant/voice.md "Avatar", "Poster": what the extension asks the avatar service,
// what it keeps of each answer, what it serves the apps and what a call is told.

// posterAnswer is what the fake avatar service answers GET <avatar_url>/poster with.
type posterAnswer struct {
	status   int // 0: 200
	ctype    string
	body     []byte
	etag     string
	location string        // a redirect's
	wait     chan struct{} // the answer waits until it is closed (or the request is given up)
}

// fakePosterService is an avatar service's poster endpoint at /launch/poster; it answers 304 to an If-None-Match
// naming its answer's ETag. Requests to other paths (a port prober on this machine) are not its.
type fakePosterService struct {
	srv  *httptest.Server
	mu   sync.Mutex
	ans  posterAnswer
	reqs []*http.Request
}

func newFakePosterService(t *testing.T, ans posterAnswer) *fakePosterService {
	t.Helper()
	f := &fakePosterService{ans: ans}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/launch/poster" {
			http.NotFound(w, r)
			return
		}
		f.mu.Lock()
		f.reqs = append(f.reqs, r.Clone(r.Context()))
		a := f.ans
		f.mu.Unlock()
		if a.wait != nil {
			select {
			case <-a.wait:
			case <-r.Context().Done():
				return
			}
		}
		if a.etag != "" && r.Header.Get("If-None-Match") == a.etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		if a.location != "" {
			w.Header().Set("Location", a.location)
		}
		if a.ctype != "" {
			w.Header().Set("Content-Type", a.ctype)
		}
		if a.etag != "" {
			w.Header().Set("ETag", a.etag)
		}
		w.WriteHeader(cmp.Or(a.status, http.StatusOK))
		_, _ = w.Write(a.body)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakePosterService) answer(a posterAnswer) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ans = a
}

// last is the last request the service got (nil: none).
func (f *fakePosterService) last() *http.Request {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.reqs) == 0 {
		return nil
	}
	return f.reqs[len(f.reqs)-1]
}

func (f *fakePosterService) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.reqs)
}

func pngOf(t *testing.T, w, h int, shade uint8) []byte {
	t.Helper()
	img := image.NewGray(image.Rect(0, 0, w, h))
	for i := range img.Pix {
		img.Pix[i] = shade
	}
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func jpegOf(t *testing.T, w, h int) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := jpeg.Encode(&b, image.NewRGBA(image.Rect(0, 0, w, h)), nil); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// webpOf is a lossless WebP's header for a w×h picture: what a poster's size is read from.
func webpOf(w, h int) []byte {
	payload := make([]byte, 8)
	payload[0] = 0x2f
	binary.LittleEndian.PutUint32(payload[1:], uint32(w-1)|uint32(h-1)<<14)
	var b bytes.Buffer
	b.WriteString("RIFF")
	_ = binary.Write(&b, binary.LittleEndian, uint32(12+len(payload)))
	b.WriteString("WEBPVP8L")
	_ = binary.Write(&b, binary.LittleEndian, uint32(len(payload)))
	b.Write(payload)
	return b.Bytes()
}

// posterPlugin is a plugin whose avatar service is svc, with key and avatar id; its log goes to logs.
func posterPlugin(t *testing.T, svc *fakePosterService, key, avatarID string, logs *syncBuffer) *Plugin {
	t.Helper()
	cfg := Config{AvatarURL: svc.srv.URL + "/launch/", AvatarRoomURL: "wss://rooms.example.com", AvatarRoomAPIKey: "lk-key",
		AvatarRoomAPISecret: "lk-secret", AvatarKey: key, AvatarID: avatarID}
	cfg.validateAvatar()
	if !cfg.HasAvatar() {
		t.Fatalf("the avatar is off: %v", cfg.Warnings)
	}
	return New(cfg, "http://127.0.0.1:1", "", log.New(logs, "", 0))
}

// syncBuffer is a log both a test and the plugin's goroutines use.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// refreshed asks pl's service again and waits until the request is answered (or given up).
func refreshed(t *testing.T, pl *Plugin) {
	t.Helper()
	pl.posters.refresh()
	waitForWithin(t, 10*time.Second, "the poster's request to be answered", func() bool {
		pl.posters.mu.Lock()
		defer pl.posters.mu.Unlock()
		return !pl.posters.asking
	})
}

// getPoster is GET /avatar/poster as the hub forwards it from a caller with role (and header's other fields).
func getPoster(t *testing.T, pl *Plugin, query, role string, header http.Header) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(http.MethodGet, "/avatar/poster"+query, nil)
	for k, v := range header {
		r.Header[k] = v
	}
	if role != "" {
		r.Header.Set("X-Persona-Role", role)
	}
	w := httptest.NewRecorder()
	pl.Handler().ServeHTTP(w, r)
	return w
}

// The service is asked at <avatar_url>/poster with the avatar id, the key as Bearer and the three types; the picture is
// kept and served to a full device with its version as the ETag (If-None-Match: 304; ?v= ignored), never to another
// extension; the next request revalidates with the service's ETag (304: unchanged, nothing told); a new portrait at
// the service is a new version; 404 there is no poster (404 avatar_poster_none here). The log carries neither the key
// nor the address.
func TestAvatarPosterFetchServeAndRevalidate(t *testing.T) {
	first := pngOf(t, 64, 64, 40)
	svc := newFakePosterService(t, posterAnswer{ctype: "image/png", body: first, etag: `W/"portrait-1"`})
	var logs syncBuffer
	pl := posterPlugin(t, svc, "sk-avatar-secret-7", "mira-2", &logs)
	var changes atomic.Int32
	pl.posters.changed = func() { changes.Add(1) }

	if w := getPoster(t, pl, "", "full", nil); w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), codeAvatarPosterNone) {
		t.Fatalf("before any answer: %d %s", w.Code, w.Body)
	}
	refreshed(t, pl)
	req := svc.last()
	if req == nil || req.URL.Path != "/launch/poster" || req.URL.Query().Get("avatar_id") != "mira-2" ||
		req.Header.Get("Authorization") != "Bearer sk-avatar-secret-7" || req.Header.Get("If-None-Match") != "" ||
		req.Header.Get("Accept") != "image/png, image/jpeg, image/webp" {
		t.Fatalf("the service was asked %+v", req)
	}
	v := pl.posters.version()
	if len(v) != 16 || changes.Load() != 1 {
		t.Fatalf("version %q after %d changes", v, changes.Load())
	}

	for _, q := range []string{"", "?v=" + v, "?v=stale"} {
		w := getPoster(t, pl, q, "full", nil)
		h := w.Header()
		if w.Code != http.StatusOK || !bytes.Equal(w.Body.Bytes(), first) || h.Get("Content-Type") != "image/png" ||
			h.Get("ETag") != `"`+v+`"` || h.Get("Cache-Control") != "private, no-cache" || h.Get("X-Content-Type-Options") != "nosniff" ||
			h.Get("Content-Security-Policy") != "default-src 'none'" {
			t.Fatalf("GET /avatar/poster%s: %d %v (%d bytes)", q, w.Code, h, w.Body.Len())
		}
	}
	if w := getPoster(t, pl, "", "full", http.Header{"If-None-Match": {`"` + v + `"`}}); w.Code != http.StatusNotModified || w.Body.Len() != 0 {
		t.Fatalf("If-None-Match its version: %d (%d bytes)", w.Code, w.Body.Len())
	}
	if w := getPoster(t, pl, "", "full", http.Header{"If-None-Match": {`"0000000000000000"`}}); w.Code != http.StatusOK {
		t.Fatalf("If-None-Match another version: %d", w.Code)
	}
	if w := getPoster(t, pl, "", "extension", nil); w.Code != http.StatusForbidden {
		t.Fatalf("another extension got the poster: %d", w.Code)
	}

	refreshed(t, pl) // the same portrait: the service's 304
	if req := svc.last(); req.Header.Get("If-None-Match") != `W/"portrait-1"` {
		t.Fatalf("not revalidated with the service's ETag: %q", req.Header.Get("If-None-Match"))
	}
	if pl.posters.version() != v || changes.Load() != 1 {
		t.Fatalf("a 304 changed the poster: %q, %d changes", pl.posters.version(), changes.Load())
	}

	second := jpegOf(t, 48, 64)
	svc.answer(posterAnswer{ctype: "image/jpeg; charset=binary", body: second, etag: `"portrait-2"`})
	refreshed(t, pl)
	v2 := pl.posters.version()
	if v2 == v || len(v2) != 16 || changes.Load() != 2 {
		t.Fatalf("a new portrait: version %q (was %q), %d changes", v2, v, changes.Load())
	}
	if w := getPoster(t, pl, "", "full", nil); w.Header().Get("Content-Type") != "image/jpeg" || !bytes.Equal(w.Body.Bytes(), second) {
		t.Fatalf("the new portrait is not served: %v", w.Header())
	}

	svc.answer(posterAnswer{status: http.StatusNotFound, body: []byte("404 page not found")})
	refreshed(t, pl)
	if pl.posters.version() != "" || changes.Load() != 3 {
		t.Fatalf("a 404 kept the poster: %q, %d changes", pl.posters.version(), changes.Load())
	}
	if w := getPoster(t, pl, "", "full", nil); w.Code != http.StatusNotFound {
		t.Fatalf("no poster: %d", w.Code)
	}

	out := logs.String()
	for _, secret := range []string{"sk-avatar-secret-7", strings.TrimPrefix(svc.srv.URL, "http://"), "mira-2"} {
		if strings.Contains(out, secret) {
			t.Fatalf("the log carries %q:\n%s", secret, out)
		}
	}
	for _, line := range []string{"avatar: poster " + v + " (png, ", "avatar: poster " + v2 + " (jpeg, ", "avatar: no poster (HTTP 404)"} {
		if !strings.Contains(out, line) {
			t.Fatalf("the log has no %q:\n%s", line, out)
		}
	}
}

// Without a key no Authorization goes, and without an avatar id no query; a plugin without an avatar has no poster and
// asks nothing.
func TestAvatarPosterWithoutKeyOrID(t *testing.T) {
	svc := newFakePosterService(t, posterAnswer{ctype: "image/png", body: pngOf(t, 8, 8, 1)})
	pl := posterPlugin(t, svc, "", "", &syncBuffer{})
	refreshed(t, pl)
	if req := svc.last(); req == nil || req.Header.Get("Authorization") != "" || req.URL.RawQuery != "" {
		t.Fatalf("asked %+v", req)
	}
	none := New(Config{}, "http://127.0.0.1:1", "", log.New(io.Discard, "", 0))
	none.posters.refresh() // a nil poster: nothing to ask
	if none.posters != nil || none.posters.version() != "" {
		t.Fatal("a plugin without an avatar has a poster")
	}
	if w := getPoster(t, none, "", "full", nil); w.Code != http.StatusNotFound {
		t.Fatalf("no avatar: %d", w.Code)
	}
}

// What each answer of the service does to a poster the extension has: a 5xx, a timeout or a lost connection keep it;
// a redirect (never followed: the key goes nowhere else), another status, or a 200 that is not a PNG, JPEG or WebP of
// its declared type within 4 MiB and 4096 pixels a side, leave none; a WebP is taken.
func TestAvatarPosterAnswers(t *testing.T) {
	defer func(most int, wait time.Duration) { avatarPosterMost, avatarPosterWait = most, wait }(avatarPosterMost, avatarPosterWait)
	avatarPosterWait = 300 * time.Millisecond
	elsewhere := newFakePosterService(t, posterAnswer{ctype: "image/png", body: pngOf(t, 8, 8, 2)})
	good := posterAnswer{ctype: "image/png", body: pngOf(t, 32, 32, 9)}
	svc := newFakePosterService(t, good)
	pl := posterPlugin(t, svc, "sk-avatar-secret-8", "", &syncBuffer{})
	big := make([]byte, 0, 6000)
	for len(big) < 5000 {
		big = append(big, pngOf(t, 16, 16, uint8(len(big)))...)
	}
	cases := []struct {
		name string
		ans  posterAnswer
		kept bool   // the poster before it stays
		typ  string // else: the new poster's type ("" none)
	}{
		{name: "5xx", ans: posterAnswer{status: http.StatusServiceUnavailable}, kept: true},
		{name: "no answer in time", ans: posterAnswer{wait: make(chan struct{}), ctype: "image/png", body: pngOf(t, 4, 4, 3)}, kept: true},
		{name: "a 405 (no such endpoint)", ans: posterAnswer{status: http.StatusMethodNotAllowed}},
		{name: "a 401", ans: posterAnswer{status: http.StatusUnauthorized}},
		{name: "a redirect", ans: posterAnswer{status: http.StatusFound, location: elsewhere.srv.URL + "/launch/poster"}},
		{name: "a 204", ans: posterAnswer{status: http.StatusNoContent}},
		{name: "an empty 200", ans: posterAnswer{ctype: "image/png"}},
		{name: "HTML", ans: posterAnswer{ctype: "text/html", body: []byte("<html><body>hi</body></html>")}},
		{name: "SVG", ans: posterAnswer{ctype: "image/svg+xml", body: []byte(`<svg xmlns="http://www.w3.org/2000/svg"/>`)}},
		{name: "not an image type", ans: posterAnswer{ctype: "application/octet-stream", body: pngOf(t, 8, 8, 4)}},
		{name: "JPEG bytes said to be PNG", ans: posterAnswer{ctype: "image/png", body: jpegOf(t, 8, 8)}},
		{name: "over 4096 pixels a side", ans: posterAnswer{ctype: "image/png", body: pngOf(t, 4097, 1, 5)}},
		{name: "over the size limit", ans: posterAnswer{ctype: "image/png", body: big}},
		{name: "WebP", ans: posterAnswer{ctype: "image/webp", body: webpOf(300, 200)}, typ: "image/webp"},
		{name: "JPEG", ans: posterAnswer{ctype: "IMAGE/JPEG", body: jpegOf(t, 20, 10)}, typ: "image/jpeg"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			avatarPosterMost = 4096
			svc.answer(good)
			refreshed(t, pl)
			before := pl.posters.version()
			if before == "" {
				t.Fatal("no poster to start from")
			}
			svc.answer(tc.ans)
			refreshed(t, pl)
			if tc.ans.wait != nil {
				close(tc.ans.wait)
			}
			got := pl.posters.current()
			switch {
			case tc.kept:
				if got == nil || got.version != before {
					t.Fatalf("the poster was not kept: %+v", got)
				}
			case tc.typ == "":
				if got != nil {
					t.Fatalf("a poster after it: %s %s", got.ctype, got.version)
				}
			default:
				if got == nil || got.ctype != tc.typ || !bytes.Equal(got.body, tc.ans.body) {
					t.Fatalf("not taken: %+v", got)
				}
			}
		})
	}
	if elsewhere.count() != 0 {
		t.Fatalf("the redirect was followed: %d requests elsewhere", elsewhere.count())
	}
}

// A call that negotiated the avatar asks the service at its start in the background: its ready does not wait (the
// service holds its answer), and the poster it brings comes in an avatar frame with the state as it is. A new portrait
// at the service is another such frame, none is one without poster, and every state change carries the poster. A
// call whose ready goes after the poster is known names it in ready.avatar.poster.
func TestAvatarPosterOnCall(t *testing.T) {
	hold := make(chan struct{})
	portrait := pngOf(t, 64, 64, 77)
	svc := newFakePosterService(t, posterAnswer{ctype: "image/png", body: portrait, etag: `"p1"`, wait: hold})
	fake := newFakeAvatar()
	ac := newAvatarCallWith(t, true, true, 480*10, fake, func(c *Config) { c.AvatarURL = svc.srv.URL + "/launch" })
	ready := ac.a.until(ofType("ready"))
	av, _ := ready["avatar"].(map[string]any)
	if av == nil || av["state"] != avatarStarting {
		t.Fatalf("ready: %v", ready)
	}
	if _, has := av["poster"]; has {
		t.Fatalf("a poster in ready before the service answered: %v", av)
	}
	waitForWithin(t, 10*time.Second, "the call's start to ask the service", func() bool { return svc.count() == 1 })
	close(hold)
	f := ac.a.until(ofType("avatar"))
	v := ac.pl.posters.version()
	if len(v) != 16 || f["poster"] != v || f["state"] != avatarStarting {
		t.Fatalf("the poster's frame: %v (version %q)", f, v)
	}

	s := fake.session(t)
	s.ev.video(keyAU(), true, 0)
	if f := ac.a.until(ofType("avatar")); f["state"] != avatarLive || f["poster"] != v {
		t.Fatalf("live without its poster: %v", f)
	}

	svc.answer(posterAnswer{ctype: "image/png", body: pngOf(t, 64, 64, 78), etag: `"p2"`})
	refreshed(t, ac.pl)
	f = ac.a.until(ofType("avatar"))
	if v2 := ac.pl.posters.version(); f["state"] != avatarLive || f["poster"] != v2 || v2 == v {
		t.Fatalf("a new portrait: %v (version %q, was %q)", f, v2, v)
	}

	// A second call on the same extension: its ready names the poster it already has.
	a2 := dialApp(t, ac.pl, boundStart("a1", avatarStartMore))
	r2 := a2.until(ofType("ready"))
	if av2, _ := r2["avatar"].(map[string]any); av2 == nil || av2["poster"] != ac.pl.posters.version() {
		t.Fatalf("the second call's ready: %v", r2)
	}
	refreshed(t, ac.pl) // the second call's own request (a 304) is over

	svc.answer(posterAnswer{status: http.StatusNotFound})
	refreshed(t, ac.pl)
	f = ac.a.until(ofType("avatar"))
	if _, has := f["poster"]; has || f["state"] != avatarLive {
		t.Fatalf("no poster: %v", f)
	}
	raw, _ := json.Marshal(f)
	if strings.Contains(string(raw), "reason") {
		t.Fatalf("a reason on a live frame: %s", raw)
	}
}
