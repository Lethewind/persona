// Package bgmatch matches static byte marker sets in a single pass via a compact Aho-Corasick table.
//
//persona:layer library
package bgmatch

import (
	"bytes"
	"slices"
)

// Matcher tests whether a byte slice contains any marker in one pass using byte-class compression.
type Matcher struct {
	class  [256]int32
	stride int32
	next   []int32
	hit    []uint8
	always uint8
	all    uint8
}

const matched = -1

// New builds a compact single-group matcher whose Match stops on the first hit.
func New(markers [][]byte) *Matcher {
	return build([][][]byte{markers}, false)
}

// NewGroups builds a multi-group matcher (up to 8 groups) whose Mask reports every matched group bit in one pass.
func NewGroups(groups ...[][]byte) *Matcher {
	return build(groups, true)
}

func build(groups [][][]byte, masked bool) *Matcher {
	m := &Matcher{}
	classes := int32(1)
	for g, markers := range groups {
		if g >= 8 {
			break
		}
		bit := uint8(1) << g
		m.all |= bit
		for _, k := range markers {
			if len(k) == 0 {
				m.always |= bit
			}
			for _, c := range k {
				if m.class[c] == 0 {
					m.class[c] = classes
					classes++
				}
			}
		}
	}
	m.stride = classes
	goto_ := [][]int32{make([]int32, classes)}
	end := []uint8{0}
	for g, markers := range groups {
		if g >= 8 {
			break
		}
		bit := uint8(1) << g
		for _, k := range markers {
			s := int32(0)
			for _, c := range k {
				cls := m.class[c]
				if goto_[s][cls] == 0 {
					goto_ = append(goto_, make([]int32, classes))
					end = append(end, 0)
					goto_[s][cls] = int32(len(goto_) - 1)
				}
				s = goto_[s][cls]
			}
			end[s] |= bit
		}
	}
	delta := make([][]int32, len(goto_))
	fail := make([]int32, len(goto_))
	delta[0] = slices.Clone(goto_[0])
	queue := make([]int32, 0, len(goto_))
	for _, t := range goto_[0] {
		if t != 0 {
			queue = append(queue, t)
		}
	}
	for len(queue) > 0 {
		s := queue[0]
		queue = queue[1:]
		end[s] |= end[fail[s]]
		delta[s] = make([]int32, classes)
		for c, t := range goto_[s] {
			if t != 0 {
				fail[t] = delta[fail[s]][c]
				delta[s][c] = t
				queue = append(queue, t)
			} else {
				delta[s][c] = delta[fail[s]][c]
			}
		}
	}
	m.next = make([]int32, len(delta)*int(classes))
	if masked {
		m.hit = end
		for s, row := range delta {
			base := s * int(classes)
			for c, t := range row {
				m.next[base+c] = t
			}
		}
		return m
	}
	for s, row := range delta {
		base := s * int(classes)
		for c, t := range row {
			if end[t] != 0 {
				m.next[base+c] = matched
			} else {
				m.next[base+c] = t * classes
			}
		}
	}
	return m
}

// Match reports whether line contains any marker from a New matcher.
func (m *Matcher) Match(line []byte) bool {
	if m.always != 0 {
		return true
	}
	if m.hit != nil {
		return m.Mask(line) != 0
	}
	next, class := m.next, &m.class
	s := int32(0)
	for _, c := range line {
		s = next[s+class[c]]
		if s < 0 {
			return true
		}
	}
	return false
}

// Mask returns the bitmask of groups matched in line for a NewGroups matcher.
func (m *Matcher) Mask(line []byte) uint8 {
	got := m.always
	if got == m.all {
		return got
	}
	next, class, hit, stride, all := m.next, &m.class, m.hit, m.stride, m.all
	s := int32(0)
	for _, c := range line {
		s = next[s*stride+class[c]]
		if h := hit[s]; h != 0 {
			got |= h
			if got == all {
				return got
			}
		}
	}
	return got
}

// NotificationMarker is the terminal background-task notification marker. A completion record may embed a large
// result and exceed the fast parse line cap; it must still be parsed so the task is removed.
var NotificationMarker = []byte("task-notification")

// MaxParseLine is the fast gate for ordinary marker lines.
const MaxParseLine = 64 << 10

// ParseEligible reports whether a marker-bearing line should be handed to the full transcript parser. Ordinary lines
// stay under MaxParseLine. An oversized line is eligible only when it is a genuine terminal task-notification: dropping
// that record loses the authoritative completion transition for the scan (the offset still advances, so it is never
// revisited). Oversized pending-id or other marker lines keep the old fast gate.
func ParseEligible(line []byte, markerHit, pending bool) bool {
	if !markerHit && !pending {
		return false
	}
	if len(line) <= MaxParseLine {
		return true
	}
	if markerHit && bytes.Contains(line, NotificationMarker) {
		switch recordType(line) {
		case "user", "attachment", "queue-operation":
			return true
		}
	}
	return false
}

// TableBytes returns the transition table footprint in bytes.
func (m *Matcher) TableBytes() int {
	return len(m.next)*4 + len(m.hit)
}
