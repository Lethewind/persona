package voice

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"image/png"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"golang.org/x/image/webp"
)

// The avatar's poster (docs/assistant/voice.md "Avatar", "Poster"): the portrait the avatar service renders now, which
// the apps show in the video's place whenever a call that negotiated the avatar has no video to show. The extension
// asks the service for it (GET <avatar_url>/poster) when it starts and at the start of every avatar call, in the
// background, keeps it in memory and serves it at GET /avatar/poster; ready.avatar and the avatar frame name its
// version. A service without the endpoint gives no poster, and every call is as it was.

// The poster's limits and the wait for the service's answer (variables for tests).
var (
	avatarPosterMost = 4 << 20         // bytes
	avatarPosterSide = 4096            // pixels a side
	avatarPosterWait = 5 * time.Second // the whole request, body included
)

// avatarPosterHTTP sends the poster's requests: the dialect's client, which follows no redirect, so the key goes to
// avatar_url's origin only.
var avatarPosterHTTP = avatarHTTP

// codeAvatarPosterNone is GET /avatar/poster's 404 when the extension has no poster.
const codeAvatarPosterNone = "avatar_poster_none"

// The picture types a poster may be.
const (
	posterPNG  = "image/png"
	posterJPEG = "image/jpeg"
	posterWebP = "image/webp"
)

// avatarPoster is one poster as the extension keeps it. Never changed once made: a new answer is a new one.
type avatarPoster struct {
	body    []byte
	ctype   string // posterPNG, posterJPEG or posterWebP
	version string // the first 16 hex digits of the body's SHA-256
	etag    string // the service's ETag, sent back as If-None-Match ("" when it gave none)
}

// avatarPosters asks the avatar service for its poster and keeps the last answer. The zero of a nil one is no poster.
type avatarPosters struct {
	url      string // <avatar_url>/poster
	avatarID string
	key      string
	client   *http.Client
	logf     func(string, ...any)
	changed  func() // after the poster's version changed, never with mu held
	// base is the context a request lives in (the extension's own: it ends when the extension stops).
	base func() context.Context

	mu       sync.Mutex
	cur      *avatarPoster
	asking   bool // a request is under way: another refresh takes its answer
	answered bool // the service answered once (a first "no poster" is logged; later ones only when one goes)
}

// newAvatarPosters is the poster of ep's service (nil when there is no avatar).
func newAvatarPosters(ep AvatarEndpoint, client *http.Client, logf func(string, ...any), changed func()) *avatarPosters {
	if !ep.Configured() {
		return nil
	}
	return &avatarPosters{url: strings.TrimRight(ep.url, "/") + "/poster", avatarID: ep.avatarID, key: ep.key,
		client: client, logf: logf, changed: changed, base: context.Background}
}

// version is the current poster's version, "" when there is none.
func (p *avatarPosters) version() string {
	if c := p.current(); c != nil {
		return c.version
	}
	return ""
}

// current is the poster the extension keeps (nil: none).
func (p *avatarPosters) current() *avatarPoster {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.cur
}

// refresh asks the service again in the background unless a request is under way; it never waits.
func (p *avatarPosters) refresh() {
	if p == nil {
		return
	}
	p.mu.Lock()
	if p.asking {
		p.mu.Unlock()
		return
	}
	p.asking = true
	p.mu.Unlock()
	go p.ask()
}

// What an answer of the service does to the poster.
const (
	posterKeep = iota // no answer, or one that says nothing (5xx): what is kept stays
	posterSame        // 304: unchanged
	posterNone        // no poster
	posterNew         // this picture
)

// ask makes one request and takes its answer (refresh's goroutine; p.asking is set).
func (p *avatarPosters) ask() {
	ctx, cancel := context.WithTimeout(p.base(), avatarPosterWait)
	defer cancel()
	p.mu.Lock()
	etag := ""
	if p.cur != nil {
		etag = p.cur.etag
	}
	p.mu.Unlock()
	what, img, why := p.fetch(ctx, etag)
	p.mu.Lock()
	p.asking = false
	before := p.cur
	first := !p.answered
	switch what {
	case posterNone:
		p.cur, p.answered = nil, true
	case posterNew:
		p.cur, p.answered = img, true
	case posterSame:
		p.answered = true
	}
	after := p.cur
	p.mu.Unlock()
	switch {
	case what == posterKeep && before != nil:
		p.logf("avatar: poster kept (%s)", why)
	case what == posterKeep:
		p.logf("avatar: no poster yet (%s)", why)
	case what == posterNone && (before != nil || first):
		p.logf("avatar: no poster (%s)", why)
	case what == posterNew && (before == nil || before.version != after.version):
		p.logf("avatar: poster %s (%s)", after.version, why)
	}
	if before.versionOr() != after.versionOr() && p.changed != nil {
		p.changed()
	}
}

func (a *avatarPoster) versionOr() string {
	if a == nil {
		return ""
	}
	return a.version
}

// fetch is one GET <avatar_url>/poster: what its answer does, the picture when it is a new one, and why, for the log
// (never an address or a key).
func (p *avatarPosters) fetch(ctx context.Context, etag string) (what int, img *avatarPoster, why string) {
	u := p.url
	if p.avatarID != "" {
		u += "?avatar_id=" + url.QueryEscape(p.avatarID)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return posterNone, nil, "the address is not a request's"
	}
	req.Header.Set("Accept", posterPNG+", "+posterJPEG+", "+posterWebP)
	if p.key != "" {
		req.Header.Set("Authorization", "Bearer "+p.key)
	}
	if etag != "" {
		req.Header.Set("If-None-Match", etag)
	}
	resp, err := p.client.Do(req)
	if err != nil {
		return posterKeep, nil, avatarRequestError(err).Error()
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		// What a refusal says is not read, but a little of it is, so the connection can serve the next request.
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))
	}
	status := fmt.Sprintf("HTTP %d", resp.StatusCode)
	switch {
	case resp.StatusCode == http.StatusNotModified && etag != "":
		return posterSame, nil, status
	case resp.StatusCode >= 500 && resp.StatusCode <= 599:
		return posterKeep, nil, status
	case resp.StatusCode != http.StatusOK:
		return posterNone, nil, status // 404 or 405: a service without the endpoint; a redirect is never followed
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, int64(avatarPosterMost)+1))
	if err != nil {
		return posterKeep, nil, avatarRequestError(err).Error()
	}
	if len(body) > avatarPosterMost {
		return posterNone, nil, fmt.Sprintf("over %d bytes", avatarPosterMost)
	}
	ctype, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	w, h, err := posterSize(ctype, body)
	if err != nil {
		return posterNone, nil, err.Error()
	}
	sum := sha256.Sum256(body)
	img = &avatarPoster{body: body, ctype: ctype, version: hex.EncodeToString(sum[:8]), etag: posterETag(resp.Header.Get("ETag"))}
	return posterNew, img, fmt.Sprintf("%s, %d bytes, %dx%d", strings.TrimPrefix(ctype, "image/"), len(body), w, h)
}

// posterSize reads the picture's size from its header: body must be a picture of ctype (one of the three), at most
// avatarPosterSide pixels a side.
func posterSize(ctype string, body []byte) (w, h int, err error) {
	var cfg image.Config
	switch strings.ToLower(ctype) {
	case posterPNG:
		cfg, err = png.DecodeConfig(bytes.NewReader(body))
	case posterJPEG:
		cfg, err = jpeg.DecodeConfig(bytes.NewReader(body))
	case posterWebP:
		cfg, err = webp.DecodeConfig(bytes.NewReader(body))
	default:
		return 0, 0, errors.New("not a PNG, JPEG or WebP")
	}
	if err != nil {
		return 0, 0, fmt.Errorf("not a picture of its type (%s)", strings.TrimPrefix(ctype, "image/"))
	}
	if cfg.Width < 1 || cfg.Height < 1 || cfg.Width > avatarPosterSide || cfg.Height > avatarPosterSide {
		return 0, 0, fmt.Errorf("%dx%d, outside 1..%d pixels a side", cfg.Width, cfg.Height, avatarPosterSide)
	}
	return cfg.Width, cfg.Height, nil
}

// posterETag is the service's ETag as it can go back in If-None-Match: printable ASCII, at most 256 bytes; else none.
func posterETag(v string) string {
	v = strings.TrimSpace(v)
	if len(v) > 256 {
		return ""
	}
	for i := 0; i < len(v); i++ {
		if v[i] < 0x20 || v[i] > 0x7e {
			return ""
		}
	}
	return v
}

// serveAvatarPoster is GET /avatar/poster (docs/assistant/voice.md "Avatar", "Poster"): the poster the extension keeps,
// for the user's own devices only (another extension calling the voice extension does not get it). It never asks the
// service. The ETag is the poster's version; If-None-Match naming it is 304. A ?v= the app adds to key its own cache is
// ignored.
func (pl *Plugin) serveAvatarPoster(w http.ResponseWriter, r *http.Request) {
	if _, ok := callerRole(r, roleFull); !ok {
		writeHTTPJSON(w, http.StatusForbidden, map[string]any{"error": "the avatar's poster is for the user's own devices", "code": codeForbidden})
		return
	}
	img := pl.posters.current()
	if img == nil {
		writeHTTPJSON(w, http.StatusNotFound, map[string]any{"error": "no avatar poster", "code": codeAvatarPosterNone})
		return
	}
	h := w.Header()
	h.Set("Content-Type", img.ctype)
	h.Set("ETag", `"`+img.version+`"`)
	h.Set("Cache-Control", "private, no-cache")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "default-src 'none'") // a picture: nothing in it may run or load
	http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(img.body))
}

// posterChanged tells every avatar call of the new poster (or that there is none): avatarCalls holds them from their
// negotiation on, and one whose ready has not gone yet reads it then.
func (pl *Plugin) posterChanged() {
	pl.avatarCalls.Range(func(_, v any) bool {
		v.(*conversation).avatarPosterNews()
		return true
	})
}

// avatarPosterNews sends the app the avatar frame with the state as it is and the poster as it is now, when the poster
// is not the one it was last told (mu not held).
func (c *conversation) avatarPosterNews() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.av == nil || c.closed || !c.started || c.pl.posters.version() == c.av.poster {
		return
	}
	c.sendApp(c.avatarFrame())
}
