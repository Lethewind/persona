package orca

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

// blockedDirs are a computer's rules that block what is in one folder; "" blocks nothing.
type blockedDirs string

func (d blockedDirs) BlocksAgents() bool { return d != "" }
func (d blockedDirs) AgentPathBlocked(folder string) bool {
	return d != "" && (folder == string(d) || strings.HasPrefix(folder, string(d)+"/"))
}

// Every chat of a bot in a blocked folder is refused, whichever way it is known as the bot's, and no other chat is. The book
// alone tells: nothing here asks Orca, which may be closed.
func TestRefuseBlockedBot(t *testing.T) {
	const home, other = "/bots/helper", "/bots/second"
	path := filepath.Join(t.TempDir(), "chats.json")
	book, now := OpenBook(path), time.Unix(1_700_000_000, 0)
	id := map[string]string{} // the Persona session of each chat
	for _, e := range []Entry{
		{Orca: "home", Agent: "claude", Provider: "11111111-1234-5678-90ab-cdef12345678", Cwd: home, Bot: "Helper", BotID: "b1", Home: true},
		{Orca: "earlier", Agent: "codex", Provider: "earlier-of-its-agent", Cwd: home, Bot: "Helper", BotID: "b1"},
		{Orca: "side", Agent: "claude", Provider: "22222222-1234-5678-90ab-cdef12345678", Cwd: "/work/site", Bot: "Helper", BotID: "b1"},
		{Orca: "second", Agent: "claude", Provider: "33333333-1234-5678-90ab-cdef12345678", Cwd: other, Bot: "Second", BotID: "b2", Home: true},
		{Orca: "plain", Agent: "claude", Provider: "44444444-1234-5678-90ab-cdef12345678", Cwd: "/work/site"},
	} {
		id[e.Orca] = book.Note(e, now).Persona
	}
	book.Flush(now, true)
	works := map[string]string{"run": home + "/notes", "elsewhere": "/work/plain"}
	cwd := func(session string) string { return works[session] }
	refused := func(method string, params any, dirs blockedDirs) bool {
		t.Helper()
		raw, _ := json.Marshal(params)
		looked := false
		err := RefuseBlockedBot(context.Background(), method, raw, func() string { looked = true; return path }, nil, cwd, dirs)
		if looked && dirs == "" {
			t.Errorf("%s: the book is looked for while nothing is blocked", method)
		}
		var said *rpc.Error
		if errors.As(err, &said) && (said.Code != proto.CodeBotBlocked || strings.Contains(said.Message+string(said.Data), "/") || strings.Contains(said.Message, "Helper")) {
			t.Errorf("%s %s: the refusal %+v", method, raw, said)
		}
		return err != nil
	}
	of := func(session string) map[string]string { return map[string]string{"session_id": session} }
	for _, c := range []struct {
		what, session string
		dirs          blockedDirs
		want          bool
	}{
		{"its Home Chat", id["home"], home, true},
		{"its Home Chat, a folder above", id["home"], "/bots", true},
		{"an earlier Home Chat", id["earlier"], home, true},
		{"that by its agent's own id", "earlier-of-its-agent", home, true},
		{"a side chat that works elsewhere", id["side"], home, true},
		{"a side chat whose own folder is", id["side"], "/work/site", true},
		{"a run in its home folder", "run", home, true},
		{"its Home Chat while another folder is", id["home"], other, false},
		{"its Home Chat, no rule", id["home"], "", false},
		{"another bot's", id["second"], home, false},
		{"a chat of nobody's in a blocked folder", id["plain"], "/work/site", false},
		{"another such chat", "elsewhere", "/work/plain", false},
		{"a chat nobody knows", "unknown", home, false},
	} {
		if got := refused("session.items", of(c.session), c.dirs); got != c.want {
			t.Errorf("%s: refused %t, want %t", c.what, got, c.want)
		}
	}
	for _, method := range []string{"session.send", "session.queue.replace", "session.fork", "session.watch", "terminal.input"} {
		if !refused(method, of(id["home"]), home) {
			t.Errorf("%s is answered", method)
		}
	}
	for _, method := range []string{"session.interrupt", "session.queue.withdraw", "session.unwatch", proto.MethodSessionEchoStatus} {
		if refused(method, of(id["home"]), home) {
			t.Errorf("%s is refused", method)
		}
	}
	if !refused("session.start", map[string]string{"resume_session_id": id["home"]}, home) || refused("session.start", map[string]string{"cwd": home}, home) {
		t.Error("a start that goes on with its chat is to be refused, and one that names no chat is not")
	}
	// A computer without bots goes by its rules as before.
	if BlockedBotChat("", new(orcahost.BotHomes), "run", cwd, blockedDirs(home).AgentPathBlocked) {
		t.Error("a chat is refused where no bot is known")
	}
}

// The computer says of the sessions it is asked about, and of no other, which it has listed as a bot's chat, closed ones too: by their id
// and the bot's. It says so whether or not a folder is blocked, and never by a folder or a name alone. Of the others it says which were seen
// to be nobody's: not one that it merely has no bot for, nor one that it does not have.
func TestWhichSessionsAreABotsChats(t *testing.T) {
	path := filepath.Join(t.TempDir(), "chats.json")
	book, now := OpenBook(path), time.Unix(1_700_000_000, 0)
	id := map[string]wireids.SessionID{}
	for _, e := range []Entry{
		{Orca: "home", Agent: "codex", Cwd: "/bots/helper", Bot: "Helper", BotID: "b1", Home: true},
		{Orca: "side", Agent: "claude", Provider: "22222222-1234-5678-90ab-cdef12345678", Cwd: "/work/site", Bot: "Helper", BotID: "b1"},
		{Orca: "homeless", Agent: "codex", Cwd: "/bots/third", Bot: "Third", BotID: "b3"},
		{Orca: "by-name", Agent: "codex", Cwd: "/bots/helper", Bot: "Helper"},
		{Orca: "plain", Agent: "codex", Cwd: "/bots/helper"},
		{Orca: "not-asked", Agent: "codex", Cwd: "/bots/helper", Bot: "Helper", BotID: "b1"},
		{Orca: "nobodys", Agent: "codex", Cwd: "/work/site", Nobodys: true},
		{Orca: "unsaid", Agent: "codex", Cwd: "/work/site"},
		{Orca: "nobodys-not-asked", Agent: "codex", Cwd: "/work/site", Nobodys: true},
		{Orca: "in-its-folder", Agent: "codex", Cwd: "/bots/helper/notes", Nobodys: true},
	} {
		id[e.Orca] = wireids.SessionID(book.Note(e, now).Persona)
	}
	book.Flush(now, true)
	raw, _ := json.Marshal(proto.SessionsBotsRequest{Sessions: []wireids.SessionID{id["home"], id["side"], id["homeless"], id["by-name"], id["plain"], id["nobodys"], id["unsaid"], id["in-its-folder"], "unknown", ""}})
	for _, dirs := range []blockedDirs{"", "/bots/helper"} {
		answer, err, done := AboutChats(context.Background(), proto.MethodSessionsBots, raw, func() string { return path }, nil, func(string) string { return "" }, dirs)
		got, _ := answer.(proto.SessionsBots)
		if err != nil || !done || len(got.Chats) != 3 {
			t.Fatalf("%+v, %v, %t", answer, err, done)
		}
		if !slices.Equal(got.Nobodys, []wireids.SessionID{id["nobodys"]}) {
			t.Errorf("seen to be nobody's: %v", got.Nobodys)
		}
		wantUnknown := []wireids.SessionID{id["by-name"], id["plain"], id["unsaid"], id["in-its-folder"]}
		slices.Sort(wantUnknown)
		slices.Sort(got.Unknown)
		if !slices.Equal(got.Unknown, wantUnknown) {
			t.Errorf("explicitly uncertain: %v, want %v", got.Unknown, wantUnknown)
		}
		slices.SortFunc(got.Chats, func(a, b proto.SessionOfBot) int { return strings.Compare(a.Folder, b.Folder) })
		for i, want := range []proto.SessionOfBot{
			{SessionID: id["home"], Bot: proto.BotRef{ID: "b1", Name: "Helper"}, Folder: "/bots/helper", Home: "/bots/helper"},
			{SessionID: id["homeless"], Bot: proto.BotRef{ID: "b3", Name: "Third"}, Folder: "/bots/third"},
			{SessionID: id["side"], Bot: proto.BotRef{ID: "b1", Name: "Helper"}, Folder: "/work/site", Home: "/bots/helper"},
		} {
			if got.Chats[i] != want {
				t.Errorf("%+v, want %+v", got.Chats[i], want)
			}
		}
	}
	if answer, err, done := AboutChats(context.Background(), proto.MethodSessionsBots, json.RawMessage(`{"sessions":[]}`), func() string { return "" }, nil, nil, blockedDirs("")); err != nil || !done || len(answer.(proto.SessionsBots).Chats) != 0 {
		t.Errorf("asked of none: %+v, %v", answer, err)
	}
	if _, err, done := AboutChats(context.Background(), "session.info", json.RawMessage(`{"session_id":"x"}`), func() string { return path }, nil, func(string) string { return "" }, blockedDirs("")); err != nil || done {
		t.Errorf("another call: %v, %t", err, done)
	}
}
