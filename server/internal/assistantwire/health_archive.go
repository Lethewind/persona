package assistantwire

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// The Health archive (docs/assistant/health-archive.md, #18135): every HealthKit sample the owner's iPhone backs up to
// the manager's Health module, kept as HealthKit gave it. Values, units, metadata and sleep stages are HealthKit's own;
// the hub converts nothing and keeps no allow-list of types.

// HealthArchiveSampleUUID is a HealthKit object's UUID (HKObject.uuid): the archive's idempotency key.
type HealthArchiveSampleUUID string

// HealthArchiveSampleType names a HealthKit sample type as the iPhone's catalog does (heart_rate, sleep_analysis,
// workout, electrocardiogram...). Any well-formed name is kept: there is no allow-list.
type HealthArchiveSampleType string

// HealthArchiveSampleKind is the HealthKit class of a sample. The constants are the classes known when this was
// written; a later class is kept as long as its name is well formed.
type HealthArchiveSampleKind string

const (
	HealthArchiveKindQuantity          HealthArchiveSampleKind = "quantity"
	HealthArchiveKindCategory          HealthArchiveSampleKind = "category"
	HealthArchiveKindWorkout           HealthArchiveSampleKind = "workout"
	HealthArchiveKindCorrelation       HealthArchiveSampleKind = "correlation"
	HealthArchiveKindElectrocardiogram HealthArchiveSampleKind = "electrocardiogram"
	HealthArchiveKindAudiogram         HealthArchiveSampleKind = "audiogram"
	HealthArchiveKindHeartbeatSeries   HealthArchiveSampleKind = "heartbeat_series"
	HealthArchiveKindStateOfMind       HealthArchiveSampleKind = "state_of_mind"
)

// HealthArchiveOp is what a change says about a sample.
type HealthArchiveOp string

const (
	// HealthArchiveUpsert: the sample as it now is.
	HealthArchiveUpsert HealthArchiveOp = "upsert"
	// HealthArchiveDelete: a tombstone, kept forever.
	HealthArchiveDelete HealthArchiveOp = "delete"
)

// Valid reports whether o is one of the two operations.
func (o HealthArchiveOp) Valid() bool { return o == HealthArchiveUpsert || o == HealthArchiveDelete }

// HealthArchiveDeleteReason says why a sample is a tombstone.
type HealthArchiveDeleteReason string

const (
	// HealthArchiveDeletedByHealthKit: the phone saw HealthKit delete the sample.
	HealthArchiveDeletedByHealthKit HealthArchiveDeleteReason = "healthkit"
	// HealthArchiveDeletedByReconcile: a complete re-read of its type no longer found it.
	HealthArchiveDeletedByReconcile HealthArchiveDeleteReason = "reconcile"
)

// Valid reports whether r is a known reason.
func (r HealthArchiveDeleteReason) Valid() bool {
	return r == HealthArchiveDeletedByHealthKit || r == HealthArchiveDeletedByReconcile
}

// HealthArchiveTZSource says where a sample's time zone came from.
type HealthArchiveTZSource string

const (
	// HealthArchiveTZFromSample: the sample's own HKTimeZone metadata.
	HealthArchiveTZFromSample HealthArchiveTZSource = "sample"
	// HealthArchiveTZFromStream: the phone's zone when it uploaded, which may differ from where the sample was taken.
	HealthArchiveTZFromStream HealthArchiveTZSource = "stream"
)

// Valid reports whether s is a known source ("" is no zone).
func (s HealthArchiveTZSource) Valid() bool {
	return s == "" || s == HealthArchiveTZFromSample || s == HealthArchiveTZFromStream
}

// HealthArchiveStreamID is one install of the Persona app on one phone (its install id, a UUID). A reinstall is a new
// stream.
type HealthArchiveStreamID string

// HealthArchiveBatchID is the phone's id for one upload; a retry reuses it.
type HealthArchiveBatchID string

// HealthArchiveBundleID is a HealthKit source's bundle identifier (HKSource.bundleIdentifier).
type HealthArchiveBundleID string

// HealthArchiveProductType is HKSourceRevision.productType (Watch0,0, iPhone00,0).
type HealthArchiveProductType string

// HealthArchiveAnchor is the phone's opaque HKQueryAnchor after a batch, kept for the status page only.
type HealthArchiveAnchor string

// HealthArchiveTrigger is what woke the phone for a batch.
type HealthArchiveTrigger string

const (
	HealthArchiveTriggerBackgroundDelivery HealthArchiveTrigger = "background_delivery"
	HealthArchiveTriggerAppRefresh         HealthArchiveTrigger = "app_refresh"
	HealthArchiveTriggerProcessing         HealthArchiveTrigger = "processing"
	HealthArchiveTriggerPush               HealthArchiveTrigger = "push"
	HealthArchiveTriggerForeground         HealthArchiveTrigger = "foreground"
	HealthArchiveTriggerUnlock             HealthArchiveTrigger = "unlock"
)

// Valid reports whether t is a known trigger.
func (t HealthArchiveTrigger) Valid() bool {
	switch t {
	case HealthArchiveTriggerBackgroundDelivery, HealthArchiveTriggerAppRefresh, HealthArchiveTriggerProcessing,
		HealthArchiveTriggerPush, HealthArchiveTriggerForeground, HealthArchiveTriggerUnlock:
		return true
	}
	return false
}

// HealthArchivePhase is where a type's read stands on one stream.
type HealthArchivePhase string

const (
	// HealthArchiveBackfill: the type's full read from the start of its history is running.
	HealthArchiveBackfill HealthArchivePhase = "backfill"
	// HealthArchiveIncremental: the full read is done; batches carry what changed.
	HealthArchiveIncremental HealthArchivePhase = "incremental"
)

// Valid reports whether p is a known phase.
func (p HealthArchivePhase) Valid() bool {
	return p == HealthArchiveBackfill || p == HealthArchiveIncremental
}

// HealthArchiveReconcile is what a complete round did to the rows it did not see.
type HealthArchiveReconcile string

const (
	// HealthArchiveReconcileNone: no reconcile ran (the batch did not complete a backfill round).
	HealthArchiveReconcileNone HealthArchiveReconcile = "none"
	// HealthArchiveReconcileSwept: the unseen live rows were tombstoned with reason reconcile.
	HealthArchiveReconcileSwept HealthArchiveReconcile = "swept"
	// HealthArchiveReconcileHeld: the round saw no rows or fewer than half of the live ones, so nothing was swept.
	HealthArchiveReconcileHeld HealthArchiveReconcile = "held"
)

// HealthArchiveSeq is a change's sequence number: strictly increasing in commit order.
type HealthArchiveSeq int64

// HealthArchiveMetadata is a sample's HealthKit metadata dictionary, a JSON object exactly as the phone encoded it.
type HealthArchiveMetadata []byte

// MarshalJSON writes the object as stored; none is {}.
func (m HealthArchiveMetadata) MarshalJSON() ([]byte, error) {
	if len(m) == 0 {
		return []byte("{}"), nil
	}
	return m, nil
}

// UnmarshalJSON keeps a JSON object verbatim; null is none, anything else is refused.
func (m *HealthArchiveMetadata) UnmarshalJSON(b []byte) error {
	raw, err := rawObject(b)
	*m = raw
	return err
}

// HealthArchiveExtra is a sample class's own properties (a workout's activities, events and statistics; an ECG's
// classification and voltages; a quantity's count), a JSON object exactly as the phone read them.
type HealthArchiveExtra []byte

// MarshalJSON writes the object as stored; none is null (and omitted by omitempty).
func (e HealthArchiveExtra) MarshalJSON() ([]byte, error) {
	if len(e) == 0 {
		return []byte("null"), nil
	}
	return e, nil
}

// UnmarshalJSON keeps a JSON object verbatim; null is none, anything else is refused.
func (e *HealthArchiveExtra) UnmarshalJSON(b []byte) error {
	raw, err := rawObject(b)
	*e = raw
	return err
}

var errHealthArchiveNotObject = errors.New("health archive: a JSON object or null")

// rawObject is b, compacted, when it is a JSON object; nil for null.
func rawObject(b []byte) ([]byte, error) {
	b = bytes.TrimSpace(b)
	if bytes.Equal(b, []byte("null")) {
		return nil, nil
	}
	if len(b) == 0 || b[0] != '{' || !json.Valid(b) {
		return nil, errHealthArchiveNotObject
	}
	var out bytes.Buffer
	if err := json.Compact(&out, b); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// HealthArchiveTime is an instant, written as RFC 3339 in UTC with milliseconds (2026-11-27T00:01:02.000Z). The zero
// value is no time.
type HealthArchiveTime time.Time

// HealthArchiveTimeLayout is how a HealthArchiveTime is written.
const HealthArchiveTimeLayout = "2006-01-02T15:04:05.000Z07:00"

// HealthArchiveAt is t as a HealthArchiveTime, in UTC.
func HealthArchiveAt(t time.Time) HealthArchiveTime {
	if t.IsZero() {
		return HealthArchiveTime{}
	}
	return HealthArchiveTime(t.UTC())
}

// Time is the instant.
func (t HealthArchiveTime) Time() time.Time { return time.Time(t) }

// IsZero reports whether t is no time (omitzero leaves it out).
func (t HealthArchiveTime) IsZero() bool { return time.Time(t).IsZero() }

// MarshalJSON writes the instant in UTC with milliseconds; no time is null.
func (t HealthArchiveTime) MarshalJSON() ([]byte, error) {
	if t.IsZero() {
		return []byte("null"), nil
	}
	b := append(make([]byte, 0, len(HealthArchiveTimeLayout)+2), '"')
	b = time.Time(t).UTC().AppendFormat(b, HealthArchiveTimeLayout)
	return append(b, '"'), nil
}

// UnmarshalJSON reads any RFC 3339 instant (null is no time) and keeps it in UTC.
func (t *HealthArchiveTime) UnmarshalJSON(b []byte) error {
	if bytes.Equal(bytes.TrimSpace(b), []byte("null")) {
		*t = HealthArchiveTime{}
		return nil
	}
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return err
	}
	v, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return err
	}
	*t = HealthArchiveAt(v)
	return nil
}

// HealthArchiveDevice is a sample's HKDevice, with the source revision's product type. Empty strings are what
// HealthKit did not give.
type HealthArchiveDevice struct {
	Name        string                   `json:"name"`
	Model       string                   `json:"model"`
	Hardware    string                   `json:"hardware"`
	ProductType HealthArchiveProductType `json:"product_type"`
}

// HealthArchiveSource is a sample's HKSourceRevision: its source and version.
type HealthArchiveSource struct {
	BundleID HealthArchiveBundleID `json:"bundle_id"`
	Name     string                `json:"name"`
	Version  string                `json:"version"`
}

// HealthArchiveAssociation names a sample another one refers to: one a workout is associated with, or one a
// correlation contains. Each is stored as a sample of its own.
type HealthArchiveAssociation struct {
	UUID HealthArchiveSampleUUID `json:"uuid"`
	Of   HealthArchiveSampleType `json:"type"`
}

// HealthArchiveSample is one sample as consumers read it (changes and samples): its latest state, or its tombstone.
type HealthArchiveSample struct {
	Seq          HealthArchiveSeq           `json:"seq"`
	Op           HealthArchiveOp            `json:"op"`
	UUID         HealthArchiveSampleUUID    `json:"uuid"`
	Revision     int                        `json:"revision"`
	Of           HealthArchiveSampleType    `json:"type"`
	Class        HealthArchiveSampleKind    `json:"kind,omitempty"`
	Start        HealthArchiveTime          `json:"start,omitzero"`
	End          HealthArchiveTime          `json:"end,omitzero"`
	TZ           string                     `json:"tz,omitempty"`
	TZSource     HealthArchiveTZSource      `json:"tz_source,omitempty"`
	Value        *float64                   `json:"value"`
	ValueLabel   string                     `json:"value_label,omitempty"`
	Unit         string                     `json:"unit"`
	SourceBundle HealthArchiveBundleID      `json:"source_bundle_id"`
	SourceName   string                     `json:"source_name"`
	SourceVer    string                     `json:"source_version"`
	Device       HealthArchiveDevice        `json:"device"`
	Metadata     HealthArchiveMetadata      `json:"metadata"`
	Extra        HealthArchiveExtra         `json:"extra,omitempty"`
	Associations []HealthArchiveAssociation `json:"associations,omitempty"`
	Stream       HealthArchiveStreamID      `json:"stream,omitempty"`
	Generation   int                        `json:"generation"`
	ReceivedAt   HealthArchiveTime          `json:"received_at,omitzero"`
	DeletedAt    HealthArchiveTime          `json:"deleted_at,omitzero"`
	Reason       HealthArchiveDeleteReason  `json:"reason,omitempty"`
}

// HealthArchiveStream describes the phone install a batch came from.
type HealthArchiveStream struct {
	Install     HealthArchiveStreamID `json:"install_id"`
	TimeZone    string                `json:"time_zone"`
	DeviceModel string                `json:"device_model"`
	OSVersion   string                `json:"os_version"`
	AppVersion  string                `json:"app_version"`
}

// HealthArchiveUploadSample is one sample in a batch. Source and Device index the batch's lists (nil when HealthKit
// gave none); TZ is the sample's own HKTimeZone, if any.
type HealthArchiveUploadSample struct {
	UUID         HealthArchiveSampleUUID    `json:"uuid"`
	Start        HealthArchiveTime          `json:"start"`
	End          HealthArchiveTime          `json:"end"`
	TZ           string                     `json:"tz,omitempty"`
	Value        *float64                   `json:"value"`
	ValueLabel   string                     `json:"value_label,omitempty"`
	Unit         string                     `json:"unit"`
	Source       *int                       `json:"source,omitempty"`
	Device       *int                       `json:"device,omitempty"`
	Metadata     HealthArchiveMetadata      `json:"metadata"`
	Extra        HealthArchiveExtra         `json:"extra,omitempty"`
	Associations []HealthArchiveAssociation `json:"associations,omitempty"`
}

// HealthArchiveBatchVersion is the batch format this hub reads.
const HealthArchiveBatchVersion = 1

// HealthArchiveBatch is one upload: samples and deletions of one type, from one stream.
type HealthArchiveBatch struct {
	V          int                         `json:"v"`
	Batch      HealthArchiveBatchID        `json:"batch_id"`
	Stream     HealthArchiveStream         `json:"stream"`
	Trigger    HealthArchiveTrigger        `json:"trigger"`
	Of         HealthArchiveSampleType     `json:"type"`
	Class      HealthArchiveSampleKind     `json:"kind"`
	Generation int                         `json:"generation"`
	Phase      HealthArchivePhase          `json:"phase"`
	Complete   bool                        `json:"complete"`
	Anchor     HealthArchiveAnchor         `json:"anchor,omitempty"`
	Sources    []HealthArchiveSource       `json:"sources,omitempty"`
	Devices    []HealthArchiveDevice       `json:"devices,omitempty"`
	Samples    []HealthArchiveUploadSample `json:"samples"`
	Deleted    []HealthArchiveSampleUUID   `json:"deleted,omitempty"`
}

// HealthArchiveBatchResult is the answer to a batch, the same on every retry (Duplicate then says so).
type HealthArchiveBatchResult struct {
	Batch     HealthArchiveBatchID   `json:"batch_id"`
	Duplicate bool                   `json:"duplicate"`
	Inserted  int                    `json:"inserted"`
	Unchanged int                    `json:"unchanged"`
	Revised   int                    `json:"revised"`
	Revived   int                    `json:"revived"`
	Deleted   int                    `json:"deleted"`
	Reconcile HealthArchiveReconcile `json:"reconcile"`
	Swept     int                    `json:"swept"`
	SeqMax    HealthArchiveSeq       `json:"seq_max"`
}

// HealthArchiveBatchStatus is a stored batch: its answer and where and when it came from.
type HealthArchiveBatchStatus struct {
	HealthArchiveBatchResult
	Stream     HealthArchiveStreamID   `json:"stream"`
	Of         HealthArchiveSampleType `json:"type"`
	Trigger    HealthArchiveTrigger    `json:"trigger"`
	ReceivedAt HealthArchiveTime       `json:"received_at"`
}

// HealthArchiveChanges is a page of the change feed. Next and HighWater are decimal strings.
type HealthArchiveChanges struct {
	Changes   []HealthArchiveSample `json:"changes"`
	Next      string                `json:"next"`
	HasMore   bool                  `json:"has_more"`
	HighWater string                `json:"high_water"`
}

// HealthArchiveSamplePage is a page of one type's samples by time; NextCursor is opaque.
type HealthArchiveSamplePage struct {
	Samples    []HealthArchiveSample `json:"samples"`
	NextCursor string                `json:"next_cursor"`
	HasMore    bool                  `json:"has_more"`
	HighWater  string                `json:"high_water"`
}

// HealthArchiveSettings is the owner's switch, with the revision a change must name.
type HealthArchiveSettings struct {
	Enabled  bool  `json:"enabled"`
	Revision int64 `json:"revision"`
}

// HealthArchiveTypeTotal is one type's rows across every stream.
type HealthArchiveTypeTotal struct {
	Of         HealthArchiveSampleType `json:"type"`
	Class      HealthArchiveSampleKind `json:"kind"`
	Live       int64                   `json:"live"`
	Deleted    int64                   `json:"deleted"`
	FirstStart HealthArchiveTime       `json:"first_start,omitzero"`
	LastEnd    HealthArchiveTime       `json:"last_end,omitzero"`
}

// HealthArchiveTypeProgress is how one type's read stands on one stream.
type HealthArchiveTypeProgress struct {
	Of          HealthArchiveSampleType `json:"type"`
	Class       HealthArchiveSampleKind `json:"kind"`
	Phase       HealthArchivePhase      `json:"phase"`
	Generation  int                     `json:"generation"`
	Anchor      HealthArchiveAnchor     `json:"anchor,omitempty"`
	Samples     int64                   `json:"samples"`
	CompleteAt  HealthArchiveTime       `json:"complete_at,omitzero"`
	Reconcile   HealthArchiveReconcile  `json:"reconcile"`
	LastBatchAt HealthArchiveTime       `json:"last_batch_at,omitzero"`
}

// HealthArchiveStreamStatus is one phone install and its types.
type HealthArchiveStreamStatus struct {
	Stream      HealthArchiveStreamID       `json:"stream"`
	DeviceModel string                      `json:"device_model"`
	OSVersion   string                      `json:"os_version"`
	AppVersion  string                      `json:"app_version"`
	TimeZone    string                      `json:"time_zone"`
	CreatedAt   HealthArchiveTime           `json:"created_at"`
	LastBatchAt HealthArchiveTime           `json:"last_batch_at,omitzero"`
	Types       []HealthArchiveTypeProgress `json:"types"`
}

// HealthArchiveStatus is the archive at a glance: the switch, the totals and every stream's progress.
type HealthArchiveStatus struct {
	Enabled   bool                        `json:"enabled"`
	Revision  int64                       `json:"revision"`
	HighWater string                      `json:"high_water"`
	Live      int64                       `json:"live"`
	Deleted   int64                       `json:"deleted"`
	Types     []HealthArchiveTypeTotal    `json:"types"`
	Streams   []HealthArchiveStreamStatus `json:"streams"`
}

// HealthArchiveNameValid reports whether s is a well-formed type or kind name: 1–128 ASCII letters, digits, '_' or
// '.', starting with a letter. It says nothing about whether the hub knows the name: there is no allow-list.
func HealthArchiveNameValid(s string) bool {
	if len(s) == 0 || len(s) > 128 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		letter := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
		if i == 0 && !letter || !letter && !(c >= '0' && c <= '9') && c != '_' && c != '.' {
			return false
		}
	}
	return true
}

// Valid reports whether t is a well-formed type name.
func (t HealthArchiveSampleType) Valid() bool { return HealthArchiveNameValid(string(t)) }

// Valid reports whether k is a well-formed kind name.
func (k HealthArchiveSampleKind) Valid() bool { return HealthArchiveNameValid(string(k)) }

// HealthArchiveSampleQuery asks for one type's samples whose start is in [From, Until) (a zero bound is open), after
// Cursor (a page's NextCursor; "" from the first), at most Limit, tombstones of stored samples too when IncludeDeleted.
type HealthArchiveSampleQuery struct {
	Of             HealthArchiveSampleType
	From           time.Time
	Until          time.Time
	Cursor         string
	Limit          int
	IncludeDeleted bool
}

// HealthArchiveCursorAt is the samples cursor after the sample that starts at start with uuid id.
func HealthArchiveCursorAt(start time.Time, id HealthArchiveSampleUUID) string {
	return base64.RawURLEncoding.EncodeToString([]byte(start.UTC().Format(time.RFC3339Nano) + "|" + string(id)))
}

// ParseHealthArchiveCursor reads a cursor HealthArchiveCursorAt wrote; false for anything else.
func ParseHealthArchiveCursor(c string) (time.Time, HealthArchiveSampleUUID, bool) {
	b, err := base64.RawURLEncoding.DecodeString(c)
	if err != nil {
		return time.Time{}, "", false
	}
	at, id, ok := strings.Cut(string(b), "|")
	t, err := time.Parse(time.RFC3339Nano, at)
	if !ok || err != nil || id == "" {
		return time.Time{}, "", false
	}
	return t.UTC(), HealthArchiveSampleUUID(id), true
}
