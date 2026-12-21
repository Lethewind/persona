package modelswitch

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// ModelCommand is the line typed into Claude Code to switch the session to model.
func ModelCommand(model string) (string, error) {
	model = strings.TrimSpace(model)
	if !proto.ValidModelID(model) {
		return "", fmt.Errorf("invalid model %q", model)
	}
	return "/model " + model, nil
}

// ModelOutcome reads what Claude Code printed after /model <model>.
func ModelOutcome(screen, model string) error {
	flat := strings.Join(strings.Fields(screen), " ")
	if i := strings.LastIndex(flat, "/model "+model); i >= 0 {
		flat = flat[i:]
	}
	if strings.Contains(flat, "Set model to") {
		return nil
	}
	for _, bad := range []string{"not found", "Invalid model", "invalid model", "Unknown model", "not available", "does not exist"} {
		if strings.Contains(flat, bad) {
			return fmt.Errorf("Claude Code 没接受这个模型（%s），请在终端里确认", model)
		}
	}
	return ModelUnconfirmed{model}
}

// modelUnconfirmed is ModelOutcome's answer when neither change nor refusal shows.
type modelUnconfirmed struct{ model string }

// ModelUnconfirmed is the exported alias of modelUnconfirmed.
type ModelUnconfirmed = modelUnconfirmed

func (e modelUnconfirmed) Error() string {
	return fmt.Sprintf("模型可能没切到 %s，请在终端里确认", e.model)
}

// ModelRecordMost bounds how much of the transcript past the typing is read.
const ModelRecordMost = 4 << 20

// ModelRecorded reports whether the transcript at path records the switch and whether it was read.
func ModelRecorded(path string, offset int64, model string) (recorded, read bool) {
	if path == "" {
		return false, false
	}
	f, err := os.Open(path)
	if err != nil {
		return false, false
	}
	defer f.Close()
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return false, false
	}
	added, err := io.ReadAll(io.LimitReader(f, ModelRecordMost+1))
	if err != nil || len(added) > ModelRecordMost {
		return false, false
	}
	return ModelRecordIn(added, model), true
}

// ModelRecordIn reports whether added records the switch to model as carried out.
func ModelRecordIn(added []byte, model string) bool {
	i := bytes.LastIndex(added, []byte("<command-args>"+model+"</command-args>"))
	if i < 0 {
		return false
	}
	rest := added[i+1:]
	out := bytes.Index(rest, []byte("<local-command-std"))
	if out < 0 {
		return false
	}
	if next := bytes.Index(rest, []byte("<command-name>")); next >= 0 && next < out {
		return false
	}
	return bytes.HasPrefix(rest[out:], []byte("<local-command-stdout>Set model to"))
}

// ModelPicker reports whether Claude Code's /model picker is on screen.
func ModelPicker(screen string) bool {
	return strings.Contains(screen, "Select model") || (strings.Contains(screen, "Enter to confirm") && strings.Contains(screen, "Esc to exit"))
}

// PendingModel is a model the app switched to and the transcript has not shown yet.
type pendingModel struct {
	Model string
	From  string
	At    time.Time
}

// PendingModel is the exported alias of pendingModel.
type PendingModel = pendingModel

// PendingModelTTL bounds how long a pick stands in for the transcript.
const PendingModelTTL = time.Hour

// AwaitedModel is a typed /model switch awaiting transcript confirmation.
type awaitedModel struct {
	Model, From string
	Path        string
	Offset      int64
	Checked     int64
	At          time.Time
}

// AwaitedModel is the exported alias of awaitedModel.
type AwaitedModel = awaitedModel

// AwaitedModelTTL bounds how long a typed switch is looked for.
const AwaitedModelTTL = 5 * time.Minute
