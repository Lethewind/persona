// Package transcript's export reader owns the bounded incremental read of the
// Antigravity compact/full transcript exports: file identity and settle rules,
// append witnesses, digest continuity, the parsed-export value and the
// checkpoint codec. The node root keeps the striped read locks, snapshot LRU,
// revision cache, screen-error merge and language marking; it supplies the
// checkpoint store through CheckpointStore.
//
//persona:layer library
package transcript

import (
	"bytes"
	"crypto/sha256"
	"encoding"
	"encoding/json"
	"errors"
	"hash"
	"hash/crc32"
	"io"
	"os"
	"slices"
	"time"

	agytext "github.com/nwverse/persona/server/internal/agentexec/agy/agyfulltext"
	"github.com/nwverse/persona/server/internal/agentexec/agy/agyinput"
	"github.com/nwverse/persona/server/internal/agentexec/agy/promptnotice"
	"github.com/nwverse/persona/server/internal/transcript/diskindex"
)

// stampAnchorBytes bounds the identity CRC window; it matches the node's
// transcriptindex anchor so checkpoint metadata stays byte-compatible.
const stampAnchorBytes = 4 << 10

// Stamp computes the identity of the length-byte prefix of rel inside root:
// inode, file size, modification/change times, and a CRC of bounded anchor
// bytes at the start and around length. It opens and closes the source promptly.
func Stamp(root *os.Root, rel string, info os.FileInfo, length int64) (diskindex.Meta, bool) {
	if root == nil || info == nil || !info.Mode().IsRegular() || length < 0 || length > info.Size() {
		return diskindex.Meta{}, false
	}
	f, err := root.Open(rel)
	if err != nil {
		return diskindex.Meta{}, false
	}
	defer f.Close()
	h := crc32.NewIEEE()
	if length > 0 {
		head := min(length, int64(stampAnchorBytes))
		buf := make([]byte, int(head))
		if nr, err := f.ReadAt(buf, 0); err != nil && err != io.EOF || nr != len(buf) {
			return diskindex.Meta{}, false
		}
		_, _ = h.Write(buf)
		tail := min(length, int64(stampAnchorBytes))
		buf = make([]byte, int(tail))
		if nr, err := f.ReadAt(buf, length-tail); err != nil && err != io.EOF || nr != len(buf) {
			return diskindex.Meta{}, false
		}
		_, _ = h.Write(buf)
	}
	meta := diskindex.NewMeta(diskindex.FileInode(info), info.Size(), info.ModTime(), diskindex.FileChangeTime(info), h.Sum32(), []byte{1})
	return meta, true
}

// Validate checks a stored identity against the current source. Exact stat
// matches require mtime and change time equality; a grown file (same inode,
// longer) may have new times, but the sampled anchor bytes of its stored prefix
// must be unchanged.
func Validate(meta diskindex.Meta, root *os.Root, rel string, info os.FileInfo, length int64) bool {
	if root == nil || info == nil || !info.Mode().IsRegular() || length < 0 || length > info.Size() {
		return false
	}
	if tag := meta.Tag(); len(tag) != 1 || tag[0] != 1 {
		return false
	}
	ino := diskindex.FileInode(info)
	if meta.Inode() != 0 && ino != 0 && meta.Inode() != ino {
		return false
	}
	if info.Size() < meta.Size() {
		return false
	}
	if info.Size() == meta.Size() {
		if !meta.ModTime().Equal(info.ModTime()) {
			return false
		}
		ct := diskindex.FileChangeTime(info)
		if !meta.ChangeTime().IsZero() && !ct.IsZero() && !meta.ChangeTime().Equal(ct) {
			return false
		}
	}
	stamp, ok := Stamp(root, rel, info, length)
	return ok && stamp.Sample() == meta.Sample()
}

// Export path literals. They mirror usagemeter/local's AgyTranscriptPath and
// AgyFullTranscriptPath; the leaf cannot import usagemeter/local because that
// package reaches internal/node packages through its usage sources.
const (
	TranscriptPath     = ".system_generated/logs/transcript.jsonl"
	FullTranscriptPath = ".system_generated/logs/transcript_full.jsonl"
	WakeReceipts       = ".persona-observed-wakes"

	SnapshotsKept        = 8
	SnapshotBudget       = 192 << 20
	AppendAnchor         = 4 << 10
	PartialLineLimit     = 64 << 10
	ExportSettle         = time.Second
	AppendVerifyInterval = 5 * time.Second
)

// ErrExportChanged reports that an export changed while it was being read.
var ErrExportChanged = errors.New("Antigravity export changed during read")

// Parsed is one decoded export and its incremental-read evidence. The underlying
// shape stays unexported (exported only through the alias) so the library adds
// no app-exported-record count; the node's white-box tests reach the evidence
// through the accessors below.
type Parsed = parsed

type parsed struct {
	file                          os.FileInfo
	length                        int // complete lines only
	digest                        hash.Hash
	digestSum                     [32]byte
	fold                          AgyFold
	head, tail                    [32]byte
	hasData                       bool
	verifiedAt                    time.Time
	unverifiedAppend              bool
	restored, grown, resumeAppend bool
}

// File is the export's stat evidence.
func (p *Parsed) File() os.FileInfo { return p.file }

// Length is the number of complete bytes/lines decoded.
func (p *Parsed) Length() int { return p.length }

// Fold is the decoded step fold.
func (p *Parsed) Fold() *AgyFold { return &p.fold }

// DigestSum is the running digest's current sum.
func (p *Parsed) DigestSum() [32]byte { return p.digestSum }

// HasData reports whether any non-whitespace record decoded.
func (p *Parsed) HasData() bool { return p.hasData }

// UnverifiedAppend reports an append not yet re-verified after settle.
func (p *Parsed) UnverifiedAppend() bool { return p.unverifiedAppend }

// VerifiedAt is when the export was last fully verified.
func (p *Parsed) VerifiedAt() time.Time { return p.verifiedAt }

// SetVerifiedAt moves the verification clock evidence (white-box tests).
func (p *Parsed) SetVerifiedAt(v time.Time) { p.verifiedAt = v }

// SameFile reports whether a and b are the same file identity (inode, size,
// mtime), without the change-time check.
func SameFile(a, b os.FileInfo) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return os.SameFile(a, b) && a.Size() == b.Size() && a.ModTime() == b.ModTime()
}

// SameExport includes change time where it is available, since an in-place write
// can keep both the size and an explicitly restored modification time.
func SameExport(a, b os.FileInfo) bool {
	return SameFile(a, b) && (a == nil || diskindex.FileChangeTime(a) == diskindex.FileChangeTime(b))
}

// ExportReusable reports whether info is old enough that rapid rewrites sharing
// a timestamp or a restored mtime cannot fool the settle check.
func ExportReusable(info os.FileInfo, now time.Time) bool {
	// Rapid rewrites can share a timestamp. Change time also keeps a file
	// unsettled when the writer explicitly restores an older mtime.
	return info == nil || (now.Sub(info.ModTime()) > ExportSettle && now.Sub(diskindex.FileChangeTime(info)) > ExportSettle)
}

// PaneFiles is the stat evidence for one pane's transcript and its sidecars.
type PaneFiles = paneFiles

type paneFiles struct {
	source                                             string
	primary, full, receipts, notices, steered, retries os.FileInfo
	unverifiedAppend                                   bool
	screen                                             int // the version of the screen errors read in
}

// NewPaneFiles builds the stat evidence set for one read.
func NewPaneFiles(source string, primary, full, receipts, notices, steered, retries os.FileInfo, screen int) *PaneFiles {
	return &paneFiles{source: source, primary: primary, full: full, receipts: receipts, notices: notices,
		steered: steered, retries: retries, screen: screen}
}

// SetFull replaces the full-export stat evidence (a failed optional read
// retries on the next poll).
func (f *PaneFiles) SetFull(v os.FileInfo) { f.full = v }

// SetReceipts replaces the wake-receipts stat evidence.
func (f *PaneFiles) SetReceipts(v os.FileInfo) { f.receipts = v }

// SetUnverifiedAppend records unresolved append evidence.
func (f *PaneFiles) SetUnverifiedAppend(v bool) { f.unverifiedAppend = v }

// Source is the compact/full export source path.
func (f *PaneFiles) Source() string { return f.source }

// Primary is the compact export stat.
func (f *PaneFiles) Primary() os.FileInfo { return f.primary }

// Full is the full export stat.
func (f *PaneFiles) Full() os.FileInfo { return f.full }

// UnverifiedAppend reports unresolved append evidence.
func (f *PaneFiles) UnverifiedAppend() bool { return f.unverifiedAppend }

// ScreenVersion is the screen-error projection version.
func (f *PaneFiles) ScreenVersion() int { return f.screen }

// SameSettledSidecars reports whether every sidecar is identical and settled.
func (f *PaneFiles) SameSettledSidecars(c *PaneFiles, now time.Time) bool {
	return SameExport(f.receipts, c.receipts) && ExportReusable(c.receipts, now) && SameExport(f.notices, c.notices) && ExportReusable(c.notices, now) &&
		SameExport(f.steered, c.steered) && ExportReusable(c.steered, now) && SameExport(f.retries, c.retries) && ExportReusable(c.retries, now)
}

// Reusable reports whether a settled current stat set matches f.
func (f *PaneFiles) Reusable(current *PaneFiles, now time.Time) bool {
	return f != nil && !f.unverifiedAppend && f.source == current.source && f.screen == current.screen &&
		SameExport(f.primary, current.primary) && ExportReusable(current.primary, now) && SameExport(f.full, current.full) && ExportReusable(current.full, now) && f.SameSettledSidecars(current, now)
}

// OwnSteps copies a fold's steps for the caller to keep and change: the fold
// stays the transcript parse for the next read to go on from, which can replace
// steps in place (a late arrival, a rewind, a running step that finished).
func OwnSteps(steps []AgyStep) []AgyStep {
	own := slices.Clone(steps)
	for i := range own {
		own[i].SetTruncatedFields(slices.Clone(own[i].TruncatedFields()))
	}
	return own
}

// ReadExport reads one export incrementally from last. It returns the parsed
// evidence, whether the prefix changed and whether the file proved unchanged.
func ReadExport(root *os.Root, source string, info os.FileInfo, conversation string, last *Parsed, old AgyRevision, now time.Time, allowAppend bool) (*Parsed, bool, bool, error) {
	if last != nil && !last.grown && !last.unverifiedAppend && SameExport(info, last.file) &&
		(last.restored || ExportReusable(info, now)) {
		return last, false, true, nil
	}
	f, err := root.Open(source)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, false, ErrExportChanged
	}
	if err != nil {
		return nil, false, false, err
	}
	defer f.Close()
	before, err := f.Stat()
	if err != nil || !before.Mode().IsRegular() || !SameExport(info, before) {
		return nil, false, false, ErrExportChanged
	}

	parsed := &parsed{file: info, fold: *NewAgyFold().SetConversation(conversation), digest: sha256.New(), verifiedAt: now}
	var raw []byte
	if allowAppend && last.appendable(info, now) {
		// An append has a growing inode and an unchanged bounded prefix
		// witness. Recheck all bytes after the writer settles and periodically
		// during continuous writes, which also catches edits between witnesses.
		raw = parsed.readAppend(f, info.Size(), last)
	}
	if raw == nil {
		raw, err = agytext.ReadAt(f, 0, info.Size())
		if errors.Is(err, io.EOF) {
			return nil, false, false, ErrExportChanged
		}
		if err != nil {
			return nil, false, false, err
		}
	}
	after, err := f.Stat()
	if err != nil || !SameExport(info, after) {
		return nil, false, false, ErrExportChanged
	}
	stat := root.Stat
	if source == FullTranscriptPath {
		stat = root.Lstat
	}
	current, err := stat(source)
	if err != nil || !SameExport(info, current) {
		return nil, false, false, ErrExportChanged
	}

	raw = raw[:bytes.LastIndexByte(raw, '\n')+1]
	prefixChanged := false
	unchanged := false
	if parsed.length == 0 {
		fullRaw := raw
		parsed.head = sha256.Sum256(fullRaw[:min(len(fullRaw), AppendAnchor)])
		parsed.tail = sha256.Sum256(fullRaw[max(0, len(fullRaw)-AppendAnchor):])
		// A full read can still prove the old fold is valid. In particular,
		// polling a recent unchanged file should not decode its records again.
		var lastHash []byte
		if last != nil && last.length <= len(fullRaw) && os.SameFile(info, last.file) {
			parsed.digest.Write(fullRaw[:last.length])
			lastHash = parsed.digest.Sum(nil)
			if bytes.Equal(lastHash, last.digestSum[:]) {
				parsed.length, parsed.fold, parsed.hasData = last.length, last.fold, last.hasData
				raw = fullRaw[last.length:]
				if len(raw) == 0 {
					unchanged = true
				} else {
					parsed.fold.SetSteps(slices.Clone(last.fold.Steps()))
				}
			} else {
				parsed.digest.Reset()
			}
		}
		if old.Length() > len(fullRaw) {
			prefixChanged = true
		} else if old.Length() > 0 {
			oldHash := old.Hash()
			if lastHash != nil && old.Length() == last.length {
				prefixChanged = !bytes.Equal(lastHash, oldHash[:])
			} else {
				prefixChanged = sha256.Sum256(fullRaw[:old.Length()]) != oldHash
			}
		}
	}
	if len(raw) > 0 {
		parsed.fold.Add(raw)
		parsed.digest.Write(raw)
		parsed.hasData = parsed.hasData || len(bytes.TrimSpace(raw)) > 0
		parsed.length += len(raw)
	}
	parsed.digest.Sum(parsed.digestSum[:0])
	return parsed, prefixChanged, unchanged, nil
}

func (p *parsed) appendable(info os.FileInfo, now time.Time) bool {
	if p != nil && p.resumeAppend && os.SameFile(info, p.file) && info.Size() > int64(p.length) &&
		now.Sub(p.verifiedAt) < AppendVerifyInterval {
		return info.Size()-int64(p.length) <= PartialLineLimit
	}
	age := now.Sub(info.ModTime())
	return p != nil && p.length > 0 && os.SameFile(info, p.file) && info.Size() > p.file.Size() &&
		!info.ModTime().Before(p.file.ModTime()) && age >= 0 && age <= ExportSettle &&
		now.Sub(p.verifiedAt) < AppendVerifyInterval && p.file.Size()-int64(p.length) <= PartialLineLimit
}

// readAppend returns the bytes after the last complete record. Read the tail
// witness and the suffix together so completing a partial record needs no buffer.
func (p *parsed) readAppend(f *os.File, size int64, last *parsed) []byte {
	digest, ok := last.digest.(hash.Cloner)
	if !ok {
		return nil
	}
	next, err := digest.Clone()
	if err != nil {
		return nil
	}
	anchor := min(last.length, AppendAnchor)
	head, err := agytext.ReadAt(f, 0, int64(anchor))
	if err != nil || sha256.Sum256(head) != last.head {
		return nil
	}
	raw, err := agytext.ReadAt(f, int64(last.length-anchor), size)
	if err != nil || sha256.Sum256(raw[:anchor]) != last.tail {
		return nil
	}
	p.length, p.digest, p.fold, p.hasData, p.head = last.length, next, last.fold, last.hasData, last.head
	p.fold.SetSteps(slices.Clone(last.fold.Steps()))
	p.verifiedAt = last.verifiedAt
	p.unverifiedAppend = true
	lastLine := bytes.LastIndexByte(raw[anchor:], '\n') + 1 + anchor
	p.tail = sha256.Sum256(raw[max(0, lastLine-AppendAnchor):lastLine])
	if last.length < AppendAnchor {
		p.head = sha256.Sum256(raw[:min(lastLine, AppendAnchor)])
	}
	return raw[anchor:]
}

// WithPromptNotices attaches prompt notices matched from the notices sidecar.
func WithPromptNotices(root *os.Root, steps []AgyStep) []AgyStep {
	receipts := promptnotice.Read(root)
	if len(receipts) == 0 {
		return steps
	}
	index := promptnotice.NewIndex(receipts)
	inputs := 0
	var out []AgyStep
	for i := range steps {
		step := &steps[i]
		if step.Type() != "USER_INPUT" || step.Source() != "" && step.Source() != "USER_EXPLICIT" {
			continue
		}
		inputs++
		notice := index.Match(inputs, step.CreatedAt(), promptnotice.ComparableText(cleanUserText(step.Content())))
		if notice == nil {
			continue
		}
		if out == nil {
			out = slices.Clone(steps)
		}
		out[i].SetPromptNotice(notice)
	}
	if out != nil {
		return out
	}
	return steps
}

// WithScreenErrors merges screen-only errors at their transcript indexes; a
// transcript step at the same index wins.
func WithScreenErrors(steps, errs []AgyStep) []AgyStep {
	for _, e := range errs {
		at, found := slices.BinarySearchFunc(steps, e.Seq(), func(s AgyStep, seq int) int { return s.Seq() - seq })
		if !found {
			steps = slices.Insert(steps, at, e)
		}
	}
	return steps
}

// PrepareInputs is the input-marker composition kept for the read path.
func PrepareInputMarkers(steps []AgyStep, steered *agyinput.Steered, retrySets ...*agyinput.Retries) []AgyStep {
	return PrepareInputs(steps, steered, retrySets...)
}

// CheckpointStore is the durable checkpoint cache boundary the node supplies
// (its node/transcriptindex singleton). The leaf never imports internal/node.
type CheckpointStore interface {
	Load(key string) ([]byte, diskindex.Meta, bool)
	Save(key string, meta diskindex.Meta, payload []byte) error
	Delete(key string)
}

const ckptVersion = 1

type ckpt struct {
	Version  int         `json:"version"`
	Source   string      `json:"source"`
	Primary  *ckptParsed `json:"primary,omitempty"`
	Full     *ckptParsed `json:"full,omitempty"`
	FullMeta *ckptMeta   `json:"full_meta,omitempty"`
	Rev      *ckptRev    `json:"rev,omitempty"`
}

type ckptParsed struct {
	Length  int        `json:"length"`
	Digest  []byte     `json:"digest,omitempty"`
	Sum     [32]byte   `json:"sum"`
	Steps   []AgyStep  `json:"steps"`
	Meta    []ckptStep `json:"meta"`
	Branch  string     `json:"branch,omitempty"`
	Native  string     `json:"native,omitempty"`
	Head    [32]byte   `json:"head"`
	Tail    [32]byte   `json:"tail"`
	HasData bool       `json:"has_data,omitempty"`
}

type ckptStep struct {
	Seq        int
	Key        string
	Branch     string
	Rendered   [32]byte
	Background string
}

type ckptRev struct {
	Length  int        `json:"length"`
	Hash    [32]byte   `json:"hash"`
	Branch  string     `json:"branch,omitempty"`
	Native  string     `json:"native,omitempty"`
	Rewrite string     `json:"rewrite,omitempty"`
	Steps   []ckptMemo `json:"steps,omitempty"`
}

type ckptMemo struct {
	Seq      int
	Key      string
	Rendered [32]byte
	Running  bool
}

type ckptMeta struct {
	Ino    uint64
	Size   int64
	Mtime  int64
	Ctime  int64
	Sample uint32
}

func ckptTime(ns int64) time.Time {
	if ns == 0 {
		return time.Time{}
	}
	return time.Unix(0, ns).UTC()
}

func ckptUnix(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixNano()
}

func encodeParsed(p *parsed) *ckptParsed {
	cp := &ckptParsed{Length: p.length, Sum: p.digestSum, Steps: p.fold.Steps(),
		Branch: p.fold.Branch(), Native: p.fold.Native(), Head: p.head, Tail: p.tail, HasData: p.hasData}
	if m, ok := p.digest.(encoding.BinaryMarshaler); ok {
		cp.Digest, _ = m.MarshalBinary()
	}
	cp.Meta = make([]ckptStep, len(p.fold.Steps()))
	for i, s := range p.fold.Steps() {
		cp.Meta[i] = ckptStep{Seq: s.Seq(), Key: s.Key(), Branch: s.Branch(), Rendered: s.Rendered(), Background: s.BackgroundStart()}
	}
	return cp
}

func encodeRev(rev AgyRevision) *ckptRev {
	cp := &ckptRev{Length: rev.Length(), Hash: rev.Hash(), Branch: rev.Branch(), Native: rev.Native(),
		Rewrite: rev.Rewrite(), Steps: make([]ckptMemo, len(rev.Steps()))}
	for i, s := range rev.Steps() {
		cp.Steps[i] = ckptMemo{Seq: s.Seq(), Key: s.Key(), Rendered: s.Rendered(), Running: s.Running()}
	}
	return cp
}

func decodeParsed(cp *ckptParsed, conversation string, info os.FileInfo, now time.Time) *parsed {
	if cp == nil || len(cp.Steps) != len(cp.Meta) {
		return nil
	}
	h := sha256.New()
	u, ok := h.(encoding.BinaryUnmarshaler)
	if len(cp.Digest) == 0 || !ok || u.UnmarshalBinary(cp.Digest) != nil {
		return nil
	}
	steps := cp.Steps
	for i := range steps {
		m := cp.Meta[i]
		steps[i].SetSeq(m.Seq)
		steps[i].SetKey(m.Key)
		steps[i].SetBranch(m.Branch)
		steps[i].SetRendered(m.Rendered)
		steps[i].SetBackgroundStart(m.Background)
	}
	return &parsed{file: info, length: cp.Length, digest: h, digestSum: cp.Sum,
		fold: *NewAgyFold().SetConversation(conversation).SetSteps(steps).SetBranch(cp.Branch).SetNative(cp.Native),
		head: cp.Head, tail: cp.Tail, hasData: cp.HasData, verifiedAt: now}
}

// LoadCheckpoint restores the primary/full parsed evidence and revision from
// the node-owned checkpoint store.
func LoadCheckpoint(store CheckpointStore, root *os.Root, key, source, conversation string, info, fullFile os.FileInfo, now time.Time) (*Parsed, *Parsed, *AgyRevision) {
	if store == nil {
		return nil, nil, nil
	}
	data, meta, ok := store.Load(key)
	if !ok {
		return nil, nil, nil
	}
	reject := func() (*Parsed, *Parsed, *AgyRevision) {
		store.Delete(key)
		return nil, nil, nil
	}
	var cp ckpt
	if json.Unmarshal(data, &cp) != nil || cp.Version != ckptVersion || cp.Source != source || cp.Primary == nil {
		return reject()
	}
	if !Validate(meta, root, source, info, int64(cp.Primary.Length)) {
		return reject()
	}
	primary := decodeParsed(cp.Primary, conversation, info, now)
	if primary == nil {
		return reject()
	}
	primary.restored = true
	if info.Size() != meta.Size() {
		primary.grown, primary.resumeAppend = true, true
	}
	var full *parsed
	if cp.Full != nil && cp.FullMeta != nil && fullFile != nil {
		fm := cp.FullMeta
		fmeta := diskindex.NewMeta(fm.Ino, fm.Size, ckptTime(fm.Mtime), ckptTime(fm.Ctime), fm.Sample, []byte{1})
		if Validate(fmeta, root, FullTranscriptPath, fullFile, int64(cp.Full.Length)) {
			if full = decodeParsed(cp.Full, conversation, fullFile, now); full != nil {
				full.restored = true
				if fullFile.Size() != fmeta.Size() {
					full.grown, full.resumeAppend = true, true
				}
			}
		}
	}
	var rev *AgyRevision
	if cp.Rev != nil {
		r := NewAgyRevision().SetLength(cp.Rev.Length).SetHash(cp.Rev.Hash).SetBranch(cp.Rev.Branch).SetNative(cp.Rev.Native).SetRewrite(cp.Rev.Rewrite).SetSteps(make([]AgyStepMemo, len(cp.Rev.Steps)))
		for i, s := range cp.Rev.Steps {
			r.Steps()[i] = *NewAgyStepMemo().SetSeq(s.Seq).SetKey(s.Key).SetRendered(s.Rendered).SetRunning(s.Running)
		}
		if full != nil {
			r.SetFull(fullFile)
		}
		rev = r
	}
	return primary, full, rev
}

// SaveCheckpoint persists the parsed evidence and revision through the store.
func SaveCheckpoint(store CheckpointStore, root *os.Root, key, source, conversation string, info os.FileInfo, primary *Parsed, fullFile os.FileInfo, full *Parsed, rev AgyRevision) {
	if root == nil || primary == nil || store == nil {
		return
	}
	meta, ok := Stamp(root, source, info, int64(primary.length))
	if !ok {
		return
	}
	cp := ckpt{Version: ckptVersion, Source: source, Primary: encodeParsed(primary), Rev: encodeRev(rev)}
	if full != nil {
		if fullFile == nil {
			fullFile = full.file
		}
		if fm, ok := Stamp(root, FullTranscriptPath, fullFile, int64(full.length)); ok {
			cp.Full = encodeParsed(full)
			cp.FullMeta = &ckptMeta{Ino: fm.Inode(), Size: fm.Size(), Mtime: ckptUnix(fm.ModTime()),
				Ctime: ckptUnix(fm.ChangeTime()), Sample: fm.Sample()}
		}
	}
	data, err := json.Marshal(cp)
	if err != nil {
		return
	}
	_ = store.Save(key, meta, data)
}
