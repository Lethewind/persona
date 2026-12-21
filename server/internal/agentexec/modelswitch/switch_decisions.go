package modelswitch

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"github.com/nwverse/persona/server/internal/modelhttp"
	"github.com/nwverse/persona/server/internal/proto"
)

type SourceModel = sourceModel

// RanExecution builds the execution a resumed session ran on from its stored
// record and the in-memory app pick. It is pure: the caller supplies the
// previous record's fields and the picked model ("" when none).
func RanExecution(prev SourceModel, picked string) Execution {
	ex := Execution{
		Source:          prev.ModelSource,
		Model:           prev.Model,
		Fingerprint:     prev.ModelFingerprint,
		PlanThen:        prev.PlanThen,
		EnforceReadonly: prev.DispatchReadonly,
	}
	if picked != "" && picked != prev.Model && proto.ValidModelID(picked) {
		ex.Model, ex.Fingerprint = picked, ""
	}
	return ex
}

// SourceModel is the subset of a persisted session record RanExecution reads.
type sourceModel struct {
	ModelSource      modelhttp.Source
	Model            string
	ModelFingerprint string
	PlanThen         string
	DispatchReadonly bool
}

// SwitchNowElsewhereDecision classifies a session.switch/session.send request
// that switch_now must refuse because the session runs in an agent runtime or a
// terminal-only agent. It returns the refusal message with id filled in when the
// call must be dropped, "" when it does not apply.
func SwitchNowElsewhereDecision(method, id string, params json.RawMessage) string {
	const msg = "session %s runs in an agent runtime or is not a Claude Code agent Persona drives: it keeps its launcher"
	if method == "session.switch" {
		return fmt.Sprintf(msg, id)
	}
	if method != "session.send" {
		return ""
	}
	var o struct {
		SwitchNow bool `json:"switch_now"`
	}
	if json.Unmarshal(params, &o) != nil || !o.SwitchNow {
		return ""
	}
	return fmt.Sprintf(msg, id)
}

// CheckSwitchConfigDir decides whether a Claude config directory holds the
// conversation's newest transcript copy. It returns a refusal message when the
// switch must be refused, "" when it passes. known=false or no transcript yet
// passes (the start fails safely and the switch rolls back). id is the session
// the check runs for, used only in the diagnostic log.
func CheckSwitchConfigDir(id, transcriptPath, launcher, dir string, known bool, logf func(string, ...any)) string {
	if transcriptPath == "" {
		return ""
	}
	project := filepath.Dir(transcriptPath)
	projects := filepath.Dir(project)
	if filepath.Base(projects) != "projects" {
		return ""
	}
	if !known {
		if logf != nil {
			logf("session %s: launcher %s: its Claude config directory cannot be told; the switch goes ahead", id, launcher)
		}
		return ""
	}
	mine := filepath.Join(dir, "projects", filepath.Base(project), filepath.Base(transcriptPath))
	if FileExists(mine) && HoldsNewestCopy(mine, transcriptPath) {
		return ""
	}
	return fmt.Sprintf("launcher %s runs Claude Code with the config directory %s, and this conversation is in %s",
		launcher, dir, filepath.Dir(projects))
}

// FileExists reports whether path exists.
func FileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// HoldsNewestCopy reports whether copy's mod time is at least newest's.
func HoldsNewestCopy(copy, newest string) bool {
	c, err := os.Stat(copy)
	if err != nil {
		return false
	}
	m, err := os.Stat(newest)
	return err != nil || !m.ModTime().After(c.ModTime())
}
