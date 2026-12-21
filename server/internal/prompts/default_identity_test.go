package prompts

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

// With the default name and look and no tone card, the prompts that learned the assistant's name and the tone card
// render byte for byte as they did before (docs/assistant/tone-cards.md "The assistant's name"). Each render below is fed
// seeded random inputs in every field it had before; the fields added with the name and the card stay zero. The hash of
// each render's outputs is testdata/default_identity.golden, first written by this same test on the code before the
// change. A later change to one of these prompts changes its hash on purpose: rewrite the file with UPDATE_GOLDEN=1 and
// check the prompt's own golden diffs.
func TestDefaultIdentityPromptsUnchanged(t *testing.T) {
	const rounds = 300
	renders := []struct {
		name   string
		render any // func(T) string
	}{
		{"assistant/claude_md", RenderAssistantClaudeMD},
		{"assistant/space_claude_md", RenderAssistantSpaceClaudeMD},
		{"assistant/health_claude_md", RenderAssistantHealthClaudeMD},
		{"assistant/guest_claude_md", RenderAssistantGuestClaudeMD},
		{"assistant/context", RenderAssistantContext},
		{"assistant/outbound_tone_adapt", RenderAssistantOutboundToneAdapt},
		{"bot/message", RenderBotMessage},
		{"channel/message", RenderChannelMessage},
		{"inbox/agent", RenderInboxAgent},
		{"inbox/draft", RenderInboxDraft},
		{"meeting/answer", RenderMeetingAnswer},
		{"meeting/room_claude", RenderMeetingRoomClaudeMD},
		{"voice/instructions", RenderVoiceInstructions},
		{"voice/meeting", RenderVoiceMeeting},
		{"voice/read_aloud", RenderVoiceReadAloud},
	}
	var lines []string
	for _, r := range renders {
		fn := reflect.ValueOf(r.render)
		in := fn.Type().In(0)
		h := sha256.New()
		for round := range rounds {
			v := reflect.New(in).Elem()
			fillIdentity(v, r.name+"#"+fmt.Sprint(round), in.Name())
			out := func() (s string) {
				defer func() {
					if p := recover(); p != nil {
						s = fmt.Sprint("panic: ", p)
					}
				}()
				return fn.Call([]reflect.Value{v})[0].String()
			}()
			fmt.Fprintf(h, "%d:%d:%s\n", round, len(out), out)
		}
		lines = append(lines, r.name+" "+hex.EncodeToString(h.Sum(nil)))
	}
	got := strings.Join(lines, "\n") + "\n"
	path := filepath.Join("testdata", "default_identity.golden")
	if os.Getenv("UPDATE_GOLDEN") == "1" {
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if got != string(want) {
		t.Fatalf("a prompt renders differently with the default name and no tone card:\ngot\n%swant\n%s", got, want)
	}
}

// identityAdded are the fields fillIdentity leaves zero to exercise the default name, tone and opt-in policies.
var identityAdded = []string{
	"Assistant", "ToneCard", "OwnerToneCard", "AssistantContext.Language",
	"AssistantClaudeMD.SOTAToolSurface", "AssistantClaudeMD.WriteBoundary",
	"InboxAgent.RichContext",
	"InboxAgent.ResponseTier", "InboxAgent.ReusedFromChat", "InboxAgent.PreviousTitle", "InboxAgent.RecentChatMatters",
	"InboxItem.ContentCoverage", "InboxItem.ContentCoverageReason",
	"InboxItem.AlertSeverity", "InboxItem.AlertTicketRef", "InboxItem.AlertAssigned",
	"VoiceInstructions.Avatar", "VoiceInstructions.OutboundCall",
	// The direct prompt profile renders its own templates (assistant_direct_test.go); off, these render as before.
	"AssistantClaudeMD.Direct", "AssistantContext.Direct",
	// assistant.auto_memory: false (#31570) swaps the memory line; on, the instructions render as before.
	"AssistantClaudeMD.AutoMemoryOff",
	"VoiceMeeting.WakeNames", "VoiceMeeting.Artifacts",
	// The owner-reply wording is only for the LarkAgentX /agent channel (#35083); off, the message renders as before.
	"ChannelMessage.OwnerReply",
}

// identityWords are the strings fillIdentity picks from: the values the prompts branch on, and text that tests escaping.
var identityWords = []string{"", "", "Alex", "Persona", "Nova", "en", "ja", "zh-Hans", "English", "日本語", "中文", "all",
	"none", "bot_to_user", "user_to_bot", "user", "assistant", "draft_ab12", "owner-style-samples", "a <b> & \"c\"",
	"two\nlines", "飞书", "lark", "wechat", "mail", "group", "direct", "/home/me/.persona", "2026-12-10", "main"}

// fillIdentity fills v at path with values from a generator seeded by the path alone, so a field gets the same value
// whatever other fields its type has.
func fillIdentity(v reflect.Value, path, typeName string) {
	sum := sha256.Sum256([]byte(path))
	rng := rand.New(rand.NewPCG(binary.LittleEndian.Uint64(sum[:8]), binary.LittleEndian.Uint64(sum[8:16])))
	switch v.Kind() {
	case reflect.String:
		v.SetString(identityWords[rng.IntN(len(identityWords))])
	case reflect.Bool:
		v.SetBool(rng.IntN(2) == 0)
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		if v.Type() == reflect.TypeOf(time.Duration(0)) {
			v.SetInt(int64(rng.IntN(7200)) * int64(time.Second))
			return
		}
		v.SetInt(int64(rng.IntN(7)) - 1)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		v.SetUint(uint64(rng.IntN(6)))
	case reflect.Float32, reflect.Float64:
		v.SetFloat(float64(rng.IntN(100)) / 4)
	case reflect.Pointer:
		if rng.IntN(3) == 0 {
			return
		}
		p := reflect.New(v.Type().Elem())
		fillIdentity(p.Elem(), path+"*", v.Type().Elem().Name())
		v.Set(p)
	case reflect.Slice:
		n := rng.IntN(4)
		s := reflect.MakeSlice(v.Type(), n, n)
		for i := range n {
			fillIdentity(s.Index(i), fmt.Sprintf("%s[%d]", path, i), v.Type().Elem().Name())
		}
		v.Set(s)
	case reflect.Array:
		for i := range v.Len() {
			fillIdentity(v.Index(i), fmt.Sprintf("%s[%d]", path, i), v.Type().Elem().Name())
		}
	case reflect.Map:
		if v.Type().Key().Kind() != reflect.String {
			return
		}
		n := rng.IntN(3)
		m := reflect.MakeMapWithSize(v.Type(), n)
		for i := range n {
			k := reflect.New(v.Type().Key()).Elem()
			k.SetString(fmt.Sprintf("k%d", i))
			e := reflect.New(v.Type().Elem()).Elem()
			fillIdentity(e, fmt.Sprintf("%s{%d}", path, i), v.Type().Elem().Name())
			m.SetMapIndex(k, e)
		}
		v.Set(m)
	case reflect.Struct:
		if v.Type() == reflect.TypeOf(time.Time{}) {
			v.Set(reflect.ValueOf(time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC).Add(time.Duration(rng.IntN(240)) * time.Hour)))
			return
		}
		for i := range v.NumField() {
			f := v.Type().Field(i)
			if !f.IsExported() || slices.Contains(identityAdded, f.Name) || slices.Contains(identityAdded, typeName+"."+f.Name) {
				continue
			}
			fillIdentity(v.Field(i), path+"."+f.Name, f.Type.Name())
		}
	}
}
