package local

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/machineops/local/machinefile"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// sensitiveConfirmData is the typed payload of the sensitive-file confirmation
// gate; its JSON key is part of the wire contract.
type sensitiveConfirmData struct {
	SensitiveReason string `json:"sensitive_reason"`
}

// changedFileData carries the fresh CAS tokens a client rebases against.
type changedFileData struct {
	Mtime    time.Time `json:"mtime"`
	SHA256   string    `json:"sha256"`
	Revision string    `json:"revision"`
	Size     int64     `json:"size"`
}

// existsData labels the conflicting entry name for the web FileOps UI.
type existsData struct {
	Name string `json:"name"`
}

// browserSensitiveConfirmError is the explicit-confirmation gate for edits to
// sensitive config/secret files.
func browserSensitiveConfirmError(reason string) error {
	data, _ := json.Marshal(sensitiveConfirmData{SensitiveReason: reason})
	return &rpc.Error{
		Code:    proto.CodeMachineFileSensitiveConfirm,
		Message: "explicit confirmation is required to modify or delete a sensitive file",
		Data:    data,
	}
}

// browserChangedError reports that a file moved after the editor opened it.
func browserChangedError(st os.FileInfo, sha string) error {
	data, _ := json.Marshal(changedFileData{
		Mtime:    st.ModTime().UTC(),
		SHA256:   sha,
		Revision: fileRevision(st),
		Size:     st.Size(),
	})
	return &rpc.Error{
		Code:    proto.CodeFileChanged,
		Message: "file was modified externally since it was opened",
		Data:    data,
	}
}

// browserExistsError matches the node errExists wire payload {"name": ...}.
func browserExistsError(name string) error {
	data, _ := json.Marshal(existsData{Name: name})
	return &rpc.Error{Code: proto.CodeExists, Message: fmt.Sprintf("%s already exists", name), Data: data}
}

// browserNotFoundError matches the node errNotFound message/code.
func browserNotFoundError(path string) error {
	return &rpc.Error{Code: proto.CodeNotFound, Message: fmt.Sprintf("%s is not there", path)}
}

// browserPreviewChangedError is the persistent-modification failure of the
// bounded preview retry loop.
var browserPreviewChangedError = &rpc.Error{Code: proto.CodeFileChanged, Message: "file changed during preview"}

// browserFileChangedMarker is the leaf-side marker for a pinned-file drift.
// The node shell translates it to the root errFileChanged sentinel so white-box
// errors.Is checks keep matching the shared nodekit value.
var browserFileChangedMarker = &rpc.Error{Code: proto.CodeFileChanged, Message: "file changed during download; reopen it to try again"}

// editCASMatches is the strict mtime + SHA-256 optimistic-concurrency rule the
// text save applies. The SHA comparison is case-insensitive because clients
// may echo the digest in either case. A non-empty expected revision is an
// additional gate. The decision is pure and unit-tested.
func editCASMatches(curMtime time.Time, curSHA string, curRev string, expectedMtime time.Time, expectedSHA, expectedRev string) bool {
	if !curMtime.Equal(expectedMtime.UTC()) || !strings.EqualFold(curSHA, strings.TrimSpace(expectedSHA)) {
		return false
	}
	if expectedRev != "" && curRev != expectedRev {
		return false
	}
	return true
}

// browserBoundaryError forwards to the shared machine-file policy error.
func browserBoundaryError(msg string) error { return machinefile.BoundaryError(msg) }

// SensitiveConfirmError is the exported sensitive-confirmation gate constructor.
func SensitiveConfirmError(reason string) error { return browserSensitiveConfirmError(reason) }

// ChangedFileError is the exported CAS changed-error constructor.
func ChangedFileError(st os.FileInfo, sha string) error { return browserChangedError(st, sha) }
