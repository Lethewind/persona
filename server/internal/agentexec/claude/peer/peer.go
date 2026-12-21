// Package peer implements the Claude Code cross-session peer inbox wire.
//
// Claude Code's peer inbox (read from its 2.1.308 bundle; 2.1.291 is the same;
// docs/integrations/claude-integration.md "The peer inbox"): every interactive
// claude since 2.1.29x listens on a local socket for messages other Claude
// sessions send it (SendMessage), and names it in its sessions/<pid>.json as
// messagingSocketPath, with peerProtocol 1. On Windows it is a named pipe,
// \\.\pipe\LOCAL\cc-msg-<32 hex>; on macOS and Linux a unix socket,
// $XDG_RUNTIME_DIR/cc-socks/<pid>.sock or /tmp/cc-socks-<uid>/<pid>.sock.
//
// The wire is one JSON object per line, written by the sender and never
// answered on the connection: the sender writes its lines and closes. The first
// line may be {"type":"auth","token":"<peerToken>"}; on Windows it must be (an
// inbox there drops a connection whose first line is not a good auth line). The
// token is in <config dir>/sessions/<pid>.<sha256 of the canonical socket
// path>.key, a small JSON file only this user may read: {"peerToken": 32 hex,
// "procStartFt" / "procStart", "pidDomain"}. A message is {"type":"user",
// "message":{"role":"user","content":"…"}} with optional msgV (1), msg_id (a
// uuid), priority ("next", the default; "now" or "later"), from
// ("uds:<socket>", the sender's own inbox) and session_id (when set and not
// the session's, the line is dropped).
//
// The content is what the model reads, after Claude Code's own line "Another
// Claude session sent a message:" and its warning that a peer is not the user.
// A Claude sender wraps the body in <cross-session-message …>; the session
// takes the sender's name, its mode and the body from that envelope into the
// transcript line's origin. Persona wraps it too, named "Persona" (Sender),
// with no from (it has no inbox of its own) and with from-mode only as the
// node's attestation says. Inside, a head says whose words they are (Voice):
// the owner's own under prompts/agents/peer_message, anyone else's under
// prompts/agents/peer_relay (#25790).
//
// from-mode is the sender's permission-mode class, "bypass" or "prompting".
package peer

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/dialogwire"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

const (
	// Protocol is the only messagingSocketPath protocol the node speaks (sessions/<pid>.json peerProtocol).
	Protocol = 1
	// LineMax is the inbox's line cap (1 MiB, characters): a longer line drops the connection.
	LineMax = 1 << 20
	// DialWait bounds connecting and the inbox reading the line.
	DialWait = 5 * time.Second
	// KeyMax: a key file is a few hundred bytes; Claude Code reads at most 4 KiB of one.
	KeyMax = 4 << 10
	// Sender is the name the node signs its messages with (the envelope's from-name, the chat's "From"); the
	// transcript reader takes the user's words out of a message signed so.
	Sender = transcript.PersonaPeer
	// Tag is Claude Code's envelope for a message from another session.
	Tag = "cross-session-message"
	// ModeBypass / ModePrompting are the from-mode classes (attestation).
	ModeBypass    = "bypass"
	ModePrompting = "prompting"
)

// Send priorities. Next queues behind a running turn (or runs when the session
// rests); Now cuts the running turn and its question/permission prompt at once.
const (
	Next = "next"
	Now  = "now"
)

// Refusal codes of a send through the peer inbox (nothing reached the session; the app shows why).
const (
	CodeUnsupported = "peer_unsupported" // no inbox, or not one the node can speak to (protocol, platform)
	CodeUnreachable = "peer_unreachable" // the inbox is not there, or its key is missing
	CodeTooLong     = "peer_too_long"    // longer than the inbox takes in one line
	CodeUnconfirmed = "peer_unconfirmed" // written, but the session has not taken it (held, dropped): delivery unknown
	CodeHeld        = "peer_held"        // written, and the session wrote that it holds it for approval (HeldSeen)
	CodeCommand     = "peer_command"     // a slash command, which the inbox does not run
)

// User-facing refusal wording (the hub localizes by code, rpc-errors.peer_*).
const (
	MsgNoInbox     = "这个 Claude 没有开放会话之间的消息通道（它的版本太旧，或这项功能在那边关着）：在电脑上接着用它。这次没有发送。"
	MsgProtocol    = "这个 Claude 的消息通道版本 Persona 不认识：在电脑上接着用它，或更新 Persona。这次没有发送。"
	MsgPlatform    = "这台电脑上连不了这个 Claude 的消息通道：在电脑上接着用它。这次没有发送。"
	MsgKey         = "找不到这个 Claude 的消息通道钥匙（它可能刚重启或正在退出）：稍后再发，或在电脑上接着用它。这次没有发送。"
	MsgUnreach     = "连不上这个 Claude 的消息通道（它可能刚退出）：稍后再发，或在电脑上接着用它。这次没有发送。"
	MsgTooLong     = "消息太长，会话之间的消息通道一次放不下：分成几条发。这次没有发送。"
	MsgWriteBroke  = "给这个 Claude 的消息写到一半连接断了，不知道它收到没有：先在电脑上看一眼再决定要不要重发。"
	MsgUnconfirmed = "消息已交给这个 Claude，但它还没有收下：可能在等电脑上批准（权限模式是跳过确认的会话会先扣下其他会话发来的消息），也可能和上一条重复被丢掉了。先在电脑上看一眼再决定要不要重发。"
	MsgHeld        = "消息已交给这个 Claude，但它扣下了这条消息，在等电脑上批准：在电脑上允许后它才会收下。不用重发。"
	MsgCommand     = "会话之间的消息通道只送普通消息，不执行斜杠命令：命令请在电脑上输入。这次没有发送。"
)

// HeldNoticePrefix starts the transcript notice of a held peer message.
const HeldNoticePrefix = "Held peer message"

// ScanMax bounds a transcript line Seen decodes.
const ScanMax = 8 << 20

// Peer is where a running Claude's inbox is and how to reach it, from its
// sessions/<pid>.json. Its fields stay private: the node builds it through
// NewPeer and adjusts the attestation/voice with the With* methods.
type Peer struct {
	pid      int
	socket   string // messagingSocketPath
	protocol int    // Protocol
	keyDir   string // the sessions directory its key file is in
	voice    Voice  // whose words the message carries, which the head says (VoiceOf)
	fromMode string // the class stated in the envelope's from-mode; "" states none
}

// NewPeer builds a Peer for a process. ok is false when the process names no
// inbox socket (the original peerOf predicate).
func NewPeer(pid int, socket string, protocol int, keyDir string) (Peer, bool) {
	if socket == "" {
		return Peer{}, false
	}
	return Peer{pid: pid, socket: socket, protocol: protocol, keyDir: keyDir}, true
}

// Socket is the inbox socket path or named pipe.
func (p Peer) Socket() string { return p.socket }

// PID is the owning Claude process id.
func (p Peer) PID() int { return p.pid }

// WithVoice returns a copy carrying v.
func (p Peer) WithVoice(v Voice) Peer { p.voice = v; return p }

// WithFromMode returns a copy stating fromMode in the envelope.
func (p Peer) WithFromMode(fromMode string) Peer { p.fromMode = fromMode; return p }

// Voice is the message's voice.
func (p Peer) Voice() Voice { return p.voice }

// Voice is whose words a message to the inbox carries: owner (prompts/agents/peer_message)
// or relayed (#25790, #16407). All fields are private; construct with NewVoice.
type Voice struct {
	owner                                      bool
	from, fromMachine, fromSession, executable string
}

// NewVoice builds the voice the head renders.
func NewVoice(owner bool, from, fromMachine, fromSession, executable string) Voice {
	return Voice{owner: owner, from: from, fromMachine: fromMachine, fromSession: fromSession, executable: executable}
}

// Owner reports whether the words are the owner's own.
func (v Voice) Owner() bool { return v.owner }

// QuotedExecutable returns the first absolute node executable path encoded as a
// JSON string for prompt instructions, or "" when none is an absolute path.
func QuotedExecutable(paths ...string) string {
	program := cmp.Or(paths...)
	if !proto.NodeAbs(program) {
		return ""
	}
	encoded, err := json.Marshal(program)
	if err != nil {
		return ""
	}
	return string(encoded)
}

type relayFromKey struct{}

type relayMeta struct {
	held    dialogwire.HeldSend
	machine string
}

// WithRelayFrom keeps manager-attested sender identity for the relay head
// (#25790, #16407) and held cards (#25941).
func WithRelayFrom(ctx context.Context, from dialogwire.HeldSend, machine string) context.Context {
	if strings.TrimSpace(from.From) == "" && from.FromSession == "" && machine == "" {
		return ctx
	}
	return context.WithValue(ctx, relayFromKey{}, relayMeta{held: from, machine: machine})
}

func relayMetaOf(ctx context.Context) relayMeta {
	r, _ := ctx.Value(relayFromKey{}).(relayMeta)
	return r
}

// RelayFromOf is who the manager says wrote the text ctx sends (WithRelayFrom), zero when it said nothing.
func RelayFromOf(ctx context.Context) dialogwire.HeldSend { return relayMetaOf(ctx).held }

// RelayMachineOf is the machine the relay sender came from.
func RelayMachineOf(ctx context.Context) string { return relayMetaOf(ctx).machine }

// SendError is why a send through the inbox was refused before anything reached
// the session: Code (peer_*) and a localized Message (Chinese as the node's
// other refusals).
type SendError struct {
	code, msg string
	cause     error
}

// Error renders the refusal, appending the underlying cause in the same Chinese
// parenthesis shape as the node's other peer refusals.
func (e *SendError) Error() string {
	if e.cause != nil {
		return e.msg + "（" + e.cause.Error() + "）"
	}
	return e.msg
}

// Unwrap exposes the underlying cause.
func (e *SendError) Unwrap() error { return e.cause }

// Code is the stable peer_* refusal code.
func (e *SendError) Code() string { return e.code }

// Message is the localized refusal text.
func (e *SendError) Message() string { return e.msg }

// Send writes text to the inbox as one message to sessionID at priority Next.
// nil says the inbox read the line, not that the session took it (Taken).
// Refusals come back as *SendError (nothing sent); any other error came after
// the line was written (the inbox may have it): the caller checks the
// transcript before calling it unknown.
func Send(ctx context.Context, p Peer, sessionID, text, language string) error {
	return SendAt(ctx, p, sessionID, text, Next, language)
}

// SendAt is Send at an explicit priority (Next, Now).
func SendAt(ctx context.Context, p Peer, sessionID, text, priority, language string) error {
	if p.socket == "" {
		return &SendError{code: CodeUnsupported, msg: MsgNoInbox}
	}
	if p.protocol != Protocol {
		return &SendError{code: CodeUnsupported, msg: MsgProtocol, cause: fmt.Errorf("peerProtocol %d", p.protocol)}
	}
	if !PathUsable(p.socket) {
		return &SendError{code: CodeUnsupported, msg: MsgPlatform}
	}
	token, err := Token(p)
	if err != nil {
		if AuthRequired {
			return &SendError{code: CodeUnreachable, msg: MsgKey, cause: err}
		}
		token = "" // auth is optional on this platform: a missing key file takes the line without it
	}
	msg, err := MessageFor(sessionID, text, priority, p.fromMode, language, p.voice)
	if err != nil {
		return &SendError{code: CodeUnsupported, msg: MsgNoInbox, cause: err}
	}
	var buf []byte
	if token != "" {
		auth, _ := json.Marshal(map[string]string{"type": "auth", "token": token})
		buf = append(append(buf, auth...), '\n')
	}
	buf = append(append(buf, msg...), '\n')
	if len(buf) > LineMax {
		return &SendError{code: CodeTooLong, msg: MsgTooLong}
	}
	dctx, cancel := context.WithTimeout(ctx, DialWait)
	defer cancel()
	conn, err := dialPeer(dctx, p.socket)
	if err != nil {
		return &SendError{code: CodeUnreachable, msg: MsgUnreach, cause: err}
	}
	defer conn.Close()
	_ = conn.SetWriteDeadline(time.Now().Add(DialWait))
	if _, err := conn.Write(buf); err != nil {
		return fmt.Errorf("%s: %w", MsgWriteBroke, err)
	}
	// Until the inbox read it: on a pipe, a flush returns once the other end read everything; on a socket, its end
	// closing after ours (finish).
	if err := finish(conn, DialWait); err != nil {
		return fmt.Errorf("%s: %w", MsgWriteBroke, err)
	}
	return nil
}

// wireMessage is the typed peer user-message line. Field order matches the
// historical map encoding (encoding/json sorts map keys), so the bytes the
// inbox receives are unchanged.
type wireMessage struct {
	Message   wireContent `json:"message"`
	MsgV      int         `json:"msgV"`
	MsgID     string      `json:"msg_id"`
	Priority  string      `json:"priority"`
	SessionID string      `json:"session_id"`
	Type      string      `json:"type"`
}

type wireContent struct {
	Content string `json:"content"`
	Role    string `json:"role"`
}

// Message is the message line for text, the owner's own words, with what the
// model is told of them (prompts/agents/peer_message), signed Sender, for
// sessionID; msgV 1, a fresh msg_id, priority Next, stating no from-mode.
func Message(sessionID, text string) ([]byte, error) {
	return MessageAt(sessionID, text, Next, "")
}

// MessageAt is Message at priority, stating fromMode ("" for none).
func MessageAt(sessionID, text, priority, fromMode string) ([]byte, error) {
	return MessageFor(sessionID, text, priority, fromMode, "", NewVoice(true, "", "", "", ""))
}

// MessageFor is the message line for text in voice: the owner's own under
// prompts/agents/peer_message, anyone else's under prompts/agents/peer_relay,
// the head in language ("" for the default).
func MessageFor(sessionID, text, priority, fromMode, language string, voice Voice) ([]byte, error) {
	if strings.TrimSpace(text) == "" {
		return nil, errors.New("empty message")
	}
	body := prompts.RenderPeerRelay(prompts.PeerRelay{Language: language, Sender: voice.from, ReplyMachine: voice.fromMachine, ReplySession: voice.fromSession, Executable: voice.executable, Text: text})
	if voice.owner {
		body = prompts.RenderPeerMessage(prompts.PeerMessage{Language: language, Text: text})
	}
	return MarshalNoEscape(wireMessage{
		Type:      "user",
		Message:   wireContent{Role: "user", Content: Envelope(body, fromMode)},
		Priority:  priority,
		MsgV:      1,
		MsgID:     MsgID(),
		SessionID: sessionID,
	})
}

// Envelope wraps text as a Claude sender does: the tag on its own lines around
// the body, with the body's own closing tags made inert (</… becomes <\/…, as
// Claude Code's stt does); from-mode follows from-name when fromMode is set.
func Envelope(text, fromMode string) string {
	attrs := ` from-name="` + Sender + `"`
	if fromMode != "" {
		attrs += ` from-mode="` + fromMode + `"`
	}
	return "<" + Tag + attrs + ">" + "\n" + CloseRe.ReplaceAllString(text, `<\$1`) + "\n</" + Tag + ">"
}

// CloseRe matches a closing envelope tag.
var CloseRe = lazyre.New(`(?i)<(/` + Tag + `)`)

// MarshalNoEscape is json.Marshal without HTML escaping (<, >, & as they are, as JavaScript writes them).
func MarshalNoEscape(v any) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(b.Bytes(), "\n"), nil
}

// MsgID is a random uuid (version 4), the shape Claude Code checks msg_id against.
func MsgID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	h := hex.EncodeToString(b[:])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}

// PipeRe is a Windows named pipe path as Claude Code takes one.
var PipeRe = lazyre.New(`(?i)^[\\/]{2}[.?][\\/]pipe[\\/](?:(LOCAL)[\\/])?([^\\/]+)$`)

// KeyName is the key file's name for the inbox at socket, as Claude Code
// derives it: the sha256 (hex) of the canonical path after the pid. "" for a
// path Claude Code would not name a key for.
func KeyName(pid int, socket string) string {
	var canon string
	if m := PipeRe.FindStringSubmatch(socket); m != nil {
		name := m[2]
		if name == "." || name == ".." || strings.HasSuffix(name, ".") || strings.HasSuffix(name, " ") {
			return ""
		}
		if m[1] != "" {
			name = "LOCAL\\" + name
		}
		canon = `\\.\pipe\` + strings.ToLower(name)
	} else {
		if slices.Contains(strings.Split(filepath.ToSlash(socket), "/"), "..") || !filepath.IsAbs(socket) {
			return ""
		}
		canon = filepath.Clean(socket)
	}
	sum := sha256.Sum256([]byte(canon))
	return strconv.Itoa(pid) + "." + hex.EncodeToString(sum[:]) + ".key"
}

// Token reads the inbox's token from its key file next to the sessions/<pid>.json.
func Token(p Peer) (string, error) {
	name := KeyName(p.pid, p.socket)
	if name == "" {
		return "", errors.New("no key name for this socket path")
	}
	f, err := os.Open(filepath.Join(p.keyDir, name))
	if err != nil {
		return "", err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, KeyMax+1))
	if err != nil {
		return "", err
	}
	if len(b) > KeyMax {
		return "", errors.New("key file too large")
	}
	var k struct {
		PeerToken string `json:"peerToken"`
	}
	if err := json.Unmarshal(b, &k); err != nil {
		return "", err
	}
	if !TokenRe.MatchString(k.PeerToken) {
		return "", errors.New("key file has no token")
	}
	return k.PeerToken, nil
}

// TokenRe is the 32-hex peer token shape.
var TokenRe = lazyre.New(`^[0-9a-f]{32}$`)

// Reachable reports whether the inbox looks usable from here: a path this
// platform dials, the protocol spoken, and (where required) a key file. It
// opens nothing.
func Reachable(p Peer) bool {
	if p.socket == "" || p.protocol != Protocol || !PathUsable(p.socket) {
		return false
	}
	if !AuthRequired {
		return true
	}
	_, err := Token(p)
	return err == nil
}

// Taken waits up to wait for the transcript (find: its path, "" while it has
// none) to show, past offset, that the session took a message with this text.
func Taken(ctx context.Context, find func() string, offset int64, text string, wait time.Duration) bool {
	needle := Needle(text)
	if needle == "" {
		return false
	}
	deadline := time.Now().Add(wait)
	for {
		if path := find(); path != "" && Seen(path, offset, needle) {
			return true
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			return false
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(150 * time.Millisecond):
		}
	}
}

// Needle is the first words of text as the envelope carries them, at most 40
// runes to the end of its first line; "" when there is nothing to look for.
func Needle(text string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(CloseRe.ReplaceAllString(text, `<\$1`)), "\n")
	r := []rune(strings.TrimSpace(line))
	if len(r) > 40 {
		r = r[:40]
	}
	return string(r)
}

// Seen reports whether a line past offset is a queue-operation, or a line with a
// peer origin, whose text has needle in it.
func Seen(path string, offset int64, needle string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return false
	}
	br := bufio.NewReaderSize(f, 64<<10)
	for {
		l, err := Line(br)
		if LineSeen(l, needle) {
			return true
		}
		if err != nil {
			return false
		}
	}
}

// HeldSeen reports whether a past-offset line is the held-message notice.
func HeldSeen(path string, offset int64) bool {
	_, ok := HeldNotice(path, offset)
	return ok
}

// HeldNotice reads the held-message notice past offset and returns the hold
// reason the notice names (#25972); ok false when no Persona-signed notice is past offset.
func HeldNotice(path string, offset int64) (dialogwire.HeldCause, bool) {
	f, err := os.Open(path)
	if err != nil {
		return "", false
	}
	defer f.Close()
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return "", false
	}
	br := bufio.NewReaderSize(f, 64<<10)
	for {
		l, err := Line(br)
		if bytes.Contains(l, []byte(HeldNoticePrefix)) {
			var e struct {
				Type    string `json:"type"`
				Content string `json:"content"`
			}
			if json.Unmarshal(l, &e) == nil && e.Type == "system" && strings.HasPrefix(e.Content, HeldNoticePrefix) &&
				strings.Contains(e.Content, "(peer claims name: "+Sender+")") {
				return HeldCauseFromNotice(e.Content), true
			}
		}
		if err != nil {
			return "", false
		}
	}
}

// HeldCauseFromNotice maps the reason wording inside the held notice to the
// closed cause set the web card's grey line localizes.
func HeldCauseFromNotice(content string) dialogwire.HeldCause {
	switch {
	case strings.Contains(content, "did not attest its permission mode"):
		return dialogwire.HeldNoMode
	case strings.Contains(content, "permission mode class doesn't match"):
		return dialogwire.HeldMismatch
	case strings.Contains(content, `"crossSessionInbound"`) || strings.Contains(content, "crossSessionInbound"):
		return dialogwire.HeldSetting
	}
	return ""
}

// Line is br's next line without its newline: nil when longer than ScanMax.
// err is the last read's; io.EOF with a line is a last line without newline.
func Line(br *bufio.Reader) ([]byte, error) {
	b, err := br.ReadSlice('\n')
	if !errors.Is(err, bufio.ErrBufferFull) {
		return bytes.TrimSuffix(b, []byte("\n")), err
	}
	l := append([]byte(nil), b...) // copied: the next read reuses b
	for errors.Is(err, bufio.ErrBufferFull) {
		b, err = br.ReadSlice('\n')
		if l != nil && len(l)+len(b) <= ScanMax {
			l = append(l, b...)
		} else {
			l = nil
		}
	}
	return bytes.TrimSuffix(l, []byte("\n")), err
}

// LineSeen reports whether l is a queue-operation, or a peer-origin line, whose
// text has needle in it.
func LineSeen(l []byte, needle string) bool {
	if !bytes.Contains(l, []byte(`"queue-operation"`)) && !bytes.Contains(l, []byte(`"peer"`)) {
		return false
	}
	var e struct {
		Type    string `json:"type"`
		Content string `json:"content"`
		Message struct {
			Content json.RawMessage `json:"content"`
		} `json:"message"`
		Origin *struct {
			Kind string `json:"kind"`
			Body string `json:"body"`
		} `json:"origin"`
	}
	if json.Unmarshal(l, &e) != nil {
		return false
	}
	var said string
	_ = json.Unmarshal(e.Message.Content, &said)
	switch {
	case e.Type == "queue-operation" && strings.Contains(e.Content, needle):
		return true
	case e.Origin != nil && e.Origin.Kind == "peer" && (strings.Contains(e.Origin.Body, needle) || strings.Contains(said, needle)):
		return true
	}
	return false
}

// EnvelopeRe is Claude Code 2.1.326's parser of the cross-session envelope
// (its jl), with the attribute order it accepts. An envelope it does not match
// carries no from-mode. The body group preserves escaped closing tags.
var EnvelopeRe = lazyre.New(`^<cross-session-message(?: from="([A-Za-z0-9%:_/.\\-]+)")?(?: from-session="([A-Za-z0-9_-]{1,80})")?(?: hop-chain="([0-9a-f]{24}(?:,[0-9a-f]{24}){0,31})")?(?: from-name="([^"<>\n\r]+)")?(?: from-mode="(bypass|prompting)")?(?: from-plugin="([^"<>\n\r]+)")?>\n([\s\S]*)\n</cross-session-message>$`)

// Takes reports whether a Claude Code session of class class (bypass /
// prompting), with crossSessionInbound unset, takes a peer message: a stated
// from-mode is taken only when it is the session's class; with none stated a
// bypass session holds it and a prompting one takes it.
func Takes(class, content string) bool {
	m := EnvelopeRe.FindStringSubmatch(content)
	if m != nil && m[5] != "" {
		return m[5] == class
	}
	return class != ModeBypass
}
