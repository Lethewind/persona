package main

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona-extensions/extensions/avatar2d/internal/listen"
)

// Media timing is owned by the render loop. RPC counters can change on SDK
// goroutines. Keep a rolling sample rather than retaining every frame.
type callStats struct {
	expressions, variants, api, clears        atomic.Int64
	motions                                   motionStats
	frames, speech, replies, swaps, underruns int
	first                                     time.Time
	samples                                   []float64
}

// motionStats counts listen.v1 motions by what became of them.
type motionStats struct{ shown, cooldown, gated, unsupported atomic.Int64 }

func (m *motionStats) doc() Doc {
	return Doc{"shown": m.shown.Load(), listen.Cooldown: m.cooldown.Load(), listen.Gated: m.gated.Load(), listen.Unsupported: m.unsupported.Load()}
}
func (m *motionStats) filtered(reason string) {
	switch reason {
	case listen.Cooldown:
		m.cooldown.Add(1)
	case listen.Gated:
		m.gated.Add(1)
	case listen.Unsupported:
		m.unsupported.Add(1)
	}
}

func (s *callStats) frame(start time.Time, speaking bool) {
	if s.first.IsZero() {
		s.first = start
	}
	ms := float64(time.Since(start)) / 1e6
	if len(s.samples) < 3000 {
		s.samples = append(s.samples, ms)
	} else {
		s.samples[s.frames%3000] = ms
	}
	s.frames++
	if speaking {
		s.speech++
	}
}
func (c *session) report(reason string) Doc {
	s := &c.metrics
	v := c.current.Load()
	p := v.pack
	sum := sha256.Sum256([]byte(c.request.Room))
	out := Doc{
		"call":           fmt.Sprintf("%x", sum[:6]),
		"t":              float64(c.started.UnixMilli()) / 1000,
		"duration_s":     time.Since(c.started).Seconds(),
		"end":            reason,
		"pack":           p.ID,
		"version":        v.owner.meta["version"],
		"size":           []int{p.W, p.H},
		"replies":        s.replies,
		"clears":         s.clears.Load(),
		"expr_rpc":       s.expressions.Load(),
		"variant_rpc":    s.variants.Load(),
		"expr_api":       s.api.Load(),
		"motions":        s.motions.doc(),
		"swaps":          s.swaps,
		"speech_frames":  s.speech,
		"idle_frames":    s.frames - s.speech,
		"purged_idle":    0,
		"underruns":      s.underruns,
		"first_video_ms": nil,
		"fps":            0,
	}
	if c.overBudget > 0 {
		out["over_budget_ms"] = c.overBudget
	}
	if n := len(s.samples); n != 0 {
		slices.Sort(s.samples)
		out["render_ms_p50"] = s.samples[n/2]
		out["render_ms_p95"] = s.samples[95*n/100]
		out["first_video_ms"] = s.first.Sub(c.started).Milliseconds()
		out["fps"] = float64(s.frames) / max(.001, time.Since(s.first).Seconds())
	}
	return out
}

// Only the last 50 calls can be queried. Rotate via a private temporary
// file, preserving the legacy JSON-lines format without unbounded growth.
func (s *service) readHistory() {
	dir := filepath.Join(s.app.data, "stats")
	if os.MkdirAll(dir, 0700) != nil {
		return
	}
	st, err := os.Lstat(dir)
	if err != nil || !st.IsDir() {
		return
	}
	s.statsPath = filepath.Join(dir, "calls.jsonl")
	st, err = os.Lstat(s.statsPath)
	if err != nil || !st.Mode().IsRegular() || st.Size() > 8<<20 {
		return
	}
	f, err := os.Open(s.statsPath)
	if err != nil {
		return
	}
	defer f.Close()
	dec := json.NewDecoder(f)
	for {
		var d Doc
		if dec.Decode(&d) != nil {
			break
		}
		if d != nil {
			s.recent = append(s.recent, d)
		}
	}
	slices.Reverse(s.recent)
	s.recent = s.recent[:min(50, len(s.recent))]
}
func (s *service) record(entry Doc) {
	s.historyMu.Lock()
	defer s.historyMu.Unlock()
	s.recent = append([]Doc{entry}, s.recent[:min(len(s.recent), 49)]...)
	if s.statsPath == "" {
		return
	}
	f, err := os.CreateTemp(filepath.Dir(s.statsPath), ".calls-")
	if err != nil {
		return
	}
	defer os.Remove(f.Name())
	enc := json.NewEncoder(f)
	for i := len(s.recent) - 1; i >= 0; i-- {
		if enc.Encode(s.recent[i]) != nil {
			f.Close()
			return
		}
	}
	if f.Close() == nil {
		_ = os.Rename(f.Name(), s.statsPath)
	}
}
