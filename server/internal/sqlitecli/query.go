package sqlitecli

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// Target is what sqlite3 -readonly is given to open the App's database at db. The App keeps its databases in WAL
// mode and removes their -wal and -shm when it closes one (it quit, or the database was idle); a read-only connection
// cannot open a WAL database whose -shm is gone ("unable to open database file", seen with macOS's sqlite3 3.51), so such
// a database is opened as immutable — without locks or a -shm — and read as it was last checkpointed: with the App's
// connection closed cleanly, the file holds every change it committed. The path is returned unchanged otherwise (the
// App has it open, a non-empty -wal still holds uncheckpointed frames, or it is not in WAL mode).
func Target(db string) string {
	if _, err := os.Stat(db + "-shm"); err == nil {
		return db
	}
	if info, err := os.Stat(db + "-wal"); err == nil && info.Size() > 0 {
		return db
	}
	f, err := os.Open(db)
	if err != nil {
		return db
	}
	defer f.Close()
	var header [20]byte // bytes 18 and 19, the file format's write and read versions, are 2 in WAL mode
	if _, err := io.ReadFull(f, header[:]); err != nil || header[18] != 2 || header[19] != 2 {
		return db
	}
	if !filepath.IsAbs(db) {
		if abs, err := filepath.Abs(db); err == nil {
			db = abs
		}
	}
	p := filepath.ToSlash(db)
	if !strings.HasPrefix(p, "/") {
		p = "/" + p // C:/… on Windows: file:///C:/…
	}
	return (&url.URL{Scheme: "file", Path: p, RawQuery: "immutable=1"}).String()
}

// ReadJSON runs a bounded read-only query, optionally supplied on stdin.
func ReadJSON(ctx context.Context, sqlite, db string, input io.Reader, into any, query ...string) error {
	cctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	args := []string{"-readonly", "-bail", "-json", "-cmd", ".timeout 2000", Target(db)}
	cmd := exec.CommandContext(cctx, sqlite, append(args, query...)...)
	cmd.Stdin = input
	HideWindow(cmd)
	out, err := cmd.Output()
	if err != nil {
		return err
	}
	if len(bytes.TrimSpace(out)) == 0 {
		return nil
	}
	return json.Unmarshal(out, into)
}
