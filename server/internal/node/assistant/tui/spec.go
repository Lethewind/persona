package tui

import (
	"bytes"
	"context"
	"encoding/json"
	"os/exec"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/modelpool"
	sessionassistant "github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
)

// Interactive Claude Code for assistant conversations (#10058, docs/assistant/assistant.md "Interactive Claude Code").
//
// With the assistant's claude_interactive setting on, the manager sends claude_interactive with every assistant.send
// (modelExecution.Interactive), and a Claude conversation's process is `personad assistant-tui` instead of `claude -p`.
// It runs the same launcher command with the same flags, less the print-mode ones, as interactive Claude Code in a
// private tmux server, and speaks to the node in the stream-json `claude -p` speaks (bridge.go), so nothing else here
// changes. It reads its spec as the first line on its stdin (Spec): the print-mode command is in it too, and a bridge
// whose interactive start fails runs that one in its place and says so first (a persona_tui_fallback line,
// FallbackSubtype), so the message the node wrote is delivered either way and the switch is visible: in the node's
// log and in the conversation's execution report (assistantExecution's mode and mode_note).
//
// Permission mode and effort are start flags in an interactive process: a change resumes the conversation in a new
// process, as bypassPermissions always has (needsRestartForLocked, SettingsEdit). Guests, a meeting's room, a
// supervision round (--resume-session-at is print-only), a warm spare and Codex keep what they run on.

// Lines the bridge prints besides what claude -p prints: its interactive Claude Code is ready, or it gave up on it and
// runs claude -p instead.
const (
	tuiReadySubtype = "persona_tui_ready"
	FallbackSubtype = "persona_tui_fallback"
)

// specWire is the stdin JSON shape; its tags and omitempty rules are the wire format the bridge reads. It is
// unexported so the package's exported Spec is an embedded record without exported fields.
type specWire struct {
	Session       string    `json:"session"`
	Cwd           string    `json:"cwd"`
	ConfigDirs    []string  `json:"config_dirs"`
	Resume        bool      `json:"resume"`
	AcceptBypass  bool      `json:"accept_bypass"`
	TUI           []string  `json:"tui"`
	Print         []string  `json:"print"`
	SubmitConfirm *bool     `json:"submit_confirm,omitempty"`
	InputJournal  string    `json:"input_journal,omitempty"`
	InputLaunch   string    `json:"input_launch,omitempty"`
	Started       time.Time `json:"started,omitzero"`
}

// Spec is what a bridge runs: the conversation, where its transcript may be, and its two commands. The embedded
// wire shape keeps the JSON format and promotion lets encoding/json read and write it without a second copy.
type Spec struct {
	specWire
}

// NewSpec builds a bridge spec from the start values. Command fills the two commands and start time.
func NewSpec(session, cwd string, configDirs []string, resume, acceptBypass bool, submitConfirm *bool, inputJournal, inputLaunch string) Spec {
	return Spec{specWire: specWire{
		Session:       session,
		Cwd:           cwd,
		ConfigDirs:    configDirs,
		Resume:        resume,
		AcceptBypass:  acceptBypass,
		SubmitConfirm: submitConfirm,
		InputJournal:  inputJournal,
		InputLaunch:   inputLaunch,
	}}
}

// WithStartModes are a start's flags with the permission mode and effort it starts in, for a process that takes no
// control request to set them: an interactive one, and the print-mode one its bridge may run instead.
func WithStartModes(args []string, mode, effort string) []string {
	return sessionassistant.WithStartModes(args, mode, effort)
}

// Args are a print-mode start's flags as an interactive start's: without the print-only ones.
func Args(args []string) []string { return sessionassistant.TUIArgs(args) }

// Command is the bridge's command for a conversation whose interactive start is tui and whose print-mode start is
// print (both from assistantCLICommand), and the spec line to write first on its stdin.
func Command(bin string, spec Spec, tui, print *exec.Cmd) (*exec.Cmd, []byte) {
	spec.TUI, spec.Print, spec.Started = tui.Args, print.Args, time.Now()
	if spec.Cwd == "" {
		spec.Cwd = print.Dir
	}
	line, _ := json.Marshal(spec)
	cmd := exec.Command(bin, "assistant-tui")
	cmd.Dir, cmd.Env = print.Dir, print.Env
	return cmd, append(line, '\n')
}

// FallbackLine says line is the bridge's fallback notice ({"reason":…,"subtype":"persona_tui_fallback",…}).
func FallbackLine(line []byte) bool {
	return bytes.Contains(line, []byte(`"subtype":"`+FallbackSubtype+`"`))
}

// control is a control request the node writes.
type control struct {
	Type      string         `json:"type"`
	RequestID string         `json:"request_id"`
	Request   map[string]any `json:"request"`
}

type ownerInputKey struct{}
type hubTimeKey struct{}

// WithOwnerInput carries the client_msg_id of a message a person's own app sent (the hub's recover_owner_input).
func WithOwnerInput(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, ownerInputKey{}, id)
}

// WithHubTime carries the hub input time the stop check compares against.
func WithHubTime(ctx context.Context, at time.Time) context.Context {
	return context.WithValue(ctx, hubTimeKey{}, at)
}

// HubTime returns the hub input time the sender put on the context.
func HubTime(ctx context.Context) (time.Time, bool) {
	at, ok := ctx.Value(hubTimeKey{}).(time.Time)
	return at, ok
}

// effortAuto is the model pool's "auto" effort, kept here for the start-mode rule.
const effortAuto = modelpool.EffortAuto
