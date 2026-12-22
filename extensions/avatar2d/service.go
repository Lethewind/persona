package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"image/png"
	"io"
	"log"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona-extensions/extensions/avatar2d/internal/codec"
	"github.com/nwverse/persona-extensions/extensions/avatar2d/internal/listen"
	"github.com/nwverse/persona-extensions/extensions/avatar2d/internal/rig"
	"github.com/nwverse/persona-extensions/extensions/avatar2d/internal/store"
	"golang.org/x/time/rate"
)

func text(v any) string { s, _ := v.(string); return s }
func integer(v any) int {
	switch n := v.(type) {
	case int:
		return n
	case float64:
		if n == math.Trunc(n) && n < 1<<31 && n >= 0 {
			return int(n)
		}
	}
	return 0
}
func respond(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
func refuse(w http.ResponseWriter, code int, why string) { respond(w, code, Doc{"error": why}) }

type poster struct {
	data []byte
	etag string
}
type view struct {
	pack        *rig.Pack
	expressions []string
	listen      listen.Rules
	posters     []poster
	owner       *character
}

func (v *view) poster(i int) poster { return v.posters[i] }
func (v *view) controls(i int) Doc  { return controls(v.pack, v.expressions, i) }

// controls is the avatar controls declaration of /launch and /health.
// listen.v1 adds persona.avatar.motion to the v1 RPCs.
func controls(p *rig.Pack, expressions []string, variant int) Doc {
	vs := p.Variants()
	return Doc{"version": 1, "expressions": expressions, "variants": vs, "variant": vs[variant]["id"], "extensions": []string{listen.Extension}}
}

type character struct {
	pack          *rig.Pack
	meta, quality Doc
	side          int
	variant       atomic.Int32
	mu            sync.Mutex
	cached        []*view
}

func (c *character) view(w, h int) (*view, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, v := range c.cached {
		if v.pack.W == w && v.pack.H == h {
			return v, nil
		}
	}
	p, err := c.pack.View(w, h)
	if err != nil {
		return nil, err
	}
	r := rig.NewRenderer(p)
	l := p.Listen()
	v := &view{pack: p, owner: c, expressions: rig.Expressions(p), listen: listen.Rules{React: l.React, IntensityMax: l.IntensityMax}}
	for i := range p.Variants() {
		var b bytes.Buffer
		if err = png.Encode(&b, r.Render(rig.Rest(i))); err != nil {
			return nil, err
		}
		v.posters = append(v.posters, poster{b.Bytes(), fmt.Sprintf(`"%x"`, sha256.Sum256(b.Bytes()))})
	}
	if len(c.cached) == 4 {
		c.cached = c.cached[1:]
	}
	c.cached = append(c.cached, v)
	return v, nil
}
func (c *character) square(side int) int {
	f := c.pack.Frame(1)
	return max(64, min(side, f[2], f[3])&^1)
}
func (s *service) load(dir string, meta Doc) (*character, error) {
	p, err := rig.Load(dir)
	if err != nil {
		return nil, err
	}
	c := &character{pack: p, meta: meta}
	c.variant.Store(int32(max(0, p.VariantIndex(text(meta["variant"])))))
	budget := 80. / float64(s.app.cfg.Max)
	sides, sizes := Doc{}, Doc{}
	var over []string
	c.quality = Doc{"budget_ms": budget, "sizes": sizes, "sides": sides}
	for _, wh := range [][2]int{{c.square(512), c.square(512)}, {c.square(720), c.square(720)}, {448, 768}} {
		w, h := wh[0], wh[1]
		if w == h && sides[strconv.Itoa(w)] != nil {
			continue
		}
		v, err := c.view(w, h)
		if err != nil {
			return nil, err
		}
		render, encode := s.selfTest(v)
		metric := Doc{"render_ms": render}
		// Opus, RTP and the room add about a millisecond a frame. Without the
		// codec (tests), allow for the encoder by size as well.
		estimate := render + 1
		if encode > 0 {
			metric["encode_ms"] = encode
			estimate += encode
		} else {
			estimate += 6 * float64(w*h) / (448 * 768)
		}
		metric["estimate_ms"] = estimate
		key := fmt.Sprintf("%dx%d", w, h)
		if estimate > budget {
			metric["over_budget"] = true
			over = append(over, key)
		}
		if w == h {
			sides[strconv.Itoa(w)] = metric
			if c.side == 0 || estimate <= budget {
				c.side = w
			}
		} else {
			sizes[key] = metric
			c.quality["ms_per_mpx"] = estimate * 1e6 / float64(w*h)
		}
	}
	if side, err := strconv.Atoi(s.app.cfg.Quality); err == nil {
		c.side = c.square(side)
		c.quality["fixed"] = true
	}
	c.quality["pick"] = c.side
	c.quality["over_budget"] = over
	if len(over) > 0 {
		log.Printf("avatar2d: pack %s: self-test estimates more than %.1f ms a frame at %s; calls that ask for these sizes still get them", p.ID, budget, strings.Join(over, ", "))
	}
	return c, nil
}

// Frames for the self-test: a reply with mouth shapes held for two frames
// each and the head moving with them, a nod, then a blink and idle motion
// after the reply. A still pose renders and encodes cheaper than a call.
func selfTestStates(p *rig.Pack, n int) []rig.State {
	a := rig.NewAnimator(p, 25, 33, 0)
	a.ReplyStarted()
	a.Expression("nod", 1, -1, 0, "")
	mouths := []string{"A", "O", "X", "I", "E", "U", "X", "A"}
	out := make([]rig.State, 0, n)
	for i := range n {
		if i == n*5/8 {
			a.ReplyEnded()
			a.Expression("blink", 1, -1, a.Frame, "")
		}
		mouth := mouths[i/2%len(mouths)]
		if i >= n*5/8 {
			mouth = "X"
		}
		out = append(out, a.Step(mouth, .3+.6*float64(i%3)/2))
	}
	return out
}

// selfTestFrames frames are rendered, converted and, when the codec is
// loaded, encoded at 25 frames a second. Between frames the CPU idles as in a
// call, and a frame then costs far more than in a tight loop, so pacing is
// what makes the estimate match a call. A call's cost is an average, so this
// returns mean milliseconds without the first two frames (new buffers and
// the key frame) and the slowest two.
var selfTestFrames, selfTestPace = 16, 40 * time.Millisecond

func (s *service) selfTest(v *view) (render, encode float64) {
	w, h := v.pack.W, v.pack.H
	r := rig.NewRenderer(v.pack)
	yuv := make([]byte, w*h*3/2)
	var enc *codec.Encoder
	if s.lib != nil {
		if e, err := s.lib.New(w, h, 25); err == nil {
			enc = e
			defer enc.Close()
		}
	}
	states := selfTestStates(v.pack, selfTestFrames)
	renders, encodes := make([]float64, len(states)), make([]float64, len(states))
	start := time.Now()
	for i, st := range states {
		time.Sleep(time.Until(start.Add(time.Duration(i) * selfTestPace)))
		t0 := time.Now()
		i420(yuv, r.Render(st).Pix, w, h)
		t1 := time.Now()
		if enc != nil {
			if _, err := enc.Encode(yuv); err != nil {
				enc = nil
			}
		}
		renders[i] = float64(t1.Sub(t0)) / 1e6
		encodes[i] = float64(time.Since(t1)) / 1e6
	}
	render = typical(renders)
	if enc != nil {
		encode = typical(encodes)
	}
	return render, encode
}
func typical(ms []float64) float64 {
	if len(ms) > 4 {
		ms = ms[2:]
	}
	ms = slices.Clone(ms)
	slices.Sort(ms)
	if len(ms) > 4 {
		ms = ms[:len(ms)-2]
	}
	sum := 0.
	for _, v := range ms {
		sum += v
	}
	return sum / float64(len(ms))
}

// selectView picks the size of a call. A size the caller asks for is never
// reduced for CPU: the estimate is returned so that an over-budget call can
// be logged and reported instead.
func (c *character) selectView(video Doc) (*view, Doc, float64, error) {
	w, h := integer(video["width"]), integer(video["height"])
	var reasons []string
	from := []any{video["width"], video["height"]}
	if video["width"] == nil && video["height"] == nil {
		w = c.side
		if wish := integer(video["max_side"]); wish >= 128 && wish < w {
			w = wish &^ 1
		}
		h = w
	} else if min(w, h) < 64 {
		w, h = c.side, c.side
		reasons = append(reasons, "invalid_size")
	} else {
		if (w|h)&15 != 0 {
			reasons = append(reasons, "multiple_of_16")
		}
		w &^= 15
		h &^= 15
		if max(w, h) > 2048 {
			f := 2048 / float64(max(w, h))
			w, h = max(64, int(float64(w)*f)&^15), max(64, int(float64(h)*f)&^15)
			reasons = append(reasons, "max_size")
		}
	}
	var capped Doc
	if len(reasons) > 0 {
		capped = Doc{"from": from, "reason": strings.Join(reasons, "+")}
	}
	v, err := c.view(w, h)
	return v, capped, c.quality["ms_per_mpx"].(float64) * float64(w*h) / 1e6, err
}

type counters struct{ frames, analysis, render atomic.Int64 }

func (c *counters) cpu() Doc {
	n := c.frames.Load()
	d := Doc{"frames": n, "render_ms_avg": nil, "visemes_ms_avg": nil}
	if n > 0 {
		d["render_ms_avg"] = float64(c.render.Load()) / float64(n) / 1e6
		d["visemes_ms_avg"] = float64(c.analysis.Load()) / float64(n) / 1e6
	}
	return d
}

type service struct {
	app     *app
	lib     *codec.Library
	key     string
	started time.Time
	store   *store.Store
	stats   counters
	// launches whose estimate was over the CPU budget
	overBudget atomic.Int64
	mutations  sync.Mutex
	active     atomic.Pointer[character]
	mu         sync.Mutex
	calls      map[string]*session
	recent     []Doc
	historyMu  sync.Mutex
	statsPath  string
	othersMu   sync.Mutex
	others     []loaded
}

func (s *service) sessions() []*session {
	s.mu.Lock()
	defer s.mu.Unlock()
	list := make([]*session, 0, len(s.calls))
	for _, call := range s.calls {
		list = append(list, call)
	}
	return list
}
func (s *service) refresh(now bool) (Doc, error) {
	dir := s.app.cfg.Pack
	meta := Doc{"source": "local"}
	var err error
	if dir == "" {
		dir, meta, err = s.store.Active()
		if err != nil {
			return nil, err
		}
		if dir == "" {
			res := s.store.InstallPlaceholder(placeholder)
			if res["ok"] != true {
				return nil, fmt.Errorf("cannot install placeholder: %v", res["errors"])
			}
			dir, meta, err = s.store.Active()
			if err != nil {
				return nil, err
			}
			if dir == "" {
				return nil, errors.New("missing placeholder")
			}
		}
	} else {
		if b, e := os.ReadFile(filepath.Join(s.app.data, "local_state.json")); e == nil {
			var state Doc
			_ = json.Unmarshal(b, &state)
			meta["variant"] = state["variant"]
		}
	}
	c, err := s.load(dir, meta)
	if err != nil {
		return nil, err
	}
	v, err := c.view(c.side, c.side)
	if err != nil {
		return nil, err
	}
	s.active.Store(c)
	i := int(c.variant.Load())
	switched := 0
	if now {
		for _, call := range s.sessions() {
			p := call.current.Load().pack
			other, e := c.view(p.W, p.H)
			if e != nil {
				continue
			}
			select {
			case call.swaps <- change{other, i}:
				switched++
			default:
			}
		}
	}
	return Doc{"pack": c.pack.ID, "version": meta["version"], "variant": meta["variant"], "sessions_switched": switched, "poster": v.poster(i).etag}, nil
}
func (s *service) variantChanged(v *view, i int) {
	s.mutations.Lock()
	defer s.mutations.Unlock()
	c := s.active.Load()
	if v.owner != c {
		return
	}
	id := text(v.pack.Variants()[i]["id"])
	if s.app.cfg.Pack != "" {
		b, _ := json.Marshal(Doc{"variant": id})
		path := filepath.Join(s.app.data, "local_state.json")
		f, e := os.CreateTemp(s.app.data, ".variant-")
		if e == nil {
			defer os.Remove(f.Name())
			_, e = f.Write(b)
			if f.Close() == nil && e == nil {
				_ = os.Rename(f.Name(), path)
			}
		}
	} else {
		_, _ = s.store.SetActive(c.pack.ID, integer(c.meta["version"]), id)
	}
	c.variant.Store(int32(i))
	s.app.Invalidate()
}
func (s *service) resolve(id string) (*character, error) {
	c := s.active.Load()
	if id == "" || id == c.pack.ID {
		return c, nil
	}
	for _, item := range s.store.Packs(false) {
		if item["id"] == id && item["source"] != "local" {
			n := integer(item["version"])
			if n > 0 && filepath.IsLocal(id) && filepath.Base(id) == id && id != "." {
				return s.other(filepath.Join(s.app.data, "packs", id, strconv.Itoa(n)), item)
			}
		}
	}
	return nil, errors.New("unknown avatar_id")
}

// other loads a library pack that is not the active one. Versions never
// change on disk, so the last two stay loaded and their self-test is paid once.
func (s *service) other(dir string, meta Doc) (*character, error) {
	s.othersMu.Lock()
	defer s.othersMu.Unlock()
	for _, o := range s.others {
		if o.dir == dir {
			return o.c, nil
		}
	}
	c, err := s.load(dir, meta)
	if err != nil {
		return nil, err
	}
	s.others = append(s.others[max(0, len(s.others)-1):], loaded{dir, c})
	return c, nil
}

type loaded struct {
	dir string
	c   *character
}

func (s *service) launch(w http.ResponseWriter, r *http.Request) {
	var body launchRequest
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 128<<10)).Decode(&body) != nil || body.Room == "" || body.Token == "" || body.URL == "" {
		refuse(w, 400, "bad request")
		return
	}
	parsed, err := url.Parse(body.URL)
	if err != nil || parsed.Host == "" || parsed.User != nil || !slices.Contains([]string{"ws", "wss", "http", "https"}, parsed.Scheme) {
		refuse(w, 400, "bad request")
		return
	}
	c, err := s.resolve(body.ID)
	if err != nil {
		refuse(w, 404, "unknown avatar_id")
		return
	}
	i := c.pack.VariantIndex(body.Variant)
	if i < 0 {
		i = int(c.variant.Load())
	}
	v, cap, estimate, err := c.selectView(body.Video)
	if err != nil {
		refuse(w, 400, "invalid video size")
		return
	}
	budget := c.quality["budget_ms"].(float64)
	s.mu.Lock()
	if s.calls[body.Room] != nil {
		s.mu.Unlock()
		refuse(w, 409, "exists")
		return
	}
	if len(s.calls) >= s.app.cfg.Max {
		s.mu.Unlock()
		refuse(w, 503, "busy")
		return
	}
	ctx, cancel := context.WithCancel(s.app.ctx)
	call := &session{
		ctx:       ctx,
		cancel:    cancel,
		request:   body,
		initial:   i,
		marker:    s.app.marker,
		lib:       s.lib,
		onVariant: s.variantChanged,
		stats:     &s.stats,
		started:   time.Now(),
		swaps:     make(chan change, 1),
		limiter:   rate.NewLimiter(10, 10),
	}
	if estimate > budget {
		call.overBudget = estimate
		s.overBudget.Add(1)
	}
	call.current.Store(v)
	s.calls[body.Room] = call
	s.mu.Unlock()
	// The hub must not upgrade or stop the extension until serveCall ends.
	s.app.busy.add(1)
	if estimate > budget {
		log.Printf("avatar2d: call at %dx%d estimated at %.1f ms a frame, over the %.1f ms budget; sending the size asked for", v.pack.W, v.pack.H, estimate, budget)
	}
	go s.serveCall(call)
	out := Doc{"width": v.pack.W, "height": v.pack.H}
	if cap != nil {
		out["capped"] = cap
	}
	respond(w, 201, Doc{"session_id": body.Room, "video": out, "controls": v.controls(i)})
}
func (s *service) serveCall(c *session) {
	reason := "ended"
	defer func() {
		if recover() != nil {
			reason = "error"
		}
		c.cancel()
		s.mu.Lock()
		delete(s.calls, c.request.Room)
		s.mu.Unlock()
		s.app.busy.add(-1)
		s.record(c.report(reason))
	}()
	// A session ended by the voice side (DELETE, a deleted room, the agent
	// leaving) while it was still joining makes the join fail. That is how
	// the call ended, not an error.
	if err := c.run(); err != nil && c.ctx.Err() == nil {
		reason = "error"
	}
}
func (s *service) end(w http.ResponseWriter, r *http.Request) {
	sid := r.PathValue("sid")
	s.mu.Lock()
	c := s.calls[sid]
	s.mu.Unlock()
	if c == nil {
		refuse(w, 404, "not found")
		return
	}
	c.cancel()
	respond(w, 200, Doc{"session_id": sid, "ended": true})
}
func (s *service) poster(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	c, err := s.resolve(q.Get("avatar_id"))
	if err != nil {
		refuse(w, 404, "no poster")
		return
	}
	video := Doc{}
	for _, k := range []string{"width", "height"} {
		if q.Has(k) {
			n, _ := strconv.Atoi(q.Get(k))
			video[k] = n
		}
	}
	v, _, _, err := c.selectView(video)
	if err != nil {
		refuse(w, 400, "invalid video size")
		return
	}
	p := v.poster(int(c.variant.Load()))
	hdr := w.Header()
	hdr.Set("ETag", p.etag)
	hdr.Set("Cache-Control", "private, no-cache")
	hdr.Set("X-Content-Type-Options", "nosniff")
	hdr.Set("X-Avatar-Size", fmt.Sprintf("%dx%d", v.pack.W, v.pack.H))
	for _, tag := range strings.Split(r.Header.Get("If-None-Match"), ",") {
		t := strings.TrimSpace(tag)
		if t == "*" || strings.TrimPrefix(t, "W/") == p.etag {
			w.WriteHeader(304)
			return
		}
	}
	hdr.Set("Content-Type", "image/png")
	_, _ = w.Write(p.data)
}
func (s *service) history(n int) []Doc {
	s.historyMu.Lock()
	defer s.historyMu.Unlock()
	return append([]Doc{}, s.recent[:min(n, len(s.recent))]...)
}
func (s *service) status(management, detail bool) Doc {
	c := s.active.Load()
	p := c.pack
	i := int(c.variant.Load())
	vs := p.Variants()
	canvas := []int{p.W, p.H}
	size := []int{c.side, c.side}
	sessions := len(s.sessions())
	d := s.app.Status()
	d["sessions"], d["max_sessions"] = sessions, s.app.cfg.Max
	if management && !detail {
		d["pack"], d["version"] = p.ID, c.meta["version"]
		return d
	}
	d["controls"] = controls(p, rig.Expressions(p), i)
	d["workers"], d["cpu"] = sessions, s.stats.cpu()
	if management {
		d["service"] = Doc{"url": "http://" + s.app.cfg.Listen + "/launch", "key_set": s.key != ""}
		d["active"] = Doc{"pack": p.ID, "version": c.meta["version"], "label": p.Label, "source": c.meta["source"], "variant": vs[i]["id"], "size": size, "canvas": canvas}
		d["quality"] = c.quality
		d["over_budget_calls"] = s.overBudget.Load()
		d["library"] = s.store.Usage()
		d["recent_calls"] = s.history(5)
	} else {
		d["model"], d["avatar_id"], d["marker"], d["pid"], d["up_s"], d["renderer"] = "rig2d", p.ID, s.app.marker, os.Getpid(), time.Since(s.started).Seconds(), "rig2d-cpu"
		d["pack"] = Doc{"id": p.ID, "version": c.meta["version"], "canvas": canvas}
		d["video"] = Doc{"square": size, "default": []int{448, 768}, "ms_per_mpx": c.quality["ms_per_mpx"], "budget_ms": c.quality["budget_ms"], "over_budget": c.quality["over_budget"], "over_budget_calls": s.overBudget.Load()}
	}
	return d
}
func (a *app) routes(management bool) http.Handler {
	mux := http.NewServeMux()
	handle := func(pattern string, fn func(*service, http.ResponseWriter, *http.Request)) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			a.stateMu.RLock()
			s := a.engine
			a.stateMu.RUnlock()
			if s == nil {
				d := a.Status()
				if r.URL.Path == "/health" {
					respond(w, 200, d)
				} else {
					d["error"] = "not_ready"
					respond(w, 503, d)
				}
				return
			}
			if !management && r.URL.Path != "/health" && s.key != "" && subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+s.key)) != 1 {
				refuse(w, 401, "unauthorized")
				return
			}
			fn(s, w, r)
		})
	}
	handle("GET /health", func(s *service, w http.ResponseWriter, _ *http.Request) { respond(w, 200, s.status(management, false)) })
	handle("POST /launch", (*service).launch)
	handle("DELETE /launch/{sid}", (*service).end)
	handle("GET /launch/poster", (*service).poster)
	if !management {
		return mux
	}
	handle("GET /status", func(s *service, w http.ResponseWriter, _ *http.Request) { respond(w, 200, s.status(true, true)) })
	handle("GET /service", func(s *service, w http.ResponseWriter, _ *http.Request) {
		respond(w, 200, Doc{"url": "http://" + a.cfg.Listen + "/launch", "key": s.key})
	})
	handle("GET /calls", func(s *service, w http.ResponseWriter, r *http.Request) {
		n, err := strconv.Atoi(r.URL.Query().Get("limit"))
		if err != nil {
			n = 10
		}
		respond(w, 200, Doc{"calls": s.history(max(1, min(n, 50)))})
	})
	handle("POST /sessions/current/expression", (*service).expression)
	for _, pattern := range []string{"GET /packs", "GET /packs/{id}", "POST /packs", "DELETE /packs/{id}", "DELETE /packs/{id}/versions/{v}", "PUT /active"} {
		handle(pattern, (*service).library)
	}
	// Only the hub's full-role devices or the owner's private Unix socket
	// may use management routes, including the proxied launch body.
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if roles, ok := r.Header["X-Persona-Role"]; ok && (len(roles) != 1 || roles[0] != "full") {
			respond(w, 403, Doc{"error": "forbidden", "message": "只有完整设备可以管理数字人。"})
			return
		}
		mux.ServeHTTP(w, r)
	})
}
func (s *service) expression(w http.ResponseWriter, r *http.Request) {
	b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4096))
	c, e := parseCommand(b, false)
	if err != nil || e != nil {
		refuse(w, 400, "bad_request")
		return
	}
	if c.Name != "neutral" && !slices.Contains(rig.Expressions(s.active.Load().pack), c.Name) {
		refuse(w, 400, "unknown_expression")
		return
	}
	n := 0
	for _, call := range s.sessions() {
		if call.control(c, false)["ok"] == true {
			n++
		}
	}
	if n == 0 {
		respond(w, 409, Doc{"error": "no_call", "message": "现在没有通话。表情只在通话中生效。"})
		return
	}
	respond(w, 200, Doc{"ok": true, "sessions": n})
}
func (s *service) library(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	yes := func(k string) bool { return q.Get(k) == "1" || q.Get(k) == "true" }
	id := r.PathValue("id")
	var result Doc
	var err error
	code := 200
	if r.Method != "GET" && r.Method != "HEAD" {
		s.mutations.Lock()
		defer s.mutations.Unlock()
		defer s.app.Invalidate()
	}
	switch r.Method {
	case "GET", "HEAD":
		if id == "" {
			result = Doc{"packs": s.store.Packs(yes("versions")), "pack_path": s.app.cfg.Pack != ""}
		} else {
			result, err = s.store.Pack(id, 0)
		}
	case "DELETE":
		n := 0
		if v := r.PathValue("v"); v != "" {
			n, err = strconv.Atoi(v)
			if err != nil || n <= 0 {
				refuse(w, 400, "bad_request")
				return
			}
		}
		result, err = s.store.Delete(id, n)
		if err == nil && id == s.active.Load().pack.ID {
			_, err = s.refresh(false)
		}
	case "PUT":
		if s.app.cfg.Pack != "" {
			respond(w, 409, Doc{"error": "pack_path_set", "message": "请先清空本机角色包路径。"})
			return
		}
		var req struct {
			Pack, Variant, When string
			Version             *int
		}
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req) != nil || req.Pack == "" || req.Version != nil && *req.Version <= 0 || !slices.Contains([]string{"", "next_call", "now"}, req.When) {
			refuse(w, 400, "bad_request")
			return
		}
		n := 0
		if req.Version != nil {
			n = *req.Version
		}
		if _, err = s.store.SetActive(req.Pack, n, req.Variant); err == nil {
			result, err = s.refresh(req.When == "now")
		}
	case "POST":
		as := q.Get("as")
		if as == "" {
			as = "new_version"
		}
		if as != "new_version" && as != "new_pack" {
			refuse(w, 400, "bad_request")
			return
		}
		name := q.Get("name")
		if name == "" {
			name = "upload.zip"
		}
		data, e := io.ReadAll(http.MaxBytesReader(w, r.Body, 200<<20))
		if e != nil {
			refuse(w, 413, "too_big")
			return
		}
		if len(data) == 0 {
			refuse(w, 400, "empty")
			return
		}
		result = s.store.ImportZip(data, name, as, q.Get("pack"), yes("activate"))
		code = 201
		if result["ok"] != true {
			result["error"] = "invalid_pack"
			code = 422
			var issues []store.Problem
			b, _ := json.Marshal(result["errors"])
			if json.Unmarshal(b, &issues) == nil && len(issues) > 0 {
				switch issues[0].Code {
				case "too_big", "too_big_stream":
					code = 413
				case "bad_request", "invalid_id":
					code = 400
				case "id_taken", "too_many_imports":
					code = 409
				}
			}
		} else if result["activated"] == true {
			_, err = s.refresh(false)
		}
	}
	if err != nil {
		result = Doc{"error": "store_error", "message": err.Error()}
		code = store.Status(err)
		var se *store.StoreError
		if errors.As(err, &se) && len(se.Problems) > 0 {
			result["error"], result["problems"] = se.Problems[0].Code, se.Problems
		}
	}
	respond(w, code, result)
}
