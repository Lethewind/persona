package local

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/usagequota/opencodeusage"
	"github.com/nwverse/persona/server/internal/sqlitecli"
	"github.com/nwverse/persona/server/internal/tokenuse"
)

// OpencodeDB locates the local OpenCode database.
func OpencodeDB(home string) string {
	if p := strings.TrimSpace(os.Getenv("PERSONA_OPENCODE_DB")); p != "" {
		return p
	}
	data := strings.TrimSpace(os.Getenv("XDG_DATA_HOME"))
	if data == "" {
		data = filepath.Join(home, ".local", "share")
	}
	return filepath.Join(data, "opencode", "opencode.db")
}

var sqliteResolver sqlitecli.Resolver
var sqliteLookPath = exec.LookPath

func readLocalOpencode(ctx context.Context, g *localUsageGuard, path string, start, end time.Time) ([]tokenuse.Record, error) {
	if path == "" {
		return nil, nil
	}
	real, allowed := g.resolve(path)
	if !allowed {
		return nil, nil
	}
	f, ok := g.open(real)
	if !ok {
		return nil, nil
	}
	f.Close()
	// SQLite opens companion files by name, so reject links and non-regular files here too.
	for _, suffix := range []string{"-wal", "-shm", "-journal"} {
		if info, err := os.Lstat(real + suffix); err == nil {
			if !info.Mode().IsRegular() {
				return nil, nil
			}
		} else if !os.IsNotExist(err) {
			return nil, nil
		}
	}
	records, err := opencodeAllowedRecords(ctx, real, g, start, end)
	if err != nil {
		// A missing sqlite3 or unreadable schema leaves OpenCode unmetered. Keep SQLite errors local.
		return nil, ctx.Err()
	}
	return records, nil
}

func opencodeAllowedRecords(ctx context.Context, db string, g *localUsageGuard, start, end time.Time) ([]tokenuse.Record, error) {
	sqlite, err := sqliteResolver.Resolve(sqlitecli.FallbackDirs(), time.Now(), sqliteLookPath)
	if err != nil {
		return nil, err
	}
	startMS, endMS := ceilUnixMilli(start), ceilUnixMilli(end)
	var sessions []struct {
		ID        string `json:"id"`
		Directory string `json:"directory"`
	}
	query := fmt.Sprintf(`SELECT id, coalesce(directory, '') AS directory FROM session
		WHERE id IN (SELECT session_id FROM session_message WHERE time_created >= %d AND time_created < %d
			AND type IN ('assistant', 'compaction')) ORDER BY id`, startMS, endMS)
	if err := sqlitecli.ReadJSON(ctx, sqlite, db, nil, &sessions, query); err != nil {
		return nil, err
	}
	var ids []string
	dirs := make(map[string]string)
	for _, s := range sessions {
		if opencodeusage.SessionIDValid(s.ID) && g.allowCwd(s.Directory) {
			ids = append(ids, s.ID)
			dirs[s.ID] = s.Directory
		}
	}
	var records []tokenuse.Record
	// Bound the command-line length and fetch only in-window steps plus at most one metered predecessor per session.
	for _, batch := range opencodeusage.LocalBatches(ids, startMS, endMS) {
		var rows []struct {
			tokenuse.OpencodeRow
			Directory string `json:"directory"`
		}
		if err := sqlitecli.ReadJSON(ctx, sqlite, db, nil, &rows, opencodeusage.LocalBatchSQL(batch, startMS, endMS)); err != nil {
			return nil, err
		}
		for _, id := range batch {
			if !g.allowCwd(dirs[id]) {
				delete(dirs, id)
			}
		}
		for _, r := range rows {
			if dir, ok := dirs[r.Session]; !ok || r.Directory != dir {
				continue
			}
			if rec, ok := r.Record(); ok {
				records = append(records, rec)
				if r.Created < startMS {
					// The first metered row before the window is the only predecessor we need.
					delete(dirs, r.Session)
				}
			}
		}
	}
	slices.Reverse(records)
	return records, nil
}

func ceilUnixMilli(t time.Time) int64 {
	ms := t.UnixMilli()
	if t.Nanosecond()%int(time.Millisecond) != 0 {
		ms++
	}
	return ms
}
