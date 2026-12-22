package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	toolPropose      = "quickpick_propose"
	toolTasteSummary = "quickpick_taste_summary"
)

var proposeInputSchema = json.RawMessage(`{
  "type": "object",
  "required": ["category", "trigger_reason", "title", "actions", "risk_level", "confidence", "exec_spec"],
  "properties": {
    "dedupe_key": {"type": "string"},
    "category": {"type": "string", "enum": ["code_guard", "calendar", "inbox_reply", "agent_resume", "cleanup", "focus", "opportunity"]},
    "trigger_reason": {"type": "string"},
    "title": {"type": "string"},
    "subtitle": {"type": "string"},
    "actions": {"type": "array", "items": {"type": "string"}},
    "evidence": {"type": "string"},
    "risk_level": {"type": "string", "enum": ["minimal", "low", "medium"]},
    "confidence": {"type": "integer", "minimum": 0, "maximum": 100},
    "saved_mins": {"type": "integer", "minimum": 0, "maximum": 480},
    "exec_spec": {
      "type": "object",
      "required": ["tool"],
      "properties": {
        "tool": {"type": "string"},
        "target": {"type": "string"},
        "send_id": {"type": "string"},
        "params": {
          "type": "array",
          "items": {
            "type": "object",
            "required": ["key", "value"],
            "properties": {"key": {"type": "string"}, "value": {"type": "string"}}
          }
        }
      }
    },
    "expires_at": {"type": "string", "format": "date-time"}
  }
}`)

var tasteSummaryInputSchema = json.RawMessage(`{
  "type": "object",
  "properties": {}
}`)

func (a *app) connectorHandler() ext.Handler {
	return ext.Methods{
		"status": ext.Method(func(_ context.Context, _ wire.ConnectorParams) (wire.ConnectorStatus, error) {
			return wire.ConnectorStatus{
				State:   wire.ConnectorStateOk,
				Account: "local",
			}, nil
		}),
		"tools.list": ext.Method(func(_ context.Context, _ wire.ConnectorParams) (wire.ConnectorTools, error) {
			return wire.ConnectorTools{
				Tools: []wire.ConnectorTool{
					{
						Name:        toolPropose,
						Description: "Submit a concise, low-friction proactive action proposal card to the owner's Quick Pick deck. High-risk proposals are rejected.",
						InputSchema: proposeInputSchema,
					},
					{
						Name:        toolTasteSummary,
						Description: "Read per-category approval/skip preference weights and active cooldowns before generating Quick Pick proposals.",
						InputSchema: tasteSummaryInputSchema,
					},
				},
			}, nil
		}),
		"tools.call": ext.Method(func(ctx context.Context, p wire.ConnectorCallParams) (wire.ConnectorCallResult, error) {
			switch p.Name {
			case toolPropose:
				var in ProposeInput
				dec := json.NewDecoder(bytes.NewReader(p.Args))
				dec.DisallowUnknownFields()
				if err := dec.Decode(&in); err != nil {
					return wire.ConnectorCallResult{}, &ext.Error{Code: "invalid", Message: "invalid args: " + err.Error()}
				}
				if _, err := dec.Token(); !errors.Is(err, io.EOF) {
					return wire.ConnectorCallResult{}, &ext.Error{Code: "invalid", Message: "invalid args: expected one JSON object"}
				}
				created, err := a.proposer.Propose(ctx, in)
				if err != nil {
					return wire.ConnectorCallResult{}, &ext.Error{Code: mapErrorCode(err), Message: err.Error()}
				}
				out, _ := json.Marshal(created)
				return wire.ConnectorCallResult{
					Text: fmt.Sprintf("Proposal %s added to Quick Pick deck: %s", created.ID, string(out)),
				}, nil
			case toolTasteSummary:
				records := a.store.Taste()
				_, stats, _, _ := a.store.Deck()
				payload := struct {
					Stats   DeckStats     `json:"stats"`
					Records []TasteRecord `json:"records"`
				}{Stats: stats, Records: records}
				out, _ := json.Marshal(payload)
				return wire.ConnectorCallResult{Text: string(out)}, nil
			default:
				return wire.ConnectorCallResult{}, &ext.Error{Code: "unknown_tool", Message: "unknown tool " + p.Name}
			}
		}),
	}.For("quickpick")
}

func mapErrorCode(err error) string {
	switch {
	case errors.Is(err, ErrNotFound), errors.Is(err, ErrBadID):
		return "not_found"
	case errors.Is(err, ErrHighRiskRejected):
		return "risk_rejected"
	case errors.Is(err, ErrCategoryCooldown):
		return "cooldown"
	case errors.Is(err, ErrDeckFull):
		return "deck_full"
	case errors.Is(err, ErrDuplicateProposal), errors.Is(err, ErrAlreadyExecuting), errors.Is(err, ErrInvalidTransition):
		return "conflict"
	case errors.Is(err, ErrExpired):
		return "expired"
	default:
		return "invalid"
	}
}
