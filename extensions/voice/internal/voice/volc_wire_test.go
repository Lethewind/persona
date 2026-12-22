package voice

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// volcFrames are the server frames of testdata/volc/<name>.jsonl, one per line.
func volcFrames(t *testing.T, name string) []map[string]any {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "volc", name+".jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var out []map[string]any
	sc := bufio.NewScanner(bytes.NewReader(raw))
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		var f map[string]any
		if err := json.Unmarshal(sc.Bytes(), &f); err != nil {
			t.Fatal(err)
		}
		out = append(out, f)
	}
	return out
}

// The upstream a Volcengine Speech key gives: Volcengine's endpoint, its one model, 16 kHz in, the key; none without a
// key; and the settings merge it after the others, so the voice extension needs nothing else to call.
func TestVolcProviderFromTheKey(t *testing.T) {
	if _, ok := VolcProvider("", "  "); ok {
		t.Fatal("an upstream without a key")
	}
	p, ok := VolcProvider("", "test-key-0123")
	if !ok || p.ID != VolcProviderID || p.URL != volcURL || p.Dialect != DialectVolc || p.Key != "test-key-0123" ||
		p.defaultModel() != volcModel || p.inputRate() != 16000 || p.Name != "Volcengine" {
		t.Fatalf("%+v", p)
	}
	if declare, auto := p.toolsMode(); !declare || !auto {
		t.Fatalf("tools: %v %v", declare, auto)
	}
	if err := p.validate(); err != nil {
		t.Fatalf("validate: %v", err)
	}
	if v := builtinVoices(DialectVolc); v.Default != volcDefaultVoice || len(v.Voices) != len(volcVoices) {
		t.Fatalf("voices: %+v", v)
	}
}

// session.create is the documented shape: model 1.2.6.1, PCM16 in at 16 kHz, pcm_s16le out at 24 kHz with a voice of
// its own (another provider's voice is not passed on), the instructions and flat function tools. A typed line is a
// user item; something to speak about now also ends the user's turn; a function's result is a tool item by call_id.
func TestVolcWireFrames(t *testing.T) {
	w := volcWire{}
	tools := []toolDecl{{Type: "function", Name: "delegate_task", Description: "d", Parameters: json.RawMessage(`{"type":"object"}`)}}
	raw, _ := json.Marshal(w.start(session{Model: volcModel, Voice: "marin", Instructions: "be brief", InputRate: 16000, Tools: tools}))
	var start struct {
		Type    string `json:"type"`
		Session struct {
			Model        string `json:"model"`
			Instructions string `json:"instructions"`
			Audio        struct {
				Input struct {
					Format struct {
						Type string `json:"type"`
						Rate int    `json:"rate"`
					} `json:"format"`
				} `json:"input"`
				Output struct {
					Format struct {
						Type string `json:"type"`
						Rate int    `json:"rate"`
					} `json:"format"`
					Voice string `json:"voice"`
				} `json:"output"`
			} `json:"audio"`
			Tools []toolDecl `json:"tools"`
		} `json:"session"`
	}
	if err := json.Unmarshal(raw, &start); err != nil {
		t.Fatal(err)
	}
	s := start.Session
	if start.Type != "session.create" || s.Model != volcModel || s.Instructions != "be brief" || s.Audio.Input.Format.Type != "pcm" ||
		s.Audio.Input.Format.Rate != 16000 || s.Audio.Output.Format.Type != "pcm_s16le" || s.Audio.Output.Format.Rate != 24000 ||
		s.Audio.Output.Voice != volcDefaultVoice || len(s.Tools) != 1 || s.Tools[0].Name != "delegate_task" {
		t.Fatalf("start: %s", raw)
	}
	raw, _ = json.Marshal(w.start(session{Voice: "zh_female_xiaohe_jupiter_bigtts"}))
	if !strings.Contains(string(raw), `"voice":"zh_female_xiaohe_jupiter_bigtts"`) {
		t.Fatalf("its own voice: %s", raw)
	}

	types := func(frames []any) []string {
		var out []string
		for _, f := range frames {
			b, _ := json.Marshal(f)
			var m struct{ Type string }
			_ = json.Unmarshal(b, &m)
			out = append(out, m.Type)
		}
		return out
	}
	if got := strings.Join(types([]any{w.text("hi")}), ","); got != "conversation.item.create" {
		t.Fatalf("text: %s", got)
	}
	if got := strings.Join(types(w.say("the room is booked", "")), ","); got != "conversation.item.create,input_audio_buffer.commit" {
		t.Fatalf("say: %s", got)
	}
	reply, _ := json.Marshal(w.reply("call_1", "booked room 3", true, ""))
	if !strings.Contains(string(reply), `"call_id":"call_1"`) || !strings.Contains(string(reply), `"role":"tool"`) ||
		!strings.Contains(string(reply), `"text":"booked room 3"`) {
		t.Fatalf("reply: %s", reply)
	}
	audio, _ := json.Marshal(w.audio([]byte{1, 2, 3, 4}))
	if string(audio) != `{"audio":"AQIDBA==","type":"input_audio_buffer.append"}` {
		t.Fatalf("audio: %s", audio)
	}
}

// What the dialect makes of the recorded frames (testdata/volc): the session starts at 24 kHz, the user's words come as
// a caption and then a final line, the model's reply begins, says its words and plays PCM16, and ends; a function call
// comes as a delegation and its call; a reply cut off by the user drops what is not played; an error keeps its code.
func TestVolcWireDecodesRecordedFrames(t *testing.T) {
	w := volcWire{}
	var got []event
	for _, f := range append(volcFrames(t, "turn"), volcFrames(t, "others")...) {
		raw, _ := json.Marshal(f)
		got = append(got, w.decode(raw)...)
	}
	want := []struct {
		kind             evKind
		text, id, callID string
		name, args, code string
		final, hasAudio  bool
	}{
		{kind: evStarted},
		{kind: evUser, text: "wombat-heard"},
		{kind: evUser, text: "wombat-heard what is on today", final: true},
		{kind: evReply, id: "resp_1"},
		{kind: evAssistant, text: "heron-said a meeting at three", name: "transcript"},
		{kind: evAudio, hasAudio: true},
		{kind: evTurnEnd, id: "resp_1"},
		{kind: evDelegation, id: "call_1"},
		{kind: evToolCall, id: "call_1", callID: "call_1", name: "delegate_task", args: `{"task":"book a room"}`},
		{kind: evInterrupted, id: "resp_3"},
		{kind: evError, text: "ExceededConcurrentDurationLimit", code: "55000001"},
		{kind: evError, text: "no interaction for 10 minutes", code: "45000003"},
	}
	if len(got) != len(want) {
		t.Fatalf("decoded %d events, want %d: %+v", len(got), len(want), got)
	}
	for i, wn := range want {
		g := got[i]
		if g.kind != wn.kind || g.text != wn.text || g.id != wn.id || g.callID != wn.callID || g.args != wn.args ||
			g.code != wn.code || g.final != wn.final || wn.name != "" && g.name != wn.name || wn.hasAudio != (len(g.audio) > 0) {
			t.Errorf("event %d = %+v, want %+v", i, g, wn)
		}
	}
	if got[0].rate != 24000 {
		t.Errorf("started at %d", got[0].rate)
	}
}

// A call on the upstream a Volcengine key gives, end to end against a stand-in that replays the recorded turn: the key
// goes as X-Api-Key and never as a Bearer, the session starts with session.create, the app's audio goes up as appends,
// and the app hears the user's line, the model's words and its audio.
func TestVolcCallEndToEnd(t *testing.T) {
	turn := volcFrames(t, "turn")
	up := newFakeUpstream(t, func(u *fakeUpstream, c *websocket.Conn, f map[string]any) {
		switch f["type"] {
		case "session.create":
			u.send(c, turn[0])
		case "input_audio_buffer.append":
			if u.count(func(g map[string]any) bool { return g["type"] == "input_audio_buffer.append" }) == 1 {
				for _, g := range turn[1:] {
					u.send(c, g)
				}
			}
		}
	})
	p, _ := VolcProvider("", "test-key-0123")
	p.URL = up.url()
	pl := testPlugin(t, Config{Providers: []Provider{p}}, agentHub(t).server(t))
	a := dialApp(t, pl, boundStart("a1", nil))
	a.until(ofType("ready"))
	start := up.next("session.create")
	if s, _ := start["session"].(map[string]any); s["model"] != volcModel {
		t.Fatalf("start: %v", start)
	}
	up.mu.Lock()
	h := up.headers[0]
	up.mu.Unlock()
	if h.Get("X-Api-Key") != "test-key-0123" || h.Get("Authorization") != "" {
		t.Fatalf("headers: key %q, authorization %q", h.Get("X-Api-Key"), h.Get("Authorization"))
	}
	a.speak(200*time.Millisecond, true)
	if f := up.next("input_audio_buffer.append"); f["audio"] == "" {
		t.Fatalf("append: %v", f)
	} else if b, err := base64.StdEncoding.DecodeString(f["audio"].(string)); err != nil || len(b) == 0 {
		t.Fatalf("append audio: %v", err)
	}
	a.until(finalLine("user", "wombat-heard what is on today"))
	a.until(func(f map[string]any) bool {
		return f["type"] == "transcript" && f["role"] == "assistant" && strings.Contains(f["text"].(string), "heron-said")
	})
	a.heardAudio()
}
