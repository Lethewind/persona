package docwriter

import (
	"cmp"
	"context"
	"math"
	"slices"
	"unicode"
)

// This file ports the transcript-of-record merge from the legacy
// recordingwire rules (TranscriptOfRecord): in hub mode the stored hub
// sentences and the uploaded device sentences form one deduplicated union,
// with device lines kept only outside the hub coverage and, for zero-length
// arrival-time captions, outside the lag-tolerant similarity windows.

const (
	captionLagLookbackSec     = 60.0
	captionLagSimLookaheadSec = 15.0
	captionLagLookaheadSec    = 60.0
	captionShortLagBackSec    = 45.0
	captionShortLagFwdSec     = 45.0
	zeroLenDupSimilarity      = 0.80
	maxHubRunLines            = 3
	maxTinyHubRunLines        = 5
	maxTinyHubRunSpanSec      = 12.0
	maxHubRunGapSec           = 10.0
	maxDedupDeviceTokens      = 250
)

type normHubSegment struct {
	start, end float64
	tokens     []string
}

func unionFloatSpans(spans [][2]float64) [][2]float64 {
	var out [][2]float64
	for _, s := range spans {
		if finiteFloat(s[0]) && finiteFloat(s[1]) && s[0] <= s[1] {
			out = append(out, s)
		}
	}
	slices.SortFunc(out, func(a, b [2]float64) int {
		if c := cmp.Compare(a[0], b[0]); c != 0 {
			return c
		}
		return cmp.Compare(a[1], b[1])
	})
	merged := out[:0]
	for _, s := range out {
		if n := len(merged); n > 0 && s[0] <= merged[n-1][1] {
			merged[n-1][1] = max(merged[n-1][1], s[1])
			continue
		}
		merged = append(merged, s)
	}
	if len(merged) == 0 {
		return nil
	}
	return merged
}

func coveredByFloatUnion(start, end float64, union [][2]float64) float64 {
	if !finiteFloat(start) || !finiteFloat(end) {
		return 0
	}
	if end < start {
		start, end = end, start
	}
	i, _ := slices.BinarySearchFunc(union, start, func(s [2]float64, t float64) int { return cmp.Compare(s[1], t) })
	union = union[i:]
	if end == start {
		if len(union) > 0 && union[0][0] <= start {
			return 1
		}
		return 0
	}
	covered := 0.0
	for _, s := range union {
		if s[0] >= end {
			break
		}
		if lo, hi := max(s[0], start), min(s[1], end); hi > lo {
			covered += hi - lo
		}
	}
	return min(1, covered/(end-start))
}

// transcriptOfRecord is the recording's text of record.
func transcriptOfRecord(hubMode bool, device, hub []Segment) []Segment {
	if !hubMode {
		return slices.Clone(device)
	}
	out := make([]Segment, 0, len(hub)+len(device))
	spans := make([][2]float64, 0, len(hub))
	hubNorms := make([]normHubSegment, 0, len(hub))
	// Only a caption, which has no length, is compared with the hub's words (deviceSegmentDuplicatesHub).
	captions := slices.ContainsFunc(device, func(sg Segment) bool { return sg.End <= sg.Start })
	for _, sg := range hub {
		sg.Source = "hub"
		out = append(out, sg)
		spans = append(spans, [2]float64{sg.Start, sg.End})
		if !captions {
			continue
		}
		if tokens, runeCount := transcriptNormTokens(sg.Text); runeCount > 0 {
			hubNorms = append(hubNorms, normHubSegment{start: sg.Start, end: sg.End, tokens: tokens})
		}
	}
	slices.SortStableFunc(hubNorms, func(a, b normHubSegment) int {
		switch {
		case a.start < b.start:
			return -1
		case a.start > b.start:
			return 1
		}
		return 0
	})
	prefixMaxEnd := make([]float64, len(hubNorms))
	maxEnd := 0.0
	for i, h := range hubNorms {
		if i == 0 || h.end > maxEnd {
			maxEnd = h.end
		}
		prefixMaxEnd[i] = maxEnd
	}
	union := unionFloatSpans(spans)
	for _, sg := range device {
		if coveredByFloatUnion(sg.Start, sg.End, union) > 0.5 {
			continue
		}
		if deviceSegmentDuplicatesHub(sg, hubNorms, prefixMaxEnd) {
			continue
		}
		sg.Source = "device"
		out = append(out, sg)
	}
	slices.SortStableFunc(out, func(a, b Segment) int {
		switch {
		case a.Start < b.Start:
			return -1
		case a.Start > b.Start:
			return 1
		}
		return 0
	})
	return out
}

func hubWindowBounds(hub []normHubSegment, prefixMaxEnd []float64, winFrom, winTo float64) (lo, hi int) {
	hi, _ = slices.BinarySearchFunc(hub, winTo, func(h normHubSegment, target float64) int {
		if h.start <= target {
			return -1
		}
		return 1
	})
	lo, _ = slices.BinarySearchFunc(prefixMaxEnd[:hi], winFrom, func(end float64, target float64) int {
		if end < target {
			return -1
		}
		return 1
	})
	return lo, hi
}

func deviceSegmentDuplicatesHub(sg Segment, hub []normHubSegment, prefixMaxEnd []float64) bool {
	if len(hub) == 0 || sg.End > sg.Start {
		return false
	}
	devTokens, devRunes := transcriptNormTokens(sg.Text)
	if devRunes == 0 || len(devTokens) == 0 || len(devTokens) > maxDedupDeviceTokens {
		return false
	}
	if devRunes < 4 || len(devTokens) < 3 {
		winFrom, winTo := sg.Start-captionShortLagBackSec, sg.Start+captionShortLagFwdSec
		lo, hi := hubWindowBounds(hub, prefixMaxEnd, winFrom, winTo)
		for i := lo; i < hi; i++ {
			h := hub[i]
			if h.end >= winFrom && h.start <= winTo && slices.Equal(h.tokens, devTokens) {
				return true
			}
		}
		return false
	}
	winFrom := sg.Start - captionLagLookbackSec
	winSimTo := sg.Start + captionLagSimLookaheadSec
	maxDist := len(devTokens) - int(math.Ceil(zeroLenDupSimilarity*float64(len(devTokens))))
	if maxDist < 0 {
		maxDist = 0
	}
	var run []string
	if lo, hi := hubWindowBounds(hub, prefixMaxEnd, winFrom, winSimTo); lo < hi {
		for i := lo; i < hi; i++ {
			if hub[i].end < winFrom || hub[i].start > winSimTo {
				continue
			}
			run = run[:0]
			run = append(run, hub[i].tokens...)
			prevEnd := hub[i].end
			for j := i + 1; j < hi; j++ {
				count := j - i + 1
				if count > maxTinyHubRunLines {
					break
				}
				if hub[j].start > winSimTo || hub[j].start-prevEnd > maxHubRunGapSec {
					break
				}
				if count > maxHubRunLines && hub[j].end-hub[i].start > maxTinyHubRunSpanSec {
					break
				}
				run = append(run, hub[j].tokens...)
				if hub[j].end > prevEnd {
					prevEnd = hub[j].end
				}
			}
			if semiGlobalEditDist(devTokens, run) <= maxDist {
				return true
			}
		}
	}
	winFwdTo := sg.Start + captionLagLookaheadSec
	lo, hi := hubWindowBounds(hub, prefixMaxEnd, winFrom, winFwdTo)
	for i := lo; i < hi; i++ {
		if hub[i].end < winFrom || hub[i].start > winFwdTo {
			continue
		}
		run = run[:0]
		run = append(run, hub[i].tokens...)
		if slices.Equal(devTokens, run) {
			return true
		}
		if len(run) >= len(devTokens) {
			continue
		}
		prevEnd := hub[i].end
		for j := i + 1; j < hi; j++ {
			count := j - i + 1
			if count > maxTinyHubRunLines {
				break
			}
			if hub[j].start > winFwdTo || hub[j].start-prevEnd > maxHubRunGapSec {
				break
			}
			if count > maxHubRunLines && hub[j].end-hub[i].start > maxTinyHubRunSpanSec {
				break
			}
			run = append(run, hub[j].tokens...)
			if slices.Equal(devTokens, run) {
				return true
			}
			if len(run) >= len(devTokens) {
				break
			}
			if hub[j].end > prevEnd {
				prevEnd = hub[j].end
			}
		}
	}
	return false
}

func semiGlobalEditDist(needle, haystack []string) int {
	m := len(needle)
	if m == 0 {
		return 0
	}
	if len(haystack) == 0 {
		return m
	}
	prev := make([]int, m+1)
	curr := make([]int, m+1)
	for i := 0; i <= m; i++ {
		prev[i] = i
	}
	best := m
	for _, hTok := range haystack {
		curr[0] = 0
		for i := 1; i <= m; i++ {
			cost := 1
			if needle[i-1] == hTok {
				cost = 0
			}
			sub := prev[i-1] + cost
			del := curr[i-1] + 1
			ins := prev[i] + 1
			curr[i] = min(sub, min(del, ins))
		}
		if curr[m] < best {
			best = curr[m]
			if best == 0 {
				return 0
			}
		}
		prev, curr = curr, prev
	}
	return best
}

func transcriptNormTokens(s string) (tokens []string, runeCount int) {
	runes := []rune(s)
	var word []rune
	flushWord := func() {
		if len(word) == 0 {
			return
		}
		tokens = append(tokens, string(word))
		word = word[:0]
	}
	for i, r := range runes {
		if r >= 0xFF01 && r <= 0xFF5E {
			r -= 0xFEE0
		}
		r = unicode.ToLower(r)
		switch {
		case unicode.Is(unicode.Han, r) || unicode.Is(unicode.Hiragana, r) || unicode.Is(unicode.Katakana, r) || unicode.Is(unicode.Hangul, r):
			flushWord()
			tokens = append(tokens, string(r))
			runeCount++
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			word = append(word, r)
			runeCount++
		case (r == '\'' || r == '’') && len(word) > 0 && i+1 < len(runes) && (unicode.IsLetter(runes[i+1]) || unicode.IsDigit(runes[i+1])):
			continue
		default:
			flushWord()
		}
	}
	flushWord()
	return tokens, runeCount
}

// TranscriptOfRecord is ReadRecord without the timing.
func (s *Service) TranscriptOfRecord(ctx context.Context, id string) ([]Segment, error) {
	segs, _, err := s.ReadRecord(ctx, id)
	return segs, err
}

// ReadRecord is the one reader of a recording's text: the hub's sentences with
// the phone's where the hub has none, or the phone's alone when the hub does
// not transcribe it. timing says how far the times of the hub's sentences can
// be relied on ("" without the hub).
func (s *Service) ReadRecord(ctx context.Context, id string) (segs []Segment, timing string, err error) {
	did, err := domainID(id)
	if err != nil {
		return nil, "", ErrNotFound
	}
	rec, err := s.readRecord(ctx, did)
	if err != nil {
		return nil, "", err
	}
	if !rec.hasMeta {
		return nil, "", ErrNotFound
	}
	device, err := s.loadSegments(ctx, did)
	if err != nil {
		return nil, "", err
	}
	return s.recordText(ctx, id, rec.hubTranscribed(), device)
}

// recordText is ReadRecord for a caller that holds the phone's segments, saved
// or about to be.
func (s *Service) recordText(ctx context.Context, id string, hubMode bool, device []Segment) ([]Segment, string, error) {
	if !hubMode {
		return transcriptOfRecord(false, device, nil), "", nil
	}
	doc, err := s.ReadHubTranscript(ctx, id)
	if err != nil {
		return nil, "", err
	}
	hub := make([]Segment, 0, len(doc.Segments))
	for _, sg := range doc.Segments {
		hub = append(hub, Segment{
			Start: sg.Start, End: sg.End, Text: sg.Text, N: sg.N, Source: sg.Source,
			Echo: sg.Echo, Speaker: SpeakerID(sg.Speaker), SpeakerUnsure: sg.SpeakerUnsure,
		})
	}
	return transcriptOfRecord(true, device, hub), effectiveTiming(doc.Timing), nil
}
