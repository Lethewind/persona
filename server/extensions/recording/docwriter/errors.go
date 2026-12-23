package docwriter

import (
	"errors"
	"fmt"

	"github.com/nwverse/persona/sdk/go/kbdoc"
)

// Sentinel failures the Service returns. Callers can errors.Is these without
// depending on the kbdoc error type; validation failures wrap the
// materialalgo sentinels so the legacy error identity is preserved.
var (
	// ErrNotFound reports that the domain record or book does not exist.
	ErrNotFound = errors.New("recording document not found")
	// ErrConflictExhausted reports that the bounded CAS retry budget was
	// spent without a winning commit.
	ErrConflictExhausted = errors.New("recording document conflict retries exhausted")
	// ErrInvalidRequest wraps a request the writer refuses before touching the store.
	ErrInvalidRequest = errors.New("invalid recording write request")
	// ErrIdempotencyConflict reports that one idempotency key was reused with a
	// different request.
	ErrIdempotencyConflict = errors.New("idempotency key reused with a different request")
	// ErrBadTitle reports a rename title that is empty-invalid or too long.
	ErrBadTitle = errors.New("invalid recording title")
	// ErrTranscriptExpired reports an operation refused because retention
	// trimmed the recording's transcript.
	ErrTranscriptExpired = errors.New("recording transcript has expired")
	// ErrNotMeeting reports a meeting-only operation on another kind.
	ErrNotMeeting = errors.New("this recording is not a meeting")
	// ErrPhotoDeleted reports an operation on a photo the owner deleted.
	ErrPhotoDeleted = errors.New("this photo was deleted")
	// ErrPhotosFull reports the photo book reached its cap.
	ErrPhotosFull = errors.New("this meeting has as many photos as it can keep")
	// ErrOpIDReused reports a client id reused with different content.
	ErrOpIDReused = errors.New("this id was used for another photo")
	// ErrArtifactsFull reports the artifact book reached its cap.
	ErrArtifactsFull = errors.New("this meeting has as many shared artifacts as it can keep")
	// ErrArtifactNotFound reports no artifact of the number.
	ErrArtifactNotFound = errors.New("no such artifact")
)

// validationError builds an ErrInvalidRequest wrapping the algorithm sentinel
// so errors.Is(err, materialalgo.ErrBadUpload/ErrBadPhoto/ErrBadArtifact) holds.
func validationError(algoSentinel error, format string, args ...any) error {
	msg := fmt.Sprintf(format, args...)
	if algoSentinel != nil {
		return fmt.Errorf("%w: %w: %s", ErrInvalidRequest, algoSentinel, msg)
	}
	return fmt.Errorf("%w: %s", ErrInvalidRequest, msg)
}

// conflictField returns the kbdoc error field for a CodeConflict, "" otherwise.
func conflictField(err error) string {
	var ke *kbdoc.Error
	if errors.As(err, &ke) && ke.Code == kbdoc.CodeConflict {
		return ke.Field
	}
	return ""
}

// isCASConflict reports whether err is a base/book revision CAS conflict that
// a re-read and recompute can resolve. An idempotency-key conflict is a real
// caller error and must not be retried.
func isCASConflict(err error) bool {
	if kbdoc.ErrorCodeOf(err) != kbdoc.CodeConflict {
		return false
	}
	return conflictField(err) != "idempotency_key"
}

// isNotFound reports a genuinely missing domain/book/part. A tombstone can
// carry the same kbdoc CodeNotFound for compatibility, so deletion is excluded
// before callers apply create-from-empty missing logic.
func isNotFound(err error) bool {
	return !IsRecordingDeleted(err) && kbdoc.ErrorCodeOf(err) == kbdoc.CodeNotFound
}

// asKBDocError exposes the underlying kbdoc error when present.
func asKBDocError(err error) *kbdoc.Error {
	var ke *kbdoc.Error
	if errors.As(err, &ke) {
		return ke
	}
	return nil
}
