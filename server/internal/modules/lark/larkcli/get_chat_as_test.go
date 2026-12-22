package larkcli

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

func writeFakeGetChatCLI(t *testing.T, logPath string) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "fake-lark-cli.sh")
	script := `#!/bin/sh
set -eu
printf '%s\n' "$*" >> "` + logPath + `"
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
  bot:oc_example_not_in_chat)
    printf '%s\n' '{"code":230002,"msg":"Bot not in the chat"}' >&2
    exit 1
    ;;
  bot:oc_example_exit0_not_in_chat)
    printf '%s\n' '{"ok":false,"code":230002,"msg":"Bot not in the chat"}'
    exit 0
    ;;
  user:oc_example_exit0_user_230002)
    printf '%s\n' '{"ok":false,"code":230002,"msg":"Bot not in the chat"}'
    exit 0
    ;;
  bot:oc_example_exit0_error_other)
    printf '%s\n' '{"ok":false,"error":{"type":"rate_limit","subtype":"rate_limited","message":"slow down"}}'
    exit 0
    ;;
  bot:oc_example_transient)
    printf '%s\n' '{"error":{"type":"rate_limit","subtype":"rate_limited","message":"slow down"}}' >&2
    exit 4
    ;;
  *)
    printf '{"ok":true,"data":{"chat_id":"%s","name":"Example %s","chat_mode":"group","chat_type":"group"}}\n' "$chat" "$ident"
    ;;
esac
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin
}

func TestGetChatAsValidationClassificationAndBoundedCache(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "cli.log")
	bin := writeFakeGetChatCLI(t, logPath)

	var mu sync.Mutex
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	r := New(Config{
		Bin:     bin,
		Profile: "example",
		Timeout: 2 * time.Second,
		Now: func() time.Time {
			mu.Lock()
			defer mu.Unlock()
			return now
		},
	})

	// Rejects invalid identities and adversarial chat IDs without spawning CLI.
	for _, bad := range []string{"", "admin", "owner", "bot "} {
		if _, err := r.GetChatAs(context.Background(), bad, "oc_example_group"); !errors.Is(err, ErrInvalidIdentity) {
			t.Fatalf("GetChatAs(%q) err = %v, want ErrInvalidIdentity", bad, err)
		}
	}
	for _, badChat := range []string{
		"",
		" ",
		"--help",
		"-v",
		"_leading_underscore",
		"oc_example\x00group",
		"oc_example group",
		"oc_example\ngroup",
		"../etc/passwd",
		"oc_example/sub",
		strings.Repeat("a", maxChatIDLen+1),
	} {
		if _, err := r.GetChatAs(context.Background(), "bot", badChat); !errors.Is(err, ErrInvalidChatID) {
			t.Fatalf("GetChatAs(bot, %q) err = %v, want ErrInvalidChatID", badChat, err)
		}
	}
	if _, err := os.Stat(logPath); err == nil {
		t.Fatal("invalid identity/chat_id must not spawn CLI")
	}

	// Success is cached within TTL and keyed by identity.
	chat, err := r.GetChatAs(context.Background(), "bot", "oc_example_group")
	if err != nil || chat.Name != "Example bot" || chat.ChatID != "oc_example_group" {
		t.Fatalf("GetChatAs(bot) = %+v, err=%v", chat, err)
	}
	chat2, err := r.GetChatAs(context.Background(), "bot", "oc_example_group")
	if err != nil || chat2.Name != "Example bot" {
		t.Fatalf("cached GetChatAs(bot) = %+v, err=%v", chat2, err)
	}
	userChat, err := r.GetChatAs(context.Background(), "user", "oc_example_group")
	if err != nil || userChat.Name != "Example user" {
		t.Fatalf("GetChatAs(user) = %+v, err=%v", userChat, err)
	}

	lines := func() int {
		b, err := os.ReadFile(logPath)
		if err != nil {
			return 0
		}
		trimmed := strings.TrimSpace(string(b))
		if trimmed == "" {
			return 0
		}
		return len(strings.Split(trimmed, "\n"))
	}
	if got := lines(); got != 2 {
		t.Fatalf("cli invocations = %d, want 2 (1 bot + 1 user, cached hit)", got)
	}

	// KindBotNotInChat is classified and cached within TTL.
	_, err = r.GetChatAs(context.Background(), "bot", "oc_example_not_in_chat")
	if KindOf(err) != KindBotNotInChat {
		t.Fatalf("GetChatAs(not in chat) kind = %v, err=%v, want KindBotNotInChat", KindOf(err), err)
	}
	_, err = r.GetChatAs(context.Background(), "bot", "oc_example_not_in_chat")
	if KindOf(err) != KindBotNotInChat {
		t.Fatalf("cached GetChatAs(not in chat) kind = %v, err=%v", KindOf(err), err)
	}
	if got := lines(); got != 3 {
		t.Fatalf("cli invocations after cached bot_not_in_chat = %d, want 3", got)
	}

	// Transient errors (rate_limited) are NOT cached.
	_, err = r.GetChatAs(context.Background(), "bot", "oc_example_transient")
	if KindOf(err) != KindRateLimited {
		t.Fatalf("GetChatAs(transient) kind = %v, err=%v", KindOf(err), err)
	}
	_, err = r.GetChatAs(context.Background(), "bot", "oc_example_transient")
	if KindOf(err) != KindRateLimited {
		t.Fatalf("second GetChatAs(transient) kind = %v, err=%v", KindOf(err), err)
	}
	if got := lines(); got != 5 {
		t.Fatalf("transient error must not be cached: invocations = %d, want 5", got)
	}

	// Advancing past TTL expires the cached entry.
	mu.Lock()
	now = now.Add(46 * time.Second)
	mu.Unlock()
	if _, err := r.GetChatAs(context.Background(), "bot", "oc_example_group"); err != nil {
		t.Fatal(err)
	}
	if got := lines(); got != 6 {
		t.Fatalf("expired entry should re-fetch: invocations = %d, want 6", got)
	}

	// invalidateAuth clears cached entries immediately.
	r.invalidateAuth()
	if _, err := r.GetChatAs(context.Background(), "bot", "oc_example_group"); err != nil {
		t.Fatal(err)
	}
	if got := lines(); got != 7 {
		t.Fatalf("invalidated entry should re-fetch: invocations = %d, want 7", got)
	}

	// Exit-0 JSON error envelopes must never poison the cache as a valid chat.
	_, err = r.GetChatAs(context.Background(), "bot", "oc_example_exit0_not_in_chat")
	if KindOf(err) != KindBotNotInChat {
		t.Fatalf("exit-0 230002 kind = %v, err=%v, want KindBotNotInChat", KindOf(err), err)
	}
	// Cached as KindBotNotInChat for bot, never as a valid Chat.
	_, err = r.GetChatAs(context.Background(), "bot", "oc_example_exit0_not_in_chat")
	if KindOf(err) != KindBotNotInChat {
		t.Fatalf("cached exit-0 230002 kind = %v, err=%v, want KindBotNotInChat", KindOf(err), err)
	}
	if got := lines(); got != 8 {
		t.Fatalf("exit-0 bot_not_in_chat cached hit invocations = %d, want 8", got)
	}
	// Exit-0 230002 under user identity must NOT cache KindBotNotInChat.
	_, err = r.GetChatAs(context.Background(), "user", "oc_example_exit0_user_230002")
	if KindOf(err) != KindBotNotInChat {
		t.Fatalf("user exit-0 230002 kind = %v, err=%v", KindOf(err), err)
	}
	_, err = r.GetChatAs(context.Background(), "user", "oc_example_exit0_user_230002")
	if KindOf(err) != KindBotNotInChat {
		t.Fatalf("second user exit-0 230002 kind = %v, err=%v", KindOf(err), err)
	}
	if got := lines(); got != 10 {
		t.Fatalf("user identity must not cache KindBotNotInChat: invocations = %d, want 10", got)
	}
	// Exit-0 rate-limit error JSON is classified and never cached.
	_, err = r.GetChatAs(context.Background(), "bot", "oc_example_exit0_error_other")
	if KindOf(err) != KindRateLimited {
		t.Fatalf("exit-0 rate_limited kind = %v, err=%v", KindOf(err), err)
	}
	_, err = r.GetChatAs(context.Background(), "bot", "oc_example_exit0_error_other")
	if KindOf(err) != KindRateLimited {
		t.Fatalf("second exit-0 rate_limited kind = %v, err=%v", KindOf(err), err)
	}
	if got := lines(); got != 12 {
		t.Fatalf("exit-0 rate_limited must not cache: invocations = %d, want 12", got)
	}

	// Verify CLI was invoked with --chat-id=<id> flag form.
	if rawLog, readErr := os.ReadFile(logPath); readErr != nil || !strings.Contains(string(rawLog), "--chat-id=oc_example_group") {
		t.Fatalf("expected --chat-id=oc_example_group in cli log, got %q (err=%v)", string(rawLog), readErr)
	}
}

func TestGetChatAsRedactedStubBotDMAndInvalidateChatCache(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX fake lark-cli script requires /bin/sh")
	}
	dir := t.TempDir()
	logPath := filepath.Join(dir, "stub.log")
	stateFile := filepath.Join(dir, "bot_joined")
	bin := filepath.Join(dir, "fake-lark-stub.sh")
	script := `#!/bin/sh
set -eu
printf '%s\n' "$*" >> "` + logPath + `"
if [ "${1:-}" = "--profile" ]; then
  shift 2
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
    bot:oc_test_stub_private|bot:oc_test_stub_public|bot:oc_test_stub_topic)
      printf '%s\n' '{"ok":true,"data":{"agent_count":"0","avatar":"https://example.invalid/avatar.png","bot_count":"0","chat_status":"normal","i18n_names":{"en_us":"","ja_jp":"","zh_cn":""},"name":"Test Group","user_count":"0"}}'
      ;;
    bot:oc_test_stub_numeric_zero)
      printf '%s\n' '{"ok":true,"data":{"agent_count":0,"avatar":"","bot_count":0,"chat_status":"normal","name":"Numeric Zero","user_count":0}}'
      ;;
    bot:oc_test_stub_nonzero_users)
      printf '%s\n' '{"ok":true,"data":{"avatar":"","bot_count":"0","chat_status":"normal","name":"Nonzero Users","user_count":"12"}}'
      ;;
    bot:oc_test_public_zero_bots)
      printf '%s\n' '{"ok":true,"data":{"chat_id":"oc_test_public_zero_bots","name":"Public Zero Bots","chat_mode":"group","chat_type":"public","owner_id":"ou_test_owner_1","user_count":"15","bot_count":"0","chat_status":"normal"}}'
      ;;
    bot:oc_test_topic_zero_bots)
      printf '%s\n' '{"ok":true,"data":{"chat_id":"oc_test_topic_zero_bots","name":"Topic Zero Bots","chat_mode":"topic","chat_type":"private","owner_id":"ou_test_owner_1","user_count":"4","bot_count":"0","chat_status":"normal"}}'
      ;;
    bot:oc_test_hide_member_count_only_owner)
      printf '%s\n' '{"ok":true,"data":{"chat_id":"oc_test_hide_member_count_only_owner","name":"Hidden Count Group","chat_mode":"group","chat_type":"private","owner_id":"ou_test_owner_1","hide_member_count_setting":"only_owner","user_count":"0","bot_count":"0","chat_status":"normal"}}'
      ;;
    bot:oc_test_hide_member_count_all_members)
      printf '%s\n' '{"ok":true,"data":{"chat_id":"oc_test_hide_member_count_all_members","name":"Visible Zero Bots","chat_mode":"group","chat_type":"private","owner_id":"ou_test_owner_1","hide_member_count_setting":"all_members","user_count":"3","bot_count":"0","chat_status":"normal"}}'
      ;;
    bot:oc_test_empty_data)
      printf '%s\n' '{"ok":true,"data":{}}'
      ;;
    bot:oc_test_in_group)
      printf '%s\n' '{"ok":true,"data":{"chat_id":"oc_test_in_group","name":"Joined Team","chat_mode":"group","chat_type":"private","owner_id":"ou_test_owner_1","add_member_permission":"all_members","membership_approval":"no_approval_required","user_count":"8","bot_count":"1","agent_count":"0","chat_status":"normal"}}'
      ;;
    bot:oc_test_in_topic)
      printf '%s\n' '{"ok":true,"data":{"chat_id":"oc_test_in_topic","name":"Joined Topic","chat_mode":"topic","chat_type":"private","owner_id":"ou_test_owner_1","user_count":"5","bot_count":"1","chat_status":"normal"}}'
      ;;
    bot:oc_test_bot_dm_real)
      printf '%s\n' '{"ok":true,"data":{"avatar":"","bot_count":"0","chat_mode":"p2p","chat_status":"normal","chat_type":"private","description":"","external":false,"name":"","owner_id":"","user_count":"0"}}'
      ;;
    bot:oc_test_bot_dm_type_only)
      printf '%s\n' '{"ok":true,"data":{"chat_type":"p2p","bot_count":"0","user_count":"0"}}'
      ;;
    bot:oc_test_bot_dm_target)
      printf '%s\n' '{"ok":true,"data":{"p2p_target_type":"user","p2p_target_id":"ou_test_user_1","bot_count":"0","user_count":"0"}}'
      ;;
    bot:ou_test_user_1)
      printf '%s\n' '{"ok":true,"data":{"chat_mode":"p2p","chat_type":"p2p","bot_count":"0","user_count":"0"}}'
      ;;
    bot:oc_test_join_transition)
      if [ -f "` + stateFile + `" ]; then
        printf '%s\n' '{"ok":true,"data":{"chat_id":"oc_test_join_transition","name":"Now Joined","chat_mode":"group","chat_type":"private","owner_id":"ou_test_owner_1","bot_count":"1","user_count":"3","chat_status":"normal"}}'
      else
        printf '%s\n' '{"ok":true,"data":{"agent_count":"0","avatar":"","bot_count":"0","chat_status":"normal","i18n_names":{},"name":"Not Yet Joined","user_count":"0"}}'
      fi
      ;;
    user:oc_test_stub_private)
      printf '%s\n' '{"ok":true,"data":{"agent_count":"0","avatar":"","bot_count":"0","chat_status":"normal","name":"Test Group","user_count":"0"}}'
      ;;
    bot:oc_test_auth_expired)
      printf '%s\n' '{"error":{"type":"authentication","subtype":"token_expired","message":"token expired"}}' >&2
      exit 1
      ;;
    bot:oc_test_rate_limited)
      printf '%s\n' '{"error":{"type":"rate_limit","subtype":"rate_limited","message":"too many requests"}}' >&2
      exit 4
      ;;
    bot:oc_test_network_fail)
      printf '%s\n' 'dial tcp: connection refused' >&2
      exit 1
      ;;
    bot:oc_test_err_230002)
      printf '%s\n' '{"code":230002,"msg":"Bot not in the chat"}' >&2
      exit 1
      ;;
    *)
      printf '{"ok":true,"data":{"chat_id":"%s","name":"Default","chat_mode":"group","chat_type":"group"}}\n' "$chat"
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
    oc_test_bots_present)
      printf '%s\n' '{"ok":true,"data":{"items":[{"bot_id":"ou_test_bot_1","bot_name":"Persona"},{"bot_id":"ou_test_other_bot","bot_name":"Other"}]}}'
      ;;
    oc_test_bots_empty)
      printf '%s\n' '{"ok":true,"data":{"items":[]}}'
      ;;
    oc_test_bots_has_more)
      printf '%s\n' '{"ok":true,"data":{"items":[{"bot_id":"ou_test_other_bot","bot_name":"Other"}],"has_more":true}}'
      ;;
    oc_test_bots_missing_items)
      printf '%s\n' '{"ok":true,"data":{}}'
      ;;
    oc_test_bots_bad_id)
      printf '%s\n' '{"ok":true,"data":{"items":[{"bot_id":"cli_not_open_id","bot_name":"Other"}]}}'
      ;;
    oc_test_bots_exit0_err)
      printf '%s\n' '{"ok":false,"error":{"type":"permission","subtype":"missing_scope","message":"missing required scope(s): im:chat.members:read"}}'
      ;;
    *)
      printf '%s\n' '{"ok":true,"data":{"items":[]}}'
      ;;
  esac
  exit 0
fi
printf '%s\n' '{"ok":true,"data":{}}'
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	r := New(Config{
		Bin:     bin,
		Profile: "example",
		Timeout: 2 * time.Second,
		Now: func() time.Time {
			mu.Lock()
			defer mu.Unlock()
			return now
		},
	})
	countCalls := func(substr string) int {
		b, err := os.ReadFile(logPath)
		if err != nil {
			return 0
		}
		n := 0
		for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
			if line != "" && strings.Contains(line, substr) {
				n++
			}
		}
		return n
	}

	ctx := context.Background()

	// 1. Redacted stubs and explicit zero-bot groups classify as KindBotNotInChat and never cache as positive Chat.
	for _, chatID := range []string{
		"oc_test_stub_private",
		"oc_test_stub_public",
		"oc_test_stub_topic",
		"oc_test_stub_numeric_zero",
		"oc_test_stub_nonzero_users",
		"oc_test_public_zero_bots",
		"oc_test_topic_zero_bots",
		"oc_test_hide_member_count_all_members",
	} {
		chat, err := r.GetChatAs(ctx, "bot", chatID)
		if KindOf(err) != KindBotNotInChat || chat.ChatID != "" {
			t.Fatalf("GetChatAs(bot, %s) = (%+v, %v), want KindBotNotInChat", chatID, chat, err)
		}
		// Repeated read within TTL returns cached KindBotNotInChat without re-spawning CLI.
		chat2, err2 := r.GetChatAs(ctx, "bot", chatID)
		if KindOf(err2) != KindBotNotInChat || chat2.ChatID != "" {
			t.Fatalf("cached GetChatAs(bot, %s) = (%+v, %v), want KindBotNotInChat", chatID, chat2, err2)
		}
		if got := countCalls("--chat-id=" + chatID + " --as bot"); got != 1 {
			t.Fatalf("stub %s spawned %d times, want 1", chatID, got)
		}
	}

	// User identity is never misclassified as KindBotNotInChat.
	if chat, err := r.GetChatAs(ctx, "user", "oc_test_stub_private"); err != nil || chat.ChatID != "oc_test_stub_private" {
		t.Fatalf("GetChatAs(user, oc_test_stub_private) = (%+v, %v), want nil err", chat, err)
	}

	// Completely empty data:{} returns KindOther and is NOT cached.
	for i := range 2 {
		if _, err := r.GetChatAs(ctx, "bot", "oc_test_empty_data"); KindOf(err) != KindOther {
			t.Fatalf("iter %d empty data kind = %v, want KindOther", i, KindOf(err))
		}
	}
	if got := countCalls("--chat-id=oc_test_empty_data"); got != 2 {
		t.Fatalf("empty data must not be cached: calls = %d, want 2", got)
	}

	// 2. Real bot-in-group, topic-group, and hide_member_count_setting=only_owner responses succeed and are cached positively.
	for _, tc := range []struct {
		chatID   string
		wantMode string
		wantName string
	}{
		{"oc_test_in_group", "group", "Joined Team"},
		{"oc_test_in_topic", "topic", "Joined Topic"},
		{"oc_test_hide_member_count_only_owner", "group", "Hidden Count Group"},
	} {
		chat, err := r.GetChatAs(ctx, "bot", tc.chatID)
		if err != nil || chat.ChatMode != tc.wantMode || chat.Name != tc.wantName {
			t.Fatalf("GetChatAs(bot, %s) = (%+v, %v)", tc.chatID, chat, err)
		}
		if _, err := r.GetChatAs(ctx, "bot", tc.chatID); err != nil {
			t.Fatalf("cached GetChatAs(bot, %s) err = %v", tc.chatID, err)
		}
		if got := countCalls("--chat-id=" + tc.chatID); got != 1 {
			t.Fatalf("positive chat %s spawned %d times, want 1", tc.chatID, got)
		}
	}

	// 3. Bot DM / P2P (including zero counts, empty owner/name, and ou_ target) are NEVER falsely disabled.
	for _, chatID := range []string{
		"oc_test_bot_dm_real",
		"oc_test_bot_dm_type_only",
		"oc_test_bot_dm_target",
		"ou_test_user_1",
	} {
		chat, err := r.GetChatAs(ctx, "bot", chatID)
		if err != nil || chat.ChatID != chatID {
			t.Fatalf("Bot DM GetChatAs(bot, %s) = (%+v, %v), want valid chat", chatID, chat, err)
		}
		if got := countCalls("--chat-id=" + chatID); got != 1 {
			t.Fatalf("Bot DM %s spawned %d times, want 1", chatID, got)
		}
	}

	// Negative cache expires after failureTTL (5s) while positive cache stays fresh.
	mu.Lock()
	now = now.Add(6 * time.Second)
	mu.Unlock()
	if _, err := r.GetChatAs(ctx, "bot", "oc_test_stub_private"); KindOf(err) != KindBotNotInChat {
		t.Fatalf("post-failureTTL stub kind = %v, want KindBotNotInChat", KindOf(err))
	}
	if got := countCalls("--chat-id=oc_test_stub_private --as bot"); got != 2 {
		t.Fatalf("negative stub cache should expire after 5s: calls = %d, want 2", got)
	}
	if _, err := r.GetChatAs(ctx, "bot", "oc_test_in_group"); err != nil {
		t.Fatalf("positive chat at 6s err = %v", err)
	}
	if got := countCalls("--chat-id=oc_test_in_group"); got != 1 {
		t.Fatalf("positive chat cache should remain fresh at 6s: calls = %d, want 1", got)
	}

	// 4. InvalidateChatCache clears cached negative and positive state without affecting other chats.
	var nilRunner *Runner
	nilRunner.InvalidateChatCache("oc_test_join_transition")

	if _, err := r.GetChatAs(ctx, "bot", "oc_test_join_transition"); KindOf(err) != KindBotNotInChat {
		t.Fatalf("pre-join kind = %v, want KindBotNotInChat", KindOf(err))
	}
	// Bot joins the group; before invalidation negative cache holds.
	if err := os.WriteFile(stateFile, []byte("joined"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := r.GetChatAs(ctx, "bot", "oc_test_join_transition"); KindOf(err) != KindBotNotInChat {
		t.Fatalf("cached pre-join kind = %v, want KindBotNotInChat", KindOf(err))
	}
	// After InvalidateChatCache, GetChatAs immediately re-queries and sees the bot is in chat.
	r.InvalidateChatCache("oc_test_join_transition")
	joined, err := r.GetChatAs(ctx, "bot", "oc_test_join_transition")
	if err != nil || joined.Name != "Now Joined" || joined.ChatMode != "group" {
		t.Fatalf("post-invalidate GetChatAs = (%+v, %v), want Now Joined", joined, err)
	}
	if got := countCalls("--chat-id=oc_test_join_transition"); got != 2 {
		t.Fatalf("join transition calls = %d, want 2", got)
	}
	// Unrelated cached chat stays cached across targeted InvalidateChatCache.
	if _, err := r.GetChatAs(ctx, "bot", "oc_test_in_group"); err != nil {
		t.Fatal(err)
	}
	if got := countCalls("--chat-id=oc_test_in_group"); got != 1 {
		t.Fatalf("unrelated chat evicted by InvalidateChatCache: calls = %d, want 1", got)
	}
	// Bot leaves; InvalidateChatCache drops stale positive cache.
	if err := os.Remove(stateFile); err != nil {
		t.Fatal(err)
	}
	r.InvalidateChatCache("oc_test_join_transition")
	if _, err := r.GetChatAs(ctx, "bot", "oc_test_join_transition"); KindOf(err) != KindBotNotInChat {
		t.Fatalf("post-leave kind = %v, want KindBotNotInChat", KindOf(err))
	}

	// 5. Non-stub errors preserve exact existing classification and caching rules.
	for _, tc := range []struct {
		chatID     string
		wantKind   ErrorKind
		wantCached bool
	}{
		{"oc_test_auth_expired", KindExpired, false},
		{"oc_test_rate_limited", KindRateLimited, false},
		{"oc_test_network_fail", KindOther, false},
		{"oc_test_err_230002", KindBotNotInChat, true},
	} {
		for range 2 {
			if _, err := r.GetChatAs(ctx, "bot", tc.chatID); KindOf(err) != tc.wantKind {
				t.Fatalf("GetChatAs(bot, %s) kind = %v, want %v", tc.chatID, KindOf(err), tc.wantKind)
			}
		}
		wantCalls := 2
		if tc.wantCached {
			wantCalls = 1
		}
		if got := countCalls("--chat-id=" + tc.chatID); got != wantCalls {
			t.Fatalf("error chat %s calls = %d, want %d", tc.chatID, got, wantCalls)
		}
	}

	// 6. ChatBotOpenIDsAs validates inputs and handles complete, empty, and incomplete/error payloads safely.
	if _, err := r.ChatBotOpenIDsAs(ctx, "admin", "oc_test_bots_present"); !errors.Is(err, ErrInvalidIdentity) {
		t.Fatalf("invalid identity err = %v, want ErrInvalidIdentity", err)
	}
	if _, err := r.ChatBotOpenIDsAs(ctx, "user", "ou_not_a_chat"); !errors.Is(err, ErrInvalidChatID) {
		t.Fatalf("non-oc chat err = %v, want ErrInvalidChatID", err)
	}
	bots, err := r.ChatBotOpenIDsAs(ctx, "user", "oc_test_bots_present")
	if err != nil || len(bots) != 2 || bots[0] != "ou_test_bot_1" || bots[1] != "ou_test_other_bot" {
		t.Fatalf("ChatBotOpenIDsAs(present) = (%v, %v)", bots, err)
	}
	emptyBots, err := r.ChatBotOpenIDsAs(ctx, "user", "oc_test_bots_empty")
	if err != nil || len(emptyBots) != 0 {
		t.Fatalf("ChatBotOpenIDsAs(empty) = (%v, %v)", emptyBots, err)
	}
	for _, tc := range []struct {
		chatID   string
		wantKind ErrorKind
	}{
		{"oc_test_bots_has_more", KindOther},
		{"oc_test_bots_missing_items", KindOther},
		{"oc_test_bots_bad_id", KindOther},
		{"oc_test_bots_exit0_err", KindMissingPermission},
	} {
		if _, err := r.ChatBotOpenIDsAs(ctx, "user", tc.chatID); KindOf(err) != tc.wantKind {
			t.Fatalf("ChatBotOpenIDsAs(%s) kind = %v, want %v (err=%v)", tc.chatID, KindOf(err), tc.wantKind, err)
		}
	}
}

func TestGetChatInviteMetaAsUserAndAddChatBotAsUser(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX fake lark-cli script requires /bin/sh")
	}
	dir := t.TempDir()
	logPath := filepath.Join(dir, "invite.log")
	bin := filepath.Join(dir, "fake-lark-invite.sh")
	script := `#!/bin/sh
set -eu
printf '%s\n' "$*" >> "` + logPath + `"
if [ "${1:-}" = "--profile" ]; then
  shift 2
fi
if [ "${1:-}" = "im" ] && [ "${2:-}" = "chats" ] && [ "${3:-}" = "get" ]; then
  chat=""
  uidtype=""
  ident=""
  prev=""
  for arg in "$@"; do
    case "$arg" in
      --chat-id=*) chat="${arg#--chat-id=}" ;;
      --user-id-type=*) uidtype="${arg#--user-id-type=}" ;;
    esac
    if [ "$prev" = "--as" ]; then ident="$arg"; fi
    prev="$arg"
  done
  if [ "$ident" != "user" ] || [ "$uidtype" != "open_id" ]; then
    printf '%s\n' '{"ok":false,"error":{"type":"validation","message":"bad flags"}}'
    exit 0
  fi
  case "$chat" in
    oc_test_meta_ok)
      printf '%s\n' '{"ok":true,"data":{"name":"Team Group","chat_mode":"group","chat_type":"private","chat_status":"normal","external":false,"membership_approval":"no_approval_required","add_member_permission":"only_owner","owner_id":"ou_test_owner","owner_id_type":"open_id"}}'
      ;;
    oc_test_meta_missing_scope)
      printf '%s\n' '{"ok":false,"code":99991672,"error":{"type":"permission","subtype":"missing_scope","missing_scopes":["im:chat:read"]}}'
      ;;
    oc_test_meta_bad_json)
      printf '%s\n' 'not-json'
      ;;
    *)
      printf '%s\n' '{"ok":true,"data":{"name":"Default","chat_mode":"group","external":false,"membership_approval":"no_approval_required","add_member_permission":"all_members"}}'
      ;;
  esac
  exit 0
fi
if [ "${1:-}" = "im" ] && [ "${2:-}" = "chat.members" ] && [ "${3:-}" = "create" ]; then
  chat=""
  mtype=""
  stype=""
  data=""
  ident=""
  prev=""
  for arg in "$@"; do
    case "$arg" in
      --chat-id=*) chat="${arg#--chat-id=}" ;;
      --member-id-type=*) mtype="${arg#--member-id-type=}" ;;
      --succeed-type=*) stype="${arg#--succeed-type=}" ;;
    esac
    if [ "$prev" = "--data" ]; then data="$arg"; fi
    if [ "$prev" = "--as" ]; then ident="$arg"; fi
    prev="$arg"
  done
  if [ "$ident" != "user" ] || [ "$mtype" != "app_id" ] || [ "$stype" != "2" ]; then
    printf '%s\n' '{"ok":false,"error":{"type":"validation","message":"unexpected invite flags"}}' >&2
    exit 2
  fi
  case "$chat" in
    oc_test_invite_ok)
      printf '%s\n' '{"ok":true,"data":{"invalid_id_list":[],"not_existed_id_list":[],"pending_approval_id_list":[]}}'
      ;;
    oc_test_invite_idempotent)
      printf '%s\n' '{"ok":true,"data":{}}'
      ;;
    oc_test_invite_pending)
      printf '%s\n' '{"ok":true,"data":{"pending_approval_id_list":["cli_test_bot_1"]}}'
      ;;
    oc_test_invite_invalid_id)
      printf '%s\n' '{"ok":true,"data":{"invalid_id_list":["cli_test_bot_1"]}}'
      ;;
    oc_test_invite_not_existed)
      printf '%s\n' '{"ok":true,"data":{"not_existed_id_list":["cli_test_bot_1"]}}'
      ;;
    oc_test_invite_dry_run)
      printf '%s\n' '{"ok":true,"dry_run":true,"data":{}}'
      ;;
    oc_test_invite_exit0_scope)
      printf '%s\n' '{"ok":false,"code":99991672,"error":{"type":"permission","subtype":"missing_scope","missing_scopes":["im:chat.members:write_only"]}}'
      ;;
    oc_test_invite_exit1_scope)
      printf '%s\n' '{"code":99991672,"error":{"type":"permission","subtype":"missing_scope","missing_scopes":["im:chat.members:write_only"]}}' >&2
      exit 1
      ;;
    *)
      printf '{"ok":true,"data":{"echo":"%s"}}\n' "$data"
      ;;
  esac
  exit 0
fi
exit 9
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	r := New(Config{Bin: bin, Profile: "example", Timeout: 3 * time.Second})
	ctx := context.Background()

	// Input validation fails closed without spawning CLI.
	for _, badChat := range []string{"", "ou_user_1", "--flag", "oc_", "oc_bad space"} {
		if _, err := r.GetChatInviteMetaAsUser(ctx, badChat); !errors.Is(err, ErrInvalidChatID) {
			t.Fatalf("GetChatInviteMetaAsUser(%q) err = %v, want ErrInvalidChatID", badChat, err)
		}
		if err := r.AddChatBotAsUser(ctx, badChat, "cli_test_bot_1"); !errors.Is(err, ErrInvalidChatID) {
			t.Fatalf("AddChatBotAsUser(%q) err = %v, want ErrInvalidChatID", badChat, err)
		}
	}
	for _, badApp := range []string{"", "cli_", "app_123", `cli_bad"quote`, "cli_has space"} {
		if err := r.AddChatBotAsUser(ctx, "oc_test_invite_ok", badApp); !errors.Is(err, ErrInvalidAppID) {
			t.Fatalf("AddChatBotAsUser(app=%q) err = %v, want ErrInvalidAppID", badApp, err)
		}
	}
	if _, err := os.Stat(logPath); err == nil {
		t.Fatal("invalid inputs must not spawn CLI")
	}

	// GetChatInviteMetaAsUser decodes live metadata and classifies errors.
	meta, err := r.GetChatInviteMetaAsUser(ctx, "oc_test_meta_ok")
	if err != nil || meta.Name() != "Team Group" || meta.ChatMode() != "group" {
		t.Fatalf("GetChatInviteMetaAsUser = (%+v, %v)", meta, err)
	}
	if _, err := r.GetChatInviteMetaAsUser(ctx, "oc_test_meta_missing_scope"); KindOf(err) != KindMissingPermission {
		t.Fatalf("missing scope err = %v, want KindMissingPermission", err)
	}
	if _, err := r.GetChatInviteMetaAsUser(ctx, "oc_test_meta_bad_json"); KindOf(err) != KindOther {
		t.Fatalf("bad json err = %v, want KindOther", err)
	}

	// AddChatBotAsUser handles success, idempotent already-joined, pending approval, and rejection cleanly.
	if err := r.AddChatBotAsUser(ctx, "oc_test_invite_ok", "cli_test_bot_1"); err != nil {
		t.Fatalf("AddChatBotAsUser(ok) err = %v", err)
	}
	if err := r.AddChatBotAsUser(ctx, "oc_test_invite_idempotent", "cli_test_bot_1"); err != nil {
		t.Fatalf("AddChatBotAsUser(idempotent) err = %v", err)
	}
	if err := r.AddChatBotAsUser(ctx, "oc_test_invite_pending", "cli_test_bot_1"); !errors.Is(err, ErrBotInvitePendingApproval) {
		t.Fatalf("AddChatBotAsUser(pending) err = %v, want ErrBotInvitePendingApproval", err)
	}
	for _, chatID := range []string{"oc_test_invite_invalid_id", "oc_test_invite_not_existed", "oc_test_invite_dry_run"} {
		if err := r.AddChatBotAsUser(ctx, chatID, "cli_test_bot_1"); !errors.Is(err, ErrBotInviteRejected) {
			t.Fatalf("AddChatBotAsUser(%s) err = %v, want ErrBotInviteRejected", chatID, err)
		}
	}
	for _, chatID := range []string{"oc_test_invite_exit0_scope", "oc_test_invite_exit1_scope"} {
		if err := r.AddChatBotAsUser(ctx, chatID, "cli_test_bot_1"); KindOf(err) != KindMissingPermission {
			t.Fatalf("AddChatBotAsUser(%s) kind = %v, err=%v, want KindMissingPermission", chatID, KindOf(err), err)
		}
	}

	rawLog, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	wantLine := "--profile example im chat.members create --chat-id=oc_test_invite_ok --member-id-type=app_id --succeed-type=2 --data {\"id_list\":[\"cli_test_bot_1\"]} --as user --format json"
	if !strings.Contains(string(rawLog), wantLine) {
		t.Fatalf("CLI log missing exact invite invocation:\nwant: %s\ngot:\n%s", wantLine, string(rawLog))
	}
}
