package feishu

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
)

// Handler receives one decoded Feishu event or card callback JSON payload.
// Returning a non-nil response marshals it back as the callback data (e.g. card toast or updated card).
type Handler func(ctx context.Context, payload []byte) (any, error)

// ConnState describes the live long-connection status of a bot instance.
type ConnState struct {
	Connected bool      `json:"connected"`
	Since     time.Time `json:"since,omitzero"`
	LastEvent time.Time `json:"last_event,omitzero"`
	Error     string    `json:"error,omitempty"`
}

type wsClientConfig struct {
	PingInterval int `json:"PingInterval,omitempty"`
}

// Conn maintains a persistent Feishu WebSocket connection with automatic reconnect,
// ping/pong keepalive, and multi-fragment frame reassembly.
type Conn struct {
	api     *Client
	handler Handler
	logf    func(string, ...any)

	mu    sync.Mutex
	state ConnState
	ping  time.Duration
	parts map[string]*partialFrame
}

type partialFrame struct {
	bufs [][]byte
	at   time.Time
}

const (
	defaultPingInterval = 2 * time.Minute
	pongGrace           = 5 * time.Second
	minReconnectBackoff = 2 * time.Second
	maxReconnectBackoff = time.Minute
)

// NewConn creates a long-connection runner for api.
func NewConn(api *Client, handler Handler, logf func(string, ...any)) *Conn {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	return &Conn{
		api:     api,
		handler: handler,
		logf:    logf,
		ping:    defaultPingInterval,
		parts:   map[string]*partialFrame{},
	}
}

// State returns a snapshot of the current connection state.
func (c *Conn) State() ConnState {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.state
}

// Run connects and reconnects until ctx is cancelled.
func (c *Conn) Run(ctx context.Context) {
	backoff := minReconnectBackoff
	lastErr := ""
	for ctx.Err() == nil {
		start := time.Now()
		err := c.runOnce(ctx)
		if ctx.Err() != nil {
			return
		}
		if time.Since(start) > time.Minute {
			backoff = minReconnectBackoff
		}
		c.mu.Lock()
		c.state.Connected = false
		c.state.Since = time.Now()
		if err != nil {
			c.state.Error = err.Error()
		}
		c.mu.Unlock()
		if err != nil && err.Error() != lastErr {
			c.logf("feishu-bots [%s]: ws disconnected: %v", c.api.AppID(), err)
			lastErr = err.Error()
		}
		wait := backoff + time.Duration(rand.Int64N(int64(time.Second)))
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		backoff = min(backoff*2, maxReconnectBackoff)
	}
}

func (c *Conn) fetchEndpoint(ctx context.Context) (string, *wsClientConfig, error) {
	body, _ := json.Marshal(map[string]string{
		"AppID":     c.api.appID,
		"AppSecret": c.api.appSecret,
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.api.domain+"/callback/ws/endpoint", bytes.NewReader(body))
	if err != nil {
		return "", nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("locale", "zh")
	resp, err := c.api.http.Do(req)
	if err != nil {
		return "", nil, err
	}
	defer resp.Body.Close()

	var out struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
		Data *struct {
			URL          string          `json:"URL"`
			ClientConfig *wsClientConfig `json:"ClientConfig"`
		} `json:"data"`
	}
	if err := decodeJSON(resp.Body, &out); err != nil {
		return "", nil, fmt.Errorf("endpoint HTTP %d: %w", resp.StatusCode, err)
	}
	if out.Code != 0 || out.Data == nil || out.Data.URL == "" {
		return "", nil, &APIError{Op: "ws_endpoint", Code: out.Code, Msg: out.Msg}
	}
	return out.Data.URL, out.Data.ClientConfig, nil
}

func (c *Conn) pingEvery() time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.ping <= 0 {
		return defaultPingInterval
	}
	return c.ping
}

func (c *Conn) setPing(cfg *wsClientConfig) {
	if cfg == nil || cfg.PingInterval <= 0 {
		return
	}
	c.mu.Lock()
	c.ping = time.Duration(cfg.PingInterval) * time.Second
	c.mu.Unlock()
}

func (c *Conn) runOnce(ctx context.Context) error {
	ectx, cancel := context.WithTimeout(ctx, 15*time.Second)
	rawURL, cfg, err := c.fetchEndpoint(ectx)
	cancel()
	if err != nil {
		return err
	}
	c.setPing(cfg)

	u, err := url.Parse(rawURL)
	if err != nil || (u.Scheme != "wss" && u.Scheme != "ws") {
		return errors.New("feishu ws: invalid endpoint url")
	}
	serviceID, _ := strconv.ParseInt(u.Query().Get("service_id"), 10, 32)

	dctx, dcancel := context.WithTimeout(ctx, 15*time.Second)
	ws, resp, err := websocket.Dial(dctx, rawURL, &websocket.DialOptions{HTTPClient: c.api.http})
	dcancel()
	if err != nil {
		if resp != nil && resp.Header.Get("Handshake-Status") != "" {
			return fmt.Errorf("handshake %s %s", resp.Header.Get("Handshake-Status"), resp.Header.Get("Handshake-Msg"))
		}
		return fmt.Errorf("dial: %w", err)
	}
	defer ws.CloseNow()
	ws.SetReadLimit(16 << 20)

	c.mu.Lock()
	clear(c.parts)
	c.state.Connected = true
	c.state.Since = time.Now()
	c.state.Error = ""
	c.mu.Unlock()
	c.logf("feishu-bots [%s]: ws connected", c.api.AppID())

	cctx, stop := context.WithCancel(ctx)
	defer stop()

	var wmu sync.Mutex
	writeFrame := func(f *Frame) error {
		wmu.Lock()
		defer wmu.Unlock()
		wctx, wcancel := context.WithTimeout(cctx, 10*time.Second)
		defer wcancel()
		return ws.Write(wctx, websocket.MessageBinary, f.Marshal())
	}

	go func() {
		for {
			ping := &Frame{
				Service: int32(serviceID),
				Method:  FrameControl,
				Headers: []Header{{Key: "type", Value: "ping"}},
			}
			if err := writeFrame(ping); err != nil {
				stop()
				return
			}
			c.sweepParts()
			timer := time.NewTimer(c.pingEvery())
			select {
			case <-cctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
		}
	}()

	for {
		rctx, rcancel := context.WithTimeout(cctx, 2*c.pingEvery()+pongGrace)
		typ, data, err := ws.Read(rctx)
		rcancel()
		if err != nil {
			if cctx.Err() != nil && ctx.Err() == nil {
				return errors.New("ping failed")
			}
			return fmt.Errorf("read: %w", err)
		}
		if typ != websocket.MessageBinary {
			continue
		}
		f, err := UnmarshalFrame(data)
		if err != nil {
			continue
		}
		switch f.Method {
		case FrameControl:
			if f.Header("type") == "pong" && len(f.Payload) > 0 {
				var pcfg wsClientConfig
				if json.Unmarshal(f.Payload, &pcfg) == nil {
					c.setPing(&pcfg)
				}
			}
		case FrameData:
			go c.handleDataFrame(cctx, f, writeFrame)
		}
	}
}

func (c *Conn) handleDataFrame(ctx context.Context, f *Frame, writeFrame func(*Frame) error) {
	frameType := f.Header("type")
	if frameType != "event" && frameType != "card" {
		return
	}
	payload := f.Payload
	if f.Header("sum") != "" {
		sum, ok := f.HeaderInt("sum")
		if !ok || sum < 1 {
			return
		}
		if sum > 1 {
			seq, ok := f.HeaderInt("seq")
			if !ok {
				return
			}
			payload = c.combineParts(f.Header("message_id"), sum, seq, payload)
			if payload == nil {
				return
			}
		}
	}

	c.mu.Lock()
	c.state.LastEvent = time.Now()
	c.mu.Unlock()

	start := time.Now()
	var res any
	var err error
	func() {
		defer func() {
			if r := recover(); r != nil {
				err = fmt.Errorf("handler panic: %v", r)
			}
		}()
		res, err = c.handler(ctx, payload)
	}()

	code := http.StatusOK
	var respData []byte
	if err != nil {
		c.logf("feishu-bots [%s]: event handler error: %v", c.api.AppID(), err)
		code = http.StatusInternalServerError
	} else if res != nil {
		respData, _ = json.Marshal(res)
	}

	respBytes, _ := json.Marshal(struct {
		Code    int               `json:"code"`
		Headers map[string]string `json:"headers"`
		Data    []byte            `json:"data"`
	}{Code: code, Data: respData})

	out := *f
	out.Headers = append(append([]Header(nil), f.Headers...), Header{
		Key:   "biz_rt",
		Value: strconv.FormatInt(time.Since(start).Milliseconds(), 10),
	})
	out.Payload = respBytes
	if err := writeFrame(&out); err != nil {
		c.logf("feishu-bots [%s]: write ack error: %v", c.api.AppID(), err)
	}
}

func (c *Conn) combineParts(msgID string, sum, seq int, part []byte) []byte {
	if msgID == "" || sum <= 1 || sum > 256 || seq < 0 || seq >= sum {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	p := c.parts[msgID]
	if p == nil || len(p.bufs) != sum {
		p = &partialFrame{bufs: make([][]byte, sum)}
		c.parts[msgID] = p
	}
	p.bufs[seq] = append([]byte(nil), part...)
	p.at = time.Now()
	total := 0
	for _, b := range p.bufs {
		if b == nil {
			return nil
		}
		total += len(b)
	}
	delete(c.parts, msgID)
	combined := make([]byte, 0, total)
	for _, b := range p.bufs {
		combined = append(combined, b...)
	}
	return combined
}

func (c *Conn) sweepParts() {
	cutoff := time.Now().Add(-30 * time.Second)
	c.mu.Lock()
	defer c.mu.Unlock()
	for id, p := range c.parts {
		if p.at.Before(cutoff) {
			delete(c.parts, id)
		}
	}
}

// ParseEventEnvelope extracts event type and event body from a Feishu schema 2.0 event or card callback.
type EventEnvelope struct {
	Schema string `json:"schema"`
	Header struct {
		EventID   string `json:"event_id"`
		EventType string `json:"event_type"`
		AppID     string `json:"app_id"`
	} `json:"header"`
	Event json.RawMessage `json:"event"`
}

// MessageEvent represents im.message.receive_v1.
type MessageEvent struct {
	Sender struct {
		SenderID struct {
			OpenID string `json:"open_id"`
			UserID string `json:"user_id"`
		} `json:"sender_id"`
		SenderType string `json:"sender_type"`
	} `json:"sender"`
	Message struct {
		MessageID   string `json:"message_id"`
		RootID      string `json:"root_id"`
		ParentID    string `json:"parent_id"`
		ThreadID    string `json:"thread_id"`
		ChatID      string `json:"chat_id"`
		ChatType    string `json:"chat_type"` // "p2p" or "group"
		MessageType string `json:"message_type"`
		Content     string `json:"content"`
		Mentions    []struct {
			Key  string `json:"key"`
			Name string `json:"name"`
			ID   struct {
				OpenID string `json:"open_id"`
			} `json:"id"`
		} `json:"mentions"`
	} `json:"message"`
}

// BotAddedEvent represents im.chat.member.bot.added_v1.
type BotAddedEvent struct {
	ChatID string `json:"chat_id"`
	Name   string `json:"name"`
}

// MeetingInvitedEvent represents vc.bot.meeting_invited_v1.
type MeetingInvitedEvent struct {
	CallID    string `json:"call_id"`
	MeetingID string `json:"meeting_id"`
	Topic     string `json:"topic"`
	Inviter   struct {
		OpenID string `json:"open_id"`
	} `json:"inviter"`
}

// MeetingEndedEvent represents vc.bot.meeting_ended_v1.
type MeetingEndedEvent struct {
	MeetingID string `json:"meeting_id"`
}

// MeetingMention represents an explicit @mention inside a meeting chat activity event.
type MeetingMention struct {
	Key    string `json:"key"`
	Name   string `json:"name"`
	OpenID string `json:"open_id"`
}

// MeetingActivityEvent is the normalized form of both vc.bot.meeting_activity_v1 push events
// and GET /open-apis/vc/v1/bots/events polling items.
type MeetingActivityEvent struct {
	EventID       string
	MeetingID     string
	ActivityType  string
	SpeakerName   string
	SpeakerOpenID string
	SenderType    string
	IsBot         bool
	IsChat        bool
	IsEnded       bool
	Text          string
	Mentions      []MeetingMention
	Timestamp     time.Time
	Source        string // "push" or "poll"
}

type activityUser struct {
	Name       string `json:"name"`
	UserName   string `json:"user_name"`
	OpenID     string `json:"open_id"`
	SenderType string `json:"sender_type"`
	UserType   string `json:"user_type"`
	IsBot      bool   `json:"is_bot"`
	ID         struct {
		OpenID string `json:"open_id"`
		UserID string `json:"user_id"`
	} `json:"id"`
}

func (u *activityUser) name() string {
	if u == nil {
		return ""
	}
	return firstNonEmptyStr(u.Name, u.UserName)
}

func (u *activityUser) openID() string {
	if u == nil {
		return ""
	}
	return firstNonEmptyStr(u.OpenID, u.ID.OpenID)
}

func (u *activityUser) senderType() string {
	if u == nil {
		return ""
	}
	return firstNonEmptyStr(u.SenderType, u.UserType)
}

type activityMentionRaw struct {
	Key    string `json:"key"`
	Name   string `json:"name"`
	OpenID string `json:"open_id"`
	ID     struct {
		OpenID string `json:"open_id"`
	} `json:"id"`
}

type activityMessageRaw struct {
	MessageID   string               `json:"message_id"`
	MessageType string               `json:"message_type"`
	MsgType     string               `json:"msg_type"`
	Text        string               `json:"text"`
	Content     string               `json:"content"`
	Mentions    []activityMentionRaw `json:"mentions"`
}

type activityPayloadRaw struct {
	EventID           string          `json:"event_id"`
	ID                string          `json:"id"`
	MessageID         string          `json:"message_id"`
	MeetingID         string          `json:"meeting_id"`
	ActivityEventType string          `json:"activity_event_type"`
	ActivityType      string          `json:"activity_type"`
	EventType         string          `json:"event_type"`
	Type              string          `json:"type"`
	SpeakerName       string          `json:"speaker_name"`
	SpeakerOpenID     string          `json:"speaker_open_id"`
	SenderName        string          `json:"sender_name"`
	SenderOpenID      string          `json:"sender_open_id"`
	UserName          string          `json:"user_name"`
	OpenID            string          `json:"open_id"`
	SenderType        string          `json:"sender_type"`
	UserType          string          `json:"user_type"`
	IsBot             bool            `json:"is_bot"`
	Text              string          `json:"text"`
	Content           string          `json:"content"`
	MsgType           string          `json:"msg_type"`
	MessageType       string          `json:"message_type"`
	Timestamp         json.RawMessage `json:"timestamp"`
	CreateTime        json.RawMessage `json:"create_time"`
	EventTime         json.RawMessage `json:"event_time"`
	Speaker           *activityUser   `json:"speaker"`
	Sender            *activityUser   `json:"sender"`
	Operator          *activityUser   `json:"operator"`
	User              *activityUser   `json:"user"`
	Meeting           *struct {
		ID        string `json:"id"`
		MeetingID string `json:"meeting_id"`
	} `json:"meeting"`
	Message     *activityMessageRaw  `json:"message"`
	ChatMessage *activityMessageRaw  `json:"chat_message"`
	Caption     *activityMessageRaw  `json:"caption"`
	Mentions    []activityMentionRaw `json:"mentions"`
	Payload     *activityPayloadRaw  `json:"payload"`
}

// ParseMeetingActivityEvent decodes a vc.bot.meeting_activity_v1 push event payload
// across common flat and nested Feishu schema layouts.
func ParseMeetingActivityEvent(headerEventID string, raw []byte) (MeetingActivityEvent, error) {
	var body activityPayloadRaw
	if err := json.Unmarshal(raw, &body); err != nil {
		return MeetingActivityEvent{}, err
	}
	sub := body.Payload
	if sub == nil {
		sub = &activityPayloadRaw{}
	}

	meetingID := firstNonEmptyStr(body.MeetingID, sub.MeetingID)
	if meetingID == "" && body.Meeting != nil {
		meetingID = firstNonEmptyStr(body.Meeting.MeetingID, body.Meeting.ID)
	}
	if meetingID == "" && sub.Meeting != nil {
		meetingID = firstNonEmptyStr(sub.Meeting.MeetingID, sub.Meeting.ID)
	}

	eventID := firstNonEmptyStr(
		body.EventID, sub.EventID,
		body.MessageID, sub.MessageID,
		msgIDOf(body.Message), msgIDOf(body.ChatMessage), msgIDOf(sub.Message), msgIDOf(sub.ChatMessage),
		body.ID, sub.ID,
		headerEventID,
	)

	activityType := firstNonEmptyStr(
		body.ActivityEventType, sub.ActivityEventType,
		body.ActivityType, sub.ActivityType,
		body.EventType, sub.EventType,
		body.Type, sub.Type,
	)

	speakerName := firstNonEmptyStr(
		body.SpeakerName, sub.SpeakerName,
		body.SenderName, sub.SenderName,
		body.UserName, sub.UserName,
		body.Speaker.name(), sub.Speaker.name(),
		body.Sender.name(), sub.Sender.name(),
		body.Operator.name(), sub.Operator.name(),
		body.User.name(), sub.User.name(),
	)

	speakerOpenID := firstNonEmptyStr(
		body.SpeakerOpenID, sub.SpeakerOpenID,
		body.SenderOpenID, sub.SenderOpenID,
		body.OpenID, sub.OpenID,
		body.Speaker.openID(), sub.Speaker.openID(),
		body.Sender.openID(), sub.Sender.openID(),
		body.Operator.openID(), sub.Operator.openID(),
		body.User.openID(), sub.User.openID(),
	)

	senderType := strings.ToLower(firstNonEmptyStr(
		body.SenderType, sub.SenderType,
		body.UserType, sub.UserType,
		body.Sender.senderType(), sub.Sender.senderType(),
		body.Speaker.senderType(), sub.Speaker.senderType(),
		body.Operator.senderType(), sub.Operator.senderType(),
		body.User.senderType(), sub.User.senderType(),
	))

	isBot := body.IsBot || sub.IsBot ||
		(body.Sender != nil && body.Sender.IsBot) ||
		(body.Speaker != nil && body.Speaker.IsBot) ||
		(sub.Sender != nil && sub.Sender.IsBot) ||
		(sub.Speaker != nil && sub.Speaker.IsBot) ||
		isBotSenderType(senderType)

	rawText := firstNonEmptyStr(
		body.Text, sub.Text,
		msgTextOf(body.ChatMessage), msgTextOf(body.Message), msgTextOf(body.Caption),
		msgTextOf(sub.ChatMessage), msgTextOf(sub.Message), msgTextOf(sub.Caption),
		body.Content, sub.Content,
	)
	msgType := firstNonEmptyStr(
		body.MessageType, body.MsgType,
		sub.MessageType, sub.MsgType,
		msgTypeOf(body.ChatMessage), msgTypeOf(body.Message),
		msgTypeOf(sub.ChatMessage), msgTypeOf(sub.Message),
	)
	text := normalizeActivityText(msgType, rawText)

	var rawMentions []activityMentionRaw
	for _, list := range [][]activityMentionRaw{
		body.Mentions,
		sub.Mentions,
		msgMentionsOf(body.ChatMessage),
		msgMentionsOf(body.Message),
		msgMentionsOf(sub.ChatMessage),
		msgMentionsOf(sub.Message),
	} {
		rawMentions = append(rawMentions, list...)
	}
	mentions := make([]MeetingMention, 0, len(rawMentions))
	for _, m := range rawMentions {
		oid := firstNonEmptyStr(m.OpenID, m.ID.OpenID)
		if strings.TrimSpace(m.Key) == "" && strings.TrimSpace(m.Name) == "" && oid == "" {
			continue
		}
		mentions = append(mentions, MeetingMention{
			Key:    strings.TrimSpace(m.Key),
			Name:   strings.TrimSpace(m.Name),
			OpenID: oid,
		})
	}

	hasChatObj := body.ChatMessage != nil || body.Message != nil || sub.ChatMessage != nil || sub.Message != nil
	hasCaptionObj := body.Caption != nil || sub.Caption != nil
	ts := parseFlexibleTimestamp(body.Timestamp, body.CreateTime, body.EventTime, sub.Timestamp, sub.CreateTime, sub.EventTime)

	return MeetingActivityEvent{
		EventID:       eventID,
		MeetingID:     meetingID,
		ActivityType:  activityType,
		SpeakerName:   speakerName,
		SpeakerOpenID: speakerOpenID,
		SenderType:    senderType,
		IsBot:         isBot,
		IsChat:        classifyIsChat(activityType, hasChatObj, hasCaptionObj),
		IsEnded:       classifyIsEnded(activityType),
		Text:          text,
		Mentions:      mentions,
		Timestamp:     ts,
		Source:        "push",
	}, nil
}

// MeetingEventToActivity normalizes a polled GET /open-apis/vc/v1/bots/events item
// into the same MeetingActivityEvent representation used by real-time push events.
func MeetingEventToActivity(meetingID string, ev MeetingEvent) MeetingActivityEvent {
	actType := firstNonEmptyStr(ev.Payload.ActivityEventType, ev.Payload.EventType, ev.EventType)
	senderType := strings.ToLower(strings.TrimSpace(ev.Payload.SenderType))
	rawText := firstNonEmptyStr(ev.Payload.Text, ev.Payload.Content)
	return MeetingActivityEvent{
		EventID:       strings.TrimSpace(ev.EventID),
		MeetingID:     strings.TrimSpace(meetingID),
		ActivityType:  actType,
		SpeakerName:   firstNonEmptyStr(ev.Payload.SpeakerName, ev.Payload.SenderName),
		SpeakerOpenID: firstNonEmptyStr(ev.Payload.SpeakerOpenID, ev.Payload.SenderOpenID),
		SenderType:    senderType,
		IsBot:         ev.Payload.IsBot || isBotSenderType(senderType),
		IsChat:        classifyIsChat(actType, false, false),
		IsEnded:       classifyIsEnded(ev.EventType) || classifyIsEnded(actType),
		Text:          normalizeActivityText("", rawText),
		Timestamp:     parseTimestampString(ev.Timestamp),
		Source:        "poll",
	}
}

func isBotSenderType(senderType string) bool {
	switch strings.ToLower(strings.TrimSpace(senderType)) {
	case "bot", "app", "assistant", "system":
		return true
	default:
		return false
	}
}

func classifyIsEnded(activityType string) bool {
	lower := strings.ToLower(strings.TrimSpace(activityType))
	return strings.Contains(lower, "ended") || strings.Contains(lower, "meeting_end")
}

func classifyIsChat(activityType string, hasChatObj, hasCaptionObj bool) bool {
	lower := strings.ToLower(strings.TrimSpace(activityType))
	if strings.Contains(lower, "caption") || strings.Contains(lower, "subtitle") ||
		strings.Contains(lower, "transcript") || strings.Contains(lower, "asr") ||
		strings.Contains(lower, "speech") {
		return false
	}
	if strings.Contains(lower, "chat") || strings.Contains(lower, "message") || strings.Contains(lower, "im") {
		return true
	}
	return hasChatObj && !hasCaptionObj
}

func normalizeActivityText(msgType, raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if msgType != "" {
		if extracted := ExtractMessageText(msgType, s); extracted != "" {
			return extracted
		}
	}
	if strings.HasPrefix(s, "{") && strings.HasSuffix(s, "}") {
		var textBody struct {
			Text string `json:"text"`
		}
		if json.Unmarshal([]byte(s), &textBody) == nil && strings.TrimSpace(textBody.Text) != "" {
			return strings.TrimSpace(textBody.Text)
		}
		if extracted := ExtractMessageText("post", s); extracted != "" && extracted != s {
			return extracted
		}
	}
	return s
}

func parseFlexibleTimestamp(raws ...json.RawMessage) time.Time {
	for _, raw := range raws {
		s := strings.TrimSpace(string(raw))
		if s == "" || s == "null" {
			continue
		}
		var str string
		if json.Unmarshal(raw, &str) == nil {
			if ts := parseTimestampString(str); !ts.IsZero() {
				return ts
			}
			continue
		}
		var num int64
		if json.Unmarshal(raw, &num) == nil && num > 0 {
			return unixFlexible(num)
		}
	}
	return time.Time{}
}

func parseTimestampString(raw string) time.Time {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}
	}
	if num, err := strconv.ParseInt(s, 10, 64); err == nil && num > 0 {
		return unixFlexible(num)
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
		if ts, err := time.Parse(layout, s); err == nil {
			return ts.UTC()
		}
	}
	return time.Time{}
}

func unixFlexible(n int64) time.Time {
	if n >= 1_000_000_000_000 {
		return time.UnixMilli(n).UTC()
	}
	return time.Unix(n, 0).UTC()
}

func msgIDOf(m *activityMessageRaw) string {
	if m == nil {
		return ""
	}
	return strings.TrimSpace(m.MessageID)
}

func msgTextOf(m *activityMessageRaw) string {
	if m == nil {
		return ""
	}
	return firstNonEmptyStr(m.Text, m.Content)
}

func msgTypeOf(m *activityMessageRaw) string {
	if m == nil {
		return ""
	}
	return firstNonEmptyStr(m.MessageType, m.MsgType)
}

func msgMentionsOf(m *activityMessageRaw) []activityMentionRaw {
	if m == nil {
		return nil
	}
	return m.Mentions
}

func firstNonEmptyStr(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

// CardActionEvent represents card.action.trigger (schema 2.0).
type CardActionEvent struct {
	Operator struct {
		OpenID string `json:"open_id"`
	} `json:"operator"`
	Action struct {
		Value map[string]string `json:"value"`
	} `json:"action"`
	Context struct {
		OpenMessageID string `json:"open_message_id"`
		OpenChatID    string `json:"open_chat_id"`
	} `json:"context"`
}

// ExtractMessageText parses plain text from Feishu text / post / interactive message JSON content.
func ExtractMessageText(msgType, content string) string {
	switch msgType {
	case "text":
		var body struct {
			Text string `json:"text"`
		}
		if json.Unmarshal([]byte(content), &body) == nil {
			return strings.TrimSpace(body.Text)
		}
	case "post":
		var body struct {
			Title   string `json:"title"`
			Content [][]struct {
				Tag  string `json:"tag"`
				Text string `json:"text"`
			} `json:"content"`
		}
		if json.Unmarshal([]byte(content), &body) == nil {
			var lines []string
			if strings.TrimSpace(body.Title) != "" {
				lines = append(lines, strings.TrimSpace(body.Title))
			}
			for _, para := range body.Content {
				var line strings.Builder
				for _, elem := range para {
					if elem.Text != "" {
						line.WriteString(elem.Text)
					}
				}
				if s := strings.TrimSpace(line.String()); s != "" {
					lines = append(lines, s)
				}
			}
			return strings.Join(lines, "\n")
		}
	}
	return strings.TrimSpace(content)
}

// StripMentionKeys removes @_user_1 style mention tokens from message text.
func StripMentionKeys(text string, keys []string) string {
	out := text
	for _, key := range keys {
		if key != "" {
			out = strings.ReplaceAll(out, key, "")
		}
	}
	return strings.TrimSpace(out)
}
