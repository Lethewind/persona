package lark

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botcard"
)

func groupMirror() assistantwire.LarkMirror {
	to := taskMirrorRef("server", "run", "Report")
	to.ThreadChatID = "oc_group"
	to.StillDue = func(context.Context, bool) bool { return true }
	return to
}

func assertGroupPost(t *testing.T, p map[string]any, parent string) {
	t.Helper()
	if p["chat_id"] != "oc_group" || p["no_detour"] != true || p["reply_to"] != parent || (p["in_thread"] == true) != (parent != "") {
		t.Fatalf("want a group card with parent %q, got %+v", parent, p)
	}
}

// Exercise the actual briefing port so splitting, the first-card receipt and the missing-piece
// note all share the same route. No card may become a second top-level post or a DM.
func TestGroupMirrorContinuations(t *testing.T) {
	for _, tc := range []struct {
		name                               string
		root                               string
		second                             error
		wantPosts, wantNotes, wantReceipts int
	}{
		{"complete", "om_root", nil, 3, 0, 1},
		{"missing piece", "om_root", errors.New("transport down"), 3, 1, 1},
		{"deleted root", "om_root", &botcard.APIError{Code: 230011}, 2, 0, 1},
		{"missing root id", "", nil, 1, 0, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeHub()
			st := readyPushStatus()
			st.OwnerChatID = "oc_private"
			st.Chats = []string{"oc_group"}
			f.answerApp(AppFeishu, FeishuStatusGet, func(json.RawMessage) (any, error) { return st, nil })
			n := 0
			f.answerApp(AppFeishu, FeishuPost, func(json.RawMessage) (any, error) {
				n++
				if n == 1 {
					return map[string]any{"message_id": tc.root}, nil
				}
				if n == 2 && tc.second != nil {
					return nil, tc.second
				}
				return map[string]any{"message_id": fmt.Sprintf("om_%d", n)}, nil
			})
			s := newTestService(t, f)
			card := botcard.NewCard("Report", botcard.Blue, "Report")
			receipts := 0
			s.layer.MirrorPost(t.Context(), groupMirror(), "en", []*botcard.Card{card, card, card}, []string{"a", "b", "c"}, "occurrence", func() { receipts++ })
			posts, notes := f.appParams(AppFeishu, FeishuPost), f.appParams(AppFeishu, FeishuText)
			if len(posts) != tc.wantPosts || len(notes) != tc.wantNotes || receipts != tc.wantReceipts {
				t.Fatalf("got %d posts, %d notes and %d receipts", len(posts), len(notes), receipts)
			}
			for i, p := range posts {
				parent := ""
				if i > 0 {
					parent = tc.root
				}
				assertGroupPost(t, p, parent)
				if p["uuid"] != fmt.Sprintf("occurrence%d", i) {
					t.Fatalf("piece %d key: %v", i, p["uuid"])
				}
			}
			for _, p := range notes {
				assertGroupPost(t, p, tc.root)
			}
			if botcard.MessageGone(tc.second) {
				if _, ok := s.chat().topicSession(t.Context(), "oc_group", "omt_removed", tc.root); ok {
					t.Fatal("withdrawn root retained its provisional topic binding")
				}
			}
			if len(posts) == 3 {
				for _, id := range []string{tc.root, "om_3"} {
					if got := s.chat().botTargetFor("", id); got.Kind != targetPersona || got.SessionID != "run" {
						t.Fatalf("message %s bound to %+v", id, got)
					}
				}
				if _, ok := s.chat().topicSession(t.Context(), "oc_other", "omt_reply", tc.root); ok {
					t.Fatal("a root from another chat captured a reply")
				}
			}
		})
	}
}

func TestGroupMirrorRetry(t *testing.T) {
	for _, tc := range []struct {
		name                    string
		thread                  assistantwire.FeishuThreadID
		revoked, offline, stale bool
		want                    int
	}{
		{name: "group", want: 2},
		{name: "existing thread", thread: "om_existing", want: 2},
		{name: "group revoked", revoked: true, want: 1},
		{name: "thread revoked", thread: "om_existing", revoked: true, want: 1},
		{name: "bot unavailable", offline: true, want: 1},
		{name: "turn no longer due", stale: true, want: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeHub()
			failed := false
			f.answerApp(AppFeishu, FeishuStatusGet, func(json.RawMessage) (any, error) {
				st := readyPushStatus()
				st.OwnerChatID = "oc_private"
				st.Features.Pushes = false
				st.Ready = !(failed && tc.offline)
				if !failed || !tc.revoked {
					st.Chats = []string{"oc_group"}
				}
				return st, nil
			})
			f.answerApp(AppFeishu, FeishuPost, func(json.RawMessage) (any, error) {
				if !failed {
					failed = true
					return nil, errors.New("transient post failure")
				}
				return map[string]any{"message_id": "om_result"}, nil
			})
			s := newTestService(t, f)
			s.setLarkTiming("mirror_retry", time.Millisecond)
			to := groupMirror()
			to.ThreadID = tc.thread
			to.StillDue = func(context.Context, bool) bool { return !tc.stale }
			s.layer.Mirror(t.Context(), to, "en", taskTurn("Report", "Results", "turn"))
			requirePushLayerWait(t, s.layer, nil)
			posts := f.appParams(AppFeishu, FeishuPost)
			if len(posts) != tc.want || len(f.appParams(AppFeishu, FeishuStatusGet)) < 2 {
				t.Fatalf("expected fresh authorization and %d attempts, got %+v", tc.want, posts)
			}
			for _, p := range posts {
				assertGroupPost(t, p, string(tc.thread))
				if p["uuid"] == "" || p["uuid"] != posts[0]["uuid"] {
					t.Fatalf("unstable retry key: %+v", p)
				}
			}
		})
	}
}

func TestGroupMirrorLegacyStatus(t *testing.T) {
	st := readyPushStatus()
	st.Chats = []string{"oc_private", "oc_group"}
	to := groupMirror()
	to.ThreadChatID = "oc_private"
	if mirrorGroupAllowed(st, to) {
		t.Fatal("an unidentified private chat must not receive a top-level group post")
	}
	to.ThreadChatID = "oc_group"
	st.HomeChat = "oc_group"
	if !mirrorGroupAllowed(st, to) {
		t.Fatal("the opted-in home group is known even on older hubs")
	}
	st.HomeChat = ""
	to.ThreadID = "om_known"
	if !mirrorGroupAllowed(st, to) {
		t.Fatal("legacy status must still support existing topic delivery")
	}
}

func TestGroupDestinationCannotEnterTaskDigest(t *testing.T) {
	for _, chat := range []assistantwire.FeishuChatID{"oc_group", "oc_private", "oc_denied"} {
		t.Run(string(chat), func(t *testing.T) {
			f := newFakeHub()
			st := readyPushStatus()
			st.OwnerChatID = "oc_private"
			st.Chats = []string{"oc_private", "oc_group"}
			f.answerApp(AppFeishu, FeishuStatusGet, func(json.RawMessage) (any, error) { return st, nil })
			f.answerApp(AppFeishu, FeishuPost, func(json.RawMessage) (any, error) { return map[string]any{"message_id": "om_result"}, nil })
			s := newTestService(t, f)
			to := groupMirror()
			to.ThreadChatID = chat
			for _, turn := range []string{"first", "second"} {
				s.layer.TaskDigestMirror(t.Context(), to, taskTurn("Report", "Results", turn))
			}
			posts := f.appParams(AppFeishu, FeishuPost)
			want := 0
			if chat == "oc_group" {
				want = 2
			}
			if len(posts) != want || len(f.appParams(AppFeishu, FeishuUpdateCard)) != 0 {
				t.Fatalf("want %d independent posts, got %+v", want, posts)
			}
			for _, p := range posts {
				assertGroupPost(t, p, "")
			}
		})
	}
}
