package voice

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strings"
)

// Volcengine's realtime dialogue, Seeduplex (Doubao realtime speech model 3.0, #1229; docs/assistant/voice.md
// "Volcengine upstream"): JSON events on a WebSocket, close to OpenAI Realtime's, on the new console's one key (the key
// the owner saved in Volcengine Speech, docs/extensions/volcengine-speech.md). What is documented and what is assumed is
// in docs/lessons/voice.md "Volcengine"; a real-key check is written down there for after a deploy.

// The service's documented endpoint and its one model.
const (
	VolcProviderID   = "volc"
	volcURL          = "wss://openspeech.bytedance.com/api/v3/duplex/realtime/dialogue"
	volcModel        = "1.2.6.1"
	volcDefaultVoice = "zh_female_vv_jupiter_bigtts"
)

// volcVoices are voices of the realtime model, Vivi first (it also speaks English and Japanese).
var volcVoices = []VoiceChoice{
	{ID: volcDefaultVoice, Name: "Vivi"},
	{ID: "zh_female_xiaohe_jupiter_bigtts", Name: "Xiaohe"},
	{ID: "zh_male_yunzhou_jupiter_bigtts", Name: "Yunzhou"},
	{ID: "zh_male_xiaotian_jupiter_bigtts", Name: "Xiaotian"},
}

// VolcProvider is the upstream the built-in Volcengine Speech extension's key gives the voice extension (the manager
// hands it over as PERSONA_VOICE_VOLC_CONFIG, as it does a quota gateway's): false without a key.
func VolcProvider(name, key string) (Provider, bool) {
	key = strings.TrimSpace(key)
	if key == "" {
		return Provider{}, false
	}
	if name = strings.TrimSpace(name); name == "" {
		name = "Volcengine"
	}
	return Provider{ID: VolcProviderID, Name: name, URL: volcURL, Dialect: DialectVolc, Key: key,
		Models: []string{volcModel}, DefaultModel: volcModel, InputRate: 16000}, true
}

// volcWire speaks Seeduplex. The key goes as X-Api-Key, never as a Bearer (dialUpstream). The service answers by
// itself once the user's turn ends (its own turn detection): there is no response.create, so what the model should
// speak about now ends the turn with input_audio_buffer.commit.
type volcWire struct{}

func (volcWire) url(base, _ string) (string, error) { return base, nil }
func (volcWire) header() http.Header                { return http.Header{} }

// start is session.create: PCM16 in at 16 kHz (the only rate it takes), PCM16 out at 24 kHz (pcm_s16le: its pcm is
// 32-bit), a voice of its own (another provider's voice name means nothing to it), the tools as flat function schemas.
func (volcWire) start(s session) any {
	voice := s.Voice
	if !strings.HasSuffix(voice, "_bigtts") {
		voice = volcDefaultVoice
	}
	sess := map[string]any{
		"model": firstNonEmpty(s.Model, volcModel),
		"audio": map[string]any{
			"input":  map[string]any{"format": map[string]any{"type": "pcm", "rate": 16000}},
			"output": map[string]any{"format": map[string]any{"type": "pcm_s16le", "rate": 24000}, "voice": voice},
		},
	}
	if s.Instructions != "" {
		sess["instructions"] = s.Instructions
	}
	if len(s.Tools) > 0 {
		sess["tools"] = s.Tools
	}
	return map[string]any{"type": "session.create", "session": sess}
}

func (volcWire) audio(pcm []byte) any {
	return map[string]any{"type": "input_audio_buffer.append", "audio": base64.StdEncoding.EncodeToString(pcm)}
}

func (volcWire) text(s string) any {
	return map[string]any{"type": "conversation.item.create", "items": []any{
		map[string]any{"type": "message", "role": "user", "content": inputContent(clipRunes(s, commentaryRunes))},
	}}
}

func (w volcWire) say(s, _ string) []any {
	return []any{w.text(s), map[string]any{"type": "input_audio_buffer.commit"}}
}

// reply answers a function call by its call_id (the delegation is the call's id): a tool item, which the model speaks
// about.
func (w volcWire) reply(delegation, s string, final bool, _ string) []any {
	if delegation == "" {
		if final {
			return w.say(s, "")
		}
		return []any{w.text(s)}
	}
	return []any{map[string]any{"type": "conversation.item.create", "items": []any{
		map[string]any{"call_id": delegation, "role": "tool", "content": inputContent(clipRunes(s, commentaryRunes))},
	}}}
}

func (volcWire) acks() bool         { return false }
func (volcWire) close() any         { return map[string]any{"type": "session.close"} }
func (volcWire) outputRate(int) int { return 24000 }

func (volcWire) decode(raw []byte) []event {
	var f struct {
		Type       string          `json:"type"`
		Delta      string          `json:"delta"`
		Transcript string          `json:"transcript"`
		Text       string          `json:"text"`
		ResponseID string          `json:"response_id"`
		CallID     string          `json:"call_id"`
		Name       string          `json:"name"`
		Arguments  string          `json:"arguments"`
		Message    string          `json:"message"`
		Code       json.RawMessage `json:"code"`
		StatusCode json.RawMessage `json:"status_code"`
		Response   struct {
			ID string `json:"id"`
		} `json:"response"`
		Items []struct {
			Type      string `json:"type"`
			CallID    string `json:"call_id"`
			Name      string `json:"name"`
			Arguments string `json:"arguments"`
		} `json:"items"`
		Error struct {
			Message string          `json:"message"`
			Code    json.RawMessage `json:"code"`
			Param   string          `json:"param"`
		} `json:"error"`
	}
	if json.Unmarshal(raw, &f) != nil {
		return nil
	}
	response := firstNonEmpty(f.ResponseID, f.Response.ID)
	switch f.Type {
	case "session.created", "session.updated":
		name := ""
		if f.Type == "session.created" {
			name = "created"
		}
		return []event{{kind: evStarted, rate: 24000, name: name}}
	case "response.output_audio.delta":
		pcm, err := base64.StdEncoding.DecodeString(f.Delta)
		if err != nil || len(pcm) == 0 {
			return nil
		}
		return []event{{kind: evAudio, audio: pcm}}
	case "response.output_audio.started":
		return []event{{kind: evReply, id: response}}
	case "conversation.item.input_audio_transcription.delta":
		return []event{{kind: evUser, text: f.Delta}}
	case "conversation.item.input_audio_transcription.completed":
		text := firstNonEmpty(f.Transcript, f.Text)
		return []event{{kind: evUser, text: text, replace: text != "", final: true}}
	// What the model says, as it says it: the captions of its reply.
	case "response.output_text.delta":
		return []event{{kind: evAssistant, text: f.Delta, name: "transcript"}}
	case "response.done":
		return []event{{kind: evTurnEnd, id: response}}
	// The user spoke over the model (full duplex): the service stops its reply, and what is not played is dropped.
	case "response.canceled", "response.cancelled":
		return []event{{kind: evInterrupted, id: response}}
	// A function call: the items of one, or the call itself.
	case "response.function_call_arguments.done":
		var out []event
		if f.CallID != "" && f.Name != "" {
			out = append(out, event{kind: evDelegation, id: f.CallID}, event{kind: evToolCall, id: f.CallID, callID: f.CallID, name: f.Name, args: f.Arguments})
		}
		for _, it := range f.Items {
			if it.CallID == "" || it.Name == "" || it.Type != "" && it.Type != "function_call" {
				continue
			}
			out = append(out, event{kind: evDelegation, id: it.CallID}, event{kind: evToolCall, id: it.CallID, callID: it.CallID, name: it.Name, args: it.Arguments})
		}
		return out
	case "error":
		return []event{{kind: evError, text: firstNonEmpty(f.Error.Message, f.Message), param: f.Error.Param,
			code: firstNonEmpty(volcScalar(f.Error.Code), volcScalar(f.Code), volcScalar(f.StatusCode))}}
	}
	return nil
}

// volcScalar is a code the service sends as a number or a string.
func volcScalar(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	return strings.TrimSpace(string(raw))
}
