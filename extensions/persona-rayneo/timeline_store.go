package main

import (
	"cmp"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

// Keep the reader scoped to this importer's records. No kb.read, audio, keys,
// user-entered file paths or extra network access. The KB is still authoritative.
const timelineKeep = 30

var hexKey = regexp.MustCompile("^[0-9a-f]{64}$")
var dayKey = regexp.MustCompile("^[0-9]{4}-[0-9]{2}-[0-9]{2}$")

type timelineStore struct{ mu sync.RWMutex }
type line struct {
	Key                    string
	At, End                int64
	Text, Speaker, Session string
	ASR                    string      `json:",omitempty"`
	Note                   *digestNote `json:",omitempty"`
}
type digestNote struct {
	Scene, Title, Summary string
	Keys                  []string
	Coverage              string            `json:",omitempty"`
	ChapterNames          map[string]string `json:",omitempty"`
	ChapterStarts         []string          `json:",omitempty"`
}
type segment struct {
	topics        []chapter // optional per-request cache, never persisted
	Lines         []line
	From, To      int64
	Key           string
	Notes         []digestNote
	Scene, Reason string
	Override      string
	Recap         *digestNote
	Source        string // provenance for native portal fields versus local derivations
}

func hashID(s string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(s))) }
func (s *importer) archive() string {
	k := s.selection()
	if s.dir == "" || !hexKey.MatchString(k) {
		return ""
	}
	return filepath.Join(s.dir, "journal-v1", k)
}
func localDay(ms int64, zone *time.Location) string {
	return time.UnixMilli(ms).In(zone).Format(time.DateOnly)
}
func writePrivate(file string, v any) error {
	b, e := json.Marshal(v)
	if e != nil {
		return e
	}
	return writePrivateBytes(file, b)
}
func writePrivateBytes(file string, b []byte) error {
	var e error
	dir := filepath.Dir(file)
	if e = os.MkdirAll(dir, 0700); e != nil {
		return e
	}
	f, e := os.CreateTemp(dir, ".save-")
	if e != nil {
		return e
	}
	defer os.Remove(f.Name())
	if _, e = f.Write(b); e == nil {
		e = f.Sync()
	}
	ce := f.Close()
	if e != nil {
		return e
	}
	if ce != nil {
		return ce
	}
	return os.Rename(f.Name(), file)
}
func readPrivate(file string, v any) bool {
	return readPrivateLimit(file, v, 512<<10)
}
func readPrivateLimit(file string, v any, limit int64) bool {
	st, e := os.Lstat(file)
	if e != nil || !st.Mode().IsRegular() || st.Size() > limit {
		return false
	}
	b, e := os.ReadFile(file)
	return e == nil && json.Unmarshal(b, v) == nil
}
func saveLine(base string, x line) error {
	if !hexKey.MatchString(x.Key) || x.At <= 0 || x.End < x.At || x.End > maxMillis || x.Text == "" || len(x.Text) > maxText {
		return errors.New("invalid timeline record")
	}
	path := filepath.Join(base, localDay(x.At, time.UTC), x.Key+".json")
	var old line
	if readPrivate(path, &old) {
		if old.Key != x.Key || old.At != x.At || old.End != x.End || old.Text != x.Text || old.Session != x.Session || old.Speaker != x.Speaker {
			return errors.New("conflicting timeline record")
		}
		if x.Note == nil || old.Note != nil {
			return nil
		}
	}
	return writePrivate(path, x)
}
func expireDays(dir string, now time.Time) {
	dirs, _ := os.ReadDir(dir)
	for _, d := range dirs {
		if !d.IsDir() || !dayKey.MatchString(d.Name()) {
			continue
		}
		start, err := time.Parse(time.DateOnly, d.Name())
		if err == nil && start.Before(now.UTC().Truncate(24*time.Hour).AddDate(0, 0, -timelineKeep)) {
			_ = os.RemoveAll(filepath.Join(dir, d.Name()))
		}
	}
}
func lineOf(id wire.DeviceRelayDeviceID, r record) line {
	return line{Key: strings.TrimPrefix(string(document(id, r).ID), "rayneo-"), At: r.At, End: r.End, Speaker: r.Speaker, Session: r.Session, Text: r.Text, ASR: r.ASR}
}
func (s *importer) storeLines(id wire.DeviceRelayDeviceID, rs []record, n *digestNote) error {
	if s.dir == "" || len(rs) == 0 {
		return nil
	}
	s.journal.mu.Lock()
	defer s.journal.mu.Unlock()
	base := s.archive()
	if base == "" || deviceKey(id) != s.selection() {
		return errors.New("timeline device changed")
	}
	expireDays(base, time.Now())
	for i, r := range rs {
		x := lineOf(id, r)
		if i == 0 && n != nil {
			for _, a := range rs {
				n.Keys = append(n.Keys, lineOf(id, a).Key)
			}
			x.Note = n
		}
		if e := saveLine(base, x); e != nil {
			return e
		}
	}
	return nil
}
func dayLines(base string, start time.Time) ([]line, error) {
	return readDay(base, start, nil)
}
func readDay(base string, start time.Time, edits map[string]annotation) ([]line, error) {
	var out []line
	end := start.AddDate(0, 0, 1)
	for d := start.UTC().Truncate(24 * time.Hour); d.Before(end); d = d.Add(24 * time.Hour) {
		dir := filepath.Join(base, d.Format(time.DateOnly))
		files, e := os.ReadDir(dir)
		if errors.Is(e, os.ErrNotExist) {
			continue
		}
		if e != nil {
			return nil, e
		}
		for _, f := range files {
			k, ok := strings.CutSuffix(f.Name(), ".json")
			if id, isNote := strings.CutPrefix(k, "note-"); ok && isNote && edits != nil && hexKey.MatchString(id) {
				var a annotation
				if !readPrivate(filepath.Join(dir, f.Name()), &a) {
					return nil, errors.New("unreadable timeline annotation")
				}
				if a.Label != "" || a.Recap != nil {
					edits[id] = a
				}
				continue
			}
			if !ok || !hexKey.MatchString(k) {
				continue
			}
			var x line
			if !readPrivate(filepath.Join(dir, f.Name()), &x) || x.Key != k || x.End < x.At || x.End > maxMillis || len(x.Text) > maxText {
				return nil, errors.New("unreadable timeline record")
			}
			if x.At >= start.UnixMilli() && x.At < end.UnixMilli() {
				out = append(out, x)
			}
		}
	}
	slices.SortFunc(out, compareLine)
	return out, nil
}

// Natural reading order within a day: start, then end for equal starts, and
// the stable record key as the deterministic final tiebreak.
func compareLine(a, b line) int {
	if a.At != b.At {
		return cmp.Compare(a.At, b.At)
	}
	if a.End != b.End {
		return cmp.Compare(a.End, b.End)
	}
	if a.Key != b.Key {
		return cmp.Compare(a.Key, b.Key)
	}
	return cmp.Compare(a.Text, b.Text)
}
func splitLines(lines []line) []segment { return episodes(lines, nil) }

// Recover the span of a pre-0.7.4 edit. Old labels have only a start key.
// The historical limits apply exclusively to those labels, never to new data.
func editedSpan(xs []line, a annotation) int {
	if a.Through != "" {
		if i := slices.IndexFunc(xs, func(x line) bool { return x.Key == a.Through }); i >= 0 {
			return i + 1
		}
		return len(xs)
	}
	if a.Recap != nil && len(a.Recap.Keys) > 0 {
		return min(len(xs), len(a.Recap.Keys))
	}
	n := 0
	for n < len(xs) && n < 120 && xs[n].At-xs[0].At < 25*60_000 {
		n++
	}
	return n
}

func episodes(lines []line, edits map[string]annotation) []segment {
	var groups []segment
	for len(lines) > 0 {
		// A pause is measured from the furthest end, including overlaps.
		end, until := 1, lines[0].End
		for end < len(lines) && lines[end].Session == lines[0].Session && lines[end].At-until <= 5*60_000 {
			until = max(until, lines[end].End)
			end++
		}
		xs := lines[:end]
		lines = lines[end:]
		boundaries := sceneBoundaries(xs)
		for i := 0; i < len(xs); {
			a, edited := edits[xs[i].Key]
			stop := len(xs)
			if edited {
				stop = i + editedSpan(xs[i:], a)
			}
			j := i + 1
			for ; j < stop; j++ {
				if _, ok := edits[xs[j].Key]; ok || (!edited && boundaries[j]) {
					break
				}
			}
			g := makeSegment(xs[i:j])
			if edited {
				g.apply(a)
			}
			groups = append(groups, g)
			i = j
		}
	}
	return groups
}

func makeSegment(xs []line) segment {
	g := segment{Lines: xs, From: xs[0].At, Key: xs[0].Key}
	keys := make(map[string]bool, len(xs))
	for _, x := range xs {
		keys[x.Key] = true
		g.To = max(g.To, x.End)
	}
	for _, x := range xs {
		// Never show a batch summary on a different session or date.
		if n := x.Note; n != nil && len(n.Keys) > 0 && !slices.ContainsFunc(n.Keys, func(k string) bool { return !keys[k] }) {
			g.Notes = append(g.Notes, *n)
		}
	}
	g.Scene, g.Reason = detect(xs, g.Notes)
	return g
}

func (s *importer) day(start time.Time) ([]segment, error) {
	s.journal.mu.RLock()
	defer s.journal.mu.RUnlock()
	base := s.archive()
	if base == "" {
		return nil, nil
	}
	edits := map[string]annotation{}
	rows, e := readDay(base, start, edits)
	if e != nil {
		return nil, e
	}
	return episodes(rows, edits), nil
}

type annotation struct {
	Through string `json:",omitempty"`
	Label   string
	Recap   *digestNote
}

func (g *segment) annotationPath(base string) string {
	return filepath.Join(base, localDay(g.From, time.UTC), "note-"+g.Key+".json")
}
func (g *segment) apply(a annotation) {
	if a.Recap != nil && (slices.Equal(a.Recap.Keys, g.keys()) || a.Recap.Coverage != "" && a.Recap.Coverage == g.coverage()) {
		g.Recap = a.Recap
		if compatibleScene(a.Recap.Scene, g.Lines) && a.Recap.Scene != "unknown" && (!playback(g.Scene) || playback(a.Recap.Scene)) {
			g.Scene, g.Reason = a.Recap.Scene, "根据整段转写推测"
		}
	}
	if validScene(a.Label) {
		g.Override = a.Label
		g.Scene, g.Reason = a.Label, "你已标注"
	}
}
func (g segment) coverage() string {
	sum := sha256.New()
	for _, x := range g.Lines {
		sum.Write([]byte(x.Key))
	}
	return fmt.Sprintf("%x", sum.Sum(nil))
}
func (g segment) keys() []string {
	keys := make([]string, len(g.Lines))
	for i, x := range g.Lines {
		keys[i] = x.Key
	}
	return keys
}
func (s *importer) annotate(base string, g segment, label string, n *digestNote) error {
	s.journal.mu.Lock()
	defer s.journal.mu.Unlock()
	if base == "" || base != s.archive() {
		return errors.New("changed binding")
	}
	path := g.annotationPath(base)
	var a annotation
	readPrivate(path, &a)
	a.Through = g.Lines[len(g.Lines)-1].Key
	if n != nil {
		a.Recap = n
	} else {
		a.Label = label
	}
	return writePrivate(path, a)
}
