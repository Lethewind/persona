package voice

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/voice/internal/i18n"
	extwire "github.com/nwverse/persona/sdk/go/wire"
)

// What the upstream model is told of the avatar's face (voice/avatar, avatar_instructions.go, docs/assistant/voice.md
// 5.13 "What the model is told"): a realtime session is told while the avatar's video is shown and told again at each
// change; a session on another dialect is told as it starts when the avatar is expected on screen, without waiting for
// its video, and keeps it until the next session.

// avatarLine is voice/avatar in language l for owner ("" is the language's word for the user).
func avatarLine(t *testing.T, l i18n.Lang, owner string) string {
	t.Helper()
	switch l {
	case i18n.En:
		return firstNonEmpty(owner, "the user") + "'s screen shows your image: an animated character's face made from a portrait, whose " +
			"lips move with your voice while its video plays. You cannot see that screen and cannot change the face, the eyes or " +
			"the expression when asked; you do not know what the portrait looks like unless you are told. Never say you have no " +
			"image or are only a voice; bring it up only when asked or when it matters, and keep it short."
	case i18n.Ja:
		return firstNonEmpty(owner, "ユーザー") + "の画面には、あなたの姿が映っています。一枚の人物像から作ったキャラクターの顔のアニメーションで、映像が流れているあいだはあなたの声に合わせて口が動きます。" +
			"あなたにはその画面は見えず、頼まれても顔や目、表情を変えることはできません。人物像がどんな見た目かも、教えられないかぎりわかりません。" +
			"自分には姿がない、声だけだとは決して言わないでください。顔のことは聞かれたときや関係があるときだけ、短く話してください。"
	case i18n.ZhHans:
		return firstNonEmpty(owner, "用户") + "的屏幕上显示的是你的形象：一张由人像生成的动画角色脸，视频正常时嘴会跟着你的声音动。你看不到屏幕，也不能按要求改变脸、眼睛或表情；" +
			"没人告诉你的话，你也不知道人像长什么样。绝不要说自己没有形象或只是语音。只在被问到或相关时提起，简短说。"
	}
	t.Fatalf("no avatar line in %s", l)
	return ""
}

// avatarInstructionsCall is a call without TTS (the upstream's own speech) bound to agent a1 in language l on dialect
// (DialectRealtime or DialectLive): with the avatar set up (configured), the app asking for it (ask), its sessions
// dialed on fake (nil: one whose dial never returns, so the avatar stays starting).
func avatarInstructionsCall(t *testing.T, l i18n.Lang, dialect string, configured, ask bool, fake *fakeAvatar) (*sessionsUp, *app) {
	t.Helper()
	up := newSessionsUp(t, false, nil)
	return up, avatarInstructionsCallOn(t, up, l, dialect, configured, ask, fake)
}

// avatarInstructionsCallOn is avatarInstructionsCall on up (its slow sessions set before the call).
func avatarInstructionsCallOn(t *testing.T, up *sessionsUp, l i18n.Lang, dialect string, configured, ask bool, fake *fakeAvatar) *app {
	t.Helper()
	cfg := Config{Providers: []Provider{{ID: "rt", URL: up.url(), Dialect: dialect, Models: []string{"m1"}, Tools: new(false)}}}
	if configured {
		withAvatar(&cfg)
	}
	pl := testPlugin(t, cfg, agentHub(t).server(t))
	if fake == nil {
		fake = newFakeAvatar()
		fake.block = make(chan struct{}) // the call's end cancels the dial
	}
	fake.attach(pl)
	more := map[string]any{}
	if ask {
		more = avatarStartMore
	}
	a := dialApp(t, pl, boundStart("a1", more), http.Header{extwire.HeaderLang: {string(l)}})
	a.until(ofType("ready"))
	return a
}

// startInstructions are the instructions session n started with (its session.start or session.update).
func startInstructions(t *testing.T, up *sessionsUp, n int) string {
	t.Helper()
	f := up.find(t, n, "its start", func(f map[string]any) bool { return f["type"] == "session.start" || f["type"] == "session.update" })
	s, _ := f["session"].(map[string]any)
	ins, ok := s["instructions"].(string)
	if !ok || ins == "" {
		t.Fatalf("session %d started without instructions: %v", n, f)
	}
	return ins
}

// instructionUpdates are the instructions session n was given after its start: session.update frames that set only
// its instructions (the realtime dialect's newInstructions).
func instructionUpdates(up *sessionsUp, n int) []string {
	var out []string
	for _, f := range up.frames(n) {
		s, _ := f["session"].(map[string]any)
		if f["type"] != "session.update" || len(s) != 2 || s["type"] != "realtime" {
			continue
		}
		if ins, ok := s["instructions"].(string); ok {
			out = append(out, ins)
		}
	}
	return out
}

// update waits for session n's update number k (from 0).
func update(t *testing.T, up *sessionsUp, n, k int) string {
	t.Helper()
	var got []string
	waitFor(t, fmt.Sprintf("session %d's instructions update %d", n, k), func() bool {
		got = instructionUpdates(up, n)
		return len(got) > k
	})
	return got[k]
}

// noMoreUpdates: session n is not given new instructions past its k for a while, nor anything else of the avatar.
func noMoreUpdates(t *testing.T, up *sessionsUp, n, k int) {
	t.Helper()
	wait := time.NewTimer(300 * time.Millisecond)
	defer wait.Stop()
	<-wait.C
	if got := instructionUpdates(up, n); len(got) != k {
		t.Fatalf("session %d was given new instructions %d times, want %d: %q", n, len(got), k, got)
	}
}

func avatarIn(state, reason string) func(map[string]any) bool {
	return func(f map[string]any) bool {
		return f["type"] == "avatar" && f["state"] == state && (reason == "" || f["reason"] == reason)
	}
}

func avatarView(on bool) map[string]any { return map[string]any{"type": "avatar_view", "on": on} }

// goLive has the avatar session s send its first video frame and waits for the app to hear it is live.
func goLive(a *app, s *fakeAvatarSession) {
	s.ev.video(keyAU(), true, 0)
	a.until(avatarIn(avatarLive, ""))
}

// withLine checks that with is without and the face line, once, after the identity line.
func withLine(t *testing.T, with, without, line string) {
	t.Helper()
	if strings.Count(with, "\n"+line+"\n") != 1 || strings.Replace(with, "\n"+line, "", 1) != without {
		t.Fatalf("not the instructions with the face line after the identity line:\n%s\n--- without ---\n%s", with, without)
	}
}

// A call whose avatar is live and shown is told about its face, in every language, and told again without it once the
// app stops showing it: the session starts before the avatar is live, so it starts without the line; the update with
// it is the start's instructions with that one line, the update without it is the start's byte for byte, and both
// change nothing else of the session.
func TestAvatarInstructionsLiveAndShown(t *testing.T) {
	for _, l := range i18n.Langs {
		t.Run(string(l), func(t *testing.T) {
			fake := newFakeAvatar()
			up, a := avatarInstructionsCall(t, l, DialectRealtime, true, true, fake)
			start := startInstructions(t, up, 0)
			line := avatarLine(t, l, "")
			if strings.Contains(start, line) {
				t.Fatalf("the session was told about a face before the avatar was live:\n%s", start)
			}
			goLive(a, fake.session(t))
			noMoreUpdates(t, up, 0, 0) // live, but the app does not show it yet
			a.send(avatarView(true))
			withLine(t, update(t, up, 0, 0), start, line)
			a.send(avatarView(false)) // Show Avatar off, Reduce Motion, Low Power, the call page hidden
			if got := update(t, up, 0, 1); got != start {
				t.Fatalf("the instructions after the app stopped showing the face are not the start's:\n%s", got)
			}
			a.send(avatarView(false))
			noMoreUpdates(t, up, 0, 2) // nothing changed
		})
	}
}

// Without the avatar, the instructions are what they always were, on either kind of dialect: a call on an extension
// without the avatar, and one from an app that cannot show it on an extension with one, are told the same, byte for
// byte, and nothing more, even for a stray avatar_view; the avatar is never dialed for the app that did not ask.
func TestAvatarInstructionsWithoutTheAvatar(t *testing.T) {
	for _, dialect := range []string{DialectRealtime, DialectLive} {
		for _, l := range i18n.Langs {
			t.Run(dialect+"/"+string(l), func(t *testing.T) {
				up, a := avatarInstructionsCall(t, l, dialect, false, true, nil)
				unset := startInstructions(t, up, 0)
				fake := newFakeAvatar()
				up2, a2 := avatarInstructionsCall(t, l, dialect, true, false, fake)
				if old := startInstructions(t, up2, 0); old != unset {
					t.Fatalf("an app without the avatar is told differently on an extension with one:\n%s\n---\n%s", old, unset)
				}
				for _, word := range []string{"portrait", "人像", "人物像"} {
					if strings.Contains(unset, word) {
						t.Fatalf("a call without the avatar mentions %q:\n%s", word, unset)
					}
				}
				a.send(avatarView(true))
				a2.send(avatarView(true))
				noMoreUpdates(t, up, 0, 0)
				noMoreUpdates(t, up2, 0, 0)
				if n := fake.dialCount(); n != 0 {
					t.Fatalf("%d avatar sessions dialed for an app that did not ask", n)
				}
			})
		}
	}
}

// An avatar whose session did not start is never claimed: the call goes on with voice, its session was not told about
// a face, and the app showing its own picture (an avatar_view on) does not make it so.
func TestAvatarInstructionsAfterAFailedStart(t *testing.T) {
	fake := newFakeAvatar()
	fake.fail = &avatarDialError{step: avatarStepCreate, err: avatarHTTPError{status: 503}}
	up, a := avatarInstructionsCall(t, i18n.En, DialectRealtime, true, true, fake)
	waitFor(t, "the avatar's dial", func() bool { return fake.dialCount() == 1 })
	fake.joined(t)
	if start := startInstructions(t, up, 0); strings.Contains(start, avatarLine(t, i18n.En, "")) {
		t.Fatalf("a call whose avatar did not start was told about a face:\n%s", start)
	}
	a.send(avatarView(true))
	noMoreUpdates(t, up, 0, 0)
}

// The line follows the avatar for the rest of the call: the avatar leaving drops it at once; a session that starts while
// the face is shown starts with it; a pause ends the avatar and the woken session starts without the line, until the
// avatar the wake builds is live again, which here happens while that session starts: it is told once it is up.
func TestAvatarInstructionsTurnedOffMidCall(t *testing.T) {
	line := avatarLine(t, i18n.En, "")
	releases := map[int]func(){}
	shown := func(t *testing.T, slow ...int) (*sessionsUp, *app, *fakeAvatar, *fakeAvatarSession, string) {
		fake := newFakeAvatar()
		up := newSessionsUp(t, false, nil)
		for _, n := range slow {
			releases[n] = up.slowStart(t, n)
		}
		a := avatarInstructionsCallOn(t, up, i18n.En, DialectRealtime, true, true, fake)
		start := startInstructions(t, up, 0)
		s := fake.session(t)
		goLive(a, s)
		a.send(avatarView(true))
		withLine(t, update(t, up, 0, 0), start, line)
		return up, a, fake, s, start
	}
	t.Run("the avatar left", func(t *testing.T) {
		up, a, _, s, start := shown(t)
		s.ev.gone("the avatar left the room")
		a.until(avatarIn(avatarOff, avatarLost))
		if got := update(t, up, 0, 1); got != start {
			t.Fatalf("the instructions after the avatar left are not the start's:\n%s", got)
		}
	})
	t.Run("a reconnect while shown", func(t *testing.T) {
		up, a, _, _, start := shown(t)
		up.drop(0)
		a.until(linkIn(linkLive))
		withLine(t, startInstructions(t, up, 1), start, line)
		noMoreUpdates(t, up, 1, 0)
	})
	t.Run("paused and woken", func(t *testing.T) {
		up, a, fake, s, start := shown(t, 1)
		a.send(hold(true))
		a.until(avatarIn(avatarOff, avatarPaused))
		s.next(t, "close")
		a.send(hold(false))
		if woken := startInstructions(t, up, 1); woken != start {
			t.Fatalf("the woken session started with a face the new avatar has not shown yet:\n%s", woken)
		}
		goLive(a, fake.session(t)) // while the woken session starts
		noMoreUpdates(t, up, 1, 0)
		releases[1]()
		a.until(linkIn(linkLive))
		withLine(t, update(t, up, 1, 0), start, line)
		noMoreUpdates(t, up, 1, 1)
	})
}

// injected are the frames of session n that put text into a live-dialect session after its start (a typed turn, a
// thinking): none may come of the avatar.
func injected(up *sessionsUp, n int) []map[string]any {
	var out []map[string]any
	for _, f := range up.frames(n) {
		if f["type"] == "session.commentary.append" || f["type"] == "session.thinking.append" || f["type"] == "session.update" {
			out = append(out, f)
		}
	}
	return out
}

// noInjection: session n gets nothing of the avatar after its start for a while (no new instructions, no text).
func noInjection(t *testing.T, up *sessionsUp, n int) {
	t.Helper()
	wait := time.NewTimer(300 * time.Millisecond)
	defer wait.Stop()
	<-wait.C
	if got := injected(up, n); len(got) != 0 {
		t.Fatalf("session %d was sent %d frames after its start: %v", n, len(got), got)
	}
}

// The live dialect's service takes no new instructions within a session (immutable_field_update) and nothing put into
// one is sure to stay unspoken: a session is told as it starts, the line in when the avatar is expected on screen,
// without waiting for its first video frame; nothing is sent to a session as the face comes and goes; the next session
// starts as things are then, byte for byte a call's without the avatar when it is not on screen.
func TestAvatarInstructionsOnTheLiveDialect(t *testing.T) {
	plain := func(t *testing.T, l i18n.Lang) string {
		up, _ := avatarInstructionsCall(t, l, DialectLive, false, true, nil)
		return startInstructions(t, up, 0)
	}
	t.Run("the first session, before the first frame", func(t *testing.T) {
		for _, l := range i18n.Langs {
			t.Run(string(l), func(t *testing.T) {
				up, _ := avatarInstructionsCall(t, l, DialectLive, true, true, nil) // the avatar's dial never returns: starting
				withLine(t, startInstructions(t, up, 0), plain(t, l), avatarLine(t, l, ""))
			})
		}
	})
	t.Run("the app does not show it: the next session drops it, and takes it back", func(t *testing.T) {
		fake := newFakeAvatar()
		up, a := avatarInstructionsCall(t, i18n.En, DialectLive, true, true, fake)
		without, line := plain(t, i18n.En), avatarLine(t, i18n.En, "")
		withLine(t, startInstructions(t, up, 0), without, line)
		goLive(a, fake.session(t))
		next := func(n int) string {
			noInjection(t, up, n)
			up.drop(n)
			a.until(linkIn(linkLive))
			return startInstructions(t, up, n+1)
		}
		a.send(avatarView(false)) // its first word: the call page hidden from the start, Show Avatar off, Reduce Motion
		if got := next(0); got != without {
			t.Fatalf("the session after the app said it does not show the avatar is not a call's without it:\n%s", got)
		}
		a.send(avatarView(true))
		withLine(t, next(1), without, line)
		a.send(avatarView(false)) // stopped showing it: Low Power, the call minimised
		if got := next(2); got != without {
			t.Fatalf("the session after the app stopped showing the avatar is not a call's without it:\n%s", got)
		}
	})
	t.Run("the avatar fails: the next session drops it", func(t *testing.T) {
		fake := newFakeAvatar()
		fake.block, fake.fail = make(chan struct{}), &avatarDialError{step: avatarStepCreate, err: avatarHTTPError{status: 503}}
		up, a := avatarInstructionsCall(t, i18n.En, DialectLive, true, true, fake)
		without, line := plain(t, i18n.En), avatarLine(t, i18n.En, "")
		withLine(t, startInstructions(t, up, 0), without, line) // still starting
		close(fake.block)
		a.until(avatarIn(avatarOff, avatarCreateFailed))
		a.send(avatarView(false)) // as the apps do for an avatar that is off
		noInjection(t, up, 0)
		up.drop(0)
		a.until(linkIn(linkLive))
		if got := startInstructions(t, up, 1); got != without {
			t.Fatalf("the session after the avatar failed is not a call's without it:\n%s", got)
		}
	})
	t.Run("paused and woken: the woken session has it before the app says again", func(t *testing.T) {
		fake := newFakeAvatar()
		up, a := avatarInstructionsCall(t, i18n.En, DialectLive, true, true, fake)
		s := fake.session(t)
		goLive(a, s)
		a.send(avatarView(true))
		a.send(hold(true))
		a.until(avatarIn(avatarOff, avatarPaused))
		a.send(avatarView(false)) // the apps stop showing an avatar that is off
		s.next(t, "close")
		a.send(hold(false))
		a.until(linkIn(linkLive))
		withLine(t, startInstructions(t, up, 1), plain(t, i18n.En), avatarLine(t, i18n.En, ""))
	})
	t.Run("a wake that does not build it again drops it", func(t *testing.T) {
		setVar(t, &avatarFirstVideoMost, 200*time.Millisecond)
		fake := newFakeAvatar()
		up, a := avatarInstructionsCall(t, i18n.En, DialectLive, true, true, fake)
		fake.session(t)
		a.until(avatarIn(avatarOff, avatarNoVideo))
		a.send(hold(true))
		a.until(linkIn(linkPaused))
		a.send(hold(false))
		a.until(linkIn(linkLive))
		if got := startInstructions(t, up, 1); got != plain(t, i18n.En) {
			t.Fatalf("the woken session is told about an avatar that stays off:\n%s", got)
		}
		if n := fake.dialCount(); n != 1 {
			t.Fatalf("%d avatar sessions dialed, want 1 (the wake does not try again)", n)
		}
	})
}
