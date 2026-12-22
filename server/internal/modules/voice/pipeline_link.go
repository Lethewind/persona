package voice

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/textproto"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/coder/websocket"
)

// VAD framing constants for DialectPipeline, measured on 20 ms frames on the audio stream's sample clock.
const (
	pipelineVADPreRollFrames    = 10   // 200 ms pre-roll kept before speech onset
	pipelineVADBargeFrames      = 3    // 60 ms of voiced speech signals onset / barge-in
	pipelineVADMinVoicedFrames  = 5    // 100 ms minimum voiced frames to submit to STT
	pipelineVADEndSilenceFrames = 33   // 660 ms of trailing silence ends an utterance
	pipelineVADTailKeepFrames   = 8    // 160 ms of trailing silence kept in WAV for clean decoding
	pipelineVADMaxFrames        = 1500 // 30 s hard utterance cap

	pipelineHistoryMax      = 80
	pipelineSTTTimeout      = 30 * time.Second
	pipelineChatTimeout     = 120 * time.Second
	pipelineScannerMaxBytes = 1 << 20
)

// pipelineVAD segments incoming mono PCM16LE audio into utterances using gate.go's energy rule
// (over voiceRMS and floorMargin times over the noiseFloor) on the audio stream's own sample clock.
type pipelineVAD struct {
	rate          int
	frameBytes    int
	floor         noiseFloor
	part          []byte
	samplePos     int64
	preRoll       [][]byte
	inSpeech      bool
	bargeSignaled bool
	voicedFrames  int
	silenceFrames int
	totalFrames   int
	utterance     []byte
}

func newPipelineVAD(rate int) *pipelineVAD {
	if rate <= 0 {
		rate = 16000
	}
	return &pipelineVAD{rate: rate, frameBytes: (rate / 50) * 2} // frames of 20 ms mono PCM16LE
}

// feed processes pcm bytes, returning whether speech onset was confirmed (for barge-in) and any
// completed utterances ready for STT transcription.
func (v *pipelineVAD) feed(pcm []byte) (speechStarted bool, utterances [][]byte) {
	if len(pcm) == 0 || v.frameBytes <= 0 {
		return false, nil
	}
	buf := append(v.part, pcm...)
	n := len(buf) / v.frameBytes * v.frameBytes
	for off := 0; off < n; off += v.frameBytes {
		frame := buf[off : off+v.frameBytes]
		ms := meanSquare(frame)
		audioNow := time.Unix(0, 0).Add(time.Duration(v.samplePos) * time.Second / time.Duration(v.rate))
		v.samplePos += int64(v.frameBytes / 2)
		floor := v.floor.add(audioNow, ms)
		voiced := ms > voiceRMS*voiceRMS && ms > floorMargin*floorMargin*floor

		if !v.inSpeech {
			if voiced {
				v.inSpeech, v.bargeSignaled, v.utterance = true, false, v.utterance[:0]
				v.voicedFrames, v.silenceFrames, v.totalFrames = 1, 0, 1
				for _, pre := range v.preRoll {
					v.utterance = append(v.utterance, pre...)
				}
				v.preRoll = v.preRoll[:0]
				v.utterance = append(v.utterance, frame...)
			} else {
				v.preRoll = append(v.preRoll, append([]byte(nil), frame...))
				if len(v.preRoll) > pipelineVADPreRollFrames {
					v.preRoll = v.preRoll[len(v.preRoll)-pipelineVADPreRollFrames:]
				}
			}
			continue
		}

		v.utterance = append(v.utterance, frame...)
		v.totalFrames++
		if voiced {
			v.voicedFrames++
			v.silenceFrames = 0
			if !v.bargeSignaled && v.voicedFrames >= pipelineVADBargeFrames {
				v.bargeSignaled = true
				speechStarted = true
			}
		} else {
			v.silenceFrames++
		}

		if v.silenceFrames >= pipelineVADEndSilenceFrames || v.totalFrames >= pipelineVADMaxFrames {
			if v.voicedFrames >= pipelineVADMinVoicedFrames {
				trimFrames := max(v.silenceFrames-pipelineVADTailKeepFrames, 0)
				keepBytes := len(v.utterance) - trimFrames*v.frameBytes
				if keepBytes > 0 {
					utterances = append(utterances, append([]byte(nil), v.utterance[:keepBytes]...))
				}
			}
			v.inSpeech, v.bargeSignaled, v.utterance = false, false, nil
			v.voicedFrames, v.silenceFrames, v.totalFrames = 0, 0, 0
		}
	}
	v.part = append([]byte(nil), buf[n:]...)
	return speechStarted, utterances
}

// encodeWAV16Mono wraps mono signed 16-bit little-endian PCM into a 44-byte RIFF/WAVE payload.
func encodeWAV16Mono(rate int, pcm []byte) []byte {
	if rate <= 0 {
		rate = 16000
	}
	n := len(pcm) &^ 1
	dataSize := uint32(n)
	out := make([]byte, 44+n)
	copy(out[0:4], "RIFF")
	binary.LittleEndian.PutUint32(out[4:8], 36+dataSize)
	copy(out[8:12], "WAVE")
	copy(out[12:16], "fmt ")
	binary.LittleEndian.PutUint32(out[16:20], 16)
	binary.LittleEndian.PutUint16(out[20:22], 1) // PCM
	binary.LittleEndian.PutUint16(out[22:24], 1) // mono
	binary.LittleEndian.PutUint32(out[24:28], uint32(rate))
	binary.LittleEndian.PutUint32(out[28:32], uint32(rate*2))
	binary.LittleEndian.PutUint16(out[32:34], 2)  // block align
	binary.LittleEndian.PutUint16(out[34:36], 16) // bits per sample
	copy(out[36:40], "data")
	binary.LittleEndian.PutUint32(out[40:44], dataSize)
	copy(out[44:], pcm[:n])
	return out
}

type pipelineChatMessage struct {
	Role       string                 `json:"role"`
	Content    string                 `json:"content,omitempty"`
	ToolCalls  []pipelineChatToolCall `json:"tool_calls,omitempty"`
	ToolCallID string                 `json:"tool_call_id,omitempty"`
	reply      string                 // the reply an assistant message is (pipeline.heard); never sent
}

type pipelineChatToolCall struct {
	ID       string                   `json:"id"`
	Type     string                   `json:"type"`
	Function pipelineChatToolCallFunc `json:"function"`
}

type pipelineChatToolCallFunc struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

type pipelineChatTool struct {
	Type     string               `json:"type"`
	Function pipelineChatFunction `json:"function"`
}

type pipelineChatFunction struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Parameters  json.RawMessage `json:"parameters,omitempty"`
}

type pipelineChatRequest struct {
	Model    string                `json:"model"`
	Messages []pipelineChatMessage `json:"messages"`
	Tools    []pipelineChatTool    `json:"tools,omitempty"`
	Stream   bool                  `json:"stream"`
}

// pipelineLink is the in-process upLink for DialectPipeline (#32085): it turns inbound PCM audio into
// OpenAI-compatible STT requests, maintains Chat Completions message history, streams SSE deltas and
// function tool calls back as pipelineWire frames, and cancels in-flight turns on barge-in.
type pipelineLink struct {
	chatURL     string
	chatKey     string
	chatClient  *http.Client
	chatHeaders map[string]string
	chatExtra   map[string]json.RawMessage
	sttURL      string
	sttModel    string
	sttKey      string
	sttClient   *http.Client

	sessionCtx    context.Context
	sessionCancel context.CancelFunc
	out           chan []byte
	closed        chan struct{}
	sttCh         chan []byte
	turnWake      chan struct{}
	closeOnce     sync.Once

	mu               sync.Mutex
	model            string
	instructions     string
	inputRate        int
	vad              *pipelineVAD
	tools            []pipelineChatTool
	toolsDisabled    bool
	history          []pipelineChatMessage
	pendingTools     map[string]bool
	pendingToolOrder []string
	pendingToolFinal bool
	replySeq         int
	turnWanted       bool
	llmActive        bool
	replyStarted     bool
	interruptedCur   bool
	llmCancel        context.CancelFunc
	estPlayEnd       time.Time
	heardID          string // a pipeline.heard that came before its reply was kept, and its text
	heardText        string
}

func newPipelineLink(ctx context.Context, p *Provider, model string) (upLink, error) {
	chatURL, _, ok := DerivePipelineChatURL(p.URL)
	if !ok {
		return nil, errors.New("pipeline: invalid chat URL")
	}
	sttURL, ok := deriveSTTURL(p.STTURL, p.STTFormat)
	if !ok {
		return nil, errors.New("pipeline: stt_url is required")
	}
	key, err := p.credential(ctx)
	if err != nil {
		return nil, err
	}
	sttModel := firstNonEmpty(strings.TrimSpace(p.STTModel), DefaultSTTModel)
	var chatHeaders map[string]string
	if len(p.ChatHeaders) > 0 {
		chatHeaders = make(map[string]string, len(p.ChatHeaders))
		for k, v := range p.ChatHeaders {
			if reservedChatHeader(k) || !validHeaderName(k) || !validHeaderValue(v) {
				continue
			}
			chatHeaders[k] = v
		}
	}
	var chatExtra map[string]json.RawMessage
	if raw := bytes.TrimSpace(p.ChatExtra); len(raw) > 0 && string(raw) != "null" {
		var obj map[string]json.RawMessage
		if json.Unmarshal(raw, &obj) == nil && obj != nil {
			chatExtra = obj
		}
	}
	sctx, scancel := context.WithCancel(context.Background())
	pl := &pipelineLink{
		chatURL:       chatURL,
		chatKey:       key,
		chatClient:    p.httpClient(),
		chatHeaders:   chatHeaders,
		chatExtra:     chatExtra,
		sttURL:        sttURL,
		sttModel:      sttModel,
		sttKey:        strings.TrimSpace(p.STTKey),
		sttClient:     directClient,
		sessionCtx:    sctx,
		sessionCancel: scancel,
		out:           make(chan []byte, 256),
		closed:        make(chan struct{}),
		sttCh:         make(chan []byte, 16),
		turnWake:      make(chan struct{}, 1),
		model:         model,
		inputRate:     p.inputRate(),
		vad:           newPipelineVAD(p.inputRate()),
		pendingTools:  map[string]bool{},
	}
	go pl.sttWorker()
	go pl.turnWorker()
	return pl, nil
}

func (p *pipelineLink) Read(ctx context.Context) (websocket.MessageType, []byte, error) {
	select {
	case b := <-p.out:
		return websocket.MessageText, b, nil
	case <-p.closed:
		return 0, nil, net.ErrClosed
	case <-ctx.Done():
		return 0, nil, ctx.Err()
	}
}

func (p *pipelineLink) Write(ctx context.Context, _ websocket.MessageType, raw []byte) error {
	select {
	case <-p.closed:
		return net.ErrClosed
	default:
	}
	var m struct {
		Type         string     `json:"type"`
		Model        string     `json:"model"`
		Instructions string     `json:"instructions"`
		InputRate    int        `json:"input_rate"`
		Tools        []toolDecl `json:"tools"`
		TextOnly     bool       `json:"text_only"`
		ReadAloud    bool       `json:"read_aloud"`
		Audio        string     `json:"audio"`
		Text         string     `json:"text"`
		DelegationID string     `json:"delegation_id"`
		ID           string     `json:"id"`
		Final        bool       `json:"final"`
	}
	if err := json.Unmarshal(raw, &m); err != nil {
		return err
	}
	switch m.Type {
	case "pipeline.start":
		if m.ReadAloud {
			return p.emit(ctx, map[string]any{
				"type":    "pipeline.error",
				"code":    "unsupported_capability",
				"message": "pipeline dialect does not support read-aloud sessions",
			})
		}
		p.mu.Lock()
		if m.Model != "" {
			p.model = m.Model
		}
		p.instructions = m.Instructions
		if m.InputRate > 0 && m.InputRate != p.inputRate {
			p.inputRate = m.InputRate
			p.vad = newPipelineVAD(m.InputRate)
		}
		p.tools = convertPipelineTools(m.Tools)
		p.mu.Unlock()
		return p.emit(ctx, map[string]any{
			"type":              "pipeline.started",
			"rate":              24000,
			"output_modalities": []string{"text"},
		})

	case "pipeline.instructions":
		p.mu.Lock()
		p.instructions = m.Instructions
		p.mu.Unlock()
		return nil

	case "pipeline.context":
		if text := strings.TrimSpace(m.Text); text != "" {
			p.mu.Lock()
			p.addUserLocked(text)
			p.mu.Unlock()
		}
		return nil

	case "pipeline.audio":
		pcm, err := base64.StdEncoding.DecodeString(m.Audio)
		if err != nil || len(pcm) == 0 {
			return nil
		}
		p.mu.Lock()
		speechStarted, utterances := p.vad.feed(pcm)
		shouldEmitInterrupt := speechStarted && p.interruptLocked()
		p.mu.Unlock()
		if shouldEmitInterrupt {
			_ = p.emit(p.sessionCtx, map[string]any{"type": "pipeline.interrupted"})
		}
		for _, utt := range utterances {
			select {
			case p.sttCh <- utt:
			case <-p.closed:
				return net.ErrClosed
			default:
			}
		}
		return nil

	case "pipeline.text", "pipeline.say": // a typed line cuts the model off; a say waits its turn
		text := strings.TrimSpace(m.Text)
		if text == "" {
			return nil
		}
		p.mu.Lock()
		shouldEmitInterrupt := m.Type == "pipeline.text" && p.interruptLocked()
		p.addUserLocked(text)
		p.scheduleTurnLocked()
		p.mu.Unlock()
		if shouldEmitInterrupt {
			_ = p.emit(p.sessionCtx, map[string]any{"type": "pipeline.interrupted"})
		}
		return nil

	case "pipeline.reply":
		text := m.Text
		if strings.TrimSpace(text) == "" {
			text = "{}"
		}
		p.mu.Lock()
		if m.DelegationID != "" && p.pendingTools[m.DelegationID] {
			p.history = append(p.history, pipelineChatMessage{Role: "tool", ToolCallID: m.DelegationID, Content: text})
			delete(p.pendingTools, m.DelegationID)
			if m.Final {
				p.pendingToolFinal = true
			}
			if len(p.pendingTools) == 0 {
				p.pendingToolOrder = nil
				if p.pendingToolFinal {
					p.pendingToolFinal = false
					p.scheduleTurnLocked()
				}
			}
		} else {
			p.addUserLocked(text)
			if m.Final {
				p.scheduleTurnLocked()
			}
		}
		p.mu.Unlock()
		return nil

	case "pipeline.heard":
		p.mu.Lock()
		if !p.heardLocked(m.ID, m.Text) {
			p.heardID, p.heardText = m.ID, m.Text // its reply is still streaming: cut as it is kept
		}
		p.mu.Unlock()
		return nil

	case "pipeline.close":
		return p.CloseNow()
	}
	return nil
}

func (p *pipelineLink) Close(websocket.StatusCode, string) error { return p.CloseNow() }

func (p *pipelineLink) CloseNow() error {
	p.closeOnce.Do(func() {
		p.sessionCancel()
		close(p.closed)
	})
	return nil
}

func (p *pipelineLink) emit(ctx context.Context, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	select {
	case p.out <- b:
		return nil
	case <-p.closed:
		return net.ErrClosed
	case <-ctx.Done():
		return ctx.Err()
	}
}

// emitError tells the call a step of the pipeline failed (code, message).
func (p *pipelineLink) emitError(code, msg string) {
	_ = p.emit(p.sessionCtx, map[string]any{"type": "pipeline.error", "code": code, "message": msg})
}

// interruptLocked cancels any active LLM turn and clears estimated TTS playback (mu held).
// Returns true if pipeline.interrupted should be emitted to cut active or playing speech.
func (p *pipelineLink) interruptLocked() bool {
	if p.llmCancel != nil {
		p.llmCancel()
		p.llmCancel = nil
	}
	speaking := p.replyStarted || time.Now().Before(p.estPlayEnd)
	p.estPlayEnd = time.Time{}
	if speaking && !p.interruptedCur {
		p.interruptedCur = true
		return true
	}
	return false
}

// settlePendingToolsLocked closes any unanswered tool calls in history with an in-progress marker
// before a new user message is appended, keeping the OpenAI Chat Completions message sequence valid (mu held).
func (p *pipelineLink) settlePendingToolsLocked() {
	if len(p.pendingTools) == 0 {
		return
	}
	for _, callID := range p.pendingToolOrder {
		if !p.pendingTools[callID] {
			continue
		}
		p.history = append(p.history, pipelineChatMessage{Role: "tool", ToolCallID: callID, Content: `{"status":"in_progress"}`})
		delete(p.pendingTools, callID)
	}
	p.pendingToolOrder = nil
	p.pendingToolFinal = false
}

// addUserLocked adds a user line to history, after the tool calls it leaves unanswered (mu held).
func (p *pipelineLink) addUserLocked(text string) {
	p.settlePendingToolsLocked()
	p.history = append(p.history, pipelineChatMessage{Role: "user", Content: text})
	p.trimHistoryLocked()
}

func (p *pipelineLink) scheduleTurnLocked() {
	p.turnWanted = true
	signalChan(p.turnWake)
}

// keepReplyLocked adds the model's reply to history, cut to what the user heard of it when that was told first (mu held).
func (p *pipelineLink) keepReplyLocked(m pipelineChatMessage) {
	p.history = append(p.history, m)
	if p.heardID == m.reply {
		p.heardID = ""
		p.heardLocked(m.reply, p.heardText)
	}
	p.trimHistoryLocked()
}

// heardLocked cuts reply's message in history to the text the user heard of it, the pieces of its speech that played
// out before a barge-in (pipeline.heard, #33179); with nothing heard and no tool call it goes (mu held). It reports
// whether the reply was in history.
func (p *pipelineLink) heardLocked(reply, text string) bool {
	for i := len(p.history) - 1; i >= 0; i-- {
		if m := &p.history[i]; m.Role == "assistant" && m.reply == reply {
			if m.Content = text; text == "" && len(m.ToolCalls) == 0 {
				p.history = slices.Delete(p.history, i, i+1)
			}
			return true
		}
	}
	return false
}

// trimHistoryLocked keeps history bounded without splitting an assistant tool_calls message from its tool responses (mu held).
func (p *pipelineLink) trimHistoryLocked() {
	if len(p.history) <= pipelineHistoryMax {
		return
	}
	cut := len(p.history) - pipelineHistoryMax
	for cut < len(p.history) && p.history[cut].Role == "tool" {
		cut++
	}
	if cut > 0 && cut < len(p.history) {
		p.history = append([]pipelineChatMessage(nil), p.history[cut:]...)
	}
}

func convertPipelineTools(decls []toolDecl) []pipelineChatTool {
	if len(decls) == 0 {
		return nil
	}
	out := make([]pipelineChatTool, 0, len(decls))
	for _, d := range decls {
		params := d.Parameters
		if len(bytes.TrimSpace(params)) == 0 {
			params = json.RawMessage(`{"type":"object","properties":{}}`)
		}
		out = append(out, pipelineChatTool{
			Type: "function",
			Function: pipelineChatFunction{
				Name:        d.Name,
				Description: d.Description,
				Parameters:  params,
			},
		})
	}
	return out
}

func (p *pipelineLink) sttWorker() {
	for {
		select {
		case <-p.sessionCtx.Done():
			return
		case pcm := <-p.sttCh:
			p.mu.Lock()
			rate := p.inputRate
			p.mu.Unlock()
			text, err := p.transcribePCM(p.sessionCtx, rate, pcm)
			if err != nil {
				if p.sessionCtx.Err() != nil {
					return
				}
				p.emitError(codeUpstreamFailed, "stt: "+clipRunes(err.Error(), 200))
				continue
			}
			text = strings.TrimSpace(text)
			if text == "" {
				continue
			}
			if err := p.emit(p.sessionCtx, map[string]any{"type": "pipeline.user", "text": text}); err != nil {
				return
			}
			p.mu.Lock()
			p.addUserLocked(text)
			p.scheduleTurnLocked()
			p.mu.Unlock()
		}
	}
}

func (p *pipelineLink) transcribePCM(ctx context.Context, rate int, pcm []byte) (string, error) {
	wav := encodeWAV16Mono(rate, pcm)
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	hdr := make(textproto.MIMEHeader)
	hdr.Set("Content-Disposition", `form-data; name="file"; filename="audio.wav"`)
	hdr.Set("Content-Type", "audio/wav")
	fw, err := mw.CreatePart(hdr)
	if err != nil {
		return "", err
	}
	if _, err := fw.Write(wav); err != nil {
		return "", err
	}
	if err := mw.WriteField("model", p.sttModel); err != nil {
		return "", err
	}
	if err := mw.WriteField("response_format", "json"); err != nil {
		return "", err
	}
	if err := mw.Close(); err != nil {
		return "", err
	}

	rctx, cancel := context.WithTimeout(ctx, pipelineSTTTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(rctx, http.MethodPost, p.sttURL, &body)
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	if p.sttKey != "" {
		req.Header.Set("Authorization", "Bearer "+p.sttKey)
	}
	res, err := p.sttClient.Do(req)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, 4<<20))
	if err != nil {
		return "", err
	}
	if res.StatusCode != http.StatusOK {
		return "", fmt.Errorf("HTTP %d: %s", res.StatusCode, clipRunes(extractAPIError(raw), 200))
	}
	var parsed struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		if strings.HasPrefix(strings.ToLower(res.Header.Get("Content-Type")), "text/plain") {
			return strings.TrimSpace(string(raw)), nil
		}
		return "", fmt.Errorf("decode transcript: %w", err)
	}
	return parsed.Text, nil
}

func (p *pipelineLink) turnWorker() {
	for {
		select {
		case <-p.sessionCtx.Done():
			return
		case <-p.turnWake:
		}
		for {
			p.mu.Lock()
			if !p.turnWanted || p.sessionCtx.Err() != nil {
				p.mu.Unlock()
				break
			}
			p.turnWanted = false
			p.replySeq++
			replyID := fmt.Sprintf("pipe-%d", p.replySeq)
			turnCtx, turnCancel := context.WithCancel(p.sessionCtx)
			p.llmActive = true
			p.replyStarted = false
			p.interruptedCur = false
			p.llmCancel = turnCancel

			model := p.model
			msgs := make([]pipelineChatMessage, 0, len(p.history)+1)
			if p.instructions != "" {
				msgs = append(msgs, pipelineChatMessage{Role: "system", Content: p.instructions})
			}
			msgs = append(msgs, p.history...)
			var tools []pipelineChatTool
			if !p.toolsDisabled && len(p.tools) > 0 {
				tools = slices.Clone(p.tools)
			}
			p.mu.Unlock()

			p.runChatTurn(turnCtx, replyID, model, msgs, tools)
			turnCancel()

			p.mu.Lock()
			p.llmActive = false
			p.replyStarted = false
			p.llmCancel = nil
			more := p.turnWanted && p.sessionCtx.Err() == nil
			p.mu.Unlock()
			if !more {
				break
			}
		}
	}
}

func (p *pipelineLink) runChatTurn(turnCtx context.Context, replyID, model string, msgs []pipelineChatMessage, tools []pipelineChatTool) {
	reqCtx, cancel := context.WithTimeout(turnCtx, pipelineChatTimeout)
	defer cancel()

	res, err := p.doChatRequest(reqCtx, model, msgs, tools)
	if err == nil && res.StatusCode == http.StatusBadRequest && len(tools) > 0 {
		raw, _ := io.ReadAll(io.LimitReader(res.Body, 4096))
		res.Body.Close()
		msg := extractAPIError(raw)
		if !strings.Contains(strings.ToLower(msg), "tool") {
			p.emitError(codeUpstreamFailed, fmt.Sprintf("chat HTTP %d: %s", http.StatusBadRequest, clipRunes(msg, 200)))
			return
		}
		p.mu.Lock()
		p.toolsDisabled = true
		p.mu.Unlock()
		res, err = p.doChatRequest(reqCtx, model, msgs, nil) // the service refused the tools: ask again without
	}
	if err != nil {
		if turnCtx.Err() == nil {
			p.emitError(codeUpstreamFailed, "chat: "+clipRunes(err.Error(), 200))
		}
		return
	}
	defer res.Body.Close()

	if res.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(io.LimitReader(res.Body, 4096))
		code := codeUpstreamFailed
		switch res.StatusCode {
		case http.StatusUnauthorized, http.StatusForbidden:
			code = codeUpstreamForbidden
		case http.StatusServiceUnavailable:
			code = codeUpstreamUnavailable
		}
		p.emitError(code, fmt.Sprintf("chat HTTP %d: %s", res.StatusCode, clipRunes(extractAPIError(raw), 200)))
		return
	}

	p.mu.Lock()
	if turnCtx.Err() != nil {
		p.mu.Unlock()
		return
	}
	p.replyStarted = true
	p.mu.Unlock()
	if err := p.emit(turnCtx, map[string]any{"type": "pipeline.reply.start", "id": replyID}); err != nil {
		return
	}

	var fullText strings.Builder
	var completedTools []pipelineChatToolCall
	var streamErr error

	ct := strings.ToLower(res.Header.Get("Content-Type"))
	if strings.Contains(ct, "application/json") && !strings.Contains(ct, "event-stream") {
		completedTools, streamErr = p.readJSONChatResponse(turnCtx, res.Body, replyID, &fullText)
	} else {
		completedTools, streamErr = p.readSSEChatResponse(turnCtx, res.Body, replyID, &fullText)
	}

	if turnCtx.Err() != nil {
		// Barge-in or session close: keep the partial text (cut to what was heard by pipeline.heard), never incomplete
		// tool calls.
		if p.sessionCtx.Err() == nil && fullText.Len() > 0 {
			p.mu.Lock()
			p.keepReplyLocked(pipelineChatMessage{Role: "assistant", Content: fullText.String(), reply: replyID})
			p.mu.Unlock()
		}
		return
	}

	if streamErr != nil {
		p.emitError(codeUpstreamFailed, "chat stream: "+clipRunes(streamErr.Error(), 200))
	}

	p.mu.Lock()
	if fullText.Len() > 0 || len(completedTools) > 0 {
		p.keepReplyLocked(pipelineChatMessage{Role: "assistant", Content: fullText.String(), ToolCalls: completedTools, reply: replyID})
		for _, tc := range completedTools {
			p.pendingTools[tc.ID] = true
			p.pendingToolOrder = append(p.pendingToolOrder, tc.ID)
		}
	}
	p.mu.Unlock()

	for _, tc := range completedTools {
		if err := p.emit(turnCtx, map[string]any{
			"type":      "pipeline.tool_call",
			"call_id":   tc.ID,
			"name":      tc.Function.Name,
			"arguments": tc.Function.Arguments,
		}); err != nil {
			return
		}
	}
	_ = p.emit(p.sessionCtx, map[string]any{"type": "pipeline.turn_end", "id": replyID})
}

func (p *pipelineLink) doChatRequest(ctx context.Context, model string, msgs []pipelineChatMessage, tools []pipelineChatTool) (*http.Response, error) {
	body := map[string]any{
		"model":    model,
		"messages": msgs,
		"stream":   true,
	}
	if len(tools) > 0 {
		body["tools"] = tools
	}
	for k, v := range p.chatExtra {
		switch k {
		case "model", "messages", "stream", "tools":
			continue // chat_extra never overrides the fields the pipeline sets
		}
		body[k] = v
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.chatURL, bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	if p.chatKey != "" {
		req.Header.Set("Authorization", "Bearer "+p.chatKey)
	}
	for k, v := range p.chatHeaders {
		if reservedChatHeader(k) || !validHeaderName(k) || !validHeaderValue(v) {
			continue // never override the headers the pipeline sets
		}
		req.Header.Set(k, v)
	}
	return p.chatClient.Do(req)
}

func (p *pipelineLink) noteAssistantDelta(delta string) {
	if delta == "" {
		return
	}
	runes := utf8.RuneCountInString(delta)
	dur := max(time.Duration(runes)*80*time.Millisecond, 500*time.Millisecond)
	now := time.Now()
	p.mu.Lock()
	p.estPlayEnd = now.Add(min(max(p.estPlayEnd.Sub(now), 0)+dur, 60*time.Second)) // after what plays already, 60 s at most
	p.mu.Unlock()
}

func (p *pipelineLink) readJSONChatResponse(turnCtx context.Context, body io.Reader, replyID string, fullText *strings.Builder) ([]pipelineChatToolCall, error) {
	raw, err := io.ReadAll(io.LimitReader(body, 4<<20))
	if err != nil {
		return nil, err
	}
	var resp struct {
		Choices []struct {
			Message struct {
				Content   string                 `json:"content"`
				ToolCalls []pipelineChatToolCall `json:"tool_calls"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return nil, err
	}
	if len(resp.Choices) == 0 {
		return nil, nil
	}
	msg := resp.Choices[0].Message
	if msg.Content != "" {
		fullText.WriteString(msg.Content)
		p.noteAssistantDelta(msg.Content)
		if err := p.emit(turnCtx, map[string]any{"type": "pipeline.assistant.delta", "delta": msg.Content}); err != nil {
			return nil, err
		}
	}
	var tools []pipelineChatToolCall
	for i, tc := range msg.ToolCalls {
		if call, ok := chatToolCall(replyID, i, tc.ID, tc.Type, tc.Function.Name, tc.Function.Arguments); ok {
			tools = append(tools, call)
		}
	}
	return tools, nil
}

// chatToolCall is the function call at index i of reply replyID as the service sent it, with what it left out filled
// in; ok is false when it names no function.
func chatToolCall(replyID string, i int, id, typ, name, args string) (call pipelineChatToolCall, ok bool) {
	if name == "" {
		return call, false
	}
	if id == "" {
		id = fmt.Sprintf("%s-call-%d", replyID, i)
	}
	if strings.TrimSpace(args) == "" {
		args = "{}"
	}
	return pipelineChatToolCall{ID: id, Type: firstNonEmpty(typ, "function"), Function: pipelineChatToolCallFunc{Name: name, Arguments: args}}, true
}

func (p *pipelineLink) readSSEChatResponse(turnCtx context.Context, body io.Reader, replyID string, fullText *strings.Builder) ([]pipelineChatToolCall, error) {
	type toolAcc struct {
		id   string
		typ  string
		name strings.Builder
		args strings.Builder
	}
	accByIdx := map[int]*toolAcc{}
	var idxOrder []int

	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 0, 64*1024), pipelineScannerMaxBytes)
	for scanner.Scan() {
		if turnCtx.Err() != nil {
			return nil, turnCtx.Err()
		}
		data, ok := strings.CutPrefix(strings.TrimSpace(scanner.Text()), "data:") // not a comment (":") or another field
		if data = strings.TrimSpace(data); !ok || data == "" {
			continue
		}
		if data == "[DONE]" {
			break
		}
		var chunk struct {
			Choices []struct {
				Delta struct {
					Content   string `json:"content"`
					ToolCalls []struct {
						Index    int    `json:"index"`
						ID       string `json:"id"`
						Type     string `json:"type"`
						Function struct {
							Name      string `json:"name"`
							Arguments string `json:"arguments"`
						} `json:"function"`
					} `json:"tool_calls"`
				} `json:"delta"`
			} `json:"choices"`
			Error *struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := json.Unmarshal([]byte(data), &chunk); err != nil {
			continue
		}
		if chunk.Error != nil && chunk.Error.Message != "" {
			return nil, errors.New(chunk.Error.Message)
		}
		if len(chunk.Choices) == 0 {
			continue
		}
		delta := chunk.Choices[0].Delta
		if delta.Content != "" {
			fullText.WriteString(delta.Content)
			p.noteAssistantDelta(delta.Content)
			if err := p.emit(turnCtx, map[string]any{
				"type":  "pipeline.assistant.delta",
				"delta": delta.Content,
			}); err != nil {
				return nil, err
			}
		}
		for _, tc := range delta.ToolCalls {
			acc, exists := accByIdx[tc.Index]
			if !exists {
				acc = &toolAcc{typ: "function"}
				accByIdx[tc.Index] = acc
				idxOrder = append(idxOrder, tc.Index)
			}
			if tc.ID != "" {
				acc.id = tc.ID
			}
			if tc.Type != "" {
				acc.typ = tc.Type
			}
			acc.name.WriteString(tc.Function.Name)
			acc.args.WriteString(tc.Function.Arguments)
		}
	}
	if err := scanner.Err(); err != nil && turnCtx.Err() == nil {
		return nil, err
	}
	slices.Sort(idxOrder)
	var tools []pipelineChatToolCall
	for _, idx := range idxOrder {
		acc := accByIdx[idx]
		if call, ok := chatToolCall(replyID, idx, acc.id, acc.typ, strings.TrimSpace(acc.name.String()), acc.args.String()); ok {
			tools = append(tools, call)
		}
	}
	return tools, nil
}

func extractAPIError(raw []byte) string {
	var e struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
		Message string `json:"message"`
	}
	if json.Unmarshal(raw, &e) == nil {
		if msg := firstNonEmpty(e.Error.Message, e.Message); msg != "" {
			return msg
		}
	}
	return strings.TrimSpace(string(raw))
}
