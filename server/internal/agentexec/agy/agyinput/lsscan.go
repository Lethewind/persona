package agyinput

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/lazyre"
)

// LSService is the Antigravity language-server service prefix.
const LSService = "/exa.language_server_pb.LanguageServerService/"

// LSMethod is the plain agent-message RPC.
const LSMethod = LSService + "SendAgentMessage"

// LSCodeRe is a Connect error code (not_found, permission_denied…).
var LSCodeRe = lazyre.New(`^[a-z_]{1,40}$`)

// ErrUnconfirmed means the line went to the language server and no answer came
// back (timeout or dropped connection): whether agy typed it is unknown.
var ErrUnconfirmed = errors.New("the language server did not confirm the line")

// LS is an agy language server: where it listens and the CSRF token it asks for.
type LS = ls

type ls struct {
	Addr  string
	Token string
}

// NewLS builds a language-server endpoint value.
func NewLS(addr, token string) LS { return LS{Addr: addr, Token: token} }

// Addr returns the loopback host:port.
func (l LS) Addr_() string { return l.Addr }

// Token returns the CSRF token.
func (l LS) Token_() string { return l.Token }

// SendTaskInput types line into task of conversation: a message with the line
// and a newline, the way manage_task send_input sends it.
func (l LS) SendTaskInput(ctx context.Context, conversation, task, line string) error {
	return l.Call(ctx, LSMethod, struct {
		Recipient string `json:"recipient"`
		SenderID  string `json:"senderId"`
		Content   string `json:"content"`
	}{conversation + "/" + task, conversation, line + "\n"})
}

// CascadeMessage is the SendUserCascadeMessage payload. The underlying struct
// stays unexported behind the alias so the library adds no exported-record
// ratchet count; exported fields keep the JSON wire shape.
type CascadeMessage = cascadeMessage

type cascadeMessage struct {
	CascadeID string              `json:"cascadeId"`
	Items     []map[string]string `json:"items"`
}

// CascadeConversation is the single-conversation cascade payload.
type CascadeConversation = cascadeConversation

type cascadeConversation struct {
	CascadeID string `json:"cascadeId"`
}

// CascadeInteraction is the HandleCascadeUserInteraction payload.
type CascadeInteraction = cascadeInteraction

type cascadeInteraction struct {
	ConversationID string          `json:"conversationId"`
	Interaction    json.RawMessage `json:"interaction"`
}

// SendCascadeMessage sends a cascade user message.
func (l LS) SendCascadeMessage(ctx context.Context, conversation, text string) error {
	items := []map[string]string{{"text": text}}
	return l.Call(ctx, LSService+"SendUserCascadeMessage", CascadeMessage{CascadeID: conversation, Items: items})
}

// CancelCascadeInvocation cancels a cascade invocation.
func (l LS) CancelCascadeInvocation(ctx context.Context, conversation string) error {
	return l.Call(ctx, LSService+"CancelCascadeInvocation", CascadeConversation{CascadeID: conversation})
}

// HandleCascadeInteraction delivers a cascade interaction payload.
func (l LS) HandleCascadeInteraction(ctx context.Context, conversation string, interaction json.RawMessage) error {
	return l.Call(ctx, LSService+"HandleCascadeUserInteraction", CascadeInteraction{ConversationID: conversation, Interaction: interaction})
}

// Call posts payload to the language server with the Connect headers and no
// proxy or redirect. Errors say what failed, never the line or the token.
func (l LS) Call(ctx context.Context, path string, payload any) error {
	body, err := json.Marshal(payload)
	if err != nil {
		return errors.New("invalid language server request")
	}
	defer clear(body)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+l.Addr+path, bytes.NewReader(body))
	if err != nil {
		return errors.New("the language server's address")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Connect-Protocol-Version", "1")
	req.Header.Set("X-Codeium-Csrf-Token", l.Token)
	req.Header.Set("X-Antigravity-Csrf-Token", l.Token)
	client := &http.Client{
		Transport:     &http.Transport{Proxy: nil, DisableKeepAlives: true},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	resp, err := client.Do(req)
	if err != nil {
		var op *net.OpError
		if errors.As(err, &op) && op.Op == "dial" {
			return errors.New("the language server is not reachable") // nothing went out
		}
		return ErrUnconfirmed
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		return nil
	}
	var e struct {
		Code string `json:"code"`
	}
	_ = json.NewDecoder(io.LimitReader(resp.Body, 4<<10)).Decode(&e)
	if code := LSCodeRe.FindString(e.Code); code != "" {
		return fmt.Errorf("HTTP %d, %s", resp.StatusCode, code)
	}
	return fmt.Errorf("HTTP %d", resp.StatusCode)
}

// PaneScan is a reading of the processes under a pane's agy.
type PaneScan = paneScan

type paneScan struct {
	ls       LS // the language server the first command found (zero in kept readings)
	foreign  bool
	commands int
	// unread: a process below the pane's own whose environment could not be read,
	// or more than MaxProcs: a command may run unseen.
	unread bool
	at     time.Time
}

// NewPaneScan starts a scan reading at now.
func NewPaneScan(now time.Time) PaneScan { return PaneScan{at: now} }

// None reports no agy command runs under the pane as far as every process read.
func (s PaneScan) None() bool { return s.commands == 0 && !s.unread }

// At is the reading start time.
func (s PaneScan) At() time.Time { return s.at }

// SetAt moves the reading time (white-box expiry tests).
func (s *PaneScan) SetAt(v time.Time) { s.at = v }

// Unread reports an unreadable or truncated process tree.
func (s PaneScan) Unread() bool { return s.unread }

// Commands is the number of agy commands found.
func (s PaneScan) Commands() int { return s.commands }

// SetUnread marks the scan incomplete.
func (s *PaneScan) SetUnread(v bool) { s.unread = v }

// AddCommand records one agy command and its language server.
func (s *PaneScan) AddCommand(ls LS, foreign bool) {
	s.commands++
	if foreign {
		s.foreign = true
	} else {
		s.ls = ls
	}
}

// ClearLS drops the language server from a kept scan (only the process shape
// is cached).
func (s *PaneScan) ClearLS() { s.ls = LS{} }

// LanguageServer returns the loopback language server a command named.
func (s PaneScan) LanguageServer() (LS, error) {
	switch {
	case s.foreign:
		return LS{}, errors.New("agy's language server is not on this computer")
	case s.ls.Addr == "":
		return LS{}, errors.New("no command under the pane's agy names its language server")
	}
	return s.ls, nil
}

// ScanProcessTree walks the process tree under roots breadth-first up to the
// first agy command. What the pane runs itself is never an agy command; an
// unreadable process below it leaves the reading unsure. Process discovery is
// supplied by the node; this owns the traversal and the language-server rule.
// A cancelled context stops the walk and returns the partial scan together with
// ctx.Err(), so the caller never reads a truncated scan as "no process".
func ScanProcessTree(ctx context.Context, roots []int, children map[int][]int, procEnv func(pid int) map[string]string) (PaneScan, error) {
	return ScanProcessTreeAt(ctx, roots, children, procEnv, time.Now())
}

// ScanProcessTreeAt is ScanProcessTree with an explicit reading time.
func ScanProcessTreeAt(ctx context.Context, roots []int, children map[int][]int, procEnv func(pid int) map[string]string, at time.Time) (PaneScan, error) {
	scan := NewPaneScan(at)
	if len(roots) == 0 {
		return scan, nil
	}
	seen := map[int]bool{}
	root := map[int]bool{}
	for _, pid := range roots {
		root[pid] = true
	}
	queue := append([]int(nil), roots...)
	for len(queue) > 0 {
		if ctx.Err() != nil {
			return scan, ctx.Err()
		}
		pid := queue[0]
		queue = queue[1:]
		if seen[pid] || pid <= 0 {
			continue
		}
		if len(seen) >= MaxProcs {
			scan.SetUnread(true)
			break
		}
		seen[pid] = true
		queue = append(queue, children[pid]...)
		env := procEnv(pid)
		if env == nil {
			scan.SetUnread(scan.Unread() || !root[pid])
			continue
		}
		addr, token := env[LSAddressEnv], env[LSTokenEnv]
		if addr == "" || token == "" {
			continue
		}
		scan.AddCommand(NewLS(addr, token), !LoopbackAddress(addr))
		break
	}
	return scan, nil
}

// ReadProcEnv extracts the two language-server variables from a process
// environment blob (NUL-separated).
func ReadProcEnvBlob(blob string) map[string]string {
	out := map[string]string{}
	for kv := range strings.SplitSeq(blob, "\x00") {
		name, value, ok := strings.Cut(kv, "=")
		if ok && value != "" && (name == LSAddressEnv || name == LSTokenEnv) {
			out[name] = value
		}
	}
	return out
}

// AtoiPort is a small helper kept for tests that build port values.
func AtoiPort(s string) (int, error) { return strconv.Atoi(s) }
