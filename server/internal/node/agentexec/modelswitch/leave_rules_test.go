package modelswitch_test

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestValidEngineEffortPerEngine(t *testing.T) {
	for _, tc := range []struct {
		to, effort string
		wantErr    bool
	}{
		{"codex", "", false},
		{"codex", "auto", false},
		{"codex", "minimal", false},
		{"codex", "ultra", false},
		{"codex", "high", false},
		{"codex", "bogus", true},
		{"claude", "minimal", true},
		{"claude", "ultra", true},
		{"claude", "high", false},
		{"agy", "minimal", true},
		{"agy", "ultra", true},
		{"agy", "high", false},
	} {
		err := modelswitch.ValidEngineEffort(tc.to, tc.effort)
		if (err != nil) != tc.wantErr {
			t.Errorf("ValidEngineEffort(%q, %q) = %v, wantErr=%v", tc.to, tc.effort, err, tc.wantErr)
		}
	}
}

func TestBusySaysWhyASwitchWaits(t *testing.T) {
	for _, tc := range []struct {
		name, got, want string
	}{
		{"codex at rest", modelswitch.CodexBusy(proto.StatusIdle, false, false, false), ""},
		{"codex waits for the user", modelswitch.CodexBusy(proto.StatusBlocked, true, false, false), "the agent is blocked"},
		{"codex works", modelswitch.CodexBusy(proto.StatusWorking, false, false, false), "the agent is working"},
		{"codex's host still says working after its turn", modelswitch.CodexBusy(proto.StatusWorking, true, false, false), ""},
		{"codex runs a turn on its app-server", modelswitch.CodexBusy(proto.StatusWorking, true, true, false), "the agent is working"},
		{"codex starts", modelswitch.CodexBusy(proto.StatusIdle, false, false, true), "the agent is starting"},
		{"agy at rest", modelswitch.AgyBusy(proto.StatusIdle, false, false), ""},
		{"agy works", modelswitch.AgyBusy(proto.StatusWorking, false, false), "the agent is working"},
		{"agy just received a message", modelswitch.AgyBusy("", true, false), "the agent is working"},
		{"agy starts", modelswitch.AgyBusy(proto.StatusIdle, false, true), "the agent is starting"},
	} {
		if tc.got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, tc.got, tc.want)
		}
	}
}

func TestParkedFolderIsTheFirstThatExists(t *testing.T) {
	dir, plan := t.TempDir(), t.TempDir()
	gone := filepath.Join(dir, "absent")
	file := filepath.Join(dir, "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ recorded, plan, want string }{
		{dir, plan, dir}, {"", plan, plan}, {gone, plan, plan}, {file, plan, plan}, {gone, gone, ""}, {"", "", ""},
	} {
		got, why := modelswitch.ParkedFolder(tc.recorded, tc.plan)
		if got != tc.want || (why == "") != (tc.want != "") {
			t.Errorf("ParkedFolder(%q, %q) = (%q, %q), want %q", tc.recorded, tc.plan, got, why, tc.want)
		}
	}
	if _, why := modelswitch.ParkedFolder(gone); why != "its folder cannot be told" {
		t.Errorf("why = %q", why)
	}
}

// A transcript read a page at a time gives the same window as one read whole, and stops at the window's start.
func TestReadHandoffItemsPagesTheWindow(t *testing.T) {
	base := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	var items []proto.Item
	for i := range 4500 {
		it := proto.Item{Seq: i + 1}
		if i%7 != 0 {
			it.TS = base.Add(time.Duration(i) * time.Second)
		}
		items = append(items, it)
	}
	for _, tc := range []struct {
		name         string
		after, until int
		pages        int
	}{
		{"the newest, up to the limit", -1, -1, 3},
		{"after the session left", 3900, -1, 1},
		{"between two stretches", 1200, 2400, 4},
	} {
		sp := modelswitch.HandoffSpan{}
		if tc.after >= 0 {
			sp.After = base.Add(time.Duration(tc.after) * time.Second)
		}
		if tc.until >= 0 {
			sp.Until = base.Add(time.Duration(tc.until) * time.Second)
		}
		pages := 0
		got := modelswitch.ReadHandoffItems(sp, func(before, limit int) ([]proto.Item, bool) {
			pages++
			end := len(items)
			if before > 0 {
				end = before - 1
			}
			start := max(0, end-limit)
			return items[start:end], start > 0
		})
		want := modelswitch.PickHandoffItems(items, sp.After, sp.Until, modelswitch.HandoffItemsPerSpan)
		if len(got) == 0 || len(got) != len(want) || got[0].Seq != want[0].Seq || got[len(got)-1].Seq != want[len(want)-1].Seq {
			t.Errorf("%s: %d items, want %d", tc.name, len(got), len(want))
		}
		if pages != tc.pages {
			t.Errorf("%s: read %d pages, want %d", tc.name, pages, tc.pages)
		}
	}
}

func TestMarkedConfigDirReadsTheMarkedLine(t *testing.T) {
	const marker = "__DIR__"
	for _, tc := range []struct {
		out, want string
		ok        bool
	}{
		{"motd\n" + marker + "/home/me/.claude\n", "/home/me/.claude", true}, {marker + "\n", "", true}, {"no answer\n", "", false},
	} {
		if got, ok := modelswitch.MarkedConfigDir(tc.out, marker); got != tc.want || ok != tc.ok {
			t.Errorf("MarkedConfigDir(%q) = (%q, %v)", tc.out, got, ok)
		}
	}
}
