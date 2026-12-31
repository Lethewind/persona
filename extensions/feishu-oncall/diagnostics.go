package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

type diagnosticRequest struct {
	CaseID string `json:"case_id"`
	RunID  string `json:"run_id"`
	Source string `json:"source"`
	ID     string `json:"id"`
	Grant  string `json:"grant,omitempty"`
	caller string
}

// An explicit source label takes precedence over a bare ID prefix. Case
// history never expands a new run's authority, even for a follow-up.
var diagnosticID = regexp.MustCompile(`(?i)(?:^|[\s?&,(])(?:(log_id|trace_id|rule_id|alarm_rule_id)\s*[=:]\s*([a-z0-9][a-z0-9_-]{3,63})|((?:trace|log|req)[_-][a-z0-9_-]{4,64}))(?:$|[\s,;)&!?])`)

func (q diagnosticRequest) inScope(trigger string) bool {
	if q.ID == "" {
		return false
	}
	for trigger != "" {
		span := diagnosticID.FindStringSubmatchIndex(trigger)
		if span == nil {
			return false
		}
		label, id := "", ""
		if span[2] >= 0 {
			label = strings.ToLower(trigger[span[2]:span[3]])
			id = trigger[span[4]:span[5]]
			trigger = trigger[span[5]:]
		} else {
			id = trigger[span[6]:span[7]]
			label = "log_id"
			if strings.HasPrefix(strings.ToLower(id), "trace") {
				label = "trace_id"
			}
			trigger = trigger[span[7]:]
		}
		if id == q.ID {
			switch label {
			case "log_id":
				return q.Source == "logs"
			case "trace_id":
				return q.Source == "trace"
			case "rule_id", "alarm_rule_id":
				return q.Source == "alarm_rule"
			}
		}
	}
	return false
}

// Persona omits conversation_id on delegated reads. Give only the issuing
// conversation a run-scoped capability to pass to its bound read-only worker.
// Completion, rebinding and process restart all invalidate it.
var grantKey = []byte(rand.Text())

func diagnosticGrant(j *oncallPersonaJob) string {
	mac := hmac.New(sha256.New, grantKey)
	_ = json.NewEncoder(mac).Encode([]string{j.ID, j.CaseID, j.RunID, j.callerConversationID, j.PersonaSessionID, j.ChatID, j.ThreadID, j.TriggerText})
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func (b *feishuBot) canBindDiagnostics(runID, caller string) bool {
	j, err := b.store.GetPersonaJobByRun(runID)
	return err == nil && j != nil && caller != "" && caller == j.callerConversationID && j.Status == "dispatched" && b.isAllowedChat(j.ChatID)
}

func (b *feishuBot) boundResult(c *oncallCase, runID, caller string) map[string]any {
	result := map[string]any{"ok": true, "case": c}
	if b.cfg.EvidenceMode == modeTools && b.canBindDiagnostics(runID, caller) {
		j, err := b.store.GetPersonaJobByRun(runID)
		if err == nil && j != nil && j.CaseID == c.ID && j.PersonaSessionID != "" && caller == j.callerConversationID {
			result["grant"] = diagnosticGrant(j)
		}
	}
	return result
}

func (b *feishuBot) diagnose(ctx context.Context, req wire.MCPToolCallParams) (string, error) {
	if !b.cfg.diagnosticEnabled() {
		return "", errors.New("diagnostics require main collection or dedicated read-only mode")
	}
	var q diagnosticRequest
	dec := json.NewDecoder(bytes.NewReader(req.Args))
	dec.DisallowUnknownFields()
	if !json.Valid(req.Args) || dec.Decode(&q) != nil || q.RunID == "" || q.CaseID == "" || q.ID == "" {
		return "", errors.New("invalid diagnostic arguments")
	}
	q.caller = string(req.ConversationID)
	if !b.canDiagnose(q) {
		return "", errors.New("check the active case, run, caller, source and current trigger ID")
	}
	ctx, cancel := context.WithTimeout(ctx, 50*time.Second)
	defer cancel()
	started := time.Now()
	data, err := b.queryReader(ctx, q)
	if err != nil {
		b.recordQuery(q, started, "", err)
		return "", err
	}
	if !b.canDiagnose(q) {
		return "", errors.New("run ended or query permissions changed")
	}
	b.recordQuery(q, started, data, nil)
	return data, nil
}

func (b *feishuBot) canDiagnose(q diagnosticRequest) bool {
	r, err := b.store.GetRun(q.RunID)
	if err != nil || r == nil || r.CaseID != q.CaseID || r.Status != "running" {
		return false
	}
	j, err := b.store.GetPersonaJobByRun(q.RunID)
	if err != nil || j == nil || j.CaseID != q.CaseID || j.Status != "dispatched" || j.MessageID != r.TriggerMessageID || !b.isAllowedChat(j.ChatID) || j.callerConversationID == "" {
		return false
	}
	switch b.cfg.EvidenceMode {
	case modeMain:
		if q.caller != j.callerConversationID || q.Grant != "" {
			return false
		}
	case modeTools:
		if j.PersonaSessionID == "" || (q.caller != "" && q.caller != j.PersonaSessionID) || !hmac.Equal([]byte(q.Grant), []byte(diagnosticGrant(j))) {
			return false
		}
	default:
		return false
	}
	c, err := b.store.GetCase(q.CaseID)
	return err == nil && c != nil && c.Status != "closed" && c.ChatID == j.ChatID && c.ThreadID == j.ThreadID && q.inScope(j.TriggerText)
}

type diagnosticOutput struct{ buf bytes.Buffer }

func (b *diagnosticOutput) Write(p []byte) (int, error) {
	if b.buf.Len()+len(p) > 64<<10 {
		return 0, errors.New("diagnostic response too large")
	}
	return b.buf.Write(p)
}

// Only the operator selects executables. The caller supplies a source and a scoped ID.
func (c extConfig) adapters() (map[string]string, error) {
	paths := map[string]string{}
	if strings.TrimSpace(c.DiagnosticCommands) == "" {
		return paths, nil
	}
	if json.Unmarshal([]byte(c.DiagnosticCommands), &paths) != nil || paths == nil {
		return nil, errors.New("diagnostic_commands must be a JSON object")
	}
	for source, path := range paths {
		switch source {
		case "logs", "trace", "alarm_rule":
		default:
			return nil, errors.New("unknown diagnostic source")
		}
		if !filepath.IsAbs(path) || filepath.Clean(path) != path || strings.ContainsAny(path, "\x00\n\r") {
			return nil, errors.New("expected an absolute adapter path")
		}
	}
	return paths, nil
}

func adapterReady(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.Mode().IsRegular() && st.Mode().Perm()&0111 != 0
}

func (c extConfig) diagnosticHealth() string {
	paths, err := c.adapters()
	if err != nil {
		return "invalid configuration"
	}
	var checks []string
	for _, key := range []string{"logs", "trace", "alarm_rule"} {
		status := "disabled"
		if p, ok := paths[key]; ok {
			status = "unavailable"
			if adapterReady(p) {
				status = "visible"
			}
		}
		checks = append(checks, key+"="+status)
	}
	return strings.Join(checks, " ")
}

func (q diagnosticRequest) query(ctx context.Context, c extConfig) (string, error) {
	paths, err := c.adapters()
	if err != nil {
		return "", err
	}
	path := paths[q.Source]
	if !adapterReady(path) {
		return "", errors.New("read-only adapter unavailable")
	}
	dir, err := os.MkdirTemp("", "feishu-oncall-")
	if err != nil {
		return "", errors.New("cannot create temporary directory")
	}
	defer os.RemoveAll(dir)
	cmd := exec.CommandContext(ctx, path, "--source", q.Source, "--id", q.ID)
	cmd.Dir = dir
	cmd.Env = []string{"HOME=" + dir, "TMPDIR=" + dir, "PATH=/usr/bin:/bin", "LANG=C"}
	cmd.WaitDelay = 2 * time.Second
	var out diagnosticOutput
	cmd.Stdout = &out
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", errors.New("diagnostic query failed")
	}
	return q.summary(out.buf.Bytes())
}

var noEvidence = errors.New("no matching diagnostic evidence")

// Return only typed counters and a fixed status. Ignore all raw text and unknown fields.
func (q diagnosticRequest) summary(raw []byte) (string, error) {
	var x struct {
		ID       string  `json:"id"`
		Status   string  `json:"status"`
		Count    *uint64 `json:"count,omitempty"`
		Errors   *uint64 `json:"errors,omitempty"`
		Duration *uint64 `json:"duration_ms,omitempty"`
	}
	if json.Unmarshal(raw, &x) != nil || x.ID != q.ID || x.Count != nil && x.Errors != nil && *x.Errors > *x.Count {
		return "", noEvidence
	}
	switch x.Status {
	case "ok", "error", "warning", "critical", "firing", "resolved":
	default:
		return "", noEvidence
	}
	data, err := json.Marshal(struct {
		Source  string `json:"source"`
		Summary any    `json:"summary"`
	}{q.Source, x})
	return string(data), err
}
