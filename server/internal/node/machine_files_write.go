package node

import (
	"errors"
	"os"

	filelocal "github.com/nwverse/persona/server/internal/machineops/local"
	"github.com/nwverse/persona/server/internal/proto"
)

// machineFileUploadIdle keeps the historical node constant name; the timer
// value itself lives with the upload registry.
const machineFileUploadIdle = filelocal.UploadIdle

// machineFileUploads is the Node-owned streaming-upload session registry. The
// concrete registry and its session state live in machineops/local; this wrapper
// preserves the Node field type and the lowercase shutdown hook node.go calls.
type machineFileUploads struct {
	reg filelocal.UploadRegistry
}

func (u *machineFileUploads) abortAll() { u.reg.AbortAll() }

// machineSensitiveConfirmError keeps the root error constructor available to
// root callers; the engine builds the same typed payload.
func machineSensitiveConfirmError(reason string) error {
	return filelocal.SensitiveConfirmError(reason)
}

// machineFileChangedError is the root CAS changed-error constructor, retained
// for root callers and the white-box error-data contract.
func machineFileChangedError(st os.FileInfo, sha string) error {
	return filelocal.ChangedFileError(st, sha)
}

// machineProtectedEntry is the node shell over the leaf classifier.
func (n *Node) machineProtectedEntry(canonical string) bool {
	return n.browserEngine().ProtectedEntry(canonical)
}

// machineLeafResolution is the node alias for the no-follow leaf resolution.
type machineLeafResolution = filelocal.BrowserLeafResolution

func (n *Node) resolveMachineEntryNoFollow(asked, boundaryRoot string) (*machineLeafResolution, error) {
	return n.browserEngine().ResolveEntryNoFollow(asked, boundaryRoot)
}

func (n *Node) buildMachineEntry(displayPath, canonicalPath, rootPath string, info os.FileInfo) proto.MachineFileEntry {
	return n.browserEngine().BuildEntry(displayPath, canonicalPath, rootPath, info)
}

func (n *Node) machineUploadLimit() int64 {
	if n.machineFileUploadMaxBytes > 0 {
		return n.machineFileUploadMaxBytes
	}
	return proto.MachineFileUploadMaxBytes
}

func (n *Node) machineFileWrite(req proto.MachineFileWriteRequest) (*proto.MachineFileWriteResponse, error) {
	return n.browserEngine().WriteEdit(req)
}

func (n *Node) machineFileCreate(req proto.MachineFileCreateRequest) (*proto.MachineFileCreateResponse, error) {
	return n.browserEngine().Create(req)
}

func (n *Node) machineFileRename(req proto.MachineFileRenameRequest) (*proto.MachineFileRenameResponse, error) {
	return n.browserEngine().Rename(req)
}

func (n *Node) machineFileDelete(req proto.MachineFileDeleteRequest) (*proto.MachineFileDeleteResponse, error) {
	return n.browserEngine().Delete(req)
}

func (n *Node) machineFileUploadBegin(req proto.MachineFileUploadBeginRequest) (*proto.MachineFileUploadBeginResponse, error) {
	return n.browserEngine().UploadBegin(&n.mfUps.reg, req, n.machineUploadLimit())
}

func (n *Node) machineFileUploadChunk(req proto.MachineFileUploadChunkRequest) (*proto.MachineFileUploadChunkResponse, error) {
	resp, err := n.browserEngine().UploadChunk(&n.mfUps.reg, req)
	if errors.Is(err, filelocal.UploadRetired) {
		return nil, errUploadRetired
	}
	return resp, err
}

func (n *Node) machineFileUploadEnd(req proto.MachineFileUploadEndRequest) (*proto.MachineFileUploadEndResponse, error) {
	resp, err := n.browserEngine().UploadEnd(&n.mfUps.reg, req)
	if errors.Is(err, filelocal.UploadRetired) {
		return nil, errUploadRetired
	}
	return resp, err
}

func (n *Node) machineFileUploadAbort(req proto.MachineFileUploadAbortRequest) {
	n.browserEngine().UploadAbort(&n.mfUps.reg, req.UploadID)
}
