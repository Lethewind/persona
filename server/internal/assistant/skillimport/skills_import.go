package skillimport

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/memorycontrols/provenance"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/assistantskills"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

const methodSkillsImport = "skills.import"

type skillImportInput struct {
	assistantskills.ImportRequest
	Environment string `json:"environment,omitempty"`
}

type skillImportOutput struct {
	assistantskills.ImportResult
	Environment string `json:"environment"`
	Machine     string `json:"machine"`
}

type skillImportTarget struct {
	machine, name, dir, cwd, scope, environment string
}

func (c *Component) skillImportTarget(ctx context.Context) (skillImportTarget, error) {
	return c.skillImportTargetFor(ctx, "")
}

func (c *Component) skillImportTargetFor(ctx context.Context, explicitMachine string) (skillImportTarget, error) {
	explicit := strings.TrimSpace(explicitMachine)
	machine := explicit
	if machine == "" {
		machine = c.host.AssistantMachine(ctx)
	}
	d, ok := c.host.Device(ctx, machine)
	if !ok || machine == "" || d.Home == "" {
		if explicit != "" {
			return skillImportTarget{}, assistantwire.ErrNoDevice
		}
		return skillImportTarget{}, c.host.MissingAssistantMachine(ctx)
	}
	id := c.host.AssistantID()
	if id == "" {
		id = assistantwire.AssistantID
	}
	cwd := c.host.AssistantCwd(d)
	scope := id + "\x00" + machine
	sum := sha256.Sum256([]byte(scope + "\x00" + cwd))
	return skillImportTarget{machine, d.Name, c.host.AssistantRel(), cwd, scope, hex.EncodeToString(sum[:])}, nil
}

func skillProvenanceScope(target skillImportTarget) string {
	return assistantwire.MachineArtifactScope(wireids.MachineID(target.machine), target.cwd, "")
}

func skillArtifactID(target skillImportTarget, name string) assistantwire.ProvenanceArtifactID {
	return assistantwire.BuildProvenanceArtifactID(assistantwire.ArtifactKindSharedSkill, skillProvenanceScope(target), name)
}

// ImportSkill answers POST /api/v1/skills/import, which the root registers: a full-access caller's preview, install,
// cancel, undo or status of a skill ZIP on the assistant's computer, in the assistant's directory there.
func (c *Component) ImportSkill(w http.ResponseWriter, r *http.Request) {
	if !requestrole.Full(r) {
		apierr.Write(w, http.StatusForbidden, errors.New(http.StatusText(http.StatusForbidden)))
		return
	}
	before, err := c.skillImportTarget(r.Context())
	if err != nil {
		apierr.Call(w, err)
		return
	}
	var in skillImportInput
	// Base64 plus JSON framing fits below 6 MiB. Unknown fields reject browser-selected machines or paths.
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 6<<20))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&in); err != nil {
		status := http.StatusBadRequest
		var large *http.MaxBytesError
		if errors.As(err, &large) {
			status = http.StatusRequestEntityTooLarge
		}
		apierr.WriteCode(w, status, "skill_import_request", errors.New("skill_import_request"))
		return
	}
	if decoder.Decode(new(any)) != io.EOF || len(in.Archive) > assistantskills.MaxImportZIP ||
		!validSkillImport(in) {
		apierr.WriteCode(w, http.StatusBadRequest, "skill_import_request", errors.New("skill_import_request"))
		return
	}
	pStore, hasProv := provenance.StoreOf(c.host.Store())
	if hasProv && (in.Op == "install" || in.Op == "undo") && in.Reference != "" && in.Environment != "" {
		statusOut, statusErr := c.runSkillImport(r.Context(), before, skillImportInput{
			ImportRequest: assistantskills.ImportRequest{Op: "status", Reference: in.Reference},
			Environment:   in.Environment,
		})
		if statusErr == nil && statusOut.Name != "" {
			var out skillImportOutput
			err = provenance.WithArtifactLock(pStore, skillArtifactID(before, statusOut.Name), func() error {
				var runErr error
				out, runErr = c.runSkillImport(r.Context(), before, in)
				if runErr != nil {
					return runErr
				}
				c.recordImportProvenance(r.Context(), before, "", assistantwire.ProvenanceSourceOwnerManual, "owner", in, out, out.Name == statusOut.Name)
				return nil
			})
			if err != nil {
				writeSkillImportError(w, err)
				return
			}
			apierr.WriteJSON(w, out)
			return
		}
	}
	out, err := c.runSkillImport(r.Context(), before, in)
	if err != nil {
		writeSkillImportError(w, err)
		return
	}
	c.recordImportProvenance(r.Context(), before, "", assistantwire.ProvenanceSourceOwnerManual, "owner", in, out, false)
	apierr.WriteJSON(w, out)
}

func (c *Component) recordImportProvenance(ctx context.Context, target skillImportTarget, sessionRef string, source assistantwire.ProvenanceSource, author string, in skillImportInput, out skillImportOutput, locked bool) {
	pStore, ok := provenance.StoreOf(c.host.Store())
	if !ok || out.Name == "" {
		return
	}
	author = strings.TrimSpace(author)
	if author == "" {
		if source.IsOwner() {
			author = "owner"
		} else {
			author = "skill_import_tool"
		}
	}
	provScope := skillProvenanceScope(target)
	record := provenance.RecordVersion
	if locked {
		record = provenance.RecordVersionLocked
	}
	switch {
	case in.Op == "install" && out.Status == "installed":
		if len(in.Archive) > db.ArtifactSkillArchiveMaxRawBytes {
			c.host.Logf("provenance: skipping skill snapshot %s: archive %d bytes exceeds %d-byte provenance limit",
				out.Name, len(in.Archive), db.ArtifactSkillArchiveMaxRawBytes)
			return
		}
		req := provenance.NewWriteRequest(
			assistantwire.ArtifactKindSharedSkill, provScope, out.Name, source,
			base64.StdEncoding.EncodeToString(in.Archive),
		).WithAuthor(author).WithMachine(wireids.MachineID(target.machine)).WithSessionRef(sessionRef).WithNote("skill_import install")
		if _, err := record(ctx, pStore, req); err != nil {
			c.host.Logf("provenance: record skill install %s: %v", out.Name, err)
		}
	case in.Op == "undo" && out.Status == "undone":
		req := provenance.NewWriteRequest(
			assistantwire.ArtifactKindSharedSkill, provScope, out.Name, assistantwire.ProvenanceSourceOwnerRollback, "",
		).WithAuthor(author).WithMachine(wireids.MachineID(target.machine)).WithSessionRef(sessionRef).WithNote("skill_import undo")
		if _, err := record(ctx, pStore, req); err != nil {
			c.host.Logf("provenance: record skill undo %s: %v", out.Name, err)
		}
	}
}

// SyncSkillArchive evaluates the provenance overwrite guard for an automated skill_sync update,
// staging the archive without touching disk in enforce mode when the skill is owner-pinned,
// or restoring and recording a skill_sync version when allowed.
func (c *Component) SyncSkillArchive(ctx context.Context, sessionRef, name string, rawArchive []byte) (provenance.GuardDecision, error) {
	expectedName := strings.TrimSpace(name)
	if expectedName == "" || len(rawArchive) == 0 || len(rawArchive) > assistantskills.MaxImportZIP {
		return provenance.GuardDecision{}, &rpc.Error{Code: "skill_import_request", Message: "invalid skill archive for sync"}
	}
	if len(rawArchive) > db.ArtifactSkillArchiveMaxRawBytes {
		return provenance.GuardDecision{}, db.ErrArtifactContentTooLarge
	}
	target, err := c.skillImportTarget(ctx)
	if err != nil {
		return provenance.GuardDecision{}, err
	}
	archiveB64 := base64.StdEncoding.EncodeToString(rawArchive)
	provScope := skillProvenanceScope(target)
	req := provenance.NewWriteRequest(
		assistantwire.ArtifactKindSharedSkill, provScope, expectedName,
		assistantwire.ProvenanceSourceSkillSync, archiveB64,
	).WithAuthor("skill_sync").WithMachine(wireids.MachineID(target.machine)).WithSessionRef(sessionRef).WithNote("automated skill_sync")
	pStore, hasProv := provenance.StoreOf(c.host.Store())
	decision, _ := provenance.GuardAutomatedWriteLocked(ctx, nil, req, nil)
	err = provenance.WithArtifactLock(pStore, req.ArtifactID(), func() error {
		if hasProv {
			var gerr error
			decision, gerr = provenance.GuardAutomatedWriteLocked(ctx, pStore, req, c.host.Logf)
			if gerr != nil {
				return gerr
			}
			if !decision.Allowed() {
				return nil
			}
		}
		if err := c.restoreArchiveToTarget(ctx, target, expectedName, rawArchive); err != nil {
			return err
		}
		if hasProv {
			if _, rerr := provenance.RecordVersionLocked(ctx, pStore, req); rerr != nil {
				c.host.Logf("provenance: record skill sync %s: %v", expectedName, rerr)
			}
		}
		return nil
	})
	if err != nil {
		return provenance.GuardDecision{}, err
	}
	return decision, nil
}

// RestoreArchive replays a versioned base64 ZIP snapshot onto the artifact's recorded machine
// via the controlled skills.import restore path, verifying machine/scope parity and expected_name
// without touching a different machine when the assistant has switched computers.
func (c *Component) RestoreArchive(ctx context.Context, machineID wireids.MachineID, recordedScope, name, archiveB64 string) error {
	expectedName := strings.TrimSpace(name)
	if expectedName == "" {
		return &rpc.Error{Code: "skill_import_request", Message: "missing skill name for restore"}
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(archiveB64))
	if err != nil || len(raw) == 0 || len(raw) > assistantskills.MaxImportZIP {
		return &rpc.Error{Code: "skill_import_request", Message: "invalid skill archive snapshot for " + expectedName}
	}
	explicitMachine := strings.TrimSpace(string(machineID))
	parsedMachine, _, _, scoped := assistantwire.ParseMachineArtifactScope(recordedScope)
	if explicitMachine == "" && parsedMachine != "" {
		explicitMachine = string(parsedMachine)
	}
	if scoped && explicitMachine == "" {
		return provenance.ErrInvalidRequest
	}
	target, err := c.skillImportTargetFor(ctx, explicitMachine)
	if err != nil {
		return err
	}
	if scoped && skillProvenanceScope(target) != strings.TrimSpace(recordedScope) {
		return provenance.ErrConflict
	}
	return c.restoreArchiveToTarget(ctx, target, expectedName, raw)
}

func (c *Component) restoreArchiveToTarget(ctx context.Context, target skillImportTarget, expectedName string, raw []byte) error {
	out, err := c.runSkillImport(ctx, target, skillImportInput{
		ImportRequest: assistantskills.ImportRequest{
			Op:           "restore",
			Archive:      raw,
			ExpectedName: expectedName,
		},
		Environment: target.environment,
	})
	if err != nil {
		return err
	}
	if out.Name != expectedName {
		return &rpc.Error{Code: "skill_import_request", Message: "skill archive name mismatch: got " + out.Name + ", want " + expectedName}
	}
	return nil
}

func validSkillImport(in skillImportInput) bool {
	if in.ExpectedName != "" {
		return false
	}
	switch in.Op {
	case "preview", "install", "cancel", "undo", "status":
		return true
	}
	return false
}

// The HTTP and MCP entry points share target locking, node calls and error handling.
// The lock is never held while waiting for a person's confirmation.
func (c *Component) runSkillImport(ctx context.Context, before skillImportTarget, in skillImportInput) (skillImportOutput, error) {
	var empty skillImportOutput
	change := c.host.SettingsChange()
	change.Lock()
	defer change.Unlock()
	var target skillImportTarget
	var err error
	if in.Op == "restore" {
		target, err = c.skillImportTargetFor(ctx, before.machine)
	} else {
		target, err = c.skillImportTarget(ctx)
	}
	if err != nil {
		return empty, err
	}
	if target != before || (in.Op != "preview" && in.Environment != target.environment) {
		return empty, &rpc.Error{Code: "skill_environment_changed", Message: "skill_environment_changed"}
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	var out assistantskills.ImportResult
	params := map[string]any{"dir": target.dir, "scope": target.scope, "op": in.Op, "archive": in.Archive, "reference": in.Reference}
	if in.ExpectedName != "" {
		params["expected_name"] = in.ExpectedName
	}
	if err := c.host.Call(ctx, target.machine, methodSkillsImport, params, &out); err != nil {
		return empty, cleanSkillImportError(err)
	}
	return skillImportOutput{out, target.environment, target.name}, nil
}

func cleanSkillImportError(err error) error {
	var coded *rpc.Error
	isRPC := errors.As(err, &coded)
	if err.Error() == "unknown method skills.import" || (isRPC && (coded.Code == "unknown_method" || coded.Message == "unknown method skills.import")) {
		return &rpc.Error{Code: "node_outdated", Message: "node_outdated"}
	}
	if isRPC && strings.HasPrefix(coded.Code, "skill_") {
		return &rpc.Error{Code: coded.Code, Message: coded.Code}
	}
	if errors.Is(err, apierr.ErrOffline) || isRPC && coded.Code != "" {
		return err
	}
	return &rpc.Error{Code: apierr.NodeCode(err), Message: apierr.NodeCode(err)}
}

func writeSkillImportError(w http.ResponseWriter, err error) {
	var coded *rpc.Error
	if errors.As(err, &coded) && coded.Code == "node_outdated" {
		apierr.WriteCode(w, http.StatusConflict, coded.Code, errors.New(coded.Code))
	} else if errors.As(err, &coded) && strings.HasPrefix(coded.Code, "skill_") {
		status := http.StatusUnprocessableEntity
		switch coded.Code {
		case "skill_conflict", "skill_import_expired", "skill_import_changed", "skill_environment_changed", "skill_undo_changed":
			status = http.StatusConflict
		case "skill_import_busy":
			status = http.StatusTooManyRequests
		case "skill_import_io":
			status = http.StatusInternalServerError
		case "skill_import_request":
			status = http.StatusBadRequest
		}
		apierr.WriteCode(w, status, coded.Code, errors.New(coded.Code))
	} else {
		apierr.Call(w, err)
	}
}
