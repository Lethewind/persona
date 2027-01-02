package docwriter

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	floatEps             = 1e-9
	minorThresholdSecond = 20.0
	sureMinShare         = 0.70
	sureMinSeconds       = 1.0
	pairMinShare         = 0.50
	coveredMinLineShare  = 0.50
)

func parseSpeakerID(raw string) (SpeakerID, int, bool) {
	if len(raw) < 2 || raw[0] != 's' || raw[1] < '1' || raw[1] > '9' {
		return "", 0, false
	}
	for i := 1; i < len(raw); i++ {
		if raw[i] < '0' || raw[i] > '9' {
			return "", 0, false
		}
	}
	n, err := strconv.Atoi(raw[1:])
	if err != nil || n <= 0 {
		return "", 0, false
	}
	return SpeakerID(raw), n, true
}

func speakerIDNumber(id SpeakerID) int {
	_, n, ok := parseSpeakerID(string(id))
	if !ok {
		return 0
	}
	return n
}

func speakerIDFromNumber(n int) SpeakerID { return SpeakerID("s" + strconv.Itoa(n)) }

func compareSpeakerID(a, b SpeakerID) int {
	na, nb := speakerIDNumber(a), speakerIDNumber(b)
	if na == 0 || nb == 0 {
		return strings.Compare(string(a), string(b))
	}
	return cmp.Compare(na, nb)
}

func normalizeSpeakerNameInput(raw string) (string, bool, error) {
	if strings.ContainsAny(raw, "\n\r") || strings.TrimSpace(raw) != "" {
		if strings.ContainsAny(raw, "\n\r") {
			return "", false, fmt.Errorf("%w: speaker name must be one line", ErrBadSpeakers)
		}
		name := strings.TrimSpace(raw)
		if name == "" {
			return "", false, fmt.Errorf("%w: speaker name is required", ErrBadSpeakers)
		}
		if utf8.RuneCountInString(name) > speakerNameMaxRunes {
			return "", false, fmt.Errorf("%w: speaker name is at most %d characters", ErrBadSpeakers, speakerNameMaxRunes)
		}
		return name, true, nil
	}
	return "", false, nil
}

func validRoleHint(h SpeakerRoleHint) error {
	switch h.Role {
	case speakerRoleOwner, speakerRoleOther, speakerRoleUnknown:
	default:
		return fmt.Errorf("%w: invalid speaker role", ErrBadSpeakers)
	}
	if h.Confidence != nil {
		c := *h.Confidence
		if math.IsNaN(c) || math.IsInf(c, 0) || c < 0 || c > 1 {
			return fmt.Errorf("%w: speaker confidence must be between 0 and 1", ErrBadSpeakers)
		}
	}
	return nil
}

func validateSpeakerRoleHints(turns []RawSpeakerTurn, hints map[SpeakerClusterID]SpeakerRoleHint) error {
	if len(hints) > MaxSpeakerRoleHints {
		return fmt.Errorf("%w: at most %d speaker roles", ErrBadSpeakers, MaxSpeakerRoleHints)
	}
	clusters := make(map[string]bool, len(turns))
	for _, t := range turns {
		clusters[strings.TrimSpace(t.Cluster)] = true
	}
	owners := 0
	seen := make(map[string]bool, len(hints))
	for rawCluster, hint := range hints {
		cluster := strings.TrimSpace(rawCluster)
		if cluster == "" || !clusters[cluster] {
			return fmt.Errorf("%w: speaker role for a cluster not in turns", ErrBadSpeakers)
		}
		if seen[cluster] {
			return fmt.Errorf("%w: duplicate speaker role cluster", ErrBadSpeakers)
		}
		seen[cluster] = true
		if err := validRoleHint(hint); err != nil {
			return err
		}
		if hint.Role == speakerRoleOwner {
			owners++
			if owners > 1 {
				return fmt.Errorf("%w: at most one owner speaker", ErrBadSpeakers)
			}
		}
	}
	return nil
}

// ValidateSpeakerImportRequest checks a timeline request before it is stored.
func ValidateSpeakerImportRequest(req SpeakerTurnsImportRequest) error {
	if len(req.Turns) > MaxSpeakerTurns {
		return fmt.Errorf("%w: at most %d turns", ErrSpeakersTooLarge, MaxSpeakerTurns)
	}
	if strings.TrimSpace(req.Run) == "" || strings.ContainsAny(req.Run, "\n\r") {
		return fmt.Errorf("%w: run is required", ErrBadSpeakers)
	}
	if strings.TrimSpace(req.Engine) == "" || strings.ContainsAny(req.Engine, "\n\r") {
		return fmt.Errorf("%w: engine is required", ErrBadSpeakers)
	}
	if req.Source != speakerSourceHub && req.Source != speakerSourceExtension {
		return fmt.Errorf("%w: source must be hub or extension", ErrBadSpeakers)
	}
	for _, sp := range req.Covered {
		if math.IsNaN(sp[0]) || math.IsInf(sp[0], 0) || math.IsNaN(sp[1]) || math.IsInf(sp[1], 0) || sp[0] < 0 || sp[1] < sp[0] {
			return fmt.Errorf("%w: invalid covered span", ErrBadSpeakers)
		}
	}
	for _, t := range req.Turns {
		if math.IsNaN(t.Start) || math.IsInf(t.Start, 0) || math.IsNaN(t.End) || math.IsInf(t.End, 0) ||
			t.Start < 0 || t.End <= t.Start || strings.TrimSpace(t.Cluster) == "" {
			return fmt.Errorf("%w: invalid turn", ErrBadSpeakers)
		}
	}
	for _, sig := range req.Signals {
		if math.IsNaN(sig.Number) || math.IsInf(sig.Number, 0) {
			return fmt.Errorf("%w: invalid signal", ErrBadSpeakers)
		}
	}
	return validateSpeakerRoleHints(req.Turns, req.Speakers)
}

// SpeakerImportDigest fingerprints one import attempt including its role hints.
func SpeakerImportDigest(req SpeakerTurnsImportRequest) (string, error) {
	canon := struct {
		Run      string                               `json:"run"`
		Engine   string                               `json:"engine"`
		Source   string                               `json:"source"`
		Covered  [][2]float64                         `json:"covered"`
		Turns    []RawSpeakerTurn                     `json:"turns"`
		Signals  map[string]SpeakerSignal             `json:"signals,omitempty"`
		Speakers map[SpeakerClusterID]SpeakerRoleHint `json:"speakers,omitempty"`
	}{
		Run:      req.Run,
		Engine:   strings.TrimSpace(req.Engine),
		Source:   req.Source,
		Covered:  req.Covered,
		Turns:    req.Turns,
		Signals:  req.Signals,
		Speakers: req.Speakers,
	}
	raw, err := json.Marshal(canon)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

// ---- span helpers ----

type spSpan struct {
	start, end float64
}

func mergeSpSpans(in []spSpan) []spSpan {
	var cp []spSpan
	for _, s := range in {
		if s.end > s.start {
			cp = append(cp, s)
		}
	}
	if len(cp) == 0 {
		return nil
	}
	slices.SortFunc(cp, func(a, b spSpan) int {
		if c := cmp.Compare(a.start, b.start); c != 0 {
			return c
		}
		return cmp.Compare(a.end, b.end)
	})
	out := []spSpan{cp[0]}
	for _, s := range cp[1:] {
		last := &out[len(out)-1]
		if s.start <= last.end {
			if s.end > last.end {
				last.end = s.end
			}
		} else {
			out = append(out, s)
		}
	}
	return out
}

func spSpansDuration(in []spSpan) float64 {
	total := 0.0
	for _, s := range in {
		total += s.end - s.start
	}
	return total
}

func spSpansOverlap(a, b []spSpan) float64 {
	total := 0.0
	i, j := 0, 0
	for i < len(a) && j < len(b) {
		lo, hi := math.Max(a[i].start, b[j].start), math.Min(a[i].end, b[j].end)
		if hi > lo {
			total += hi - lo
		}
		if a[i].end < b[j].end {
			i++
		} else {
			j++
		}
	}
	return total
}

// spLineOverlap is spSpansOverlap of one line, from the first of the merged spans that reaches it.
func spLineOverlap(line spSpan, merged []spSpan) float64 {
	i, _ := slices.BinarySearchFunc(merged, line.start, func(s spSpan, at float64) int { return cmp.Compare(s.end, at) })
	return spSpansOverlap([]spSpan{line}, merged[i:])
}

func coveredSpSpans(covered [][2]float64) []spSpan {
	in := make([]spSpan, len(covered))
	for i, c := range covered {
		in[i] = spSpan{c[0], c[1]}
	}
	return mergeSpSpans(in)
}

func pointInSpSpans(t float64, merged []spSpan) bool {
	for _, s := range merged {
		if t+floatEps >= s.start && t <= s.end+floatEps {
			return true
		}
	}
	return false
}

func lineInSpHole(span spSpan, mergedCovered []spSpan) bool {
	if len(mergedCovered) == 0 {
		return true
	}
	dur := span.end - span.start
	if dur <= 0 {
		return !pointInSpSpans(span.start, mergedCovered)
	}
	return spLineOverlap(span, mergedCovered)+floatEps < dur*coveredMinLineShare
}

// ---- numbering and pairing ----

// pairTimeline numbers (first timeline) or pairs (later timeline) raw clusters
// against existing speaker ids.
func pairTimeline(prev []SpeakerTurn, speakers *MeetingSpeakers, next []RawSpeakerTurn) ([]SpeakerTurn, []SpeakerPerson, int) {
	oldRaw := map[SpeakerID][]spSpan{}
	for _, t := range prev {
		oldRaw[t.Speaker] = append(oldRaw[t.Speaker], spSpan{t.Start, t.End})
	}
	oldIDs := slices.SortedFunc(maps.Keys(oldRaw), compareSpeakerID)
	oldMerged := map[SpeakerID][]spSpan{}
	oldDur := map[SpeakerID]float64{}
	for _, id := range oldIDs {
		m := mergeSpSpans(oldRaw[id])
		oldMerged[id] = m
		oldDur[id] = spSpansDuration(m)
	}

	newRaw := map[string][]spSpan{}
	firstStart := map[string]float64{}
	for _, t := range next {
		c := strings.TrimSpace(t.Cluster)
		if _, ok := firstStart[c]; !ok || t.Start < firstStart[c] {
			firstStart[c] = t.Start
		}
		newRaw[c] = append(newRaw[c], spSpan{t.Start, t.End})
	}
	clusters := slices.SortedFunc(maps.Keys(newRaw), func(a, b string) int {
		if c := cmp.Compare(firstStart[a], firstStart[b]); c != 0 {
			return c
		}
		return strings.Compare(a, b)
	})
	newMerged := map[string][]spSpan{}
	newDur := map[string]float64{}
	for _, c := range clusters {
		m := mergeSpSpans(newRaw[c])
		newMerged[c] = m
		newDur[c] = spSpansDuration(m)
	}

	type pairCandidate struct {
		cluster    string
		oldID      SpeakerID
		overlap    float64
		firstStart float64
	}
	var candidates []pairCandidate
	for _, c := range clusters {
		nd := newDur[c]
		if nd <= 0 {
			continue
		}
		for _, oid := range oldIDs {
			od := oldDur[oid]
			if od <= 0 {
				continue
			}
			ov := spSpansOverlap(newMerged[c], oldMerged[oid])
			if ov <= 0 {
				continue
			}
			if ov+floatEps >= pairMinShare*nd || ov+floatEps >= pairMinShare*od {
				candidates = append(candidates, pairCandidate{cluster: c, oldID: oid, overlap: ov, firstStart: firstStart[c]})
			}
		}
	}
	slices.SortFunc(candidates, func(a, b pairCandidate) int {
		if math.Abs(a.overlap-b.overlap) > floatEps {
			if a.overlap > b.overlap {
				return -1
			}
			return 1
		}
		if c := compareSpeakerID(a.oldID, b.oldID); c != 0 {
			return c
		}
		if c := cmp.Compare(a.firstStart, b.firstStart); c != 0 {
			return c
		}
		return strings.Compare(a.cluster, b.cluster)
	})

	assigned := map[string]SpeakerID{}
	usedOld := map[SpeakerID]bool{}
	for _, cand := range candidates {
		if _, ok := assigned[cand.cluster]; ok || usedOld[cand.oldID] {
			continue
		}
		assigned[cand.cluster] = cand.oldID
		usedOld[cand.oldID] = true
	}

	nextNum := 1
	var people []SpeakerPerson
	var existingNext int
	if speakers != nil {
		people = slices.Clone(speakers.People)
		existingNext = speakers.Next
	}
	if existingNext > nextNum {
		nextNum = existingNext
	}
	for _, p := range people {
		if n := speakerIDNumber(p.ID); n >= nextNum {
			nextNum = n + 1
		}
	}
	for _, oid := range oldIDs {
		if n := speakerIDNumber(oid); n >= nextNum {
			nextNum = n + 1
		}
	}
	inPeople := map[SpeakerID]bool{}
	for _, p := range people {
		inPeople[p.ID] = true
	}
	for _, c := range clusters {
		id, matched := assigned[c]
		if !matched {
			id = speakerIDFromNumber(nextNum)
			nextNum++
			assigned[c] = id
		}
		if !inPeople[id] {
			people = append(people, SpeakerPerson{ID: id})
			inPeople[id] = true
		}
	}
	out := make([]SpeakerTurn, 0, len(next))
	for _, rt := range next {
		out = append(out, SpeakerTurn{Start: rt.Start, End: rt.End, Speaker: assigned[strings.TrimSpace(rt.Cluster)]})
	}
	return out, people, nextNum
}

// ---- stats / alignment / quality ----

type spSegment struct {
	Start, End float64
	Text       string
	Source     string
	Echo       bool
}

type spLabel struct {
	Assigned bool
	Speaker  SpeakerID
	Unsure   bool
	Skip     string // echo | unreliable_timing | hole | no_overlap
}

func spTurnsIndex(turns []SpeakerTurn) ([]SpeakerID, map[SpeakerID][]spSpan) {
	raw := map[SpeakerID][]spSpan{}
	for _, t := range turns {
		raw[t.Speaker] = append(raw[t.Speaker], spSpan{t.Start, t.End})
	}
	ids := slices.SortedFunc(maps.Keys(raw), compareSpeakerID)
	merged := make(map[SpeakerID][]spSpan, len(ids))
	for _, id := range ids {
		merged[id] = mergeSpSpans(raw[id])
	}
	return ids, merged
}

// spHeard is how long one original speaker talks within a line.
type spHeard struct {
	Speaker SpeakerID
	Seconds float64
}

func spOverlapLine(ids []SpeakerID, spans map[SpeakerID][]spSpan, seg spSegment) []spHeard {
	if seg.End <= seg.Start || len(ids) == 0 {
		return nil
	}
	line := spSpan{seg.Start, seg.End}
	var out []spHeard
	for _, id := range ids {
		if ov := spLineOverlap(line, spans[id]); ov > 0 {
			out = append(out, spHeard{id, ov})
		}
	}
	return out
}

func spCheckLine(seg spSegment, timing string, covered []spSpan) string {
	if seg.Echo {
		return "echo"
	}
	if seg.Source == "hub" && effectiveTiming(timing) == timingSpread {
		return "unreliable_timing"
	}
	if lineInSpHole(spSpan{seg.Start, seg.End}, covered) {
		return "hole"
	}
	return ""
}

func spCanonicalID(people []SpeakerPerson, id SpeakerID) SpeakerID {
	cur := id
	for i := 0; i < len(people)+1; i++ {
		found := -1
		for j := range people {
			if people[j].ID == cur {
				found = j
				break
			}
		}
		if found < 0 || people[found].MergedInto == "" {
			return cur
		}
		next := people[found].MergedInto
		if next == cur {
			return cur
		}
		cur = next
	}
	return cur
}

func spIsMinor(people []SpeakerPerson, id SpeakerID) bool {
	for _, p := range people {
		if p.ID == id {
			return p.Minor
		}
	}
	return false
}

func spAlignOverlap(over []spHeard, people []SpeakerPerson, quality string) spLabel {
	if len(over) == 0 {
		return spLabel{Skip: "no_overlap"}
	}
	byCanon := map[SpeakerID]float64{}
	total := 0.0
	for _, o := range over {
		canon := spCanonicalID(people, o.Speaker)
		byCanon[canon] += o.Seconds
		total += o.Seconds
	}
	if total <= 0 {
		return spLabel{Skip: "no_overlap"}
	}
	ids := slices.SortedFunc(maps.Keys(byCanon), compareSpeakerID)
	best := ids[0]
	bestSec := byCanon[best]
	for _, id := range ids[1:] {
		if sec := byCanon[id]; sec > bestSec+floatEps {
			best, bestSec = id, sec
		}
	}
	sure := quality == speakerQualityOk && bestSec > total*sureMinShare+floatEps &&
		bestSec+floatEps >= sureMinSeconds && !spIsMinor(people, best)
	return spLabel{Assigned: true, Speaker: best, Unsure: !sure}
}

func spAlignSegments(segs []spSegment, turns []SpeakerTurn, covered [][2]float64, timing string, people []SpeakerPerson, quality string) []spLabel {
	ids, spans := spTurnsIndex(turns)
	cov := coveredSpSpans(covered)
	out := make([]spLabel, len(segs))
	for i, seg := range segs {
		if skip := spCheckLine(seg, timing, cov); skip != "" {
			out[i] = spLabel{Skip: skip}
			continue
		}
		out[i] = spAlignOverlap(spOverlapLine(ids, spans, seg), people, quality)
	}
	return out
}

func spComputeStats(turns []SpeakerTurn, segs []spSegment, timing string, covered [][2]float64) map[SpeakerID]SpeakerStat {
	ids, spans := spTurnsIndex(turns)
	cov := coveredSpSpans(covered)
	secs := make(map[SpeakerID]float64, len(ids))
	lines := make(map[SpeakerID]int, len(ids))
	for _, id := range ids {
		secs[id] = spSpansDuration(spans[id])
	}
	for _, seg := range segs {
		if spCheckLine(seg, timing, cov) != "" {
			continue
		}
		over := spOverlapLine(ids, spans, seg)
		if len(over) == 0 {
			continue
		}
		best := over[0]
		for _, o := range over[1:] {
			if o.Seconds > best.Seconds+floatEps {
				best = o
			}
		}
		lines[best.Speaker]++
	}
	out := map[SpeakerID]SpeakerStat{}
	for _, id := range ids {
		out[id] = SpeakerStat{Seconds: secs[id], Lines: lines[id]}
	}
	return out
}

func spMergedSeconds(stats map[SpeakerID]SpeakerStat, people []SpeakerPerson) map[SpeakerID]float64 {
	out := map[SpeakerID]float64{}
	for id, st := range stats {
		canon := spCanonicalID(people, id)
		out[canon] += st.Seconds
	}
	return out
}

func spMarkMinor(stats map[SpeakerID]SpeakerStat, people []SpeakerPerson) {
	secs := spMergedSeconds(stats, people)
	for i := range people {
		if people[i].MergedInto != "" {
			people[i].Minor = false
			continue
		}
		people[i].Minor = secs[people[i].ID]+floatEps < minorThresholdSecond
	}
}

func spSumStats(stats map[SpeakerID]SpeakerStat, people []SpeakerPerson) map[SpeakerID]SpeakerStat {
	secs := map[SpeakerID]float64{}
	lines := map[SpeakerID]int{}
	for id, st := range stats {
		canon := spCanonicalID(people, id)
		secs[canon] += st.Seconds
		lines[canon] += st.Lines
	}
	out := map[SpeakerID]SpeakerStat{}
	for id, sec := range secs {
		out[id] = SpeakerStat{Seconds: sec, Lines: lines[id]}
	}
	return out
}

func countCJKIdeographs(s string) int {
	n := 0
	for _, r := range s {
		if unicode.In(r, unicode.Han) {
			n++
		}
	}
	return n
}

func spSegmentSubstantive(seg spSegment) bool {
	if seg.End-seg.Start+floatEps >= 2.0 {
		return true
	}
	return countCJKIdeographs(seg.Text) >= 8
}

func spEvaluateQuality(segs []spSegment, labels []spLabel, covered [][2]float64, duration float64,
	stats map[SpeakerID]SpeakerStat, people []SpeakerPerson, attendees int) (string, string) {
	if attendees > 7 {
		return speakerQualityLow, "too_many_attendees"
	}
	merged := spSumStats(stats, people)
	total := 0.0
	maxSpeaker := 0.0
	for _, st := range merged {
		total += st.Seconds
		if st.Seconds > maxSpeaker {
			maxSpeaker = st.Seconds
		}
	}
	if total+floatEps < 60.0 {
		return speakerQualityLow, "too_little_speech"
	}
	if duration > 0 {
		covDur := 0.0
		var clamped []spSpan
		for _, c := range covered {
			lo, hi := math.Max(0, c[0]), math.Min(duration, c[1])
			if hi > lo {
				clamped = append(clamped, spSpan{lo, hi})
			}
		}
		covDur = spSpansDuration(mergeSpSpans(clamped))
		if covDur+floatEps < duration*0.50 {
			return speakerQualityLow, "low_coverage"
		}
	}
	eligible, unlabelled := 0, 0
	for i, seg := range segs {
		if !spSegmentSubstantive(seg) {
			continue
		}
		lbl := labels[i]
		if lbl.Assigned {
			eligible++
			continue
		}
		switch lbl.Skip {
		case "echo", "unreliable_timing", "hole":
		case "no_overlap", "":
			eligible++
			unlabelled++
		}
	}
	if eligible > 0 && unlabelled*5 > eligible {
		return speakerQualityLow, "too_many_unlabelled"
	}
	if attendees >= 3 && total > 0 && maxSpeaker > total*0.95+floatEps {
		return speakerQualityLow, "single_speaker_dominant"
	}
	return speakerQualityOk, ""
}

// ---- edit operations ----

func spIndexPerson(people []SpeakerPerson, id SpeakerID) int {
	for i := range people {
		if people[i].ID == id {
			return i
		}
	}
	return -1
}

func spCanonicalIDOpt(people []SpeakerPerson, id SpeakerID) SpeakerID {
	return spCanonicalID(people, id)
}

// applySpeakerEdits applies name/merge/unmerge/clear ops to people and returns
// the updated roster counters and server-computed undo ops.
func applySpeakerEdits(people []SpeakerPerson, edits SpeakerEdits, next int,
	stats map[SpeakerID]SpeakerStat, ops []SpeakerEditOp, ownerName string) (
	[]SpeakerPerson, SpeakerEdits, int, []SpeakerEditOp, bool, error) {
	if len(ops) == 0 {
		return nil, edits, next, nil, false, fmt.Errorf("%w: ops is required", ErrBadSpeakers)
	}
	people = slices.Clone(people)
	if next <= 0 {
		next = 1
	}
	var undoGroups [][]SpeakerEditOp
	cleared := false
	for _, raw := range ops {
		switch raw.Op {
		case speakerOpName:
			id, _, ok := parseSpeakerID(string(raw.ID))
			if !ok {
				return nil, edits, next, nil, false, fmt.Errorf("%w: invalid speaker id %q", ErrBadSpeakers, raw.ID)
			}
			name := strings.TrimSpace(raw.Name)
			if raw.Me && name == "" {
				name = strings.TrimSpace(ownerName)
			}
			nameOpt := ""
			if strings.ContainsAny(raw.Name, "\n\r") || strings.TrimSpace(raw.Name) != "" || (raw.Me && name != "") {
				n, ok, err := normalizeSpeakerNameInput(name)
				if err != nil {
					return nil, edits, next, nil, false, err
				}
				if ok {
					nameOpt = n
				}
			}
			// When ownerName is set via me:true, the name is the owner's.
			if raw.Me && nameOpt == "" && strings.TrimSpace(ownerName) != "" {
				n, ok, _ := normalizeSpeakerNameInput(strings.TrimSpace(ownerName))
				if ok {
					nameOpt = n
				}
			}
			ug, err := applyNameOp(people, stats, id, nameOpt, raw.Me)
			if err != nil {
				return nil, edits, next, nil, false, err
			}
			if len(ug) > 0 {
				undoGroups = append(undoGroups, ug)
			}
			edits.Name++
		case speakerOpMerge:
			from, _, ok1 := parseSpeakerID(string(raw.From))
			into, _, ok2 := parseSpeakerID(string(raw.Into))
			if !ok1 || !ok2 {
				return nil, edits, next, nil, false, fmt.Errorf("%w: invalid merge speaker id", ErrBadSpeakers)
			}
			ug, err := applyMergeOp(people, from, into)
			if err != nil {
				return nil, edits, next, nil, false, err
			}
			if len(ug) > 0 {
				undoGroups = append(undoGroups, ug)
			}
			edits.Merge++
		case speakerOpUnmerge:
			id, _, ok := parseSpeakerID(string(raw.ID))
			if !ok {
				return nil, edits, next, nil, false, fmt.Errorf("%w: invalid speaker id %q", ErrBadSpeakers, raw.ID)
			}
			ug, err := applyUnmergeOp(people, id)
			if err != nil {
				return nil, edits, next, nil, false, err
			}
			if len(ug) > 0 {
				undoGroups = append(undoGroups, ug)
			}
			edits.Unmerge++
		case speakerOpClear:
			people = nil
			undoGroups = nil
			edits.Clear++
			cleared = true
		default:
			return nil, edits, next, nil, false, fmt.Errorf("%w: unknown speaker op %q", ErrBadSpeakers, raw.Op)
		}
	}
	spMarkMinor(stats, people)
	var undo []SpeakerEditOp
	for i := len(undoGroups) - 1; i >= 0; i-- {
		undo = append(undo, undoGroups[i]...)
	}
	if undo == nil {
		undo = []SpeakerEditOp{}
	}
	return people, edits, next, undo, cleared, nil
}

func applyNameOp(people []SpeakerPerson, stats map[SpeakerID]SpeakerStat, id SpeakerID, name string, me bool) ([]SpeakerEditOp, error) {
	idx := spIndexPerson(people, id)
	if idx < 0 {
		return nil, fmt.Errorf("%w: speaker not found", ErrBadSpeakers)
	}
	if people[idx].MergedInto != "" {
		return nil, fmt.Errorf("%w: speaker is merged", ErrBadSpeakers)
	}
	oldName := people[idx].Name
	oldOwner := people[idx].Me

	otherIdx := -1
	if name != "" {
		for i := range people {
			if i == idx || people[i].MergedInto != "" {
				continue
			}
			if people[i].Name == name {
				otherIdx = i
				break
			}
		}
	}
	prevOwnerIdx := -1
	if me {
		for i := range people {
			if i != idx && i != otherIdx && people[i].MergedInto == "" && people[i].Me {
				prevOwnerIdx = i
				break
			}
		}
	}
	if otherIdx < 0 {
		var undo []SpeakerEditOp
		if prevOwnerIdx >= 0 {
			prevID, prevName := people[prevOwnerIdx].ID, people[prevOwnerIdx].Name
			people[prevOwnerIdx].Me = false
			undo = append(undo, SpeakerEditOp{Op: speakerOpName, ID: prevID, Name: prevName, Me: true})
		}
		if oldName == name && oldOwner == me {
			return undo, nil
		}
		people[idx].Name = name
		people[idx].Me = me
		undo = append([]SpeakerEditOp{{Op: speakerOpName, ID: id, Name: oldName, Me: oldOwner}}, undo...)
		return undo, nil
	}

	secs := spMergedSeconds(stats, people)
	pSec, otherSec := secs[people[idx].ID], secs[people[otherIdx].ID]
	fromIdx, intoIdx := idx, otherIdx
	if pSec > otherSec+floatEps {
		fromIdx, intoIdx = otherIdx, idx
	}
	fromID, intoID := people[fromIdx].ID, people[intoIdx].ID
	otherOldOwner := people[otherIdx].Me
	var children []SpeakerID
	for i := range people {
		if people[i].MergedInto == fromID {
			children = append(children, people[i].ID)
		}
	}
	mergedOwner := me || oldOwner || otherOldOwner
	var prevOwnerRestore *SpeakerEditOp
	if prevOwnerIdx >= 0 {
		prevID, prevName := people[prevOwnerIdx].ID, people[prevOwnerIdx].Name
		people[prevOwnerIdx].Me = false
		prevOwnerRestore = &SpeakerEditOp{Op: speakerOpName, ID: prevID, Name: prevName, Me: true}
	}
	people[intoIdx].Name = name
	people[intoIdx].Me = mergedOwner
	people[intoIdx].MergedInto = ""
	people[fromIdx].Name = ""
	people[fromIdx].Me = false
	people[fromIdx].MergedInto = intoID
	people[fromIdx].Minor = false
	for i := range people {
		if people[i].MergedInto == fromID {
			people[i].MergedInto = intoID
		}
	}
	var undo []SpeakerEditOp
	if fromIdx == idx {
		undo = append(undo, SpeakerEditOp{Op: speakerOpUnmerge, ID: fromID})
		for _, cid := range children {
			undo = append(undo, SpeakerEditOp{Op: speakerOpUnmerge, ID: cid}, SpeakerEditOp{Op: speakerOpMerge, From: cid, Into: fromID})
		}
		if oldName != "" || oldOwner {
			undo = append(undo, SpeakerEditOp{Op: speakerOpName, ID: fromID, Name: oldName, Me: oldOwner})
		}
		if mergedOwner != otherOldOwner {
			undo = append(undo, SpeakerEditOp{Op: speakerOpName, ID: intoID, Name: name, Me: otherOldOwner})
		}
	} else {
		undo = append(undo, SpeakerEditOp{Op: speakerOpName, ID: intoID, Name: oldName, Me: oldOwner})
		undo = append(undo, SpeakerEditOp{Op: speakerOpUnmerge, ID: fromID})
		for _, cid := range children {
			undo = append(undo, SpeakerEditOp{Op: speakerOpUnmerge, ID: cid}, SpeakerEditOp{Op: speakerOpMerge, From: cid, Into: fromID})
		}
		undo = append(undo, SpeakerEditOp{Op: speakerOpName, ID: fromID, Name: name, Me: otherOldOwner})
	}
	if prevOwnerRestore != nil {
		undo = append(undo, *prevOwnerRestore)
	}
	return undo, nil
}

func applyMergeOp(people []SpeakerPerson, from, into SpeakerID) ([]SpeakerEditOp, error) {
	fromIdx := spIndexPerson(people, from)
	if fromIdx < 0 {
		return nil, fmt.Errorf("%w: speaker not found", ErrBadSpeakers)
	}
	if spIndexPerson(people, into) < 0 {
		return nil, fmt.Errorf("%w: speaker not found", ErrBadSpeakers)
	}
	if people[fromIdx].MergedInto != "" {
		return nil, fmt.Errorf("%w: speaker is already merged", ErrBadSpeakers)
	}
	targetID := spCanonicalIDOpt(people, into)
	if targetID == from {
		return nil, fmt.Errorf("%w: cannot merge a speaker into itself", ErrBadSpeakers)
	}
	fromOldName, fromOldOwner := people[fromIdx].Name, people[fromIdx].Me
	var children []SpeakerID
	for i := range people {
		if people[i].MergedInto == from {
			children = append(children, people[i].ID)
		}
	}
	people[fromIdx].MergedInto = targetID
	people[fromIdx].Name = ""
	people[fromIdx].Me = false
	people[fromIdx].Minor = false
	for i := range people {
		if people[i].MergedInto == from {
			people[i].MergedInto = targetID
		}
	}
	undo := []SpeakerEditOp{{Op: speakerOpUnmerge, ID: from}}
	for _, cid := range children {
		undo = append(undo, SpeakerEditOp{Op: speakerOpUnmerge, ID: cid}, SpeakerEditOp{Op: speakerOpMerge, From: cid, Into: from})
	}
	if fromOldName != "" || fromOldOwner {
		undo = append(undo, SpeakerEditOp{Op: speakerOpName, ID: from, Name: fromOldName, Me: fromOldOwner})
	}
	return undo, nil
}

func applyUnmergeOp(people []SpeakerPerson, id SpeakerID) ([]SpeakerEditOp, error) {
	idx := spIndexPerson(people, id)
	if idx < 0 {
		return nil, fmt.Errorf("%w: speaker not found", ErrBadSpeakers)
	}
	if people[idx].MergedInto == "" {
		return nil, fmt.Errorf("%w: speaker is not merged", ErrBadSpeakers)
	}
	prevTarget := people[idx].MergedInto
	people[idx].MergedInto = ""
	people[idx].Name = ""
	people[idx].Me = false
	return []SpeakerEditOp{{Op: speakerOpMerge, From: id, Into: prevTarget}}, nil
}

// applyAutomaticOwnerRole marks the owner speaker from a role hint when the
// user has never edited the roster's names.
func applyAutomaticOwnerRole(people []SpeakerPerson, hints map[SpeakerClusterID]SpeakerRoleHint, clusterToSpeaker map[string]SpeakerID) {
	for i := range people {
		people[i].Me = false
	}
	for cluster, hint := range hints {
		if hint.Role != speakerRoleOwner {
			continue
		}
		id := clusterToSpeaker[strings.TrimSpace(cluster)]
		byID := map[SpeakerID]int{}
		for i := range people {
			byID[people[i].ID] = i
		}
		seen := map[SpeakerID]bool{}
		for id != "" && !seen[id] {
			seen[id] = true
			i, ok := byID[id]
			if !ok {
				return
			}
			if people[i].MergedInto == "" {
				people[i].Me = true
				return
			}
			id = people[i].MergedInto
		}
		return
	}
}

func speakerRecordingDuration(meta *Meta, segs []spSegment) float64 {
	if meta != nil {
		if meta.Duration > 0 {
			return meta.Duration
		}
		if !meta.EndedAt.IsZero() && !meta.StartedAt.IsZero() && meta.EndedAt.After(meta.StartedAt) {
			return meta.EndedAt.Sub(meta.StartedAt).Seconds()
		}
	}
	maxEnd := 0.0
	for _, sg := range segs {
		if sg.End > maxEnd {
			maxEnd = sg.End
		}
	}
	return maxEnd
}

// ensure json stays referenced in builds where helpers are trimmed.
var _ = json.Marshal
