package volc

import (
	"math"
)

// Audio positions: a job's audio is kept by recording seconds; bytes are PCM16 mono 16 kHz.

func secToBytes(s float64) int64 { return int64(math.Round(s*sampleRate)) * 2 }

func bytesToSec(n int64) float64 { return float64(n/2) / sampleRate }

type span struct {
	at  float64 // recording second of buf[0]
	buf []byte
}

// ring is the job's recent audio: contiguous PCM spans in recording order, at most most bytes across all spans
// (older audio drops off the front while keeping pre-hole spans available to sessions still draining them).
type ring struct {
	at    float64 // recording second of the oldest sample held (or where the empty ring starts)
	most  int
	spans []span
}

func (r *ring) end() float64 {
	if len(r.spans) == 0 {
		return r.at
	}
	last := r.spans[len(r.spans)-1]
	return last.at + bytesToSec(int64(len(last.buf)))
}

// add appends pcm, which begins at r.end(), and drops what is past the limit (in steps of a quarter of it, so the
// buffer is not copied on every packet).
func (r *ring) add(pcm []byte) {
	if len(pcm) == 0 {
		return
	}
	if len(r.spans) == 0 {
		r.spans = []span{{at: r.at}}
	}
	last := &r.spans[len(r.spans)-1]
	last.buf = append(last.buf, pcm...)
	total := 0
	for i := range r.spans {
		total += len(r.spans[i].buf)
	}
	if total > r.most+r.most/4 {
		over := total - r.most
		over += over & 1
		for over > 0 && len(r.spans) > 0 {
			if over < len(r.spans[0].buf) {
				r.spans[0].at += bytesToSec(int64(over))
				r.spans[0].buf = append(r.spans[0].buf[:0:0], r.spans[0].buf[over:]...)
				break
			}
			over -= len(r.spans[0].buf)
			r.spans = r.spans[1:]
		}
		for len(r.spans) > 1 && len(r.spans[0].buf) == 0 {
			r.spans = r.spans[1:]
		}
		if len(r.spans) > 0 {
			r.at = r.spans[0].at
		}
	}
}

// reset starts a new contiguous span at at after a hole while retaining earlier spans within most bytes.
func (r *ring) reset(at float64) {
	if n := len(r.spans); n == 0 {
		r.at = at
	} else if len(r.spans[n-1].buf) == 0 {
		r.spans[n-1].at = at
		if n == 1 {
			r.at = at
		}
	} else {
		r.spans = append(r.spans, span{at: at})
	}
}

// from is the earliest retained position at or after pos (or r.end() when nothing at or after pos is held).
func (r *ring) from(pos float64) float64 {
	for _, sp := range r.spans {
		if len(sp.buf) == 0 {
			if pos <= sp.at {
				return sp.at
			}
			continue
		}
		spEnd := sp.at + bytesToSec(int64(len(sp.buf)))
		if pos < spEnd {
			return max(pos, sp.at)
		}
	}
	return r.end()
}

// spanEnd is the end of the contiguous audio that holds pos (r.end() when none does).
func (r *ring) spanEnd(pos float64) float64 {
	for _, sp := range r.spans {
		if spEnd := sp.at + bytesToSec(int64(len(sp.buf))); pos >= sp.at-0.0005 && pos < spEnd {
			return spEnd
		}
	}
	return r.end()
}

// slice is the audio from a to b within the span covering it (clipped to what the ring holds).
func (r *ring) slice(a, b float64) []byte {
	for _, sp := range r.spans {
		spEnd := sp.at + bytesToSec(int64(len(sp.buf)))
		if spEnd <= a || sp.at >= b {
			continue
		}
		i, j := secToBytes(a-sp.at), secToBytes(b-sp.at)
		i = max(i, 0)
		j = min(j, int64(len(sp.buf)))
		if i < j {
			return sp.buf[i:j]
		}
	}
	return nil
}

// level is the root mean square of a 20 ms frame of PCM16.
func level(pcm []byte) float64 {
	n := len(pcm) / 2
	if n == 0 {
		return 0
	}
	var sum float64
	for i := 0; i+1 < len(pcm); i += 2 {
		v := float64(int16(uint16(pcm[i]) | uint16(pcm[i+1])<<8))
		sum += v * v
	}
	return math.Sqrt(sum / float64(n))
}

// quiet follows how loud the audio is, by 20 ms frames, against a noise floor it learns: how long the audio has been
// quiet up to now. Enough to cut windows at a pause; not a speech detector.
type quiet struct {
	floor float64
	run   float64 // seconds of quiet up to the last frame
	carry []byte
}

const (
	frameBytes = bytesPerSec / 50 // 20 ms
	quietMost  = 150.0            // a frame this soft is quiet whatever the floor
)

func (q *quiet) add(pcm []byte) {
	if len(q.carry) > 0 {
		pcm = append(q.carry, pcm...)
		q.carry = nil
	}
	for len(pcm) >= frameBytes {
		l := level(pcm[:frameBytes])
		pcm = pcm[frameBytes:]
		switch {
		case q.floor == 0 || l < q.floor:
			q.floor = max(l, 1)
		default:
			q.floor += (l - q.floor) * 0.002 // the floor rises slowly with a louder room
		}
		if l < max(quietMost, q.floor*2.5) {
			q.run += 0.02
		} else {
			q.run = 0
		}
	}
	if len(pcm) > 0 {
		q.carry = append([]byte(nil), pcm...)
	}
}
