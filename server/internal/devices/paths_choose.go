package devices

import (
	"cmp"
	"maps"
	"math"
	"math/rand/v2"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
)

type pathState struct {
	avail     bool
	rtt       int
	failUntil time.Time
	err       string
}

func clampRTT(ms int64) int                        { return int(min(max(ms, 0), math.MaxInt)) }
func (d *Devices) pathState(p *nodePath) pathState { return d.pathStateWithCfg(d.config(), p) }
func (f *fleet) healthLocked(key string) *pathHealth {
	if f.init(); f.health[key] == nil {
		f.health[key] = &pathHealth{}
	}
	return f.health[key]
}
func (d *Devices) pathStateWithCfg(cfg devicewire.Config, p *nodePath) pathState {
	d.fleet.mu.Lock()
	var hl pathHealth
	if x := d.fleet.health[p.key]; x != nil {
		hl = *x
	}
	d.fleet.mu.Unlock()
	st := pathState{failUntil: hl.failUntil, err: hl.err, rtt: clampRTT(int64(hl.rtt))}
	if p.via == viaHub {
		var hub devicewire.MeshHub
		if cfg.Mesh != nil {
			hub = cfg.Mesh.Hubs[p.hub]
		}
		st.avail = hub.Reachable && p.rec.Avail
		if !hub.Reachable {
			st.err = "「" + hubNameCfg(cfg, p.hub) + "」现在连不上"
		} else if hub.RTTMS >= 0 && p.rec.RTTMS > 0 {
			st.rtt = hub.RTTMS + min(p.rec.RTTMS, math.MaxInt-hub.RTTMS)
		}
		return st
	}
	avail, rtt := p.src.reachableHere()
	st.avail = avail
	if rtt > 0 {
		st.rtt = clampRTT(int64(rtt))
	}
	if !avail {
		st.err = cmp.Or(p.src.unavailableWhy(), st.err)
	}
	return st
}
func pathBefore(a *nodePath, as pathState, b *nodePath, bs pathState) bool {
	if a.class() != b.class() {
		return a.class() < b.class()
	}
	return as.rtt > 0 && (bs.rtt <= 0 || as.rtt < bs.rtt)
}
func clearlyBetter(q *nodePath, qs pathState, p *nodePath, ps pathState) bool {
	if q.class() != p.class() {
		return q.class() < p.class()
	}
	// ceil(70% of the current RTT), without overflowing a large measurement.
	cutoff := ps.rtt/10*7 + (ps.rtt%10*7+9)/10
	return qs.rtt > 0 && qs.rtt < cutoff && ps.rtt-qs.rtt >= 5
}
func (d *Devices) choosePath(m *Machine) (*nodePath, time.Duration) {
	cfg, now, ps := d.config(), time.Now(), d.pathsOf(m)
	var best *nodePath
	var bestSt pathState
	var wait time.Duration
	for _, p := range ps {
		if st := d.pathStateWithCfg(cfg, p); !st.avail {
		} else if now.Before(st.failUntil) {
			if rem := st.failUntil.Sub(now); wait == 0 || rem < wait {
				wait = rem
			}
		} else if best == nil || pathBefore(p, st, best, bestSt) {
			best, bestSt = p, st
		}
	}
	return best, wait
}
func (d *Devices) betterPathIn(ps []*nodePath, cur *nodePath, since map[string]time.Time) *nodePath {
	if len(ps) <= 1 && len(since) == 0 {
		return nil
	}
	cfg, now := d.config(), time.Now()
	curSt, switchWait := d.pathStateWithCfg(cfg, cur), 30*time.Second
	if cfg.Mesh != nil && cfg.Mesh.PathSwitchMS > 0 {
		switchWait = time.Duration(cfg.Mesh.PathSwitchMS) * time.Millisecond
	}
	var pick *nodePath
	var pickSt pathState
	var seen map[string]bool
	for _, p := range ps {
		if p.key == cur.key {
			continue
		}
		if st := d.pathStateWithCfg(cfg, p); !st.avail || now.Before(st.failUntil) || !clearlyBetter(p, st, cur, curSt) {
			delete(since, p.key)
		} else {
			if since[p.key].IsZero() {
				since[p.key] = now
			}
			if seen == nil {
				seen = make(map[string]bool, len(ps))
			}
			seen[p.key] = true
			if now.Sub(since[p.key]) >= switchWait && (pick == nil || pathBefore(p, st, pick, pickSt)) {
				pick, pickSt = p, st
			}
		}
	}
	maps.DeleteFunc(since, func(k string, _ time.Time) bool { return !seen[k] })
	return pick
}

// pathRetry is the unit of a path's backoff after a connection on it ends unplanned: 2, 4, … 64 units, at most a
// minute. A variable for tests, as deployPoll is: they cause reconnects and would wait out each backoff.
var pathRetry = time.Second

// fullJitter returns AWS Full Jitter in [min(1ms, maxWait), maxWait] to break reconnect synchronization.
func (d *Devices) fullJitter(maxWait time.Duration) time.Duration {
	if maxWait <= 0 {
		return 0
	}
	if d != nil && d.jitterFn != nil {
		j := d.jitterFn(maxWait)
		if j < 0 {
			return 0
		}
		return min(j, maxWait)
	}
	floor := min(time.Millisecond, maxWait)
	if maxWait <= floor {
		return maxWait
	}
	return floor + rand.N(maxWait-floor+1)
}

func (d *Devices) pathEnded(p *nodePath, online bool, err error, held time.Duration, planned bool) {
	d.pathEndedWithResume(p, online, err, held, planned, false)
}

func (d *Devices) pathEndedWithResume(p *nodePath, online bool, err error, held time.Duration, planned, resumeExpired bool) {
	d.fleet.mu.Lock()
	hl := d.fleet.healthLocked(p.key)
	hl.gen++
	if planned {
		hl.fails, hl.failUntil, hl.err = 0, time.Time{}, ""
	} else if resumeExpired {
		hl.fails = min(hl.fails+1, 6)
		capWait := min(max(10*pathRetry, pathRetry<<hl.fails), time.Minute)
		hl.failUntil = time.Now().Add(d.fullJitter(capWait))
	} else if online && held > time.Minute {
		hl.fails = 0
		hl.failUntil = time.Now().Add(d.fullJitter(min(2*pathRetry, time.Minute)))
	} else {
		hl.fails = min(hl.fails+1, 6)
		hl.failUntil = time.Now().Add(d.fullJitter(min(pathRetry<<hl.fails, time.Minute)))
	}
	if err != nil && !planned {
		hl.err = err.Error()
	}
	d.fleet.mu.Unlock()
}
func (d *Devices) pathConnected(p *nodePath) {
	d.fleet.mu.Lock()
	h := d.fleet.healthLocked(p.key)
	h.gen, h.err = h.gen+1, ""
	d.fleet.mu.Unlock()
}
