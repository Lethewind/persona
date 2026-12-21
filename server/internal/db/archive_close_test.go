package db

import (
	"testing"
	"time"
)

type closeChange struct{ changed, closed time.Time }

func (c closeChange) ArchiveClose() (string, time.Time, time.Time) {
	return "first", c.changed, c.closed
}

func TestArchiveCloseMember(t *testing.T) {
	d, ctx := open(t), t.Context()
	const key = "sessions.archived"
	changed := time.Now().UTC()
	closed := changed.Add(time.Second)
	type row struct {
		Archived  bool      `json:"archived"`
		ChangedAt time.Time `json:"changed_at"`
		ClosedAt  time.Time `json:"closed_at"`
		Extra     string    `json:"extra"`
	}
	for _, enabled := range []string{"0", "1"} {
		t.Setenv("PERSONA_SETTING_MAP_WRITES", enabled)
		before := map[string]row{"first": {Archived: true, ChangedAt: changed, Extra: "kept"}, "other": {Extra: "unchanged"}}
		if err := d.PutSetting(ctx, key, before); err != nil {
			t.Fatal(err)
		}
		if err := d.PutSetting(ctx, key, closeChange{changed, closed}); err != nil {
			t.Fatal(err)
		}
		if err := d.PutSetting(ctx, key, closeChange{closed, changed}); err == nil {
			t.Fatal("stale close accepted")
		}
		var got map[string]row
		if _, err := d.Setting(ctx, key, &got); err != nil || len(got) != 2 || got["other"] != before["other"] || got["first"].Extra != "kept" || !got["first"].ClosedAt.Equal(closed) {
			t.Fatal("invalid member update", got, err)
		}
	}
}
