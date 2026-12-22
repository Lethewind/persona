package larkcli

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/i18n"
	adapter "github.com/nwverse/persona/server/internal/modules/lark/larkcli"
)

func writeFakeMentionCLI(t *testing.T, logPath, sentPath string) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "fake-lark-mentions.sh")
	script := `#!/bin/sh
set -eu
printf '%s\n' "$*" >> "` + logPath + `"
if [ "${1:-}" = "--profile" ]; then
  shift 2
fi
if [ "${1:-}" = "auth" ] && [ "${2:-}" = "status" ]; then
  printf '%s\n' '{"appId":"cli_syn","brand":"feishu","identities":{"user":{"status":"ready","openId":"ou_synthetic_owner","userName":"Synthetic Owner","tokenStatus":"valid","scopes":["im:chat:read","im:message:readonly","im:message:send_as_user","im:chat.members:read"]}}}'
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
  if [ "$ident" = "user" ] && [ "${LARKCLI_USER_CHATS_GET_FAIL:-}" = "missing_scope" ]; then
    printf '%s\n' '{"ok":false,"error":{"type":"permission","subtype":"missing_scope","message":"missing required scope(s): im:chat:read","missing_scopes":["im:chat:read"]}}' >&2
    exit 3
  fi
  case "$chat" in
    oc_synthetic_dm)
      printf '%s\n' '{"ok":true,"data":{"chat_id":"oc_synthetic_dm","name":"Synthetic Peer","chat_mode":"p2p","chat_type":"p2p"}}'
      ;;
    *)
      printf '{"ok":true,"data":{"chat_id":"%s","name":"Synthetic Team","chat_mode":"group","chat_type":"private"}}\n' "$chat"
      ;;
  esac
  exit 0
fi
if [ "${1:-}" = "im" ] && [ "${2:-}" = "+chat-members-list" ]; then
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
  mode="${LARKCLI_MENTIONS_MODE:-full}"
  if [ "$ident" = "bot" ] && [ -n "${LARKCLI_MENTIONS_BOT_MODE:-}" ]; then
    mode="${LARKCLI_MENTIONS_BOT_MODE}"
  elif [ "$ident" = "user" ] && [ -n "${LARKCLI_MENTIONS_USER_MODE:-}" ]; then
    mode="${LARKCLI_MENTIONS_USER_MODE}"
  fi
  case "$mode" in
    full)
      printf '{"ok":true,"data":{"chat_id":"%s",%s}}\n' "$chat" '"users":[{"member_id":"ou_synthetic_alice","name":"Alice Chen"},{"member_id":"ou_synthetic_short_alice","name":"Alice"},{"member_id":"ou_synthetic_rd","name":"R&D <Core> \"A\" '\''B'\''"},{"member_id":"ou_synthetic_cjk_short","name":"所有"},{"member_id":"ou_synthetic_dup1","name":"Carol"},{"member_id":"ou_synthetic_dup2","name":"Carol"},{"member_id":"ou_synthetic_case1","name":"Dave"},{"member_id":"ou_synthetic_case2","name":"dave"},{"member_id":"ou_synthetic_cross_u","name":"Cross Bot"},{"member_id":"ou_synthetic_short_bob","name":"Bob"},{"member_id":"ou_synthetic_boblin1","name":"Bob Lin"},{"member_id":"ou_synthetic_boblin2","name":"Bob Lin"},{"member_id":"ou_synthetic_all_team","name":"all team"},{"member_id":"ou_synthetic_mixed_u","name":"MixedBot"}],"bots":[{"member_id":"ou_synthetic_helper_bot","app_id":"cli_syn_helper","name":"Helper Bot"},{"member_id":"cli_no_ou","app_id":"cli_no_ou","name":"NoOpenID Bot"},{"member_id":"ou_synthetic_cross_b","app_id":"cli_syn_cross","name":"cross bot"},{"member_id":"cli_mixed_no_ou","app_id":"cli_mixed_no_ou","name":"MixedBot"}],"user_total":14,"bot_total":4,"truncations":[],"has_more":false'
      ;;
    no_alice_chen)
      printf '{"ok":true,"data":{"chat_id":"%s","users":[{"member_id":"ou_synthetic_short_alice","name":"Alice"}],"bots":[],"user_total":1,"bot_total":0,"has_more":false}}\n' "$chat"
      ;;
    truncated)
      printf '%s\n' '⚠️  member list truncated by server security config: user bucket capped at 100 — the list is INCOMPLETE.' >&2
      printf '{"ok":true,"data":{"chat_id":"%s","users":[{"member_id":"ou_synthetic_alice","name":"Alice Chen"}],"bots":[],"user_total":100,"bot_total":0,"truncations":[{"limit":100,"member_type":"user"}],"has_more":false}}\n' "$chat"
      ;;
    has_more)
      printf '{"ok":true,"data":{"chat_id":"%s","users":[{"member_id":"ou_synthetic_alice","name":"Alice Chen"}],"bots":[],"user_total":1,"bot_total":0,"has_more":true}}\n' "$chat"
      ;;
    missing_scope)
      printf '%s\n' '{"ok":false,"error":{"type":"permission","subtype":"missing_scope","message":"missing required scope(s): im:chat.members:read","missing_scopes":["im:chat.members:read"]}}' >&2
      exit 3
      ;;
    error)
      printf '%s\n' '{"error":{"type":"rate_limit","subtype":"rate_limited","message":"too many requests"}}' >&2
      exit 4
      ;;
  esac
  exit 0
fi
if [ "${1:-}" = "im" ] && [ "${2:-}" = "+messages-mget" ]; then
  printf '%s\n' '{"ok":true,"data":{"messages":[{"message_id":"om_synthetic_parent","chat_id":"oc_synthetic_group","msg_type":"text","sender":{"name":"Alice Chen"},"content":"{\"text\":\"Parent\"}"}]}}'
  exit 0
fi
if [ "${1:-}" = "im" ] && { [ "${2:-}" = "+messages-send" ] || [ "${2:-}" = "+messages-reply" ]; }; then
  content=""
  msgtype=""
  ident=""
  prev=""
  for arg in "$@"; do
    if [ "$prev" = "--text" ]; then
      case "$arg" in
        @*) printf 'cannot read file "%s"\n' "${arg#@}" >&2; exit 2 ;;
        -) printf '%s\n' 'cannot read stdin' >&2; exit 2 ;;
      esac
      printf '%s\n' 'unexpected --text flag' >&2
      exit 2
    fi
    if [ "$prev" = "--msg-type" ]; then msgtype="$arg"; fi
    if [ "$prev" = "--content" ]; then content="$arg"; fi
    if [ "$prev" = "--as" ]; then ident="$arg"; fi
    prev="$arg"
  done
  if { [ "$msgtype" != "text" ] && [ "$msgtype" != "interactive" ]; } || [ -z "$content" ]; then
    printf '%s\n' 'missing --msg-type text|interactive --content' >&2
    exit 2
  fi
  printf '%s|%s|%s|%s' "${2}" "$ident" "$msgtype" "$content" > "` + sentPath + `"
  printf '%s\n' '{"ok":true,"data":{"message_id":"om_synthetic_sent_1"}}'
  exit 0
fi
printf '%s\n' '{"ok":true,"data":{}}'
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin
}

func TestLarkCLIRealMentionResolutionPrepareSendAndReply(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX fake lark-cli script requires /bin/sh")
	}
	dir := t.TempDir()
	logPath := filepath.Join(dir, "cli.log")
	sentPath := filepath.Join(dir, "sent.log")
	bin := writeFakeMentionCLI(t, logPath, sentPath)

	newConn := func() *Connector {
		return NewWithRunner(adapter.New(adapter.Config{Bin: bin, Profile: "example", Timeout: 5 * time.Second}))
	}
	readLastSentRecord := func(t *testing.T) (cmd, ident, msgType, content string) {
		t.Helper()
		b, err := os.ReadFile(sentPath)
		if err != nil {
			t.Fatal(err)
		}
		parts := strings.SplitN(string(b), "|", 4)
		if len(parts) != 4 {
			t.Fatalf("unexpected sent record %q", string(b))
		}
		return parts[0], parts[1], parts[2], parts[3]
	}
	readLastSent := func(t *testing.T) string {
		t.Helper()
		cmd, ident, msgType, content := readLastSentRecord(t)
		if msgType != "text" {
			t.Fatalf("sent msgType = %q, want text (content=%q)", msgType, content)
		}
		var payload struct {
			Text string `json:"text"`
		}
		if err := json.Unmarshal([]byte(content), &payload); err != nil {
			t.Fatalf("sent content not valid text JSON %q: %v", content, err)
		}
		return cmd + "|" + ident + "|" + payload.Text
	}
	readLog := func() string {
		b, _ := os.ReadFile(logPath)
		return string(b)
	}

	t.Run("PrepareOutbound suppresses false hint when resolved and surfaces only unresolved per identity", func(t *testing.T) {
		c := newConn()
		enCtx := i18n.With(context.Background(), i18n.En)

		// All numeric mentions (user + bot) resolve uniquely -> ZERO degradation hint on both bot and user.
		prepOK, err := c.PrepareOutbound(enCtx, connectorwire.OutboundPrepare{
			Channel: "lark",
			Target:  "oc_synthetic_group",
			Text:    "@Alice Chen @Helper Bot check",
			Mentions: []connectorwire.OutboundMention{
				{Ref: "7000000000000000001", Name: "Alice Chen"},
				{Ref: "7000000000000000002", Name: "Helper Bot"},
			},
		})
		if err != nil || len(prepOK.Options) != 2 {
			t.Fatalf("prepOK = %+v, err=%v", prepOK, err)
		}
		for _, opt := range prepOK.Options {
			if opt.Disabled || opt.Hint != "" {
				t.Fatalf("all-resolved option %s should be enabled with empty hint: %+v", opt.OptionKey, opt)
			}
		}

		// Partial resolution + reply_as_new: Alice Chen resolves; Carol (dup), Dave (case conflict), Cross Bot (user/bot collision), NoOpenID Bot (no ou_) degrade.
		prepPartial, err := c.PrepareOutbound(enCtx, connectorwire.OutboundPrepare{
			Channel: "lark",
			Target:  "oc_synthetic_group",
			ReplyTo: "700999",
			Text:    "@Alice Chen @Carol @Dave @Cross Bot @NoOpenID Bot",
			Mentions: []connectorwire.OutboundMention{
				{Ref: "7000000000000000001", Name: "Alice Chen"},
				{Ref: "7000000000000000003", Name: "Carol"},
				{Ref: "7000000000000000004", Name: "Dave"},
				{Ref: "7000000000000000005", Name: "Cross Bot"},
				{Ref: "7000000000000000006", Name: "NoOpenID Bot"},
			},
		})
		if err != nil || len(prepPartial.Options) != 2 {
			t.Fatalf("prepPartial = %+v, err=%v", prepPartial, err)
		}
		for _, opt := range prepPartial.Options {
			if !strings.Contains(opt.Hint, "without quoting") {
				t.Fatalf("lost reply_as_new hint on %s: %q", opt.OptionKey, opt.Hint)
			}
			if strings.Contains(opt.Hint, "@Alice Chen") {
				t.Fatalf("resolved @Alice Chen leaked into degraded hint on %s: %q", opt.OptionKey, opt.Hint)
			}
			for _, want := range []string{"@Carol", "@Dave", "@Cross Bot", "@NoOpenID Bot"} {
				if !strings.Contains(opt.Hint, want) {
					t.Fatalf("unresolved %s missing from hint on %s: %q", want, opt.OptionKey, opt.Hint)
				}
			}
		}

		// Per-identity isolation: bot succeeds while user lacks im:chat.members:read (zero cross-identity borrowing).
		t.Setenv("LARKCLI_MENTIONS_BOT_MODE", "full")
		t.Setenv("LARKCLI_MENTIONS_USER_MODE", "missing_scope")
		cSplit := newConn()
		prepSplit, err := cSplit.PrepareOutbound(enCtx, connectorwire.OutboundPrepare{
			Channel:  "lark",
			Target:   "oc_synthetic_group",
			Text:     "@Alice Chen check",
			Mentions: []connectorwire.OutboundMention{{Ref: "7000000000000000001", Name: "Alice Chen"}},
		})
		if err != nil || len(prepSplit.Options) != 2 {
			t.Fatalf("prepSplit = %+v, err=%v", prepSplit, err)
		}
		if prepSplit.Options[0].Hint != "" {
			t.Fatalf("bot option resolved Alice Chen, want empty hint, got %q", prepSplit.Options[0].Hint)
		}
		if !strings.Contains(prepSplit.Options[1].Hint, "@Alice Chen") {
			t.Fatalf("user option lacked member scope, want degraded @Alice Chen hint, got %q", prepSplit.Options[1].Hint)
		}
		t.Setenv("LARKCLI_MENTIONS_BOT_MODE", "")
		t.Setenv("LARKCLI_MENTIONS_USER_MODE", "")
	})

	t.Run("SendOutbound resolves numeric, bare, bot, CJK, and XML-escaped mentions for bot and user while shielding protected spans", func(t *testing.T) {
		c := newConn()
		body := strings.Join([]string{
			`请@Alice Chen今天看下，抄送 @Helper Bot 和 @R&D <Core> "A" 'B'`,
			`已有标签 <at user_id="ou_synthetic_bob">R&amp;D &lt;Bob&gt;</at>`,
			"```\n@Alice Chen\n```\n~~~\n@Helper Bot\n~~~",
			"inline `@Alice Chen` and ``@Helper Bot``",
			`[见 [1] @Alice Chen](https://example.com/a_(b)) https://example.com/@Alice Chen`,
			`user@Alice Chen.com cc@Alice Chen café@Alice Chen @Alice Chen_2 @Alice Chenhttps://example.com`,
			`skip @all @所有人 @Everyone @全体成员 @全員`,
			`conflicts @Carol @Dave @Cross Bot @NoOpenID Bot`,
		}, "\n")

		for _, ident := range []string{"bot", "user"} {
			res, err := c.SendOutbound(context.Background(), connectorwire.OutboundSend{
				RequestKey: "rk_full_" + ident,
				OptionKey:  ident,
				Channel:    "lark",
				Target:     "oc_synthetic_group",
				Text:       body,
				Mentions: []connectorwire.OutboundMention{
					{Ref: "7000000000000000001", Name: "Alice Chen"},
					{Ref: "ou_synthetic_bob", Name: "R&D <Bob>"},
					{Ref: "7000000000000000003", Name: "Carol"},
				},
			})
			if err != nil || res.Outcome != connectorwire.OutboundOutcomeSent {
				t.Fatalf("SendOutbound(%s) = %+v, err=%v", ident, res, err)
			}
			cmd, gotIdent, msgType, rawContent := readLastSentRecord(t)
			if cmd != "+messages-send" || gotIdent != ident {
				t.Fatalf("sent record = (%q, %q, %q), want (+messages-send, %q)", cmd, gotIdent, msgType, ident)
			}
			// Protected spans, emails, invalid boundaries, @all labels, and ambiguous/no-ou_ members stay plain text.
			protectedSpans := []string{
				"```\n@Alice Chen\n```",
				"inline `@Alice Chen` and ``@Helper Bot``",
				`[见 [1] @Alice Chen](https://example.com/a_(b))`,
				"https://example.com/@Alice Chen",
				"user@Alice Chen.com cc@Alice Chen café@Alice Chen @Alice Chen_2 @Alice Chenhttps://example.com",
				"skip @all @所有人 @Everyone @全体成员 @全員",
				"conflicts @Carol @Dave @Cross Bot @NoOpenID Bot",
			}
			if ident == "bot" {
				// Structured Markdown bot send renders as Card JSON 2.0 with real <at id=...> bindings in the footer.
				if msgType != "interactive" {
					t.Fatalf("(bot) structured Markdown msgType = %q, want interactive", msgType)
				}
				var card struct {
					Schema string `json:"schema"`
					Body   struct {
						Elements []map[string]any `json:"elements"`
					} `json:"body"`
				}
				if err := json.Unmarshal([]byte(rawContent), &card); err != nil || card.Schema != "2.0" || len(card.Body.Elements) < 3 {
					t.Fatalf("(bot) invalid Card JSON 2.0: err=%v raw=%s", err, rawContent)
				}
				var bodyParts []string
				for _, el := range card.Body.Elements[:len(card.Body.Elements)-2] {
					if c, ok := el["content"].(string); ok {
						bodyParts = append(bodyParts, c)
					}
				}
				cardBody := strings.Join(bodyParts, "\n")
				for _, wantInline := range []string{
					`请@Alice Chen今天看下，抄送 @Helper Bot 和 @R&D &lt;Core&gt; "A" 'B'`,
					`已有标签 @R&D &lt;Bob&gt;`,
					"```\n@Helper Bot\n```",
				} {
					if !strings.Contains(cardBody, wantInline) {
						t.Fatalf("(bot) card body missing %q:\n%s", wantInline, cardBody)
					}
				}
				for _, mustStayPlain := range protectedSpans {
					if !strings.Contains(cardBody, mustStayPlain) {
						t.Fatalf("(bot) protected/conflict text unexpectedly rewritten, missing %q in:\n%s", mustStayPlain, cardBody)
					}
				}
				hrEl := card.Body.Elements[len(card.Body.Elements)-2]
				footerEl := card.Body.Elements[len(card.Body.Elements)-1]
				footerContent, _ := footerEl["content"].(string)
				if hrEl["tag"] != "hr" || footerEl["text_size"] != "notation" {
					t.Fatalf("(bot) unexpected footer elements: hr=%#v footer=%#v", hrEl, footerEl)
				}
				for _, wantID := range []string{
					"<at id=ou_synthetic_alice></at>",
					"<at id=ou_synthetic_helper_bot></at>",
					"<at id=ou_synthetic_rd></at>",
					"<at id=ou_synthetic_bob></at>",
				} {
					if !strings.Contains(footerContent, wantID) {
						t.Fatalf("(bot) footer missing %q: %q", wantID, footerContent)
					}
				}
				if strings.Contains(rawContent, "ou_synthetic_cjk_short") || strings.Contains(rawContent, "ou_synthetic_short_alice") {
					t.Fatalf("(bot) unexpected short-prefix hijack: %q", rawContent)
				}
				continue
			}

			if msgType != "text" {
				t.Fatalf("(user) msgType = %q, want text", msgType)
			}
			var payload struct {
				Text string `json:"text"`
			}
			if err := json.Unmarshal([]byte(rawContent), &payload); err != nil {
				t.Fatalf("(user) invalid text JSON: %v", err)
			}
			sentText := payload.Text
			// Verify exact first line conversions (numeric Alice Chen, bare Helper Bot, bare XML-escaped R&D <Core> "A" 'B').
			wantLine1 := `请<at user_id="ou_synthetic_alice">Alice Chen</at>今天看下，抄送 <at user_id="ou_synthetic_helper_bot">Helper Bot</at> 和 <at user_id="ou_synthetic_rd">R&amp;D &lt;Core&gt; &quot;A&quot; &#39;B&#39;</at>`
			if !strings.HasPrefix(sentText, wantLine1+"\n") {
				t.Fatalf("(%s) first line mismatch:\ngot:  %q\nwant: %q", ident, strings.SplitN(sentText, "\n", 2)[0], wantLine1)
			}
			// Existing <at> tag preserved verbatim without double-escaping.
			if !strings.Contains(sentText, `已有标签 <at user_id="ou_synthetic_bob">R&amp;D &lt;Bob&gt;</at>`) {
				t.Fatalf("(%s) existing <at> tag corrupted or double-escaped: %q", ident, sentText)
			}
			for _, mustStayPlain := range append([]string{"~~~\n@Helper Bot\n~~~"}, protectedSpans...) {
				if !strings.Contains(sentText, mustStayPlain) {
					t.Fatalf("(%s) protected/conflict text unexpectedly rewritten, missing %q in:\n%s", ident, mustStayPlain, sentText)
				}
			}
			if strings.Contains(sentText, "ou_synthetic_cjk_short") || strings.Contains(sentText, "ou_synthetic_short_alice") {
				t.Fatalf("(%s) unexpected short-prefix hijack: %q", ident, sentText)
			}
		}
	})

	t.Run("Short-prefix anti-hijack for failed structured, disambiguated, and bare ambiguous mentions", func(t *testing.T) {
		// (a) Structured Alice Chen missing from roster MUST NOT hijack to unique Alice, while standalone @Alice resolves.
		t.Setenv("LARKCLI_MENTIONS_MODE", "no_alice_chen")
		c1 := newConn()
		res, err := c1.SendOutbound(context.Background(), connectorwire.OutboundSend{
			RequestKey: "rk_prefix_1",
			OptionKey:  "bot",
			Channel:    "lark",
			Target:     "oc_synthetic_group",
			Text:       "Check @Alice Chen and @Alice",
			Mentions:   []connectorwire.OutboundMention{{Ref: "7000000000000000001", Name: "Alice Chen"}},
		})
		if err != nil || res.Outcome != connectorwire.OutboundOutcomeSent {
			t.Fatalf("prefix test send = %+v, err=%v", res, err)
		}
		want1 := `Check @Alice Chen and <at user_id="ou_synthetic_short_alice">Alice</at>`
		if got := strings.TrimPrefix(readLastSent(t), "+messages-send|bot|"); got != want1 {
			t.Fatalf("prefix anti-hijack = %q, want %q", got, want1)
		}

		// (b) Bare ambiguous Bob Lin (2 members) MUST NOT hijack to unique Bob; disambiguated Alice Chen refs MUST NOT hijack to single Alice Chen.
		t.Setenv("LARKCLI_MENTIONS_MODE", "full")
		c2 := newConn()
		res, err = c2.SendOutbound(context.Background(), connectorwire.OutboundSend{
			RequestKey: "rk_prefix_2",
			OptionKey:  "bot",
			Channel:    "lark",
			Target:     "oc_synthetic_group",
			Text:       "Check @Bob Lin and @Bob and @Alice Chen",
			Mentions: []connectorwire.OutboundMention{
				{Ref: "7000000000000000001", Name: "Alice Chen (7000000000000000001)"},
				{Ref: "7000000000000000002", Name: "Alice Chen (7000000000000000002)"},
			},
		})
		if err != nil || res.Outcome != connectorwire.OutboundOutcomeSent {
			t.Fatalf("disambig test send = %+v, err=%v", res, err)
		}
		want2 := `Check @Bob Lin and <at user_id="ou_synthetic_short_bob">Bob</at> and @Alice Chen`
		if got := strings.TrimPrefix(readLastSent(t), "+messages-send|bot|"); got != want2 {
			t.Fatalf("bare ambiguous + disambiguated guard = %q, want %q", got, want2)
		}
	})

	t.Run("Fail-closed degradation without blocking send on truncation, has_more, missing_scope, and errors", func(t *testing.T) {
		enCtx := i18n.With(context.Background(), i18n.En)
		for _, mode := range []string{"truncated", "has_more", "missing_scope", "error"} {
			t.Setenv("LARKCLI_MENTIONS_MODE", mode)
			c := newConn()
			prep, err := c.PrepareOutbound(enCtx, connectorwire.OutboundPrepare{
				Channel:  "lark",
				Target:   "oc_synthetic_group",
				Text:     "@Alice Chen check",
				Mentions: []connectorwire.OutboundMention{{Ref: "7000000000000000001", Name: "Alice Chen"}},
			})
			if err != nil || len(prep.Options) == 0 {
				t.Fatalf("mode=%s prepare = %+v, err=%v", mode, prep, err)
			}
			if !strings.Contains(prep.Options[0].Hint, "@Alice Chen") {
				t.Fatalf("mode=%s prepare did not surface degraded hint: %q", mode, prep.Options[0].Hint)
			}
			res, err := c.SendOutbound(enCtx, connectorwire.OutboundSend{
				RequestKey: "rk_failclosed_" + mode,
				OptionKey:  "bot",
				Channel:    "lark",
				Target:     "oc_synthetic_group",
				Text:       "Ping @Alice Chen",
				Mentions:   []connectorwire.OutboundMention{{Ref: "7000000000000000001", Name: "Alice Chen"}},
			})
			if err != nil || res.Outcome != connectorwire.OutboundOutcomeSent {
				t.Fatalf("mode=%s send blocked unexpectedly: %+v, err=%v", mode, res, err)
			}
			if got := strings.TrimPrefix(readLastSent(t), "+messages-send|bot|"); got != "Ping @Alice Chen" {
				t.Fatalf("mode=%s sent = %q, want plain text Ping @Alice Chen", mode, got)
			}
		}
		t.Setenv("LARKCLI_MENTIONS_MODE", "full")
	})

	t.Run("Privacy guard: excluded group makes zero member queries; DM makes zero member queries and degrades @all", func(t *testing.T) {
		c := newConn()
		enCtx := i18n.With(context.Background(), i18n.En)
		if err := c.SetManagedInboxVisibility([]string{"oc_synthetic_excluded"}, false); err != nil {
			t.Fatal(err)
		}
		before := readLog()
		exclPrep, err := c.PrepareOutbound(enCtx, connectorwire.OutboundPrepare{
			Channel:  "lark",
			Target:   "oc_synthetic_excluded",
			Text:     "@Alice Chen hi",
			Mentions: []connectorwire.OutboundMention{{Ref: "7000000000000000001", Name: "Alice Chen"}},
		})
		if err != nil || len(exclPrep.Options) == 0 || !exclPrep.Options[0].Disabled {
			t.Fatalf("excluded prepare = %+v, err=%v", exclPrep, err)
		}
		if delta := strings.TrimPrefix(readLog(), before); strings.Contains(delta, "+chat-members-list") {
			t.Fatalf("excluded PrepareOutbound queried chat members: %q", delta)
		}

		// DM: zero +chat-members-list calls, @all and numeric degraded in PrepareOutbound and <at user_id="all"> degraded in SendOutbound.
		before = readLog()
		dmPrep, err := c.PrepareOutbound(enCtx, connectorwire.OutboundPrepare{
			Channel: "lark",
			Target:  "oc_synthetic_dm",
			Text:    "@Alice Chen @all @Bob",
			Mentions: []connectorwire.OutboundMention{
				{Ref: "7000000000000000001", Name: "Alice Chen"},
				{Ref: "all", Name: "all"},
				{Ref: "ou_synthetic_bob", Name: "Bob"},
			},
		})
		if err != nil || len(dmPrep.Options) != 2 {
			t.Fatalf("dm prepare = %+v, err=%v", dmPrep, err)
		}
		for _, opt := range dmPrep.Options {
			if !strings.Contains(opt.Hint, "@Alice Chen") || !strings.Contains(opt.Hint, "@all") || strings.Contains(opt.Hint, "@Bob") {
				t.Fatalf("dm option %s hint = %q, want @Alice Chen and @all degraded, not @Bob", opt.OptionKey, opt.Hint)
			}
		}
		dmText := "Hi <at user_id=\"all\">所有人</at> <at user_id=\"all\"></at> <at user_id=\"ou_synthetic_bob\">Bob</at> @Alice Chen\n```\n<at user_id=\"all\">code</at>\n```"
		dmRes, err := c.SendOutbound(enCtx, connectorwire.OutboundSend{
			RequestKey: "rk_dm_1",
			OptionKey:  "user",
			Channel:    "lark",
			Target:     "oc_synthetic_dm",
			Text:       dmText,
			Mentions: []connectorwire.OutboundMention{
				{Ref: "7000000000000000001", Name: "Alice Chen"},
				{Ref: "all", Name: "所有人"},
			},
		})
		if err != nil || dmRes.Outcome != connectorwire.OutboundOutcomeSent {
			t.Fatalf("dm send = %+v, err=%v", dmRes, err)
		}
		if delta := strings.TrimPrefix(readLog(), before); strings.Contains(delta, "+chat-members-list") {
			t.Fatalf("DM made forbidden +chat-members-list call: %q", delta)
		}
		wantDM := "Hi @所有人 @all <at user_id=\"ou_synthetic_bob\">Bob</at> @Alice Chen\n```\n<at user_id=\"all\">code</at>\n```"
		if got := strings.TrimPrefix(readLastSent(t), "+messages-send|user|"); got != wantDM {
			t.Fatalf("dm sent text = %q, want %q", got, wantDM)
		}
	})

	t.Run("Native Inbox ReplyRef resolves structured numeric, ou_, all, and bare mentions and guards excluded chats", func(t *testing.T) {
		c := newConn()
		if err := c.SetManagedInboxVisibility([]string{"oc_synthetic_excluded"}, false); err != nil {
			t.Fatal(err)
		}
		userCtx := connectorwire.WithSendIdentity(context.Background(), "user")
		ref, err := c.ReplyRef(userCtx, connectorwire.InboxReply{
			Thread:   "larkcli:chat:oc_synthetic_group:thread:omt_1",
			Last:     "om_synthetic_parent",
			Text:     "收到 @Alice Chen，已同步 @Helper Bot 和 @Bob",
			ClientID: "cid_reply_1",
			Mentions: []connectorwire.InboxMention{
				{ID: "7000000000000000001", Name: "Alice Chen"},
				{ID: "ou_synthetic_bob_direct", Name: "Bob"},
			},
		})
		if err != nil || ref != "om_synthetic_sent_1" {
			t.Fatalf("ReplyRef = (%q, %v)", ref, err)
		}
		wantReply := `收到 <at user_id="ou_synthetic_alice">Alice Chen</at>，已同步 <at user_id="ou_synthetic_helper_bot">Helper Bot</at> 和 <at user_id="ou_synthetic_bob_direct">Bob</at>`
		if got := strings.TrimPrefix(readLastSent(t), "+messages-reply|user|"); got != wantReply {
			t.Fatalf("ReplyRef sent text = %q, want %q", got, wantReply)
		}

		// Excluded chat in ReplyRef fails closed with ErrCannotReply, zero member queries, and zero sends.
		before := readLog()
		if _, err := c.ReplyRef(context.Background(), connectorwire.InboxReply{
			Thread:   "larkcli:chat:oc_synthetic_excluded",
			Text:     "Hi @Alice Chen",
			ClientID: "cid_reply_excl",
			Mentions: []connectorwire.InboxMention{{ID: "7000000000000000001", Name: "Alice Chen"}},
		}); !errors.Is(err, connectorwire.ErrCannotReply) {
			t.Fatalf("excluded ReplyRef err = %v, want ErrCannotReply", err)
		}
		if delta := strings.TrimPrefix(readLog(), before); strings.Contains(delta, "+chat-members-list") ||
			strings.Contains(delta, "+messages-send") || strings.Contains(delta, "+messages-reply") {
			t.Fatalf("excluded ReplyRef leaked CLI calls: %q", delta)
		}
	})

	t.Run("Leading @file/stdin safety, user GetChatAs fallback, @all team, mixed ou_ collision, distinct-case ou_, and existing <at> isolation", func(t *testing.T) {
		c := newConn()
		// 1. Leading plain-text @mention, @.gitignore, and "-" send cleanly via --msg-type text --content.
		for idx, tc := range []struct {
			text     string
			mentions []connectorwire.OutboundMention
			want     string
		}{
			{
				text:     "@Carol please check",
				mentions: []connectorwire.OutboundMention{{Ref: "7000000000000000002", Name: "Carol"}},
				want:     "@Carol please check",
			},
			{
				text: "@.gitignore",
				want: "@.gitignore",
			},
			{
				text: "-",
				want: "-",
			},
		} {
			res, err := c.SendOutbound(context.Background(), connectorwire.OutboundSend{
				Channel:    "larkcli",
				OptionKey:  "bot",
				Target:     "oc_synthetic_group",
				Text:       tc.text,
				Mentions:   tc.mentions,
				RequestKey: "req_leading_" + string(rune('a'+idx)),
			})
			if err != nil || res.Outcome != connectorwire.OutboundOutcomeSent {
				t.Fatalf("leading-char send %q = (%+v, %v)", tc.text, res, err)
			}
			if got := strings.TrimPrefix(readLastSent(t), "+messages-send|bot|"); got != tc.want {
				t.Fatalf("leading-char sent = %q, want %q", got, tc.want)
			}
		}

		// 2. Same group has BOTH valid ou_ "MixedBot" AND no-ou_ "MixedBot" -> collision blocks both;
		//    existing <at> + subsequent bare @Alice Chen keeps existing <at> untouched and resolves bare @Alice Chen;
		//    bare "@all team" resolves unique member "all team";
		//    distinct-case explicit ou_ mentions ("Alice" + "alice") both bind natively.
		res, err := c.SendOutbound(context.Background(), connectorwire.OutboundSend{
			Channel:   "larkcli",
			OptionKey: "bot",
			Target:    "oc_synthetic_group",
			Text:      `Hi @MixedBot <at user_id="ou_synthetic_alice">Alice Chen</at> and @Alice Chen plus @all team; @Alice and @alice`,
			Mentions: []connectorwire.OutboundMention{
				{Ref: "ou_synthetic_cap_alice", Name: "Alice"},
				{Ref: "ou_synthetic_low_alice", Name: "alice"},
			},
			RequestKey: "req_edge_matrix",
		})
		if err != nil || res.Outcome != connectorwire.OutboundOutcomeSent {
			t.Fatalf("edge matrix send = (%+v, %v)", res, err)
		}
		wantEdge := `Hi @MixedBot <at user_id="ou_synthetic_alice">Alice Chen</at> and <at user_id="ou_synthetic_alice">Alice Chen</at> plus <at user_id="ou_synthetic_all_team">all team</at>; <at user_id="ou_synthetic_cap_alice">Alice</at> and <at user_id="ou_synthetic_low_alice">alice</at>`
		if got := strings.TrimPrefix(readLastSent(t), "+messages-send|bot|"); got != wantEdge {
			t.Fatalf("edge matrix sent = %q,\nwant             = %q", got, wantEdge)
		}

		// 3. PrepareOutbound caches bot chat scope; SendOutbound("user") still resolves group @mentions AND
		//    degrades DM <at user_id="all"> even when im chats get --as user fails with missing_scope.
		t.Setenv("LARKCLI_USER_CHATS_GET_FAIL", "missing_scope")
		cFallback := newConn()
		if _, err := cFallback.PrepareOutbound(context.Background(), connectorwire.OutboundPrepare{
			Channel: "larkcli",
			Target:  "oc_synthetic_group",
			Mentions: []connectorwire.OutboundMention{
				{Ref: "7000000000000000001", Name: "Alice Chen"},
			},
		}); err != nil {
			t.Fatalf("PrepareOutbound(group) err = %v", err)
		}
		resGroup, err := cFallback.SendOutbound(context.Background(), connectorwire.OutboundSend{
			Channel:    "larkcli",
			OptionKey:  "user",
			Target:     "oc_synthetic_group",
			Text:       "Hi @Alice Chen",
			Mentions:   []connectorwire.OutboundMention{{Ref: "7000000000000000001", Name: "Alice Chen"}},
			RequestKey: "req_user_fallback_group",
		})
		if err != nil || resGroup.Outcome != connectorwire.OutboundOutcomeSent {
			t.Fatalf("user fallback group send = (%+v, %v)", resGroup, err)
		}
		if got, want := strings.TrimPrefix(readLastSent(t), "+messages-send|user|"), `Hi <at user_id="ou_synthetic_alice">Alice Chen</at>`; got != want {
			t.Fatalf("user fallback group text = %q, want %q", got, want)
		}
		if _, err := cFallback.PrepareOutbound(context.Background(), connectorwire.OutboundPrepare{
			Channel: "larkcli",
			Target:  "oc_synthetic_dm",
		}); err != nil {
			t.Fatalf("PrepareOutbound(dm) err = %v", err)
		}
		resDM, err := cFallback.SendOutbound(context.Background(), connectorwire.OutboundSend{
			Channel:    "larkcli",
			OptionKey:  "user",
			Target:     "oc_synthetic_dm",
			Text:       `Hi <at user_id="all">所有人</at>`,
			RequestKey: "req_user_fallback_dm",
		})
		if err != nil || resDM.Outcome != connectorwire.OutboundOutcomeSent {
			t.Fatalf("user fallback dm send = (%+v, %v)", resDM, err)
		}
		if got, want := strings.TrimPrefix(readLastSent(t), "+messages-send|user|"), "Hi @所有人"; got != want {
			t.Fatalf("user fallback dm text = %q, want %q", got, want)
		}
	})
}

func TestOutboundMentionsBotInviteCrossIdentityBoundary(t *testing.T) {
	requirePOSIXThreadTest(t)
	dir := t.TempDir()
	logPath := filepath.Join(dir, "mentions-invite.log")
	sentPath := filepath.Join(dir, "mentions-invite-sent.txt")
	joinedFlag := filepath.Join(dir, "bot_joined")
	bin := filepath.Join(dir, "fake-lark-mentions-invite.sh")
	script := `#!/bin/sh
set -eu
printf '%s\n' "$*" >> "` + logPath + `"
if [ "${1:-}" = "--profile" ]; then
  shift 2
fi
if [ "${1:-}" = "auth" ] && [ "${2:-}" = "status" ]; then
  printf '%s\n' '{"appId":"cli_test_app_1","brand":"feishu","identities":{"user":{"status":"ready","openId":"ou_synthetic_owner","userName":"Owner","tokenStatus":"valid","scopes":["im:chat:read","im:chat.members:write_only","im:message:send_as_user"]}}}'
  exit 0
fi
if [ "${1:-}" = "im" ] && [ "${2:-}" = "chats" ] && [ "${3:-}" = "get" ]; then
  ident=""
  prev=""
  for arg in "$@"; do
    if [ "$prev" = "--as" ]; then ident="$arg"; fi
    prev="$arg"
  done
  if [ "$ident" = "bot" ]; then
    if [ -f "` + joinedFlag + `" ]; then
      printf '%s\n' '{"ok":true,"data":{"chat_id":"oc_synthetic_invite_group","name":"Invite Group","chat_mode":"group","chat_type":"private","bot_count":"1","user_count":"3","chat_status":"normal"}}'
      exit 0
    fi
    printf '%s\n' '{"code":230002,"msg":"Bot not in the chat"}' >&2
    exit 1
  fi
  printf '%s\n' '{"ok":true,"data":{"name":"Invite Group","chat_mode":"group","chat_type":"private","chat_status":"normal","external":false,"membership_approval":"no_approval_required","add_member_permission":"all_members"}}'
  exit 0
fi
if [ "${1:-}" = "im" ] && [ "${2:-}" = "chat.members" ] && [ "${3:-}" = "create" ]; then
  : > "` + joinedFlag + `"
  printf '%s\n' '{"ok":true,"data":{"invalid_id_list":[],"not_existed_id_list":[],"pending_approval_id_list":[]}}'
  exit 0
fi
if [ "${1:-}" = "im" ] && [ "${2:-}" = "+chat-members-list" ]; then
  ident=""
  prev=""
  for arg in "$@"; do
    if [ "$prev" = "--as" ]; then ident="$arg"; fi
    prev="$arg"
  done
  if [ "$ident" = "bot" ] && [ ! -f "` + joinedFlag + `" ]; then
    printf '%s\n' '{"code":230002,"msg":"Bot not in the chat"}' >&2
    exit 1
  fi
  printf '%s\n' '{"ok":true,"data":{"chat_id":"oc_synthetic_invite_group","users":[{"member_id":"ou_synthetic_alice","name":"Alice Chen"}],"bots":[{"member_id":"ou_synthetic_helper","name":"Helper Bot"}],"user_total":1,"bot_total":1,"has_more":false}}'
  exit 0
fi
if [ "${1:-}" = "im" ] && [ "${2:-}" = "+messages-send" ]; then
  ident=""
  content=""
  prev=""
  for arg in "$@"; do
    if [ "$prev" = "--as" ]; then ident="$arg"; fi
    if [ "$prev" = "--content" ]; then content="$arg"; fi
    prev="$arg"
  done
  printf '%s|%s\n' "$ident" "$content" > "` + sentPath + `"
  printf '%s\n' '{"ok":true,"data":{"message_id":"om_synthetic_inv_sent"}}'
  exit 0
fi
exit 9
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	readLog := func() string {
		b, _ := os.ReadFile(logPath)
		return string(b)
	}
	c := NewWithRunner(adapter.New(adapter.Config{Bin: bin, Profile: "example", Timeout: 5 * time.Second}))
	enCtx := i18n.With(context.Background(), i18n.En)

	// 1. PrepareOutbound with native ou_/all mentions: zero +chat-members-list calls, zero false mention hints on bot_invite.
	prepNative, err := c.PrepareOutbound(enCtx, connectorwire.OutboundPrepare{
		Channel: "larkcli",
		Target:  "oc_synthetic_invite_group",
		Text:    "Hi @Alice Chen and @all",
		Mentions: []connectorwire.OutboundMention{
			{Ref: "ou_synthetic_alice", Name: "Alice Chen"},
			{Ref: "all", Name: "all"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(readLog(), "+chat-members-list") {
		t.Fatalf("native mentions must not call +chat-members-list:\n%s", readLog())
	}
	for _, opt := range prepNative.Options {
		if opt.OptionKey == "bot_invite" && strings.Contains(opt.Hint, "plain text") {
			t.Fatalf("native mentions should not emit plain-text hint on bot_invite: %+v", opt)
		}
	}

	// 2. PrepareOutbound with unbound non-ou_ mention: bot_invite skips +chat-members-list
	//    (zero 230002 --as bot, zero --as bot_invite, zero cross-identity roster borrowing from user).
	before := readLog()
	prepUnbound, err := c.PrepareOutbound(enCtx, connectorwire.OutboundPrepare{
		Channel: "larkcli",
		Target:  "oc_synthetic_invite_group",
		Text:    "Hi @Alice Chen",
		Mentions: []connectorwire.OutboundMention{
			{Ref: "7000000000000000001", Name: "Alice Chen"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	delta := strings.TrimPrefix(readLog(), before)
	if strings.Contains(delta, "+chat-members-list") && (strings.Contains(delta, "--as bot") || strings.Contains(delta, "--as bot_invite")) {
		t.Fatalf("pre-invite PrepareOutbound must not call +chat-members-list as bot or bot_invite:\n%s", delta)
	}
	var invOpt, userOpt *connectorwire.OutboundOption
	for i := range prepUnbound.Options {
		switch prepUnbound.Options[i].OptionKey {
		case "bot_invite":
			invOpt = &prepUnbound.Options[i]
		case "user":
			userOpt = &prepUnbound.Options[i]
		}
	}
	if invOpt == nil || !strings.Contains(invOpt.Hint, "@Alice Chen") {
		t.Fatalf("pre-invite bot_invite must not borrow user roster; got %+v", invOpt)
	}
	if userOpt == nil || strings.Contains(userOpt.Hint, "@Alice Chen") {
		t.Fatalf("user option should resolve its own roster cleanly; got %+v", userOpt)
	}

	// 3. Direct resolveOutboundTextMentions("bot_invite") is a safe no-op with zero CLI calls.
	before = readLog()
	if got := c.resolveOutboundTextMentions(enCtx, "bot_invite", "oc_synthetic_invite_group", "Hi @Alice Chen", []connectorwire.OutboundMention{{Ref: "7000000000000000001", Name: "Alice Chen"}}); got != "Hi @Alice Chen" {
		t.Fatalf("resolveOutboundTextMentions(bot_invite) = %q, want unchanged", got)
	}
	if delta := strings.TrimPrefix(readLog(), before); delta != "" {
		t.Fatalf("resolveOutboundTextMentions(bot_invite) leaked CLI calls:\n%s", delta)
	}

	// 4. SendOutbound("bot_invite") invites first, invalidates chat/member cache, then resolves mentions strictly --as bot.
	before = readLog()
	res, err := c.SendOutbound(enCtx, connectorwire.OutboundSend{
		Channel:   "larkcli",
		OptionKey: "bot_invite",
		Target:    "oc_synthetic_invite_group",
		Text:      "Hi @Alice Chen and @Helper Bot",
		Mentions: []connectorwire.OutboundMention{
			{Ref: "7000000000000000001", Name: "Alice Chen"},
		},
		RequestKey: "req_inv_mentions_1",
	})
	if err != nil || res.Outcome != connectorwire.OutboundOutcomeSent {
		t.Fatalf("SendOutbound(bot_invite) with mentions = (%+v, %v)", res, err)
	}
	delta = strings.TrimPrefix(readLog(), before)
	invIdx := strings.Index(delta, "im chat.members create")
	listBotIdx := strings.Index(delta, "im +chat-members-list")
	if invIdx < 0 || listBotIdx < 0 || invIdx >= listBotIdx || !strings.Contains(delta[listBotIdx:], "--as bot") {
		t.Fatalf("expected post-invite +chat-members-list --as bot:\n%s", delta)
	}
	rawSent, err := os.ReadFile(sentPath)
	if err != nil {
		t.Fatal(err)
	}
	identPart, contentJSON, ok := strings.Cut(strings.TrimSpace(string(rawSent)), "|")
	if !ok || identPart != "bot" {
		t.Fatalf("sent payload = %q, want bot|<json>", string(rawSent))
	}
	var payload struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal([]byte(contentJSON), &payload); err != nil {
		t.Fatalf("unmarshal sent content %q: %v", contentJSON, err)
	}
	wantText := `Hi <at user_id="ou_synthetic_alice">Alice Chen</at> and <at user_id="ou_synthetic_helper">Helper Bot</at>`
	if payload.Text != wantText {
		t.Fatalf("sent text = %q, want %q", payload.Text, wantText)
	}
}
