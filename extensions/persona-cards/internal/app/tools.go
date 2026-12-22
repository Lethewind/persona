package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/persona-cards/internal/cards"
	"github.com/nwverse/persona-extensions/extensions/persona-cards/internal/i18n"
	"github.com/nwverse/persona-extensions/extensions/persona-cards/internal/store"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// tools are the read tools by id. Every tool is a read: personacards_save and accepting a proposal only ask, and the hub's
// own confirmation card on the owner's phone is the one approval (a write tool would ask the owner twice).
func (p *Plugin) tools() map[string]func(context.Context, state, json.RawMessage, string) (string, error) {
	return map[string]func(context.Context, state, json.RawMessage, string) (string, error){
		ToolGet:       p.toolGet,
		ToolScan:      p.toolScan,
		ToolPreview:   p.toolPreview,
		ToolSave:      p.toolSave,
		ToolProposals: p.toolProposals,
	}
}

// mcpTools is the mcp_tools namespace.
func (p *Plugin) mcpTools(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	switch method {
	case "call":
		var params wire.MCPToolCallParams
		if err := json.Unmarshal(raw, &params); err != nil {
			return nil, coded("invalid_params", err.Error())
		}
		f, ok := p.tools()[string(params.Contribution)]
		if !ok {
			return nil, ext.NoContribution(string(params.Contribution))
		}
		s, err := p.state()
		if err != nil {
			return nil, coded("not_ready", err.Error())
		}
		text, err := f(ctx, s, json.RawMessage(params.Args), string(params.ConversationID))
		if err != nil {
			var e *ext.Error
			if errors.As(err, &e) {
				return nil, e
			}
			return nil, coded("failed", err.Error())
		}
		return wire.MCPToolCallResult{Text: text}, nil
	case "describe", "do":
		var params wire.MCPToolCallParams
		_ = json.Unmarshal(raw, &params)
		if _, ok := p.tools()[string(params.Contribution)]; ok {
			return nil, coded("unsupported", string(params.Contribution)+" is a read tool: call it")
		}
		return nil, ext.NoContribution(string(params.Contribution))
	}
	return nil, ext.UnknownMethod(ext.MCPToolsNamespace + "." + method)
}

// decodeArgs decodes a tool's arguments, refusing a field the tool does not declare and trailing JSON.
func decodeArgs(raw json.RawMessage, v any) error {
	if len(bytes.TrimSpace(raw)) == 0 || string(bytes.TrimSpace(raw)) == "null" {
		raw = json.RawMessage("{}")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return coded("invalid_params", err.Error())
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return coded("invalid_params", "the arguments have more than one JSON value")
	}
	return nil
}

type getArgs struct {
	Revision  int64 `json:"revision"`
	Templates bool  `json:"templates"`
}

// toolGet is personacards_get: the saved set (or an earlier revision), the saves waiting on the phone, the drafts, the
// pending proposals and the recent versions.
func (p *Plugin) toolGet(ctx context.Context, s state, raw json.RawMessage, _ string) (string, error) {
	var a getArgs
	if err := decodeArgs(raw, &a); err != nil {
		return "", err
	}
	var b strings.Builder
	if a.Revision > 0 {
		if !s.styleOK || !s.granted["style.read"] {
			return "", coded("unsupported", s.t("no_style"))
		}
		set, err := styleCurrent(ctx, s.hub, a.Revision)
		if err != nil {
			return "", err
		}
		b.WriteString(describeSet(s.lang, s.tz, set))
		return b.String(), nil
	}
	if s.styleOK && s.granted["style.read"] {
		p.refreshPending(ctx, s)
		if set, err := styleCurrent(ctx, s.hub, 0); err == nil {
			b.WriteString(describeSet(s.lang, s.tz, set))
		} else {
			b.WriteString(s.t("set_unreadable", i18n.Args{"why": err.Error()}) + "\n")
		}
	} else {
		b.WriteString(s.t("no_style") + "\n")
	}
	if pending := waiting(loadPending(s.st)); len(pending) > 0 {
		b.WriteString("\n" + s.t("pending_head") + "\n")
		for _, ps := range pending {
			b.WriteString("- " + s.t("pending_line", i18n.Args{"at": when(ps.At, s.tz), "summary": ps.Summary, "id": ps.ApprovalID}) + "\n")
		}
	}
	for _, key := range cards.Keys {
		if d, _ := loadDraft(s.st, key); d != nil {
			b.WriteString("\n" + describeDraft(s.lang, d))
		}
	}
	if n := len(pendingProposals(loadProposals(s.st))); n > 0 {
		b.WriteString("\n" + s.t("proposals_waiting", i18n.Args{"n": fmt.Sprint(n)}) + "\n")
	}
	if vs := loadVersions(s.st); len(vs) > 0 {
		b.WriteString("\n" + s.t("versions_head") + "\n")
		for i := len(vs) - 1; i >= 0 && i >= len(vs)-10; i-- {
			v := vs[i]
			b.WriteString("- " + s.t("version_line", i18n.Args{"revision": fmt.Sprint(v.Revision), "at": when(v.At, s.tz),
				"how": word(s.lang, "how_", v.How), "summary": v.Summary}) + "\n")
		}
	}
	var rep scanReport
	if err := s.st.Load(store.Scan, &rep); err == nil && !rep.Started.IsZero() {
		b.WriteString("\n" + scanLine(s, rep) + "\n")
	}
	if a.Templates {
		b.WriteString("\n" + templates(s.lang))
	}
	return strings.TrimSpace(b.String()), nil
}

// templates are the three starting points the interview offers.
func templates(l i18n.Lang) string {
	var b strings.Builder
	b.WriteString(i18n.T(l, "templates_head") + "\n")
	for _, k := range []string{"secretary", "steward", "advisor"} {
		b.WriteString("\n[" + k + "] " + i18n.T(l, "template_"+k+"_name") + "\n")
		b.WriteString(indent(i18n.T(l, "template_"+k+"_rules"), "  ") + "\n")
		b.WriteString(i18n.T(l, "example_line", i18n.Args{"lang": string(l), "text": i18n.T(l, "template_"+k+"_example")}) + "\n")
	}
	return b.String()
}

// scanLine is the last scan in one line.
func scanLine(s state, rep scanReport) string {
	c := rep.Counts
	args := i18n.Args{"at": when(rep.Started, s.tz), "phase": word(s.lang, "phase_", rep.Phase),
		"messages": fmt.Sprint(c["owner_messages_kept"]), "candidates": fmt.Sprint(c["candidates"]),
		"lines": fmt.Sprint(c["owner_lines_kept"]), "ai": fmt.Sprint(c["dropped_ai_written"] + c["dropped_ai_footer"]),
		"pasted": fmt.Sprint(c["dropped_pasted"] + c["dropped_too_long"] + c["dropped_code"] + c["dropped_quote"] + c["dropped_forward"]),
		"voice":  fmt.Sprint(c["dropped_voice"]), "tokens": fmt.Sprint(rep.Input + rep.Output)}
	line := s.t("scan_line", args)
	if rep.Error != "" {
		line += " " + s.t("scan_error", i18n.Args{"why": rep.Error})
	}
	return line
}

type scanArgs struct {
	Action string   `json:"action"`
	Months int      `json:"months"`
	Cards  []string `json:"cards"`
}

// scanWait is how long personacards_scan waits for a running scan before it answers with progress (the hub's tool call
// is bounded at 2 minutes).
var scanWait = 90 * time.Second

// toolScan is personacards_scan: start (or join) the background scan and wait for it a while.
func (p *Plugin) toolScan(ctx context.Context, s state, raw json.RawMessage, _ string) (string, error) {
	var a scanArgs
	if err := decodeArgs(raw, &a); err != nil {
		return "", err
	}
	action := strings.TrimSpace(a.Action)
	if action == "" {
		action = "start"
	}
	if action != "start" && action != "status" {
		return "", coded("invalid_params", "action is start or status")
	}
	keys := cards.Keys
	if len(a.Cards) > 0 {
		var bad []string
		if keys, bad = cards.Expand(a.Cards); len(bad) > 0 || len(keys) == 0 {
			return "", coded("invalid_params", "cards are to_owner, as_owner (both outward cards), as_owner_casual or as_owner_formal")
		}
	}
	months := s.cfg.Months
	if a.Months > 0 {
		months = min(a.Months, 6)
	}
	p.mu.Lock()
	job := p.job
	p.mu.Unlock()
	if action == "start" {
		job = p.startScan(s, months, keys)
	}
	if job == nil {
		var rep scanReport
		if err := s.st.Load(store.Scan, &rep); err != nil || rep.Started.IsZero() {
			return s.t("scan_none"), nil
		}
		return p.scanResult(s, rep, nil), nil
	}
	select {
	case <-job.done:
	case <-time.After(scanWait):
	case <-ctx.Done():
	}
	rep, err, done := job.snapshot()
	if !done {
		return s.t("scan_running", i18n.Args{"phase": word(s.lang, "phase_", rep.Phase)}), nil
	}
	return p.scanResult(s, rep, err), nil
}

// scanResult is a finished scan: its numbers and the drafts it wrote.
func (p *Plugin) scanResult(s state, rep scanReport, err error) string {
	var b strings.Builder
	b.WriteString(scanLine(s, rep) + "\n")
	if err != nil {
		return b.String()
	}
	for _, key := range rep.Cards {
		if d, _ := loadDraft(s.st, key); d != nil {
			b.WriteString("\n" + describeDraft(s.lang, d))
		}
	}
	b.WriteString("\n" + s.t("scan_next"))
	return b.String()
}
