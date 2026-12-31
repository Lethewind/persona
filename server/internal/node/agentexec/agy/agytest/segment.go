package agytest

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func CheckWorkspace(t *testing.T, home string, got func(string) []json.RawMessage, call func(string, any) (json.RawMessage, error), trust func(), answer func(func(string, json.RawMessage) (any, error))) {
	t.Helper()
	args := struct {
		Launcher  string `json:"launcher"`
		Operation string `json:"operation_id,omitempty"`
		Mode      string `json:"empty_prepare,omitempty"`
		Cwd       string `json:"cwd,omitempty"`
		Text      string `json:"text,omitempty"`
		Client    string `json:"client_msg_id,omitempty"`
		Session   string `json:"session_id,omitempty"`
		Epoch     int    `json:"segment_epoch,omitempty"`
		Resume    bool   `json:"resume_only,omitempty"`
	}{Launcher: "agy"}
	check, err := call("assistant.segment.check", args)
	if err != nil || strings.Contains(string(check), "empty_prepare") {
		t.Fatalf("unverified runtime: %s %v", check, err)
	}
	trust()
	check, err = call("assistant.segment.check", args)
	if err != nil || !strings.Contains(string(check), proto.WorkspaceEmptyPrepare) {
		t.Fatalf("verified runtime: %s %v", check, err)
	}
	cwd := filepath.Join(home, ".persona", "tracks", "qa-space")
	if err := os.MkdirAll(cwd, 0700); err != nil {
		t.Fatal(err)
	}
	const id = "agy-01a19300-7e92-7073-9bb8-d2ad3126f328"
	answer(AnswerSession(proto.Session{SessionID: id, Cwd: cwd, Status: proto.StatusIdle}))
	args.Operation, args.Mode, args.Cwd = "workspace:root", proto.WorkspaceEmptyPrepare, cwd
	args.Text, args.Client = "must not leak", "client"
	raw, err := call("assistant.segment.prepare", args)
	starts := got("session.start")
	if err != nil || !strings.Contains(string(raw), id) || len(starts) != 1 || len(got("session.send")) != 0 || strings.Contains(string(starts[0]), "must not leak") {
		t.Fatalf("preparation: %s %v %s", raw, err, starts)
	}
	raw, err = call("assistant.segment.receipt", args)
	if err != nil || !strings.Contains(string(raw), id) {
		t.Fatalf("receipt: %s %v", raw, err)
	}
	args.Cwd = t.TempDir()
	if _, err := call("assistant.segment.prepare", args); err == nil {
		t.Fatal("accepted foreign directory")
	}
	args.Cwd = cwd
	args.Text, args.Session, args.Epoch, args.Resume = "actual message", id, 1, true
	for range 2 {
		raw, err = call("assistant.segment.input", args)
		if err != nil || !strings.Contains(string(raw), `"accepted":true`) {
			t.Fatalf("input: %s %v", raw, err)
		}
	}
	if got := got("session.send"); len(got) != 1 || !strings.Contains(string(got[0]), "actual message") || !strings.Contains(string(got[0]), `"client_msg_id":"client"`) {
		t.Fatalf("delivery: %s", got)
	}
}

func AnswerSession(row proto.Session) func(string, json.RawMessage) (any, error) {
	return func(method string, _ json.RawMessage) (any, error) {
		if method == "session.start" {
			return struct {
				Session proto.Session `json:"session"`
			}{row}, nil
		}
		return map[string]bool{"ok": true}, nil
	}
}
