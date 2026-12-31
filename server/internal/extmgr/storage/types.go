// Package storage implements the manager-owned logical data contract. The guest
// receives declared keys and opaque handles, never files, SQL or new network rights.
package storage

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/extension"
)

const (
	Version         = 1
	ValueMost       = 64 << 10
	ChunkMost       = 64 << 10
	DataMost        = 8 << 20
	DocumentMost    = 12 << 20 // encoded data and bounded metadata, never an RPC frame
	EntriesMost     = 256
	JobsMost        = 128
	BlobsMost       = 32
	ReceiptsMost    = 256
	OperationsMost  = 32
	RequestMost     = 256 << 10
	ReceiptLifetime = 5 * time.Minute
	ClockSkew       = 5 * time.Second
	LeaseMost       = 60 * time.Second
)

var (
	ErrDenied      = extension.ErrStorageDenied
	ErrInvalid     = errors.New("invalid storage request")
	ErrConflict    = errors.New("storage revision or request conflict")
	ErrNotFound    = errors.New("storage item not found")
	ErrQuota       = extension.ErrStorageQuota
	ErrExpired     = errors.New("storage request expired")
	ErrStale       = extension.ErrStorageScope
	ErrCorrupt     = errors.New("stored extension data is invalid")
	ErrUnknown     = errors.New("storage commit outcome is unknown")
	ErrUnavailable = errors.New("storage is unavailable")
	ErrBusy        = errors.New("extension storage concurrency limit reached")
)

// Scope is derived by the trusted manager, never accepted from source params.
// InstalledAt is the actual persisted installation epoch; Run is an opaque
// host-created identity for one process attempt, including initialization.
type Scope = extension.StorageScope

type Entry struct {
	Revision string `json:"revision"`
	Data     string `json:"data"`
}

type Job struct {
	ID         string `json:"id"`
	Dedup      string `json:"dedup"`
	Data       string `json:"data"`
	State      string `json:"state"`
	NotBefore  int64  `json:"not_before"`
	Attempts   int    `json:"attempts"`
	Lease      string `json:"lease,omitempty"`
	LeaseUntil int64  `json:"lease_until,omitempty"`
	Run        string `json:"run,omitempty"`
}

type Blob struct {
	Key      string   `json:"key"`
	Chunks   []string `json:"chunks"`
	Bytes    int      `json:"bytes"`
	Complete bool     `json:"complete"`
}

type Receipt struct {
	Fingerprint string          `json:"fingerprint"`
	Result      json.RawMessage `json:"result"`
}

type State struct {
	Version  int                        `json:"version"`
	Entries  map[string]Entry           `json:"entries"`
	Queues   map[string]map[string]*Job `json:"queues"`
	Blobs    map[string]*Blob           `json:"blobs"`
	Receipts map[string]Receipt         `json:"receipts"`
}

func InitialState() json.RawMessage {
	raw, _ := json.Marshal(NewState())
	return raw
}

func ReconnectOption(manager string) extension.RegistryOption {
	return extension.WithStorageReconnect(manager, InitialState(), RestoreState)
}

func NewState() State {
	return State{Version: Version, Entries: map[string]Entry{}, Queues: map[string]map[string]*Job{}, Blobs: map[string]*Blob{}, Receipts: map[string]Receipt{}}
}

func decodeData(value string, most int) ([]byte, error) {
	// Not nil, so that an empty value stays an empty slice.
	return decodeOver([]byte{}, value, most)
}

// decodeOver is decodeData writing over buf, for a caller that reads only the length.
func decodeOver(buf []byte, value string, most int) ([]byte, error) {
	if len(value) > base64.StdEncoding.EncodedLen(most) {
		return nil, ErrQuota
	}
	// Strict decoding stops at anything but the canonical text, except that it
	// skips line breaks. Either way value is longer than the encoding of data.
	data, _ := base64.StdEncoding.Strict().AppendDecode(buf[:0], []byte(value))
	if base64.StdEncoding.EncodedLen(len(data)) != len(value) {
		return nil, ErrInvalid
	}
	if len(data) > most {
		return nil, ErrQuota
	}
	return data, nil
}

// Validate also runs on persisted input. Corrupt or unsupported state must never
// be silently replaced by an empty map, including during restore or a failed load.
func (s *State) Validate() error {
	if s.Version != Version || s.Entries == nil || s.Queues == nil || s.Blobs == nil || s.Receipts == nil {
		return ErrCorrupt
	}
	if len(s.Entries) > EntriesMost || len(s.Queues) > EntriesMost || len(s.Blobs) > BlobsMost || len(s.Receipts) > ReceiptsMost {
		return ErrQuota
	}
	total, jobs, jsonUpperBound := 0, 0, 128
	var data []byte // one buffer for every value: only the lengths are used
	var err error
	for key, value := range s.Entries {
		if !extension.ValidStorageKey(key) || value.Revision == "" {
			return ErrCorrupt
		}
		if data, err = decodeOver(data, value.Data, ValueMost); err != nil {
			return err
		}
		total += len(data) + len(key) + len(value.Revision)
		jsonUpperBound += 6*len(key) + 6*len(value.Revision) + len(value.Data) + 48
	}
	for key, queue := range s.Queues {
		if !extension.ValidStorageKey(key) || queue == nil {
			return ErrCorrupt
		}
		total += len(key)
		jsonUpperBound += 6*len(key) + 16
		for id, job := range queue {
			jobs++
			if job == nil || job.ID != id || id == "" || len(job.Dedup) > extension.StorageKeyMost || job.Attempts < 0 {
				return ErrCorrupt
			}
			switch job.State {
			case "pending", "leased", "unknown", "completed":
			default:
				return ErrCorrupt
			}
			if data, err = decodeOver(data, job.Data, ValueMost); err != nil {
				return err
			}
			total += len(data) + len(id) + len(job.Dedup) + len(job.Lease) + len(job.Run)
			jsonUpperBound += 6*(2*len(id)+len(job.Dedup)+len(job.State)+len(job.Lease)+len(job.Run)) + len(job.Data) + 224
		}
	}
	if jobs > JobsMost {
		return ErrQuota
	}
	for handle, blob := range s.Blobs {
		if handle == "" || blob == nil || !extension.ValidStorageKey(blob.Key) || blob.Bytes < 0 || blob.Bytes > DataMost || len(blob.Chunks) > DataMost/ChunkMost+1 {
			return ErrCorrupt
		}
		bytes := 0
		jsonUpperBound += 6*(len(handle)+len(blob.Key)) + 80
		for _, chunk := range blob.Chunks {
			if data, err = decodeOver(data, chunk, ChunkMost); err != nil {
				return err
			}
			bytes += len(data)
			jsonUpperBound += len(chunk) + 4
		}
		if bytes != blob.Bytes {
			return ErrCorrupt
		}
		total += bytes + len(handle) + len(blob.Key)
	}
	for id, receipt := range s.Receipts {
		if _, err := requestTime(id); err != nil || receipt.Fingerprint == "" || !json.Valid(receipt.Result) {
			return ErrCorrupt
		}
		total += len(id) + len(receipt.Fingerprint) + len(receipt.Result)
		jsonUpperBound += 6*(len(id)+len(receipt.Fingerprint)) + 6*len(receipt.Result) + 64
	}
	if total > DataMost {
		return ErrQuota
	}
	if jsonUpperBound > DocumentMost {
		encoded, err := json.Marshal(s)
		if err != nil || len(encoded) > DocumentMost {
			return ErrQuota
		}
	}
	return nil
}

// ReplaceRun fences old leases without claiming that an external effect can be
// safely repeated. Unclaimed pending work remains recoverable; a lost worker's
// leased work becomes explicitly unknown, never automatically a new send.
func (s *State) ReplaceRun(run string) {
	for _, queue := range s.Queues {
		for _, job := range queue {
			if job.State == "leased" && job.Run != run {
				job.State = "unknown"
			}
		}
	}
}

// RestoreState retires the old run and its request namespace before binding
// the restored state to the new installation.
func RestoreState(raw json.RawMessage) (json.RawMessage, any, bool, error) {
	state, err := Load(raw)
	if err != nil {
		return nil, nil, false, err
	}
	state.ReplaceRun("")
	// Receipts belong to their old installation, not the new replay namespace.
	state.Receipts = map[string]Receipt{}
	next, err := json.Marshal(state)
	return next, nil, true, err
}
