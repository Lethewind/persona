package voice

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
)

// pipelineWire is the wire adapter for DialectPipeline (#32085, docs/assistant/voice.md "Pipeline dialect"):
// it speaks JSON frames to the in-process pipelineLink, which runs VAD -> OpenAI-compatible STT ->
// streaming OpenAI-compatible Chat Completions -> text deltas (spoken by the existing ttsBridge).
type pipelineWire struct{}

var (
	_ wire                = pipelineWire{}
	_ quietContextWire    = pipelineWire{}
	_ instructionsUpdater = pipelineWire{}
	_ heardWire           = pipelineWire{}
)

func (pipelineWire) url(base, _ string) (string, error) {
	chatURL, _, ok := DerivePipelineChatURL(base)
	if !ok {
		return "", errors.New("pipeline: chat url must be http:// or https://")
	}
	return chatURL, nil
}

func (pipelineWire) header() http.Header { return http.Header{} }

func (pipelineWire) start(s session) any {
	return map[string]any{
		"type":         "pipeline.start",
		"model":        s.Model,
		"instructions": s.Instructions,
		"input_rate":   s.InputRate,
		"tools":        s.Tools,
		"text_only":    s.TextOnly,
		"read_aloud":   s.ReadAloud,
	}
}

func (pipelineWire) newInstructions(s string) any {
	return map[string]any{
		"type":         "pipeline.instructions",
		"instructions": s,
	}
}

func (pipelineWire) quietContext(s string) []any {
	return []any{map[string]any{
		"type": "pipeline.context",
		"text": clipRunes(s, commentaryRunes),
	}}
}

func (pipelineWire) audio(pcm []byte) any {
	return map[string]any{
		"type":  "pipeline.audio",
		"audio": base64.StdEncoding.EncodeToString(pcm),
	}
}

func (pipelineWire) text(s string) any {
	return map[string]any{
		"type": "pipeline.text",
		"text": clipRunes(s, commentaryRunes),
	}
}

func (pipelineWire) say(s, _ string) []any {
	return []any{map[string]any{
		"type": "pipeline.say",
		"text": clipRunes(s, commentaryRunes),
	}}
}

func (pipelineWire) reply(delegation, s string, final bool, _ string) []any {
	return []any{map[string]any{
		"type":          "pipeline.reply",
		"delegation_id": delegation,
		"text":          clipRunes(s, commentaryRunes),
		"final":         final,
	}}
}

// heard cuts reply's message in the link's history to the text the user heard of it (pipelineLink.heardLocked).
func (pipelineWire) heard(reply, text string) any {
	return map[string]any{"type": "pipeline.heard", "id": reply, "text": text}
}

func (pipelineWire) acks() bool         { return false }
func (pipelineWire) close() any         { return map[string]any{"type": "pipeline.close"} }
func (pipelineWire) outputRate(int) int { return 24000 }

func (pipelineWire) decode(raw []byte) []event {
	var f struct {
		Type             string   `json:"type"`
		ID               string   `json:"id"`
		Text             string   `json:"text"`
		Delta            string   `json:"delta"`
		CallID           string   `json:"call_id"`
		Name             string   `json:"name"`
		Arguments        string   `json:"arguments"`
		Code             string   `json:"code"`
		Param            string   `json:"param"`
		Message          string   `json:"message"`
		Rate             int      `json:"rate"`
		OutputModalities []string `json:"output_modalities"`
	}
	if json.Unmarshal(raw, &f) != nil {
		return nil
	}
	switch f.Type {
	case "pipeline.started":
		return []event{{kind: evStarted, rate: f.Rate, modalities: f.OutputModalities}}
	case "pipeline.user":
		return []event{{kind: evUser, text: f.Text, replace: true, final: true}}
	case "pipeline.reply.start":
		return []event{{kind: evReply, id: f.ID}}
	case "pipeline.assistant.delta":
		return []event{{kind: evAssistant, text: f.Delta, name: "text"}}
	case "pipeline.tool_call":
		if f.CallID == "" || f.Name == "" {
			return nil
		}
		return []event{
			{kind: evDelegation, id: f.CallID},
			{kind: evToolCall, id: f.CallID, callID: f.CallID, name: f.Name, args: f.Arguments},
		}
	case "pipeline.turn_end":
		return []event{{kind: evTurnEnd, id: f.ID}}
	case "pipeline.interrupted":
		return []event{{kind: evInterrupted, id: f.ID}}
	case "pipeline.error":
		return []event{{kind: evError, text: f.Message, code: f.Code, param: f.Param}}
	}
	return nil
}
