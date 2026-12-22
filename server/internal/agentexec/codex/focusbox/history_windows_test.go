//go:build windows && focuslab

package focusbox

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/sqlitecli"
)

const fixtureThread = "11111111-2222-4333-8444-555555555555"

func sqlite(t *testing.T) string {
	t.Helper()
	path, err := exec.LookPath("sqlite3")
	if err != nil {
		t.Skip("sqlite3 required")
	}
	return path
}
func sqliteWrite(t *testing.T, db, sql string) {
	t.Helper()
	if out, err := exec.Command(sqlite(t), db, sql).CombinedOutput(); err != nil {
		t.Fatal(err, string(out))
	}
}
func historyClient(t *testing.T) Client {
	exe := sqlite(t)
	return Client{historyDB: func(home string) string { return filepath.Join(home, "thread_history_1.sqlite") },
		read: func(ctx context.Context, db string, input io.Reader, into any, query ...string) error {
			return sqlitecli.ReadJSON(ctx, exe, db, input, into, query...)
		}}
}
func TestFocusLabProbeHistory(t *testing.T) {
	id, mid := fixtureThread, "m"
	history := filepath.Join(t.TempDir(), "fixture")
	if e := os.Mkdir(history, 0700); e != nil {
		t.Fatal(e)
	}
	file := filepath.Join(history, "thread_history_1.sqlite")
	sqliteWrite(t, file, "create table thread_items(thread_id text,item_type text,item_json text);")
	client := historyClient(t)
	client.home = history
	client.thread = id
	tx := NewNative(t.Context(), func(_ context.Context, method string, _ any, into any) error {
		if method != "thread/queue/list" {
			t.Fatal(method)
		}
		return json.Unmarshal([]byte(`{"data":[]}`), into)
	}, client)
	target := Target{Thread: id, Home: history}
	m := Message{ID: MessageID(mid), Text: "lab only"}
	for i, key := range []string{"other", mid, mid} {
		sqliteWrite(t, file, fmt.Sprintf("insert into thread_items values('%s','userMessage','{\"clientId\":\"%s\",\"content\":[{\"type\":\"text\",\"text\":\"lab only\"}]}');", id, key))
		status, e := tx.Probe(target, m)
		if i == 0 && (e != nil || status != "") || i == 1 && (e != nil || status != "consumed") || i == 2 && e == nil {
			t.Fatal(i, status, e)
		}
	}
}

func TestFocusLabReplyIdentity(t *testing.T) {
	if !Available {
		t.Skip("requires focuslab")
	}
	home := t.TempDir()
	file := filepath.Join(home, "thread_history_1.sqlite")
	id := fixtureThread
	m := Message{ID: "m", Digest: sha256.Sum256([]byte("hello"))}
	sqliteWrite(t, file, fmt.Sprintf(`
 CREATE TABLE thread_turns(thread_id,turn_id,status,completed_at,first_user_item_id,final_agent_item_id);
 CREATE TABLE thread_items(thread_id,turn_id,item_id,rollout_ordinal,item_type,item_json);
 INSERT INTO thread_turns VALUES('%[1]s','t','running',NULL,'u','a');
 INSERT INTO thread_items VALUES('%[1]s','t','u',1,'userMessage','{"clientId":"m","content":[{"type":"text","text":"hello"}]}'),
 ('%[1]s','t','a',2,'agentMessage','{"phase":"final_answer","text":"answer"}'),
 ('other','t','a',2,'agentMessage','{"phase":"final_answer","text":"wrong"}');
 `, id))
	check := func(ok bool, want string) {
		t.Helper()
		seen, reply := historyClient(t).Result(context.Background(), home, id, m)
		if (seen == "hello") != ok || reply != want {
			t.Fatalf("seen=%v reply=%q", seen, reply)
		}
	}
	check(true, "")
	sqliteWrite(t, file, "UPDATE thread_turns SET status='completed',completed_at=5;")
	check(true, "answer")
	m.Digest = sha256.Sum256([]byte("changed"))
	check(false, "")
	m.Digest = sha256.Sum256([]byte("hello"))
	sqliteWrite(t, file, fmt.Sprintf(`INSERT INTO thread_items VALUES('%s','t','u2',3,'userMessage','{"clientId":"another"}');`, id))
	check(true, "")
	sqliteWrite(t, file, "INSERT INTO thread_items SELECT * FROM thread_items WHERE item_id='u';")
	check(false, "")
}
