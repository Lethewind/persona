package kbport

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"time"

	"github.com/nwverse/persona/sdk/go/kbdoc"
	recwire "github.com/nwverse/persona/server/extensions/recording/materialalgo/wire"
)

// Host environment for the authenticated recording KB bridge. The grant is
// the same per-run session bridge token used by sessionport.
const (
	EnvSocket = "PERSONA_SESSION_BRIDGE_SOCKET"
	EnvToken  = "PERSONA_SESSION_BRIDGE_TOKEN"
)

const (
	pathCommit       = "/recording/kbdoc/commit"
	pathUpdateBook   = "/recording/kbdoc/update-book"
	pathPutAsset     = "/recording/kbdoc/put-asset"
	pathGetAsset     = "/recording/kbdoc/get-asset"
	pathReadSnapshot = "/recording/kbdoc/read-snapshot"
	pathReadPart     = "/recording/kbdoc/read-part"
	pathReadBook     = "/recording/kbdoc/read-book"
	pathList         = "/recording/kbdoc/list"
	pathAuxRead      = "/recording/kbdoc/aux/read"
	pathAuxWrite     = "/recording/kbdoc/aux/write"
	pathDayAudioRead = "/recording/kbdoc/day-audio/read"
	pathDayAudioSeal = "/recording/kbdoc/day-audio/seal"
	pathDayAudioAck  = "/recording/kbdoc/day-audio/ack"
	maxRequestBytes  = 16 << 20
	maxResponseBytes = 32 << 20
	defaultDialWait  = 5 * time.Second
	defaultCallWait  = 30 * time.Second
	bridgeHost       = "persona-recording-kb"
)

// ErrConfigMissing means the run was not granted the KB bridge.
var ErrConfigMissing = errors.New("kbport: host did not grant a recording KB bridge socket and token")

// Error is a classified bridge failure. Status is the host HTTP status, or
// zero for a transport/encoding failure. Code and Field retain the host's
// stable classification; Unwrap also exposes the eight kbdoc error codes so
// kbdoc.ErrorCodeOf works unchanged.
type Error struct {
	status  int
	code    string
	field   string
	message string
	cause   error
	docErr  *kbdoc.Error
}

func (e *Error) Error() string {
	switch {
	case e.code != "" && e.field != "":
		return fmt.Sprintf("kbport: %s: %s: %s", e.code, e.field, e.message)
	case e.code != "":
		return fmt.Sprintf("kbport: %s: %s", e.code, e.message)
	case e.cause != nil:
		return "kbport: " + e.cause.Error()
	default:
		return "kbport: request failed"
	}
}

// Unwrap exposes the transport cause or the typed kbdoc classification. A
// bridge-specific failure such as recording_deleted has no kbdoc error, so it
// returns nil rather than a typed-nil error interface.
func (e *Error) Unwrap() error {
	if e == nil {
		return nil
	}
	if e.cause != nil {
		return e.cause
	}
	if e.docErr != nil {
		return e.docErr
	}
	return nil
}

// Status returns the host HTTP status, or zero before an answer.
func (e *Error) Status() int { return e.status }

// Code returns the host's stable error code.
func (e *Error) Code() string { return e.code }

// Field returns the offending request field when supplied.
func (e *Error) Field() string { return e.field }

// Message returns the bridge error message when supplied.
func (e *Error) Message() string { return e.message }

// Deleted reports that the host explicitly classified the failure as a deleted
// recording (tombstone). Status alone, an unrelated "deleted" code or matching
// error text is not enough: those can describe other resources or an ordinary
// missing record.
func (e *Error) Deleted() bool {
	return e != nil && e.status == http.StatusGone && e.code == "recording_deleted"
}

// AsError returns the typed bridge error in err's chain.
func AsError(err error) *Error {
	var target *Error
	if errors.As(err, &target) {
		return target
	}
	return nil
}

// Client speaks the narrow recording KB HTTP protocol over one Unix socket.
// It is safe for concurrent use.
type Client struct {
	token    string
	callWait time.Duration
	http     *http.Client
}

var _ Store = (*Client)(nil)

// NewClient validates the per-run grant and constructs a bridge client.
func NewClient(socketPath, token string) (*Client, error) {
	if socketPath == "" || token == "" {
		return nil, ErrConfigMissing
	}
	dialer := &net.Dialer{Timeout: defaultDialWait}
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return dialer.DialContext(ctx, "unix", socketPath)
		},
	}
	return &Client{
		token:    token,
		callWait: defaultCallWait,
		http:     &http.Client{Transport: transport, Timeout: defaultCallWait},
	}, nil
}

// FromEnv constructs the client from the host-injected run grant.
func FromEnv() (*Client, error) {
	socket, token := os.Getenv(EnvSocket), os.Getenv(EnvToken)
	if socket == "" || token == "" {
		return nil, ErrConfigMissing
	}
	return NewClient(socket, token)
}

// Close releases idle socket connections.
func (c *Client) Close() error {
	c.http.CloseIdleConnections()
	return nil
}

type errorWire struct {
	Error   string `json:"error"`
	Message string `json:"message"`
	Field   string `json:"field"`
}

func (c *Client) call(ctx context.Context, path string, request, response any) error {
	raw, err := json.Marshal(request)
	if err != nil {
		return &Error{cause: err}
	}
	if len(raw) > maxRequestBytes {
		return &kbdoc.Error{Code: kbdoc.CodeInvalidParams, Field: "request", Message: "exceeds the 16 MiB request limit"}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+bridgeHost+path, bytes.NewReader(raw))
	if err != nil {
		return &Error{cause: err}
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Content-Type", "application/json")
	res, err := c.http.Do(req)
	if err != nil {
		return &Error{cause: err}
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(res.Body, 64<<10))
		var wireErr errorWire
		_ = json.Unmarshal(body, &wireErr)
		if wireErr.Error == "" {
			wireErr.Error = string(kbdoc.CodeUnavailable)
			wireErr.Message = "knowledge base bridge returned an unclassified failure"
		}
		typed := &Error{
			status: res.StatusCode, code: wireErr.Error,
			field: wireErr.Field, message: wireErr.Message,
		}
		switch kbdoc.ErrorCode(wireErr.Error) {
		case kbdoc.CodeInvalidParams, kbdoc.CodeNotFound, kbdoc.CodeConflict, kbdoc.CodeUnavailable:
			typed.docErr = &kbdoc.Error{
				Code: kbdoc.ErrorCode(wireErr.Error), Field: wireErr.Field, Message: wireErr.Message,
			}
		}
		return typed
	}
	if response == nil {
		return nil
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, maxResponseBytes+1))
	if err != nil {
		return &Error{cause: err}
	}
	if len(body) > maxResponseBytes {
		return &Error{message: "KB bridge response exceeds 32 MiB", code: string(kbdoc.CodeUnavailable)}
	}
	if err := json.Unmarshal(body, response); err != nil {
		return &Error{cause: fmt.Errorf("decode response: %w", err)}
	}
	return nil
}

// Commit applies one atomic multi-part write group.
func (c *Client) Commit(ctx context.Context, commit kbdoc.Commit) (kbdoc.CommitReceipt, error) {
	for i, asset := range commit.Assets {
		if len(asset.Data) > kbdoc.MaxAssetBytes {
			return kbdoc.CommitReceipt{}, &kbdoc.Error{
				Code: kbdoc.CodeInvalidParams, Field: fmt.Sprintf("assets[%d].data", i),
				Message: "exceeds the 1 MiB asset limit",
			}
		}
	}
	var out kbdoc.CommitReceipt
	err := c.call(ctx, pathCommit, commit, &out)
	return out, err
}

type updateBookRequest struct {
	DomainID kbdoc.DomainID  `json:"domain_id"`
	Patch    kbdoc.BookPatch `json:"patch"`
}

type revisionResponse struct {
	Revision int64 `json:"revision"`
}

// UpdateBook replaces a CAS-managed structured book.
func (c *Client) UpdateBook(ctx context.Context, id kbdoc.DomainID, patch kbdoc.BookPatch) (int64, error) {
	var out revisionResponse
	err := c.call(ctx, pathUpdateBook, updateBookRequest{DomainID: id, Patch: patch}, &out)
	return out.Revision, err
}

type domainAssetRequest struct {
	DomainID kbdoc.DomainID `json:"domain_id"`
	Asset    kbdoc.AssetPut `json:"asset"`
}

// PutAsset stores one bounded asset.
func (c *Client) PutAsset(ctx context.Context, id kbdoc.DomainID, asset kbdoc.AssetPut) (kbdoc.AssetRef, error) {
	if len(asset.Data) > kbdoc.MaxAssetBytes {
		return kbdoc.AssetRef{}, &kbdoc.Error{
			Code: kbdoc.CodeInvalidParams, Field: "data", Message: "exceeds the 1 MiB asset limit",
		}
	}
	var out kbdoc.AssetRef
	err := c.call(ctx, pathPutAsset, domainAssetRequest{DomainID: id, Asset: asset}, &out)
	return out, err
}

type getAssetRequest struct {
	DomainID kbdoc.DomainID `json:"domain_id"`
	AssetID  kbdoc.AssetID  `json:"asset_id"`
	Offset   int64          `json:"offset"`
	Max      int64          `json:"max"`
}

// GetAsset reads one byte slice of an asset.
func (c *Client) GetAsset(ctx context.Context, id kbdoc.DomainID, assetID kbdoc.AssetID, offset, max int64) (kbdoc.AssetChunk, error) {
	var out kbdoc.AssetChunk
	err := c.call(ctx, pathGetAsset, getAssetRequest{
		DomainID: id, AssetID: assetID, Offset: offset, Max: max,
	}, &out)
	return out, err
}

type readSnapshotRequest struct {
	DomainID kbdoc.DomainID  `json:"domain_id"`
	Parts    []kbdoc.DocKind `json:"parts,omitempty"`
}

// ReadSnapshot reads selected document parts, books and asset metadata.
func (c *Client) ReadSnapshot(ctx context.Context, id kbdoc.DomainID, parts ...kbdoc.DocKind) (kbdoc.Snapshot, error) {
	var out kbdoc.Snapshot
	err := c.call(ctx, pathReadSnapshot, readSnapshotRequest{DomainID: id, Parts: parts}, &out)
	return out, err
}

type readPartRequest struct {
	DomainID kbdoc.DomainID `json:"domain_id"`
	Kind     kbdoc.DocKind  `json:"kind"`
}

// ReadPart reads one document part.
func (c *Client) ReadPart(ctx context.Context, id kbdoc.DomainID, kind kbdoc.DocKind) (kbdoc.DocPart, error) {
	var out kbdoc.DocPart
	err := c.call(ctx, pathReadPart, readPartRequest{DomainID: id, Kind: kind}, &out)
	return out, err
}

type readBookRequest struct {
	DomainID kbdoc.DomainID `json:"domain_id"`
	Book     kbdoc.BookName `json:"book"`
}

// ReadBook reads one CAS-managed book.
func (c *Client) ReadBook(ctx context.Context, id kbdoc.DomainID, book kbdoc.BookName) (kbdoc.BookPatch, error) {
	var out kbdoc.BookPatch
	err := c.call(ctx, pathReadBook, readBookRequest{DomainID: id, Book: book}, &out)
	return out, err
}

// List pages through recording domain records.
func (c *Client) List(ctx context.Context, query kbdoc.ListQuery) (kbdoc.ListPage, error) {
	var out kbdoc.ListPage
	err := c.call(ctx, pathList, query, &out)
	return out, err
}

type auxRequest struct {
	DomainID string `json:"domain_id"`
	File     string `json:"file"`
}

type auxReadResponse struct {
	Found  bool   `json:"found"`
	Data   []byte `json:"data,omitempty"`
	SHA256 string `json:"sha256,omitempty"`
}

// AuxRead reads live.json, hub_segments.json or speaker_turns.json. Found is
// false for a missing optional file; a missing or deleted recording is an
// error.
func (c *Client) AuxRead(ctx context.Context, id, file string) (bool, []byte, string, error) {
	var out auxReadResponse
	err := c.call(ctx, pathAuxRead, auxRequest{DomainID: id, File: file}, &out)
	return out.Found, out.Data, out.SHA256, err
}

type auxWriteRequest struct {
	DomainID    string `json:"domain_id"`
	File        string `json:"file"`
	Data        []byte `json:"data"`
	ExpectedSHA string `json:"expected_sha256,omitempty"`
	CreateOnly  bool   `json:"create_only,omitempty"`
}

// AuxWrite replaces one auxiliary recording file under optional SHA-256 CAS
// or create-only protection.
func (c *Client) AuxWrite(ctx context.Context, id, file string, data []byte, expectedSHA string, createOnly bool) (string, int, error) {
	if len(data) > maxRequestBytes {
		return "", 0, &kbdoc.Error{Code: kbdoc.CodeInvalidParams, Field: "data", Message: "exceeds the 16 MiB request limit"}
	}
	var out struct {
		SHA256 string `json:"sha256"`
		Bytes  int    `json:"bytes"`
	}
	err := c.call(ctx, pathAuxWrite, auxWriteRequest{
		DomainID: id, File: file, Data: data, ExpectedSHA: expectedSHA, CreateOnly: createOnly,
	}, &out)
	return out.SHA256, out.Bytes, err
}

// DayAudioMeta is the staging state returned by day-audio/read.
// DayAudioMeta and DayAudioSealResult are wire contracts; the aliases keep the
// KB client's public return types stable without declaring domain records in
// this transport package.
type DayAudioMeta = recwire.DayAudioMeta
type DayAudioSealResult = recwire.DayAudioSealResult

type dayAudioRequest struct {
	DomainID string       `json:"domain_id"`
	Held     [][2]float64 `json:"held,omitempty"`
}

// DayAudioRead reads one recording's day-audio staging state.
func (c *Client) DayAudioRead(ctx context.Context, id string) (DayAudioMeta, error) {
	var out DayAudioMeta
	err := c.call(ctx, pathDayAudioRead, dayAudioRequest{DomainID: id}, &out)
	return out, err
}

// DayAudioSeal seals the current day-audio spans.
func (c *Client) DayAudioSeal(ctx context.Context, id string) (DayAudioSealResult, error) {
	var out DayAudioSealResult
	err := c.call(ctx, pathDayAudioSeal, dayAudioRequest{DomainID: id}, &out)
	return out, err
}

// DayAudioAck acknowledges the held spans after their upload.
func (c *Client) DayAudioAck(ctx context.Context, id string, held [][2]float64) error {
	var out struct {
		OK bool `json:"ok"`
	}
	return c.call(ctx, pathDayAudioAck, dayAudioRequest{DomainID: id, Held: held}, &out)
}

// AuxKind and AuxMode are the closed set of host-owned auxiliary documents a
// recording commit may change in the same journaled group as its documents.
const (
	AuxKindSpeakerTurns = "speaker_turns"
	AuxModeReplace      = "replace"
	AuxModeRemove       = "remove"
)

// auxChange is one compare-and-swap change to a host-owned auxiliary document.
// ExpectedDigest is the lowercase SHA-256 hex of the current file (empty means
// the file must be absent). Bytes carries the replacement content and must be
// empty for AuxModeRemove.
type auxChange struct {
	Kind           string `json:"kind"`
	Mode           string `json:"mode"`
	ExpectedDigest string `json:"expected_digest,omitempty"`
	Bytes          []byte `json:"bytes,omitempty"`
}

// AuxChange is the exported alias of one auxiliary document CAS change.
type AuxChange = auxChange

// AuxCommitter is the optional extended commit capability. *Client implements
// it; the host's private commit route applies AuxChange entries in the same
// journaled group as the public kbdoc.Commit fields.
type AuxCommitter interface {
	CommitWithAux(ctx context.Context, commit kbdoc.Commit, aux []AuxChange) (kbdoc.CommitReceipt, error)
}

var _ AuxCommitter = (*Client)(nil)

// CommitWithAux applies one atomic document commit group together with
// host-owned auxiliary document changes. Only speaker_turns replace/remove is
// accepted by the host in this wave.
func (c *Client) CommitWithAux(ctx context.Context, commit kbdoc.Commit, aux []AuxChange) (kbdoc.CommitReceipt, error) {
	for i, asset := range commit.Assets {
		if len(asset.Data) > kbdoc.MaxAssetBytes {
			return kbdoc.CommitReceipt{}, &kbdoc.Error{
				Code: kbdoc.CodeInvalidParams, Field: fmt.Sprintf("assets[%d].data", i),
				Message: "exceeds the 1 MiB asset limit",
			}
		}
	}
	if len(aux) == 0 {
		return c.Commit(ctx, commit)
	}
	envelope := struct {
		kbdoc.Commit
		Aux []AuxChange `json:"aux,omitempty"`
	}{Commit: commit, Aux: aux}
	var out kbdoc.CommitReceipt
	err := c.call(ctx, pathCommit, envelope, &out)
	return out, err
}
