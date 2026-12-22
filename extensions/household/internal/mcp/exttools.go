package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/persona-extensions/extensions/household/internal/imports"
	"github.com/nwverse/persona-extensions/extensions/household/internal/model"
	"github.com/nwverse/persona-extensions/pluginkit/spaces/kernel"
)

const maxRequestIDRunes = 64

// ExtHandler serves the Persona extension mcp_tools namespace (call, describe, do) over the shared household storage
// and import draft store, with serialized persisted request_id idempotency and immediate UI change notifications.
type ExtHandler struct {
	st       kernel.Storage
	imp      *imports.Store
	loc      *time.Location
	changed  func()
	receipts *receiptStore
	doMu     sync.Mutex
}

// NewExtHandler constructs an mcp_tools namespace handler backed by dir (for persisted mcp_receipts.json; "" keeps
// receipts in memory), st, imp, the hub's time zone loc, and an optional changed callback invoked once after every
// committed write or new/updated import draft.
func NewExtHandler(dir string, st kernel.Storage, imp *imports.Store, loc *time.Location, changed func()) *ExtHandler {
	if loc == nil {
		loc = time.Local
	}
	return &ExtHandler{
		st:       st,
		imp:      imp,
		loc:      loc,
		changed:  changed,
		receipts: openReceiptStore(dir),
	}
}

// Handle dispatches mcp_tools.call, mcp_tools.describe, and mcp_tools.do.
func (h *ExtHandler) Handle(_ context.Context, method string, raw json.RawMessage) (any, error) {
	switch method {
	case "call":
		return h.handleCall(raw)
	case "describe":
		return h.handleDescribe(raw)
	case "do":
		return h.handleDo(raw)
	default:
		return nil, ext.UnknownMethod(ext.MCPToolsNamespace + "." + method)
	}
}

func (h *ExtHandler) handleCall(raw json.RawMessage) (any, error) {
	var params wire.MCPToolCallParams
	if err := decodeEnvelope(raw, &params); err != nil {
		return nil, err
	}
	tool, ok := find(string(params.Contribution))
	if !ok {
		return nil, ext.NoContribution(string(params.Contribution))
	}
	if !tool.Read {
		return nil, unsupported(fmt.Sprintf("%s 是写工具，请先调用 describe 并在用户确认后调用 do", tool.Name))
	}
	srv := &server{st: h.st, loc: h.loc, imp: h.imp}
	data, err := srv.run(tool, json.RawMessage(params.Args))
	if err != nil {
		return nil, classifyError(err)
	}
	// household_import_preview persists a 24h temporary draft in imports.json (never modifying formal records);
	// wake the UI loop immediately so the page and overview card show the pending draft without polling delay.
	if tool.Name == "household_import_preview" {
		h.notifyChanged()
	}
	return wire.MCPToolCallResult{Text: string(data)}, nil
}

func (h *ExtHandler) handleDescribe(raw json.RawMessage) (any, error) {
	var params wire.MCPToolCallParams
	if err := decodeEnvelope(raw, &params); err != nil {
		return nil, err
	}
	tool, ok := find(string(params.Contribution))
	if !ok {
		return nil, ext.NoContribution(string(params.Contribution))
	}
	if tool.Read {
		return nil, unsupported(fmt.Sprintf("%s 是只读工具，请直接调用 call", tool.Name))
	}
	summary, err := h.describeTool(tool, json.RawMessage(params.Args))
	if err != nil {
		return nil, classifyError(err)
	}
	if strings.TrimSpace(summary) == "" {
		return nil, &ext.Error{Code: "failed", Message: "无法生成确认摘要"}
	}
	return wire.MCPToolDescribeResult{Summary: summary}, nil
}

func (h *ExtHandler) handleDo(raw json.RawMessage) (any, error) {
	var params wire.MCPToolDoParams
	if err := decodeEnvelope(raw, &params); err != nil {
		return nil, err
	}
	tool, ok := find(string(params.Contribution))
	if !ok {
		return nil, ext.NoContribution(string(params.Contribution))
	}
	if tool.Read {
		return nil, unsupported(fmt.Sprintf("%s 是只读工具，请直接调用 call", tool.Name))
	}
	reqID := string(params.RequestID)
	if strings.TrimSpace(reqID) == "" || utf8.RuneCountInString(reqID) > maxRequestIDRunes {
		return nil, invalidParams("需要有效的 request_id（1 到 64 个字符）")
	}
	argsHash, err := canonicalArgsHash(json.RawMessage(params.Args))
	if err != nil {
		return nil, classifyError(err)
	}

	h.doMu.Lock()
	defer h.doMu.Unlock()

	if rec, found, err := h.receipts.lookup(reqID); err != nil {
		return nil, &ext.Error{Code: "failed", Message: err.Error()}
	} else if found {
		if rec.Contribution != tool.Name || rec.ArgsHash != argsHash {
			return nil, &ext.Error{Code: "conflict", Message: "同一个 request_id 已用于不同的操作或参数，请勿复用"}
		}
		if rec.Pending {
			return nil, &ext.Error{Code: "conflict", Message: "同一个 request_id 上次执行中断或回执保存失败，状态不明，不能自动重放；请核对家庭管家记录后再使用新的 request_id 重试"}
		}
		return wire.MCPToolCallResult{Text: rec.ResultText}, nil
	}

	if err := h.receipts.begin(toolReceipt{
		RequestID:    reqID,
		Contribution: tool.Name,
		ArgsHash:     argsHash,
		At:           time.Now().UTC(),
	}); err != nil {
		log.Printf("家庭管家：持久化执行前占位回执失败（写操作未执行）：%v", err)
		return nil, &ext.Error{Code: "failed", Message: fmt.Sprintf("无法保存执行回执，操作未执行：%v", err)}
	}

	srv := &server{st: h.st, loc: h.loc, imp: h.imp}
	data, err := srv.run(tool, json.RawMessage(params.Args))
	if err != nil {
		if abortErr := h.receipts.abort(reqID); abortErr != nil {
			log.Printf("家庭管家：清理失败操作的占位回执失败：%v", abortErr)
		}
		return nil, classifyError(err)
	}
	h.notifyChanged()
	resultText := string(data)
	if err := h.receipts.commit(toolReceipt{
		RequestID:    reqID,
		Contribution: tool.Name,
		ArgsHash:     argsHash,
		ResultText:   resultText,
		At:           time.Now().UTC(),
	}); err != nil {
		log.Printf("家庭管家：保存执行回执失败（写操作已生效，request_id 已保持占位防止重复执行）：%v", err)
		return nil, &ext.Error{Code: "failed", Message: fmt.Sprintf("写操作已生效，但保存执行回执失败：%v", err)}
	}
	return wire.MCPToolCallResult{Text: resultText}, nil
}

func (h *ExtHandler) notifyChanged() {
	if h.changed != nil {
		h.changed()
	}
}

// decodeEnvelope parses the outer mcp_tools RPC parameters and refuses unknown fields, non-object JSON, malformed JSON,
// or trailing JSON, matching additionalProperties: false in mcp_tools.schema.json.
func decodeEnvelope(raw json.RawMessage, v any) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return invalidParams("参数为空")
	}
	if trimmed[0] != '{' {
		return invalidParams("参数不对：需要 JSON 对象")
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return invalidParams(fmt.Sprintf("参数不对：%v", err))
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return invalidParams("参数不对：有多余的 JSON 内容")
	}
	return nil
}

func invalidParams(msg string) *ext.Error {
	return &ext.Error{Code: "invalid_params", Message: msg}
}

func unsupported(msg string) *ext.Error {
	return &ext.Error{Code: "unsupported", Message: msg}
}

// classifyError guarantees every error returned from mcp_tools carries a non-empty code and human-readable message
// derived from explicit error types rather than substring matching on localized error text.
func classifyError(err error) *ext.Error {
	if err == nil {
		return nil
	}
	var ee *ext.Error
	if errors.As(err, &ee) && ee.Code != "" {
		if strings.TrimSpace(ee.Message) == "" {
			ee.Message = ee.Code
		}
		return ee
	}
	msg := strings.TrimSpace(err.Error())
	if msg == "" {
		msg = "操作失败"
	}
	var invalid *model.InvalidParamsError
	var notFound *model.NotFoundError
	var conflict *model.ConflictError
	var blocked *imports.Blocked
	var unreadable *imports.UnreadableError
	switch {
	case errors.As(err, &invalid) || errors.Is(err, model.ErrInvalidParams):
		return &ext.Error{Code: "invalid_params", Message: msg}
	case errors.As(err, &notFound) || errors.Is(err, model.ErrNotFound):
		return &ext.Error{Code: "not_found", Message: msg}
	case errors.As(err, &conflict) || errors.Is(err, model.ErrConflict) ||
		errors.Is(err, imports.ErrChanged) || errors.As(err, &blocked) || errors.As(err, &unreadable):
		return &ext.Error{Code: "conflict", Message: msg}
	default:
		return &ext.Error{Code: "failed", Message: msg}
	}
}
