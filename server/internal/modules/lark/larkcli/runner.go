// Package larkcli is the small, subprocess-only adapter for the official lark-cli.
// Credentials remain owned by lark-cli; this package only starts commands and decodes
// their JSON output (docs/plans/plan-lark-cli.md).
package larkcli

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/extensions/lark/formats"
	"github.com/nwverse/persona/server/extensions/lark/larkauth"
	cli "github.com/nwverse/persona/server/extensions/lark/larkcli"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/osproc"
)

const loginTimeout = 10 * time.Minute

var loginReadyTimeout = 10 * time.Second

// Runner executes lark-cli with a bounded context and decodes only JSON output.
// It never logs stdout or stderr. The latter is captured solely to classify a
// structured CLI error without retaining its message body in the returned error.
type Runner struct {
	cfg Config

	mu   sync.Mutex
	path string

	cache *cli.StatusCache[Chat, ChatMembers]
}

// New creates a runner. An empty Bin means lark-cli on PATH (or in the login
// shell's PATH, matching the L1 assistant wrapper).
func New(cfg Config) *Runner {
	return &Runner{cfg: cfg, cache: cli.NewStatusCache[Chat, ChatMembers](cfg.Now)}
}

// NewRunner is a compact constructor for callers that already have the three
// configuration values from lark.cli.
func NewRunner(bin, profile string, timeout time.Duration) *Runner {
	return New(Config{Bin: bin, Profile: profile, Timeout: timeout})
}

// Profile returns the configured lark-cli profile name. It contains no
// credentials and is used only to make user-facing commands point at the same
// profile as the runner.
func (r *Runner) Profile() string {
	if r == nil {
		return ""
	}
	return r.cfg.Profile
}

// Run executes a read-only user command and returns its JSON stdout. It is the
// generic escape hatch for adapter additions; typed methods below own the L2
// command shapes.
func (r *Runner) Run(ctx context.Context, args ...string) ([]byte, error) {
	return r.execute(ctx, args, outputJSON)
}

// RunJSON is an explicit alias for Run for callers that want to document the
// output contract at the call site.
func (r *Runner) RunJSON(ctx context.Context, args ...string) ([]byte, error) {
	return r.Run(ctx, args...)
}

// RunAs executes a read or write command with an explicit lark-cli identity.
// Reads in this adapter use user by default; Inbox replies deliberately use bot
// because the default Lark app cannot send as the user.
func (r *Runner) RunAs(ctx context.Context, identity string, args ...string) ([]byte, error) {
	return r.executeInput(ctx, args, outputJSON, identity, nil)
}

func (r *Runner) now() time.Time {
	if r != nil && r.cfg.Now != nil {
		return r.cfg.Now()
	}
	return time.Now()
}

// CheckVersion rejects versions older than the pinned minimum.
func (r *Runner) CheckVersion(ctx context.Context) error {
	got, err := r.Version(ctx)
	if err != nil {
		return err
	}
	if cli.CompareVersion(got, MinimumVersion) < 0 {
		return &Error{Kind: KindUnsupportedVersion, Version: got, Minimum: MinimumVersion}
	}
	return nil
}

var botOpenIDPattern = lazyre.New(`^ou_[A-Za-z0-9_-]+$`)

// BotOpenID resolves the bound bot's stable identity. Search mentions use its
// app ID, but thread-history and raw message reads can use this open ID instead.
func (r *Runner) BotOpenID(ctx context.Context) (string, error) {
	out, err := r.RunAs(ctx, "bot", "api", "GET", "/open-apis/bot/v3/info")
	if err != nil {
		return "", err
	}
	var info struct {
		OpenID string `json:"open_id"`
		Bot    *struct {
			OpenID string `json:"open_id"`
		} `json:"bot"`
	}
	err = cli.DecodeData(out, &info)
	// The CLI can flatten the bot object into data. A nested bot, when present, owns the identity.
	id := info.OpenID
	if info.Bot != nil {
		id = info.Bot.OpenID
	}
	if err != nil || !botOpenIDPattern.MatchString(id) {
		return "", cliError(KindOther, errors.New("invalid bot info JSON"))
	}
	return id, nil
}

// ThreadRoot reads the root which the thread-list shortcut omits. The raw
// message read supplies its ID; mget keeps the CLI's readable card projection.
func (r *Runner) ThreadRoot(ctx context.Context, message Message) (Message, error) {
	rootID := message.RootID
	if rootID == "" {
		out, err := r.Run(ctx, "api", "GET", "/open-apis/im/v1/messages/"+url.PathEscape(message.MessageID))
		if err != nil {
			return Message{}, err
		}
		var page struct {
			Items []struct {
				MessageID string `json:"message_id"`
				ChatID    string `json:"chat_id"`
				RootID    string `json:"root_id"`
			} `json:"items"`
		}
		if err := cli.DecodeData(out, &page); err != nil {
			return Message{}, cliError(KindOther, errors.New("invalid root message JSON"))
		}
		for _, item := range page.Items {
			if item.MessageID == message.MessageID && item.ChatID == message.ChatID {
				rootID = item.RootID
				break
			}
		}
	}
	if rootID == "" || rootID == message.MessageID {
		return Message{}, nil
	}
	out, err := r.Run(ctx, "im", "+messages-mget", "--message-ids", rootID, "--no-reactions")
	if err != nil {
		return Message{}, err
	}
	var page MessagePage
	if err := cli.DecodeData(out, &page); err != nil {
		return Message{}, cliError(KindOther, errors.New("invalid root message JSON"))
	}
	for _, root := range page.Messages {
		if root.MessageID == rootID && root.ChatID == message.ChatID &&
			(root.ThreadID == "" || root.ThreadID == message.ThreadID) && !root.Deleted {
			return root, nil
		}
	}
	return Message{}, nil
}

// ConfigShow reads the selected profile's app binding. It never returns the
// app secret or any other credential material.
func (r *Runner) ConfigShow(ctx context.Context) (ConfigInfo, error) {
	out, err := r.execute(ctx, []string{"config", "show"}, outputRaw)
	if err != nil {
		return ConfigInfo{}, err
	}
	return parseConfigInfo(out), nil
}

// InitProfile creates or updates a named profile. The secret is written only
// to stdin; it is never put in argv, an error, or a log.
func (r *Runner) InitProfile(ctx context.Context, name, appID, secret, domain string) error {
	if strings.TrimSpace(name) == "" || strings.TrimSpace(appID) == "" || secret == "" {
		return errors.New("lark-cli profile initialization needs a name, app id and secret")
	}
	args := []string{"config", "init", "--name", name, "--app-id", appID, "--app-secret-stdin", "--brand", larkauth.CLIBrand(domain)}
	_, err := r.executeInput(ctx, args, outputRaw, "", []byte(secret))
	r.invalidateAuth()
	return err
}

// RemoveProfile removes the named profile (lark-cli profile remove), with the app secret and logins lark-cli keeps
// for it. lark-cli refuses to remove its only profile.
func (r *Runner) RemoveProfile(ctx context.Context, name string) error {
	if strings.TrimSpace(name) == "" {
		return errors.New("lark-cli profile removal needs a name")
	}
	_, err := r.executeNoProfile(ctx, []string{"profile", "remove", name}, outputRaw)
	r.invalidateAuth()
	return err
}

// AuthLogout signs the selected profile out. lark-cli owns the credential
// store; this method only asks it to remove the login.
func (r *Runner) AuthLogout(ctx context.Context) error {
	_, err := r.execute(ctx, []string{"auth", "logout"}, outputRaw)
	r.invalidateAuth()
	return err
}

// LoginInfo is the device-flow link printed by lark-cli auth login.
type LoginInfo struct {
	URL      string
	UserCode string
}

// LoginProcess is a blocking lark-cli auth login process. lark-cli itself
// performs the device-flow polling; Persona only exposes its link and watches
// the process until it exits.
type LoginProcess struct {
	mu     sync.Mutex
	info   LoginInfo
	err    error
	ready  chan struct{}
	done   chan struct{}
	cancel context.CancelFunc
	once   sync.Once
}

// StartLogin starts the connector's least-privilege `auth login --scope`
// request without --no-wait. The command
// has its own ten-minute lifetime so the HTTP request that began the login may
// finish while the process continues in the background.
func (r *Runner) StartLogin(ctx context.Context) (*LoginProcess, error) {
	profile, err := r.resolveProfile(ctx)
	if err != nil {
		return nil, err
	}
	bin, err := r.binary(ctx)
	if err != nil {
		return nil, err
	}
	r.invalidateAuth()
	loginCtx, cancel := context.WithTimeout(context.Background(), loginTimeout)
	p := &LoginProcess{ready: make(chan struct{}), done: make(chan struct{}), cancel: cancel}
	argv := profileArgs(profile, []string{"auth", "login", "--scope", strings.Join(ReadAsMeScopes, " ")})
	wait, err := command(bin, argv, nil).StartLogin(loginCtx, p.line)
	if err != nil {
		cancel()
		return nil, cliError(KindOther, err)
	}
	go func() {
		err := wait()
		p.mu.Lock()
		if loginCtx.Err() == context.DeadlineExceeded {
			p.err = &Error{Kind: KindTimeout}
		} else if err != nil && loginCtx.Err() == nil {
			p.err = cliError(KindOther, err)
		}
		p.mu.Unlock()
		cancel()
		r.invalidateAuth()
		close(p.done)
	}()
	// The URL is normally printed immediately. A short independent wait keeps
	// a malformed or very old CLI from making the request hang forever.
	timer := time.NewTimer(loginReadyTimeout)
	defer timer.Stop()
	select {
	case <-p.ready:
		return p, nil
	case <-p.done:
		select {
		case <-p.ready:
			return p, nil
		default:
			return p, p.startError()
		}
	case <-ctx.Done():
		p.Cancel()
		<-p.done
		return nil, cliError(KindTimeout, ctx.Err())
	case <-timer.C:
		p.Cancel()
		<-p.done
		return nil, &Error{Kind: KindTimeout}
	}
}

// Profiles reads the named lark-cli profiles without returning secrets. The
// profile list command emits JSON by default, so no output-format flag is
// needed (and older CLI releases reject one).
func (r *Runner) Profiles(ctx context.Context) ([]Profile, error) {
	out, err := r.executeNoProfile(ctx, []string{"profile", "list"}, outputRaw)
	if err != nil {
		return nil, err
	}
	var raw []profileWire
	if err := json.Unmarshal(out, &raw); err != nil {
		var envelope struct {
			Profiles []profileWire `json:"profiles"`
		}
		if err := json.Unmarshal(out, &envelope); err != nil {
			return nil, cliError(KindOther, errors.New("invalid profile list JSON"))
		}
		raw = envelope.Profiles
	}
	profiles := make([]Profile, 0, len(raw))
	for _, p := range raw {
		name := strings.TrimSpace(cmp.Or(p.Name, p.NameSnake))
		if name == "" {
			continue
		}
		profiles = append(profiles, Profile{
			Name:        name,
			AppID:       strings.TrimSpace(cmp.Or(p.AppID, p.AppIDSnake)),
			Brand:       strings.TrimSpace(p.Brand),
			User:        strings.TrimSpace(cmp.Or(p.User, p.UserSnake)),
			TokenStatus: strings.TrimSpace(cmp.Or(p.TokenStatus, p.TokenStatusSnake)),
			Active:      p.Active,
		})
	}
	return profiles, nil
}

type profileWire struct {
	Name             string `json:"name"`
	NameSnake        string `json:"profile_name"`
	AppID            string `json:"appId"`
	AppIDSnake       string `json:"app_id"`
	Brand            string `json:"brand"`
	User             string `json:"user"`
	UserSnake        string `json:"user_name"`
	TokenStatus      string `json:"tokenStatus"`
	TokenStatusSnake string `json:"token_status"`
	Active           bool   `json:"active"`
}

func (r *Runner) resolveProfile(ctx context.Context) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", cliError(KindTimeout, err)
	}
	if r.cfg.ResolveProfile != nil {
		return r.cfg.ResolveProfile(ctx)
	}
	return r.cfg.Profile, nil
}

func profileArgs(profile string, args []string) []string {
	argv := make([]string, 0, len(args)+2)
	if profile != "" {
		argv = append(argv, "--profile", profile)
	}
	return append(argv, args...)
}

func (p *LoginProcess) line(line string) {
	if info, ok := parseLoginInfo(line); ok {
		p.mu.Lock()
		if p.info.URL == "" {
			p.info = info
			p.once.Do(func() { close(p.ready) })
		}
		p.mu.Unlock()
	}
}

func (p *LoginProcess) startError() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.err != nil {
		return p.err
	}
	return errors.New("lark-cli did not provide a device verification link")
}

// Info returns the URL and user code after StartLogin has observed them.
func (p *LoginProcess) Info() LoginInfo {
	if p == nil {
		return LoginInfo{}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.info
}

// Poll reports whether the process exited. It never returns command output.
func (p *LoginProcess) Poll() (bool, error) {
	if p == nil {
		return true, errors.New("no lark-cli login process")
	}
	select {
	case <-p.done:
		p.mu.Lock()
		err := p.err
		p.mu.Unlock()
		return true, err
	default:
		return false, nil
	}
}

// Cancel stops the process and is safe to call more than once.
func (p *LoginProcess) Cancel() {
	if p != nil && p.cancel != nil {
		p.cancel()
	}
}

// ListChats calls the recent chat shortcut. It includes both group and direct
// chats and asks the CLI for newest activity first.
func (r *Runner) ListChats(ctx context.Context, limit int) (ChatList, error) {
	if limit <= 0 {
		limit = 30
	}
	if limit > 100 {
		limit = 100
	}
	out, err := r.execute(ctx, []string{"im", "+chat-list", "--types", "p2p,group", "--sort", "active_time", "--page-size", fmt.Sprint(limit)}, outputJSON)
	if err != nil {
		return ChatList{}, err
	}
	var page ChatList
	if err := cli.DecodeData(out, &page); err != nil {
		return ChatList{}, cliError(KindOther, errors.New("invalid chat list JSON"))
	}
	return page, nil
}

// ListChatsAtMe finds chats with a message mentioning the user and normalizes
// the message results to the same chat list shape as ListChats.
func (r *Runner) ListChatsAtMe(ctx context.Context, limit int) (ChatList, error) {
	if limit <= 0 {
		limit = 30
	}
	if limit > 100 {
		limit = 100
	}
	page, err := r.SearchMessages(ctx, "", SearchOptions{AtMe: true, Limit: limit})
	if err != nil {
		return ChatList{}, err
	}
	return ChatListFromMessages(page.Messages, limit), nil
}

// ChatListFromMessages keeps one row per conversation while preserving the
// first result's activity order.
func ChatListFromMessages(messages []Message, limit int) ChatList {
	seen := map[string]bool{}
	out := ChatList{}
	for _, message := range messages {
		if message.ChatID == "" || seen[message.ChatID] {
			continue
		}
		seen[message.ChatID] = true
		out.Chats = append(out.Chats, Chat{ChatID: message.ChatID, Name: message.ChatName, ChatType: message.ChatType, ChatMode: message.ChatMode, IsGroup: message.IsGroup})
		if len(out.Chats) == limit {
			break
		}
	}
	out.Total = len(out.Chats)
	return out
}

// ListMessages reads one chat or thread. The CLI's newest-first response is
// reversed so the connector's historical tool contract remains oldest first.
func (r *Runner) ListMessages(ctx context.Context, chatID, thread, before string, limit int) (MessagePage, error) {
	if limit <= 0 {
		limit = 40
	}
	if limit > 50 {
		limit = 50
	}
	args := []string{"im"}
	if thread != "" {
		args = append(args, "+threads-messages-list", "--thread", thread)
	} else {
		if chatID == "" {
			return MessagePage{}, errors.New("chat_id is required")
		}
		args = append(args, "+chat-messages-list", "--chat-id", chatID)
	}
	args = append(args, "--order", "desc", "--page-size", fmt.Sprint(limit), "--no-reactions")
	if before != "" {
		args = append(args, "--page-token", before)
	}
	out, err := r.execute(ctx, args, outputJSON)
	if err != nil {
		return MessagePage{}, err
	}
	var page MessagePage
	if err := cli.DecodeData(out, &page); err != nil {
		return MessagePage{}, cliError(KindOther, errors.New("invalid message list JSON"))
	}
	for i, j := 0, len(page.Messages)-1; i < j; i, j = i+1, j-1 {
		page.Messages[i], page.Messages[j] = page.Messages[j], page.Messages[i]
	}
	return page, nil
}

// GetChat reads one chat's own record (`im chats get`): its mode (group,
// topic, p2p) and name. The message lists carry neither (lark-cli 1.0.98 to
// 1.0.100); only a search result does, for the chats it found.
func (r *Runner) GetChat(ctx context.Context, chatID string) (Chat, error) {
	if chatID == "" {
		return Chat{}, errors.New("chat_id is required")
	}
	out, err := r.execute(ctx, []string{"im", "chats", "get", "--chat-id", chatID}, outputJSON)
	if err != nil {
		return Chat{}, err
	}
	var chat Chat
	if err := cli.DecodeData(out, &chat); err != nil {
		return Chat{}, cliError(KindOther, errors.New("invalid chat JSON"))
	}
	chat.ChatID = chatID
	return chat, nil
}

// GetChatAs reads one chat's metadata (`im chats get`) under an explicit
// identity ("bot" or "user") with a short bounded cache for definitive outcomes
// (success and KindBotNotInChat) so repeated outbound prepares do not hammer
// lark-cli.
func (r *Runner) GetChatAs(ctx context.Context, identity, chatID string) (Chat, error) {
	if r == nil {
		return Chat{}, &Error{Kind: KindNotInstalled}
	}
	if identity != "bot" && identity != "user" {
		return Chat{}, ErrInvalidIdentity
	}
	if !ValidChatID(chatID) {
		return Chat{}, ErrInvalidChatID
	}
	profile, err := r.resolveProfile(ctx)
	if err != nil {
		return Chat{}, err
	}
	key := cli.NewChatKey(profile, identity, chatID)
	return cli.ReadChat(ctx, r.cache, key, func() (Chat, error) {
		out, err := r.executeProfile(ctx, profile, []string{"im", "chats", "get", "--chat-id=" + chatID}, outputJSON, identity, nil)
		if err != nil {
			return Chat{}, err
		}
		switch cli.CheckEnvelope(out) {
		case cli.EnvelopeInvalid:
			return Chat{}, cliError(KindOther, errors.New("invalid chat JSON"))
		case cli.EnvelopeFailed:
			classified := classifyFailure(cli.Captured(out, nil))
			if classified == nil {
				classified = cliError(KindOther, errors.New("chat query failed"))
			}
			if identity == "user" && signedOut(KindOf(classified)) {
				r.invalidateAuth()
			}
			return Chat{}, classified
		}
		var chat Chat
		if err := cli.DecodeData(out, &chat); err != nil {
			return Chat{}, cliError(KindOther, errors.New("invalid chat JSON"))
		}
		if identity == "bot" {
			switch cli.ClassifyBotChatJSON(out) {
			case cli.BotChatNotInChat:
				return Chat{}, &Error{Kind: KindBotNotInChat}
			case cli.BotChatEmpty:
				return Chat{}, cliError(KindOther, errors.New("incomplete chat JSON"))
			case cli.BotChatInvalid:
				return Chat{}, cliError(KindOther, errors.New("invalid chat JSON"))
			}
		}
		chat.ChatID = chatID
		return chat, nil
	}, func(err error) bool { return identity == "bot" && KindOf(err) == KindBotNotInChat })
}

// GetChatInviteMetaAsUser reads live group metadata for an exact `oc_...` chat
// via `im chats get --chat-id=<id> --user-id-type=open_id --as user` so callers
// can evaluate fail-closed bot-invite eligibility without stale cache.
func (r *Runner) GetChatInviteMetaAsUser(ctx context.Context, chatID string) (cli.ChatInviteMeta, error) {
	if r == nil {
		return cli.ChatInviteMeta{}, &Error{Kind: KindNotInstalled}
	}
	if !strings.HasPrefix(chatID, "oc_") || len(chatID) < 4 || !ValidChatID(chatID) {
		return cli.ChatInviteMeta{}, ErrInvalidChatID
	}
	profile, err := r.resolveProfile(ctx)
	if err != nil {
		return cli.ChatInviteMeta{}, err
	}
	args := []string{"im", "chats", "get", "--chat-id=" + chatID, "--user-id-type=open_id"}
	out, err := r.executeProfile(ctx, profile, args, outputJSON, "user", nil)
	if err != nil {
		return cli.ChatInviteMeta{}, err
	}
	switch cli.CheckEnvelope(out) {
	case cli.EnvelopeInvalid:
		return cli.ChatInviteMeta{}, cliError(KindOther, errors.New("invalid chat JSON"))
	case cli.EnvelopeFailed:
		classified := classifyFailure(cli.Captured(out, nil))
		if classified == nil {
			classified = cliError(KindOther, errors.New("chat query failed"))
		}
		if signedOut(KindOf(classified)) {
			r.invalidateAuth()
		}
		return cli.ChatInviteMeta{}, classified
	}
	meta, err := cli.DecodeChatInviteMeta(out)
	if err != nil {
		return cli.ChatInviteMeta{}, cliError(KindOther, err)
	}
	return meta, nil
}

// AddChatBotAsUser adds the bound bot appID to an exact `oc_...` group/topic
// chat through official `lark-cli im chat.members create --as user`. Callers
// must only invoke this after explicit user approval of a bot_invite option.
func (r *Runner) AddChatBotAsUser(ctx context.Context, chatID, appID string) error {
	if r == nil {
		return &Error{Kind: KindNotInstalled}
	}
	if !strings.HasPrefix(chatID, "oc_") || len(chatID) < 4 || !ValidChatID(chatID) {
		return ErrInvalidChatID
	}
	appID = strings.TrimSpace(appID)
	if !cli.ValidAppID(appID) {
		return ErrInvalidAppID
	}
	payload, err := cli.BuildBotInvitePayload(appID)
	if err != nil {
		return ErrInvalidAppID
	}
	profile, err := r.resolveProfile(ctx)
	if err != nil {
		return err
	}
	args := []string{
		"im", "chat.members", "create",
		"--chat-id=" + chatID,
		"--member-id-type=app_id",
		"--succeed-type=2",
		"--data", string(payload),
	}
	out, err := r.executeProfile(ctx, profile, args, outputJSON, "user", nil)
	if err != nil {
		return err
	}
	switch cli.ParseBotInviteResponse(out) {
	case cli.BotInviteOK:
		return nil
	case cli.BotInviteEnvelopeError:
		classified := classifyFailure(cli.Captured(out, nil))
		if classified == nil {
			classified = cliError(KindOther, ErrBotInviteRejected)
		}
		if signedOut(KindOf(classified)) {
			r.invalidateAuth()
		}
		return classified
	case cli.BotInvitePendingApproval:
		return ErrBotInvitePendingApproval
	default:
		return ErrBotInviteRejected
	}
}

// ChatBotOpenIDsAs reads the bot open_ids currently in an exact `oc_...` chat
// via read-only `im chat.members bots --chat-id=<id> --as <identity>`.
// It returns an error when the response omits items, reports has_more, or
// contains an unparseable bot_id so callers never falsely conclude a bot is
// absent from an incomplete payload.
func (r *Runner) ChatBotOpenIDsAs(ctx context.Context, identity, chatID string) ([]string, error) {
	if r == nil {
		return nil, &Error{Kind: KindNotInstalled}
	}
	if identity != "bot" && identity != "user" {
		return nil, ErrInvalidIdentity
	}
	if !strings.HasPrefix(chatID, "oc_") || len(chatID) < 4 || !ValidChatID(chatID) {
		return nil, ErrInvalidChatID
	}
	profile, err := r.resolveProfile(ctx)
	if err != nil {
		return nil, err
	}
	out, err := r.executeProfile(ctx, profile, []string{"im", "chat.members", "bots", "--chat-id=" + chatID}, outputJSON, identity, nil)
	if err != nil {
		return nil, err
	}
	switch cli.CheckEnvelope(out) {
	case cli.EnvelopeInvalid:
		return nil, cliError(KindOther, errors.New("invalid chat bots JSON"))
	case cli.EnvelopeFailed:
		classified := classifyFailure(cli.Captured(out, nil))
		if classified == nil {
			classified = cliError(KindOther, errors.New("chat bots query failed"))
		}
		if identity == "user" && signedOut(KindOf(classified)) {
			r.invalidateAuth()
		}
		return nil, classified
	}
	bots, err := cli.ParseChatBotOpenIDs(out)
	if err != nil {
		return nil, cliError(KindOther, err)
	}
	return bots, nil
}

const (
	chatMembersPageLimit = 10
	chatMembersTimeout   = 8 * time.Second
)

// ValidOpenID reports whether id is a strict Lark Open Platform open_id
// ("ou_" followed by 1..125 ASCII letters, digits, underscores, or hyphens,
// with no leading or trailing whitespace).
func ValidOpenID(id string) bool {
	return formats.ValidOpenID(id)
}

// ListChatMembersAs reads the member roster (`users[]` and `bots[]`) of an
// exact `oc_...` chat under the explicit identity ("bot" or "user") using
// read-only `im +chat-members-list --member-id-type open_id --page-all`.
// Results are cached briefly per (profile, identity, chatID); identities never
// share cache entries and errors are never cached.
func (r *Runner) ListChatMembersAs(ctx context.Context, identity, chatID string) (ChatMembers, error) {
	if r == nil {
		return ChatMembers{}, &Error{Kind: KindNotInstalled}
	}
	if identity != "bot" && identity != "user" {
		return ChatMembers{}, ErrInvalidIdentity
	}
	if !strings.HasPrefix(chatID, "oc_") || len(chatID) < 4 || !ValidChatID(chatID) {
		return ChatMembers{}, ErrInvalidChatID
	}
	profile, err := r.resolveProfile(ctx)
	if err != nil {
		return ChatMembers{}, err
	}
	key := cli.NewChatKey(profile, identity, chatID)
	members, err := cli.ReadMembers(ctx, r.cache, key, func(loadCtx context.Context) (ChatMembers, error) {
		lookupCtx, cancel := context.WithTimeout(loadCtx, chatMembersTimeout)
		defer cancel()
		args := []string{
			"im", "+chat-members-list",
			"--chat-id", chatID,
			"--member-id-type", "open_id",
			"--page-all",
			"--page-limit", strconv.Itoa(chatMembersPageLimit),
			"--page-delay", "0",
		}
		out, execErr := r.executeProfile(lookupCtx, profile, args, outputJSON, identity, nil)
		if execErr != nil {
			return ChatMembers{}, execErr
		}
		members, parseErr := parseChatMembersOutput(out, chatID)
		if parseErr != nil {
			if identity == "user" && signedOut(KindOf(parseErr)) {
				r.invalidateAuth()
			}
			return ChatMembers{}, parseErr
		}
		return members, nil
	})
	if err != nil {
		return ChatMembers{}, cacheError(err)
	}
	// The cache owns the slices. Each reader gets an independent copy.
	members.Users = slices.Clone(members.Users)
	members.Bots = slices.Clone(members.Bots)
	members.Truncations = slices.Clone(members.Truncations)
	return members, nil
}

func parseChatMembersOutput(out []byte, chatID string) (ChatMembers, error) {
	trimmed := bytes.TrimSpace(out)
	switch cli.CheckEnvelope(trimmed) {
	case cli.EnvelopeInvalid:
		return ChatMembers{}, cliError(KindOther, errors.New("invalid chat members JSON"))
	case cli.EnvelopeFailed:
		classified := classifyFailure(cli.Captured(trimmed, nil))
		if classified == nil {
			classified = cliError(KindOther, errors.New("chat members query failed"))
		}
		return ChatMembers{}, classified
	}
	type rawChatMember struct {
		MemberID  string `json:"member_id"`
		OpenID    string `json:"open_id"`
		Name      string `json:"name"`
		AppID     string `json:"app_id"`
		TenantKey string `json:"tenant_key"`
	}
	var raw struct {
		ChatID      string                 `json:"chat_id"`
		Users       *[]rawChatMember       `json:"users"`
		Bots        *[]rawChatMember       `json:"bots"`
		UserTotal   int                    `json:"user_total"`
		BotTotal    int                    `json:"bot_total"`
		Truncations []ChatMemberTruncation `json:"truncations"`
		HasMore     bool                   `json:"has_more"`
	}
	if err := cli.DecodeData(trimmed, &raw); err != nil {
		return ChatMembers{}, cliError(KindOther, errors.New("invalid chat members JSON"))
	}
	if raw.Users == nil && raw.Bots == nil {
		return ChatMembers{}, cliError(KindOther, errors.New("invalid chat members JSON"))
	}
	if raw.ChatID != "" && raw.ChatID != chatID {
		return ChatMembers{}, cliError(KindOther, errors.New("chat members chat_id mismatch"))
	}
	extractOpenID := func(m rawChatMember) string {
		if ValidOpenID(m.MemberID) {
			return m.MemberID
		}
		if ValidOpenID(m.OpenID) {
			return m.OpenID
		}
		return ""
	}
	var users []ChatMember
	if raw.Users != nil {
		users = make([]ChatMember, 0, len(*raw.Users))
		for _, m := range *raw.Users {
			users = append(users, ChatMember{
				OpenID:    MemberOpenID(extractOpenID(m)),
				Name:      strings.TrimSpace(m.Name),
				TenantKey: strings.TrimSpace(m.TenantKey),
				IsBot:     false,
			})
		}
	}
	var bots []ChatMember
	if raw.Bots != nil {
		bots = make([]ChatMember, 0, len(*raw.Bots))
		for _, m := range *raw.Bots {
			bots = append(bots, ChatMember{
				OpenID: MemberOpenID(extractOpenID(m)),
				Name:   strings.TrimSpace(m.Name),
				AppID:  BotAppID(strings.TrimSpace(m.AppID)),
				IsBot:  true,
			})
		}
	}
	incomplete := raw.HasMore || len(raw.Truncations) > 0 ||
		raw.UserTotal < 0 || raw.BotTotal < 0 ||
		(raw.UserTotal > 0 && len(users) < raw.UserTotal) ||
		(raw.BotTotal > 0 && len(bots) < raw.BotTotal)
	return ChatMembers{
		ChatID:      MemberChatID(chatID),
		Users:       users,
		Bots:        bots,
		UserTotal:   raw.UserTotal,
		BotTotal:    raw.BotTotal,
		Truncations: slices.Clone(raw.Truncations),
		HasMore:     raw.HasMore,
		Incomplete:  incomplete,
	}, nil
}

// MessageChatIDAs looks up the chat_id that owns messageID via read-only
// `im +messages-mget` under the explicit identity ("bot" or "user").
// Returns ("", false, nil) when the command returned a valid response without
// messageID or explicitly reported the message as not found.
// Returns an error wrapping ErrMessageReadScopeMissing ONLY when Feishu/lark-cli
// explicitly reports a missing OAuth scope (never on generic forbidden or
// not_found errors).
func (r *Runner) MessageChatIDAs(ctx context.Context, identity, messageID string) (string, bool, error) {
	msg, found, err := r.MessageAs(ctx, identity, messageID)
	if err != nil || !found {
		return "", false, err
	}
	return msg.ChatID, true, nil
}

// MessageAs looks up one message by ID via read-only `im +messages-mget` under
// the explicit identity ("bot" or "user"). Returns (Message{}, false, nil) when
// the command returned a valid response without messageID or explicitly reported
// the message as not found.
// Returns an error wrapping ErrMessageReadScopeMissing ONLY when Feishu/lark-cli
// explicitly reports a missing OAuth scope (never on generic forbidden or
// not_found errors).
func (r *Runner) MessageAs(ctx context.Context, identity, messageID string) (Message, bool, error) {
	if r == nil {
		return Message{}, false, &Error{Kind: KindNotInstalled}
	}
	if identity != "bot" && identity != "user" {
		return Message{}, false, ErrInvalidIdentity
	}
	if !ValidMessageID(messageID) {
		return Message{}, false, ErrInvalidMessageID
	}
	res, err := r.runCommand(ctx, []string{"im", "+messages-mget", "--message-ids", messageID, "--no-reactions"}, identity)
	if err != nil {
		if !res.Started() {
			var cliErr *Error
			if errors.As(err, &cliErr) && cliErr.Kind != KindOther {
				return Message{}, false, err
			}
			return Message{}, false, cliError(KindOther, errors.New("could not start lark-cli"))
		}
		if KindOf(err) == KindTimeout {
			return Message{}, false, err
		}
		notFound, cerr := classifyMessageLookupFailure(res)
		if notFound {
			return Message{}, false, nil
		}
		if cerr != nil {
			if identity == "user" && signedOut(KindOf(cerr)) {
				r.invalidateAuth()
			}
			return Message{}, false, cerr
		}
		return Message{}, false, cliError(KindOther, errors.New("message query failed"))
	}
	if res.Truncated() {
		return Message{}, false, cliError(KindOther, errors.New("message query output truncated"))
	}
	out := bytes.TrimSpace(res.Stdout())
	switch cli.CheckEnvelope(out) {
	case cli.EnvelopeInvalid:
		return Message{}, false, cliError(KindOther, errors.New("invalid message JSON"))
	case cli.EnvelopeFailed:
		notFound, cerr := classifyMessageLookupFailure(cli.Captured(out, nil))
		if notFound {
			return Message{}, false, nil
		}
		if cerr != nil {
			if identity == "user" && signedOut(KindOf(cerr)) {
				r.invalidateAuth()
			}
			return Message{}, false, cerr
		}
		return Message{}, false, cliError(KindOther, errors.New("message query failed"))
	}
	var page MessagePage
	if err := cli.DecodeData(out, &page); err == nil {
		for _, m := range page.Messages {
			if m.MessageID == messageID {
				cid := strings.TrimSpace(m.ChatID)
				if ValidChatID(cid) {
					m.ChatID = cid
					return m, true, nil
				}
			}
		}
	}
	var raw struct {
		Items []Message `json:"items"`
	}
	if err := cli.DecodeData(out, &raw); err == nil {
		for _, item := range raw.Items {
			if item.MessageID == messageID {
				cid := strings.TrimSpace(item.ChatID)
				if ValidChatID(cid) {
					item.ChatID = cid
					return item, true, nil
				}
			}
		}
	}
	return Message{}, false, nil
}

// ListDirectChats lists the user's direct (p2p) chats, most recently active
// first. It needs the user identity, like every Inbox read.
func (r *Runner) ListDirectChats(ctx context.Context, limit int) (ChatList, error) {
	if limit <= 0 {
		limit = 20
	}
	if limit > 100 {
		limit = 100
	}
	out, err := r.execute(ctx, []string{"im", "+chat-list", "--types", "p2p", "--sort", "active_time", "--page-size", fmt.Sprint(limit)}, outputJSON)
	if err != nil {
		return ChatList{}, err
	}
	var page ChatList
	if err := cli.DecodeData(out, &page); err != nil {
		return ChatList{}, cliError(KindOther, errors.New("invalid chat list JSON"))
	}
	return page, nil
}

// ListMessagesSince reads one chat's messages created at or after start
// (RFC 3339), newest page only, returned oldest first. Unlike message search it
// reads the chat history itself, which has no indexing delay.
func (r *Runner) ListMessagesSince(ctx context.Context, chatID, start string, limit int) (MessagePage, error) {
	if chatID == "" {
		return MessagePage{}, errors.New("chat_id is required")
	}
	if limit <= 0 {
		limit = 50
	}
	if limit > 50 {
		limit = 50
	}
	args := []string{"im", "+chat-messages-list", "--chat-id", chatID}
	if start != "" {
		args = append(args, "--start", start)
	}
	args = append(args, "--order", "desc", "--page-size", fmt.Sprint(limit), "--no-reactions")
	out, err := r.execute(ctx, args, outputJSON)
	if err != nil {
		return MessagePage{}, err
	}
	var page MessagePage
	if err := cli.DecodeData(out, &page); err != nil {
		return MessagePage{}, cliError(KindOther, errors.New("invalid message list JSON"))
	}
	for i, j := 0, len(page.Messages)-1; i < j; i, j = i+1, j-1 {
		page.Messages[i], page.Messages[j] = page.Messages[j], page.Messages[i]
	}
	return page, nil
}

// SearchMessages searches the user's messages. It deliberately disables
// reaction enrichment: reactions are an optional second permission and are not
// needed by the read-tool contract.
func (r *Runner) SearchMessages(ctx context.Context, query string, opts SearchOptions) (MessagePage, error) {
	args := []string{"im", "+messages-search"}
	if query != "" {
		args = append(args, "--query", query)
	}
	for _, pair := range [][2]string{{"--chat-id", opts.ChatID}, {"--sender", opts.Sender}, {"--chat-type", opts.ChatType}, {"--start", opts.Start}, {"--end", opts.End}} {
		if pair[1] != "" {
			args = append(args, pair[0], pair[1])
		}
	}
	if opts.AtMe {
		args = append(args, "--is-at-me")
	}
	args = append(args, "--page-size", fmt.Sprint(opts.NormalizedLimit()), "--no-reactions")
	if opts.PageToken != "" {
		args = append(args, "--page-token", opts.PageToken)
	}
	out, err := r.execute(ctx, args, outputJSON)
	if err != nil {
		return MessagePage{}, err
	}
	var page MessagePage
	if err := cli.DecodeData(out, &page); err != nil {
		return MessagePage{}, cliError(KindOther, errors.New("invalid message search JSON"))
	}
	return page, nil
}

// InspectDocument resolves a document or wiki link to the title and the
// underlying Drive metadata. It is deliberately read-only and always runs as
// the lark-cli user identity.
// OwnedDocument is one document the signed-in user owns, from `drive +search --mine`.
type OwnedDocument struct {
	URL     string
	Token   string
	Type    string
	Title   string
	Owner   string
	Updated time.Time
	Opened  time.Time
}

// OwnedDocuments lists documents the user owns, most recently edited first, one page of at most 20 (`drive +search
// --mine --sort edit_time`). next is the token for the following page, empty at the end.
func (r *Runner) OwnedDocuments(ctx context.Context, pageToken string) (docs []OwnedDocument, next string, err error) {
	// Only types whose comments lark-cli can list: folders and mind notes would only fail every read.
	args := []string{"drive", "+search", "--mine", "--sort", "edit_time", "--page-size", "20", "--doc-types", commentableDocTypes}
	if pageToken != "" {
		args = append(args, "--page-token", pageToken)
	}
	out, err := r.execute(ctx, args, outputJSON)
	if err != nil {
		return nil, "", err
	}
	var raw struct {
		HasMore   bool   `json:"has_more"`
		PageToken string `json:"page_token"`
		Results   []struct {
			Title string `json:"title_highlighted"`
			Meta  struct {
				URL      string `json:"url"`
				Token    string `json:"token"`
				DocTypes string `json:"doc_types"`
				Owner    string `json:"owner_id"`
				Updated  int64  `json:"update_time"`
				Opened   int64  `json:"last_open_time"`
			} `json:"result_meta"`
		} `json:"results"`
	}
	if err := cli.DecodeData(out, &raw); err != nil {
		return nil, "", cliError(KindOther, errors.New("invalid document search JSON"))
	}
	for _, res := range raw.Results {
		if res.Meta.URL == "" {
			continue
		}
		d := OwnedDocument{URL: res.Meta.URL, Token: res.Meta.Token, Type: strings.ToLower(res.Meta.DocTypes), Title: stripHighlight(res.Title), Owner: res.Meta.Owner}
		if res.Meta.Updated > 0 {
			d.Updated = time.Unix(res.Meta.Updated, 0).UTC()
		}
		if res.Meta.Opened > 0 {
			d.Opened = time.Unix(res.Meta.Opened, 0).UTC()
		}
		docs = append(docs, d)
	}
	if raw.HasMore {
		next = raw.PageToken
	}
	return docs, next, nil
}

// commentableDocTypes are the drive search types `drive +list-comments` accepts (lark-cli 1.0.99).
const commentableDocTypes = "doc,docx,sheet,bitable,file,slides,wiki"

// stripHighlight drops the search's <em> marks from a title.
func stripHighlight(s string) string {
	return strings.TrimSpace(strings.NewReplacer("<em>", "", "</em>", "", "<b>", "", "</b>", "").Replace(s))
}

// DocumentOwner returns the open_id of a document's owner (`drive metas batch_query`). token and docType are the
// underlying document's, as InspectDocument returns them (a wiki link is unwrapped there).
func (r *Runner) DocumentOwner(ctx context.Context, token, docType string) (string, error) {
	if strings.TrimSpace(token) == "" || strings.TrimSpace(docType) == "" {
		return "", errors.New("document token and type are required")
	}
	body, err := json.Marshal(map[string]any{"request_docs": []map[string]string{{"doc_token": token, "doc_type": docType}}})
	if err != nil {
		return "", err
	}
	out, err := r.execute(ctx, []string{"drive", "metas", "batch_query", "--user-id-type", "open_id", "--data", string(body)}, outputJSON)
	if err != nil {
		return "", err
	}
	var raw struct {
		Metas []struct {
			Token string `json:"doc_token"`
			Owner string `json:"owner_id"`
		} `json:"metas"`
		Failed []struct {
			Code int `json:"code"`
		} `json:"failed_list"`
	}
	if err := cli.DecodeData(out, &raw); err != nil {
		return "", cliError(KindOther, errors.New("invalid document metadata JSON"))
	}
	for _, meta := range raw.Metas {
		if meta.Owner != "" {
			return meta.Owner, nil
		}
	}
	if len(raw.Failed) > 0 {
		return "", &Error{Kind: KindMissingPermission}
	}
	return "", nil
}

func (r *Runner) InspectDocument(ctx context.Context, link string) (Document, error) {
	if strings.TrimSpace(link) == "" {
		return Document{}, errors.New("document URL is required")
	}
	out, err := r.execute(ctx, []string{"drive", "+inspect", "--url", link}, outputJSON)
	if err != nil {
		return Document{}, err
	}
	var raw struct {
		Document
		Canonical string `json:"canonical_url"`
		FileToken string `json:"file_token"`
		FileType  string `json:"file_type"`
		ObjToken  string `json:"obj_token"`
		ObjType   string `json:"obj_type"`
		Metas     []struct {
			URL   string `json:"url"`
			Token string `json:"doc_token"`
			Type  string `json:"doc_type"`
			Title string `json:"title"`
		} `json:"metas"`
		Failed []struct {
			Code int `json:"code"`
		} `json:"failed_list"`
	}
	if err := cli.DecodeData(out, &raw); err != nil {
		return Document{}, cliError(KindOther, errors.New("invalid document metadata JSON"))
	}
	if len(raw.Failed) > 0 && len(raw.Metas) == 0 {
		return Document{}, &Error{Kind: KindMissingPermission}
	}
	d := raw.Document
	if d.URL == "" {
		d.URL = link
	}
	if d.CanonicalURL == "" {
		d.CanonicalURL = raw.Canonical
	}
	if d.Token == "" {
		d.Token = raw.FileToken
	}
	if d.Token == "" {
		d.Token = raw.ObjToken
	}
	if d.Type == "" {
		d.Type = raw.FileType
	}
	if d.Type == "" {
		d.Type = raw.ObjType
	}
	if len(raw.Metas) > 0 {
		meta := raw.Metas[0]
		if d.URL == "" {
			d.URL = meta.URL
		}
		if d.CanonicalURL == "" {
			d.CanonicalURL = meta.URL
		}
		if d.Token == "" {
			d.Token = meta.Token
		}
		if d.Type == "" {
			d.Type = meta.Type
		}
		if d.Title == "" {
			d.Title = meta.Title
		}
	}
	return d, nil
}

// ListComments lists unresolved comments on a document. The returned page
// token is an opaque value for the next page in the same poll.
func (r *Runner) ListComments(ctx context.Context, link, pageToken string, limit int) (CommentPage, error) {
	if strings.TrimSpace(link) == "" {
		return CommentPage{}, errors.New("document URL is required")
	}
	args := []string{"drive", "+list-comments", "--url", link, "--solved-status", "false", "--page-size", fmt.Sprint(pageLimit(limit))}
	if pageToken != "" {
		args = append(args, "--page-token", pageToken)
	}
	out, err := r.execute(ctx, args, outputJSON)
	if err != nil {
		return CommentPage{}, err
	}
	var raw struct {
		Items     []Comment `json:"items"`
		Comments  []Comment `json:"comments"`
		HasMore   bool      `json:"has_more,omitempty"`
		PageToken string    `json:"page_token,omitempty"`
	}
	if err := cli.DecodeData(out, &raw); err != nil {
		return CommentPage{}, cliError(KindOther, errors.New("invalid document comments JSON"))
	}
	if len(raw.Items) == 0 {
		raw.Items = raw.Comments
	}
	return CommentPage{Comments: raw.Items, HasMore: raw.HasMore, PageToken: raw.PageToken}, nil
}

// ListReplies lists one comment's root body and replies. The first page's
// first item is the root body according to lark-cli's documented contract.
func (r *Runner) ListReplies(ctx context.Context, link, commentID, pageToken string, limit int) (ReplyPage, error) {
	if strings.TrimSpace(link) == "" || strings.TrimSpace(commentID) == "" {
		return ReplyPage{}, errors.New("document URL and comment id are required")
	}
	args := []string{"drive", "+list-replies", "--url", link, "--comment-id", commentID, "--page-size", fmt.Sprint(pageLimit(limit))}
	if pageToken != "" {
		args = append(args, "--page-token", pageToken)
	}
	out, err := r.execute(ctx, args, outputJSON)
	if err != nil {
		return ReplyPage{}, err
	}
	var raw struct {
		Items     []Reply `json:"items"`
		Replies   []Reply `json:"replies"`
		HasMore   bool    `json:"has_more,omitempty"`
		PageToken string  `json:"page_token,omitempty"`
	}
	if err := cli.DecodeData(out, &raw); err != nil {
		return ReplyPage{}, cliError(KindOther, errors.New("invalid document replies JSON"))
	}
	if len(raw.Items) == 0 {
		raw.Items = raw.Replies
	}
	return ReplyPage{Replies: raw.Items, HasMore: raw.HasMore, PageToken: raw.PageToken}, nil
}

// ListDocumentComments is a descriptive alias used by the connector.
func (r *Runner) ListDocumentComments(ctx context.Context, link, pageToken string, limit int) (CommentPage, error) {
	return r.ListComments(ctx, link, pageToken, limit)
}

func (r *Runner) ListWikiSpaces(ctx context.Context, pageToken string, limit int) (WikiSpaceList, error) {
	args := []string{"wiki", "spaces", "list", "--page-size", fmt.Sprint(wikiPageLimit(limit))}
	if pageToken != "" {
		args = append(args, "--page-token", pageToken)
	}
	out, err := r.execute(ctx, args, outputJSON)
	if err != nil {
		return WikiSpaceList{}, err
	}
	var raw struct {
		Items     []WikiSpace `json:"items"`
		Spaces    []WikiSpace `json:"spaces"`
		HasMore   bool        `json:"has_more,omitempty"`
		PageToken string      `json:"page_token,omitempty"`
	}
	if err := cli.DecodeData(out, &raw); err != nil {
		return WikiSpaceList{}, cliError(KindOther, errors.New("invalid wiki spaces JSON"))
	}
	if len(raw.Items) == 0 {
		raw.Items = raw.Spaces
	}
	return WikiSpaceList{Spaces: raw.Items, HasMore: raw.HasMore, PageToken: raw.PageToken}, nil
}

func (r *Runner) ListWikiNodes(ctx context.Context, spaceID, parentToken, pageToken string, limit int) (WikiNodeList, error) {
	if strings.TrimSpace(spaceID) == "" {
		return WikiNodeList{}, errors.New("wiki space id is required")
	}
	args := []string{"wiki", "nodes", "list", "--space-id", spaceID, "--page-size", fmt.Sprint(wikiPageLimit(limit))}
	if parentToken != "" {
		args = append(args, "--parent-node-token", parentToken)
	}
	if pageToken != "" {
		args = append(args, "--page-token", pageToken)
	}
	out, err := r.execute(ctx, args, outputJSON)
	if err != nil {
		return WikiNodeList{}, err
	}
	var raw struct {
		Items     []WikiNode `json:"items"`
		Nodes     []WikiNode `json:"nodes"`
		HasMore   bool       `json:"has_more,omitempty"`
		PageToken string     `json:"page_token,omitempty"`
	}
	if err := cli.DecodeData(out, &raw); err != nil {
		return WikiNodeList{}, cliError(KindOther, errors.New("invalid wiki nodes JSON"))
	}
	if len(raw.Items) == 0 {
		raw.Items = raw.Nodes
	}
	return WikiNodeList{Nodes: raw.Items, HasMore: raw.HasMore, PageToken: raw.PageToken}, nil
}

func pageLimit(limit int) int {
	if limit <= 0 {
		return 50
	}
	if limit > 100 {
		return 100
	}
	return limit
}

func wikiPageLimit(limit int) int {
	if limit <= 0 {
		return 50
	}
	if limit > 50 {
		return 50
	}
	return limit
}

// Search runs the lark_search kind mappings that are safe and read-only in L2.
// Message search is typed; the other supported kinds are returned as the CLI's
// normalized JSON data because their schemas belong to later connector steps.
func (r *Runner) Search(ctx context.Context, kind, query string) (json.RawMessage, error) {
	return r.SearchLimit(ctx, kind, query, 0)
}

// SearchLimit bounds the requested search page. A nonpositive limit preserves
// the CLI's default page size; message search retains its existing default.
func (r *Runner) SearchLimit(ctx context.Context, kind, query string, limit int) (json.RawMessage, error) {
	var args []string
	maximum := 0
	switch kind {
	case "", "messages":
		page, err := r.SearchMessages(ctx, query, SearchOptions{Limit: limit})
		if err != nil {
			return nil, err
		}
		return json.Marshal(page)
	case "chats":
		args = []string{"im", "+chat-search", "--query", query}
		maximum = 50
	case "docs":
		args = []string{"drive", "+search", "--query", query}
		maximum = 20
	case "people":
		args = []string{"contact", "+search-user", "--query", query}
		maximum = 30
	default:
		return nil, fmt.Errorf("unknown search kind %q", kind)
	}
	if limit > 0 {
		if limit > maximum {
			limit = maximum
		}
		args = append(args, "--page-size", fmt.Sprint(limit))
	}
	return r.rawSearch(ctx, args)
}

// SendText sends a message as the bot identity. Structured Markdown renders as
// a borderless Feishu Card JSON 2.0 payload when it fits within the card byte
// budget; ordinary chat messages and oversized payloads send as plain text. The
// idempotency key is optional and is passed through to lark-cli when supplied.
func (r *Runner) SendText(ctx context.Context, chatID, text, idempotencyKey string) (json.RawMessage, error) {
	return r.SendTextAs(ctx, "bot", chatID, text, idempotencyKey)
}

func (r *Runner) SendTextAs(ctx context.Context, identity, chatID, text, idempotencyKey string) (json.RawMessage, error) {
	if identity != "bot" && identity != "user" {
		return nil, errors.New("unsupported message sender identity")
	}
	if strings.TrimSpace(chatID) == "" {
		return nil, errors.New("chat_id is required")
	}
	if text == "" {
		return nil, errors.New("text is required")
	}
	msgType, content, err := marshalOutboundMessage(identity, text)
	if err != nil {
		return nil, err
	}
	args := []string{"im", "+messages-send", "--chat-id", chatID, "--msg-type", msgType, "--content", content}
	if idempotencyKey != "" {
		args = append(args, "--idempotency-key", idempotencyKey)
	}
	return r.RunAs(ctx, identity, args...)
}

// ReplyText replies to a known message as the bot identity. Structured Markdown
// renders as a borderless Feishu Card JSON 2.0 payload when it fits within the
// card byte budget; ordinary replies and oversized payloads send as plain text.
// The caller may ask for a topic reply; normal Inbox replies keep the source
// message's topic.
func (r *Runner) ReplyText(ctx context.Context, messageID, text, idempotencyKey string, inThread bool) (json.RawMessage, error) {
	return r.ReplyTextAs(ctx, "bot", messageID, text, idempotencyKey, inThread)
}

func (r *Runner) ReplyTextAs(ctx context.Context, identity, messageID, text, idempotencyKey string, inThread bool) (json.RawMessage, error) {
	if identity != "bot" && identity != "user" {
		return nil, errors.New("unsupported message sender identity")
	}
	if strings.TrimSpace(messageID) == "" {
		return nil, errors.New("message_id is required")
	}
	if text == "" {
		return nil, errors.New("text is required")
	}
	msgType, content, err := marshalOutboundMessage(identity, text)
	if err != nil {
		return nil, err
	}
	args := []string{"im", "+messages-reply", "--message-id", messageID, "--msg-type", msgType, "--content", content}
	if idempotencyKey != "" {
		args = append(args, "--idempotency-key", idempotencyKey)
	}
	if inThread {
		args = append(args, "--reply-in-thread")
	}
	return r.RunAs(ctx, identity, args...)
}

const (
	maxMessageIDLen = 200
	maxChatIDLen    = 200
)

// Safe, secret-free errors returned by DeleteMessageAs, GetChatAs, MessageChatIDAs, and AddChatBotAsUser.
var (
	ErrInvalidMessageID         = errors.New("invalid lark message id")
	ErrInvalidChatID            = errors.New("invalid lark chat id")
	ErrInvalidAppID             = errors.New("invalid lark app id")
	ErrInvalidIdentity          = errors.New("unsupported message sender identity")
	ErrMessageReadScopeMissing  = errors.New("missing lark message read scope")
	ErrBotInvitePendingApproval = errors.New("bot invite requires group owner approval")
	ErrBotInviteRejected        = errors.New("lark-cli refused to add bot to chat")
	ErrDeleteNotRecallable      = errors.New("message cannot be recalled")
	ErrDeleteRefused            = errors.New("lark-cli refused to recall message")
	ErrDeleteStartFailed        = errors.New("could not start lark-cli")
	ErrDeleteOutcomeUnknown     = errors.New("could not confirm whether the message was recalled")
)

// ValidChatID reports whether id is a safe, non-empty Lark chat id matching
// [A-Za-z0-9][A-Za-z0-9_-]* within maxChatIDLen bytes, rejecting flag,
// whitespace, path, or control-character injection.
func ValidChatID(id string) bool { return cli.ValidChatID(id) }

// ValidMessageID reports whether id is a safe, non-empty Lark message id
// suitable for passing to lark-cli without flag, path, or control-character
// injection.
func ValidMessageID(id string) bool { return cli.ValidMessageID(id) }

// SentMessageID extracts a validated message_id from lark-cli's JSON response
// for +messages-send or +messages-reply (either top-level or nested under data
// or data.message). Returns "" when absent, invalid, or an error envelope.
func SentMessageID(raw json.RawMessage) string { return cli.ExtractSentMessageID(raw) }

// DeleteMessageAs recalls a sent message through `lark-cli im messages delete`
// using the explicit identity ("bot" or "user").
// Callers must only invoke this after explicit user confirmation.
func (r *Runner) DeleteMessageAs(ctx context.Context, identity, messageID string) error {
	if r == nil {
		return &Error{Kind: KindNotInstalled}
	}
	if identity != "bot" && identity != "user" {
		return ErrInvalidIdentity
	}
	if !ValidMessageID(messageID) {
		return ErrInvalidMessageID
	}
	args := []string{"im", "messages", "delete", "--message-id=" + messageID, "--yes"}
	res, err := r.runCommand(ctx, args, identity)
	if err != nil {
		if !res.Started() {
			var cliErr *Error
			if errors.As(err, &cliErr) && cliErr.Kind != KindOther {
				return err
			}
			return ErrDeleteStartFailed
		}
		if KindOf(err) == KindTimeout {
			return err
		}
		alreadyGone, cerr := classifyDeleteFailure(res)
		if alreadyGone {
			return nil
		}
		if cerr != nil {
			if signedOut(KindOf(cerr)) {
				r.invalidateAuth()
			}
			return cerr
		}
		return ErrDeleteOutcomeUnknown
	}
	if res.Truncated() {
		return ErrDeleteOutcomeUnknown
	}
	trimmed := bytes.TrimSpace(res.Stdout())
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return ErrDeleteOutcomeUnknown
	}
	var env struct {
		OK     *bool           `json:"ok"`
		Code   json.RawMessage `json:"code"`
		Error  json.RawMessage `json:"error"`
		DryRun bool            `json:"dry_run"`
	}
	if json.Unmarshal(trimmed, &env) != nil {
		return ErrDeleteOutcomeUnknown
	}
	code := cli.ErrorCode(env.Code)
	failed := (env.OK != nil && !*env.OK) || cli.HasJSONError(env.Error) || (code != "" && code != "0")
	if !failed {
		emptyObj := false
		if env.OK == nil && code == "" {
			var obj map[string]json.RawMessage
			emptyObj = json.Unmarshal(trimmed, &obj) == nil && len(obj) == 0
		}
		if !env.DryRun && ((env.OK != nil && *env.OK) || code == "0" || emptyObj) {
			return nil
		}
		return ErrDeleteOutcomeUnknown
	}
	alreadyGone, cerr := classifyDeleteFailure(cli.Captured(trimmed, res.Stderr()))
	if alreadyGone {
		return nil
	}
	if cerr != nil {
		if signedOut(KindOf(cerr)) {
			r.invalidateAuth()
		}
		return cerr
	}
	return ErrDeleteOutcomeUnknown
}

func (r *Runner) rawSearch(ctx context.Context, args []string) (json.RawMessage, error) {
	out, err := r.execute(ctx, args, outputJSON)
	if err != nil {
		return nil, err
	}
	data, err := cli.UnwrapData(out)
	if err != nil {
		return nil, cliError(KindOther, errors.New("invalid search JSON"))
	}
	return data, nil
}

type outputMode uint8

const (
	outputVersion outputMode = iota
	outputAuth
	outputJSON
	outputRaw
)

func startMark(pid int) string { return osproc.Identify(pid).Start }

// Bind one host-selected invocation. No command line or binary is supplied by
// the extension, including for profile setup and login.
func command(bin string, argv []string, input []byte) cli.Command {
	return cli.Bind(func(ctx context.Context) *exec.Cmd {
		cmd := exec.CommandContext(ctx, bin, argv...)
		cmd.Env = cliEnv(bin)
		if input != nil {
			cmd.Stdin = bytes.NewReader(input)
		}
		return cmd
	}, startMark)
}

func (r *Runner) execute(ctx context.Context, args []string, mode outputMode) ([]byte, error) {
	return r.executeInput(ctx, args, mode, "", nil)
}

func (r *Runner) executeInput(ctx context.Context, args []string, mode outputMode, identity string, input []byte) ([]byte, error) {
	profile, err := r.resolveProfile(ctx)
	if err != nil {
		return nil, err
	}
	return r.executeProfile(ctx, profile, args, mode, identity, input)
}

func (r *Runner) executeNoProfile(ctx context.Context, args []string, mode outputMode) ([]byte, error) {
	if _, err := r.resolveProfile(ctx); err != nil {
		return nil, err
	}
	return r.executeProfile(ctx, "", args, mode, "", nil)
}

func (r *Runner) executeProfile(ctx context.Context, profile string, args []string, mode outputMode, identity string, input []byte) ([]byte, error) {
	result, err := r.invoke(ctx, profile, args, mode, identity, input)
	if err != nil {
		if !result.Started() || KindOf(err) == KindTimeout {
			return nil, err
		}
		if classified := classifyFailure(result); classified != nil {
			if mode != outputAuth && signedOut(classified.Kind) {
				r.invalidateAuth()
			}
			return nil, classified
		}
		return nil, cliError(KindOther, err)
	}
	if result.Truncated() {
		return nil, cliError(KindOther, errors.New("lark-cli output exceeded limit"))
	}
	return result.Stdout(), nil
}

// Message lookup and recall have independent outcome rules for failed calls.
func (r *Runner) runCommand(ctx context.Context, args []string, identity string) (cli.Result, error) {
	profile, err := r.resolveProfile(ctx)
	if err != nil {
		return cli.Result{}, err
	}
	return r.invoke(ctx, profile, args, outputJSON, identity, nil)
}

func (r *Runner) invoke(ctx context.Context, profile string, args []string, mode outputMode, identity string, input []byte) (cli.Result, error) {
	if err := ctx.Err(); err != nil {
		return cli.Result{}, cliError(KindTimeout, err)
	}
	bin, err := r.binary(ctx)
	if err != nil {
		return cli.Result{}, err
	}
	argv := profileArgs(profile, args)
	switch mode {
	case outputAuth:
		argv = append(argv, "--json")
	case outputJSON:
		if identity == "" {
			identity = "user"
		}
		argv = append(argv, "--as", identity, "--format", "json")
	}
	result, err := command(bin, argv, input).Run(ctx, r.cfg.Timeout)
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return result, cliError(KindTimeout, err)
	}
	if err != nil && !result.Started() {
		return result, cliError(KindOther, err)
	}
	return result, err
}

func parseConfigInfo(raw []byte) ConfigInfo {
	appID, brand := cli.ParseConfigInfo(raw)
	return ConfigInfo{AppID: appID, Brand: brand}
}

func hasControlChar(s string) bool { return cli.HasControlChar(s) }

func parseLoginInfo(line string) (LoginInfo, bool) {
	u, code, ok := cli.ParseLoginInfo(line)
	if !ok {
		return LoginInfo{}, false
	}
	return LoginInfo{URL: u, UserCode: code}, true
}

func (r *Runner) binary(ctx context.Context) (string, error) {
	r.mu.Lock()
	if r.path != "" {
		path := r.path
		r.mu.Unlock()
		return path, nil
	}
	r.mu.Unlock()
	bin := r.cfg.Bin
	if bin == "" {
		bin = "lark-cli"
	}
	if hasControlChar(bin) {
		return "", cliError(KindNotInstalled, errors.New("invalid lark-cli binary path"))
	}
	if filepath.IsAbs(bin) {
		fi, err := os.Stat(bin)
		switch {
		case err == nil && !fi.IsDir():
			r.mu.Lock()
			r.path = bin
			r.mu.Unlock()
			return bin, nil
		case err == nil || !errors.Is(err, fs.ErrNotExist):
			return "", cliError(KindNotInstalled, err)
		}
		// The configured path is not on this machine (a manager.json restored from another computer, #21482):
		// find the command by its name, as when bin is unset.
		bin = filepath.Base(bin)
	}
	path, err := exec.LookPath(bin)
	if err != nil {
		// npm global installs are often visible only in an interactive login shell.
		var prepare func(context.Context) *exec.Cmd
		if runtime.GOOS == "windows" {
			ps, psErr := osproc.PersonaPowerShell()
			if psErr != nil {
				return "", cliError(KindNotInstalled, psErr)
			}
			literal := "'" + strings.ReplaceAll(bin, "'", "''") + "'"
			prepare = func(ctx context.Context) *exec.Cmd {
				cmd := exec.CommandContext(ctx, ps, "-NoLogo", "-NoProfile", "-NonInteractive", "-Command", "(Get-Command -Name "+literal+" -CommandType Application -ErrorAction Stop | Select-Object -First 1).Source")
				cmd.Env = osproc.PowerShellEnvironment(ps, os.Environ())
				return cmd
			}
		} else {
			prepare = func(ctx context.Context) *exec.Cmd {
				return exec.CommandContext(ctx, loginShell(), "-lc", "command -v -- "+shellQuote(bin))
			}
		}
		if out, lookupErr := cli.Bind(prepare, startMark).Lookup(ctx, r.cfg.Timeout); lookupErr == nil {
			lines := strings.Split(strings.TrimSpace(string(out)), "\n")
			cand := strings.TrimSpace(lines[len(lines)-1])
			if !hasControlChar(cand) && filepath.IsAbs(cand) {
				if fi, statErr := os.Stat(cand); statErr == nil && !fi.IsDir() {
					path = cand
				}
			}
		}
	}
	if path == "" {
		return "", cliError(KindNotInstalled, err)
	}
	r.mu.Lock()
	r.path = path
	r.mu.Unlock()
	return path, nil
}

func cliEnv(bin string) []string {
	env := make([]string, 0, len(os.Environ())+1)
	for _, kv := range os.Environ() {
		if len(kv) >= 5 && strings.EqualFold(kv[:5], "PATH=") {
			continue
		}
		env = append(env, kv)
	}
	pathVal := filepath.Dir(bin)
	if cur := os.Getenv("PATH"); cur != "" {
		pathVal += string(os.PathListSeparator) + cur
	}
	return append(env, "PATH="+pathVal)
}

func loginShell() string {
	if shell := os.Getenv("SHELL"); shell != "" {
		return shell
	}
	return "/bin/sh"
}

// shellQuote quotes s safely across POSIX shells (sh/bash/zsh), fish, and csh/tcsh.
func shellQuote(s string) string { return cli.ShellQuote(s) }

func classifyDeleteFailure(result commandResult) (alreadyGone bool, err error) {
	class, kind, scopes, detail := cli.ClassifyDeleteFailure(result)
	switch class {
	case cli.DeleteAlreadyGone:
		return true, nil
	case cli.DeleteNotRecallable:
		return false, ErrDeleteNotRecallable
	case cli.DeleteRefused:
		return false, fmt.Errorf("%w: %s", ErrDeleteRefused, detail)
	case cli.DeleteCLIError:
		switch ErrorKind(kind.String()) {
		case KindBotNotInChat:
			return false, &Error{Kind: KindBotNotInChat}
		case KindRateLimited:
			return false, &Error{Kind: KindRateLimited}
		case KindExpired:
			return false, cliError(KindExpired, nil)
		case KindNotLoggedIn:
			return false, cliError(KindNotLoggedIn, nil)
		case KindMissingPermission:
			return false, &Error{Kind: KindMissingPermission, MissingScopes: scopes}
		}
	}
	return false, ErrDeleteOutcomeUnknown
}

func classifyMessageLookupFailure(result commandResult) (notFound bool, err error) {
	notFound, missingScope, kind, scopes := cli.ClassifyMessageLookupFailure(result)
	if notFound {
		return true, nil
	}
	if missingScope {
		e := cliError(KindMissingPermission, ErrMessageReadScopeMissing)
		e.MissingScopes = scopes
		return false, e
	}
	switch ErrorKind(kind.String()) {
	case KindBotNotInChat:
		return false, &Error{Kind: KindBotNotInChat}
	case KindRateLimited:
		return false, &Error{Kind: KindRateLimited}
	case KindExpired:
		return false, cliError(KindExpired, nil)
	case KindNotLoggedIn:
		return false, cliError(KindNotLoggedIn, nil)
	case KindMissingPermission:
		return false, &Error{Kind: KindMissingPermission}
	default:
		return false, cliError(KindOther, errors.New("message query failed"))
	}
}
