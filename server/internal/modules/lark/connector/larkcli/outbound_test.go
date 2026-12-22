package larkcli

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	cli "github.com/nwverse/persona/server/extensions/lark/larkcli"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/i18n"
	adapter "github.com/nwverse/persona/server/internal/modules/lark/larkcli"
)

func writeFakeOutboundCLI(t *testing.T, logPath string) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "fake-lark-outbound.sh")
	script := `#!/bin/sh
set -eu
printf '%s\n' "$*" >> "` + logPath + `"
if [ "${1:-}" = "--profile" ]; then
  shift 2
fi
if [ "${1:-}" = "auth" ] && [ "${2:-}" = "status" ]; then
  case "${LARKCLI_OUTBOUND_AUTH:-default}" in
    send_as_user)
      printf '%s\n' '{"appId":"cli_example","brand":"feishu","identities":{"user":{"status":"ready","openId":"ou_example_owner","userName":"Example Owner","tokenStatus":"valid","scopes":["im:chat:read","im:message:readonly","im:message:send_as_user"]}}}'
      ;;
    not_logged_in)
      printf '%s\n' '{"appId":"cli_example","brand":"feishu","identities":{"user":{"status":"not_logged_in","tokenStatus":"missing"}}}'
      ;;
    *)
      printf '%s\n' '{"appId":"cli_example","brand":"feishu","identities":{"user":{"status":"ready","openId":"ou_example_owner","userName":"Example Owner","tokenStatus":"valid","scopes":["im:chat:read","im:message:readonly"]}}}'
      ;;
  esac
  exit 0
fi
if [ "${1:-}" = "im" ] && [ "${2:-}" = "chats" ] && [ "${3:-}" = "get" ]; then
  chat=""
  ident=""
  prev=""
  for arg in "$@"; do
    case "$arg" in
      --chat-id=*) chat="${arg#--chat-id=}" ;;
    esac
    if [ "$prev" = "--chat-id" ]; then chat="$arg"; fi
    if [ "$prev" = "--as" ]; then ident="$arg"; fi
    prev="$arg"
  done
  case "$ident:$chat" in
    bot:oc_example_nobot_group)
      printf '%s\n' '{"code":230002,"msg":"Bot not in the chat"}' >&2
      exit 1
      ;;
    user:oc_example_nobot_group)
      printf '%s\n' '{"ok":true,"data":{"chat_id":"oc_example_nobot_group","name":"Private Project","chat_mode":"group","chat_type":"group"}}'
      ;;
    bot:oc_example_owner_dm)
      printf '%s\n' '{"code":230002,"msg":"Bot not in the chat"}' >&2
      exit 1
      ;;
    user:oc_example_owner_dm|:oc_example_owner_dm)
      printf '%s\n' '{"ok":true,"data":{"chat_id":"oc_example_owner_dm","name":"Example Peer","chat_mode":"p2p","chat_type":"p2p"}}'
      ;;
    bot:oc_example_bot_dm|user:oc_example_bot_dm|:oc_example_bot_dm)
      printf '%s\n' '{"ok":true,"data":{"chat_id":"oc_example_bot_dm","name":"Example Peer","chat_mode":"p2p","chat_type":"p2p"}}'
      ;;
    *:oc_example_excluded)
      printf '%s\n' '{"ok":true,"data":{"chat_id":"oc_example_excluded","name":"Secret Group","chat_mode":"group","chat_type":"group"}}'
      ;;
    *)
      printf '%s\n' '{"ok":true,"data":{"chat_id":"oc_example_group","name":"Example Team","chat_mode":"group","chat_type":"group"}}'
      ;;
  esac
  exit 0
fi
if [ "${1:-}" = "im" ] && [ "${2:-}" = "+messages-send" ]; then
  case "${LARKCLI_OUTBOUND_SEND:-ok}" in
    bot_not_in_chat)
      printf '%s\n' '{"code":230002,"msg":"Bot not in the chat"}' >&2
      exit 1
      ;;
    rate_limited)
      printf '%s\n' '{"error":{"type":"rate_limit","subtype":"rate_limited","message":"too many requests"}}' >&2
      exit 4
      ;;
    *)
      printf '%s\n' '{"ok":true,"data":{"message_id":"om_example_sent_42"}}'
      ;;
  esac
  exit 0
fi
if [ "${1:-}" = "im" ] && [ "${2:-}" = "+messages-mget" ]; then
  msg=""
  ident=""
  prev=""
  for arg in "$@"; do
    if [ "$prev" = "--message-ids" ]; then msg="$arg"; fi
    if [ "$prev" = "--as" ]; then ident="$arg"; fi
    prev="$arg"
  done
  mode="${LARKCLI_OUTBOUND_MGET:-ok}"
  if [ "$ident" = "bot" ] && [ -n "${LARKCLI_OUTBOUND_MGET_BOT:-}" ]; then
    mode="${LARKCLI_OUTBOUND_MGET_BOT}"
  elif [ "$ident" = "user" ] && [ -n "${LARKCLI_OUTBOUND_MGET_USER:-}" ]; then
    mode="${LARKCLI_OUTBOUND_MGET_USER}"
  fi
  case "$mode" in
    missing_scope)
      printf '%s\n' '{"error":{"type":"permission","subtype":"missing_scope","message":"missing required scope(s): im:message:readonly"}}' >&2
      exit 1
      ;;
    forbidden)
      printf '%s\n' '{"error":{"type":"permission","subtype":"forbidden","message":"forbidden for this chat"}}' >&2
      exit 1
      ;;
    not_found)
      printf '%s\n' '{"error":{"type":"permission","subtype":"not_found","message":"message not found"}}' >&2
      exit 1
      ;;
    not_logged_in)
      printf '%s\n' '{"error":{"type":"authentication","subtype":"not_logged_in","message":"not logged in"}}' >&2
      exit 1
      ;;
    expired)
      printf '%s\n' '{"error":{"type":"authentication","subtype":"token_expired","message":"token expired"}}' >&2
      exit 1
      ;;
  esac
  case "$msg" in
    om_example_parent_1)
      printf '%s\n' '{"ok":true,"data":{"messages":[{"message_id":"om_example_parent_1","chat_id":"oc_example_group","msg_type":"text","sender":{"name":"Example Peer"},"content":"{\"text\":\"Can we ship today?\\nPlease confirm.\"}"}]}}'
      ;;
    om_example_other_chat)
      printf '%s\n' '{"ok":true,"data":{"messages":[{"message_id":"om_example_other_chat","chat_id":"oc_example_other","msg_type":"text","sender":{"name":"Other Peer"},"content":"{\"text\":\"Wrong chat\"}"}]}}'
      ;;
    om_example_bot_dm)
      printf '%s\n' '{"ok":true,"data":{"messages":[{"message_id":"om_example_bot_dm","chat_id":"oc_example_bot_dm","msg_type":"text","sender":{"name":"Example Peer"},"content":"{\"text\":\"Bot DM msg\"}"}]}}'
      ;;
    om_example_owner_dm)
      printf '%s\n' '{"ok":true,"data":{"messages":[{"message_id":"om_example_owner_dm","chat_id":"oc_example_owner_dm","msg_type":"text","sender":{"name":"Example Peer"},"content":"{\"text\":\"Owner DM msg\"}"}]}}'
      ;;
    om_example_missing)
      printf '%s\n' '{"ok":true,"data":{"messages":[]}}'
      ;;
    *)
      printf '%s\n' '{"ok":true,"data":{"messages":[]}}'
      ;;
  esac
  exit 0
fi
if [ "${1:-}" = "im" ] && [ "${2:-}" = "+messages-reply" ]; then
  case "${LARKCLI_OUTBOUND_REPLY:-ok}" in
    bot_not_in_chat)
      printf '%s\n' '{"code":230002,"msg":"Bot not in the chat"}' >&2
      exit 1
      ;;
    echo_parent)
      msg=""
      prev=""
      for arg in "$@"; do
        if [ "$prev" = "--message-id" ]; then msg="$arg"; fi
        prev="$arg"
      done
      printf '{"ok":true,"data":{"message_id":"%s"}}\n' "$msg"
      ;;
    *)
      printf '%s\n' '{"ok":true,"data":{"message_id":"om_example_reply_99"}}'
      ;;
  esac
  exit 0
fi
printf '%s\n' '{"ok":true,"data":{}}'
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin
}

func TestLarkCLIOutboundPrepareOptionsAndVisibility(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "outbound.log")
	bin := writeFakeOutboundCLI(t, logPath)
	r := adapter.New(adapter.Config{Bin: bin, Profile: "example", Timeout: 2 * time.Second})
	c := NewWithRunner(r)

	if !c.Manifest().Has(connectorwire.CapOutboundSend) {
		t.Fatal("larkcli manifest must declare CapOutboundSend")
	}
	if _, ok := connectorwire.OutboundSenderOf(c); !ok {
		t.Fatal("OutboundSenderOf(larkcli) = false, want true")
	}

	// Non-lark channel returns Supported: false.
	unsup, err := c.PrepareOutbound(context.Background(), connectorwire.OutboundPrepare{
		Channel: "mail", Target: "example@example.com", Text: "hello",
	})
	if err != nil || unsup.Supported || len(unsup.Options) != 0 {
		t.Fatalf("non-lark prepare = %+v, err=%v", unsup, err)
	}

	// Default auth (no im:message:send_as_user, default bot): emits ONLY larkcli:bot (clean picker).
	prep, err := c.PrepareOutbound(context.Background(), connectorwire.OutboundPrepare{
		Channel: "lark", Target: "oc_example_group", Text: "hello",
	})
	if err != nil || !prep.Supported || len(prep.Options) != 1 {
		t.Fatalf("group prepare = %+v, err=%v", prep, err)
	}
	if opt := prep.Options[0]; opt.OptionKey != "bot" || opt.Disabled || opt.Identity != connectorwire.OutboundIdentityBot ||
		opt.ChatScope != connectorwire.OutboundChatScopeGroup || opt.ResolvedName != "Example Team" {
		t.Fatalf("bot option = %+v", opt)
	}

	// Bot not in group -> bot option is Disabled with clear reason, chat_scope=group.
	noBot, err := c.PrepareOutbound(context.Background(), connectorwire.OutboundPrepare{
		Channel: "larkcli", Target: "oc_example_nobot_group", Text: "hello",
	})
	if err != nil || !noBot.Supported || len(noBot.Options) != 1 {
		t.Fatalf("nobot group prepare = %+v, err=%v", noBot, err)
	}
	if opt := noBot.Options[0]; !opt.Disabled || opt.UnavailableReason == "" ||
		opt.ChatScope != connectorwire.OutboundChatScopeGroup || opt.ResolvedName != "Private Project" {
		t.Fatalf("nobot group option = %+v", opt)
	}

	// Owner 1:1 DM where bot is not in chat -> bot option disabled, chat_scope=owner_dm.
	ownerDM, err := c.PrepareOutbound(context.Background(), connectorwire.OutboundPrepare{
		Channel: "lark", Target: "oc_example_owner_dm", Text: "hello",
	})
	if err != nil || len(ownerDM.Options) != 1 {
		t.Fatalf("owner dm prepare = %+v, err=%v", ownerDM, err)
	}
	if opt := ownerDM.Options[0]; !opt.Disabled || opt.ChatScope != connectorwire.OutboundChatScopeOwnerDM {
		t.Fatalf("owner dm option = %+v", opt)
	}

	// Bot 1:1 DM where bot IS in chat -> bot option enabled, chat_scope=bot_dm.
	botDM, err := c.PrepareOutbound(context.Background(), connectorwire.OutboundPrepare{
		Channel: "lark", Target: "oc_example_bot_dm", Text: "hello",
	})
	if err != nil || len(botDM.Options) != 1 {
		t.Fatalf("bot dm prepare = %+v, err=%v", botDM, err)
	}
	if opt := botDM.Options[0]; opt.Disabled || opt.ChatScope != connectorwire.OutboundChatScopeBotDM {
		t.Fatalf("bot dm option = %+v", opt)
	}

	// Default identity is user, scope missing -> larkcli:user IS emitted, marked disabled with missing scope reason.
	prefCtx := connectorwire.WithPreferredOutboundIdentity(context.Background(), connectorwire.OutboundIdentityUser)
	withUserDisabled, err := c.PrepareOutbound(prefCtx, connectorwire.OutboundPrepare{
		Channel: "lark", Target: "oc_example_group", Text: "hello",
	})
	if err != nil || len(withUserDisabled.Options) != 2 {
		t.Fatalf("preferred user prepare = %+v, err=%v", withUserDisabled, err)
	}
	if u := withUserDisabled.Options[1]; u.OptionKey != "user" || !u.Disabled || !strings.Contains(u.UnavailableReason, sendAsUserScope) {
		t.Fatalf("disabled user option = %+v", u)
	}

	// Auth with im:message:send_as_user scope -> larkcli:user IS emitted and enabled even when default is bot!
	t.Setenv("LARKCLI_OUTBOUND_AUTH", "send_as_user")
	r2 := adapter.New(adapter.Config{Bin: bin, Profile: "example", Timeout: 2 * time.Second})
	c2 := NewWithRunner(r2)
	withUserEnabled, err := c2.PrepareOutbound(context.Background(), connectorwire.OutboundPrepare{
		Channel: "lark", Target: "oc_example_owner_dm", Text: "hello",
	})
	if err != nil || len(withUserEnabled.Options) != 2 {
		t.Fatalf("send_as_user prepare = %+v, err=%v", withUserEnabled, err)
	}
	if u := withUserEnabled.Options[1]; u.OptionKey != "user" || u.Disabled || u.Identity != connectorwire.OutboundIdentityUser ||
		u.ChatScope != connectorwire.OutboundChatScopeOwnerDM || !strings.Contains(u.Label, "Example Owner") {
		t.Fatalf("enabled user option = %+v", u)
	}

	// Excluded chat under visibility rules must NOT expose chat name or chat scope.
	if err := c2.SetManagedInboxVisibility([]string{"oc_example_excluded"}, false); err != nil {
		t.Fatal(err)
	}
	excl, err := c2.PrepareOutbound(context.Background(), connectorwire.OutboundPrepare{
		Channel: "lark", Target: "oc_example_excluded", Text: "hello",
	})
	if err != nil || len(excl.Options) == 0 {
		t.Fatalf("excluded prepare = %+v, err=%v", excl, err)
	}
	for _, opt := range excl.Options {
		if opt.ResolvedName != "" || strings.Contains(opt.Detail, "Secret Group") || opt.ChatScope != connectorwire.OutboundChatScopeUnknown {
			t.Fatalf("excluded chat leaked metadata: %+v", opt)
		}
	}

	// Direct-chats visibility exclusion must suppress p2p DM metadata even after GetChat lookup.
	if err := c2.SetManagedInboxVisibility(nil, true); err != nil {
		t.Fatal(err)
	}
	exclDM, err := c2.PrepareOutbound(context.Background(), connectorwire.OutboundPrepare{
		Channel: "lark", Target: "oc_example_owner_dm", Text: "hello",
	})
	if err != nil || len(exclDM.Options) == 0 {
		t.Fatalf("excluded dm prepare = %+v, err=%v", exclDM, err)
	}
	for _, opt := range exclDM.Options {
		if opt.ResolvedName != "" || strings.Contains(opt.Detail, "Example Peer") || opt.ChatScope != connectorwire.OutboundChatScopeUnknown {
			t.Fatalf("excluded direct chat leaked metadata: %+v", opt)
		}
	}
}

func TestLarkCLIOutboundSendStrictIdentityAndNoFallback(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "send.log")
	bin := writeFakeOutboundCLI(t, logPath)
	r := adapter.New(adapter.Config{Bin: bin, Profile: "example", Timeout: 2 * time.Second})
	c := NewWithRunner(r)

	// Invalid option_key is refused without invoking CLI.
	bad, err := c.SendOutbound(context.Background(), connectorwire.OutboundSend{
		RequestKey: "rk_bad", OptionKey: "admin", Channel: "lark", Target: "oc_example_group", Text: "hi",
	})
	if err != nil || bad.Outcome != connectorwire.OutboundOutcomeRefused {
		t.Fatalf("bad option_key = %+v, err=%v", bad, err)
	}

	// Sending as bot invokes --as bot and returns receipt + recall_action + target.identity="bot".
	resBot, err := c.SendOutbound(context.Background(), connectorwire.OutboundSend{
		RequestKey: "rk_bot", OptionKey: "bot", Channel: "lark", Target: "oc_example_group", Text: "Hello as bot",
	})
	if err != nil || resBot.Outcome != connectorwire.OutboundOutcomeSent || resBot.MessageRef != "om_example_sent_42" ||
		resBot.RecallAction != "message_send" || resBot.Target["identity"] != "bot" || resBot.Target["chat"] != "oc_example_group" {
		t.Fatalf("bot send = %+v, err=%v", resBot, err)
	}

	// Sending as user invokes --as user and records target.identity="user".
	resUser, err := c.SendOutbound(context.Background(), connectorwire.OutboundSend{
		RequestKey: "rk_user", OptionKey: "user", Channel: "larkcli", Target: "oc_example_group", Text: "Hello as user",
	})
	if err != nil || resUser.Outcome != connectorwire.OutboundOutcomeSent || resUser.Target["identity"] != "user" {
		t.Fatalf("user send = %+v, err=%v", resUser, err)
	}

	// Bot failure returns Refused and NEVER falls back to --as user.
	t.Setenv("LARKCLI_OUTBOUND_SEND", "bot_not_in_chat")
	beforeLog, _ := os.ReadFile(logPath)
	failed, err := c.SendOutbound(context.Background(), connectorwire.OutboundSend{
		RequestKey: "rk_fail", OptionKey: "bot", Channel: "lark", Target: "oc_example_group", Text: "Should fail",
	})
	if err != nil || failed.Outcome != connectorwire.OutboundOutcomeRefused {
		t.Fatalf("bot_not_in_chat send = %+v, err=%v", failed, err)
	}
	afterLog, _ := os.ReadFile(logPath)
	delta := strings.TrimPrefix(string(afterLog), string(beforeLog))
	if !strings.Contains(delta, "--as bot") || strings.Contains(delta, "--as user") {
		t.Fatalf("bot failure fell back or used wrong identity: %q", delta)
	}

	// Rate limit maps to Unavailable.
	t.Setenv("LARKCLI_OUTBOUND_SEND", "rate_limited")
	limited, err := c.SendOutbound(context.Background(), connectorwire.OutboundSend{
		RequestKey: "rk_limit", OptionKey: "bot", Channel: "lark", Target: "oc_example_group", Text: "Limited",
	})
	if err != nil || limited.Outcome != connectorwire.OutboundOutcomeUnavailable {
		t.Fatalf("rate_limited send = %+v, err=%v", limited, err)
	}
}

func TestLarkCLIOutboundReplyAndThreadFidelity(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "reply.log")
	bin := writeFakeOutboundCLI(t, logPath)
	t.Setenv("LARKCLI_OUTBOUND_AUTH", "send_as_user")
	r := adapter.New(adapter.Config{Bin: bin, Profile: "example", Timeout: 2 * time.Second})
	c := NewWithRunner(r)

	// 1. Non-oc_ target (e.g. phase 1 with private numeric target) returns immediately with ZERO CLI calls.
	nonOC, err := c.PrepareOutbound(context.Background(), connectorwire.OutboundPrepare{
		Channel: "lark", Target: "700123456", Text: "hi",
	})
	if err != nil || !nonOC.Supported || len(nonOC.Options) != 1 || !nonOC.Options[0].Disabled || nonOC.Options[0].ResolvedTarget != "" {
		t.Fatalf("non-oc prepare = %+v, err=%v", nonOC, err)
	}
	if _, statErr := os.Stat(logPath); !os.IsNotExist(statErr) {
		raw, _ := os.ReadFile(logPath)
		t.Fatalf("non-oc prepare must make zero CLI calls, got log: %q", string(raw))
	}

	// 2. Native om_ reply (plain and thread) keeps options enabled with NO cross-channel hint.
	for _, inThread := range []bool{false, true} {
		native, err := c.PrepareOutbound(context.Background(), connectorwire.OutboundPrepare{
			Channel: "lark", Target: "oc_example_group", Text: "hi",
			ReplyTo: "om_example_parent_1", ReplyInThread: inThread,
		})
		if err != nil || len(native.Options) != 2 {
			t.Fatalf("native prepare (inThread=%v) = %+v, err=%v", inThread, native, err)
		}
		for _, opt := range native.Options {
			if opt.Disabled || opt.Hint != "" {
				t.Fatalf("native om_ option (inThread=%v) should be enabled without hint: %+v", inThread, opt)
			}
		}
	}

	// 3. Cross-channel non-om_ plain quote-reply: enabled options stay enabled with explicit Hint;
	// already-disabled options (bot not in chat) keep their primary reason without misleading Hint.
	enCtx := i18n.With(context.Background(), i18n.En)
	crossQuote, err := c.PrepareOutbound(enCtx, connectorwire.OutboundPrepare{
		Channel: "lark", Target: "oc_example_nobot_group", Text: "hi",
		ReplyTo: "700987654", ReplyInThread: false,
	})
	if err != nil || len(crossQuote.Options) != 2 {
		t.Fatalf("cross-channel quote prepare = %+v, err=%v", crossQuote, err)
	}
	if botOpt := crossQuote.Options[0]; !botOpt.Disabled || botOpt.Hint != "" ||
		botOpt.UnavailableReason != i18n.T(i18n.En, "assistant-outbound.bot_not_in_chat") {
		t.Fatalf("disabled bot option on cross-channel quote = %+v", botOpt)
	}
	if userOpt := crossQuote.Options[1]; userOpt.Disabled ||
		userOpt.Hint != i18n.T(i18n.En, "assistant-outbound.larkcli_cross_channel_reply_as_new") {
		t.Fatalf("enabled user option on cross-channel quote = %+v", userOpt)
	}

	// 4. Cross-channel non-om_ thread reply (or empty reply_to with reply_in_thread): FAIL CLOSED!
	for _, badReply := range []string{"700987654", "", "om_", "om_bad id"} {
		crossThread, err := c.PrepareOutbound(enCtx, connectorwire.OutboundPrepare{
			Channel: "lark", Target: "oc_example_group", Text: "hi",
			ReplyTo: badReply, ReplyInThread: true,
		})
		if err != nil || len(crossThread.Options) != 2 {
			t.Fatalf("cross-channel thread prepare (%q) = %+v, err=%v", badReply, crossThread, err)
		}
		for _, opt := range crossThread.Options {
			if !opt.Disabled || opt.Hint != "" ||
				opt.UnavailableReason != i18n.T(i18n.En, "assistant-outbound.larkcli_cross_channel_thread_unsupported") {
				t.Fatalf("cross-channel thread option (%q) must be disabled without hint: %+v", badReply, opt)
			}
		}
	}

	// Verify zh-Hans and ja localizations exist and are distinct from raw keys.
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		for _, key := range []string{
			"assistant-outbound.larkcli_cross_channel_thread_unsupported",
			"assistant-outbound.larkcli_cross_channel_reply_as_new",
			"assistant-outbound.larkcli_chat_excluded",
			"assistant-outbound.larkcli_reply_target_mismatch",
		} {
			got := i18n.T(lang, key)
			if got == "" || got == key {
				t.Fatalf("missing localization for %s %s: %q", lang, key, got)
			}
		}
	}

	// 5. SendOutbound with native om_ quote-reply invokes +messages-reply WITHOUT --reply-in-thread.
	beforeLog, _ := os.ReadFile(logPath)
	quoteRes, err := c.SendOutbound(context.Background(), connectorwire.OutboundSend{
		RequestKey: "rk_quote_1", OptionKey: "bot", Channel: "lark",
		Target: "oc_example_group", Text: "Quote reply",
		ReplyTo: "om_example_parent_1", ReplyInThread: false,
	})
	if err != nil || quoteRes.Outcome != connectorwire.OutboundOutcomeSent ||
		quoteRes.MessageRef != "om_example_reply_99" || quoteRes.RecallAction != "message_send" ||
		quoteRes.Target["chat"] != "oc_example_group" || quoteRes.Target["identity"] != "bot" {
		t.Fatalf("native quote send = %+v, err=%v", quoteRes, err)
	}
	afterLog, _ := os.ReadFile(logPath)
	delta := strings.TrimPrefix(string(afterLog), string(beforeLog))
	if !strings.Contains(delta, "im +messages-reply") || !strings.Contains(delta, "--message-id om_example_parent_1") ||
		!strings.Contains(delta, "--as bot") || strings.Contains(delta, "--reply-in-thread") {
		t.Fatalf("native quote CLI args = %q", delta)
	}

	// 6. SendOutbound with native om_ thread reply invokes +messages-reply WITH --reply-in-thread as user.
	beforeLog = afterLog
	threadRes, err := c.SendOutbound(context.Background(), connectorwire.OutboundSend{
		RequestKey: "rk_thread_1", OptionKey: "user", Channel: "lark",
		Target: "oc_example_group", Text: "Thread reply",
		ReplyTo: "om_example_parent_1", ReplyInThread: true,
	})
	if err != nil || threadRes.Outcome != connectorwire.OutboundOutcomeSent ||
		threadRes.MessageRef != "om_example_reply_99" || threadRes.Target["identity"] != "user" {
		t.Fatalf("native thread send = %+v, err=%v", threadRes, err)
	}
	afterLog, _ = os.ReadFile(logPath)
	delta = strings.TrimPrefix(string(afterLog), string(beforeLog))
	if !strings.Contains(delta, "im +messages-reply") || !strings.Contains(delta, "--reply-in-thread") || !strings.Contains(delta, "--as user") {
		t.Fatalf("native thread CLI args = %q", delta)
	}

	// 7. Parent message_id echo guard: if CLI echoes the replied-to parent id, MessageRef MUST be cleared to "".
	t.Setenv("LARKCLI_OUTBOUND_REPLY", "echo_parent")
	echoRes, err := c.SendOutbound(context.Background(), connectorwire.OutboundSend{
		RequestKey: "rk_echo_parent", OptionKey: "bot", Channel: "lark",
		Target: "oc_example_group", Text: "Topic reply",
		ReplyTo: "om_example_parent_1", ReplyInThread: true,
	})
	if err != nil || echoRes.Outcome != connectorwire.OutboundOutcomeSent || echoRes.MessageRef != "" {
		t.Fatalf("echoed parent message_ref must be cleared: %+v, err=%v", echoRes, err)
	}

	// 8. Cross-channel non-om_ thread reply fails closed (Refused) with ZERO CLI invocations!
	t.Setenv("LARKCLI_OUTBOUND_REPLY", "ok")
	beforeLog, _ = os.ReadFile(logPath)
	for _, badReply := range []string{"700987654", "", "om_"} {
		refused, err := c.SendOutbound(context.Background(), connectorwire.OutboundSend{
			RequestKey: "rk_refuse_thread_" + badReply, OptionKey: "bot", Channel: "lark",
			Target: "oc_example_group", Text: "Must refuse",
			ReplyTo: badReply, ReplyInThread: true,
		})
		if err != nil || refused.Outcome != connectorwire.OutboundOutcomeRefused {
			t.Fatalf("cross-channel thread send (%q) = %+v, err=%v, want refused", badReply, refused, err)
		}
	}
	afterLog, _ = os.ReadFile(logPath)
	if string(afterLog) != string(beforeLog) {
		t.Fatalf("refused cross-channel thread send invoked CLI: %q", strings.TrimPrefix(string(afterLog), string(beforeLog)))
	}

	// 9. Cross-channel non-om_ plain quote-reply falls back cleanly to +messages-send (matching PrepareOutbound Hint).
	beforeLog = afterLog
	fallbackRes, err := c.SendOutbound(context.Background(), connectorwire.OutboundSend{
		RequestKey: "rk_cross_quote", OptionKey: "bot", Channel: "lark",
		Target: "oc_example_group", Text: "New chat message",
		ReplyTo: "700987654", ReplyInThread: false,
	})
	if err != nil || fallbackRes.Outcome != connectorwire.OutboundOutcomeSent || fallbackRes.MessageRef != "om_example_sent_42" {
		t.Fatalf("cross-channel quote send = %+v, err=%v", fallbackRes, err)
	}
	afterLog, _ = os.ReadFile(logPath)
	delta = strings.TrimPrefix(string(afterLog), string(beforeLog))
	if !strings.Contains(delta, "im +messages-send") || strings.Contains(delta, "+messages-reply") {
		t.Fatalf("cross-channel quote CLI args = %q", delta)
	}

	// 10. Bot reply failure returns Refused and NEVER falls back to --as user or +messages-send.
	t.Setenv("LARKCLI_OUTBOUND_REPLY", "bot_not_in_chat")
	beforeLog = afterLog
	botFail, err := c.SendOutbound(context.Background(), connectorwire.OutboundSend{
		RequestKey: "rk_reply_bot_fail", OptionKey: "bot", Channel: "lark",
		Target: "oc_example_group", Text: "Bot reply fail",
		ReplyTo: "om_example_parent_1", ReplyInThread: true,
	})
	if err != nil || botFail.Outcome != connectorwire.OutboundOutcomeRefused {
		t.Fatalf("bot reply failure = %+v, err=%v, want refused", botFail, err)
	}
	afterLog, _ = os.ReadFile(logPath)
	delta = strings.TrimPrefix(string(afterLog), string(beforeLog))
	if !strings.Contains(delta, "--as bot") || strings.Contains(delta, "--as user") || strings.Contains(delta, "+messages-send") {
		t.Fatalf("bot reply failure fell back: %q", delta)
	}

	// 11. Trimmed RequestKey is forwarded cleanly to CLI without whitespace.
	t.Setenv("LARKCLI_OUTBOUND_REPLY", "ok")
	beforeLog = afterLog
	trimRes, err := c.SendOutbound(context.Background(), connectorwire.OutboundSend{
		RequestKey: "  rk_trimmed_1  ", OptionKey: "bot", Channel: "lark",
		Target: "oc_example_group", Text: "Trimmed key",
	})
	if err != nil || trimRes.Outcome != connectorwire.OutboundOutcomeSent {
		t.Fatalf("trimmed RequestKey send = %+v, err=%v", trimRes, err)
	}
	afterLog, _ = os.ReadFile(logPath)
	delta = strings.TrimPrefix(string(afterLog), string(beforeLog))
	if !strings.Contains(delta, "--idempotency-key rk_trimmed_1 ") && !strings.HasSuffix(strings.TrimSpace(delta), "--idempotency-key rk_trimmed_1") {
		if !strings.Contains(delta, "--idempotency-key rk_trimmed_1") || strings.Contains(delta, "--idempotency-key   rk_trimmed_1") {
			t.Fatalf("RequestKey was not trimmed before CLI invocation: %q", delta)
		}
	}

	// 12. Same-chat reply_to ownership verification refuses cross-chat and missing messages with ZERO +messages-reply calls.
	beforeLog = afterLog
	for _, badMsg := range []string{"om_example_other_chat", "om_example_missing"} {
		mismatch, err := c.SendOutbound(enCtx, connectorwire.OutboundSend{
			RequestKey: "rk_mismatch_" + badMsg, OptionKey: "bot", Channel: "lark",
			Target: "oc_example_group", Text: "Cross-chat spoof",
			ReplyTo: badMsg, ReplyInThread: false,
		})
		if err != nil || mismatch.Outcome != connectorwire.OutboundOutcomeRefused ||
			mismatch.Reason != i18n.T(i18n.En, "assistant-outbound.larkcli_reply_target_mismatch") {
			t.Fatalf("mismatch (%s) = %+v, err=%v, want refused mismatch", badMsg, mismatch, err)
		}
	}
	afterLog, _ = os.ReadFile(logPath)
	delta = strings.TrimPrefix(string(afterLog), string(beforeLog))
	if strings.Contains(delta, "+messages-reply") || strings.Contains(delta, "+messages-send") {
		t.Fatalf("cross-chat reply_to invoked write CLI: %q", delta)
	}

	// 13. In-memory inboxThings mismatch refuses with ZERO CLI calls.
	c.inboxMu.Lock()
	c.inboxThings = map[string]connectorwire.InboxThing{
		"larkcli:chat:oc_example_other": {Last: "om_example_mem_other"},
	}
	c.inboxMu.Unlock()
	beforeLog = afterLog
	memMismatch, err := c.SendOutbound(enCtx, connectorwire.OutboundSend{
		RequestKey: "rk_mem_mismatch", OptionKey: "bot", Channel: "lark",
		Target: "oc_example_group", Text: "Mem mismatch",
		ReplyTo: "om_example_mem_other", ReplyInThread: true,
	})
	if err != nil || memMismatch.Outcome != connectorwire.OutboundOutcomeRefused {
		t.Fatalf("in-memory mismatch = %+v, err=%v, want refused", memMismatch, err)
	}
	afterLog, _ = os.ReadFile(logPath)
	if string(afterLog) != string(beforeLog) {
		t.Fatalf("in-memory mismatch invoked CLI: %q", strings.TrimPrefix(string(afterLog), string(beforeLog)))
	}

	// 14. Strict fail-closed matrix on mget errors:
	// (a) mget returning not_found or pure forbidden (non-missing-scope) MUST fail closed (Refused, zero writes).
	beforeLog = afterLog
	for _, mode := range []string{"not_found", "forbidden"} {
		t.Setenv("LARKCLI_OUTBOUND_MGET", mode)
		res, err := c.SendOutbound(enCtx, connectorwire.OutboundSend{
			RequestKey: "rk_mget_fail_" + mode, OptionKey: "bot", Channel: "lark",
			Target: "oc_example_group", Text: "Must refuse",
			ReplyTo: "om_example_parent_1", ReplyInThread: false,
		})
		if err != nil || res.Outcome != connectorwire.OutboundOutcomeRefused {
			t.Fatalf("bot mget=%s -> %+v, err=%v, want refused", mode, res, err)
		}
	}
	// (b) bot missing_scope + user not_found/forbidden MUST fail closed (Refused, zero writes).
	t.Setenv("LARKCLI_OUTBOUND_MGET", "")
	t.Setenv("LARKCLI_OUTBOUND_MGET_BOT", "missing_scope")
	for _, userMode := range []string{"not_found", "forbidden"} {
		t.Setenv("LARKCLI_OUTBOUND_MGET_USER", userMode)
		res, err := c.SendOutbound(enCtx, connectorwire.OutboundSend{
			RequestKey: "rk_bot_ms_user_" + userMode, OptionKey: "bot", Channel: "lark",
			Target: "oc_example_group", Text: "Must refuse",
			ReplyTo: "om_example_parent_1", ReplyInThread: false,
		})
		if err != nil || res.Outcome != connectorwire.OutboundOutcomeRefused {
			t.Fatalf("bot missing_scope + user %s -> %+v, err=%v, want refused", userMode, res, err)
		}
	}
	// (c) identity == "user" NEVER fails open on not_logged_in, expired, forbidden, or missing_scope!
	t.Setenv("LARKCLI_OUTBOUND_MGET_BOT", "")
	for _, tc := range []struct {
		mode        string
		wantOutcome connectorwire.OutboundOutcome
	}{
		{"not_logged_in", connectorwire.OutboundOutcomeUnavailable},
		{"expired", connectorwire.OutboundOutcomeUnavailable},
		{"forbidden", connectorwire.OutboundOutcomeRefused},
		{"missing_scope", connectorwire.OutboundOutcomeRefused},
		{"not_found", connectorwire.OutboundOutcomeRefused},
	} {
		t.Setenv("LARKCLI_OUTBOUND_MGET_USER", tc.mode)
		res, err := c.SendOutbound(enCtx, connectorwire.OutboundSend{
			RequestKey: "rk_user_fail_" + tc.mode, OptionKey: "user", Channel: "lark",
			Target: "oc_example_group", Text: "User must fail closed",
			ReplyTo: "om_example_parent_1", ReplyInThread: true,
		})
		if err != nil || res.Outcome != tc.wantOutcome {
			t.Fatalf("user mget=%s -> %+v, err=%v, want outcome=%s", tc.mode, res, err, tc.wantOutcome)
		}
	}
	afterLog, _ = os.ReadFile(logPath)
	delta = strings.TrimPrefix(string(afterLog), string(beforeLog))
	if strings.Contains(delta, "+messages-reply") || strings.Contains(delta, "+messages-send") {
		t.Fatalf("fail-closed mget cases invoked write CLI: %q", delta)
	}
	// (d) Bot-only missing-scope fallback succeeds ONLY when bot lacks scope AND user lacks read capability (not_logged_in / missing_scope).
	t.Setenv("LARKCLI_OUTBOUND_MGET_BOT", "missing_scope")
	for _, userMode := range []string{"not_logged_in", "missing_scope"} {
		t.Setenv("LARKCLI_OUTBOUND_MGET_USER", userMode)
		botOnlyRes, err := c.SendOutbound(context.Background(), connectorwire.OutboundSend{
			RequestKey: "rk_bot_only_" + userMode, OptionKey: "bot", Channel: "lark",
			Target: "oc_example_group", Text: "Bot only reply",
			ReplyTo: "om_example_parent_1", ReplyInThread: false,
		})
		if err != nil || botOnlyRes.Outcome != connectorwire.OutboundOutcomeSent {
			t.Fatalf("bot-only missing_scope + user %s -> %+v, err=%v, want sent", userMode, botOnlyRes, err)
		}
	}
	t.Setenv("LARKCLI_OUTBOUND_MGET_BOT", "")
	t.Setenv("LARKCLI_OUTBOUND_MGET_USER", "")
	t.Setenv("LARKCLI_OUTBOUND_MGET", "ok")

	// 15. Visibility-excluded chats make ZERO CLI calls in PrepareOutbound, disable options, and refuse in SendOutbound with ZERO writes.
	if err := c.SetManagedInboxVisibility([]string{"oc_example_excluded"}, false); err != nil {
		t.Fatal(err)
	}
	beforeLog, _ = os.ReadFile(logPath)
	exclPrep, err := c.PrepareOutbound(enCtx, connectorwire.OutboundPrepare{
		Channel: "lark", Target: "oc_example_excluded", Text: "hi",
	})
	if err != nil || len(exclPrep.Options) == 0 {
		t.Fatalf("excluded prepare = %+v, err=%v", exclPrep, err)
	}
	for _, opt := range exclPrep.Options {
		if !opt.Disabled || opt.UnavailableReason != i18n.T(i18n.En, "assistant-outbound.larkcli_chat_excluded") ||
			opt.ResolvedName != "" || opt.ChatScope != connectorwire.OutboundChatScopeUnknown {
			t.Fatalf("excluded prepare option = %+v", opt)
		}
	}
	afterLog, _ = os.ReadFile(logPath)
	if string(afterLog) != string(beforeLog) {
		t.Fatalf("explicitly excluded PrepareOutbound must make zero CLI calls: %q", strings.TrimPrefix(string(afterLog), string(beforeLog)))
	}
	beforeLog = afterLog
	exclSend, err := c.SendOutbound(enCtx, connectorwire.OutboundSend{
		RequestKey: "rk_excl_send", OptionKey: "bot", Channel: "lark",
		Target: "oc_example_excluded", Text: "Must refuse excluded",
	})
	if err != nil || exclSend.Outcome != connectorwire.OutboundOutcomeRefused ||
		exclSend.Reason != i18n.T(i18n.En, "assistant-outbound.larkcli_chat_excluded") {
		t.Fatalf("excluded send = %+v, err=%v, want refused excluded", exclSend, err)
	}
	afterLog, _ = os.ReadFile(logPath)
	if string(afterLog) != string(beforeLog) {
		t.Fatalf("excluded send invoked CLI: %q", strings.TrimPrefix(string(afterLog), string(beforeLog)))
	}
	if err := c.SetManagedInboxVisibility(nil, true); err != nil {
		t.Fatal(err)
	}
	exclDMSend, err := c.SendOutbound(enCtx, connectorwire.OutboundSend{
		RequestKey: "rk_excl_dm", OptionKey: "user", Channel: "lark",
		Target: "oc_example_owner_dm", Text: "Must refuse excluded DM",
	})
	if err != nil || exclDMSend.Outcome != connectorwire.OutboundOutcomeRefused {
		t.Fatalf("excluded DM send = %+v, err=%v, want refused", exclDMSend, err)
	}
}

func TestLarkCLIOutboundPrepareReplyVerificationAndPreview(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "outbound-reply-prep.log")
	bin := writeFakeOutboundCLI(t, logPath)
	t.Setenv("LARKCLI_OUTBOUND_AUTH", "send_as_user")
	r := adapter.New(adapter.Config{Bin: bin, Profile: "example", Timeout: 2 * time.Second})
	c := NewWithRunner(r)
	enCtx := i18n.With(context.Background(), i18n.En)

	// 1. Same-chat om_ reply_to verifies cleanly and extracts concise ReplyPreview.
	okPrep, err := c.PrepareOutbound(enCtx, connectorwire.OutboundPrepare{
		Channel: "larkcli",
		Target:  "oc_example_group",
		Text:    "Yes, shipping now.",
		ReplyTo: "om_example_parent_1",
	})
	if err != nil || !okPrep.Supported || len(okPrep.Options) != 2 {
		t.Fatalf("same-chat reply prepare = %+v, err=%v", okPrep, err)
	}
	if okPrep.Options[0].Disabled || okPrep.Options[1].Disabled {
		t.Fatalf("expected bot and user options enabled for same-chat reply: %+v", okPrep.Options)
	}
	if okPrep.ReplyPreview != "Example Peer: Can we ship today? Please confirm." {
		t.Fatalf("ReplyPreview = %q, want %q", okPrep.ReplyPreview, "Example Peer: Can we ship today? Please confirm.")
	}

	// 2. Cross-chat om_ reply_to disables all options with mismatch reason and clears ReplyPreview.
	mismatchPrep, err := c.PrepareOutbound(enCtx, connectorwire.OutboundPrepare{
		Channel: "larkcli",
		Target:  "oc_example_group",
		Text:    "Mismatch",
		ReplyTo: "om_example_other_chat",
	})
	if err != nil || len(mismatchPrep.Options) != 2 {
		t.Fatalf("mismatch prepare = %+v, err=%v", mismatchPrep, err)
	}
	for _, opt := range mismatchPrep.Options {
		if !opt.Disabled || opt.UnavailableReason != i18n.T(i18n.En, "assistant-outbound.larkcli_reply_target_mismatch") {
			t.Fatalf("mismatch option = %+v, want disabled mismatch", opt)
		}
	}
	if mismatchPrep.ReplyPreview != "" {
		t.Fatalf("mismatch leaked ReplyPreview: %q", mismatchPrep.ReplyPreview)
	}

	// 3. Missing om_ reply_to fails closed (all options disabled, empty ReplyPreview).
	missingPrep, err := c.PrepareOutbound(enCtx, connectorwire.OutboundPrepare{
		Channel: "larkcli",
		Target:  "oc_example_group",
		Text:    "Missing",
		ReplyTo: "om_example_missing",
	})
	if err != nil || len(missingPrep.Options) != 2 {
		t.Fatalf("missing prepare = %+v, err=%v", missingPrep, err)
	}
	for _, opt := range missingPrep.Options {
		if !opt.Disabled {
			t.Fatalf("missing reply option must be disabled: %+v", opt)
		}
	}
	if missingPrep.ReplyPreview != "" {
		t.Fatalf("missing leaked ReplyPreview: %q", missingPrep.ReplyPreview)
	}

	// 4. Bot-only missing_scope tolerance NEVER propagates to user option (confirmedSameChat stays false).
	t.Setenv("LARKCLI_OUTBOUND_MGET_BOT", "missing_scope")
	t.Setenv("LARKCLI_OUTBOUND_MGET_USER", "missing_scope")
	scopePrep, err := c.PrepareOutbound(enCtx, connectorwire.OutboundPrepare{
		Channel: "larkcli",
		Target:  "oc_example_group",
		Text:    "Scope check",
		ReplyTo: "om_example_parent_1",
	})
	if err != nil || len(scopePrep.Options) != 2 {
		t.Fatalf("scope prepare = %+v, err=%v", scopePrep, err)
	}
	if scopePrep.Options[0].Disabled {
		t.Fatalf("bot-only missing_scope fallback unexpectedly disabled bot option: %+v", scopePrep.Options[0])
	}
	if !scopePrep.Options[1].Disabled {
		t.Fatalf("user option must NOT inherit bot missing_scope fallback: %+v", scopePrep.Options[1])
	}
	if scopePrep.ReplyPreview != "" {
		t.Fatalf("unconfirmed scope fallback must not emit ReplyPreview: %q", scopePrep.ReplyPreview)
	}
	t.Setenv("LARKCLI_OUTBOUND_MGET_BOT", "")
	t.Setenv("LARKCLI_OUTBOUND_MGET_USER", "")

	// 5. Explicitly excluded chat with reply_to makes ZERO CLI calls and leaks ZERO preview.
	if err := c.SetManagedInboxVisibility([]string{"oc_example_excluded"}, false); err != nil {
		t.Fatal(err)
	}
	beforeLog, _ := os.ReadFile(logPath)
	exclPrep, err := c.PrepareOutbound(enCtx, connectorwire.OutboundPrepare{
		Channel: "larkcli",
		Target:  "oc_example_excluded",
		Text:    "Excluded reply",
		ReplyTo: "om_example_parent_1",
	})
	if err != nil || len(exclPrep.Options) == 0 {
		t.Fatalf("excluded reply prepare = %+v, err=%v", exclPrep, err)
	}
	if exclPrep.ReplyPreview != "" {
		t.Fatalf("excluded chat leaked ReplyPreview: %q", exclPrep.ReplyPreview)
	}
	afterLog, _ := os.ReadFile(logPath)
	if string(afterLog) != string(beforeLog) {
		t.Fatalf("excluded reply PrepareOutbound invoked CLI: %q", strings.TrimPrefix(string(afterLog), string(beforeLog)))
	}
}

func TestLarkCLIMessageChatReaderStrictFailClosed(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "message-chat.log")
	bin := writeFakeOutboundCLI(t, logPath)
	r := adapter.New(adapter.Config{Bin: bin, Profile: "example", Timeout: 2 * time.Second})
	c := NewWithRunner(r)

	if _, ok := connectorwire.MessageChatReaderOf(c); !ok {
		t.Fatal("larkcli connector must implement connectorwire.MessageChatReader")
	}

	// 1. Positive bot lookup resolves owning chat_id via MessageChatIDAs.
	chatID, found, err := c.MessageChat(context.Background(), "bot", "om_example_parent_1")
	if err != nil || !found || chatID != "oc_example_group" {
		t.Fatalf("bot lookup = (%q, %v, %v), want (oc_example_group, true, nil)", chatID, found, err)
	}

	// 2. Cross-chat message resolves its real owning chat_id (oc_example_other).
	otherChat, found, err := c.MessageChat(context.Background(), "bot", "om_example_other_chat")
	if err != nil || !found || otherChat != "oc_example_other" {
		t.Fatalf("cross-chat lookup = (%q, %v, %v), want (oc_example_other, true, nil)", otherChat, found, err)
	}

	// 3. Missing message fails closed (found=false).
	if cid, found, err := c.MessageChat(context.Background(), "bot", "om_example_missing"); err != nil || found || cid != "" {
		t.Fatalf("missing message = (%q, %v, %v), want empty/false", cid, found, err)
	}

	// 4. Invalid identity, non-om message ID, CLI flag injection, and nil runner fail closed with error.
	if _, _, err := c.MessageChat(context.Background(), "admin", "om_example_parent_1"); err == nil {
		t.Fatal("invalid identity accepted")
	}
	for _, badMsg := range []string{"", "7499991", "--flag", "om_", "om_bad id"} {
		if _, _, err := c.MessageChat(context.Background(), "bot", badMsg); err == nil {
			t.Fatalf("invalid message id %q accepted", badMsg)
		}
	}
	nilRunnerConn := NewWithRunner(nil)
	if _, _, err := nilRunnerConn.MessageChat(context.Background(), "bot", "om_example_parent_1"); err == nil {
		t.Fatal("nil runner accepted")
	}

	// 5. Bot missing_scope + user readable succeeds read-only; bot missing_scope + user unreadable STRICTLY FAILS CLOSED.
	t.Setenv("LARKCLI_OUTBOUND_MGET_BOT", "missing_scope")
	t.Setenv("LARKCLI_OUTBOUND_MGET_USER", "ok")
	if cid, found, err := c.MessageChat(context.Background(), "bot", "om_example_parent_1"); err != nil || !found || cid != "oc_example_group" {
		t.Fatalf("bot missing_scope + user ok = (%q, %v, %v), want oc_example_group", cid, found, err)
	}
	for _, userMode := range []string{"not_logged_in", "missing_scope", "expired", "forbidden"} {
		t.Setenv("LARKCLI_OUTBOUND_MGET_USER", userMode)
		if cid, found, err := c.MessageChat(context.Background(), "bot", "om_example_parent_1"); err == nil || found || cid != "" {
			t.Fatalf("bot missing_scope + user %s MUST fail closed, got (%q, %v, %v)", userMode, cid, found, err)
		}
	}
	t.Setenv("LARKCLI_OUTBOUND_MGET_BOT", "forbidden")
	t.Setenv("LARKCLI_OUTBOUND_MGET_USER", "ok")
	if cid, found, err := c.MessageChat(context.Background(), "bot", "om_example_parent_1"); err == nil || found || cid != "" {
		t.Fatalf("bot forbidden MUST fail closed without user fallback, got (%q, %v, %v)", cid, found, err)
	}
	t.Setenv("LARKCLI_OUTBOUND_MGET_BOT", "")
	t.Setenv("LARKCLI_OUTBOUND_MGET_USER", "")

	// 6. In-memory inboxThings hit returns chat_id with zero CLI calls, and visibility-excluded chats fail closed.
	c.inboxMu.Lock()
	c.inboxThings = map[string]connectorwire.InboxThing{
		"larkcli:chat:oc_example_mem": {
			Last: "om_example_mem_1",
			Kind: "group",
			Tags: []connectorwire.Tag{{Key: connectorwire.TagChat, Value: "oc_example_mem"}},
		},
	}
	c.inboxMu.Unlock()
	beforeLog, _ := os.ReadFile(logPath)
	if cid, found, err := c.MessageChat(context.Background(), "bot", "om_example_mem_1"); err != nil || !found || cid != "oc_example_mem" {
		t.Fatalf("in-memory lookup = (%q, %v, %v), want oc_example_mem", cid, found, err)
	}
	afterLog, _ := os.ReadFile(logPath)
	if string(afterLog) != string(beforeLog) {
		t.Fatalf("in-memory MessageChat hit invoked CLI: %q", strings.TrimPrefix(string(afterLog), string(beforeLog)))
	}

	if err := c.SetManagedInboxVisibility([]string{"oc_example_mem", "oc_example_group"}, false); err != nil {
		t.Fatal(err)
	}
	if cid, found, err := c.MessageChat(context.Background(), "bot", "om_example_mem_1"); err != nil || found || cid != "" {
		t.Fatalf("excluded in-memory chat leaked = (%q, %v, %v)", cid, found, err)
	}
	if cid, found, err := c.MessageChat(context.Background(), "bot", "om_example_parent_1"); err != nil || found || cid != "" {
		t.Fatalf("excluded CLI chat leaked = (%q, %v, %v)", cid, found, err)
	}

	// 7. DirectChats visibility exclusion blocks CLI lookups for bot_dm and owner_dm while allowing verified group chats.
	if err := c.SetManagedInboxVisibility(nil, true); err != nil {
		t.Fatal(err)
	}
	if cid, found, err := c.MessageChat(context.Background(), "bot", "om_example_bot_dm"); err != nil || found || cid != "" {
		t.Fatalf("DirectChats excluded bot_dm leaked = (%q, %v, %v)", cid, found, err)
	}
	if cid, found, err := c.MessageChat(context.Background(), "user", "om_example_owner_dm"); err != nil || found || cid != "" {
		t.Fatalf("DirectChats excluded user owner_dm leaked = (%q, %v, %v)", cid, found, err)
	}
	t.Setenv("LARKCLI_OUTBOUND_MGET_BOT", "missing_scope")
	t.Setenv("LARKCLI_OUTBOUND_MGET_USER", "ok")
	if cid, found, err := c.MessageChat(context.Background(), "bot", "om_example_owner_dm"); err != nil || found || cid != "" {
		t.Fatalf("DirectChats excluded bot->user fallback owner_dm leaked = (%q, %v, %v)", cid, found, err)
	}
	t.Setenv("LARKCLI_OUTBOUND_MGET_BOT", "")
	t.Setenv("LARKCLI_OUTBOUND_MGET_USER", "")
	if cid, found, err := c.MessageChat(context.Background(), "bot", "om_example_parent_1"); err != nil || !found || cid != "oc_example_group" {
		t.Fatalf("DirectChats excluded must still allow group lookup = (%q, %v, %v), want oc_example_group", cid, found, err)
	}

	// 8. Deterministic fail-closed scan of inboxThings when duplicate Last entries conflict or any match is excluded.
	if err := c.SetManagedInboxVisibility([]string{"oc_example_excluded_dup"}, false); err != nil {
		t.Fatal(err)
	}
	c.inboxMu.Lock()
	c.inboxThings = map[string]connectorwire.InboxThing{
		"larkcli:chat:oc_example_dup_a": {
			Last: "om_example_dup_conflict",
			Kind: "group",
			Tags: []connectorwire.Tag{{Key: connectorwire.TagChat, Value: "oc_example_dup_a"}},
		},
		"larkcli:chat:oc_example_dup_b": {
			Last: "om_example_dup_conflict",
			Kind: "group",
			Tags: []connectorwire.Tag{{Key: connectorwire.TagChat, Value: "oc_example_dup_b"}},
		},
		"larkcli:chat:oc_example_ok_dup": {
			Last: "om_example_dup_excl",
			Kind: "group",
			Tags: []connectorwire.Tag{{Key: connectorwire.TagChat, Value: "oc_example_ok_dup"}},
		},
		"larkcli:chat:oc_example_excluded_dup": {
			Last: "om_example_dup_excl",
			Kind: "group",
			Tags: []connectorwire.Tag{{Key: connectorwire.TagChat, Value: "oc_example_excluded_dup"}},
		},
		"larkcli:chat:oc_example_same_dup": {
			Last: "om_example_dup_same",
			Kind: "group",
			Tags: []connectorwire.Tag{{Key: connectorwire.TagChat, Value: "oc_example_same_dup"}},
		},
		"larkcli:chat:oc_example_same_dup:thread:omt_1": {
			Last: "om_example_dup_same",
			Kind: "group",
			Tags: []connectorwire.Tag{{Key: connectorwire.TagChat, Value: "oc_example_same_dup"}},
		},
	}
	c.inboxMu.Unlock()
	for i := 0; i < 16; i++ {
		if cid, found, err := c.MessageChat(context.Background(), "bot", "om_example_dup_conflict"); err != nil || found || cid != "" {
			t.Fatalf("conflicting duplicate inboxThings must fail closed (iter %d): (%q, %v, %v)", i, cid, found, err)
		}
		if cid, found, err := c.MessageChat(context.Background(), "bot", "om_example_dup_excl"); err != nil || found || cid != "" {
			t.Fatalf("partially excluded duplicate inboxThings must fail closed (iter %d): (%q, %v, %v)", i, cid, found, err)
		}
		if cid, found, err := c.MessageChat(context.Background(), "bot", "om_example_dup_same"); err != nil || !found || cid != "oc_example_same_dup" {
			t.Fatalf("same-chat duplicate inboxThings should succeed (iter %d): (%q, %v, %v)", i, cid, found, err)
		}
	}

	// 9. Under bot missing_scope + user not_logged_in, PrepareOutbound keeps bot enabled for manual cards,
	//    while MessageChat strictly fails closed so standing auto-sends never bypass verification.
	if err := c.SetManagedInboxVisibility(nil, false); err != nil {
		t.Fatal(err)
	}
	c.inboxMu.Lock()
	c.inboxThings = nil
	c.inboxMu.Unlock()
	t.Setenv("LARKCLI_OUTBOUND_MGET_BOT", "missing_scope")
	t.Setenv("LARKCLI_OUTBOUND_MGET_USER", "not_logged_in")
	prep, err := c.PrepareOutbound(context.Background(), connectorwire.OutboundPrepare{
		Channel: "larkcli", Target: "oc_example_group", Text: "Reply", ReplyTo: "om_example_parent_1", ReplyInThread: true,
	})
	if err != nil || len(prep.Options) == 0 || prep.Options[0].Disabled || prep.ReplyPreview != "" {
		t.Fatalf("bot-only missing_scope prepare = %+v, err=%v", prep, err)
	}
	if cid, found, err := c.MessageChat(context.Background(), "bot", "om_example_parent_1"); err == nil || found || cid != "" {
		t.Fatalf("bot missing_scope + user not_logged_in MessageChat MUST fail closed: (%q, %v, %v)", cid, found, err)
	}
}

func TestLarkCLIOutboundPrepareMentionDegradationHints(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "mentions-hint.log")
	bin := writeFakeOutboundCLI(t, logPath)
	t.Setenv("LARKCLI_OUTBOUND_AUTH", "send_as_user")
	r := adapter.New(adapter.Config{Bin: bin, Profile: "example", Timeout: 10 * time.Second})
	c := NewWithRunner(r)

	// 1. Numeric user_id emits localized plain-text hint on enabled options across all locales,
	//    while ou_ and all mentions produce NO degradation hint.
	for _, tc := range []struct {
		lang i18n.Lang
		want string
	}{
		{i18n.En, "Sent as plain text via lark-cli (no real mention): @Alice Chen."},
		{i18n.ZhHans, "通过 lark-cli 发送时，@Alice Chen 将作为纯文本发送（不会触发真实 @ 提醒）。"},
		{i18n.Ja, "lark-cli 経由で送信すると、@Alice Chen は通常テキストになります（メンション通知なし）。"},
	} {
		ctx := i18n.With(context.Background(), tc.lang)
		prep, err := c.PrepareOutbound(ctx, connectorwire.OutboundPrepare{
			Channel: "larkcli",
			Target:  "oc_example_group",
			Text:    "@Alice Chen @Bob please check",
			Mentions: []connectorwire.OutboundMention{
				{Ref: "7000000000000000001", Name: "Alice Chen"},
				{Ref: "ou_synthetic_bob", Name: "Bob"},
				{Ref: "all", Name: "All"},
			},
		})
		if err != nil || len(prep.Options) != 2 {
			t.Fatalf("lang=%s prepare = %+v, err=%v", tc.lang, prep, err)
		}
		for _, opt := range prep.Options {
			if opt.Disabled {
				t.Fatalf("lang=%s option unexpectedly disabled: %+v", tc.lang, opt)
			}
			if opt.Hint != tc.want {
				t.Fatalf("lang=%s option %s hint = %q, want %q", tc.lang, opt.OptionKey, opt.Hint, tc.want)
			}
		}

		// Native ou_/all only -> no degradation hint.
		cleanPrep, err := c.PrepareOutbound(ctx, connectorwire.OutboundPrepare{
			Channel: "larkcli",
			Target:  "oc_example_group",
			Text:    "@Bob @All please check",
			Mentions: []connectorwire.OutboundMention{
				{Ref: "ou_synthetic_bob", Name: "Bob"},
				{Ref: "all", Name: "All"},
			},
		})
		if err != nil {
			t.Fatalf("lang=%s clean prepare err = %v", tc.lang, err)
		}
		for _, opt := range cleanPrep.Options {
			if opt.Hint != "" {
				t.Fatalf("lang=%s ou_/all option unexpectedly had hint %q", tc.lang, opt.Hint)
			}
		}
	}

	// 2. Combines cleanly with cross-channel reply_as_new hint without overwriting it, and NEVER
	//    attaches a hint to disabled or excluded options.
	enCtx := i18n.With(context.Background(), i18n.En)
	combined, err := c.PrepareOutbound(enCtx, connectorwire.OutboundPrepare{
		Channel: "lark",
		Target:  "oc_example_group",
		Text:    "@Alice Chen check",
		ReplyTo: "700999888",
		Mentions: []connectorwire.OutboundMention{
			{Ref: "7000000000000000001", Name: "Alice Chen"},
		},
	})
	if err != nil || len(combined.Options) != 2 {
		t.Fatalf("combined prepare = %+v, err=%v", combined, err)
	}
	for _, opt := range combined.Options {
		if !strings.Contains(opt.Hint, "without quoting") || !strings.Contains(opt.Hint, "@Alice Chen") {
			t.Fatalf("combined hint lost one part: %q", opt.Hint)
		}
	}

	if err := c.SetManagedInboxVisibility([]string{"oc_example_excluded"}, false); err != nil {
		t.Fatal(err)
	}
	excl, err := c.PrepareOutbound(enCtx, connectorwire.OutboundPrepare{
		Channel: "larkcli",
		Target:  "oc_example_excluded",
		Text:    "@Alice Chen check",
		Mentions: []connectorwire.OutboundMention{
			{Ref: "7000000000000000001", Name: "Alice Chen"},
		},
	})
	if err != nil || len(excl.Options) == 0 {
		t.Fatalf("excluded prepare = %+v, err=%v", excl, err)
	}
	for _, opt := range excl.Options {
		if !opt.Disabled || opt.Hint != "" {
			t.Fatalf("excluded option must stay disabled with empty hint: %+v", opt)
		}
	}

	// 3. Whitespace-padded open_id/all refs are NOT treated as native <at> refs, and >80-rune names truncate with "…".
	if isLarkCLIAtTagRef(" ou_synthetic_1 ") || isLarkCLIAtTagRef(" all ") {
		t.Fatal("isLarkCLIAtTagRef must reject whitespace-padded refs")
	}
	longLabel := sanitizeLarkCLIMentionLabel(strings.Repeat("A", 85))
	if want := strings.Repeat("A", 80) + "…"; longLabel != want {
		t.Fatalf("sanitizeLarkCLIMentionLabel(>80 runes) = %q, want %q", longLabel, want)
	}
}

func TestLarkCLIOutboundAndInboxReplyCard2Rendering(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "outbound-card.log")
	bin := writeFakeOutboundCLI(t, logPath)
	c := NewWithRunner(adapter.New(adapter.Config{Bin: bin, Profile: "example", Timeout: 2 * time.Second}))

	structured := "@Alice Chen\n# Daily Summary\n\n**空数据边界：**当前全部通过\n- [Check PR](https://example.com/pr/1)" // i18n-ignore: CJK bold fixture
	mentions := []connectorwire.OutboundMention{{Ref: "ou_synthetic_alice", Name: "Alice Chen"}}

	// 1. Bot SendOutbound with structured Markdown renders Card JSON 2.0 with mention footer.
	res, err := c.SendOutbound(context.Background(), connectorwire.OutboundSend{
		Channel:    "larkcli",
		OptionKey:  "bot",
		Target:     "oc_example_group",
		Text:       structured,
		Mentions:   mentions,
		RequestKey: "req_card_send_1",
	})
	if err != nil || res.Outcome != connectorwire.OutboundOutcomeSent {
		t.Fatalf("SendOutbound(bot card) = (%+v, %v)", res, err)
	}

	// 2. Bot SendOutbound reply-in-thread with structured Markdown uses +messages-reply --msg-type interactive.
	res, err = c.SendOutbound(context.Background(), connectorwire.OutboundSend{
		Channel:       "larkcli",
		OptionKey:     "bot",
		Target:        "oc_example_group",
		ReplyTo:       "om_example_parent_1",
		ReplyInThread: true,
		Text:          structured,
		Mentions:      mentions,
		RequestKey:    "req_card_reply_1",
	})
	if err != nil || res.Outcome != connectorwire.OutboundOutcomeSent {
		t.Fatalf("SendOutbound(bot card reply) = (%+v, %v)", res, err)
	}

	// 3. User SendOutbound with identical structured Markdown stays plain text.
	res, err = c.SendOutbound(context.Background(), connectorwire.OutboundSend{
		Channel:    "larkcli",
		OptionKey:  "user",
		Target:     "oc_example_group",
		Text:       structured,
		Mentions:   mentions,
		RequestKey: "req_card_user_1",
	})
	if err != nil || res.Outcome != connectorwire.OutboundOutcomeSent {
		t.Fatalf("SendOutbound(user text) = (%+v, %v)", res, err)
	}

	// 4. Bot Inbox ReplyRef with structured Markdown renders Card JSON 2.0; plain chat stays text.
	if _, err := c.ReplyRef(context.Background(), connectorwire.InboxReply{
		Thread:   "larkcli:chat:oc_example_group:thread:omt_1",
		Last:     "om_example_parent_1",
		Text:     structured,
		ClientID: "cid_inbox_card_1",
		Mentions: []connectorwire.InboxMention{{ID: "ou_synthetic_alice", Name: "Alice Chen"}},
	}); err != nil {
		t.Fatalf("ReplyRef(bot card) err = %v", err)
	}
	if _, err := c.ReplyRef(context.Background(), connectorwire.InboxReply{
		Thread:   "larkcli:chat:oc_example_group:thread:omt_1",
		Last:     "om_example_parent_1",
		Text:     "Sounds good, thanks!",
		ClientID: "cid_inbox_plain_1",
	}); err != nil {
		t.Fatalf("ReplyRef(bot plain) err = %v", err)
	}

	// 5. Oversized structured Markdown (> 30,000 bytes) falls back cleanly to plain text in one send.
	oversized := "# Huge Report\n\n" + strings.Repeat("a", 31000)
	res, err = c.SendOutbound(context.Background(), connectorwire.OutboundSend{
		Channel:    "larkcli",
		OptionKey:  "bot",
		Target:     "oc_example_group",
		Text:       oversized,
		RequestKey: "req_card_over_1",
	})
	if err != nil || res.Outcome != connectorwire.OutboundOutcomeSent {
		t.Fatalf("SendOutbound(bot oversized) = (%+v, %v)", res, err)
	}

	// 6. Leading space-joined mentions before an H1 heading strip cleanly into the footer
	//    so H1 promotes to heading-2 even when followed only by plain prose.
	leadingSpaceH1 := "@Alice Chen @Bob # Weekly Digest\n\nPlease ask @Alice Chen to confirm."
	res, err = c.SendOutbound(context.Background(), connectorwire.OutboundSend{
		Channel:    "larkcli",
		OptionKey:  "bot",
		Target:     "oc_example_group",
		Text:       leadingSpaceH1,
		Mentions:   []connectorwire.OutboundMention{{Ref: "ou_synthetic_alice", Name: "Alice Chen"}, {Ref: "ou_synthetic_bob", Name: "Bob"}},
		RequestKey: "req_card_leading_space_h1",
	})
	if err != nil || res.Outcome != connectorwire.OutboundOutcomeSent {
		t.Fatalf("SendOutbound(bot leading space h1) = (%+v, %v)", res, err)
	}

	rawLog, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	logStr := string(rawLog)
	checks := []struct {
		name string
		want string
	}{
		{"bot send interactive", "+messages-send --chat-id oc_example_group --msg-type interactive --content "},
		{"bot send idempotency", "--idempotency-key req_card_send_1 --as bot"},
		{"bot reply interactive", "+messages-reply --message-id om_example_parent_1 --msg-type interactive --content "},
		{"bot reply idempotency", "--idempotency-key req_card_reply_1 --reply-in-thread --as bot"},
		{"user send plain text", "--idempotency-key req_card_user_1 --as user"},
		{"inbox reply interactive", "--idempotency-key cid_inbox_card_1 --reply-in-thread --as bot"},
		{"inbox reply plain text", `--msg-type text --content {"text":"Sounds good, thanks!"} --idempotency-key cid_inbox_plain_1`},
		{"oversized fallback text", "--idempotency-key req_card_over_1 --as bot"},
		{"heading promoted", `"content":"Daily Summary","tag":"markdown","text_size":"heading-2"`},
		{"cjk bold repaired", `**空数据边界**：当前全部通过`}, // i18n-ignore: CJK bold assertion
		{"footer mention bound", `<font color='grey'><at id=ou_synthetic_alice></at></font>`},
	}
	for _, chk := range checks {
		if !strings.Contains(logStr, chk.want) {
			t.Fatalf("log missing %s (%q):\n%s", chk.name, chk.want, logStr)
		}
	}
	// Verify user send and oversized send specifically used --msg-type text (not interactive).
	for _, line := range strings.Split(strings.TrimSpace(logStr), "\n") {
		if strings.Contains(line, "req_card_user_1") && !strings.Contains(line, "--msg-type text") {
			t.Fatalf("user send did not use text: %s", line)
		}
		if strings.Contains(line, "req_card_over_1") && !strings.Contains(line, "--msg-type text") {
			t.Fatalf("oversized bot send did not fall back to text: %s", line)
		}
		if strings.Contains(line, "cid_inbox_card_1") && !strings.Contains(line, "--msg-type interactive") {
			t.Fatalf("inbox structured reply did not use interactive: %s", line)
		}
		if strings.Contains(line, "req_card_leading_space_h1") {
			if !strings.Contains(line, "--msg-type interactive") ||
				!strings.Contains(line, `"content":"Weekly Digest","tag":"markdown","text_size":"heading-2"`) ||
				!strings.Contains(line, `"content":"Please ask @Alice Chen to confirm."`) ||
				!strings.Contains(line, `<font color='grey'><at id=ou_synthetic_alice></at> <at id=ou_synthetic_bob></at></font>`) {
				t.Fatalf("leading space H1 card rendering unexpected: %s", line)
			}
		}
	}
}

func countCLILogLines(t *testing.T, logPath, substr string) int {
	t.Helper()
	raw, err := os.ReadFile(logPath)
	if err != nil {
		if os.IsNotExist(err) {
			return 0
		}
		t.Fatal(err)
	}
	count := 0
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		if line != "" && strings.Contains(line, substr) {
			count++
		}
	}
	return count
}

func writeBarrierOutboundCLI(t *testing.T, logPath, readyDir, goDir string) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "fake-lark-barrier.sh")
	script := `#!/bin/sh
set -eu
printf '%s\n' "$*" >> "` + logPath + `"
if [ "${1:-}" = "--profile" ]; then
  shift 2
fi
if [ "${1:-}" = "auth" ] && [ "${2:-}" = "status" ]; then
  printf 'ready\n' > "` + readyDir + `/auth.fifo"
  IFS= read -r _ < "` + goDir + `/auth.fifo"
  printf '%s\n' '{"appId":"cli_example","brand":"feishu","identities":{"user":{"status":"ready","openId":"ou_example_owner","userName":"Example Owner","tokenStatus":"valid","scopes":["im:chat:read","im:message:readonly","im:message:send_as_user","im:chat.members:read"]}}}'
  exit 0
fi
if [ "${1:-}" = "im" ] && [ "${2:-}" = "chats" ] && [ "${3:-}" = "get" ]; then
  printf 'ready\n' > "` + readyDir + `/chat.fifo"
  IFS= read -r _ < "` + goDir + `/chat.fifo"
  printf '%s\n' '{"ok":true,"data":{"chat_id":"oc_example_group","name":"Example Team","chat_mode":"group","chat_type":"group"}}'
  exit 0
fi
if [ "${1:-}" = "im" ] && [ "${2:-}" = "+messages-mget" ]; then
  printf 'ready\n' > "` + readyDir + `/mget.fifo"
  IFS= read -r _ < "` + goDir + `/mget.fifo"
  printf '%s\n' '{"ok":true,"data":{"messages":[{"message_id":"om_example_parent_1","chat_id":"oc_example_group","msg_type":"text","sender":{"name":"Example Peer"},"content":"{\"text\":\"Can we ship today?\"}"}]}}'
  exit 0
fi
printf '%s\n' '{"ok":true,"data":{}}'
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin
}

func startFIFOBarrier(t *testing.T, names []string) (readyDir, goDir string, arrived <-chan string, release func(...string), cleanup func()) {
	t.Helper()
	dir := t.TempDir()
	readyDir = filepath.Join(dir, "ready")
	goDir = filepath.Join(dir, "go")
	if err := os.MkdirAll(readyDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(goDir, 0o700); err != nil {
		t.Fatal(err)
	}

	readyFiles := make(map[string]*os.File, len(names))
	goFiles := make(map[string]*os.File, len(names))
	closeAll := func() {
		for _, f := range readyFiles {
			_ = f.Close()
		}
		for _, f := range goFiles {
			_ = f.Close()
		}
	}
	for _, name := range names {
		rp := filepath.Join(readyDir, name+".fifo")
		gp := filepath.Join(goDir, name+".fifo")
		if err := makeThreadTestFIFO(rp); err != nil {
			closeAll()
			t.Fatal(err)
		}
		if err := makeThreadTestFIFO(gp); err != nil {
			closeAll()
			t.Fatal(err)
		}
		// Open both FIFOs synchronously with O_RDWR before launching readers or
		// returning: writes to readyF/goF never block even if a subprocess exits
		// early, and cleanup wakes every blocked Read without ENXIO races.
		rf, err := os.OpenFile(rp, os.O_RDWR, 0)
		if err != nil {
			closeAll()
			t.Fatal(err)
		}
		readyFiles[name] = rf
		gf, err := os.OpenFile(gp, os.O_RDWR, 0)
		if err != nil {
			closeAll()
			t.Fatal(err)
		}
		goFiles[name] = gf
	}

	arrCh := make(chan string, len(names))
	var readyWG sync.WaitGroup
	for _, name := range names {
		rf := readyFiles[name]
		readyWG.Add(1)
		go func(k string, f *os.File) {
			defer readyWG.Done()
			buf := make([]byte, 32)
			n, err := f.Read(buf)
			if err == nil && n > 0 && strings.HasPrefix(string(buf[:n]), "ready") {
				arrCh <- k
			}
		}(name, rf)
	}

	var (
		mu       sync.Mutex
		released = make(map[string]bool, len(names))
		closed   bool
	)
	release = func(targets ...string) {
		mu.Lock()
		defer mu.Unlock()
		if closed {
			return
		}
		if len(targets) == 0 {
			targets = names
		}
		for _, name := range targets {
			if released[name] {
				continue
			}
			if gf, ok := goFiles[name]; ok {
				released[name] = true
				_, _ = gf.WriteString("go\n")
			}
		}
	}

	var cleanupOnce sync.Once
	cleanup = func() {
		cleanupOnce.Do(func() {
			mu.Lock()
			if !closed {
				for _, name := range names {
					if !released[name] {
						released[name] = true
						_, _ = goFiles[name].WriteString("go\n")
					}
					_, _ = readyFiles[name].WriteString("abort\n")
				}
			}
			mu.Unlock()
			readyWG.Wait()
			mu.Lock()
			if !closed {
				closed = true
				closeAll()
			}
			mu.Unlock()
		})
	}
	t.Cleanup(cleanup)
	return readyDir, goDir, arrCh, release, cleanup
}

func TestLarkCLIOutboundPreparePreflightConcurrencyAndReuse(t *testing.T) {
	requirePOSIXThreadTest(t)

	logPath := filepath.Join(t.TempDir(), "barrier.log")
	names := []string{"chat", "auth", "mget"}
	readyDir, goDir, arrived, release, cleanup := startFIFOBarrier(t, names)
	bin := writeBarrierOutboundCLI(t, logPath, readyDir, goDir)

	r := adapter.New(adapter.Config{Bin: bin, Profile: "example", Timeout: 5 * time.Second})
	c := NewWithRunner(r)

	prepCtx, cancel := context.WithTimeout(i18n.With(context.Background(), i18n.En), 5*time.Second)
	defer cancel()

	type prepOutcome struct {
		res connectorwire.OutboundPrepareResult
		err error
	}
	done := make(chan prepOutcome, 1)
	go func() {
		res, err := c.PrepareOutbound(prepCtx, connectorwire.OutboundPrepare{
			Channel: "larkcli",
			Target:  "oc_example_group",
			Text:    "Shipping now.",
			ReplyTo: "om_example_parent_1",
		})
		done <- prepOutcome{res: res, err: err}
	}()

	// Deterministic 3-way concurrency proof: GetChatAs, AuthStatus, and MessageAs
	// MUST all enter simultaneously before any of them is released. Serial
	// execution would block on the first call's go FIFO and fail here.
	seen := map[string]bool{}
	deadline := time.After(4 * time.Second)
	for len(seen) < len(names) {
		select {
		case k := <-arrived:
			seen[k] = true
		case <-deadline:
			release()
			cancel()
			<-done
			_, _ = r.AuthStatus(context.Background())
			cleanup()
			t.Fatalf("preflight calls did not execute concurrently; arrived=%v want=%v", seen, names)
		}
	}

	release()
	out := <-done
	cleanup()

	if out.err != nil || !out.res.Supported || len(out.res.Options) != 2 {
		t.Fatalf("concurrent PrepareOutbound = %+v, err=%v", out.res, out.err)
	}
	for _, opt := range out.res.Options {
		if opt.Disabled {
			t.Fatalf("expected enabled option %s, got %+v", opt.OptionKey, opt)
		}
		if opt.ResolvedName != "Example Team" {
			t.Fatalf("option %s ResolvedName = %q, want Example Team", opt.OptionKey, opt.ResolvedName)
		}
	}
	if out.res.ReplyPreview != "Example Peer: Can we ship today?" {
		t.Fatalf("ReplyPreview = %q, want %q", out.res.ReplyPreview, "Example Peer: Can we ship today?")
	}
	// Prefetched MessageAs("bot") MUST be reused without spawning a second mget.
	if got := countCLILogLines(t, logPath, "+messages-mget"); got != 1 {
		t.Fatalf("+messages-mget invoked %d times, want 1", got)
	}
}

func TestLarkCLIOutboundPreparePreflightExclusionZeroLeakage(t *testing.T) {
	requirePOSIXThreadTest(t)
	enCtx := i18n.With(context.Background(), i18n.En)
	wantExcluded := i18n.T(i18n.En, "assistant-outbound.larkcli_chat_excluded")

	t.Run("direct-chats exclusion skips speculative mget and leaks zero metadata", func(t *testing.T) {
		logPath := filepath.Join(t.TempDir(), "excl-dm.log")
		bin := writeFakeOutboundCLI(t, logPath)
		t.Setenv("LARKCLI_OUTBOUND_AUTH", "send_as_user")
		r := adapter.New(adapter.Config{Bin: bin, Profile: "example", Timeout: 5 * time.Second})
		c := NewWithRunner(r)
		if err := c.SetManagedInboxVisibility(nil, true); err != nil {
			t.Fatal(err)
		}

		res, err := c.PrepareOutbound(enCtx, connectorwire.OutboundPrepare{
			Channel: "larkcli",
			Target:  "oc_example_bot_dm",
			Text:    "Private reply",
			ReplyTo: "om_example_bot_dm",
		})
		if err != nil || !res.Supported || len(res.Options) != 2 {
			t.Fatalf("direct-excluded prepare = %+v, err=%v", res, err)
		}
		if res.ReplyPreview != "" {
			t.Fatalf("direct-excluded chat leaked ReplyPreview: %q", res.ReplyPreview)
		}
		for _, opt := range res.Options {
			if !opt.Disabled || opt.UnavailableReason != wantExcluded ||
				opt.ResolvedName != "" || opt.Detail != "" || opt.Hint != "" ||
				opt.ChatScope != connectorwire.OutboundChatScopeUnknown {
				t.Fatalf("direct-excluded option leaked metadata: %+v", opt)
			}
		}
		if got := countCLILogLines(t, logPath, "+messages-mget"); got != 0 {
			t.Fatalf("direct-chats excluded DM invoked +messages-mget %d times, want 0", got)
		}
	})

	t.Run("concurrent TOCTOU exclusion cancels blocked MessageAs promptly and leaks zero metadata", func(t *testing.T) {
		logPath := filepath.Join(t.TempDir(), "excl-toctou-cancel.log")
		names := []string{"chat", "auth", "mget"}
		readyDir, goDir, arrived, release, cleanup := startFIFOBarrier(t, names)
		bin := writeBarrierOutboundCLI(t, logPath, readyDir, goDir)

		r := adapter.New(adapter.Config{Bin: bin, Profile: "example", Timeout: 5 * time.Second})
		c := NewWithRunner(r)

		prepCtx, cancel := context.WithTimeout(enCtx, 5*time.Second)
		defer cancel()

		type prepOutcome struct {
			res connectorwire.OutboundPrepareResult
			err error
		}
		done := make(chan prepOutcome, 1)
		go func() {
			res, err := c.PrepareOutbound(prepCtx, connectorwire.OutboundPrepare{
				Channel: "larkcli",
				Target:  "oc_example_group",
				Text:    "Sensitive reply",
				ReplyTo: "om_example_parent_1",
			})
			done <- prepOutcome{res: res, err: err}
		}()

		seen := map[string]bool{}
		deadline := time.After(4 * time.Second)
		for len(seen) < len(names) {
			select {
			case k := <-arrived:
				seen[k] = true
			case <-deadline:
				release()
				cancel()
				<-done
				_, _ = r.AuthStatus(context.Background())
				cleanup()
				t.Fatalf("TOCTOU preflight calls did not enter concurrently; arrived=%v", seen)
			}
		}

		// Exclude the target chat while GetChatAs and MessageAs are both in flight.
		if err := c.SetManagedInboxVisibility([]string{"oc_example_group"}, false); err != nil {
			release()
			cancel()
			<-done
			_, _ = r.AuthStatus(context.Background())
			cleanup()
			t.Fatal(err)
		}

		// Release ONLY chat and auth, keeping mget blocked on go/mget.fifo:
		// GetChatAs must observe the exclusion and cancel prefetchCtx promptly
		// so preflightWG.Wait() does not hang on the blocked MessageAs subprocess.
		release("chat", "auth")
		var out prepOutcome
		select {
		case out = <-done:
		case <-time.After(3 * time.Second):
			release()
			cancel()
			<-done
			_, _ = r.AuthStatus(context.Background())
			cleanup()
			t.Fatal("PrepareOutbound hung waiting on blocked MessageAs after TOCTOU exclusion")
		}
		release()
		cleanup()

		if out.err != nil || !out.res.Supported || len(out.res.Options) != 2 {
			t.Fatalf("TOCTOU-excluded prepare = %+v, err=%v", out.res, out.err)
		}
		if out.res.ReplyPreview != "" {
			t.Fatalf("TOCTOU-excluded chat leaked prefetched ReplyPreview: %q", out.res.ReplyPreview)
		}
		for _, opt := range out.res.Options {
			if !opt.Disabled || opt.UnavailableReason != wantExcluded ||
				opt.ResolvedName != "" || opt.Detail != "" || opt.Hint != "" ||
				opt.ChatScope != connectorwire.OutboundChatScopeUnknown {
				t.Fatalf("TOCTOU-excluded option leaked metadata: %+v", opt)
			}
		}
	})

	t.Run("concurrent TOCTOU exclusion discards already-completed prefetched preview and metadata", func(t *testing.T) {
		logPath := filepath.Join(t.TempDir(), "excl-toctou-completed.log")
		names := []string{"chat", "auth", "mget"}
		readyDir, goDir, arrived, release, cleanup := startFIFOBarrier(t, names)
		bin := writeBarrierOutboundCLI(t, logPath, readyDir, goDir)

		r := adapter.New(adapter.Config{Bin: bin, Profile: "example", Timeout: 5 * time.Second})
		c := NewWithRunner(r)

		prepCtx, cancel := context.WithTimeout(enCtx, 5*time.Second)
		defer cancel()

		type prepOutcome struct {
			res connectorwire.OutboundPrepareResult
			err error
		}
		done := make(chan prepOutcome, 1)
		go func() {
			res, err := c.PrepareOutbound(prepCtx, connectorwire.OutboundPrepare{
				Channel: "larkcli",
				Target:  "oc_example_group",
				Text:    "Sensitive reply",
				ReplyTo: "om_example_parent_1",
			})
			done <- prepOutcome{res: res, err: err}
		}()

		seen := map[string]bool{}
		deadline := time.After(4 * time.Second)
		for len(seen) < len(names) {
			select {
			case k := <-arrived:
				seen[k] = true
			case <-deadline:
				release()
				cancel()
				<-done
				_, _ = r.AuthStatus(context.Background())
				cleanup()
				t.Fatalf("TOCTOU preflight calls did not enter concurrently; arrived=%v", seen)
			}
		}

		// Let MessageAs finish first so it populates botReplyPrefetch with real preview
		// content, then exclude the chat before releasing GetChatAs and AuthStatus.
		release("mget")
		if err := c.SetManagedInboxVisibility([]string{"oc_example_group"}, false); err != nil {
			release()
			cancel()
			<-done
			_, _ = r.AuthStatus(context.Background())
			cleanup()
			t.Fatal(err)
		}
		release("chat", "auth")
		out := <-done
		cleanup()

		if out.err != nil || !out.res.Supported || len(out.res.Options) != 2 {
			t.Fatalf("TOCTOU-excluded prepare = %+v, err=%v", out.res, out.err)
		}
		if out.res.ReplyPreview != "" {
			t.Fatalf("TOCTOU-excluded chat leaked completed ReplyPreview: %q", out.res.ReplyPreview)
		}
		for _, opt := range out.res.Options {
			if !opt.Disabled || opt.UnavailableReason != wantExcluded ||
				opt.ResolvedName != "" || opt.Detail != "" || opt.Hint != "" ||
				opt.ChatScope != connectorwire.OutboundChatScopeUnknown {
				t.Fatalf("TOCTOU-excluded option leaked metadata: %+v", opt)
			}
		}
	})
}

func TestLarkCLIOutboundPreparePreflightCacheHitSkipsMessagePrefetch(t *testing.T) {
	requirePOSIXThreadTest(t)
	logPath := filepath.Join(t.TempDir(), "cache-hit.log")
	bin := writeFakeOutboundCLI(t, logPath)
	t.Setenv("LARKCLI_OUTBOUND_AUTH", "send_as_user")
	r := adapter.New(adapter.Config{Bin: bin, Profile: "example", Timeout: 5 * time.Second})
	c := NewWithRunner(r)
	enCtx := i18n.With(context.Background(), i18n.En)

	c.inboxMu.Lock()
	c.inboxThings = map[string]connectorwire.InboxThing{
		"larkcli:chat:oc_example_group": {
			Last:    "om_example_cached_1",
			Sender:  "Cached Peer",
			Preview: "Already in memory",
			Kind:    "group",
			Tags:    []connectorwire.Tag{{Key: connectorwire.TagChat, Value: "oc_example_group"}},
		},
		"larkcli:chat:oc_example_other": {
			Last:    "om_example_cached_other",
			Sender:  "Other Peer",
			Preview: "Wrong chat",
			Kind:    "group",
			Tags:    []connectorwire.Tag{{Key: connectorwire.TagChat, Value: "oc_example_other"}},
		},
	}
	c.inboxMu.Unlock()

	res, err := c.PrepareOutbound(enCtx, connectorwire.OutboundPrepare{
		Channel: "larkcli",
		Target:  "oc_example_group",
		Text:    "Replying to cached message",
		ReplyTo: "om_example_cached_1",
	})
	if err != nil || !res.Supported || len(res.Options) != 2 {
		t.Fatalf("cache-hit prepare = %+v, err=%v", res, err)
	}
	for _, opt := range res.Options {
		if opt.Disabled {
			t.Fatalf("cache-hit option unexpectedly disabled: %+v", opt)
		}
	}
	if res.ReplyPreview != "Cached Peer: Already in memory" {
		t.Fatalf("cache-hit ReplyPreview = %q, want %q", res.ReplyPreview, "Cached Peer: Already in memory")
	}
	if got := countCLILogLines(t, logPath, "+messages-mget"); got != 0 {
		t.Fatalf("cache-hit PrepareOutbound invoked +messages-mget %d times, want 0", got)
	}

	// Cross-chat cache hit must still disable options with zero +messages-mget calls.
	mismatch, err := c.PrepareOutbound(enCtx, connectorwire.OutboundPrepare{
		Channel: "larkcli",
		Target:  "oc_example_group",
		Text:    "Wrong chat cached reply",
		ReplyTo: "om_example_cached_other",
	})
	if err != nil || len(mismatch.Options) != 2 {
		t.Fatalf("cache-hit mismatch prepare = %+v, err=%v", mismatch, err)
	}
	for _, opt := range mismatch.Options {
		if !opt.Disabled || opt.UnavailableReason != i18n.T(i18n.En, "assistant-outbound.larkcli_reply_target_mismatch") {
			t.Fatalf("cache-hit mismatch option = %+v", opt)
		}
	}
	if mismatch.ReplyPreview != "" {
		t.Fatalf("cache-hit mismatch leaked ReplyPreview: %q", mismatch.ReplyPreview)
	}
	if got := countCLILogLines(t, logPath, "+messages-mget"); got != 0 {
		t.Fatalf("cache-hit mismatch invoked +messages-mget %d times, want 0", got)
	}
}

func TestLarkCLIOutboundPreparePreflightBotErrorScopeFallbackAndCrossChatParity(t *testing.T) {
	requirePOSIXThreadTest(t)
	enCtx := i18n.With(context.Background(), i18n.En)

	t.Run("bot error preserves user fallback and reply verification", func(t *testing.T) {
		logPath := filepath.Join(t.TempDir(), "bot-err.log")
		bin := writeFakeOutboundCLI(t, logPath)
		t.Setenv("LARKCLI_OUTBOUND_AUTH", "send_as_user")
		r := adapter.New(adapter.Config{Bin: bin, Profile: "example", Timeout: 5 * time.Second})
		c := NewWithRunner(r)

		res, err := c.PrepareOutbound(enCtx, connectorwire.OutboundPrepare{
			Channel: "larkcli",
			Target:  "oc_example_owner_dm",
			Text:    "Reply in owner DM",
			ReplyTo: "om_example_owner_dm",
		})
		if err != nil || !res.Supported || len(res.Options) != 2 {
			t.Fatalf("owner dm reply prepare = %+v, err=%v", res, err)
		}
		if botOpt := res.Options[0]; !botOpt.Disabled || botOpt.ChatScope != connectorwire.OutboundChatScopeOwnerDM ||
			botOpt.UnavailableReason != i18n.T(i18n.En, "assistant-outbound.bot_not_in_dm") {
			t.Fatalf("bot option = %+v, want disabled bot_not_in_dm", botOpt)
		}
		if userOpt := res.Options[1]; userOpt.Disabled || userOpt.ChatScope != connectorwire.OutboundChatScopeOwnerDM {
			t.Fatalf("user option = %+v, want enabled owner_dm", userOpt)
		}
		if res.ReplyPreview != "Example Peer: Owner DM msg" {
			t.Fatalf("ReplyPreview = %q, want %q", res.ReplyPreview, "Example Peer: Owner DM msg")
		}
	})

	t.Run("bot missing_scope falls back to user once and caches user outcome", func(t *testing.T) {
		logPath := filepath.Join(t.TempDir(), "scope-fallback.log")
		bin := writeFakeOutboundCLI(t, logPath)
		t.Setenv("LARKCLI_OUTBOUND_AUTH", "send_as_user")
		t.Setenv("LARKCLI_OUTBOUND_MGET_BOT", "missing_scope")
		t.Setenv("LARKCLI_OUTBOUND_MGET_USER", "ok")
		r := adapter.New(adapter.Config{Bin: bin, Profile: "example", Timeout: 5 * time.Second})
		c := NewWithRunner(r)

		okRes, err := c.PrepareOutbound(enCtx, connectorwire.OutboundPrepare{
			Channel: "larkcli",
			Target:  "oc_example_group",
			Text:    "Scope fallback ok",
			ReplyTo: "om_example_parent_1",
		})
		if err != nil || len(okRes.Options) != 2 || okRes.Options[0].Disabled || okRes.Options[1].Disabled {
			t.Fatalf("scope fallback ok prepare = %+v, err=%v", okRes, err)
		}
		if okRes.ReplyPreview != "Example Peer: Can we ship today? Please confirm." {
			t.Fatalf("scope fallback ok ReplyPreview = %q", okRes.ReplyPreview)
		}
		if got := countCLILogLines(t, logPath, "+messages-mget"); got != 2 {
			t.Fatalf("scope fallback ok invoked +messages-mget %d times, want 2 (1 bot + 1 user)", got)
		}

		// When user also lacks scope: bot stays enabled, user fails closed, and user mget is not duplicated.
		logPath2 := filepath.Join(t.TempDir(), "scope-both-missing.log")
		bin2 := writeFakeOutboundCLI(t, logPath2)
		t.Setenv("LARKCLI_OUTBOUND_MGET_USER", "missing_scope")
		r2 := adapter.New(adapter.Config{Bin: bin2, Profile: "example", Timeout: 5 * time.Second})
		c2 := NewWithRunner(r2)

		bothRes, err := c2.PrepareOutbound(enCtx, connectorwire.OutboundPrepare{
			Channel: "larkcli",
			Target:  "oc_example_group",
			Text:    "Both missing scope",
			ReplyTo: "om_example_parent_1",
		})
		if err != nil || len(bothRes.Options) != 2 {
			t.Fatalf("both missing scope prepare = %+v, err=%v", bothRes, err)
		}
		if bothRes.Options[0].Disabled {
			t.Fatalf("bot option unexpectedly disabled: %+v", bothRes.Options[0])
		}
		if !bothRes.Options[1].Disabled || bothRes.Options[1].UnavailableReason != i18n.T(i18n.En, "assistant-outbound.larkcli_missing_permission") {
			t.Fatalf("user option = %+v, want disabled missing_permission", bothRes.Options[1])
		}
		if bothRes.ReplyPreview != "" {
			t.Fatalf("unconfirmed scope fallback leaked ReplyPreview: %q", bothRes.ReplyPreview)
		}
		if got := countCLILogLines(t, logPath2, "+messages-mget"); got != 2 {
			t.Fatalf("both missing scope invoked +messages-mget %d times, want 2 (1 bot + 1 reused user)", got)
		}
	})

	t.Run("cross-chat mismatch reuses prefetched bot mget without duplicate call", func(t *testing.T) {
		logPath := filepath.Join(t.TempDir(), "cross-chat.log")
		bin := writeFakeOutboundCLI(t, logPath)
		t.Setenv("LARKCLI_OUTBOUND_AUTH", "send_as_user")
		r := adapter.New(adapter.Config{Bin: bin, Profile: "example", Timeout: 5 * time.Second})
		c := NewWithRunner(r)

		res, err := c.PrepareOutbound(enCtx, connectorwire.OutboundPrepare{
			Channel: "larkcli",
			Target:  "oc_example_group",
			Text:    "Cross-chat mismatch",
			ReplyTo: "om_example_other_chat",
		})
		if err != nil || len(res.Options) != 2 {
			t.Fatalf("cross-chat prepare = %+v, err=%v", res, err)
		}
		for _, opt := range res.Options {
			if !opt.Disabled || opt.UnavailableReason != i18n.T(i18n.En, "assistant-outbound.larkcli_reply_target_mismatch") {
				t.Fatalf("cross-chat option = %+v, want disabled mismatch", opt)
			}
		}
		if res.ReplyPreview != "" {
			t.Fatalf("cross-chat mismatch leaked ReplyPreview: %q", res.ReplyPreview)
		}
		if got := countCLILogLines(t, logPath, "+messages-mget"); got != 2 {
			t.Fatalf("cross-chat mismatch invoked +messages-mget %d times, want 2 (1 prefetched bot + 1 user)", got)
		}
	})
}

func TestLarkCLIOutboundPrepareChatMembersTimeoutAndErrorDegradation(t *testing.T) {
	requirePOSIXThreadTest(t)
	enCtx := i18n.With(context.Background(), i18n.En)

	t.Run("slow ChatMembers degrades mention hints cleanly without disabling options or failing prepare", func(t *testing.T) {

		prevTimeout := prepareChatMembersTimeout
		prepareChatMembersTimeout = 150 * time.Millisecond
		t.Cleanup(func() { prepareChatMembersTimeout = prevTimeout })

		dir := t.TempDir()
		logPath := filepath.Join(dir, "members-slow.log")
		names := []string{"bot", "user"}
		readyDir, goDir, arrived, release, cleanup := startFIFOBarrier(t, names)

		bin := filepath.Join(dir, "fake-lark-slow-members.sh")
		script := `#!/bin/sh
set -eu
printf '%s\n' "$*" >> "` + logPath + `"
if [ "${1:-}" = "--profile" ]; then
  shift 2
fi
if [ "${1:-}" = "auth" ] && [ "${2:-}" = "status" ]; then
  printf '%s\n' '{"appId":"cli_example","brand":"feishu","identities":{"user":{"status":"ready","openId":"ou_example_owner","userName":"Example Owner","tokenStatus":"valid","scopes":["im:chat:read","im:message:readonly","im:message:send_as_user","im:chat.members:read"]}}}'
  exit 0
fi
if [ "${1:-}" = "im" ] && [ "${2:-}" = "chats" ] && [ "${3:-}" = "get" ]; then
  printf '%s\n' '{"ok":true,"data":{"chat_id":"oc_example_group","name":"Example Team","chat_mode":"group","chat_type":"group"}}'
  exit 0
fi
if [ "${1:-}" = "im" ] && [ "${2:-}" = "+chat-members-list" ]; then
  ident=""
  prev=""
  for arg in "$@"; do
    if [ "$prev" = "--as" ]; then ident="$arg"; fi
    prev="$arg"
  done
  printf 'ready\n' > "` + readyDir + `/${ident}.fifo"
  IFS= read -r _ < "` + goDir + `/${ident}.fifo"
  printf '%s\n' '{"ok":true,"data":{"chat_id":"oc_example_group","users":[{"member_id":"ou_synthetic_alice","name":"Alice Chen"}],"bots":[],"user_total":1,"bot_total":0,"has_more":false}}'
  exit 0
fi
printf '%s\n' '{"ok":true,"data":{}}'
`
		if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}

		r := adapter.New(adapter.Config{Bin: bin, Profile: "example", Timeout: 5 * time.Second})
		c := NewWithRunner(r)

		prepCtx, cancel := context.WithTimeout(enCtx, 4*time.Second)
		defer cancel()

		// Intentionally do NOT release go/*.fifo before calling PrepareOutbound:
		// ListChatMembersAs must hit prepareChatMembersTimeout and degrade cleanly.
		res, err := c.PrepareOutbound(prepCtx, connectorwire.OutboundPrepare{
			Channel: "larkcli",
			Target:  "oc_example_group",
			Text:    "@Alice Chen please review",
			Mentions: []connectorwire.OutboundMention{
				{Ref: "7000000000000000001", Name: "Alice Chen"},
			},
		})
		// Wait for both detached singleflight subprocesses to reach ready, then
		// release and join them before evaluating assertions so zero subprocesses
		// outlive TempDir cleanup even on failure.
		seen := map[string]bool{}
		waitDeadline := time.After(4 * time.Second)
		for len(seen) < len(names) {
			select {
			case k := <-arrived:
				seen[k] = true
			case <-waitDeadline:
				release()
				for _, ident := range names {
					_, _ = r.ListChatMembersAs(context.Background(), ident, "oc_example_group")
				}
				cleanup()
				t.Fatalf("timed out waiting for detached ChatMembers calls; arrived=%v", seen)
			}
		}
		release()
		for _, ident := range names {
			if _, joinErr := r.ListChatMembersAs(context.Background(), ident, "oc_example_group"); joinErr != nil {
				cleanup()
				t.Fatalf("joining detached ListChatMembersAs(%s) err = %v", ident, joinErr)
			}
		}
		cleanup()

		if err != nil || !res.Supported || len(res.Options) != 2 {
			t.Fatalf("slow ChatMembers prepare = %+v, err=%v", res, err)
		}
		if prepCtx.Err() != nil {
			t.Fatalf("slow ChatMembers exhausted parent prepare context: %v", prepCtx.Err())
		}
		for _, opt := range res.Options {
			if opt.Disabled {
				t.Fatalf("slow ChatMembers unexpectedly disabled option %s: %+v", opt.OptionKey, opt)
			}
			if !strings.Contains(opt.Hint, "@Alice Chen") {
				t.Fatalf("slow ChatMembers option %s missing degraded mention hint: %q", opt.OptionKey, opt.Hint)
			}
		}
	})

	t.Run("failing ChatMembers degrades mention hints cleanly without disabling options", func(t *testing.T) {
		dir := t.TempDir()
		logPath := filepath.Join(dir, "members-err.log")
		bin := filepath.Join(dir, "fake-lark-err-members.sh")
		script := `#!/bin/sh
set -eu
printf '%s\n' "$*" >> "` + logPath + `"
if [ "${1:-}" = "--profile" ]; then
  shift 2
fi
if [ "${1:-}" = "auth" ] && [ "${2:-}" = "status" ]; then
  printf '%s\n' '{"appId":"cli_example","brand":"feishu","identities":{"user":{"status":"ready","openId":"ou_example_owner","userName":"Example Owner","tokenStatus":"valid","scopes":["im:chat:read","im:message:readonly","im:message:send_as_user"]}}}'
  exit 0
fi
if [ "${1:-}" = "im" ] && [ "${2:-}" = "chats" ] && [ "${3:-}" = "get" ]; then
  printf '%s\n' '{"ok":true,"data":{"chat_id":"oc_example_group","name":"Example Team","chat_mode":"group","chat_type":"group"}}'
  exit 0
fi
if [ "${1:-}" = "im" ] && [ "${2:-}" = "+chat-members-list" ]; then
  printf '%s\n' '{"error":{"type":"rate_limit","subtype":"rate_limited","message":"too many requests"}}' >&2
  exit 4
fi
printf '%s\n' '{"ok":true,"data":{}}'
`
		if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		r := adapter.New(adapter.Config{Bin: bin, Profile: "example", Timeout: 5 * time.Second})
		c := NewWithRunner(r)

		res, err := c.PrepareOutbound(enCtx, connectorwire.OutboundPrepare{
			Channel: "larkcli",
			Target:  "oc_example_group",
			Text:    "@Alice Chen please review",
			Mentions: []connectorwire.OutboundMention{
				{Ref: "7000000000000000001", Name: "Alice Chen"},
			},
		})
		if err != nil || !res.Supported || len(res.Options) != 2 {
			t.Fatalf("erroring ChatMembers prepare = %+v, err=%v", res, err)
		}
		for _, opt := range res.Options {
			if opt.Disabled {
				t.Fatalf("erroring ChatMembers unexpectedly disabled option %s: %+v", opt.OptionKey, opt)
			}
			if !strings.Contains(opt.Hint, "@Alice Chen") {
				t.Fatalf("erroring ChatMembers option %s missing degraded mention hint: %q", opt.OptionKey, opt.Hint)
			}
		}

		// Without mentions, PrepareOutbound skips ChatMembers completely.
		before := countCLILogLines(t, logPath, "+chat-members-list")
		noMentionRes, err := c.PrepareOutbound(enCtx, connectorwire.OutboundPrepare{
			Channel: "larkcli",
			Target:  "oc_example_group",
			Text:    "Plain update",
		})
		if err != nil || len(noMentionRes.Options) != 2 {
			t.Fatalf("no-mention prepare = %+v, err=%v", noMentionRes, err)
		}
		if after := countCLILogLines(t, logPath, "+chat-members-list"); after != before {
			t.Fatalf("no-mention PrepareOutbound unexpectedly invoked +chat-members-list (%d -> %d)", before, after)
		}
	})
}

func TestLarkCLIOutboundPrepareRedactedStubBotDMAndCacheInvalidation(t *testing.T) {
	requirePOSIXThreadTest(t)
	dir := t.TempDir()
	logPath := filepath.Join(dir, "stub-outbound.log")
	joinFlag := filepath.Join(dir, "joined")
	sendFailFlag := filepath.Join(dir, "send_fail")
	replyMgetFailFlag := filepath.Join(dir, "reply_mget_fail")
	inboxReplyFailFlag := filepath.Join(dir, "inbox_reply_fail")
	bin := filepath.Join(dir, "fake-lark-stub-outbound.sh")
	script := `#!/bin/sh
set -eu
printf '%s\n' "$*" >> "` + logPath + `"
if [ "${1:-}" = "--profile" ]; then
  shift 2
fi
if [ "${1:-}" = "auth" ] && [ "${2:-}" = "status" ]; then
  case "${LARKCLI_STUB_AUTH_SCOPES:-default}" in
    chat_readonly)
      printf '%s\n' '{"appId":"cli_test_app_1","brand":"feishu","identities":{"user":{"status":"ready","openId":"ou_test_owner_1","userName":"Test Owner","tokenStatus":"valid","scopes":["im:chat:readonly","im:message:readonly","im:message:send_as_user"]}}}'
      ;;
    *)
      printf '%s\n' '{"appId":"cli_test_app_1","brand":"feishu","identities":{"user":{"status":"ready","openId":"ou_test_owner_1","userName":"Test Owner","tokenStatus":"valid","scopes":["im:chat:read","im:message:readonly","im:message:send_as_user","im:chat.members:read"]}}}'
      ;;
  esac
  exit 0
fi
if [ "${1:-}" = "api" ] && [ "${2:-}" = "GET" ] && [ "${3:-}" = "/open-apis/bot/v3/info" ]; then
  printf '%s\n' '{"ok":true,"data":{"bot":{"open_id":"ou_test_bot_1"}}}'
  exit 0
fi
if [ "${1:-}" = "im" ] && [ "${2:-}" = "chats" ] && [ "${3:-}" = "get" ]; then
  chat=""
  ident=""
  prev=""
  for arg in "$@"; do
    case "$arg" in
      --chat-id=*) chat="${arg#--chat-id=}" ;;
    esac
    if [ "$prev" = "--chat-id" ]; then chat="$arg"; fi
    if [ "$prev" = "--as" ]; then ident="$arg"; fi
    prev="$arg"
  done
  case "$ident:$chat" in
    bot:oc_test_stub_private|bot:oc_test_stub_public|bot:oc_test_stub_topic|bot:oc_test_stub_owner_dm)
      printf '%s\n' '{"ok":true,"data":{"agent_count":"0","avatar":"https://example.invalid/a.png","bot_count":"0","chat_status":"normal","i18n_names":{"en_us":"","ja_jp":"","zh_cn":""},"name":"Redacted Stub Name","user_count":"0"}}'
      ;;
    user:oc_test_stub_private)
      printf '%s\n' '{"ok":true,"data":{"chat_id":"oc_test_stub_private","name":"Private Eng Group","chat_mode":"group","chat_type":"private","owner_id":"ou_test_owner_1","bot_count":"0","user_count":"6"}}'
      ;;
    user:oc_test_stub_public)
      printf '%s\n' '{"ok":true,"data":{"chat_id":"oc_test_stub_public","name":"Public Release Group","chat_mode":"group","chat_type":"public","owner_id":"ou_test_owner_1","bot_count":"0","user_count":"20"}}'
      ;;
    user:oc_test_stub_topic)
      printf '%s\n' '{"ok":true,"data":{"chat_id":"oc_test_stub_topic","name":"Topic Forum","chat_mode":"topic","chat_type":"private","owner_id":"ou_test_owner_1","bot_count":"0","user_count":"9"}}'
      ;;
    user:oc_test_stub_owner_dm)
      printf '%s\n' '{"ok":true,"data":{"chat_id":"oc_test_stub_owner_dm","name":"Peer User","chat_mode":"p2p","chat_type":"p2p"}}'
      ;;
    bot:oc_test_bot_dm_1|user:oc_test_bot_dm_1)
      printf '%s\n' '{"ok":true,"data":{"avatar":"","bot_count":"0","chat_mode":"p2p","chat_status":"normal","chat_type":"private","description":"","external":false,"name":"","owner_id":"","user_count":"0"}}'
      ;;
    bot:oc_test_bot_dm_2|user:oc_test_bot_dm_2)
      printf '%s\n' '{"ok":true,"data":{"chat_id":"oc_test_bot_dm_2","chat_type":"p2p","name":"Direct Bot","bot_count":"0","user_count":"0"}}'
      ;;
    bot:oc_test_joined_group|user:oc_test_joined_group)
      printf '%s\n' '{"ok":true,"data":{"chat_id":"oc_test_joined_group","name":"Bot Member Group","chat_mode":"group","chat_type":"private","owner_id":"ou_test_owner_1","bot_count":"1","user_count":"4","chat_status":"normal"}}'
      ;;
    bot:oc_test_public_other_bots|user:oc_test_public_other_bots)
      printf '%s\n' '{"ok":true,"data":{"chat_id":"oc_test_public_other_bots","name":"Public With Other Bots","chat_mode":"group","chat_type":"public","owner_id":"ou_test_owner_1","bot_count":"2","user_count":"10","chat_status":"normal"}}'
      ;;
    bot:oc_test_public_our_bot|user:oc_test_public_our_bot)
      printf '%s\n' '{"ok":true,"data":{"chat_id":"oc_test_public_our_bot","name":"Public With Our Bot","chat_mode":"group","chat_type":"public","owner_id":"ou_test_owner_1","bot_count":"2","user_count":"10","chat_status":"normal"}}'
      ;;
    bot:oc_test_public_bots_err|user:oc_test_public_bots_err)
      printf '%s\n' '{"ok":true,"data":{"chat_id":"oc_test_public_bots_err","name":"Public Bots Err","chat_mode":"group","chat_type":"public","owner_id":"ou_test_owner_1","bot_count":"1","user_count":"5","chat_status":"normal"}}'
      ;;
    bot:oc_test_invite_flow)
      if [ -f "` + joinFlag + `" ]; then
        printf '%s\n' '{"ok":true,"data":{"chat_id":"oc_test_invite_flow","name":"Invited Group","chat_mode":"group","chat_type":"private","owner_id":"ou_test_owner_1","bot_count":"1","user_count":"3","chat_status":"normal"}}'
      else
        printf '%s\n' '{"ok":true,"data":{"agent_count":"0","avatar":"","bot_count":"0","chat_status":"normal","i18n_names":{},"name":"Invited Group","user_count":"0"}}'
      fi
      ;;
    user:oc_test_invite_flow)
      printf '%s\n' '{"ok":true,"data":{"chat_id":"oc_test_invite_flow","name":"Invited Group","chat_mode":"group","chat_type":"private","owner_id":"ou_test_owner_1","bot_count":"0","user_count":"3"}}'
      ;;
    bot:oc_test_kicked_group)
      if [ -f "` + sendFailFlag + `" ]; then
        printf '%s\n' '{"ok":true,"data":{"agent_count":"0","avatar":"","bot_count":"0","chat_status":"normal","i18n_names":{},"name":"Kicked Group","user_count":"0"}}'
      else
        printf '%s\n' '{"ok":true,"data":{"chat_id":"oc_test_kicked_group","name":"Kicked Group","chat_mode":"group","chat_type":"private","owner_id":"ou_test_owner_1","bot_count":"1","user_count":"3","chat_status":"normal"}}'
      fi
      ;;
    user:oc_test_kicked_group)
      printf '%s\n' '{"ok":true,"data":{"chat_id":"oc_test_kicked_group","name":"Kicked Group","chat_mode":"group","chat_type":"private","owner_id":"ou_test_owner_1","bot_count":"0","user_count":"3"}}'
      ;;
    bot:oc_test_reply_kicked)
      if [ -f "` + replyMgetFailFlag + `" ]; then
        printf '%s\n' '{"ok":true,"data":{"agent_count":"0","avatar":"","bot_count":"0","chat_status":"normal","i18n_names":{},"name":"Reply Kicked Group","user_count":"0"}}'
      else
        printf '%s\n' '{"ok":true,"data":{"chat_id":"oc_test_reply_kicked","name":"Reply Kicked Group","chat_mode":"group","chat_type":"private","owner_id":"ou_test_owner_1","bot_count":"1","user_count":"3","chat_status":"normal"}}'
      fi
      ;;
    user:oc_test_reply_kicked)
      printf '%s\n' '{"ok":true,"data":{"chat_id":"oc_test_reply_kicked","name":"Reply Kicked Group","chat_mode":"group","chat_type":"private","owner_id":"ou_test_owner_1","bot_count":"0","user_count":"3"}}'
      ;;
    bot:oc_test_inbox_kicked)
      if [ -f "` + inboxReplyFailFlag + `" ]; then
        printf '%s\n' '{"ok":true,"data":{"agent_count":"0","avatar":"","bot_count":"0","chat_status":"normal","i18n_names":{},"name":"Inbox Kicked Group","user_count":"0"}}'
      else
        printf '%s\n' '{"ok":true,"data":{"chat_id":"oc_test_inbox_kicked","name":"Inbox Kicked Group","chat_mode":"group","chat_type":"private","owner_id":"ou_test_owner_1","bot_count":"1","user_count":"3","chat_status":"normal"}}'
      fi
      ;;
    user:oc_test_inbox_kicked)
      printf '%s\n' '{"ok":true,"data":{"chat_id":"oc_test_inbox_kicked","name":"Inbox Kicked Group","chat_mode":"group","chat_type":"private","owner_id":"ou_test_owner_1","bot_count":"0","user_count":"3"}}'
      ;;
    bot:oc_test_err_expired)
      printf '%s\n' '{"error":{"type":"authentication","subtype":"token_expired","message":"token expired"}}' >&2
      exit 1
      ;;
    bot:oc_test_err_rate)
      printf '%s\n' '{"error":{"type":"rate_limit","subtype":"rate_limited","message":"too many requests"}}' >&2
      exit 4
      ;;
    bot:oc_test_err_net)
      printf '%s\n' 'connection reset by peer' >&2
      exit 1
      ;;
    bot:oc_test_err_230002)
      printf '%s\n' '{"code":230002,"msg":"Bot not in the chat"}' >&2
      exit 1
      ;;
    user:oc_test_err_*)
      printf '{"ok":true,"data":{"chat_id":"%s","name":"Error Group","chat_mode":"group","chat_type":"private"}}\n' "$chat"
      ;;
    *)
      printf '{"ok":true,"data":{"chat_id":"%s","name":"Default Group","chat_mode":"group","chat_type":"group"}}\n' "$chat"
      ;;
  esac
  exit 0
fi
if [ "${1:-}" = "im" ] && [ "${2:-}" = "chat.members" ] && [ "${3:-}" = "bots" ]; then
  chat=""
  prev=""
  for arg in "$@"; do
    case "$arg" in
      --chat-id=*) chat="${arg#--chat-id=}" ;;
    esac
    if [ "$prev" = "--chat-id" ]; then chat="$arg"; fi
    prev="$arg"
  done
  case "$chat" in
    oc_test_public_other_bots)
      printf '%s\n' '{"ok":true,"data":{"items":[{"bot_id":"ou_test_other_bot_1","bot_name":"Other 1"},{"bot_id":"ou_test_other_bot_2","bot_name":"Other 2"}]}}'
      ;;
    oc_test_public_our_bot)
      printf '%s\n' '{"ok":true,"data":{"items":[{"bot_id":"ou_test_other_bot_1","bot_name":"Other 1"},{"bot_id":"ou_test_bot_1","bot_name":"Persona"}]}}'
      ;;
    oc_test_public_bots_err)
      printf '%s\n' '{"error":{"type":"rate_limit","subtype":"rate_limited","message":"too many requests"}}' >&2
      exit 4
      ;;
    *)
      printf '%s\n' '{"ok":true,"data":{"items":[]}}'
      ;;
  esac
  exit 0
fi
if [ "${1:-}" = "im" ] && [ "${2:-}" = "+messages-mget" ]; then
  msg=""
  ident=""
  prev=""
  for arg in "$@"; do
    if [ "$prev" = "--message-ids" ]; then msg="$arg"; fi
    if [ "$prev" = "--as" ]; then ident="$arg"; fi
    prev="$arg"
  done
  if [ "$msg" = "om_test_reply_kicked_1" ] && [ "$ident" = "bot" ] && [ -f "` + replyMgetFailFlag + `" ]; then
    printf '%s\n' '{"code":230002,"msg":"Bot not in the chat"}' >&2
    exit 1
  fi
  if [ "$msg" = "om_test_reply_kicked_1" ]; then
    printf '%s\n' '{"ok":true,"data":{"messages":[{"message_id":"om_test_reply_kicked_1","chat_id":"oc_test_reply_kicked","msg_type":"text","sender":{"name":"Teammate"},"content":"{\"text\":\"Reply target\"}"}]}}'
    exit 0
  fi
  printf '%s\n' '{"ok":true,"data":{"messages":[{"message_id":"om_test_stub_reply_1","chat_id":"oc_test_stub_private","msg_type":"text","sender":{"name":"Teammate"},"content":"{\"text\":\"Please check status\"}"}]}}'
  exit 0
fi
if [ "${1:-}" = "im" ] && [ "${2:-}" = "+messages-reply" ]; then
  if [ -f "` + inboxReplyFailFlag + `" ]; then
    printf '%s\n' '{"code":230002,"msg":"Bot not in the chat"}' >&2
    exit 1
  fi
  printf '%s\n' '{"ok":true,"data":{"message_id":"om_test_reply_sent_1"}}'
  exit 0
fi
if [ "${1:-}" = "im" ] && [ "${2:-}" = "+messages-send" ]; then
  if [ -f "` + sendFailFlag + `" ]; then
    printf '%s\n' '{"code":230002,"msg":"Bot not in the chat"}' >&2
    exit 1
  fi
  printf '%s\n' '{"ok":true,"data":{"message_id":"om_test_sent_1"}}'
  exit 0
fi
printf '%s\n' '{"ok":true,"data":{}}'
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	r := adapter.New(adapter.Config{Bin: bin, Profile: "example", Timeout: 5 * time.Second})
	c := NewWithRunner(r)
	enCtx := i18n.With(context.Background(), i18n.En)

	// 1. Redacted 7-field stub on private, public, and topic groups disables larkcli:bot with bot_not_in_chat.
	for _, tc := range []struct {
		target   string
		wantName string
		replyTo  string
	}{
		{"oc_test_stub_private", "Private Eng Group", "om_test_stub_reply_1"},
		{"oc_test_stub_public", "Public Release Group", ""},
		{"oc_test_stub_topic", "Topic Forum", ""},
	} {
		prep, err := c.PrepareOutbound(enCtx, connectorwire.OutboundPrepare{
			Channel: "larkcli",
			Target:  tc.target,
			Text:    "Status update",
			ReplyTo: tc.replyTo,
		})
		if err != nil || !prep.Supported || len(prep.Options) != 2 {
			t.Fatalf("stub %s prepare = %+v, err=%v", tc.target, prep, err)
		}
		botOpt, userOpt := prep.Options[0], prep.Options[1]
		if !botOpt.Disabled || botOpt.UnavailableReason != i18n.T(i18n.En, "assistant-outbound.bot_not_in_chat") ||
			botOpt.ChatScope != connectorwire.OutboundChatScopeGroup || botOpt.ResolvedName != tc.wantName {
			t.Fatalf("stub %s bot option = %+v, want disabled bot_not_in_chat in %q", tc.target, botOpt, tc.wantName)
		}
		if userOpt.Disabled || userOpt.ChatScope != connectorwire.OutboundChatScopeGroup || userOpt.ResolvedName != tc.wantName {
			t.Fatalf("stub %s user option = %+v, want enabled group", tc.target, userOpt)
		}
		if tc.replyTo != "" && prep.ReplyPreview != "Teammate: Please check status" {
			t.Fatalf("stub %s ReplyPreview = %q, want Teammate: Please check status", tc.target, prep.ReplyPreview)
		}
		// Must never be cached as a positive bot chat: a direct GetChatAs still reports KindBotNotInChat.
		if _, err := r.GetChatAs(enCtx, "bot", tc.target); adapter.KindOf(err) != adapter.KindBotNotInChat {
			t.Fatalf("stub %s cached positive bot chat: err=%v", tc.target, err)
		}
	}

	// 2. Redacted stub on Owner DM disables bot with bot_not_in_dm and keeps user enabled.
	ownerDM, err := c.PrepareOutbound(enCtx, connectorwire.OutboundPrepare{
		Channel: "larkcli", Target: "oc_test_stub_owner_dm", Text: "Hello peer",
	})
	if err != nil || len(ownerDM.Options) != 2 {
		t.Fatalf("stub owner dm = %+v, err=%v", ownerDM, err)
	}
	if botOpt := ownerDM.Options[0]; !botOpt.Disabled || botOpt.ChatScope != connectorwire.OutboundChatScopeOwnerDM ||
		botOpt.UnavailableReason != i18n.T(i18n.En, "assistant-outbound.bot_not_in_dm") {
		t.Fatalf("stub owner dm bot option = %+v, want disabled bot_not_in_dm", botOpt)
	}
	if userOpt := ownerDM.Options[1]; userOpt.Disabled || userOpt.ChatScope != connectorwire.OutboundChatScopeOwnerDM {
		t.Fatalf("stub owner dm user option = %+v, want enabled owner_dm", userOpt)
	}

	// 3. Real bot-in-group response stays enabled and cached.
	joined, err := c.PrepareOutbound(enCtx, connectorwire.OutboundPrepare{
		Channel: "larkcli", Target: "oc_test_joined_group", Text: "Hi team",
	})
	if err != nil || len(joined.Options) != 2 || joined.Options[0].Disabled ||
		joined.Options[0].ChatScope != connectorwire.OutboundChatScopeGroup || joined.Options[0].ResolvedName != "Bot Member Group" {
		t.Fatalf("joined group prepare = %+v, err=%v", joined, err)
	}

	// 4. Bot DM / P2P (including realistic Feishu zero counts + empty owner/name) is NEVER falsely disabled.
	for _, target := range []string{"oc_test_bot_dm_1", "oc_test_bot_dm_2"} {
		dmPrep, err := c.PrepareOutbound(enCtx, connectorwire.OutboundPrepare{
			Channel: "larkcli", Target: target, Text: "Hi bot dm",
		})
		if err != nil || len(dmPrep.Options) != 2 {
			t.Fatalf("bot dm %s prepare = %+v, err=%v", target, dmPrep, err)
		}
		if botOpt := dmPrep.Options[0]; botOpt.Disabled || botOpt.ChatScope != connectorwire.OutboundChatScopeBotDM {
			t.Fatalf("bot dm %s falsely disabled or wrong scope: %+v", target, botOpt)
		}
	}

	// 5. Public group fallback via `im chat.members bots`: disables bot only when confirmed absent.
	pubAbsent, err := c.PrepareOutbound(enCtx, connectorwire.OutboundPrepare{
		Channel: "larkcli", Target: "oc_test_public_other_bots", Text: "Public check",
	})
	if err != nil || len(pubAbsent.Options) != 2 {
		t.Fatalf("public other bots prepare = %+v, err=%v", pubAbsent, err)
	}
	if botOpt := pubAbsent.Options[0]; !botOpt.Disabled || botOpt.UnavailableReason != i18n.T(i18n.En, "assistant-outbound.bot_not_in_chat") {
		t.Fatalf("public group without our bot should disable bot: %+v", botOpt)
	}
	pubPresent, err := c.PrepareOutbound(enCtx, connectorwire.OutboundPrepare{
		Channel: "larkcli", Target: "oc_test_public_our_bot", Text: "Public check",
	})
	if err != nil || len(pubPresent.Options) != 2 || pubPresent.Options[0].Disabled {
		t.Fatalf("public group with our bot should keep bot enabled: %+v, err=%v", pubPresent, err)
	}
	pubErr, err := c.PrepareOutbound(enCtx, connectorwire.OutboundPrepare{
		Channel: "larkcli", Target: "oc_test_public_bots_err", Text: "Public check",
	})
	if err != nil || len(pubErr.Options) != 2 || pubErr.Options[0].Disabled {
		t.Fatalf("public group bots lookup failure must fail open: %+v, err=%v", pubErr, err)
	}

	// 6. InvalidateChatCache lets a newly invited bot become enabled immediately on the next PrepareOutbound.
	beforeJoin, err := c.PrepareOutbound(enCtx, connectorwire.OutboundPrepare{
		Channel: "larkcli", Target: "oc_test_invite_flow", Text: "Before invite",
	})
	if err != nil || len(beforeJoin.Options) != 2 || !beforeJoin.Options[0].Disabled {
		t.Fatalf("before invite prepare = %+v, err=%v", beforeJoin, err)
	}
	if err := os.WriteFile(joinFlag, []byte("1"), 0o600); err != nil {
		t.Fatal(err)
	}
	r.InvalidateChatCache("oc_test_invite_flow")
	afterJoin, err := c.PrepareOutbound(enCtx, connectorwire.OutboundPrepare{
		Channel: "larkcli", Target: "oc_test_invite_flow", Text: "After invite",
	})
	if err != nil || len(afterJoin.Options) != 2 || afterJoin.Options[0].Disabled {
		t.Fatalf("after invite + InvalidateChatCache prepare = %+v, err=%v", afterJoin, err)
	}

	// 7. SendOutbound failing with 230002 invalidates stale positive cache so next PrepareOutbound disables bot.
	warmPrep, err := c.PrepareOutbound(enCtx, connectorwire.OutboundPrepare{
		Channel: "larkcli", Target: "oc_test_kicked_group", Text: "Warm cache",
	})
	if err != nil || warmPrep.Options[0].Disabled {
		t.Fatalf("warm kicked group prepare = %+v, err=%v", warmPrep, err)
	}
	if err := os.WriteFile(sendFailFlag, []byte("1"), 0o600); err != nil {
		t.Fatal(err)
	}
	sendRes, err := c.SendOutbound(enCtx, connectorwire.OutboundSend{
		RequestKey: "rk_kicked_1", OptionKey: "bot", Channel: "larkcli",
		Target: "oc_test_kicked_group", Text: "After kick",
	})
	if err != nil || sendRes.Outcome != connectorwire.OutboundOutcomeRefused {
		t.Fatalf("kicked send = %+v, err=%v, want refused", sendRes, err)
	}
	afterKick, err := c.PrepareOutbound(enCtx, connectorwire.OutboundPrepare{
		Channel: "larkcli", Target: "oc_test_kicked_group", Text: "Next prepare",
	})
	if err != nil || !afterKick.Options[0].Disabled ||
		afterKick.Options[0].UnavailableReason != i18n.T(i18n.En, "assistant-outbound.bot_not_in_chat") {
		t.Fatalf("post-kick prepare should reflect bot_not_in_chat: %+v, err=%v", afterKick, err)
	}

	// 8. outboundChatExcluded with DirectChats exclusion falls back cleanly when bot gets redacted stub on a group.
	if err := c.SetManagedInboxVisibility(nil, true); err != nil {
		t.Fatal(err)
	}
	if c.outboundChatExcluded(enCtx, "bot", "oc_test_stub_private") {
		t.Fatal("DirectChats exclusion must not falsely exclude group when bot receives redacted stub")
	}
	if err := c.SetManagedInboxVisibility(nil, false); err != nil {
		t.Fatal(err)
	}

	// 9. Reply-path KindBotNotInChat (verifyAndPreviewReplyTargetWithCache and inbox ReplyRef) evicts stale positive cache.
	warmReplyPrep, err := c.PrepareOutbound(enCtx, connectorwire.OutboundPrepare{
		Channel: "larkcli", Target: "oc_test_reply_kicked", Text: "Warm reply cache",
	})
	if err != nil || warmReplyPrep.Options[0].Disabled {
		t.Fatalf("warm reply kicked prepare = %+v, err=%v", warmReplyPrep, err)
	}
	if err := os.WriteFile(replyMgetFailFlag, []byte("1"), 0o600); err != nil {
		t.Fatal(err)
	}
	// PrepareOutbound with cached positive chat hits mget -> 230002 -> must disable bot AND evict stale positive cache.
	replyKickedPrep, err := c.PrepareOutbound(enCtx, connectorwire.OutboundPrepare{
		Channel: "larkcli", Target: "oc_test_reply_kicked", Text: "Reply after kick", ReplyTo: "om_test_reply_kicked_1",
	})
	if err != nil || !replyKickedPrep.Options[0].Disabled ||
		replyKickedPrep.Options[0].UnavailableReason != i18n.T(i18n.En, "assistant-outbound.bot_not_in_chat") {
		t.Fatalf("reply-kicked prepare = %+v, err=%v", replyKickedPrep, err)
	}
	// Next plain PrepareOutbound (no ReplyTo) must re-query GetChatAs and see redacted stub -> disabled.
	postReplyKickPrep, err := c.PrepareOutbound(enCtx, connectorwire.OutboundPrepare{
		Channel: "larkcli", Target: "oc_test_reply_kicked", Text: "Plain follow-up after reply kick",
	})
	if err != nil || !postReplyKickPrep.Options[0].Disabled ||
		postReplyKickPrep.Options[0].UnavailableReason != i18n.T(i18n.En, "assistant-outbound.bot_not_in_chat") {
		t.Fatalf("post-reply-kick plain prepare should reflect bot_not_in_chat: %+v, err=%v", postReplyKickPrep, err)
	}

	// Inbox ReplyRef failing with KindBotNotInChat (230002) also evicts stale positive chat cache.
	warmInboxPrep, err := c.PrepareOutbound(enCtx, connectorwire.OutboundPrepare{
		Channel: "larkcli", Target: "oc_test_inbox_kicked", Text: "Warm inbox cache",
	})
	if err != nil || warmInboxPrep.Options[0].Disabled {
		t.Fatalf("warm inbox kicked prepare = %+v, err=%v", warmInboxPrep, err)
	}
	if err := os.WriteFile(inboxReplyFailFlag, []byte("1"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := c.ReplyRef(enCtx, connectorwire.InboxReply{
		Thread:   "larkcli:chat:oc_test_inbox_kicked:thread:omt_1",
		Last:     "om_test_inbox_parent_1",
		Text:     "Inbox reply after kick",
		ClientID: "cid_inbox_kick_1",
	}); adapter.KindOf(err) != adapter.KindBotNotInChat {
		t.Fatalf("kicked inbox ReplyRef err = %v, want KindBotNotInChat", err)
	}
	postInboxKickPrep, err := c.PrepareOutbound(enCtx, connectorwire.OutboundPrepare{
		Channel: "larkcli", Target: "oc_test_inbox_kicked", Text: "After inbox kick",
	})
	if err != nil || !postInboxKickPrep.Options[0].Disabled ||
		postInboxKickPrep.Options[0].UnavailableReason != i18n.T(i18n.En, "assistant-outbound.bot_not_in_chat") {
		t.Fatalf("post-inbox-kick prepare should reflect bot_not_in_chat: %+v, err=%v", postInboxKickPrep, err)
	}

	// 10. All 4 official im.chat.members.bots scopes enable the public-group fallback (verified with im:chat:readonly).
	for _, scope := range []string{"im:chat:readonly", "im:chat", "im:chat.group_info:readonly", "im:chat.members:read"} {
		if !cli.HasChatMembersReadScope([]string{scope}) {
			t.Fatalf("cli.HasChatMembersReadScope(%q) = false, want true", scope)
		}
	}
	if cli.HasChatMembersReadScope([]string{"im:chat:read", "im:message:readonly"}) {
		t.Fatal("cli.HasChatMembersReadScope unexpectedly matched unrelated scopes")
	}
	t.Setenv("LARKCLI_STUB_AUTH_SCOPES", "chat_readonly")
	rReadonly := adapter.New(adapter.Config{Bin: bin, Profile: "example", Timeout: 5 * time.Second})
	cReadonly := NewWithRunner(rReadonly)
	pubReadonly, err := cReadonly.PrepareOutbound(enCtx, connectorwire.OutboundPrepare{
		Channel: "larkcli", Target: "oc_test_public_other_bots", Text: "Public readonly check",
	})
	if err != nil || len(pubReadonly.Options) != 2 || !pubReadonly.Options[0].Disabled ||
		pubReadonly.Options[0].UnavailableReason != i18n.T(i18n.En, "assistant-outbound.bot_not_in_chat") {
		t.Fatalf("im:chat:readonly public-group fallback prepare = %+v, err=%v", pubReadonly, err)
	}
	t.Setenv("LARKCLI_STUB_AUTH_SCOPES", "")

	// 11. Non-stub errors preserve exact existing UnavailableReason mapping.
	for _, tc := range []struct {
		target     string
		wantReason string
	}{
		{"oc_test_err_expired", i18n.T(i18n.En, "assistant-outbound.larkcli_not_signed_in")},
		{"oc_test_err_rate", i18n.T(i18n.En, "assistant-outbound.larkcli_unavailable")},
		{"oc_test_err_net", i18n.T(i18n.En, "assistant-outbound.larkcli_unavailable")},
		{"oc_test_err_230002", i18n.T(i18n.En, "assistant-outbound.bot_not_in_chat")},
	} {
		errPrep, err := c.PrepareOutbound(enCtx, connectorwire.OutboundPrepare{
			Channel: "larkcli", Target: tc.target, Text: "Error check",
		})
		if err != nil || len(errPrep.Options) == 0 || !errPrep.Options[0].Disabled || errPrep.Options[0].UnavailableReason != tc.wantReason {
			t.Fatalf("error target %s prepare = %+v, err=%v, want reason %q", tc.target, errPrep, err, tc.wantReason)
		}
	}
}

func TestPrepareAndSendOutboundBotInviteFlow(t *testing.T) {
	requirePOSIXThreadTest(t)
	dir := t.TempDir()
	logPath := filepath.Join(dir, "bot-invite.log")
	joinedFlag := filepath.Join(dir, "joined_ok")
	revokedFlag := filepath.Join(dir, "revoked_chat")
	bin := filepath.Join(dir, "fake-lark-bot-invite.sh")
	script := `#!/bin/sh
set -eu
printf '%s\n' "$*" >> "` + logPath + `"
if [ "${1:-}" = "--profile" ]; then
  shift 2
fi
if [ "${1:-}" = "auth" ] && [ "${2:-}" = "status" ]; then
  case "${LARKCLI_INVITE_AUTH:-write_only}" in
    write_only)
      printf '%s\n' '{"appId":"cli_test_app_1","brand":"feishu","identities":{"user":{"status":"ready","openId":"ou_test_owner","userName":"Example Owner","tokenStatus":"valid","scopes":["im:chat:read","im:chat.members:write_only","im:message:send_as_user"]}}}'
      ;;
    broad_im_chat)
      printf '%s\n' '{"appId":"cli_test_app_1","brand":"feishu","identities":{"user":{"status":"ready","openId":"ou_test_owner","userName":"Example Owner","tokenStatus":"valid","scopes":["im:chat"]}}}'
      ;;
    no_write_scope)
      printf '%s\n' '{"appId":"cli_test_app_1","brand":"feishu","identities":{"user":{"status":"ready","openId":"ou_test_owner","userName":"Example Owner","tokenStatus":"valid","scopes":["im:chat:read","im:chat:readonly","im:chat.members:read","im:message:send_as_user"]}}}'
      ;;
    expired)
      printf '%s\n' '{"appId":"cli_test_app_1","brand":"feishu","identities":{"user":{"status":"ready","openId":"ou_test_owner","tokenStatus":"expired","scopes":["im:chat.members:write_only"]}}}'
      ;;
  esac
  exit 0
fi
if [ "${1:-}" = "im" ] && [ "${2:-}" = "chats" ] && [ "${3:-}" = "get" ]; then
  chat=""
  ident=""
  prev=""
  for arg in "$@"; do
    case "$arg" in
      --chat-id=*) chat="${arg#--chat-id=}" ;;
    esac
    if [ "$prev" = "--chat-id" ]; then chat="$arg"; fi
    if [ "$prev" = "--as" ]; then ident="$arg"; fi
    prev="$arg"
  done
  if [ "$ident" = "bot" ]; then
    if [ "$chat" = "oc_inv_group_ok" ] && [ -f "` + joinedFlag + `" ]; then
      printf '%s\n' '{"ok":true,"data":{"chat_id":"oc_inv_group_ok","name":"Eng Group","chat_mode":"group","chat_type":"private","bot_count":"1","user_count":"4","chat_status":"normal"}}'
      exit 0
    fi
    printf '%s\n' '{"code":230002,"msg":"Bot not in the chat"}' >&2
    exit 1
  fi
  case "$chat" in
    oc_inv_group_ok|oc_inv_idempotent|oc_inv_pending|oc_inv_rejected|oc_inv_send_fail|oc_inv_excluded)
      printf '%s\n' '{"ok":true,"data":{"name":"Eng Group","chat_mode":"group","chat_type":"private","chat_status":"normal","external":false,"membership_approval":"no_approval_required","add_member_permission":"all_members"}}'
      ;;
    oc_inv_revoked)
      if [ -f "` + revokedFlag + `" ]; then
        printf '%s\n' '{"ok":true,"data":{"name":"Eng Group","chat_mode":"group","chat_type":"private","chat_status":"normal","external":true,"membership_approval":"no_approval_required","add_member_permission":"all_members"}}'
      else
        printf '%s\n' '{"ok":true,"data":{"name":"Eng Group","chat_mode":"group","chat_type":"private","chat_status":"normal","external":false,"membership_approval":"no_approval_required","add_member_permission":"all_members"}}'
      fi
      ;;
    oc_inv_topic_ok)
      printf '%s\n' '{"ok":true,"data":{"name":"Topic Forum","chat_mode":"topic","chat_type":"private","chat_status":"normal","external":false,"membership_approval":"no_approval_required","add_member_permission":"all_members"}}'
      ;;
    oc_inv_owner_match)
      printf '%s\n' '{"ok":true,"data":{"name":"Owner Only","chat_mode":"group","chat_type":"private","chat_status":"normal","external":false,"membership_approval":"no_approval_required","add_member_permission":"only_owner","owner_id":"ou_test_owner","owner_id_type":"open_id"}}'
      ;;
    oc_inv_owner_mismatch)
      printf '%s\n' '{"ok":true,"data":{"name":"Other Owner","chat_mode":"group","chat_type":"private","chat_status":"normal","external":false,"membership_approval":"no_approval_required","add_member_permission":"only_owner","owner_id":"ou_other_person","owner_id_type":"open_id"}}'
      ;;
    oc_inv_p2p)
      printf '%s\n' '{"ok":true,"data":{"name":"Direct Chat","chat_mode":"p2p","chat_type":"p2p","chat_status":"normal","external":false,"membership_approval":"no_approval_required","add_member_permission":"all_members"}}'
      ;;
    oc_inv_external)
      printf '%s\n' '{"ok":true,"data":{"name":"Partner Group","chat_mode":"group","chat_type":"private","chat_status":"normal","external":true,"membership_approval":"no_approval_required","add_member_permission":"all_members"}}'
      ;;
    oc_inv_missing_external)
      printf '%s\n' '{"ok":true,"data":{"name":"Ambiguous","chat_mode":"group","chat_type":"private","chat_status":"normal","membership_approval":"no_approval_required","add_member_permission":"all_members"}}'
      ;;
    oc_inv_approval_required)
      printf '%s\n' '{"ok":true,"data":{"name":"Moderated","chat_mode":"group","chat_type":"private","chat_status":"normal","external":false,"membership_approval":"approval_required","add_member_permission":"all_members"}}'
      ;;
    oc_inv_missing_approval)
      printf '%s\n' '{"ok":true,"data":{"name":"Unknown Approval","chat_mode":"group","chat_type":"private","chat_status":"normal","external":false,"add_member_permission":"all_members"}}'
      ;;
    oc_inv_unknown_perm)
      printf '%s\n' '{"ok":true,"data":{"name":"Unknown Perm","chat_mode":"group","chat_type":"private","chat_status":"normal","external":false,"membership_approval":"no_approval_required","add_member_permission":"admins_only"}}'
      ;;
    oc_inv_meta_err)
      printf '%s\n' '{"error":{"type":"permission","subtype":"forbidden"}}' >&2
      exit 1
      ;;
  esac
  exit 0
fi
if [ "${1:-}" = "im" ] && [ "${2:-}" = "+messages-mget" ]; then
  mid=""
  prev=""
  for arg in "$@"; do
    if [ "$prev" = "--message-ids" ]; then mid="$arg"; fi
    prev="$arg"
  done
  case "$mid" in
    om_same_chat_1)
      printf '%s\n' '{"ok":true,"data":{"messages":[{"message_id":"om_same_chat_1","chat_id":"oc_inv_group_ok","msg_type":"text","sender":{"name":"Alice"},"content":{"text":"Please sync"}}]}}'
      ;;
    om_other_chat_1)
      printf '%s\n' '{"ok":true,"data":{"messages":[{"message_id":"om_other_chat_1","chat_id":"oc_different_chat","msg_type":"text","sender":{"name":"Bob"},"content":{"text":"Other chat"}}]}}'
      ;;
  esac
  exit 0
fi
if [ "${1:-}" = "im" ] && [ "${2:-}" = "chat.members" ] && [ "${3:-}" = "create" ]; then
  chat=""
  for arg in "$@"; do
    case "$arg" in
      --chat-id=*) chat="${arg#--chat-id=}" ;;
    esac
  done
  case "$chat" in
    oc_inv_group_ok)
      : > "` + joinedFlag + `"
      printf '%s\n' '{"ok":true,"data":{"invalid_id_list":[],"not_existed_id_list":[],"pending_approval_id_list":[]}}'
      ;;
    oc_inv_idempotent|oc_inv_send_fail)
      printf '%s\n' '{"ok":true,"data":{}}'
      ;;
    oc_inv_pending)
      printf '%s\n' '{"ok":true,"data":{"pending_approval_id_list":["cli_test_app_1"]}}'
      ;;
    oc_inv_rejected)
      printf '%s\n' '{"ok":true,"data":{"invalid_id_list":["cli_test_app_1"]}}'
      ;;
  esac
  exit 0
fi
if [ "${1:-}" = "im" ] && [ "${2:-}" = "+messages-send" ]; then
  chat=""
  ident=""
  prev=""
  for arg in "$@"; do
    if [ "$prev" = "--chat-id" ]; then chat="$arg"; fi
    if [ "$prev" = "--as" ]; then ident="$arg"; fi
    prev="$arg"
  done
  if [ "$ident" != "bot" ]; then
    printf '%s\n' '{"ok":false,"error":{"type":"validation","message":"unexpected user fallback"}}' >&2
    exit 9
  fi
  if [ "$chat" = "oc_inv_send_fail" ]; then
    printf '%s\n' '{"code":230002,"msg":"Bot not in the chat"}' >&2
    exit 1
  fi
  printf '%s\n' '{"ok":true,"data":{"message_id":"om_bot_sent_1"}}'
  exit 0
fi
exit 11
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	readLog := func() string {
		b, _ := os.ReadFile(logPath)
		return string(b)
	}
	newConn := func() *Connector {
		return NewWithRunner(adapter.New(adapter.Config{Bin: bin, Profile: "example", Timeout: 5 * time.Second}))
	}
	enCtx := i18n.With(context.Background(), i18n.En)

	findOpt := func(opts []connectorwire.OutboundOption, key string) *connectorwire.OutboundOption {
		for i := range opts {
			if opts[i].OptionKey == key {
				return &opts[i]
			}
		}
		return nil
	}

	// 1. Eligible cases surface enabled bot_invite alongside disabled bot.
	for _, tc := range []struct {
		name     string
		authMode string
		target   string
		wantName string
	}{
		{"group_all_members_write_only", "write_only", "oc_inv_group_ok", "Eng Group"},
		{"topic_broad_im_chat", "broad_im_chat", "oc_inv_topic_ok", "Topic Forum"},
		{"group_only_owner_matches", "write_only", "oc_inv_owner_match", "Owner Only"},
	} {
		t.Run("offer_"+tc.name, func(t *testing.T) {
			t.Setenv("LARKCLI_INVITE_AUTH", tc.authMode)
			c := newConn()
			prep, err := c.PrepareOutbound(enCtx, connectorwire.OutboundPrepare{
				Channel: "larkcli", Target: tc.target, Text: "Hello team",
			})
			if err != nil {
				t.Fatalf("PrepareOutbound err = %v", err)
			}
			botOpt := findOpt(prep.Options, "bot")
			invOpt := findOpt(prep.Options, "bot_invite")
			if botOpt == nil || !botOpt.Disabled || botOpt.UnavailableReason != i18n.T(i18n.En, "assistant-outbound.bot_not_in_chat") {
				t.Fatalf("bot option = %+v, want disabled bot_not_in_chat", botOpt)
			}
			if invOpt == nil || invOpt.Disabled || invOpt.Identity != connectorwire.OutboundIdentityBot ||
				invOpt.ChatScope != connectorwire.OutboundChatScopeGroup ||
				invOpt.Label != i18n.T(i18n.En, "assistant-outbound.sender_bot_invite_label") ||
				invOpt.Hint != i18n.T(i18n.En, "assistant-outbound.sender_bot_invite_hint") ||
				invOpt.ResolvedName != tc.wantName {
				t.Fatalf("bot_invite option = %+v", invOpt)
			}
		})
	}

	// 2. Denied cases fail closed with zero bot_invite option.
	for _, tc := range []struct {
		name     string
		authMode string
		target   string
		exclude  bool
	}{
		{"p2p", "write_only", "oc_inv_p2p", false},
		{"external_true", "write_only", "oc_inv_external", false},
		{"missing_external", "write_only", "oc_inv_missing_external", false},
		{"approval_required", "write_only", "oc_inv_approval_required", false},
		{"missing_approval", "write_only", "oc_inv_missing_approval", false},
		{"only_owner_mismatch", "write_only", "oc_inv_owner_mismatch", false},
		{"unknown_perm", "write_only", "oc_inv_unknown_perm", false},
		{"meta_lookup_err", "write_only", "oc_inv_meta_err", false},
		{"missing_write_scope", "no_write_scope", "oc_inv_group_ok", false},
		{"expired_auth", "expired", "oc_inv_group_ok", false},
		{"excluded_chat", "write_only", "oc_inv_excluded", true},
	} {
		t.Run("deny_"+tc.name, func(t *testing.T) {
			t.Setenv("LARKCLI_INVITE_AUTH", tc.authMode)
			c := newConn()
			if tc.exclude {
				c.SetManagedInboxVisibility([]string{tc.target}, false)
			}
			before := readLog()
			prep, err := c.PrepareOutbound(enCtx, connectorwire.OutboundPrepare{
				Channel: "larkcli", Target: tc.target, Text: "Hello",
			})
			if err != nil {
				t.Fatalf("PrepareOutbound err = %v", err)
			}
			if invOpt := findOpt(prep.Options, "bot_invite"); invOpt != nil {
				t.Fatalf("unexpected bot_invite option offered for %s: %+v", tc.name, invOpt)
			}
			if tc.authMode == "no_write_scope" || tc.authMode == "expired" {
				if delta := strings.TrimPrefix(readLog(), before); strings.Contains(delta, "--user-id-type=open_id") {
					t.Fatalf("%s should short-circuit without calling user im chats get: %s", tc.name, delta)
				}
			}
		})
	}

	// 3. PrepareOutbound ReplyTo verification uses --as user for bot_invite (never --as bot_invite) and preserves hint on cross-channel plain reply.
	t.Run("prepare_reply_to_and_cross_channel_hint", func(t *testing.T) {
		t.Setenv("LARKCLI_INVITE_AUTH", "write_only")
		c := newConn()
		before := readLog()
		prepOK, err := c.PrepareOutbound(enCtx, connectorwire.OutboundPrepare{
			Channel: "larkcli", Target: "oc_inv_group_ok", Text: "Reply", ReplyTo: "om_same_chat_1",
		})
		if err != nil {
			t.Fatal(err)
		}
		invOpt := findOpt(prepOK.Options, "bot_invite")
		if invOpt == nil || invOpt.Disabled || !strings.Contains(prepOK.ReplyPreview, "Please sync") {
			t.Fatalf("same-chat reply prepare = %+v", prepOK)
		}
		if delta := strings.TrimPrefix(readLog(), before); strings.Contains(delta, "--as bot_invite") {
			t.Fatalf("PrepareOutbound must never invoke --as bot_invite: %s", delta)
		}

		prepMismatch, err := c.PrepareOutbound(enCtx, connectorwire.OutboundPrepare{
			Channel: "larkcli", Target: "oc_inv_group_ok", Text: "Reply", ReplyTo: "om_other_chat_1",
		})
		if err != nil {
			t.Fatal(err)
		}
		invMismatch := findOpt(prepMismatch.Options, "bot_invite")
		if invMismatch == nil || !invMismatch.Disabled {
			t.Fatalf("mismatched reply must disable bot_invite: %+v", invMismatch)
		}

		prepCross, err := c.PrepareOutbound(enCtx, connectorwire.OutboundPrepare{
			Channel: "larkcli", Target: "oc_inv_group_ok", Text: "Cross", ReplyTo: "ext_msg_99",
		})
		if err != nil {
			t.Fatal(err)
		}
		invCross := findOpt(prepCross.Options, "bot_invite")
		if invCross == nil || invCross.Disabled ||
			!strings.Contains(invCross.Hint, i18n.T(i18n.En, "assistant-outbound.sender_bot_invite_hint")) ||
			!strings.Contains(invCross.Hint, i18n.T(i18n.En, "assistant-outbound.larkcli_cross_channel_reply_as_new")) {
			t.Fatalf("cross-channel hint lost invite hint: %+v", invCross)
		}
	})

	// 4. Approved SendOutbound("bot_invite") invites --as user, invalidates 5s negative cache, sends --as bot, and enables plain bot afterward.
	t.Run("send_invite_invalidate_cache_and_send_as_bot", func(t *testing.T) {
		t.Setenv("LARKCLI_INVITE_AUTH", "write_only")
		_ = os.Remove(joinedFlag)
		c := newConn()
		// Warm 5s negative KindBotNotInChat cache.
		prepBefore, err := c.PrepareOutbound(enCtx, connectorwire.OutboundPrepare{
			Channel: "larkcli", Target: "oc_inv_group_ok", Text: "Warm cache",
		})
		if err != nil || findOpt(prepBefore.Options, "bot_invite") == nil {
			t.Fatalf("warm prepare = (%+v, %v)", prepBefore, err)
		}
		before := readLog()
		res, err := c.SendOutbound(enCtx, connectorwire.OutboundSend{
			Channel: "larkcli", OptionKey: "bot_invite", Target: "oc_inv_group_ok",
			Text: "Bot is here", RequestKey: "req_inv_ok_1",
		})
		if err != nil || res.Outcome != connectorwire.OutboundOutcomeSent ||
			res.MessageRef != "om_bot_sent_1" || res.Target["identity"] != "bot" || res.Target["chat"] != "oc_inv_group_ok" {
			t.Fatalf("SendOutbound(bot_invite) = (%+v, %v)", res, err)
		}
		delta := strings.TrimPrefix(readLog(), before)
		invIdx := strings.Index(delta, "im chat.members create --chat-id=oc_inv_group_ok --member-id-type=app_id --succeed-type=2")
		sendIdx := strings.Index(delta, "im +messages-send --chat-id oc_inv_group_ok")
		if invIdx < 0 || sendIdx < 0 || invIdx >= sendIdx {
			t.Fatalf("expected invite before bot send, got log:\n%s", delta)
		}
		if strings.Contains(delta, "+messages-send") && strings.Contains(delta[sendIdx:], "--as user") {
			t.Fatalf("SendOutbound(bot_invite) must never send --as user:\n%s", delta)
		}
		// Cache was invalidated immediately: next PrepareOutbound sees bot joined and omits bot_invite.
		prepAfter, err := c.PrepareOutbound(enCtx, connectorwire.OutboundPrepare{
			Channel: "larkcli", Target: "oc_inv_group_ok", Text: "Follow up",
		})
		if err != nil {
			t.Fatal(err)
		}
		if botAfter := findOpt(prepAfter.Options, "bot"); botAfter == nil || botAfter.Disabled {
			t.Fatalf("post-invite PrepareOutbound bot = %+v, want enabled", botAfter)
		}
		if invAfter := findOpt(prepAfter.Options, "bot_invite"); invAfter != nil {
			t.Fatalf("post-invite PrepareOutbound should not offer bot_invite: %+v", invAfter)
		}
	})

	// 5. Idempotency: bot already added concurrently succeeds under --succeed-type=2 and sends --as bot.
	t.Run("send_invite_idempotent_already_joined", func(t *testing.T) {
		t.Setenv("LARKCLI_INVITE_AUTH", "write_only")
		c := newConn()
		res, err := c.SendOutbound(enCtx, connectorwire.OutboundSend{
			Channel: "larkcli", OptionKey: "bot_invite", Target: "oc_inv_idempotent",
			Text: "Already joined", RequestKey: "req_inv_idem_1",
		})
		if err != nil || res.Outcome != connectorwire.OutboundOutcomeSent || res.Target["identity"] != "bot" {
			t.Fatalf("idempotent bot_invite send = (%+v, %v)", res, err)
		}
	})

	// 6. Pending approval, rejected invite, and post-invite bot send error NEVER fall back to user identity.
	t.Run("invite_failures_zero_user_fallback", func(t *testing.T) {
		t.Setenv("LARKCLI_INVITE_AUTH", "write_only")
		c := newConn()
		for _, tc := range []struct {
			name       string
			target     string
			wantReason string
			expectSend bool
		}{
			{"pending_approval", "oc_inv_pending", i18n.T(i18n.En, "assistant-outbound.bot_invite_pending_approval"), false},
			{"rejected_invalid_id", "oc_inv_rejected", i18n.T(i18n.En, "assistant-outbound.bot_invite_failed"), false},
			{"post_invite_send_fail", "oc_inv_send_fail", i18n.T(i18n.En, "assistant-outbound.bot_not_in_chat"), true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				before := readLog()
				res, err := c.SendOutbound(enCtx, connectorwire.OutboundSend{
					Channel: "larkcli", OptionKey: "bot_invite", Target: tc.target,
					Text: "No fallback", RequestKey: "req_fail_" + tc.name,
				})
				if err != nil || res.Outcome != connectorwire.OutboundOutcomeRefused || res.Reason != tc.wantReason {
					t.Fatalf("%s result = (%+v, %v), want Refused %q", tc.name, res, err, tc.wantReason)
				}
				delta := strings.TrimPrefix(readLog(), before)
				if !tc.expectSend && strings.Contains(delta, "+messages-send") {
					t.Fatalf("%s must not send any message after failed invite:\n%s", tc.name, delta)
				}
				for _, line := range strings.Split(delta, "\n") {
					if strings.Contains(line, "+messages-send") && strings.Contains(line, "--as user") {
						t.Fatalf("%s must never fall back to --as user:\n%s", tc.name, delta)
					}
				}
			})
		}
	})

	// 7. Excluded chat, mismatched reply_to, and revoked chat eligibility refuse BEFORE mutating group membership.
	t.Run("pre_invite_guards_block_membership_mutation", func(t *testing.T) {
		t.Setenv("LARKCLI_INVITE_AUTH", "write_only")
		// Excluded chat.
		cExcl := newConn()
		cExcl.SetManagedInboxVisibility([]string{"oc_inv_excluded"}, false)
		before := readLog()
		resExcl, err := cExcl.SendOutbound(enCtx, connectorwire.OutboundSend{
			Channel: "larkcli", OptionKey: "bot_invite", Target: "oc_inv_excluded",
			Text: "Blocked", RequestKey: "req_excl",
		})
		if err != nil || resExcl.Outcome != connectorwire.OutboundOutcomeRefused {
			t.Fatalf("excluded bot_invite = (%+v, %v)", resExcl, err)
		}
		if delta := strings.TrimPrefix(readLog(), before); strings.Contains(delta, "chat.members create") {
			t.Fatalf("excluded chat must not invoke chat.members create:\n%s", delta)
		}

		// Mismatched reply_to.
		c := newConn()
		before = readLog()
		resReply, err := c.SendOutbound(enCtx, connectorwire.OutboundSend{
			Channel: "larkcli", OptionKey: "bot_invite", Target: "oc_inv_group_ok",
			ReplyTo: "om_other_chat_1", Text: "Blocked reply", RequestKey: "req_bad_reply",
		})
		if err != nil || resReply.Outcome != connectorwire.OutboundOutcomeRefused {
			t.Fatalf("mismatched reply bot_invite = (%+v, %v)", resReply, err)
		}
		if delta := strings.TrimPrefix(readLog(), before); strings.Contains(delta, "chat.members create") {
			t.Fatalf("mismatched reply must not invoke chat.members create:\n%s", delta)
		}

		// Revoked eligibility between prepare and approve (chat became external=true).
		if err := os.WriteFile(revokedFlag, []byte("1"), 0o600); err != nil {
			t.Fatal(err)
		}
		before = readLog()
		resRevoked, err := c.SendOutbound(enCtx, connectorwire.OutboundSend{
			Channel: "larkcli", OptionKey: "bot_invite", Target: "oc_inv_revoked",
			Text: "Blocked revoked", RequestKey: "req_revoked",
		})
		if err != nil || resRevoked.Outcome != connectorwire.OutboundOutcomeRefused {
			t.Fatalf("revoked bot_invite = (%+v, %v)", resRevoked, err)
		}
		if delta := strings.TrimPrefix(readLog(), before); strings.Contains(delta, "chat.members create") {
			t.Fatalf("revoked chat eligibility must block before chat.members create:\n%s", delta)
		}
	})

	// 8. FreshAuthStatus at send time catches revoked write scope or expired login within the 30s auth cache TTL.
	t.Run("fresh_auth_rejects_revoked_scope_or_expiry_within_cache_ttl", func(t *testing.T) {
		for _, tc := range []struct {
			name        string
			afterMode   string
			wantOutcome connectorwire.OutboundOutcome
			wantReason  string
		}{
			{
				name:        "revoked_write_scope",
				afterMode:   "no_write_scope",
				wantOutcome: connectorwire.OutboundOutcomeRefused,
				wantReason:  i18n.T(i18n.En, "assistant-outbound.larkcli_missing_permission"),
			},
			{
				name:        "expired_login",
				afterMode:   "expired",
				wantOutcome: connectorwire.OutboundOutcomeUnavailable,
				wantReason:  i18n.T(i18n.En, "assistant-outbound.larkcli_not_signed_in"),
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Setenv("LARKCLI_INVITE_AUTH", "write_only")
				_ = os.Remove(joinedFlag)
				c := newConn()
				// Warm the 30s auth status cache via PrepareOutbound.
				prep, err := c.PrepareOutbound(enCtx, connectorwire.OutboundPrepare{
					Channel: "larkcli", Target: "oc_inv_group_ok", Text: "Warm auth cache",
				})
				if err != nil || findOpt(prep.Options, "bot_invite") == nil {
					t.Fatalf("warm prepare = (%+v, %v)", prep, err)
				}
				// Mutate auth state within TTL without resetting runner cache.
				t.Setenv("LARKCLI_INVITE_AUTH", tc.afterMode)
				before := readLog()
				res, err := c.SendOutbound(enCtx, connectorwire.OutboundSend{
					Channel: "larkcli", OptionKey: "bot_invite", Target: "oc_inv_group_ok",
					Text: "Must recheck auth", RequestKey: "req_fresh_auth_" + tc.name,
				})
				if err != nil || res.Outcome != tc.wantOutcome || res.Reason != tc.wantReason {
					t.Fatalf("SendOutbound(%s) = (%+v, %v), want (%v, %q)", tc.name, res, err, tc.wantOutcome, tc.wantReason)
				}
				if delta := strings.TrimPrefix(readLog(), before); strings.Contains(delta, "chat.members create") || strings.Contains(delta, "+messages-send") {
					t.Fatalf("stale auth cache allowed invite/send after %s:\n%s", tc.name, delta)
				}
			})
		}
	})
}
