package local

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/machineops/local/machinefile"
	"github.com/nwverse/persona/server/internal/proto"
)

// UploadIdle is how long an open upload stays armed before its timer retires
// and discards it.
const UploadIdle = 2 * time.Minute

// UploadRetired is the leaf sentinel for an upload that was aborted, expired or
// committed while a chunk was in flight.
var UploadRetired = errors.New("no such upload (it timed out or was cancelled)")

// browserUploadsRegistry is the bounded registry of open streaming uploads.
type browserUploadsRegistry struct {
	mu   sync.Mutex
	open map[proto.MachineFileUploadID]*browserUpload
}

type browserUpload struct {
	mu      sync.Mutex
	busy    bool
	retired bool
	closed  bool
	epoch   uint64
	idle    *time.Timer

	f             *os.File
	tmpPath       string
	dirDisplay    string
	dirCanonical  string
	destDisplay   string
	destCanonical string
	rootPath      string
	name          string
	expectedSize  int64 // -1 when unknown/chunked
	maxBytes      int64
	written       int64
	overwrite     bool
	hasher        hash.Hash
}

func (up *browserUpload) discard() {
	up.mu.Lock()
	if up.closed {
		up.mu.Unlock()
		return
	}
	up.closed = true
	f := up.f
	tmpPath := up.tmpPath
	up.mu.Unlock()
	if f != nil {
		_ = f.Close()
	}
	if tmpPath != "" {
		_ = os.Remove(tmpPath)
	}
}

func (up *browserUpload) stopIdleLocked() {
	up.epoch++
	if up.idle != nil {
		up.idle.Stop()
		up.idle = nil
	}
}

func (u *browserUploadsRegistry) armLocked(id proto.MachineFileUploadID, up *browserUpload) {
	up.stopIdleLocked()
	epoch := up.epoch
	up.idle = time.AfterFunc(UploadIdle, func() { u.expire(id, up, epoch) })
}

func (u *browserUploadsRegistry) retireLocked(id proto.MachineFileUploadID, up *browserUpload) {
	up.retired = true
	up.stopIdleLocked()
	u.mu.Lock()
	if u.open[id] == up {
		delete(u.open, id)
	}
	u.mu.Unlock()
}

func (u *browserUploadsRegistry) lookup(id proto.MachineFileUploadID) *browserUpload {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.open[id]
}

func (u *browserUploadsRegistry) start(id proto.MachineFileUploadID) (*browserUpload, error) {
	up := u.lookup(id)
	if up == nil {
		return nil, UploadRetired
	}
	up.mu.Lock()
	defer up.mu.Unlock()
	if up.retired {
		return nil, UploadRetired
	}
	if up.busy {
		return nil, fmt.Errorf("upload is busy")
	}
	up.busy = true
	up.stopIdleLocked()
	return up, nil
}

func (u *browserUploadsRegistry) expire(id proto.MachineFileUploadID, up *browserUpload, epoch uint64) {
	up.mu.Lock()
	if up.retired || up.epoch != epoch {
		up.mu.Unlock()
		return
	}
	u.retireLocked(id, up)
	cleanup := !up.busy
	up.mu.Unlock()
	if cleanup {
		up.discard()
	}
}

func (u *browserUploadsRegistry) abort(id proto.MachineFileUploadID) {
	up := u.lookup(id)
	if up == nil {
		return
	}
	up.mu.Lock()
	if up.retired {
		up.mu.Unlock()
		return
	}
	u.retireLocked(id, up)
	cleanup := !up.busy
	up.mu.Unlock()
	if cleanup {
		up.discard()
	}
}

// AbortAll retires and discards every open upload (node shutdown hook).
func (u *browserUploadsRegistry) AbortAll() {
	if u == nil {
		return
	}
	u.mu.Lock()
	ids := make([]proto.MachineFileUploadID, 0, len(u.open))
	for id := range u.open {
		ids = append(ids, id)
	}
	u.mu.Unlock()
	for _, id := range ids {
		u.abort(id)
	}
}

func browserRandHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// UploadLimit returns the effective upload byte cap for the host override.
func (e *BrowserEngine) UploadLimit(override int64) int64 {
	if override > 0 {
		return override
	}
	return proto.MachineFileUploadMaxBytes
}

// UploadBegin creates the same-dir temp file and registers the session.
func (e *BrowserEngine) UploadBegin(reg *UploadRegistry, req proto.MachineFileUploadBeginRequest, maxBytes int64) (*proto.MachineFileUploadBeginResponse, error) {
	name, err := machinefile.ValidateEntryName(req.Name)
	if err != nil {
		return nil, err
	}
	if req.Size > maxBytes {
		return nil, machinefile.TooLargeError(fmt.Sprintf("file exceeds maximum upload size (%d bytes)", maxBytes))
	}
	dirRes, err := e.resolvePath(req.Dir, req.Root, browserPathOptions{})
	if err != nil {
		return nil, err
	}
	dirSt, err := os.Stat(dirRes.CanonicalPath)
	if err != nil {
		return nil, e.host.ExplainDenied(dirRes.DisplayPath, err)
	}
	if !dirSt.IsDir() {
		return nil, fmt.Errorf("upload target is not a directory")
	}

	dirCanonical := filepath.Clean(browserLongPath(dirRes.CanonicalPath))
	destDisplay := filepath.Join(dirRes.DisplayPath, name)
	// Resolve the leaf inside dirCanonical without following a leaf symlink,
	// so symlink guards trigger on the link itself and the final rename stays
	// in the temp file's directory.
	destLeaf := filepath.Clean(browserLongPath(filepath.Join(dirCanonical, name)))
	if dirRes.RootPath != "" && !machinefile.WithinCanonicalRoot(destLeaf, dirRes.RootPath) {
		return nil, browserBoundaryError("path escapes the allowed root boundary")
	}
	if err := e.host.OffLimitsResolved(destLeaf); err != nil {
		return nil, browserBoundaryError(err.Error())
	}
	if e.machineProtectedEntry(destLeaf) {
		return nil, browserBoundaryError("cannot modify protected directory or file path")
	}
	sensitive, sensitiveReason := machinefile.ClassifySensitivePath(destDisplay, destLeaf)
	if sensitive && !req.ConfirmSensitive {
		return nil, browserSensitiveConfirmError(sensitiveReason)
	}

	if lst, err := os.Lstat(destLeaf); err == nil {
		if lst.Mode()&fs.ModeSymlink != 0 {
			return nil, browserBoundaryError("refusing to upload over a symlink")
		}
		if lst.IsDir() {
			return nil, browserExistsError(name)
		}
		if !req.Overwrite {
			return nil, browserExistsError(name)
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return nil, e.host.ExplainDenied(destDisplay, err)
	}

	tmp, err := os.CreateTemp(dirCanonical, ".persona-mfupload-*")
	if err != nil {
		return nil, e.host.ExplainDenied(destDisplay, err)
	}
	id := proto.MachineFileUploadID(browserRandHex(8))
	up := &browserUpload{
		f:             tmp,
		tmpPath:       tmp.Name(),
		dirDisplay:    dirRes.DisplayPath,
		dirCanonical:  dirCanonical,
		destDisplay:   destDisplay,
		destCanonical: destLeaf,
		rootPath:      dirRes.RootPath,
		name:          name,
		expectedSize:  req.Size,
		maxBytes:      maxBytes,
		overwrite:     req.Overwrite,
		hasher:        sha256.New(),
	}

	up.mu.Lock()
	reg.mu.Lock()
	if reg.open == nil {
		reg.open = map[proto.MachineFileUploadID]*browserUpload{}
	}
	reg.open[id] = up
	reg.mu.Unlock()
	reg.armLocked(id, up)
	up.mu.Unlock()

	return &proto.MachineFileUploadBeginResponse{
		UploadID:   id,
		Dir:        dirRes.DisplayPath,
		Name:       name,
		MaxBytes:   maxBytes,
		ChunkBytes: proto.MachineFileUploadChunkBytes,
	}, nil
}

// UploadChunk appends one bounded chunk with offset and size accounting.
func (e *BrowserEngine) UploadChunk(reg *UploadRegistry, req proto.MachineFileUploadChunkRequest) (resp *proto.MachineFileUploadChunkResponse, err error) {
	if len(req.Data) > proto.MachineFileUploadChunkBytes {
		return nil, fmt.Errorf("upload chunk exceeds bound (%d bytes)", proto.MachineFileUploadChunkBytes)
	}
	up, err := reg.start(req.UploadID)
	if err != nil {
		return nil, err
	}
	defer func() {
		up.mu.Lock()
		up.busy = false
		if up.retired && err == nil {
			resp, err = nil, UploadRetired
		}
		if err != nil {
			reg.retireLocked(req.UploadID, up)
		} else {
			reg.armLocked(req.UploadID, up)
		}
		cleanup := up.retired
		up.mu.Unlock()
		if cleanup {
			up.discard()
		}
	}()

	if req.Offset != up.written {
		return nil, fmt.Errorf("chunk offset %d does not match written %d", req.Offset, up.written)
	}
	nextWritten := up.written + int64(len(req.Data))
	if nextWritten > up.maxBytes {
		return nil, machinefile.TooLargeError(fmt.Sprintf("upload exceeds maximum size (%d bytes)", up.maxBytes))
	}
	if up.expectedSize >= 0 && nextWritten > up.expectedSize {
		return nil, fmt.Errorf("upload exceeded announced size (%d bytes)", up.expectedSize)
	}
	if len(req.Data) > 0 {
		nw, werr := up.f.Write(req.Data)
		if werr != nil {
			return nil, werr
		}
		if nw != len(req.Data) {
			return nil, io.ErrShortWrite
		}
		_, _ = up.hasher.Write(req.Data)
		up.written += int64(nw)
	}
	return &proto.MachineFileUploadChunkResponse{
		UploadID: req.UploadID,
		Written:  up.written,
	}, nil
}

// UploadEnd verifies the destination has not swapped and commits atomically.
func (e *BrowserEngine) UploadEnd(reg *UploadRegistry, req proto.MachineFileUploadEndRequest) (*proto.MachineFileUploadEndResponse, error) {
	up, err := reg.start(req.UploadID)
	if err != nil {
		return nil, err
	}
	committed := false
	defer func() {
		up.mu.Lock()
		reg.retireLocked(req.UploadID, up)
		up.busy = false
		up.mu.Unlock()
		if !committed {
			up.discard()
		}
	}()

	if up.expectedSize >= 0 && up.written != up.expectedSize {
		return nil, fmt.Errorf("incomplete upload: got %d of %d bytes", up.written, up.expectedSize)
	}
	if err := up.f.Sync(); err != nil {
		return nil, err
	}
	if err := up.f.Close(); err != nil {
		return nil, err
	}
	up.mu.Lock()
	up.f = nil
	up.mu.Unlock()

	// Re-verify parent directory canonically and non-followed leaf against
	// TOCTOU symlink swaps before commit.
	dirRecheck, err := e.resolvePath(up.dirDisplay, up.rootPath, browserPathOptions{})
	if err != nil {
		return nil, err
	}
	dirRecheckCanon := filepath.Clean(browserLongPath(dirRecheck.CanonicalPath))
	if dirRecheckCanon != up.dirCanonical {
		return nil, browserBoundaryError("upload destination changed during transfer")
	}
	destRecheck := filepath.Clean(browserLongPath(up.destCanonical))
	if up.rootPath != "" && !machinefile.WithinCanonicalRoot(destRecheck, up.rootPath) {
		return nil, browserBoundaryError("path escapes the allowed root boundary")
	}
	if err := e.host.OffLimitsResolved(destRecheck); err != nil {
		return nil, browserBoundaryError(err.Error())
	}
	if e.machineProtectedEntry(destRecheck) {
		return nil, browserBoundaryError("cannot modify protected directory or file path")
	}

	mode := os.FileMode(0o644)
	if lst, lerr := os.Lstat(destRecheck); lerr == nil {
		if lst.Mode()&fs.ModeSymlink != 0 {
			return nil, browserBoundaryError("refusing to upload over a symlink")
		}
		if lst.IsDir() {
			return nil, browserExistsError(up.name)
		}
		if !up.overwrite {
			return nil, browserExistsError(up.name)
		}
		if lst.Mode().IsRegular() {
			mode = lst.Mode().Perm()
		}
	} else if !errors.Is(lerr, fs.ErrNotExist) {
		return nil, e.host.ExplainDenied(up.destDisplay, lerr)
	}

	if err := os.Chmod(up.tmpPath, mode); err != nil {
		return nil, err
	}

	// Commit point: serialize against concurrent abort on this upload.
	up.mu.Lock()
	if up.retired {
		up.mu.Unlock()
		return nil, UploadRetired
	}
	var renameErr error
	if up.overwrite {
		renameErr = os.Rename(up.tmpPath, destRecheck)
	} else {
		renameErr = e.host.RenameExclusive(up.tmpPath, destRecheck)
	}
	if renameErr == nil {
		up.closed = true
		committed = true
	}
	up.mu.Unlock()

	if renameErr != nil {
		if errors.Is(renameErr, os.ErrExist) {
			return nil, browserExistsError(up.name)
		}
		return nil, e.host.ExplainDenied(up.destDisplay, renameErr)
	}

	st, err := os.Lstat(destRecheck)
	if err != nil {
		return nil, err
	}
	return &proto.MachineFileUploadEndResponse{
		Entry:         e.buildEntry(up.destDisplay, destRecheck, up.rootPath, st),
		CanonicalPath: destRecheck,
		Size:          st.Size(),
		SHA256:        hex.EncodeToString(up.hasher.Sum(nil)),
	}, nil
}

// UploadAbort cancels an open upload by id.
func (e *BrowserEngine) UploadAbort(reg *UploadRegistry, id proto.MachineFileUploadID) {
	if string(id) == "" {
		return
	}
	reg.abort(id)
}
