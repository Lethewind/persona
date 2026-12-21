package node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"

	filelocal "github.com/nwverse/persona/server/internal/machineops/local"
	"github.com/nwverse/persona/server/internal/machineops/local/machinefile"
	"github.com/nwverse/persona/server/internal/proto"
)

// machinePathOptions is the node alias for the leaf resolution options. The
// white-box boundary tests construct it directly.
type machinePathOptions = filelocal.BrowserPathOptions

// machinePathResolution is the node alias for the validated resolution result.
type machinePathResolution = filelocal.BrowserPathResolution

// browserHost adapts the Node path-guard kernel and its filesystem primitives to
// the machineops/local BrowserHost port. The browser engine owns the
// orchestration; the node keeps the security guards and platform explanations.
type browserHost struct{ n *Node }

func (h browserHost) Home() string { return h.n.home }

func (h browserHost) RealPath(path string) (string, error) { return h.n.realPath(path) }

func (h browserHost) IsPathGuardError(err error) bool {
	return errors.Is(err, errOffLimits) || errors.Is(err, errICloud) || errors.Is(err, errTooManyLinks)
}

func (h browserHost) IsLinkLoopError(err error) bool { return errors.Is(err, errTooManyLinks) }

func (h browserHost) OffLimitsResolved(real string) error { return h.n.offLimitsResolved(real) }

func (h browserHost) ExplainDenied(path string, err error) error {
	return explainDenied(path, h.n.home, err)
}

func (h browserHost) ExplainRename(shown string, err error) error { return explainRename(shown, err) }

func (h browserHost) StatSafe(path string) (string, os.FileInfo, error) {
	return h.n.statSafe(path)
}

func (h browserHost) IsHome(p string) bool { return isHome(p, h.n.home) }

func (h browserHost) IsManagerDir(dir string) bool { return isManagerDir(dir) }

func (h browserHost) HasProtectedDescendant(real string) bool {
	return h.n.hasProtectedDescendant(real)
}

func (h browserHost) InDataDirs(p string) []string { return h.n.inDataDirs(p) }

func (h browserHost) SecretBehind(next string) bool { return h.n.secretBehind(next) }

func (h browserHost) LongPath(p string) string { return longPath(p) }

func (h browserHost) RenameExclusive(from, to string) error { return renameExcl(from, to) }

func (h browserHost) PastRevision(real string, old os.FileInfo) {
	pastRevision(real, old)
}

func (h browserHost) LogicalDriveRoots() []string { return logicalDriveRoots() }

func (h browserHost) ListWorkspaces(ctx context.Context) (proto.WorkspacesResponse, error) {
	return h.n.listWorkspaces(ctx)
}

func (h browserHost) RecentDirs() []proto.RecentDir { return h.n.recentDirs() }

func (h browserHost) PreviewAfterRead() func() { return h.n.machineFilePreviewAfterRead }

func (h browserHost) WriteBeforeVerify() func() { return h.n.machineFileWriteBeforeVerify }

// browserEngine builds a stateless engine over this node's guard host. Upload
// sessions live in n.mfUps (a long-lived Node field).
func (n *Node) browserEngine() *filelocal.BrowserEngine {
	return filelocal.NewBrowserEngine(browserHost{n: n})
}

// handleMachineFiles dispatches machine file browser RPCs (Phase 6A reads +
// Phase 6B writes/uploads). A read of a path that is not there answers
// not_found (readMissing); the writes say so themselves (errNotFound).
func (n *Node) handleMachineFiles(ctx context.Context, method string, params json.RawMessage) (any, error) {
	switch method {
	case proto.MethodMachineFilesRoots:
		return n.machineFileRoots(ctx), nil
	case proto.MethodMachineFilesList:
		var req proto.MachineFileListRequest
		if len(params) > 0 {
			if err := json.Unmarshal(params, &req); err != nil {
				return nil, fmt.Errorf("bad params: %w", err)
			}
		}
		res, err := n.machineFileList(req)
		return res, readMissing(err)
	case proto.MethodMachineFilesPreview:
		var req proto.MachineFilePreviewRequest
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, fmt.Errorf("bad params: %w", err)
		}
		res, err := n.machineFilePreview(req)
		return res, readMissing(err)
	case proto.MethodMachineFilesTail:
		var req proto.MachineFileTailRequest
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, fmt.Errorf("bad params: %w", err)
		}
		res, err := n.machineFileTail(req)
		return res, readMissing(err)
	case proto.MethodMachineFilesChunk:
		var req proto.MachineFileChunkRequest
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, fmt.Errorf("bad params: %w", err)
		}
		res, err := n.machineFileChunk(req)
		return res, readMissing(err)
	case proto.MethodMachineFilesWrite:
		var req proto.MachineFileWriteRequest
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, fmt.Errorf("bad params: %w", err)
		}
		return n.machineFileWrite(req)
	case proto.MethodMachineFilesCreate:
		var req proto.MachineFileCreateRequest
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, fmt.Errorf("bad params: %w", err)
		}
		return n.machineFileCreate(req)
	case proto.MethodMachineFilesRename:
		var req proto.MachineFileRenameRequest
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, fmt.Errorf("bad params: %w", err)
		}
		return n.machineFileRename(req)
	case proto.MethodMachineFilesDelete:
		var req proto.MachineFileDeleteRequest
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, fmt.Errorf("bad params: %w", err)
		}
		return n.machineFileDelete(req)
	case proto.MethodMachineFilesUploadBegin:
		var req proto.MachineFileUploadBeginRequest
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, fmt.Errorf("bad params: %w", err)
		}
		return n.machineFileUploadBegin(req)
	case proto.MethodMachineFilesUploadChunk:
		var req proto.MachineFileUploadChunkRequest
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, fmt.Errorf("bad params: %w", err)
		}
		return n.machineFileUploadChunk(req)
	case proto.MethodMachineFilesUploadEnd:
		var req proto.MachineFileUploadEndRequest
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, fmt.Errorf("bad params: %w", err)
		}
		return n.machineFileUploadEnd(req)
	case proto.MethodMachineFilesUploadAbort:
		var req proto.MachineFileUploadAbortRequest
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, fmt.Errorf("bad params: %w", err)
		}
		n.machineFileUploadAbort(req)
		return map[string]any{"aborted": true}, nil
	default:
		return nil, fmt.Errorf("unknown method %s", method)
	}
}

func machineBoundaryError(msg string) error {
	return machinefile.BoundaryError(msg)
}

// validateRawMachinePath rejects empty, control-character-injected, or unsafe
// Windows device/ADS/trailing-dot paths before any filesystem touch.
func validateRawMachinePath(raw string) (string, error) {
	return machinefile.ValidateRawPath(raw)
}

func validateRawMachinePathForOS(raw string, isWin bool) (string, error) {
	return machinefile.ValidateRawPathForOS(raw, isWin)
}

// isWithinCanonicalRoot reports whether target lies at or beneath canonical root.
func isWithinCanonicalRoot(target, root string) bool {
	return machinefile.WithinCanonicalRoot(target, root)
}

func classifyMachineSensitivePath(paths ...string) (bool, string) {
	return machinefile.ClassifySensitivePath(paths...)
}

func isBinaryExtension(name string) bool { return machinefile.IsBinaryExtension(name) }

func isBinaryPreviewContent(path string, data []byte, trimLeadingUTF8, trimTrailingUTF8 bool) (bool, string) {
	return machinefile.IsBinaryPreviewContent(path, data, trimLeadingUTF8, trimTrailingUTF8)
}

func trimLeadingPartialRune(b []byte) []byte { return machinefile.TrimLeadingPartialRune(b) }

func sha256HexBytes(b []byte) string { return machinefile.SHA256HexBytes(b) }

func validateMachineEntryName(name string) (string, error) {
	return machinefile.ValidateEntryName(name)
}

func validateMachineEntryNameForOS(name string, isWin bool) (string, error) {
	return machinefile.ValidateEntryNameForOS(name, isWin)
}

func validateMachineUTF8Text(path string, data []byte) error {
	return machinefile.ValidateUTF8Text(path, data)
}

func dataSecretAncestor(rel string) bool { return machinefile.DataSecretAncestor(rel) }

func machineBinaryError(msg string) error   { return machinefile.BinaryError(msg) }
func machineTooLargeError(msg string) error { return machinefile.TooLargeError(msg) }
func machineNotEmptyError() error           { return machinefile.NotEmptyError() }

// resolveMachinePath is the thin node shell over the leaf resolver; the white-box
// boundary tests and write shells call it directly.
func (n *Node) resolveMachinePath(asked, boundaryRoot string, opts machinePathOptions) (*machinePathResolution, error) {
	return n.browserEngine().ResolvePath(asked, boundaryRoot, filelocal.BrowserPathOptions{AllowMissingLeaf: opts.AllowMissingLeaf})
}

func (n *Node) machineFileRoots(ctx context.Context) proto.MachineFileRootsResponse {
	return n.browserEngine().Roots(ctx)
}

func (n *Node) machineFileList(req proto.MachineFileListRequest) (*proto.MachineFileListResponse, error) {
	return n.browserEngine().List(req)
}

func (n *Node) machineFilePreview(req proto.MachineFilePreviewRequest) (*proto.MachineFilePreviewResponse, error) {
	return n.browserEngine().Preview(req)
}

func (n *Node) machineFileTail(req proto.MachineFileTailRequest) (*proto.MachineFileTailResponse, error) {
	return n.browserEngine().Tail(req)
}

func (n *Node) machineFileChunk(req proto.MachineFileChunkRequest) (*proto.MachineFileChunkResponse, error) {
	res, err := n.browserEngine().Chunk(req)
	if err != nil {
		return nil, translateBrowserMarker(err)
	}
	return res, nil
}

// translateBrowserMarker maps the leaf pinned-file drift marker back to the
// shared node sentinel the root white-box tests assert with errors.Is.
func translateBrowserMarker(err error) error {
	if errors.Is(err, filelocal.BrowserFileChangedMarker) {
		return errFileChanged
	}
	return err
}
