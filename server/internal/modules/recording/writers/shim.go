package writers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/kbdoc"
	"github.com/nwverse/persona/server/extensions/recording/kbport"
	"github.com/nwverse/persona/server/extensions/recording/livealgo"
	"github.com/nwverse/persona/server/extensions/recording/materialalgo"
	"github.com/nwverse/persona/server/extensions/recording/recapalgo"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/recordingwire"
	"github.com/nwverse/persona/server/internal/textfmt"
	"golang.org/x/text/unicode/norm"
)

// The writers were written as methods of the knowledge base's Engine and Store. Here those two are this package's
// own engine and store: they hold the storage port (recordingwire.Core) and give the writers every member they used
// under the name it had, each a call of the port (a few small readers of the knowledge base that are plain
// arithmetic on what the port gave are here under their names too, each saying where its original is). So the writers' bodies are the ones that were in
// internal/kb, and this file is the whole of the adaptation: what a name means here is read below, not in the body.

// engine is the knowledge base's engine as the writers see it: the port behind Store, the models and the evening
// clock as the port has them when it is made (Writers.engine makes one a call), and the module's callbacks.
type engine struct {
	Store *store
	// ModelFor is the engine's model for a purpose (recordingwire.Writer.Model), nil when the engine has no model at
	// all; Model is always nil here (the writers ask "is there any model" of the two together).
	Model    Model
	ModelFor func(string) Model
	// MinutesWritten is told when a recording's minutes for its current revision are written; MinutesFailed when
	// minutes reach MinutesFailed; DayRecapWritten once a day of the recap the day's push goes with (took: the push
	// ids it took; an error leaves the push due).
	MinutesWritten  func(ctx context.Context, r Recording, m Minutes)
	MinutesFailed   func(ctx context.Context, r Recording)
	DayRecapWritten func(ctx context.Context, r Recording, d DayRecap) (took []string, err error)
	// DayRecapClock is the evening routine's time of day (recordingwire.Writer.DayRecapClock).
	DayRecapClock func() (hour, minute int)
	// LiveChanged is told of a recording whose live log or stored upload changed, for the attending feeder (the
	// module's, OnLive); TranscriptionReady whether the hub can transcribe a meeting now and EarlierMeetingsInAnswers
	// the owner's setting, as the port has them (recordingwire.Reader).
	LiveChanged              func(id string)
	SpeakersChanged          func(id string)
	TranscriptionReady       func() bool
	EarlierMeetingsInAnswers bool

	// jobLeft is what a job has left of its time (tests); nil: ctx's deadline.
	jobLeft func(ctx context.Context) time.Duration
	// minutesCall and minutesPart are the runes of transcript one minutes call and one part read (tests); 0:
	// minutesOneCall and minutesChunk.
	minutesCall, minutesPart int
}

// store is the knowledge base's store as the writers see it: the port, the store's locks under their names, and the
// audio writers' state, which is this module's and one per store.
type store struct {
	core recordingwire.Core
	// kb is the domain-neutral coarse document store (core.KBDoc()) the structured
	// minutes, recap and book reads go through. It is the same eight-method port
	// the standalone recording extension uses.
	kb       kbport.Store
	readOnly bool
	// recMu guards a recording's read-compare-write, meetMu meeting.json's read-modify-write, recFilesMu its files
	// and the commit recovery, metaMu every entry's meta.json: the store's own locks (recordingwire.Writer.Locks),
	// acquired in this order. The live log's lock (liveMu) and then a recording's audio mutex (audioRec.mu), both this
	// module's (storeState), come after meetMu and before recFilesMu.
	recMu, meetMu, metaMu sync.Locker
	recFilesMu            filesLock
	*storeState
}

// filesLock is the store's recording files lock: held for writing as a sync.Locker, for reading through RLock (an
// audio append). Both are plain calls of the store's sync.RWMutex.
type filesLock struct {
	sync.Locker
	read sync.Locker
}

func (l filesLock) RLock()   { l.read.Lock() }
func (l filesLock) RUnlock() { l.read.Unlock() }

// storeState is what the writers of every engine over one store share while this process runs: the live log's lock
// and the audio writers' state. liveMu guards a live log's read-modify-write (live.go); it comes after meetMu and
// before a recording's audio mutex and recFilesMu, as it did while it was the store's own field. Nothing of the
// knowledge base takes it: its retention removes live.json under recFilesMu alone.
type storeState struct {
	liveMu sync.Mutex
	audioState
}

// audioState is what the audio writers know of a store's recordings while this process runs (recording_audio.go):
// audioMapMu guards audioRecs, a leaf lock; each recording's own mutex comes after the store's meeting lock and
// before its files lock. It is one per store: the writers of every engine over a store share it (Writers.audio), so
// that a delete, the trim and retention reach the state an open socket writes through.
type audioState struct {
	audioMapMu sync.Mutex
	audioRecs  map[string]*audioRec
}

func newStore(core recordingwire.Core, state *storeState) *store {
	l := core.Locks()
	return &store{core: core, kb: core.KBDoc(), readOnly: core.ReadOnly(), recMu: l.Recordings, meetMu: l.Meeting, metaMu: l.Meta,
		recFilesMu: filesLock{Locker: l.Files, read: l.FilesRead}, storeState: state}
}

// The types the writers name, under the names they had.
type (
	Model                      = recordingwire.Model
	Tagging                    = kbwire.Tagging
	RecordingSegment           = kbwire.RecordingSegment
	Recording                  = recordingwire.Recording
	RecapTarget                = recordingwire.RecapTarget
	RecapSpan                  = recordingwire.RecapSpan
	RecapTodo                  = recordingwire.RecapTodo
	DayRecap                   = recordingwire.DayRecap
	DayRecapEntry              = recordingwire.DayRecapEntry
	Minutes                    = recordingwire.Minutes
	MinutesFailReason          = recordingwire.MinutesFailReason
	MinutesItem                = recordingwire.MinutesItem
	MinutesPoint               = recordingwire.MinutesPoint
	MinutesAction              = recordingwire.MinutesAction
	Meeting                    = recordingwire.Meeting
	MeetingTranscription       = recordingwire.MeetingTranscription
	MeetingRoom                = recordingwire.MeetingRoom
	Timeline                   = recordingwire.Timeline
	HubTranscript              = recordingwire.HubTranscript
	Photo                      = recordingwire.Photo
	PhotoRef                   = recordingwire.PhotoRef
	PhotoText                  = recordingwire.PhotoText
	PhotoUpload                = recordingwire.PhotoUpload
	Artifact                   = recordingwire.Artifact
	ArtifactID                 = recordingwire.ArtifactID
	ArtifactText               = recordingwire.ArtifactText
	ArtifactUpsert             = recordingwire.ArtifactUpsert
	MinutesReference           = recordingwire.MinutesReference
	artifactBook               = recordingwire.ArtifactBook
	storedArtifact             = recordingwire.StoredArtifact
	MinutesOverview            = recordingwire.MinutesOverview
	MinutesConclusion          = recordingwire.MinutesConclusion
	MinutesGroup               = recordingwire.MinutesGroup
	MinutesTopic               = recordingwire.MinutesTopic
	MinutesBullet              = recordingwire.MinutesBullet
	DebateStatus               = recordingwire.DebateStatus
	MinutesDebate              = recordingwire.MinutesDebate
	MinutesDebatePosition      = recordingwire.MinutesDebatePosition
	MinutesDebateAlso          = recordingwire.MinutesDebateAlso
	MinutesDebateOutcome       = recordingwire.MinutesDebateOutcome
	SpeakerID                  = recordingwire.SpeakerID
	SpeakerRunID               = recordingwire.SpeakerRunID
	SpeakerClusterID           = recordingwire.SpeakerClusterID
	SpeakerRoleHint            = recordingwire.SpeakerRoleHint
	TranscriptTiming           = recordingwire.TranscriptTiming
	SpeakerSpan                = recordingwire.SpeakerSpan
	SpeakerTurn                = recordingwire.SpeakerTurn
	RawSpeakerTurn             = recordingwire.RawSpeakerTurn
	SpeakerStat                = recordingwire.SpeakerStat
	SpeakerPerson              = recordingwire.SpeakerPerson
	SpeakerEdits               = recordingwire.SpeakerEdits
	MeetingSpeakers            = recordingwire.MeetingSpeakers
	SpeakerSignal              = recordingwire.SpeakerSignal
	SpeakerTurnsFile           = recordingwire.SpeakerTurnsFile
	SpeakerEditOp              = recordingwire.SpeakerEditOp
	SpeakerEditRequest         = recordingwire.SpeakerEditRequest
	SpeakerEditResponse        = recordingwire.SpeakerEditResponse
	SpeakerTurnsImportRequest  = recordingwire.SpeakerTurnsImportRequest
	SpeakerTurnsImportResponse = recordingwire.SpeakerTurnsImportResponse
	DetailSpeakers             = recordingwire.DetailSpeakers
	photoBook                  = recordingwire.PhotoBook
	storedPhoto                = recordingwire.StoredPhoto
)

// calendarEntry is a calendar entry as the writers read it (recordingwire.CalendarItem, its kind and id as the text
// the stored meeting reference keeps); the writers call it Item.
type calendarEntry struct {
	Kind, ID, Title string
	At              time.Time
	Folded          bool // another join entry of a meeting a recording's row stands for (recordingwire.CalendarItem)
}

type Item = calendarEntry

// The constants and errors the writers name.
const (
	KindRecording = recordingwire.KindRecording
	KindMeeting   = recordingwire.KindMeeting
	KindEvent     = recordingwire.KindEvent

	RecordingDay         = recordingwire.RecordingDay
	RecordingMeeting     = recordingwire.RecordingMeeting
	MinutesPending       = recordingwire.MinutesPending
	MinutesReady         = recordingwire.MinutesReady
	MinutesFailed        = recordingwire.MinutesFailed
	MinutesFailTruncated = recordingwire.MinutesFailTruncated
	MinutesFailTimeout   = recordingwire.MinutesFailTimeout
	MinutesFailRefused   = recordingwire.MinutesFailRefused
	MinutesFailUnusable  = recordingwire.MinutesFailUnusable
	DebateOpen           = recordingwire.DebateOpen
	DebateSettled        = recordingwire.DebateSettled
	PartPhotos           = recordingwire.PartPhotos
	PartArtifacts        = recordingwire.PartArtifacts
	PartLines            = recordingwire.PartLines
	PartAsks             = recordingwire.PartAsks
	PartTopics           = recordingwire.PartTopics
	PartHighlights       = recordingwire.PartHighlights
	PartSpeakers         = recordingwire.PartSpeakers
	RecordingNote        = recordingwire.RecordingNote
	RoomNone             = recordingwire.RoomNone

	SpeakerStateWaiting = recordingwire.SpeakerStateWaiting
	SpeakerStateReady   = recordingwire.SpeakerStateReady
	SpeakerStateFailed  = recordingwire.SpeakerStateFailed
	SpeakerStateCleared = recordingwire.SpeakerStateCleared
	SpeakerFailTimeout  = recordingwire.SpeakerFailTimeout
	SpeakerQualityOk    = recordingwire.SpeakerQualityOk
	SpeakerQualityLow   = recordingwire.SpeakerQualityLow
	SpeakerSourceHub    = recordingwire.SpeakerSourceHub
	TimingExact         = recordingwire.TimingExact
	TimingSpread        = recordingwire.TimingSpread
	SpeakerOpName       = recordingwire.SpeakerOpName
	SpeakerOpClear      = recordingwire.SpeakerOpClear
	MaxSpeakerTurns     = recordingwire.MaxSpeakerTurns

	RecapDueEvening  = recordingwire.RecapDueEvening
	RecapDueComplete = recordingwire.RecapDueComplete
	RecapDueCutoff   = recordingwire.RecapDueCutoff
	RecapDueAsked    = recordingwire.RecapDueAsked
	RecapDueRepair   = recordingwire.RecapDueRepair
	FinalComplete    = recordingwire.FinalComplete
	FinalCutoff      = recordingwire.FinalCutoff
	RecapMeeting     = recordingwire.RecapMeeting
	RecapOutside     = recordingwire.RecapOutside

	recapFile      = recordingwire.RecapFile
	recapMarkdown  = recordingwire.RecapMarkdown
	recapNotesFile = recordingwire.RecapNotesFile

	photosDir        = string(recordingwire.DirAttachments)
	audioDir         = recordingwire.DirAudio
	hubSegmentsFile  = string(recordingwire.FileHubSegments)
	speakerTurnsFile = string(recordingwire.FileSpeakerTurns)
	meetingFile      = string(recordingwire.FileMeeting)
	liveFile         = string(recordingwire.FileLive)
	// The two books the Core's PutPhotoBook/PutArtifactBook write. A read that
	// must sit inside the files write lock reads them directly (the port's
	// ReadBook takes the same RWMutex's read side and cannot be nested), the
	// same way readMeeting reads meeting.json under its lock.
	photosBookName    = "photos.json"
	artifactsBookName = "artifacts.json"

	MaxPhotos             = recordingwire.MaxPhotos
	MaxPhotoText          = recordingwire.MaxPhotoText
	MaxPhotoCaption       = recordingwire.MaxPhotoCaption
	MaxPhotoNote          = recordingwire.MaxPhotoNote
	PhotoJPEG             = recordingwire.PhotoJPEG
	PhotoPNG              = recordingwire.PhotoPNG
	MaxArtifacts          = recordingwire.MaxArtifacts
	MaxArtifactTitle      = recordingwire.MaxArtifactTitle
	MaxArtifactSharer     = recordingwire.MaxArtifactSharer
	MaxArtifactURL        = recordingwire.MaxArtifactURL
	MaxArtifactContent    = recordingwire.MaxArtifactContent
	MaxArtifactCaption    = recordingwire.MaxArtifactCaption
	MaxArtifactNote       = recordingwire.MaxArtifactNote
	MaxArtifactReason     = recordingwire.MaxArtifactReason
	MaxArtifactImageBytes = recordingwire.MaxArtifactImageBytes
	MaxArtifactImageSide  = recordingwire.MaxArtifactImageSide

	TranscriptionHub         = recordingwire.TranscriptionHub
	TranscriptionDevice      = recordingwire.TranscriptionDevice
	TranscriptionUnavailable = recordingwire.TranscriptionUnavailable
	TranscriptionNotMeeting  = recordingwire.TranscriptionNotMeeting
	SourceDevice             = recordingwire.SourceDevice
	HubPassLive              = recordingwire.HubPassLive
	HubPassFinal             = recordingwire.HubPassFinal
	SourceHub                = recordingwire.SourceHub
	AudioRate                = recordingwire.AudioRate
	MaxAudioSeconds          = recordingwire.MaxAudioSeconds

	// PurposeMeetingMinutes is the model purpose every call of a minutes job asks for (#7980): the whole transcript, or
	// each part's notes and their merge, with the summary card in the same answers.
	PurposeMeetingMinutes = recordingwire.PurposeMeetingMinutes
)

var (
	ErrNotFound           = kbwire.ErrNotFound
	ErrReadOnly           = kbwire.ErrReadOnly
	ErrTranscriptExpired  = recordingwire.ErrTranscriptExpired
	ErrTranscriptionFinal = recordingwire.ErrTranscriptionFinal
	ErrHubTranscribes     = recordingwire.ErrHubTranscribes
	ErrRecordingDeleted   = recordingwire.ErrRecordingDeleted
	ErrBadRecording       = recordingwire.ErrBadRecording
	ErrNotHub             = recordingwire.ErrNotHub
	ErrAudioFull          = recordingwire.ErrAudioFull
	ErrBadAudio           = recordingwire.ErrBadAudio
	ErrPhotoNotFound      = recordingwire.ErrPhotoNotFound
	ErrPhotoDeleted       = recordingwire.ErrPhotoDeleted
	ErrPhotosFull         = recordingwire.ErrPhotosFull
	ErrOpIDReused         = recordingwire.ErrOpIDReused
	ErrBadPhoto           = recordingwire.ErrBadPhoto
	ErrArtifactNotFound   = recordingwire.ErrArtifactNotFound
	ErrArtifactsFull      = recordingwire.ErrArtifactsFull
	ErrBadArtifact        = recordingwire.ErrBadArtifact
	ErrSpeakersStale      = recordingwire.ErrSpeakersStale
	ErrSpeakersCleared    = recordingwire.ErrSpeakersCleared
	ErrBadSpeakers        = recordingwire.ErrBadSpeakers
	ErrSpeakersTooLarge   = recordingwire.ErrSpeakersTooLarge
)

// The rules of a recording's stored state, which the knowledge base applies too (recordingwire/rules.go).
var (
	MinutesTaskKey      = recordingwire.MinutesTaskKey
	RecordingID         = recordingwire.RecordingID
	dayLocation         = recordingwire.DayLocation
	clockAt             = recordingwire.ClockAt
	coverageTo          = recordingwire.CoverageTo
	dayStart            = recordingwire.DayStart
	isMeeting           = recordingwire.GetsMinutes
	minutesPhotos       = recordingwire.MinutesPhotos
	minutesArtifacts    = recordingwire.MinutesArtifacts
	minutesSpan         = recordingwire.MinutesSpan
	photoLine           = recordingwire.PhotoLine
	artifactLine        = recordingwire.ArtifactLine
	planMinutes         = recordingwire.PlanMinutes
	planRecap           = recordingwire.PlanRecap
	recapFailed         = recordingwire.RecapFailed
	recordingEnd        = recordingwire.RecordingEnd
	transcriptionDone   = recordingwire.TranscriptionDone
	transcriptionHolds  = recordingwire.TranscriptionHolds
	speakersHolds       = recordingwire.SpeakersHolds
	hubTranscription    = recordingwire.HubTranscription
	settleTranscription = recordingwire.SettleTranscription
	meetingSame         = recordingwire.MeetingSame
	meetingParts        = recordingwire.MeetingParts
	bumpRevs            = recordingwire.BumpRevs
	MeetingLines        = recordingwire.MeetingLines
	recordChars         = recordingwire.RecordChars
	GapsIn              = recordingwire.GapsIn
	sameSpans           = recordingwire.SameSpans
	sampleAt            = recordingwire.SampleAt
	taggingFieldLocked  = kbwire.TaggingFieldLocked
	clip                = textfmt.Clip
)

// Small helpers the knowledge base has under the same names (store.go, edit.go, language.go, hub_segments_read.go).

func calendarTitle(r *Recording) string     { return r.CalendarTitle() }
func hubMode(m *recordingwire.Meeting) bool { return m != nil && m.Transcription.Hub() }
func storedLang(lang string) i18n.Lang      { return i18n.Lang(lang).Or(i18n.ZhHans) }
func finite(f float64) bool                 { return !math.IsNaN(f) && !math.IsInf(f, 0) }
func fold(s string) string                  { return norm.NFC.String(strings.ToLower(s)) }
func seconds(sec float64) time.Duration     { return time.Duration(sec * float64(time.Second)) }
func oneLine(s string) string               { return clip(strings.Join(strings.Fields(s), " "), 200) }
func clipRunes(s string, n int) string      { return clip(strings.Join(strings.Fields(s), " "), n) }
func removeStrings(list, remove []string) []string {
	return slices.DeleteFunc(slices.Clone(list), func(v string) bool { return slices.Contains(remove, v) })
}

func addUnique(list []string, v ...string) []string {
	for _, x := range v {
		if x != "" && !slices.Contains(list, x) {
			list = append(list, x)
		}
	}
	return list
}

// readJSON reads the JSON file p into out; false when there is no such file.
func readJSON(p string, out any) (bool, error) {
	raw, err := os.ReadFile(p)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, json.Unmarshal(raw, out)
}

func badRecording(f string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrBadRecording, fmt.Sprintf(f, a...))
}

// nonNilSegments is segs, empty rather than nil (the knowledge base's, recordings_read.go).
func nonNilSegments(segs []RecordingSegment) []RecordingSegment {
	if segs == nil {
		return []RecordingSegment{}
	}
	return segs
}

// syncRecordingDir makes a directory's entries durable, best effort, as the knowledge base's commit does
// (internal/kb/recording_commit_keep.go): the audio writers call it once a chunk file was made.
func syncRecordingDir(dir string) {
	if f, err := os.Open(dir); err == nil {
		_ = f.Sync()
		_ = f.Close()
	}
}

// The store's members the writers call, each the port's. The writers name ids, files, kinds and changes as text,
// as they did; here each becomes the port's type, and a text that is none of the port's values is a defect of this
// package (known panics on it: the names are literals of the writers' code).

func known[T interface{ Known() bool }](v T) T {
	if !v.Known() {
		panic(fmt.Sprintf("recording writers: %T %v is not one the storage port takes", v, v))
	}
	return v
}

func textFiles(files recordingwire.Files) map[string][]byte {
	if files == nil {
		return nil
	}
	out := make(map[string][]byte, len(files))
	for f, data := range files {
		out[string(f)] = data
	}
	return out
}

func (s *store) ReadOnly() bool       { return s.core.ReadOnly() }
func (s *store) Zone() *time.Location { return s.core.Zone() }
func (s *store) RecordingZone(r *Recording) *time.Location {
	return recordingwire.RecordingZone(r, s.core.Zone())
}
func (s *store) Recording(id string) (*Recording, bool) {
	return s.core.Recording(recordingwire.ID(id))
}
func (s *store) Recordings() []*Recording { return s.core.Recordings() }
func (s *store) Items(kind string) []*Item {
	items := s.core.CalendarItems(known(recordingwire.CalendarKind(kind)))
	out := make([]*Item, len(items))
	for i, it := range items {
		out[i] = &Item{Kind: string(it.Kind), ID: string(it.ID), Title: it.Title, At: it.At, Folded: it.Folded}
	}
	return out
}
func (s *store) ReadMinutes(id string) (*Minutes, error) {
	return ReadMinutesDoc(s.kb, recordingwire.ID(id))
}
func (s *store) readRecap(id string) (*DayRecap, error) {
	return ReadRecapDoc(s.kb, recordingwire.ID(id))
}
func (s *store) readPhotos(id string) (photoBook, error) {
	return readPhotosDoc(s.kb, recordingwire.ID(id))
}
func (s *store) readArtifacts(id string) (artifactBook, error) {
	return readArtifactsDoc(s.kb, recordingwire.ID(id))
}

// ReadMinutesDoc reads one recording's minutes.json through the domain-neutral
// KB document port's selective single-part read. It preserves the historical
// Store.ReadMinutes contract: kbwire.ErrNotFound when the domain or the document
// is absent or the id is not a usable segment, and the raw JSON decode error
// for corrupt bytes. The recording package's request readers share this one
// decoder.
func ReadMinutesDoc(kb kbport.Store, id recordingwire.ID) (*Minutes, error) {
	part, err := kb.ReadPart(context.Background(), kbdoc.DomainID(id), kbdoc.DocMinutes)
	if err != nil {
		if kbdoc.ErrorCodeOf(err) == kbdoc.CodeNotFound || kbdoc.ErrorCodeOf(err) == kbdoc.CodeInvalidParams {
			return nil, ErrNotFound
		}
		return nil, err
	}
	var m Minutes
	if err := json.Unmarshal(part.Content, &m); err != nil {
		return nil, err
	}
	return &m, nil
}

// ReadRecapDoc reads one recording's recap.json through the domain-neutral KB
// document port's selective single-part read. It preserves the historical
// Store.ReadDayRecap contract: kbwire.ErrNotFound when the domain or the
// document is absent or the id is not usable, and the raw JSON decode error for
// corrupt bytes. The recording package's day-recap todos share this decoder.
func ReadRecapDoc(kb kbport.Store, id recordingwire.ID) (*DayRecap, error) {
	part, err := kb.ReadPart(context.Background(), kbdoc.DomainID(id), kbdoc.DocRecap)
	if err != nil {
		if kbdoc.ErrorCodeOf(err) == kbdoc.CodeNotFound || kbdoc.ErrorCodeOf(err) == kbdoc.CodeInvalidParams {
			return nil, ErrNotFound
		}
		return nil, err
	}
	var rc DayRecap
	if err := json.Unmarshal(part.Content, &rc); err != nil {
		return nil, err
	}
	return &rc, nil
}

// ReadAssetDoc reads one whole bounded asset through the domain-neutral
// GetAsset port, appending its chunks until HasMore is false. The first chunk's
// reference carries the MIME type. A chunk that reports HasMore without
// advancing Next is a broken store/stub and fails instead of looping forever.
// The Core's reserved legacy media ids preserve the historical not-found and
// deleted sentinels through the returned error (multi-unwrap).
func ReadAssetDoc(ctx context.Context, kb kbport.Store, id recordingwire.ID, asset kbdoc.AssetID) (string, []byte, error) {
	var (
		mime   string
		data   []byte
		offset int64
	)
	for {
		chunk, err := kb.GetAsset(ctx, kbdoc.DomainID(id), asset, offset, kbdoc.MaxAssetBytes)
		if err != nil {
			return "", nil, err
		}
		mime = chunk.Ref.MIME
		data = append(data, chunk.Data...)
		if !chunk.HasMore {
			return mime, data, nil
		}
		if chunk.Next <= offset {
			return "", nil, fmt.Errorf("recording writers: asset %s chunk did not advance offset %d", asset, offset)
		}
		offset = chunk.Next
	}
}

func readPhotosDoc(kb kbport.Store, id recordingwire.ID) (photoBook, error) {
	patch, err := kb.ReadBook(context.Background(), kbdoc.DomainID(id), kbdoc.BookPhotos)
	if err != nil {
		// A missing domain or book is the historical absent-book case: an empty
		// Next=1 book, never an error. Any real read failure (permission,
		// sharing violation, EISDIR, transient I/O) is wrapped and returned so
		// the read-modify-write callers abort instead of overwriting the stored
		// book with a fresh low-numbered one (#34719 PR-B2-5a.5, P1).
		if kbdoc.ErrorCodeOf(err) == kbdoc.CodeNotFound {
			return photoBook{Next: 1}, nil
		}
		return photoBook{}, fmt.Errorf("photos of %s: %w", id, err)
	}
	b := photoBook{Next: 1}
	if err := json.Unmarshal(patch.Data, &b); err != nil {
		return photoBook{}, fmt.Errorf("photos of %s: %w", id, err)
	}
	normalizeReadPhotoBook(&b)
	return b, nil
}

func readArtifactsDoc(kb kbport.Store, id recordingwire.ID) (artifactBook, error) {
	patch, err := kb.ReadBook(context.Background(), kbdoc.DomainID(id), kbdoc.BookArtifacts)
	if err != nil {
		if kbdoc.ErrorCodeOf(err) == kbdoc.CodeNotFound {
			return artifactBook{Next: 1}, nil
		}
		return artifactBook{}, fmt.Errorf("artifacts of %s: %w", id, err)
	}
	b := artifactBook{Next: 1}
	if err := json.Unmarshal(patch.Data, &b); err != nil {
		return artifactBook{}, fmt.Errorf("artifacts of %s: %w", id, err)
	}
	b.Next = max(b.Next, 1)
	for _, a := range b.Artifacts {
		b.Next = max(b.Next, a.N+1)
	}
	return b, nil
}

// normalizeReadPhotoBook applies the read-side high-water mark the Core's
// readPhotosLocked always did: a file written by hand or cut short must not
// hand out a reused photo/deletion number.
func normalizeReadPhotoBook(b *photoBook) {
	b.Next = max(b.Next, 1)
	for _, p := range b.Photos {
		b.Next = max(b.Next, p.N+1)
	}
	for _, d := range b.Deleted {
		b.Next = max(b.Next, d.N+1)
	}
}

// readPhotosBookLocked reads photos.json without taking the files lock. The caller
// holds recFilesMu (write), so this is the read half of an atomic
// read-modify-write and shares the serialization boundary the Core's
// KBDoc.UpdateBook CAS apply uses (it takes the same lock and reads under it):
// a concurrent book commit can no longer land between the read and the write. It
// mirrors the Core's readPhotosLocked: a missing book is an empty Next=1 book,
// while a corrupt or unreadable book fails closed instead of being overwritten.
// Callers that do not hold the files lock use readPhotos (the KBDoc port).
func (s *store) readPhotosBookLocked(id string) (photoBook, error) {
	raw, err := os.ReadFile(filepath.Join(s.path(KindRecording, id), photosBookName))
	if errors.Is(err, fs.ErrNotExist) {
		return photoBook{Next: 1}, nil
	}
	if err != nil {
		return photoBook{}, fmt.Errorf("photos of %s: %w", id, err)
	}
	b := photoBook{Next: 1}
	if err := json.Unmarshal(raw, &b); err != nil {
		return photoBook{}, fmt.Errorf("photos of %s: %w", id, err)
	}
	normalizeReadPhotoBook(&b)
	return b, nil
}

// readArtifactsBookLocked is the artifacts-book counterpart of
// readPhotosBookLocked: lock-held, missing is an empty Next=1 book, corrupt or
// unreadable fails closed.
func (s *store) readArtifactsBookLocked(id string) (artifactBook, error) {
	raw, err := os.ReadFile(filepath.Join(s.path(KindRecording, id), artifactsBookName))
	if errors.Is(err, fs.ErrNotExist) {
		return artifactBook{Next: 1}, nil
	}
	if err != nil {
		return artifactBook{}, fmt.Errorf("artifacts of %s: %w", id, err)
	}
	b := artifactBook{Next: 1}
	if err := json.Unmarshal(raw, &b); err != nil {
		return artifactBook{}, fmt.Errorf("artifacts of %s: %w", id, err)
	}
	b.Next = max(b.Next, 1)
	for _, a := range b.Artifacts {
		b.Next = max(b.Next, a.N+1)
	}
	return b, nil
}

// citedPhotos are the photos recording id's current minutes cite; hasMinutes: it has minutes that can be read.
func (s *store) citedPhotos(id string) map[int]bool {
	m, _ := s.ReadMinutes(id)
	return minutesPhotos(m)
}
func (s *store) citedArtifacts(id string) map[int]bool {
	m, _ := s.ReadMinutes(id)
	return minutesArtifacts(m)
}
func (s *store) hasMinutes(id string) bool {
	_, err := s.ReadMinutes(id)
	return err == nil
}
func (s *store) tombstoned(id string) bool { return s.core.Tombstoned(recordingwire.ID(id)) }

// deleted is every recording deleted on purpose, by id.
func (s *store) deleted() []string {
	ids := s.core.Deleted()
	out := make([]string, len(ids))
	for i, id := range ids {
		out[i] = string(id)
	}
	return out
}

// commitRecording is the knowledge base's commit of an upload under its undo journal.
func (s *store) commitRecording(r *Recording, segs []RecordingSegment) error {
	return s.core.CommitRecording(r, segs)
}

// readSegments reads one recording's segments.json through the domain-neutral
// selective part read (ReadPart(DocSegments)), which keeps the undo-journal
// consistent read and acquires the store's files read lock inside the Core. A
// missing domain/part or an invalid id is the historical absent-segments case:
// nil bytes and no error, so daySegments' stored-count guard and
// ActiveCaptures' empty-list semantics hold. Any other failure (an unreadable
// existing file such as an EISDIR directory placeholder, permission or I/O
// error) is fail-closed and propagated: callers must not treat a real read
// failure as an empty segment list and overwrite the day recording.
func (s *store) readSegments(id string) ([]byte, error) {
	part, err := s.kb.ReadPart(context.Background(), kbdoc.DomainID(id), kbdoc.DocSegments)
	if err != nil {
		switch kbdoc.ErrorCodeOf(err) {
		case kbdoc.CodeNotFound, kbdoc.CodeInvalidParams:
			return nil, nil
		default:
			return nil, err
		}
	}
	return part.Content, nil
}

// hubSegmentsOf is the hub's stored segments of recording id (none without them), as the knowledge base's reader of
// the same name reads them (hub_segments_read.go): under the files lock's read side.
func (s *store) hubSegmentsOf(id string) []RecordingSegment {
	s.recFilesMu.RLock()
	defer s.recFilesMu.RUnlock()
	h, _ := s.readHubLocked(id)
	return h.Segments
}

// readMeeting is recording id's meeting.json as it is on disk, nil without one (the knowledge base's,
// meeting_read.go); the upload reads it under meetMu.
func (s *store) readMeeting(id string) (*Meeting, error) {
	raw, err := os.ReadFile(s.path(KindRecording, id, meetingFile))
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var m Meeting
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("meeting of %s: %w", id, err)
	}
	return &m, nil
}

// Project is the project slug names as an earlier meeting's material lists it.
func (s *store) Project(slug string) (EarlierProject, bool) {
	return s.core.Project(recordingwire.ProjectSlug(slug))
}
func (s *store) putPhotosLocked(id string, b *photoBook, start time.Time, zone *time.Location) error {
	return s.core.PutPhotoBook(recordingwire.ID(id), b, start, zone)
}
func (s *store) putArtifactsLocked(id string, b *artifactBook, start time.Time, zone *time.Location) error {
	return s.core.PutArtifactBook(recordingwire.ID(id), b, start, zone)
}
func (s *store) SearchIndexPurge() { s.core.PurgeSearch() }
func (s *store) writeRecordingFile(p string, data []byte) error {
	return s.core.WriteDurable(p, data)
}
func (s *store) readHubLocked(id string) (HubTranscript, error) {
	return s.core.HubTranscriptLocked(recordingwire.ID(id))
}
func (s *store) readSpeakerTurnsLocked(id string) (*SpeakerTurnsFile, error) {
	return s.core.SpeakerTurnsLocked(recordingwire.ID(id))
}
func (s *store) speakerTurns(id string) (*SpeakerTurnsFile, error) {
	s.recFilesMu.RLock()
	defer s.recFilesMu.RUnlock()
	return s.readSpeakerTurnsLocked(id)
}

// recordLocked is the transcript of record of recording r (its Conv read) with device its upload's segments; the
// caller holds recFilesMu (the knowledge base's, hub_segments_keep.go).
func (s *store) recordLocked(r *Recording, device []RecordingSegment) []RecordingSegment {
	if !r.HubTranscribed() {
		return device
	}
	h, _ := s.readHubLocked(string(r.ID))
	return s.TranscriptOfRecord(true, device, h.Segments)
}

// recordOf is the transcript of record of a recordSnapshot (the knowledge base's, hub_segments_read.go).
func (s *store) recordOf(files map[string][]byte, m *Meeting, h HubTranscript) []RecordingSegment {
	var segs []RecordingSegment
	_ = json.Unmarshal(files["segments.json"], &segs)
	return s.TranscriptOfRecord(hubMode(m), segs, h.Segments)
}

// recordingName is r's name in lists. The knowledge base's store names a day recording without the module's name
// for the day; the one caller here (matchRecordings) never has a day recording, so the engine's name is the same.
func (s *store) recordingName(r *Recording) string { return s.core.RecordingName(r) }
func (s *store) recoverRecordingLocked(id string) error {
	return s.core.RecoverRecording(recordingwire.ID(id))
}
func (s *store) writeFile(p string, data []byte) error { return s.core.WriteFile(p, data) }
func (s *store) TranscriptOfRecord(hubMode bool, device, hub []RecordingSegment) []RecordingSegment {
	return recordingwire.TranscriptOfRecord(hubMode, device, hub)
}
func (s *store) recordSnapshot(id string) (map[string][]byte, *recordingwire.Meeting, recordingwire.HubTranscript, error) {
	files, m, hub, err := s.core.RecordSnapshot(recordingwire.ID(id))
	return textFiles(files), m, hub, err
}

// path, entityPath, notify, putEntity and putSummary take the entry's kind as the knowledge base's do; the writers
// only ever name a recording.
func (s *store) path(_, id string, parts ...string) string {
	if len(parts) == 0 { // the recording's directory
		return filepath.Dir(s.core.Path(recordingwire.ID(id), recordingwire.FileMeta))
	}
	p := s.core.Path(recordingwire.ID(id), known(recordingwire.File(parts[0])))
	if len(parts) == 1 {
		return p
	}
	return filepath.Join(append([]string{p}, parts[1:]...)...) // a file the writers name in a directory of the recording
}
func (s *store) entityPath(_, id string) string {
	return s.core.Path(recordingwire.ID(id), recordingwire.FileMeta)
}
func (s *store) notify(_, id, what string) {
	s.core.Notify(recordingwire.ID(id), known(recordingwire.Change(what)))
}
func (s *store) putEntity(_, _ string, r *Recording, _ *Tagging, _ bool) error {
	return s.core.PutMeta(r)
}
func (s *store) putSummary(_, id, text string, _ bool) error {
	return s.core.PutSummary(recordingwire.ID(id), text)
}

// The engine's members the writers call.

// RecordingDays is the text's retention in days as it is in effect (the port computes it, default included): 0 means
// forever.
func (e *engine) RecordingDays() int { return e.Store.core.RecordingDays() }

// pastRetention: a recording that started at start is past a retention of days at now (never when days is 0).
func pastRetention(start, now time.Time, days int) bool {
	return days > 0 && start.Before(now.UTC().AddDate(0, 0, -days))
}

func (e *engine) now() time.Time                    { return e.Store.core.Now() }
func (e *engine) logf(f string, a ...any)           { e.Store.core.Logf(f, a...) }
func (e *engine) recordingName(r *Recording) string { return e.Store.core.RecordingName(r) }
func (e *engine) deferred(ctx context.Context, err error) bool {
	return e.Store.core.Deferred(ctx, err)
}

// meetingUpdateLocked is the knowledge base's update of meeting.json; the caller holds meetMu (MeetingUpdate,
// meeting.go, takes it and tells MeetingChanged).
func (e *engine) meetingUpdateLocked(id string, fn func(m *Meeting, r Recording) error) (Meeting, []string, error) {
	m, parts, err := e.Store.core.UpdateMeetingLocked(recordingwire.ID(id), fn)
	var names []string
	if parts != nil {
		names = make([]string, len(parts))
		for i, p := range parts {
			names[i] = string(p)
		}
	}
	return m, names, err
}
func (e *engine) meetingChanged(id string, parts []string) {
	typed := make([]recordingwire.MeetingPart, len(parts))
	for i, p := range parts {
		typed[i] = known(recordingwire.MeetingPart(p))
	}
	e.Store.core.MeetingChanged(recordingwire.ID(id), typed)
}
func (e *engine) outputLang(r *Recording) i18n.Lang { return i18n.Lang(e.Store.core.OutputLang(r)) }
func (e *engine) daySpan(r *Recording, now time.Time) (time.Time, time.Time) {
	return recordingwire.DaySpan(r, now, e.Store.core.Zone())
}
func (e *engine) recordedWithin(r *Recording, now, from, to time.Time) bool {
	return recordingwire.RecordedWithin(r, now, from, to, e.Store.core.Zone())
}
func (e *engine) index(_, id, name string, t Tagging, one string, updated time.Time) {
	e.Store.core.Index(recordingwire.IndexEntry{ID: recordingwire.ID(id), Name: name, Tagging: t, OneLine: one, Updated: updated})
}
func (e *engine) writingOwner(lang i18n.Lang) prompts.KBOwner {
	o := e.Store.core.WritingOwner(recordingwire.Language(lang))
	return prompts.KBOwner{Owner: o.Name, Language: o.Language}
}

// modelFor is the model for purpose id: the engine's model per purpose, else its model.
func (e *engine) modelFor(id string) Model {
	if e.ModelFor != nil {
		return e.ModelFor(id)
	}
	return e.Model
}

// The day-recap pure algorithms live in the recording extension
// recapalgo (Wave B2-3d, Tracking #34719). The writers keep the JSON decoding
// models, the persisted recordingwire shapes, the i18n words and all IO; the
// mappers below are the only adaptation between those shapes and the extension's
// strong value contracts.

func toRecapSegments(in []RecordingSegment) []recapalgo.Segment {
	if in == nil {
		return nil
	}
	out := make([]recapalgo.Segment, len(in))
	for i, s := range in {
		out[i] = recapalgo.Segment{N: s.N, Start: s.Start, End: s.End, Text: s.Text}
	}
	return out
}

func toRecapLines(in []minutesLine) []recapalgo.Line {
	if in == nil {
		return nil
	}
	out := make([]recapalgo.Line, len(in))
	for i, l := range in {
		out[i] = recapalgo.Line{N: l.N, At: l.At, End: l.End, Text: l.Text,
			Speaker: recapalgo.SpeakerID(l.Speaker), Unsure: l.Unsure}
	}
	return out
}

func fromRecapLines(in []recapalgo.Line) []minutesLine {
	if in == nil {
		return nil
	}
	out := make([]minutesLine, len(in))
	for i, l := range in {
		out[i] = minutesLine{N: l.N, At: l.At, End: l.End, Text: l.Text,
			Speaker: SpeakerID(l.Speaker), Unsure: l.Unsure}
	}
	return out
}

func toRecapGaps(in []CoverageGap) []recapalgo.Gap {
	if in == nil {
		return nil
	}
	out := make([]recapalgo.Gap, len(in))
	for i, g := range in {
		out[i] = recapalgo.Gap{From: g.From, To: g.To, Reason: recapalgo.GapReason(g.Reason)}
	}
	return out
}

func fromRecapGaps(in []recapalgo.Gap) []CoverageGap {
	if in == nil {
		return nil
	}
	out := make([]CoverageGap, len(in))
	for i, g := range in {
		out[i] = CoverageGap{From: g.From, To: g.To, Reason: string(g.Reason)}
	}
	return out
}

func toRecapChunk(c dayChunk) recapalgo.Chunk {
	return recapalgo.Chunk{Lines: toRecapLines(c.lines), Hour: c.hour, End: c.end,
		Finished: c.finished, Hash: c.hash}
}

func toRecapChunks(in []dayChunk) []recapalgo.Chunk {
	if in == nil {
		return nil
	}
	out := make([]recapalgo.Chunk, len(in))
	for i, c := range in {
		out[i] = toRecapChunk(c)
	}
	return out
}

func fromRecapChunk(c recapalgo.Chunk) dayChunk {
	return dayChunk{lines: fromRecapLines(c.Lines), hour: c.Hour, end: c.End,
		finished: c.Finished, hash: c.Hash}
}

func fromRecapChunks(in []recapalgo.Chunk) []dayChunk {
	if in == nil {
		return nil
	}
	out := make([]dayChunk, len(in))
	for i, c := range in {
		out[i] = fromRecapChunk(c)
	}
	return out
}

func toRecapMeetingRef(m *MeetingRef) *recapalgo.MeetingRef {
	if m == nil {
		return nil
	}
	return &recapalgo.MeetingRef{Kind: recapalgo.MeetingRefKind(m.Kind), ID: recapalgo.RefID(m.ID), Name: m.Name}
}

func fromRecapMeetingRef(m *recapalgo.MeetingRef) *MeetingRef {
	if m == nil {
		return nil
	}
	return &MeetingRef{Kind: recordingwire.MeetingRefKind(m.Kind), ID: recordingwire.ItemID(m.ID), Name: m.Name}
}

func toRecapMeeting(m dayMeeting) recapalgo.Meeting {
	return recapalgo.Meeting{Ref: *toRecapMeetingRef(&m.Ref), From: m.From, To: m.To}
}

func toRecapMeetings(in []dayMeeting) []recapalgo.Meeting {
	if in == nil {
		return nil
	}
	out := make([]recapalgo.Meeting, len(in))
	for i, m := range in {
		out[i] = toRecapMeeting(m)
	}
	return out
}

func toRecapAnswer(a dayAnswer) recapalgo.Answer {
	out := recapalgo.Answer{Summary: a.Summary}
	mapEntry := func(x dayAnswerEntry) recapalgo.AnswerEntry {
		e := recapalgo.AnswerEntry{FromLine: int(x.FromLine), ToLine: int(x.ToLine),
			Kind: recapalgo.EntryKind(x.Kind), Title: x.Title, Meeting: int(x.Meeting)}
		for _, p := range x.Points {
			e.Points = append(e.Points, recapalgo.AnswerPoint{Text: p.Text, Line: int(p.Line), Who: p.Who})
		}
		return e
	}
	for _, x := range a.Entries {
		out.Entries = append(out.Entries, mapEntry(x))
	}
	for _, x := range a.Timeline {
		out.Timeline = append(out.Timeline, mapEntry(x))
	}
	for _, x := range a.Actions {
		out.Actions = append(out.Actions, recapalgo.AnswerAction{
			Who: x.Who, What: x.What, By: x.By, DueDate: x.DueDate, Line: int(x.Line)})
	}
	return out
}

func (c *recapChunkNote) toWire() *recapalgo.ChunkNote {
	if c == nil {
		return nil
	}
	w := &recapalgo.ChunkNote{Hash: c.Hash, FromN: c.FromN, ToN: c.ToN, Noted: c.Noted,
		Summary: c.Summary, Base: c.Base, Fails: c.Fails, Timeouts: c.Timeouts, RetryAt: c.RetryAt}
	for _, e := range c.Entries {
		we := recapalgo.NoteEntry{FromLine: e.FromLine, ToLine: e.ToLine,
			Kind: recapalgo.EntryKind(e.Kind), Title: e.Title}
		for _, p := range e.Points {
			we.Points = append(we.Points, recapalgo.NoteItem{Line: p.Line, Text: p.Text, Who: p.Who,
				By: p.By, DueDate: p.DueDate, Speaker: p.Speaker})
		}
		w.Entries = append(w.Entries, we)
	}
	for _, a := range c.Actions {
		w.Actions = append(w.Actions, recapalgo.NoteItem{Line: a.Line, Text: a.Text, Who: a.Who,
			By: a.By, DueDate: a.DueDate, Speaker: a.Speaker})
	}
	return w
}

func fromRecapChunkNote(w recapalgo.ChunkNote) recapChunkNote {
	n := recapChunkNote{Hash: w.Hash, FromN: w.FromN, ToN: w.ToN, Noted: w.Noted, Summary: w.Summary,
		Base: w.Base, Fails: w.Fails, Timeouts: w.Timeouts, RetryAt: w.RetryAt}
	for _, e := range w.Entries {
		ne := recapNoteEntry{FromLine: e.FromLine, ToLine: e.ToLine, Kind: string(e.Kind), Title: e.Title}
		for _, p := range e.Points {
			ne.Points = append(ne.Points, recapNoteItem{Line: p.Line, Text: p.Text, Who: p.Who,
				By: p.By, DueDate: p.DueDate, Speaker: p.Speaker})
		}
		n.Entries = append(n.Entries, ne)
	}
	for _, a := range w.Actions {
		n.Actions = append(n.Actions, recapNoteItem{Line: a.Line, Text: a.Text, Who: a.Who,
			By: a.By, DueDate: a.DueDate, Speaker: a.Speaker})
	}
	return n
}

func toRecapTodos(in []RecapTodo) []recapalgo.Todo {
	if in == nil {
		return nil
	}
	out := make([]recapalgo.Todo, len(in))
	for i, t := range in {
		out[i] = recapalgo.Todo{Task: t.Task, At: t.At, Todo: recapalgo.TodoID(t.Todo)}
	}
	return out
}

func toRecapActions(in []MinutesAction) []recapalgo.Action {
	if in == nil {
		return nil
	}
	out := make([]recapalgo.Action, len(in))
	for i, a := range in {
		out[i] = recapalgo.Action{ID: recapalgo.ActionID(a.ID), Who: a.Who, What: a.What, By: a.By,
			DueDate: a.DueDate, At: a.At, TodoID: recapalgo.TodoID(a.TodoID)}
	}
	return out
}

func toRecap(rc *DayRecap) *recapalgo.Recap {
	if rc == nil {
		return nil
	}
	w := &recapalgo.Recap{Day: rc.Day, Covers: recapalgo.Span{From: rc.Covers.From, To: rc.Covers.To},
		Summary: rc.Summary, Final: rc.Final, Partial: rc.Partial, Gaps: toRecapGaps(rc.Gaps)}
	for _, e := range rc.Timeline {
		we := recapalgo.Entry{From: e.From, To: e.To, Kind: recapalgo.EntryKind(e.Kind),
			Title: e.Title, Meeting: toRecapMeetingRef(e.Meeting)}
		for _, p := range e.Points {
			we.Points = append(we.Points, recapalgo.Point{Text: p.Text, At: p.At, Who: p.Who})
		}
		w.Timeline = append(w.Timeline, we)
	}
	w.Actions = toRecapActions(rc.Actions)
	return w
}

func fromRecapEntries(in []recapalgo.Entry) []DayRecapEntry {
	if in == nil {
		return nil
	}
	out := make([]DayRecapEntry, len(in))
	for i, e := range in {
		ne := DayRecapEntry{From: e.From, To: e.To, Kind: string(e.Kind), Title: e.Title,
			Meeting: fromRecapMeetingRef(e.Meeting)}
		for _, p := range e.Points {
			ne.Points = append(ne.Points, MinutesPoint{Text: p.Text, At: p.At, Who: p.Who})
		}
		out[i] = ne
	}
	return out
}

func fromRecapActions(in []recapalgo.Action) []MinutesAction {
	if in == nil {
		return nil
	}
	out := make([]MinutesAction, len(in))
	for i, a := range in {
		out[i] = MinutesAction{ID: string(a.ID), Who: a.Who, What: a.What, By: a.By,
			DueDate: a.DueDate, At: a.At, TodoID: string(a.TodoID)}
	}
	return out
}

func fromRecap(w *recapalgo.Recap) *DayRecap {
	if w == nil {
		return nil
	}
	return &DayRecap{Day: w.Day, Covers: RecapSpan{From: w.Covers.From, To: w.Covers.To},
		Summary: w.Summary, Final: w.Final, Partial: w.Partial, Gaps: fromRecapGaps(w.Gaps),
		Timeline: fromRecapEntries(w.Timeline), Actions: fromRecapActions(w.Actions)}
}

func toRecapSpeakerContext(m *Meeting, turns *SpeakerTurnsFile) *recapalgo.SpeakerContext {
	if m == nil || m.Speakers == nil {
		return nil
	}
	s := m.Speakers
	c := &recapalgo.SpeakerContext{State: recapalgo.SpeakerState(s.State), Quality: recapalgo.SpeakerQuality(s.Quality)}
	for _, p := range s.People {
		c.People = append(c.People, recapalgo.SpeakerPerson{ID: recapalgo.SpeakerID(p.ID),
			MergedInto: recapalgo.SpeakerID(p.MergedInto), Minor: p.Minor, Me: p.Me})
	}
	if turns != nil {
		for _, t := range turns.Turns {
			c.Turns = append(c.Turns, recapalgo.SpeakerTurn{Start: t.Start, End: t.End, Speaker: recapalgo.SpeakerID(t.Speaker)})
		}
		for _, cv := range turns.Covered {
			c.Covered = append(c.Covered, [2]float64{cv[0], cv[1]})
		}
	}
	return c
}

// The live-notes, meeting-material and title pure algorithms live in
// livealgo. These mappers convert the recordingwire models the writers store
// to and from the extension's strong wire shapes; the algorithms hold no
// server/internal dependency.

// bridgeAlgoError re-wraps a livealgo validation error onto the matching
// recordingwire sentinel while keeping the exact message: the algorithm
// sentinels carry the same text ("invalid topics" / "invalid highlights").
func bridgeAlgoError(err, wireSentinel, algoSentinel error) error {
	if err == nil || !errors.Is(err, algoSentinel) {
		return err
	}
	return fmt.Errorf("%w%s", wireSentinel, strings.TrimPrefix(err.Error(), algoSentinel.Error()))
}

func toAlgoSegments(in []LiveSegment) []livealgo.Segment {
	out := make([]livealgo.Segment, len(in))
	for i, s := range in {
		out[i] = livealgo.Segment{Start: s.Start, End: s.End, Text: s.Text, Source: s.Source}
	}
	return out
}

func fromAlgoSegments(in []livealgo.Segment) []LiveSegment {
	if in == nil {
		return nil
	}
	out := make([]LiveSegment, len(in))
	for i, s := range in {
		out[i] = LiveSegment{Start: s.Start, End: s.End, Text: s.Text, Source: s.Source}
	}
	return out
}

func toAlgoTopics(in []LiveTopic) []livealgo.Topic {
	out := make([]livealgo.Topic, len(in))
	for i, t := range in {
		out[i] = livealgo.Topic{Title: t.Title, State: livealgo.TopicState(t.State), At: t.At, Note: t.Note}
	}
	return out
}

func fromAlgoTopics(in []livealgo.Topic) []LiveTopic {
	if in == nil {
		return nil
	}
	out := make([]LiveTopic, len(in))
	for i, t := range in {
		out[i] = LiveTopic{Title: t.Title, State: string(t.State), At: t.At, Note: t.Note}
	}
	return out
}

func toAlgoHighlightSaid(in []HighlightSaid) []livealgo.HighlightSaid {
	out := make([]livealgo.HighlightSaid, len(in))
	for i, h := range in {
		out[i] = livealgo.HighlightSaid{Text: h.Text, SaidAt: h.SaidAt, Malformed: h.Malformed}
	}
	return out
}

func fromAlgoHighlightSaid(in []livealgo.HighlightSaid) []HighlightSaid {
	if in == nil {
		return nil
	}
	out := make([]HighlightSaid, len(in))
	for i, h := range in {
		out[i] = HighlightSaid{Text: h.Text, SaidAt: h.SaidAt, Malformed: h.Malformed}
	}
	return out
}

func fromAlgoHighlights(in []livealgo.Highlight) []LiveHighlight {
	if in == nil {
		return nil
	}
	out := make([]LiveHighlight, len(in))
	for i, h := range in {
		out[i] = LiveHighlight{Text: h.Text, At: h.At, End: h.End}
	}
	return out
}

func toAlgoPhotos(in []PhotoText) []livealgo.Photo {
	out := make([]livealgo.Photo, len(in))
	for i, p := range in {
		out[i] = livealgo.Photo{N: p.N, At: p.At, Caption: p.Caption, Text: p.Text, Note: p.Note}
	}
	return out
}

func fromAlgoPhotos(in []livealgo.Photo) []PhotoText {
	if in == nil {
		return nil
	}
	out := make([]PhotoText, len(in))
	for i, p := range in {
		out[i] = PhotoText{N: p.N, At: p.At, Caption: p.Caption, Text: p.Text, Note: p.Note}
	}
	return out
}

// toMaterialArtifactText maps the recordingwire artifact words shape to the
// materialalgo contract (the Kind/Source closed vocabularies are distinct
// named types on each side, so the bridge converts them explicitly). The
// pure formatter and its clip boundaries stay in materialalgo.
func toMaterialArtifactText(a ArtifactText) materialalgo.ArtifactText {
	return materialalgo.ArtifactText{
		N: a.N, Kind: materialalgo.ArtifactKind(a.Kind), Source: materialalgo.ArtifactSource(a.Source),
		At: a.At, Sharer: a.Sharer, Title: a.Title, URL: a.URL, Content: a.Content, Caption: a.Caption,
		Note: a.Note, UnreadableReason: a.UnreadableReason, HasImage: a.HasImage,
	}
}

func toAlgoCalendar(c *RecordingCalendar) *livealgo.Calendar {
	if c == nil {
		return nil
	}
	return &livealgo.Calendar{Title: c.Title, Attendees: slices.Clone(c.Attendees), Location: c.Location}
}

func toAlgoMinutes(m *Minutes) livealgo.Minutes {
	if m == nil {
		return livealgo.Minutes{}
	}
	out := livealgo.Minutes{Title: m.Title, When: m.When, Attendees: slices.Clone(m.Attendees)}
	for _, p := range m.Points {
		out.Points = append(out.Points, livealgo.MinutesPoint{Text: p.Text, Who: p.Who})
	}
	for _, d := range m.Decisions {
		out.Decisions = append(out.Decisions, livealgo.MinutesItem{Text: d.Text})
	}
	for _, a := range m.Actions {
		out.Actions = append(out.Actions, livealgo.MinutesAction{Who: a.Who, What: a.What, By: a.By,
			DueDate: a.DueDate, TodoID: livealgo.TodoID(a.TodoID)})
	}
	for _, o := range m.Open {
		out.Open = append(out.Open, livealgo.MinutesItem{Text: o.Text})
	}
	return out
}

func fromAlgoMinutes(m livealgo.Minutes) Minutes {
	out := Minutes{Title: m.Title, When: m.When, Attendees: slices.Clone(m.Attendees)}
	for _, p := range m.Points {
		out.Points = append(out.Points, MinutesPoint{Text: p.Text, Who: p.Who})
	}
	for _, d := range m.Decisions {
		out.Decisions = append(out.Decisions, MinutesPoint{Text: d.Text})
	}
	for _, a := range m.Actions {
		out.Actions = append(out.Actions, MinutesAction{Who: a.Who, What: a.What, By: a.By,
			DueDate: a.DueDate, TodoID: string(a.TodoID)})
	}
	for _, o := range m.Open {
		out.Open = append(out.Open, MinutesItem{Text: o.Text})
	}
	return out
}

func toAlgoEarlierMeeting(m *EarlierMeeting) *livealgo.EarlierMeeting {
	if m == nil {
		return nil
	}
	out := &livealgo.EarlierMeeting{
		ID:      livealgo.MeetingID(m.ID),
		Name:    m.Name,
		When:    m.When,
		Start:   m.Start,
		End:     m.End,
		Minutes: toAlgoMinutes(&m.Minutes),
	}
	for _, p := range m.Projects {
		out.Projects = append(out.Projects, livealgo.EarlierProject{Slug: livealgo.ProjectSlug(p.Slug),
			Name: p.Name, Status: livealgo.ProjectStatus(p.Status)})
	}
	return out
}

func toAlgoTitleDue(r *Recording) livealgo.TitleDueInput {
	return livealgo.TitleDueInput{
		Complete:       r.Complete,
		Trimmed:        r.Trimmed(),
		Kind:           livealgo.RecordingKind(r.Kind),
		Renamed:        r.Renamed,
		Title:          r.Title,
		CalendarTitle:  calendarTitle(r),
		AITitleFrom:    livealgo.TitleSource(r.AITitleFrom),
		Chars:          r.Chars,
		LiveTitles:     r.LiveTitles,
		LiveTitleChars: r.LiveTitleChars,
		Updated:        r.Updated,
		LiveTitleAt:    r.LiveTitleAt,
	}
}
