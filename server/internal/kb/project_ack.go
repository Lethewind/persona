package kb

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"

	"github.com/nwverse/persona/server/internal/kbwire"
)

var errAckOtherFields = errors.New("ack_timeline_through is a standalone project update and cannot be combined with other fields")

// ValidateTimelineAckPayload rejects companion fields even when their JSON values decode to Go zero values.
func ValidateTimelineAckPayload(raw json.RawMessage) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	var through, hasOffset, hash, other bool
	for field, value := range fields {
		switch strings.ToLower(field) {
		case "ack_timeline_through":
			if through {
				return errors.New("duplicate ack_timeline_through")
			}
			through, hasOffset = true, !bytes.Equal(value, []byte("null"))
		case "ack_timeline_hash":
			if hash {
				return errors.New("duplicate ack_timeline_hash")
			}
			hash = true
		case "kind", "id", "name":
		default:
			other = true
		}
	}
	if !through && !hash {
		return nil
	}
	if other {
		return errAckOtherFields
	}
	if !hasOffset {
		return errors.New("ack_timeline_hash requires ack_timeline_through")
	}
	return nil
}

// ackStandaloneLocked applies a user's standalone ack_timeline_through. The caller holds applyMu.
func (e *Engine) ackStandaloneLocked(kind, id string, uu UserUpdate) (string, error) {
	if kind != KindProject {
		return "", errors.New("ack_timeline_through applies to projects only")
	}
	through, hash := uu.AckTimelineThrough, uu.AckTimelineHash
	if through == nil {
		return "", errors.New("ack_timeline_hash requires ack_timeline_through")
	}
	if id == "" {
		id = uu.Name
	}
	uu.AckTimelineThrough, uu.AckTimelineHash, uu.Name = nil, "", ""
	// Caller metadata is not part of the standalone acknowledgment payload.
	uu.NotOwner, uu.SensitiveCategories = false, nil
	if !reflect.ValueOf(uu).IsZero() {
		return "", errAckOtherFields
	}
	return e.ackProjectTimelineLocked(id, *through, hash)
}

// ackProjectTimelineLocked advances the summary coverage cursor without touching the summary body.
// The caller holds applyMu.
func (e *Engine) ackProjectTimelineLocked(id string, through int64, hash string) (string, error) {
	if e.Store.ReadOnly() {
		return "", ErrReadOnly
	}
	if through <= 0 {
		return "", errors.New("ack_timeline_through must be a positive byte offset in the project timeline")
	}
	p, ok := e.Store.Project(id)
	if !ok {
		p = e.FindProject(id)
	}
	if p == nil {
		return "", ErrNotFound
	}
	changed, err := e.Store.advanceProjectSummaryCoverage(p.Slug, through, hash)
	if err != nil {
		return "", err
	}
	if changed {
		e.Store.notify(KindProject, p.Slug, "metadata")
	}
	return p.Slug, nil
}

func (s *Store) advanceProjectSummaryCoverage(slug string, through int64, expectedHash string) (bool, error) {
	s.lockArchive()
	defer s.unlockArchive()
	if _, err := s.settleLogLocked(slug); err != nil {
		return false, err
	}
	var project Project
	path := s.entityPath(KindProject, slug)
	exists, err := readJSON(path, &project)
	if err != nil {
		return false, err
	}
	if !exists {
		return false, ErrNotFound
	}
	if project.referenceOnly() {
		return false, fmt.Errorf("%w: cannot acknowledge timeline evidence", ErrReferenceOnly)
	}
	if heldBy(&project.Tagging, "summary") == "" {
		return false, errors.New("ack_timeline_through requires a locked project summary")
	}
	record := project.FieldCoverage["summary"]
	timeline, err := os.Open(s.path(KindProject, slug, "log.md"))
	if errors.Is(err, os.ErrNotExist) {
		return false, errors.New("project has no timeline to acknowledge")
	}
	if err != nil {
		return false, err
	}
	defer timeline.Close()
	info, err := timeline.Stat()
	if err != nil {
		return false, err
	}
	size := info.Size()
	if through > size {
		return false, fmt.Errorf("ack_timeline_through %d is outside the project timeline; reread the latest project timeline", through)
	}
	prefixHash, ok := timelineHash(timeline, 0, through, size)
	if !ok || expectedHash == "" || prefixHash != expectedHash {
		return false, errors.New("ack_timeline_hash is missing or does not match; reread the latest project timeline and use its freshness.timeline_hash")
	}
	if record.Cutoff == nil {
		record.Cutoff = &kbwire.ProjectCutoff{}
		record.ValueHash = evidenceHash([]byte(s.Summary(KindProject, slug)))
	}
	previous, _ := record.timelineRangeIn(timeline, size)
	if through < previous.Through {
		return false, fmt.Errorf("ack_timeline_through %d must not move the summary coverage backwards from %d", through, previous.Through)
	}
	hash, err := projectAckTimeline(timeline, size, previous.From, through)
	if err != nil {
		return false, err
	}
	if through == previous.Through {
		if hash != previous.Hash {
			return false, errors.New("timeline evidence changed since the last acknowledgement")
		}
		return false, nil
	}
	if project.FieldCoverage == nil {
		project.FieldCoverage = map[string]projectFieldRecord{}
	}
	record = record.withTimelineRange(projectTimelineRange{previous.From, through, hash})
	record.BeforeRezone = nil
	project.FieldCoverage["summary"] = record
	if err := s.beginUnkeyedSummaryWrite(KindProject, slug); err != nil {
		return false, err
	}
	return true, s.writeProjectReplayMetadata(&project)
}

// projectAckTimeline validates that through is the exclusive end of a "- " timeline entry at or before the current
// end of the settled timeline, and returns the hash of log.md[from:through] for the advanced coverage record.
func projectAckTimeline(f *os.File, size, from, through int64) (string, error) {
	if through < from {
		return "", errors.New("ack_timeline_through is before the recorded summary coverage start")
	}
	found := false
	pos, newline := size, int64(0)
	err := linesBack(f, size, logChunk, func(line []byte) bool {
		end := pos + newline
		pos -= int64(len(line))
		if bytes.HasPrefix(line, []byte("- ")) && end == through {
			found = true
			return false
		}
		pos--
		newline = 1
		return end >= through
	})
	if err != nil {
		return "", err
	}
	if !found {
		return "", fmt.Errorf("ack_timeline_through %d is not the end of a timeline entry", through)
	}
	hash, ok := timelineHash(f, from, through, size)
	if !ok {
		return "", errors.New("ack_timeline_through does not match the project timeline")
	}
	return hash, nil
}
