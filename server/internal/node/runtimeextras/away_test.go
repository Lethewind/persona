package runtimeextras

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestRuntimeQueueReview(t *testing.T) {
	var row proto.Session
	if err := json.Unmarshal([]byte(`{"queued":["","later"],"queued_unconfirmed":[0]}`), &row); err != nil {
		t.Fatal(err)
	}
	away := AwayRow(row)
	if len(away.Queued) != 0 || away.Hierarchy != nil && len(away.Hierarchy.QueuedUnconfirmed) != 0 {
		t.Fatal("offline row retained the runtime queue")
	}
	data, err := json.Marshal(row)
	if err != nil || !strings.Contains(string(data), `"queued_unconfirmed":[0]`) || row.TurnError != "" {
		t.Fatalf("lost per-item delivery evidence: %s, %v", data, err)
	}
}

// A runtime that is restarting is said to be restarting, with a retry in a few seconds; one that is away is said not
// to run or not to have its plugin set up; one the node cannot name is the app the session runs in. Every one of these
// texts is in the reader's language, never with the words of the plumbing, and keeps the code and the data the apps
// read (#35543).
func TestAwayWordsRestartingApart(t *testing.T) {
	for _, c := range []struct {
		lang   i18n.Lang
		name   string
		coming bool
		want   []string
	}{
		{i18n.En, "Antigravity", true, []string{"Antigravity on this computer is restarting", "Try again in a few seconds"}},
		{i18n.En, "Antigravity", false, []string{"Antigravity isn’t connected to Persona on this computer", "isn’t running", "plugin isn’t set up"}},
		{i18n.En, "", true, []string{"The app this session runs in is restarting", "Try again in a few seconds"}},
		{i18n.En, " ", false, []string{"The app this session runs in isn’t connected to Persona", "isn’t running", "plugin isn’t set up"}},
		{i18n.ZhHans, "Antigravity", true, []string{"Antigravity 正在重启", "几秒"}},
		{i18n.ZhHans, "Antigravity", false, []string{"Antigravity 没有连上这台电脑上的 Persona", "没在运行", "插件没装好"}},
		{i18n.ZhHans, "", true, []string{"运行这个会话的应用正在重启", "几秒"}},
		{i18n.ZhHans, "", false, []string{"运行这个会话的应用没有连上这台电脑上的 Persona", "没在运行", "插件没装好"}},
		{i18n.Ja, "Antigravity", true, []string{"Antigravity は再起動中", "数秒"}},
		{i18n.Ja, "Antigravity", false, []string{"Antigravity はこのコンピューターの Persona に接続されていない", "プラグイン"}},
		{i18n.Ja, "", true, []string{"このセッションを実行しているアプリは再起動中", "数秒"}},
		{i18n.Ja, "", false, []string{"このセッションを実行しているアプリはこのコンピューターの Persona に接続されていない", "プラグイン"}},
	} {
		var re *rpc.Error
		if err := Away(c.lang, c.name, c.coming); !errors.As(err, &re) {
			t.Fatalf("%s %q coming=%v: %v is not a refusal", c.lang, c.name, c.coming, err)
		}
		if re.Code != "runtime_away" || string(re.Data) != `{"delivered":"none"}` {
			t.Errorf("%s %q coming=%v: code %q, data %s", c.lang, c.name, c.coming, re.Code, re.Data)
		}
		for _, w := range c.want {
			if !strings.Contains(re.Message, w) {
				t.Errorf("%s %q coming=%v: %q lacks %q", c.lang, c.name, c.coming, re.Message, w)
			}
		}
		lower := strings.ToLower(re.Message)
		for _, word := range []string{"hub", "node", "daemon", "runtime", "companion", "{app}"} {
			if strings.Contains(lower, word) {
				t.Errorf("%s %q coming=%v: %q says %q", c.lang, c.name, c.coming, re.Message, word)
			}
		}
		if other := Away(c.lang, c.name, !c.coming); other.Error() == re.Error() {
			t.Errorf("%s %q: restarting and away read the same: %q", c.lang, c.name, re.Message)
		}
	}
}

// A runtime counts as coming back for RejoinWindow after the runtime socket opened, and for as long after it left
// (Left: one the node brings back), by its id or by its name; not later, not another runtime, never without a name it
// left under, and never without a Rejoins.
func TestRejoinsComing(t *testing.T) {
	opened := time.Date(2026, 12, 19, 8, 0, 0, 0, time.UTC)
	r := NewRejoins(opened)
	if !r.Coming("agy", opened.Add(RejoinWindow-time.Second)) {
		t.Error("not coming back right after the socket opened")
	}
	later := opened.Add(time.Hour)
	if r.Coming("agy", later) {
		t.Error("coming back an hour after the socket opened, never having left")
	}
	r.Left(later, "agy", "Antigravity", "")
	for _, name := range []string{"agy", "Antigravity"} {
		if !r.Coming(name, later.Add(RejoinWindow-time.Second)) {
			t.Errorf("%s: not coming back right after it left", name)
		}
		if r.Coming(name, later.Add(RejoinWindow)) {
			t.Errorf("%s: still coming back a whole window after it left", name)
		}
	}
	if r.Coming("Paseo", later.Add(time.Second)) || r.Coming("", later.Add(time.Second)) {
		t.Error("a runtime that did not leave is coming back")
	}
	r.Left(later.Add(RejoinWindow), "Paseo")
	if _, kept := r.left["agy"]; kept {
		t.Error("what left a whole window before is still kept")
	}
	var none *Rejoins
	none.Left(later, "agy")
	if none.Coming("agy", later) {
		t.Error("a nil Rejoins says a runtime is coming back")
	}
}
