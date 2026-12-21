package usageledger

import (
	"hash/fnv"
	"io"
	"os"
	"runtime"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/codex/codexlivetools"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/tokenuse"
)

// Live-window constants. The node root keeps same-name aliases so callers and
// tests read the historical values.
const (
	Window  = 26 * time.Hour // "today" in any time zone, and the hour before
	Every   = 10 * time.Second
	MaxRead = 64 << 20 // per file and scan; a backlog continues on the next scan
	MaxLine = codexlivetools.MaxLine
)

// Key identifies one summed minute/model/launcher/agent/dir bucket. It is
// comparable and keys maps.
type key struct {
	Minute   int64
	Model    string
	Launcher string
	Agent    string
	Dir      string // where its session started ("" while the manager does not keep it)
}

// File tracks one scanned transcript's offset and parser state.
type fileState struct {
	Session string // its session or thread id (Source.Session)
	Dir     string // where that session started, as a bucket names it; "" when not kept
	Off     int64
	Parser  tokenuse.Parser
	// Skip marks the latest non-More request as not counted; At/AtSession name
	// its bucket so its More records add to the same request. AtNanos is the
	// counted request's Unix nanos, used when a later More chunk omits its own
	// timestamp (tokenuse.Record.TimeNanos is 0 then).
	Skip      bool
	At        Key
	AtSession string
	AtNanos   int64
	Zst       LiveStamp
}

// LiveStamp is a compressed file's (size, mtime) scan marker.
type LiveStamp struct {
	done  bool
	size  int64
	mtime time.Time
}

// Unchanged reports whether the snapshot matches the last completed scan.
func (s *LiveStamp) Unchanged(size int64, mtime time.Time) bool {
	return s.done && s.size == size && s.mtime.Equal(mtime)
}

// Mark records a completed scan for the given file snapshot.
func (s *LiveStamp) Mark(size int64, mtime time.Time) {
	s.done, s.size, s.mtime = true, size, mtime
}

// Report is the typed "usage" notification payload. Its JSON field names match
// the historical map payload exactly.
type report struct {
	Buckets   []proto.UsageReportBucket `json:"buckets"`
	Full      bool                      `json:"full"`
	Launchers bool                      `json:"launchers"`
	Dirs      []proto.UsageDir          `json:"dirs,omitempty"`
}

// Meter is the incremental token-usage aggregator and the backfill scanner's
// counting engine. All fields are exported so the node root's white-box tests
// drive the exact historical lifecycle through a root alias.
type meter struct {
	Files   map[string]*File
	Buckets map[Key]*proto.UsageReportBucket
	Dirty   map[Key]bool
	// Counted: every reply counted in the window (record Key -> minute), so a
	// fork's copy in another file is not counted again.
	Counted map[string]int64
	// LauncherOf names the launcher of a session ("" unknown); nil: none.
	LauncherOf  func(session string) string
	Sessions    bool   // live reports split by session, negotiated once per connection
	LegacyCodex string // the only registered home whose session IDs are raw thread IDs
	Sent        bool   // the first report (full) is out
	SentAt      time.Time
	// Backfill knobs: Step is bucket seconds (0 => a minute); Until stops
	// counting; Seen hashes reply ids for the long backfill window.
	Step  int64
	Until time.Time
	Seen  map[uint64]struct{}
	// Directory attribution ports.
	FileDir   func(Path) string
	RecordDir func(q Query, session string) string
	// CwdDir resolves a compressed backfill file's recorded cwd to a bucket
	// directory (the root binds session-state + DirKey).
	CwdDir func(*BackfillFile) string
	Dirs   *DirBook
	// Live is the optional five-second sliding-window rate ring (#36157). The
	// live node meter attaches it; backfill meters leave it nil so historical
	// scans never feed live telemetry.
	Live *LiveRate
	// Open is the opener seam; nil uses Host.Open.
	Open OpenFunc
}

// NewMeter returns an empty meter with the live maps.
func NewMeter() *Meter {
	return &Meter{
		Files:   map[string]*File{},
		Buckets: map[Key]*proto.UsageReportBucket{},
		Dirty:   map[Key]bool{},
		Counted: map[string]int64{},
	}
}

// NewLiveMeter is NewMeter with the five-second live-rate ring attached for the
// running node. Historical backfill meters use NewMeter and leave Live nil.
func NewLiveMeter() *Meter {
	m := NewMeter()
	m.Live = NewLiveRate()
	return m
}

// LiveEvery is the live-rate frame cadence.
const LiveEvery = 5 * time.Second

// LiveFrame drains the ring for one tick and returns the frame to send, or nil
// when idle/unchanged. It is safe to call from the meter's scan loop.
func (m *Meter) LiveFrame(now time.Time) *proto.LiveRateFrame {
	if m.Live == nil {
		return nil
	}
	return m.Live.Drain(now)
}

// ObserveRuntime feeds one deduplicated non-file-metered runtime usage report
// (buffered by the node's runtimeextras.UsageReports) into the same five-second
// ring file-metered records use. Each accepted report is one counted request;
// request-id deduplication already happened before the observation was buffered.
// A nil meter or ring (historical/backfill meters) drops the event.
func (m *Meter) ObserveRuntime(whenNanos int64, model, launcher, session string, out int64) {
	if m == nil || m.Live == nil {
		return
	}
	m.Live.Observe(whenNanos, model, launcher, session, out, true)
}

// RuntimeLiveSource is the node's buffer of accepted, deduplicated runtime
// usage reports. The node binds it to runtimeextras.UsageReports; usageledger
// never imports internal/node. DrainLive hands over every buffered observation
// once and clears the buffer.
type RuntimeLiveSource interface {
	DrainLive(emit func(atNanos int64, model, launcher, session string, output int64))
}

// LiveFrameFromRuntime drains the node's buffered runtime observations into the
// five-second ring and then drains the frame for now. Runtime agents therefore
// enter the exact same sliding window and cadence as file-metered agents in one
// tick, before the frame is emitted. A nil source is ignored; a meter without a
// ring still drains the source so its buffer cannot grow.
func (m *Meter) LiveFrameFromRuntime(now time.Time, source RuntimeLiveSource) *proto.LiveRateFrame {
	if source != nil {
		source.DrainLive(m.ObserveRuntime)
	}
	return m.LiveFrame(now)
}

func (m *Meter) opener() OpenFunc {
	if m.Open != nil {
		return m.Open
	}
	return Host.Open
}

// NewFile is the meter's base state of a file read for the first time, from
// off: session id and parser only. Directory/codex attribution is applied by
// NewAttributedFile so the zst single-pass path keeps its cwd precedence.
func (m *Meter) NewFile(f Path, off int64) *File {
	return &File{Session: f.Source.Session(f.Path), Off: off, Parser: f.Source.Parser()}
}

// NewAttributedFile is NewFile with the legacy Codex source-id rewrite and the
// directory attribution port, matching the historical root newFile method.
func (m *Meter) NewAttributedFile(f Path, off int64) *File {
	uf := m.NewFile(f, off)
	if m.LegacyCodex != "" && f.Source.Agent() == tokenuse.Codex && Host.CodexSource != nil {
		uf.Session = Host.CodexSource(f.Path, m.LegacyCodex)
	}
	if m.FileDir != nil {
		uf.Dir = m.FileDir(f)
	}
	return uf
}

// Scan reads what f gained since the last scan, up to the size its stat says.
func (m *Meter) Scan(f Path, cutoff time.Time) {
	if Host.Zst.IsZst(f.Path) {
		m.ScanZst(f, cutoff)
		return
	}
	uf := m.Files[f.Path]
	if uf == nil {
		uf = m.NewAttributedFile(f, StartOffset(f.Path, f.Stat.Size(), cutoff))
		m.Files[f.Path] = uf
	}
	if f.Stat.Size() < uf.Off { // rewritten: read again, its session start dir kept
		*uf = File{Dir: uf.Dir, Session: uf.Session, Parser: f.Source.Parser()}
	}
	if f.Stat.Size() == uf.Off {
		return
	}
	fh, err := m.opener()(f.Path)
	if err != nil {
		return
	}
	defer fh.Close()
	end := min(f.Stat.Size(), uf.Off+MaxRead)
	uf.Off += EachLine(io.NewSectionReader(fh, uf.Off, end-uf.Off), func(line []byte) {
		if r, ok := uf.Parser.Line(line); ok {
			m.Add(uf, r, cutoff)
		}
	})
}

// ScanZst streams a compressed .jsonl.zst rollout once per (size, mtime).
func (m *Meter) ScanZst(f Path, cutoff time.Time) {
	uf := m.Files[f.Path]
	if uf != nil && uf.Zst.Unchanged(f.Stat.Size(), f.Stat.ModTime()) {
		return
	}
	if uf == nil {
		uf = m.NewAttributedFile(f, 0)
		m.Files[f.Path] = uf
	} else {
		*uf = File{Dir: uf.Dir, Session: uf.Session, Parser: f.Source.Parser()}
	}
	off, ok := Host.Zst.StreamLive(f.Path, f.Stat.Size(), m.opener(), EachLine, func(line []byte) {
		if r, ok := uf.Parser.Line(line); ok {
			m.Add(uf, r, cutoff)
		}
	})
	if ok {
		uf.Off = off
		uf.Zst.Mark(f.Stat.Size(), f.Stat.ModTime())
	}
}

// Add counts a record of uf's session with the historical dedupe rules.
func (m *Meter) Add(uf *File, r tokenuse.Record, cutoff time.Time) {
	if r.More {
		if !uf.Skip {
			whenNanos := r.TimeNanos
			if whenNanos <= 0 {
				whenNanos = uf.AtNanos // a timestamp-less More chunk belongs to its request's bucket
			}
			m.AddTo(uf.At, uf.AtSession, r.Tokens, false, whenNanos)
		}
		return
	}
	uf.Skip = true
	if r.TimeNanos < cutoff.UnixNano() || !m.Until.IsZero() && r.TimeNanos >= m.Until.UnixNano() {
		return
	}
	step := m.Step
	if step <= 0 {
		step = 60
	}
	minute := r.TimeNanos / 1_000_000_000 / step * step
	if r.Key != "" && m.Seen != nil {
		h := fnv.New64a()
		h.Write([]byte(r.Key))
		if _, ok := m.Seen[h.Sum64()]; ok {
			return
		}
		m.Seen[h.Sum64()] = struct{}{}
	} else if r.Key != "" {
		if _, ok := m.Counted[r.Key]; ok {
			return
		}
		m.Counted[r.Key] = minute
	}
	model := r.Model
	if model == "" {
		model = "unknown"
	}
	session := uf.Session
	if r.Session != "" { // a database row says its session
		session = r.Session
	}
	launcher := ""
	if m.LauncherOf != nil && session != "" {
		launcher = m.LauncherOf(session)
	}
	uf.Skip, uf.At = false, Key{Minute: minute, Model: model, Launcher: launcher, Agent: r.Agent, Dir: uf.Dir}
	uf.AtSession = session
	uf.AtNanos = r.TimeNanos
	m.AddTo(uf.At, session, r.Tokens, true, r.TimeNanos)
}

// AddTo adds t to bucket k, counting a request when request is true. whenNanos
// is the record time used by the five-second live-rate ring.
func (m *Meter) AddTo(k Key, session string, t tokenuse.Tokens, request bool, whenNanos int64) {
	b := m.Buckets[k]
	if b == nil {
		b = &proto.UsageReportBucket{UsageBucket: proto.UsageBucket{Minute: k.Minute, Model: k.Model, Launcher: k.Launcher, Agent: k.Agent, Dir: k.Dir}}
		m.Buckets[k] = b
	}
	delta := proto.UsageCounts{Input: t.Input, CacheWrite: t.CacheWrite, CacheRead: t.CacheRead, Output: t.Output}
	if request {
		delta.Requests = 1
	}
	b.Add(session, m.Sessions, delta)
	m.Dirty[k] = true
	if m.Live != nil {
		m.Live.Observe(whenNanos, k.Model, k.Launcher, session, t.Output, request)
	}
}

// Prune drops buckets and dedupe keys older than cutoff and files no longer
// present/modified in the window.
func (m *Meter) Prune(cutoff time.Time) {
	for k := range m.Buckets {
		if k.Minute < cutoff.Unix()/60*60 {
			delete(m.Buckets, k)
			delete(m.Dirty, k)
		}
	}
	for r, minute := range m.Counted {
		if minute < cutoff.Unix()/60*60 {
			delete(m.Counted, r)
		}
	}
	for p := range m.Files {
		if st, err := os.Stat(p); err != nil || st.ModTime().Before(cutoff) {
			delete(m.Files, p)
		}
	}
}

// Report builds the changed/full report. It returns false when nothing changed
// within the per-minute quiet window.
func (m *Meter) Report(now time.Time) (*Report, bool) {
	full := !m.Sent
	if !full && len(m.Dirty) == 0 && now.Sub(m.SentAt) < time.Minute {
		return nil, false
	}
	list := []proto.UsageReportBucket{}
	for k, b := range m.Buckets {
		if full || m.Dirty[k] {
			list = append(list, *b)
		}
	}
	m.Dirty = map[Key]bool{}
	m.Sent, m.SentAt = true, now
	out := &Report{Buckets: list, Full: full, Launchers: true}
	if m.Dirs != nil {
		if dirs := m.Dirs.Take(full); len(dirs) > 0 {
			out.Dirs = dirs
		}
	}
	return out, true
}

// EachLine is the forward line scanner shared with the node root's lines.go.
func EachLine(r io.Reader, fn func([]byte)) int64 {
	return EachLineAt(r, func(line []byte, _, _ int64) bool { fn(line); return true })
}

// EachLineAt scans complete lines with offsets.
func EachLineAt(r io.Reader, fn func(line []byte, at, size int64) bool) int64 {
	return codexlivetools.ScanLines(r, fn)
}

// StartOffset finds where a big file's window starts by stepping back from EOF.
func StartOffset(path string, size int64, cutoff time.Time) int64 {
	off, _ := StartOffsetFrom(path, size, cutoff, 4<<20)
	return off
}

// StartOffsetFrom is StartOffset with a caller-chosen small-file threshold.
func StartOffsetFrom(path string, size int64, cutoff time.Time, small int64) (off, probed int64) {
	return Host.Zst.StartOffsetFrom(path, size, cutoff, small)
}

// FirstTime is the first timestamp value in b.
func FirstTime(b []byte) time.Time { return Host.Zst.FirstTime(b) }

// LoadAverage is bound by the root to sysmon.
func LoadAverage() float64 {
	if Host.LoadAverage != nil {
		return Host.LoadAverage()
	}
	return 0
}

// NumCPU reports the machine count; indirection keeps tests deterministic.
var NumCPU = runtime.NumCPU
