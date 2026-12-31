// Package startreceipt keeps a node's Agent start receipts: one file per start idempotency key under the node's data
// directory, so a start sent again with the same key (a lost reply, a retry, a node restart) gets the first start's
// outcome instead of opening a second Agent.
//
//persona:layer application
package startreceipt

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

const (
	// DirName is the receipts' directory under the node's data directory.
	DirName              = "start-requests"
	startPrunedPrefix    = ".pruned-through-"
	resumePrefix         = "resume-"
	maxStartRequests     = 4096
	maxStartReceiptBytes = 128 << 10
)

// Store is a node's start receipts. The disk record is authoritative across node restarts. The in-memory entry
// lets duplicates on a live node wait for the original RPC's result; a resident node's connections share one Store
// (resident.Books). Its zero value is ready for use.
type Store struct {
	mu      sync.Mutex
	running map[string]chan struct{}
}

type startRequestReceipt struct {
	ResumeTarget string          `json:"resume_target,omitempty"`
	ResumePhase  string          `json:"resume_phase,omitempty"`
	Result       json.RawMessage `json:"result,omitempty"`
	Error        *rpc.Error      `json:"error,omitempty"`
}

type reservation struct {
	path    string
	target  string
	release func()
}

func (r *reservation) finish(result any, startErr *error) error {
	defer r.release()
	return finishRequest(r.path, r.target, result, startErr)
}

// UnknownOutcome is the refusal of a start whose outcome the node cannot confirm.
func UnknownOutcome() error {
	return &rpc.Error{Code: proto.CodeStartOutcomeUnknown, Message: "The computer could not confirm the previous Agent start."}
}

// Begin reserves key for a start under dataDir, the node's data directory. A key that already has a receipt gets its
// recorded outcome back instead: the start's result, or its refusal as err; finish is nil then. Otherwise finish
// records the start's outcome once it has one.
func (s *Store) Begin(ctx context.Context, dataDir string, key proto.StartIdempotencyKey) (replay json.RawMessage, finish func(any, *error) error, err error) {
	receipt, finish, err := s.begin(ctx, dataDir, key)
	if err != nil || receipt == nil {
		return nil, finish, err
	}
	if receipt.Error != nil {
		return nil, nil, receipt.Error
	}
	return receipt.Result, nil, nil
}

func (s *Store) begin(ctx context.Context, dataDir string, key proto.StartIdempotencyKey) (*startRequestReceipt, func(any, *error) error, error) {
	receipt, reserved, err := s.beginFor(ctx, dataDir, key, "")
	if reserved == nil {
		return receipt, nil, err
	}
	return nil, reserved.finish, nil
}

func (s *Store) beginFor(ctx context.Context, dataDir string, key proto.StartIdempotencyKey, target string) (*startRequestReceipt, *reservation, error) {
	if s == nil {
		return nil, nil, errors.New("start receipt store unavailable")
	}
	if dataDir == "" {
		return nil, nil, errors.New("the node has no data directory for Agent start receipts")
	}
	issued, err := key.IssuedAt()
	if err != nil {
		return nil, nil, &rpc.Error{Code: "invalid_params", Message: err.Error()}
	}
	dir := filepath.Join(dataDir, DirName)
	name := string(key)
	if target != "" {
		name = resumePrefix + name
	}
	path := filepath.Join(dir, name)
	b := s
	for {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		b.mu.Lock()
		now := time.Now()
		if (target == "" && now.Sub(issued) >= proto.StartIdempotencyKeep) || issued.After(now.Add(5*time.Minute)) {
			b.mu.Unlock()
			return nil, nil, expiredStartKey()
		}
		if done := b.running[name]; done != nil {
			b.mu.Unlock()
			select {
			case <-done:
				continue
			case <-ctx.Done():
				return nil, nil, ctx.Err()
			}
		}
		receipt, err := readStartReceipt(path)
		if err == nil && receipt.ResumeTarget != target {
			b.mu.Unlock()
			return nil, nil, &rpc.Error{Code: "invalid_params", Message: "The Agent start receipt belongs to a different session."}
		}
		if err == nil && target == "" && busyRefusal(receipt) {
			// The start was refused for want of room and ran nothing; the hub starts it again with this key until there
			// is room (#33341). Replaying the refusal would refuse every retry, so the key starts afresh.
			if err = os.Remove(path); err == nil {
				err = syncDir(dir)
			}
			if err != nil {
				b.mu.Unlock()
				return nil, nil, err
			}
			err = os.ErrNotExist
		}
		prepared := err == nil && target != "" && receipt.ResumePhase == resumePrepared
		if !prepared && !errors.Is(err, os.ErrNotExist) {
			b.mu.Unlock()
			return receipt, nil, err
		}
		if now.Sub(issued) >= proto.StartIdempotencyKeep {
			b.mu.Unlock()
			return nil, nil, expiredStartKey()
		}
		if !prepared {
			if err := s.reserveStartRequest(dataDir, dir, path, target, now); err != nil {
				b.mu.Unlock()
				return nil, nil, err
			}
		}
		if time.Since(issued) >= proto.StartIdempotencyKeep {
			b.mu.Unlock()
			return nil, nil, expiredStartKey()
		}
		if b.running == nil {
			b.running = make(map[string]chan struct{})
		}
		done := make(chan struct{})
		b.running[name] = done
		b.mu.Unlock()
		return nil, &reservation{path: path, target: target, release: func() {
			b.mu.Lock()
			delete(b.running, name)
			close(done)
			b.mu.Unlock()
		}}, nil
	}
}

// busyCodes are the refusals of a start that always mean "no room right now, nothing was sent".
var busyCodes = []string{proto.CodeAgyPoolFull, proto.CodeAgyUpgrading, proto.CodeAgyColdStartTimeout}

// busyRefusal reports whether r records a runtime's refusal of a start for want of room right now, by the rule the
// hub's runtime-busy queue retries on (assistant/runtimebusy.Refusal, which the node may not import; a test holds the
// two together): one of busyCodes, or a code naming itself runtime_busy that says delivered "none" and retryable true,
// and never one that says it was delivered or is not retryable. It stays the key's record, so the reply that made it
// says idempotency_recorded as before, but it is never replayed (begin).
func busyRefusal(r *startRequestReceipt) bool {
	if r == nil || r.Error == nil || r.Error.Code == "" || r.Error.Code == "cancelled" {
		return false
	}
	var data struct {
		Delivered string `json:"delivered"`
		Retryable *bool  `json:"retryable"`
	}
	if len(r.Error.Data) > 0 {
		_ = json.Unmarshal(r.Error.Data, &data)
	}
	if data.Delivered != "" && data.Delivered != "none" || data.Retryable != nil && !*data.Retryable {
		return false
	}
	code := r.Error.Code
	named := code == "runtime_busy" || strings.HasSuffix(code, "_runtime_busy")
	return slices.Contains(busyCodes, code) || named && data.Delivered == "none" && data.Retryable != nil && *data.Retryable
}

func expiredStartKey() error {
	return &rpc.Error{Code: proto.CodeStartIdempotencyExpired, Message: "The Agent start request is outside its retry window."}
}

// Status says whether a start with key started, is in flight, or is unknown on this node. opened names the session the
// node's own state says a start with key opened, which can outlive the receipt or survive a lost reply.
func (s *Store) Status(ctx context.Context, dataDir string, key proto.StartIdempotencyKey, opened func(context.Context) (string, bool, error)) (proto.StartStatus, error) {
	if s == nil {
		return proto.StartStatus{}, errors.New("start receipt store unavailable")
	}
	if dataDir == "" {
		return proto.StartStatus{}, errors.New("the node has no data directory for Agent start receipts")
	}
	issued, err := key.IssuedAt()
	if err != nil {
		return proto.StartStatus{}, &rpc.Error{Code: "invalid_params", Message: err.Error()}
	}
	expired := time.Since(issued) >= proto.StartIdempotencyKeep
	s.mu.Lock()
	running := s.running[string(key)] != nil
	s.mu.Unlock()
	if running {
		return proto.StartStatus{State: proto.StartStatusPending}, nil
	}
	dir := filepath.Join(dataDir, DirName)
	r, err := readStartReceipt(filepath.Join(dir, string(key)))
	if err == nil {
		if r.Error == nil {
			var res struct {
				Session struct {
					SessionID wireids.SessionID `json:"session_id"`
				} `json:"session"`
			}
			if json.Unmarshal(r.Result, &res) == nil && res.Session.SessionID != "" {
				return proto.StartStatus{State: proto.StartStatusStarted, SessionID: res.Session.SessionID}, nil
			}
			err = UnknownOutcome()
		}
	}
	// Planned starts also record the key as their session's op_id. That
	// exact identity can outlive the receipt, or survive a lost reply.
	if opened != nil {
		sid, opens, loadErr := opened(ctx)
		if loadErr != nil {
			return proto.StartStatus{}, loadErr
		}
		if opens {
			return proto.StartStatus{State: proto.StartStatusStarted, SessionID: wireids.SessionID(sid)}, nil
		}
	}
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return proto.StartStatus{}, err
		}
		// The node only serves Unknown as evidence of absence when the
		// key couldn't have lost its reservation to receipt pruning.
		entries, listErr := os.ReadDir(dir)
		if listErr != nil && !errors.Is(listErr, os.ErrNotExist) {
			return proto.StartStatus{}, listErr
		}
		for _, entry := range entries {
			if stamp, ok := startPrunedThrough(entry.Name()); ok && stamp >= issued.Unix() {
				return proto.StartStatus{}, UnknownOutcome()
			}
		}
	}
	// The computer's clock must also have closed this key's launch window.
	// A request still in transit cannot be allowed to start alongside a retry.
	return proto.StartStatus{State: proto.StartStatusUnknown, RetrySafe: expired}, nil
}

func startPrunedThrough(name string) (int64, bool) {
	value, ok := strings.CutPrefix(name, startPrunedPrefix)
	if !ok {
		return 0, false
	}
	stamp, err := strconv.ParseInt(value, 16, 64)
	return stamp, err == nil && stamp > 0
}

func readStartReceipt(path string) (*startRequestReceipt, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, maxStartReceiptBytes+1))
	var r startRequestReceipt
	if err != nil || len(raw) > maxStartReceiptBytes || json.Unmarshal(raw, &r) != nil {
		return nil, UnknownOutcome()
	}
	if r.ResumePhase == resumePrepared && r.ResumeTarget != "" && strings.HasPrefix(filepath.Base(path), resumePrefix) &&
		r.Error == nil && len(r.Result) == 0 {
		return &r, nil
	}
	if r.ResumePhase != "" || (r.Error == nil && len(r.Result) == 0) {
		// A dispatch in progress, or a legacy empty reservation, may have launched.
		return nil, UnknownOutcome()
	}
	return &r, nil
}

func (s *Store) reserveStartRequest(dataDir, dir, path, target string, now time.Time) error {
	if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	if err := syncDir(dataDir); err != nil {
		return err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	kept, err := s.pruneStartRequests(dir, entries, now)
	if err != nil {
		return err
	}
	if kept >= maxStartRequests {
		return &rpc.Error{Code: "start_idempotency_full", Message: "The computer has too many recent Agent start requests."}
	}
	if target != "" {
		// Publish a complete reservation without overwriting a competing node's
		// receipt or exposing an empty file to a node recovering from a crash.
		prepared := startRequestReceipt{ResumeTarget: target, ResumePhase: resumePrepared}
		err := writeReceipt(path, prepared, os.Link)
		if errors.Is(err, os.ErrExist) {
			return UnknownOutcome()
		}
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, os.ErrExist) {
		return UnknownOutcome() // another node process owns it
	}
	if err != nil {
		return err
	}
	if err := errors.Join(f.Sync(), f.Close()); err != nil {
		return err
	}
	return syncDir(dir)
}

func (s *Store) pruneStartRequests(dir string, entries []os.DirEntry, now time.Time) (int, error) {
	var boundary, newestExpired int64
	var expired, markers []string
	kept := 0
	for _, entry := range entries {
		name := entry.Name()
		if name == resumeDispatchLock {
			continue
		}
		if stamp, ok := startPrunedThrough(name); ok {
			boundary = max(boundary, stamp)
			markers = append(markers, name)
			continue
		}
		key := proto.StartIdempotencyKey(name)
		if strings.HasPrefix(name, ".receipt-") {
			// An atomic replacement may have left its temp file on crash.
			key = proto.StartIdempotencyKey(strings.TrimPrefix(name, ".receipt-"))
			if base, _, ok := strings.Cut(string(key), "."); ok {
				key = proto.StartIdempotencyKey(base)
			}
		}
		rawKey, resume := strings.CutPrefix(string(key), resumePrefix)
		issued, err := proto.StartIdempotencyKey(rawKey).IssuedAt()
		if err == nil && now.Sub(issued) >= proto.StartIdempotencyKeep && s.running[string(key)] == nil {
			// Expired resume keys never start again. Their removal says nothing
			// about the ordinary start receipts retained by start.status.
			if !resume {
				newestExpired = max(newestExpired, issued.Unix())
			}
			expired = append(expired, name)
		} else {
			kept++
		}
	}
	if newestExpired > boundary {
		// Persist the pruning boundary before unlinking receipts. Separate
		// stamp files also keep it monotonic if two node processes overlap.
		path := filepath.Join(dir, startPrunedPrefix+strconv.FormatInt(newestExpired, 16))
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err == nil {
			err = errors.Join(f.Sync(), f.Close())
		}
		if err != nil && !errors.Is(err, os.ErrExist) {
			return 0, err
		}
		boundary = newestExpired
	}
	if len(expired) != 0 || len(markers) > 1 {
		if err := syncDir(dir); err != nil {
			return 0, err
		}
	}
	for _, name := range expired {
		if err := os.Remove(filepath.Join(dir, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
			kept++
		}
	}
	for _, name := range markers {
		if stamp, _ := startPrunedThrough(name); stamp < boundary {
			_ = os.Remove(filepath.Join(dir, name))
		}
	}
	return kept, nil
}

func finishStartRequest(path string, result any, startErr *error) error {
	return finishRequest(path, "", result, startErr)
}

func finishRequest(path, target string, result any, startErr *error) error {
	r := startRequestReceipt{ResumeTarget: target}
	if *startErr != nil {
		var coded *rpc.Error
		if errors.As(*startErr, &coded) {
			if target != "" && (proto.ResumeRetrySafe(coded.Code, coded.Data) || busyRefusal(&startRequestReceipt{Error: coded})) {
				// Nothing ran. Reopen dispatch for this session without ever
				// freeing the key for a different session.
				r.ResumePhase = resumePrepared
				return writeReceipt(path, r, os.Rename)
			}
			if target == "" {
				switch coded.Code {
				case proto.CodeStartGoalUnsupported, proto.CodeCodexEffortTerminal, "ultracode_unsupported", proto.CodeStopLossBlocked:
					// These refusals precede dispatch. The manager can adjust the
					// unsupported option and send the same start again.
					if err := os.Remove(path); err != nil {
						return err
					}
					return syncDir(filepath.Dir(path))
				case proto.CodeAgyCompanionOffline:
					// The explicit host=agy refusal happens before any tab is opened and deletes the receipt so the
					// manager can adjust and resend. The post-dispatch registration timeout (#24107) uses its own
					// agy_start_timeout code, which is not in this delete list and is therefore recorded for same-key replay.
					if err := os.Remove(path); err != nil {
						return err
					}
					return syncDir(filepath.Dir(path))
				}
			}
			copyError := *coded
			r.Error = &copyError
		} else if errors.Is(*startErr, context.Canceled) || errors.Is(*startErr, context.DeadlineExceeded) || errors.Is(*startErr, rpc.ErrClosed) {
			return UnknownOutcome()
		} else {
			r.Error = &rpc.Error{Message: (*startErr).Error()}
		}
	} else {
		if result == nil {
			return UnknownOutcome()
		}
		var err error
		r.Result, err = json.Marshal(result)
		if err != nil {
			return err
		}
	}
	if r.Error != nil {
		data := map[string]json.RawMessage{}
		if len(r.Error.Data) == 0 || json.Unmarshal(r.Error.Data, &data) == nil {
			if data == nil {
				data = map[string]json.RawMessage{}
			}
			data["idempotency_recorded"] = json.RawMessage("true")
			r.Error.Data, _ = json.Marshal(data)
		}
	}
	if err := writeReceipt(path, r, os.Rename); err != nil {
		return err
	}
	if r.Error != nil {
		// The first caller and a replay see the same definitive node reply.
		*startErr = r.Error
	}
	return nil
}

func writeReceipt(path string, r startRequestReceipt, publish func(string, string) error) error {
	body, err := json.Marshal(r)
	if err != nil {
		return err
	}
	if len(body) > maxStartReceiptBytes {
		return errors.New("Agent start receipt is too large")
	}
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, ".receipt-"+filepath.Base(path)+".")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, writeErr := f.Write(body)
	if err := errors.Join(writeErr, f.Sync(), f.Close()); err != nil {
		return err
	}
	if err := publish(f.Name(), path); err != nil {
		return err
	}
	return syncDir(dir)
}
