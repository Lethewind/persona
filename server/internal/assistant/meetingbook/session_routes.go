package meetingbook

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/kbdoc"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

const recordingKBDocBodyMost = 16 << 20

// RecordingSessionPrefix is the authenticated Manager session-UDS subtree owned by these routes. The Hub never
// serves this prefix and the extension reaches it only through its per-run session grant.
const RecordingSessionPrefix = "/recording/kbdoc/"

type sessionRouteHost struct {
	store func(context.Context) (recordingwire.KBDocStore, error)
	core  func(context.Context) (any, error)
}

// NewSessionHandler builds the recording document handler. The caller supplies current-engine resolvers and the
// Manager wraps the returned handler with Unix-socket bearer authentication.
func NewSessionHandler(store func(context.Context) (recordingwire.KBDocStore, error),
	core func(context.Context) (any, error)) http.Handler {
	mux := http.NewServeMux()
	h := &sessionRouteHost{store: store, core: core}
	h.registerRecordingKBDocRoutes(mux)
	return mux
}

func (b *sessionRouteHost) recordingKBDocStore(ctx context.Context) (recordingwire.KBDocStore, error) {
	if b.store == nil {
		return nil, &kbdoc.Error{Code: kbdoc.CodeUnavailable, Message: "recording document transport is not configured"}
	}
	return b.store(ctx)
}

func (b *sessionRouteHost) recordingCore(ctx context.Context) (any, error) {
	if b.core == nil {
		return nil, &kbdoc.Error{Code: kbdoc.CodeUnavailable, Message: "recording file transport is not configured"}
	}
	return b.core(ctx)
}

func decodeRecordingKBDocRequest(w http.ResponseWriter, r *http.Request, dst any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, recordingKBDocBodyMost+1)
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(dst); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeDomainBridgeError(w, http.StatusRequestEntityTooLarge, "body_too_large", "recording document request exceeds the transport limit")
		} else {
			writeDomainBridgeError(w, http.StatusBadRequest, "invalid_request", "invalid JSON recording document request")
		}
		return false
	}
	var extra json.RawMessage
	if err := dec.Decode(&extra); err != io.EOF {
		writeDomainBridgeError(w, http.StatusBadRequest, "invalid_request", "one JSON value per request")
		return false
	}
	return true
}

// serveRecordingKBDoc shares method/auth/body/error handling across the eight thin method forwarders.
func serveRecordingKBDoc[Req, Out any](b *sessionRouteHost, w http.ResponseWriter, r *http.Request,
	invoke func(context.Context, recordingwire.KBDocStore, Req) (Out, error)) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}
	var req Req
	if !decodeRecordingKBDocRequest(w, r, &req) {
		return
	}
	store, err := b.recordingKBDocStore(r.Context())
	if err != nil {
		writeRecordingKBDocError(w, err)
		return
	}
	out, err := invoke(r.Context(), store, req)
	if err != nil {
		writeRecordingKBDocError(w, err)
		return
	}
	writeSessionResult(w, http.StatusOK, out)
}

type recordingKBUpdateBookRequest struct {
	DomainID kbdoc.DomainID  `json:"domain_id"`
	Patch    kbdoc.BookPatch `json:"patch"`
}

type recordingKBPutAssetRequest struct {
	DomainID kbdoc.DomainID `json:"domain_id"`
	Asset    kbdoc.AssetPut `json:"asset"`
}

type recordingKBGetAssetRequest struct {
	DomainID kbdoc.DomainID `json:"domain_id"`
	AssetID  kbdoc.AssetID  `json:"asset_id"`
	Offset   int64          `json:"offset"`
	Max      int64          `json:"max"`
}

type recordingKBReadSnapshotRequest struct {
	DomainID kbdoc.DomainID  `json:"domain_id"`
	Parts    []kbdoc.DocKind `json:"parts,omitempty"`
}

type recordingKBReadPartRequest struct {
	DomainID kbdoc.DomainID `json:"domain_id"`
	Kind     kbdoc.DocKind  `json:"kind"`
}

type recordingKBReadBookRequest struct {
	DomainID kbdoc.DomainID `json:"domain_id"`
	Book     kbdoc.BookName `json:"book"`
}

type recordingKBUpdateBookResponse struct {
	Revision int64 `json:"revision"`
}

func (b *sessionRouteHost) registerRecordingKBDocRoutes(mux *http.ServeMux) {
	mux.HandleFunc("/recording/kbdoc/commit", func(w http.ResponseWriter, r *http.Request) {
		// The auxiliary changes ride beside the ordinary commit fields on the private transport only; the public
		// kbdoc.Commit contract is unchanged. Only a Core adapter that understands the closed SpeakerTurns kind is
		// offered this extended request.
		var envelope struct {
			kbdoc.Commit
			Aux []kb.AuxChange `json:"aux,omitempty"`
		}
		if !decodeRecordingKBDocRequest(w, r, &envelope) {
			return
		}
		if !requireMethod(w, r, http.MethodPost) {
			return
		}
		store, err := b.recordingKBDocStore(r.Context())
		if err != nil {
			writeRecordingKBDocError(w, err)
			return
		}
		var receipt kbdoc.CommitReceipt
		if len(envelope.Aux) > 0 {
			type auxCommitter interface {
				CommitWithAux(context.Context, kbdoc.Commit, []kb.AuxChange) (kbdoc.CommitReceipt, error)
			}
			committer, ok := store.(auxCommitter)
			if !ok {
				writeRecordingKBDocError(w, &kbdoc.Error{Code: kbdoc.CodeUnavailable, Message: "auxiliary document commit is not supported by this knowledge base"})
				return
			}
			receipt, err = committer.CommitWithAux(r.Context(), envelope.Commit, envelope.Aux)
		} else {
			for i, asset := range envelope.Assets {
				if len(asset.Data) > kbdoc.MaxAssetBytes {
					writeRecordingKBDocError(w, &kbdoc.Error{Code: kbdoc.CodeInvalidParams,
						Field: "assets[" + fmt.Sprintf("%d", i) + "].data", Message: "exceeds the 1 MiB asset limit"})
					return
				}
			}
			receipt, err = store.Commit(r.Context(), envelope.Commit)
		}
		if err != nil {
			writeRecordingKBDocError(w, err)
			return
		}
		writeSessionResult(w, http.StatusOK, receipt)
	})
	mux.HandleFunc("/recording/kbdoc/update-book", func(w http.ResponseWriter, r *http.Request) {
		serveRecordingKBDoc(b, w, r, func(ctx context.Context, store recordingwire.KBDocStore, req recordingKBUpdateBookRequest) (recordingKBUpdateBookResponse, error) {
			revision, err := store.UpdateBook(ctx, req.DomainID, req.Patch)
			return recordingKBUpdateBookResponse{Revision: revision}, err
		})
	})
	mux.HandleFunc("/recording/kbdoc/put-asset", func(w http.ResponseWriter, r *http.Request) {
		serveRecordingKBDoc(b, w, r, func(ctx context.Context, store recordingwire.KBDocStore, req recordingKBPutAssetRequest) (kbdoc.AssetRef, error) {
			if len(req.Asset.Data) > kbdoc.MaxAssetBytes {
				return kbdoc.AssetRef{}, &kbdoc.Error{Code: kbdoc.CodeInvalidParams, Field: "data", Message: "exceeds the 1 MiB asset limit"}
			}
			return store.PutAsset(ctx, req.DomainID, req.Asset)
		})
	})
	mux.HandleFunc("/recording/kbdoc/get-asset", func(w http.ResponseWriter, r *http.Request) {
		serveRecordingKBDoc(b, w, r, func(ctx context.Context, store recordingwire.KBDocStore, req recordingKBGetAssetRequest) (kbdoc.AssetChunk, error) {
			return store.GetAsset(ctx, req.DomainID, req.AssetID, req.Offset, req.Max)
		})
	})
	mux.HandleFunc("/recording/kbdoc/read-snapshot", func(w http.ResponseWriter, r *http.Request) {
		serveRecordingKBDoc(b, w, r, func(ctx context.Context, store recordingwire.KBDocStore, req recordingKBReadSnapshotRequest) (kbdoc.Snapshot, error) {
			return store.ReadSnapshot(ctx, req.DomainID, req.Parts...)
		})
	})
	mux.HandleFunc("/recording/kbdoc/read-part", func(w http.ResponseWriter, r *http.Request) {
		serveRecordingKBDoc(b, w, r, func(ctx context.Context, store recordingwire.KBDocStore, req recordingKBReadPartRequest) (kbdoc.DocPart, error) {
			return store.ReadPart(ctx, req.DomainID, req.Kind)
		})
	})
	mux.HandleFunc("/recording/kbdoc/read-book", func(w http.ResponseWriter, r *http.Request) {
		serveRecordingKBDoc(b, w, r, func(ctx context.Context, store recordingwire.KBDocStore, req recordingKBReadBookRequest) (kbdoc.BookPatch, error) {
			return store.ReadBook(ctx, req.DomainID, req.Book)
		})
	})
	mux.HandleFunc("/recording/kbdoc/list", func(w http.ResponseWriter, r *http.Request) {
		serveRecordingKBDoc(b, w, r, func(ctx context.Context, store recordingwire.KBDocStore, req kbdoc.ListQuery) (kbdoc.ListPage, error) {
			return store.List(ctx, req)
		})
	})
	mux.HandleFunc("/recording/kbdoc/aux/read", b.handleRecordingAuxRead)
	mux.HandleFunc("/recording/kbdoc/aux/write", b.handleRecordingAuxWrite)
	mux.HandleFunc("/recording/kbdoc/day-audio/read", b.handleRecordingDayAudioRead)
	mux.HandleFunc("/recording/kbdoc/day-audio/seal", b.handleRecordingDayAudioSeal)
	mux.HandleFunc("/recording/kbdoc/day-audio/ack", b.handleRecordingDayAudioAck)
}

type recordingKBDocErrorWire struct {
	Error   kbdoc.ErrorCode `json:"error"`
	Message string          `json:"message"`
	Field   string          `json:"field,omitempty"`
}

func writeRecordingKBDocError(w http.ResponseWriter, err error) {
	// A tombstone is more specific than the kbdoc CodeNotFound carried by the
	// same error. Classify it before the ordinary code switch so deletion never
	// collapses into a creatable missing record.
	if errors.Is(err, kb.ErrRecordingDeleted) {
		writeDomainBridgeError(w, http.StatusGone, "recording_deleted", "recording was deleted")
		return
	}
	code := kbdoc.ErrorCodeOf(err)
	status := http.StatusServiceUnavailable
	message := "knowledge base is unavailable"
	switch code {
	case kbdoc.CodeInvalidParams:
		status = http.StatusBadRequest
		message = "invalid recording document request"
	case kbdoc.CodeNotFound:
		status = http.StatusNotFound
		message = "recording document was not found"
	case kbdoc.CodeConflict:
		status = http.StatusConflict
		message = "recording document revision or idempotency key conflicts"
	case kbdoc.CodeUnavailable:
		status = http.StatusServiceUnavailable
		message = "knowledge base is read-only or unavailable"
	default:
		code = kbdoc.CodeUnavailable
	}
	field := ""
	var docErr *kbdoc.Error
	if errors.As(err, &docErr) && code == kbdoc.CodeInvalidParams {
		field = docErr.Field
		if docErr.Message != "" {
			message = docErr.Message
		}
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(recordingKBDocErrorWire{Error: code, Message: message, Field: field})
}

const recordingAuxMost = 16 << 20

func recordingAuxFile(raw string) (recordingwire.File, bool) {
	switch recordingwire.File(raw) {
	case recordingwire.FileLive, recordingwire.FileHubSegments, recordingwire.FileSpeakerTurns:
		return recordingwire.File(raw), true
	default:
		return "", false
	}
}

type recordingAuxReadRequest struct {
	DomainID string `json:"domain_id"`
	File     string `json:"file"`
}

type recordingAuxReadResponse struct {
	Found  bool   `json:"found"`
	Data   []byte `json:"data,omitempty"`
	SHA256 string `json:"sha256,omitempty"`
}

type recordingAuxWriteRequest struct {
	DomainID    string `json:"domain_id"`
	File        string `json:"file"`
	Data        []byte `json:"data"`
	ExpectedSHA string `json:"expected_sha256,omitempty"`
	CreateOnly  bool   `json:"create_only,omitempty"`
}

type recordingAuxWriteResponse struct {
	SHA256 string `json:"sha256"`
	Bytes  int    `json:"bytes"`
}

func recordingAuxIDAndFile(rawID, rawFile string) (recordingwire.ID, recordingwire.File, error) {
	id, ok := recordingwire.ParseID(rawID)
	if !ok {
		return "", "", &kbdoc.Error{Code: kbdoc.CodeInvalidParams, Field: "domain_id", Message: "must be a recording id"}
	}
	file, ok := recordingAuxFile(rawFile)
	if !ok {
		return "", "", &kbdoc.Error{Code: kbdoc.CodeInvalidParams, Field: "file", Message: "must be live.json, hub_segments.json or speaker_turns.json"}
	}
	return id, file, nil
}

type recordingAuxCore interface {
	Recording(id recordingwire.ID) (*recordingwire.Recording, bool)
	Tombstoned(id recordingwire.ID) bool
	ReadOnly() bool
	Path(id recordingwire.ID, file recordingwire.File) string
	Locks() recordingwire.Locks
	WriteDurable(path string, data []byte) error
	Notify(id recordingwire.ID, what recordingwire.Change)
	MeetingChanged(id recordingwire.ID, parts []recordingwire.MeetingPart)
}

type recordingDayAudioCore interface {
	kb.DayAudioStateCore
	Now() time.Time
}

// recordingAuxExists resolves the recording before an auxiliary-file operation.
// A tombstone stays a deletion error; only a genuinely absent record becomes
// the ordinary kbdoc not-found classification.
func recordingAuxExists(core recordingAuxCore, id recordingwire.ID) error {
	if core.Tombstoned(id) {
		return recordingwire.ErrRecordingDeleted
	}
	if _, ok := core.Recording(id); !ok {
		return &kbdoc.Error{Code: kbdoc.CodeNotFound, Field: "domain_id", Message: "recording was not found"}
	}
	return nil
}

func recordingFileSHA(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// recordingAuxWriteAuthorityLocked repeats the persistent retention checks after taking Files. Trim and delete
// publish their state before waiting for this lock, so a writer that passed the earlier existence check cannot
// recreate a transcript file afterwards. The caller holds Files.
func recordingAuxWriteAuthorityLocked(core recordingAuxCore, id recordingwire.ID) error {
	if core.Tombstoned(id) {
		return recordingwire.ErrRecordingDeleted
	}
	raw, err := os.ReadFile(core.Path(id, recordingwire.FileMeta))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var meta struct {
		TrimmedAt *time.Time `json:"trimmed_at"`
	}
	// Match the audio writer's tolerant handling of a damaged meta document.
	if json.Unmarshal(raw, &meta) == nil && meta.TrimmedAt != nil {
		return recordingwire.ErrTranscriptExpired
	}
	return nil
}

func (b *sessionRouteHost) handleRecordingAuxRead(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}
	var req recordingAuxReadRequest
	if !decodeRecordingKBDocRequest(w, r, &req) {
		return
	}
	id, file, err := recordingAuxIDAndFile(req.DomainID, req.File)
	if err != nil {
		writeRecordingKBDocError(w, err)
		return
	}
	rawCore, err := b.recordingCore(r.Context())
	if err != nil {
		writeRecordingKBDocError(w, err)
		return
	}
	core, ok := rawCore.(recordingAuxCore)
	if !ok {
		writeRecordingKBDocError(w, &kbdoc.Error{Code: kbdoc.CodeUnavailable, Message: "current knowledge base does not support recording files"})
		return
	}
	if err := recordingAuxExists(core, id); err != nil {
		writeRecordingKBDocError(w, err)
		return
	}
	locks := core.Locks()
	locks.FilesRead.Lock()
	defer locks.FilesRead.Unlock()
	// Delete publishes its tombstone before waiting for the files lock. Recheck
	// after acquiring the read side so a delete that raced the first lookup is
	// still reported as gone, never as a missing optional file.
	if core.Tombstoned(id) {
		writeRecordingKBDocError(w, recordingwire.ErrRecordingDeleted)
		return
	}
	f, err := os.Open(core.Path(id, file))
	if errors.Is(err, os.ErrNotExist) {
		writeSessionResult(w, http.StatusOK, recordingAuxReadResponse{})
		return
	}
	if err != nil {
		writeRecordingKBDocError(w, &kbdoc.Error{Code: kbdoc.CodeUnavailable, Message: "recording file cannot be read"})
		return
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, recordingAuxMost+1))
	if err != nil || len(data) > recordingAuxMost {
		writeRecordingKBDocError(w, &kbdoc.Error{Code: kbdoc.CodeUnavailable, Message: "recording file cannot be read within the transport limit"})
		return
	}
	writeSessionResult(w, http.StatusOK, recordingAuxReadResponse{Found: true, Data: data, SHA256: recordingFileSHA(data)})
}

func (b *sessionRouteHost) handleRecordingAuxWrite(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}
	var req recordingAuxWriteRequest
	if !decodeRecordingKBDocRequest(w, r, &req) {
		return
	}
	id, file, err := recordingAuxIDAndFile(req.DomainID, req.File)
	if err != nil {
		writeRecordingKBDocError(w, err)
		return
	}
	if len(req.Data) > recordingAuxMost {
		writeRecordingKBDocError(w, &kbdoc.Error{Code: kbdoc.CodeInvalidParams, Field: "data", Message: "exceeds the recording-file transport limit"})
		return
	}
	rawCore, err := b.recordingCore(r.Context())
	if err != nil {
		writeRecordingKBDocError(w, err)
		return
	}
	core, ok := rawCore.(recordingAuxCore)
	if !ok {
		writeRecordingKBDocError(w, &kbdoc.Error{Code: kbdoc.CodeUnavailable, Message: "current knowledge base does not support recording files"})
		return
	}
	if core.ReadOnly() {
		writeRecordingKBDocError(w, &kbdoc.Error{Code: kbdoc.CodeUnavailable, Message: "knowledge base is read-only"})
		return
	}
	if err := recordingAuxExists(core, id); err != nil {
		writeRecordingKBDocError(w, err)
		return
	}
	locks := core.Locks()
	locks.Files.Lock()
	if err := recordingAuxWriteAuthorityLocked(core, id); err != nil {
		locks.Files.Unlock()
		switch {
		case errors.Is(err, recordingwire.ErrRecordingDeleted):
			writeRecordingKBDocError(w, err)
		case errors.Is(err, recordingwire.ErrTranscriptExpired):
			writeRecordingKBDocError(w, &kbdoc.Error{Code: kbdoc.CodeConflict, Field: "domain_id", Message: "recording transcript has expired"})
		default:
			writeRecordingKBDocError(w, &kbdoc.Error{Code: kbdoc.CodeUnavailable, Message: "recording retention state cannot be read"})
		}
		return
	}
	path := core.Path(id, file)
	current, readErr := os.ReadFile(path)
	if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
		locks.Files.Unlock()
		writeRecordingKBDocError(w, &kbdoc.Error{Code: kbdoc.CodeUnavailable, Message: "recording file cannot be read for compare-and-swap"})
		return
	}
	exists := readErr == nil
	if req.CreateOnly && exists {
		locks.Files.Unlock()
		writeRecordingKBDocError(w, &kbdoc.Error{Code: kbdoc.CodeConflict, Field: "create_only", Message: "recording file already exists"})
		return
	}
	if req.ExpectedSHA != "" {
		if !exists || !strings.EqualFold(req.ExpectedSHA, recordingFileSHA(current)) {
			locks.Files.Unlock()
			writeRecordingKBDocError(w, &kbdoc.Error{Code: kbdoc.CodeConflict, Field: "expected_sha256", Message: "recording file changed since the caller read it"})
			return
		}
	}
	if err := core.WriteDurable(path, req.Data); err != nil {
		locks.Files.Unlock()
		writeRecordingKBDocError(w, &kbdoc.Error{Code: kbdoc.CodeUnavailable, Message: "recording file was not durably written"})
		return
	}
	locks.Files.Unlock()
	parts := []recordingwire.MeetingPart{recordingwire.MeetingPartLines}
	switch file {
	case recordingwire.FileHubSegments:
		core.Notify(id, recordingwire.ChangeMessages)
		parts = []recordingwire.MeetingPart{recordingwire.MeetingPartTranscription}
	case recordingwire.FileSpeakerTurns:
		parts = []recordingwire.MeetingPart{recordingwire.MeetingPartSpeakers}
	}
	core.MeetingChanged(id, parts)
	writeSessionResult(w, http.StatusOK, recordingAuxWriteResponse{SHA256: recordingFileSHA(req.Data), Bytes: len(req.Data)})
}

type recordingDayAudioRequest struct {
	DomainID string       `json:"domain_id"`
	Held     [][2]float64 `json:"held,omitempty"`
}

type recordingDayAudioMetaWire struct {
	Until          time.Time `json:"until,omitzero"`
	UploadComplete bool      `json:"upload_complete"`
	SealedAt       time.Time `json:"sealed_at,omitzero"`
}

func recordingDayAudioMeta(meta recordingwire.AudioStagingMeta) recordingDayAudioMetaWire {
	return recordingDayAudioMetaWire{Until: meta.Until, UploadComplete: meta.UploadComplete, SealedAt: meta.SealedAt}
}

type recordingDayAudioSealResponse struct {
	Held    [][2]float64              `json:"held"`
	Meta    recordingDayAudioMetaWire `json:"meta"`
	Changed bool                      `json:"changed"`
}

func (b *sessionRouteHost) recordingDayAudio(w http.ResponseWriter, r *http.Request) (recordingDayAudioCore, kb.DayAudioStateCore, recordingwire.ID, recordingDayAudioRequest, bool) {
	if !requireMethod(w, r, http.MethodPost) {
		return nil, nil, "", recordingDayAudioRequest{}, false
	}
	var req recordingDayAudioRequest
	if !decodeRecordingKBDocRequest(w, r, &req) {
		return nil, nil, "", recordingDayAudioRequest{}, false
	}
	id, ok := recordingwire.ParseID(req.DomainID)
	if !ok {
		writeRecordingKBDocError(w, &kbdoc.Error{Code: kbdoc.CodeInvalidParams, Field: "domain_id", Message: "must be a recording id"})
		return nil, nil, "", recordingDayAudioRequest{}, false
	}
	rawCore, err := b.recordingCore(r.Context())
	if err != nil {
		writeRecordingKBDocError(w, err)
		return nil, nil, "", recordingDayAudioRequest{}, false
	}
	core, ok := rawCore.(recordingDayAudioCore)
	if !ok {
		writeRecordingKBDocError(w, &kbdoc.Error{Code: kbdoc.CodeUnavailable, Message: "current knowledge base has no day-audio state"})
		return nil, nil, "", recordingDayAudioRequest{}, false
	}
	// The decoded Held payload is returned to the acknowledgement handler; read and seal ignore it.
	return core, core, id, req, true
}

func (b *sessionRouteHost) handleRecordingDayAudioRead(w http.ResponseWriter, r *http.Request) {
	core, dayAudio, id, _, ok := b.recordingDayAudio(w, r)
	if !ok {
		return
	}
	meta, err := dayAudio.ReadDayAudioState(id, core.Now())
	if err != nil {
		writeRecordingDayAudioError(w, err)
		return
	}
	writeSessionResult(w, http.StatusOK, recordingDayAudioMeta(meta))
}

func (b *sessionRouteHost) handleRecordingDayAudioSeal(w http.ResponseWriter, r *http.Request) {
	core, dayAudio, id, _, ok := b.recordingDayAudio(w, r)
	if !ok {
		return
	}
	held, meta, changed, err := dayAudio.SealDayAudioState(id, core.Now())
	if err != nil {
		writeRecordingDayAudioError(w, err)
		return
	}
	writeSessionResult(w, http.StatusOK, recordingDayAudioSealResponse{Held: held, Meta: recordingDayAudioMeta(meta), Changed: changed})
}

func (b *sessionRouteHost) handleRecordingDayAudioAck(w http.ResponseWriter, r *http.Request) {
	core, dayAudio, id, req, ok := b.recordingDayAudio(w, r)
	if !ok {
		return
	}
	if err := dayAudio.AckDayAudioState(id, req.Held, core.Now()); err != nil {
		writeRecordingDayAudioError(w, err)
		return
	}
	writeSessionResult(w, http.StatusOK, sessionOKResponse{OK: true})
}

func writeRecordingDayAudioError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, kb.ErrNotFound):
		writeDomainBridgeError(w, http.StatusNotFound, "not_found", "recording was not found")
	case errors.Is(err, recordingwire.ErrNoDayAudio):
		writeDomainBridgeError(w, http.StatusConflict, "no_day_audio", "recording has no active day-audio window")
	case errors.Is(err, recordingwire.ErrAudioChanged):
		writeDomainBridgeError(w, http.StatusConflict, "audio_changed", "day-audio spans changed since they were read")
	case errors.Is(err, recordingwire.ErrTranscriptionFinal):
		writeDomainBridgeError(w, http.StatusConflict, "final", "day-audio window is already final")
	case errors.Is(err, recordingwire.ErrTranscriptExpired):
		writeDomainBridgeError(w, http.StatusGone, "expired", "recording has expired")
	case errors.Is(err, kb.ErrReadOnly):
		writeDomainBridgeError(w, http.StatusForbidden, "kb_read_only", "knowledge base is read-only")
	default:
		writeDomainBridgeError(w, http.StatusServiceUnavailable, "kb_unavailable", "day-audio state is unavailable")
	}
}

type sessionOKResponse struct {
	OK bool `json:"ok"`
}

func requireMethod(w http.ResponseWriter, r *http.Request, method string) bool {
	if r.Method != method {
		w.Header().Set("Allow", method)
		writeDomainBridgeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "use "+method)
		return false
	}
	return true
}

func writeSessionResult(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func writeDomainBridgeError(w http.ResponseWriter, status int, code, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(struct {
		Error   string `json:"error"`
		Message string `json:"message"`
	}{Error: code, Message: msg})
}
