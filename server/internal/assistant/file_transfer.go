package assistant

import (
	"context"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/assistant/attachments"
	"github.com/nwverse/persona/server/internal/assistant/filetransfer"
	"github.com/nwverse/persona/server/internal/assistant/logicalhistory"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/proto"
)

// file_transfer (#14683, docs/protocol/file-transfer.md "Agents and the assistant"): an Agent or an assistant
// conversation copies a file or a folder between its own computer and another of the user's, in one call.
// One end is always the caller's physical computer; core validation and formatting live in assistant/filetransfer.

const fileTransferTool = "file_transfer"

func (s *Service) fileTransferTools(ctx context.Context) []proto.Tool {
	if s.logicalHistory().PhysicalDevices() == nil || !s.hello(ctx).Agents.FileTransfer.On() {
		return nil
	}
	return toolsNamed([]string{fileTransferTool})
}

func (s *Service) fileTransferToolCall(ctx context.Context, machine, session string, args json.RawMessage, assistant bool) proto.ToolResult {
	text, err := s.fileTransfer(ctx, machine, session, args, assistant)
	if err != nil {
		return proto.TextResult(err.Error(), true)
	}
	return proto.TextResult(text, false)
}

// fileTransferCallerMachine returns the physical computer running this turn so logical conversations whose
// public root moved or was removed still transfer from/to their active physical host.
func (s *Service) fileTransferCallerMachine(ctx context.Context, machine, session string, assistant bool) string {
	if caller, ok := ctx.Value(logicalhistory.LogicalAuthenticatedKey{}).(logicalhistory.LogicalAuthenticated); ok &&
		caller.Machine == machine && caller.Session == session && caller.Current() && caller.PhysicalMachine != "" {
		return caller.PhysicalMachine
	}
	if assistant && machine != "" && session != "" {
		if exec := s.logicalExecutionMachine(ctx, machine, session); exec != "" {
			return exec
		}
	}
	return machine
}

func (s *Service) fileTransfer(ctx context.Context, machine, session string, args json.RawMessage, assistant bool) (string, error) {
	var phys filetransfer.Physical
	if d := s.logicalHistory().PhysicalDevices(); d != nil {
		phys = d
	}
	raw := s.devices(ctx)
	catalog := make([]devices.Summary, len(raw))
	for i, m := range raw {
		catalog[i] = devices.Summary{ID: m.ID, Name: m.Name, SSHHost: m.SSHHost, Home: m.Home, Online: m.Online}
	}
	return filetransfer.Execute(ctx, s.hello(ctx).Agents.FileTransfer.On(), phys, catalog,
		s.fileTransferCallerMachine(ctx, machine, session, assistant), session, assistant, args, s.sameMachine, s.machineTrust)
}

// attachments is how the pictures and files the user gave the assistant reach an agent on another of the user's
// computers (#2437, internal/assistant/attachments). It holds no state, so the root makes one on each use; the
// forwarders below keep the callers in tools.go, tasks_plan.go, tasks_placement.go, task_files.go and
// visual_evidence.go unchanged.
func (s *Service) attachments() *attachments.Component { return attachments.New(attachmentsHost{s, s}) }

// attachmentsHost is the attachments' Host: the Service it forwards to, held in a field so that the compiler writes
// the adapter no wrapper for each of the Service's methods.
type attachmentsHost struct {
	platform.Base
	s *Service
}

var _ attachments.Host = attachmentsHost{}

func (h attachmentsHost) Machine(id string) (home, dataDir string, ok bool) {
	m, ok := h.s.fleetMachine(id)
	return m.Home, m.DataDir, ok
}

func (h attachmentsHost) SameMachine(a string, b string) bool { return h.s.sameMachine(a, b) }

func (h attachmentsHost) UploadBytesInto(ctx context.Context, machine string, name string, data []byte, dest string) (string, error) {
	return h.s.uploadBytesInto(ctx, machine, name, data, dest)
}

// handedAttachments are the attachments as they reach the agent's computer: attachments.Handed, with the root's
// said and text.
type handedAttachments attachments.Handed

func (h handedAttachments) said() string { return attachments.Handed(h).Said() }

func (h handedAttachments) text() string { return attachments.Handed(h).Text() }

func cleanAttachments(in []string) ([]string, error) { return attachments.Clean(in) }

func withAttachments(text string, h handedAttachments) string {
	return attachments.With(text, attachments.Handed(h))
}

func sanitizeAttachmentName(raw string) string { return attachments.SanitizeName(raw) }

func (s *Service) checkAttachments(ctx context.Context, from, self string, paths []string) ([]string, error) {
	return s.attachments().Check(ctx, from, self, paths)
}

func (s *Service) mentionedAttachments(ctx context.Context, from, self, text string, named []string) []string {
	return s.attachments().Mentioned(ctx, from, self, text, named)
}

func (s *Service) handAttachments(ctx context.Context, from, to string, named, mentioned []string) handedAttachments {
	return handedAttachments(s.attachments().Hand(ctx, from, to, named, mentioned))
}

func (s *Service) readAttachment(ctx context.Context, machine, p string) (name, mime string, data []byte, err error) {
	return s.attachments().Read(ctx, machine, p)
}
