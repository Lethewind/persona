package docwriter

import (
	"github.com/nwverse/persona/server/extensions/recording/materialalgo"
	"github.com/nwverse/persona/server/extensions/recording/materialalgo/wire"
)

// The writer request/result shapes are declared in materialalgo/wire (the
// registered extension contract) and aliased here so the public docwriter API
// keeps its names. The two media inputs reuse the neutral materialalgo upload
// shapes directly.

// PutRecordingRequest is one create/update/sync upload of a recording document.
type PutRecordingRequest = wire.PutRecordingRequest

// RecordingStatus is the coarse result of an upload.
type RecordingStatus = wire.RecordingStatus

const (
	// StatusStored means the upload was accepted and committed.
	StatusStored RecordingStatus = "stored"
	// StatusStale means a newer protocol revision is already stored and the
	// upload changed nothing.
	StatusStale RecordingStatus = "stale"
	// StatusExpired means retention trimmed the recording's transcript and the
	// upload changed nothing.
	StatusExpired RecordingStatus = "expired"
)

// WriteOutcome is the strong result of every document write.
type WriteOutcome = wire.WriteOutcome

// AppendDayRequest is one all-day recording chunk append.
type AppendDayRequest = wire.AppendDayRequest

// RenameRequest renames a recording from the owner's web/client edit.
type RenameRequest = wire.RenameRequest

// StopRequest closes a meeting recording from the hub stop path.
type StopRequest = wire.StopRequest

// PhotoInput is one photo to add. It reuses the materialalgo upload shape.
type PhotoInput = materialalgo.PhotoUpload

// PhotoUpdate is the editable subset of a stored photo.
type PhotoUpdate = wire.PhotoUpdate

// PhotoOutcome is the result of an add/update/delete.
type PhotoOutcome = wire.PhotoOutcome

// DeleteOutcome reports a deletion.
type DeleteOutcome = wire.DeleteOutcome

// ArtifactInput is one artifact upsert.
type ArtifactInput = materialalgo.ArtifactUpsert

// ArtifactUpdate is the editable metadata subset of a stored artifact.
type ArtifactUpdate = wire.ArtifactUpdate

// ArtifactOutcome is the result of an upsert/update.
type ArtifactOutcome = wire.ArtifactOutcome

// SpeakerRename maps one speaker id to a new display name.
type SpeakerRename = wire.SpeakerRename

// SegmentSpeakerEdit relabels one segment by its position.
type SegmentSpeakerEdit = wire.SegmentSpeakerEdit

// SpeakersRequest applies speaker name and segment relabel edits atomically.
type SpeakersRequest = wire.SpeakersRequest

// SpeakersOutcome reports the speaker edit result.
type SpeakersOutcome = wire.SpeakersOutcome
