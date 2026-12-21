package docwriter

import (
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"
)

// speakerNameRunes is the owner-chosen speaker name cap, mirroring
// recordingspeakers.ParseSpeakerName (the extension cannot import the Core
// domain package).
const speakerNameRunes = 100

// canonicalSpeakerID reports whether raw is the canonical numbered speaker
// handle "s" followed by a positive decimal integer without leading zeros
// (recordingspeakers.ParseSpeakerID).
func canonicalSpeakerID(raw string) (SpeakerID, bool) {
	if len(raw) < 2 || raw[0] != 's' {
		return "", false
	}
	digits := raw[1:]
	if digits[0] == '0' {
		return "", false
	}
	for i := 0; i < len(digits); i++ {
		if digits[i] < '0' || digits[i] > '9' {
			return "", false
		}
	}
	n := 0
	for _, r := range digits {
		n = n*10 + int(r-'0')
	}
	if n <= 0 {
		return "", false
	}
	return SpeakerID(raw), true
}

// normalizeSpeakerName validates and trims an owner-chosen name: one line,
// non-empty and at most speakerNameRunes runes.
func normalizeSpeakerName(raw string) (string, error) {
	if strings.ContainsAny(raw, "\n\r") {
		return "", fmt.Errorf("%w: speaker name must be one line", ErrInvalidRequest)
	}
	name := strings.TrimSpace(raw)
	if name == "" {
		return "", fmt.Errorf("%w: speaker name is required", ErrInvalidRequest)
	}
	if utf8.RuneCountInString(name) > speakerNameRunes {
		return "", fmt.Errorf("%w: speaker name is at most %d characters", ErrInvalidRequest, speakerNameRunes)
	}
	return name, nil
}

// meetingRosterEdit is the result of applying name mappings to a meeting part.
type meetingRosterEdit struct {
	// Raw is the preserved whole meeting document with only the speakers
	// roster names and edit counter changed.
	Raw []byte
	// Renamed is the number of roster entries whose name actually changed.
	Renamed int
	// NameOps is the number of rename operations applied (each bumps
	// speakers.edits.name once, matching the legacy domain rule).
	NameOps int
}

// renameMeetingSpeakers applies owner name mappings to a whole meeting.json
// document while preserving every other top-level and speaker field
// byte-semantically. Core replaces the whole meeting on a DocMeeting commit and
// only carries the revs vector forward, so an extension writer must read the
// full document and send it back with a surgical change rather than a sparse
// speakers block.
//
// The JSON is edited through raw message envelopes so historical fields Core's
// current struct does not model yet are retained in the payload (Core's own
// decoder still owns the canonical projection).
func renameMeetingSpeakers(raw []byte, renames []SpeakerRename) (meetingRosterEdit, error) {
	var top map[string]json.RawMessage
	if len(raw) == 0 {
		top = map[string]json.RawMessage{}
	} else if err := json.Unmarshal(raw, &top); err != nil {
		return meetingRosterEdit{}, fmt.Errorf("%w: meeting document is not valid JSON: %v", ErrInvalidRequest, err)
	}

	var speakers map[string]json.RawMessage
	if sr, ok := top["speakers"]; ok && len(sr) > 0 {
		if err := json.Unmarshal(sr, &speakers); err != nil {
			return meetingRosterEdit{}, fmt.Errorf("%w: meeting speakers block is not valid JSON: %v", ErrInvalidRequest, err)
		}
	}
	if speakers == nil {
		speakers = map[string]json.RawMessage{}
	}

	peopleRaw, ok := speakers["people"]
	if !ok || len(peopleRaw) == 0 {
		return meetingRosterEdit{}, fmt.Errorf("%w: speakers roster is empty", ErrNotFound)
	}
	var people []json.RawMessage
	if err := json.Unmarshal(peopleRaw, &people); err != nil {
		return meetingRosterEdit{}, fmt.Errorf("%w: speakers.people is not a JSON array: %v", ErrInvalidRequest, err)
	}

	byID := make(map[SpeakerID]int, len(people))
	for i, pr := range people {
		var head struct {
			ID         SpeakerID `json:"id"`
			MergedInto SpeakerID `json:"merged_into"`
		}
		if err := json.Unmarshal(pr, &head); err != nil {
			return meetingRosterEdit{}, fmt.Errorf("%w: speaker person %d is not valid JSON: %v", ErrInvalidRequest, i, err)
		}
		byID[head.ID] = i
	}

	edit := meetingRosterEdit{}
	for _, rn := range renames {
		idx, found := byID[rn.ID]
		if !found {
			return meetingRosterEdit{}, fmt.Errorf("%w: speaker %s has no roster entry", ErrNotFound, rn.ID)
		}
		var head struct {
			Name       string    `json:"name"`
			MergedInto SpeakerID `json:"merged_into"`
		}
		if err := json.Unmarshal(people[idx], &head); err != nil {
			return meetingRosterEdit{}, fmt.Errorf("%w: speaker %s is not valid JSON: %v", ErrInvalidRequest, rn.ID, err)
		}
		if head.MergedInto != "" {
			return meetingRosterEdit{}, fmt.Errorf("%w: speaker %s was merged and cannot be renamed", ErrInvalidRequest, rn.ID)
		}
		nameRaw, err := json.Marshal(rn.Name)
		if err != nil {
			return meetingRosterEdit{}, err
		}
		var person map[string]json.RawMessage
		if err := json.Unmarshal(people[idx], &person); err != nil {
			return meetingRosterEdit{}, err
		}
		person["name"] = nameRaw
		reEncoded, err := json.Marshal(person)
		if err != nil {
			return meetingRosterEdit{}, err
		}
		people[idx] = reEncoded
		if head.Name != rn.Name {
			edit.Renamed++
		}
		edit.NameOps++
	}

	peopleOut, err := json.Marshal(people)
	if err != nil {
		return meetingRosterEdit{}, err
	}
	speakers["people"] = peopleOut

	// Bump speakers.edits.name by the number of name operations, preserving
	// the rest of the edits counters.
	edits := map[string]json.RawMessage{}
	if er, ok := speakers["edits"]; ok && len(er) > 0 {
		if err := json.Unmarshal(er, &edits); err != nil {
			return meetingRosterEdit{}, fmt.Errorf("%w: speakers.edits is not valid JSON: %v", ErrInvalidRequest, err)
		}
	}
	var nameCount int
	if nr, ok := edits["name"]; ok {
		_ = json.Unmarshal(nr, &nameCount)
	}
	nameCount += edit.NameOps
	nc, _ := json.Marshal(nameCount)
	edits["name"] = nc
	editsOut, err := json.Marshal(edits)
	if err != nil {
		return meetingRosterEdit{}, err
	}
	speakers["edits"] = editsOut

	speakersOut, err := json.Marshal(speakers)
	if err != nil {
		return meetingRosterEdit{}, err
	}
	top["speakers"] = speakersOut
	topOut, err := json.MarshalIndent(top, "", "  ")
	if err != nil {
		return meetingRosterEdit{}, err
	}
	edit.Raw = append(topOut, '\n')
	return edit, nil
}

// meetingTokenFromRaw reproduces the Core scalar meeting CAS token: the sum of
// the revs vector. It is used by the test double and by the writer's retry
// path through ReadPart's Revision; the writer itself never computes it.
func meetingTokenFromRaw(raw []byte) int64 {
	var m struct {
		Revs map[string]int64 `json:"revs"`
	}
	_ = json.Unmarshal(raw, &m)
	var total int64
	for _, v := range m.Revs {
		total += v
	}
	return total
}
