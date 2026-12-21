package desktop

import (
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func copiesByID(list []proto.Session) map[string]proto.Session {
	m := map[string]proto.Session{}
	for _, s := range list {
		m[s.SessionID] = s
	}
	return m
}

func rowAliasView(s proto.Session) []string { return s.Aliases() }
func rowParentView(s proto.Session) string  { return s.ParentAgentID() }

func TestDesktopSessionsTakeTheNewestCopyWithoutOtherWord(t *testing.T) {
	const (
		a = "0b0b0b0b-0000-4000-8000-000000000001"
		b = "0b0b0b0b-0000-4000-8000-000000000002"
	)
	at := time.Now()
	entry := func(transcript string, age time.Duration, prior ...string) DesktopEntryFile {
		return DesktopEntryFile{Entry: ClaudeDesktopEntry{Transcript: transcript, Local: "local_s", Prior: prior}, Mtime: at.Add(-age)}
	}
	for _, tc := range []struct {
		name string
		read []DesktopEntryFile
		head string
	}{
		{"newest", []DesktopEntryFile{entry(a, time.Hour), entry(b, time.Minute)}, b},
		{"newest, read first", []DesktopEntryFile{entry(b, time.Minute), entry(a, time.Hour)}, b},
		{"named earlier", []DesktopEntryFile{entry(a, time.Hour, b), entry(b, time.Minute)}, a},
		{"loop", []DesktopEntryFile{entry(a, time.Hour, b), entry(b, time.Minute, a)}, b},
	} {
		s := Sessions(tc.read)
		if len(s) != 1 {
			t.Fatalf("%s: %d sessions", tc.name, len(s))
		}
		other := a
		if tc.head == a {
			other = b
		}
		if s[0].Head.Entry.Transcript != tc.head || !slices.Equal(s[0].Earlier, []string{other}) {
			t.Errorf("%s: head %s, earlier %v", tc.name, s[0].Head.Entry.Transcript, s[0].Earlier)
		}
	}
	// Entries with no id of the app's are sessions of their own.
	s := Sessions([]DesktopEntryFile{{Entry: ClaudeDesktopEntry{Transcript: a}, Path: "x"}, {Entry: ClaudeDesktopEntry{Transcript: b}, Path: "y"}})
	if len(s) != 2 {
		t.Fatalf("entries without an id: %d sessions", len(s))
	}
}

func TestFoldDesktopEarlierKeepsWhatItDoesNotOwn(t *testing.T) {
	const (
		now, gap, old = "0d0d0d0d-0000-4000-8000-000000000001", "0d0d0d0d-0000-4000-8000-000000000002", "0d0d0d0d-0000-4000-8000-000000000003"
		archivedOld   = "0d0d0d0d-0000-4000-8000-000000000004"
		missing       = "0d0d0d0d-0000-4000-8000-000000000005"
	)
	earlier := map[string][]ClaudeDesktopNow{old: {{Transcript: now}}, gap: {{Transcript: missing}}, archivedOld: {{Transcript: missing, Archived: true}}}
	before := map[string][]string{now: {old}}
	rest := func(id string) proto.Session {
		return proto.Session{SessionID: id, Agent: "claude", Status: proto.StatusOffline, SourceKind: proto.SourceClaudeDesktop}
	}
	shared := rest(now)
	shared.SetParentAgentID(missing) // a hierarchy the list's copies share
	list := []proto.Session{shared, rest(old), rest(gap), rest(archivedOld)}
	got := copiesByID(FoldEarlier(slices.Clone(list), earlier, before, nil))
	if _, ok := got[old]; ok || len(got) != 2 {
		t.Fatalf("rows = %v", got)
	}
	if _, ok := got[gap]; !ok {
		t.Error("an earlier transcript whose session's current one is not listed went: the session would not be listed at all")
	}
	if !slices.Equal(rowAliasView(got[now]), []string{old}) || rowParentView(got[now]) != missing {
		t.Errorf("aliases = %v, parent %q", rowAliasView(got[now]), rowParentView(got[now]))
	}
	if list[0].Aliases() != nil {
		t.Error("the aliases were set on the hierarchy another copy of the row shares")
	}
	// At rest with no source of its own (a transcript a terminal once took up): it goes as the scan hides it.
	plain := proto.Session{SessionID: old, Agent: "claude", Status: proto.StatusOffline}
	if got := copiesByID(FoldEarlier([]proto.Session{rest(now), plain}, earlier, before, nil)); len(got) != 1 {
		t.Error("a resting earlier transcript with no source stayed")
	}
	for name, s := range map[string]proto.Session{
		"pane":      {SessionID: old, Agent: "claude", Status: proto.StatusIdle, PaneID: "w1:p1"},
		"starting":  {SessionID: old, Agent: "claude", Status: proto.StatusOffline, Starting: true},
		"assistant": {SessionID: old, Agent: "claude", Status: proto.StatusOffline, Assistant: true},
		"runtime":   {SessionID: old, Agent: "claude", Status: proto.StatusIdle, SourceKind: proto.SourceRuntime},
		"terminal":  {SessionID: old, Agent: "claude", Status: proto.StatusIdle, SourceKind: proto.SourceClaudeTerminal},
		"blocked":   {SessionID: old, Agent: "claude", Status: proto.StatusBlocked, SourceKind: proto.SourceClaudeDesktop},
	} {
		got := copiesByID(FoldEarlier([]proto.Session{rest(now), s}, earlier, before, nil))
		if _, ok := got[old]; !ok {
			t.Errorf("%s: the row went", name)
		}
		if len(rowAliasView(got[now])) != 0 {
			t.Errorf("%s: the session's row names a listed row as an alias", name)
		}
	}
	if got := copiesByID(FoldEarlier([]proto.Session{rest(now), rest(old)}, earlier, before, map[string]bool{old: true})); len(got) != 2 {
		t.Error("a kept session went")
	}
	// A claude of the app still running an earlier transcript only archived sessions ran: running, it is not judged by
	// the archive (at rest it goes, above).
	live := proto.Session{SessionID: archivedOld, Agent: "claude", Status: proto.StatusWorking, SourceKind: proto.SourceClaudeDesktop}
	if got := copiesByID(FoldEarlier([]proto.Session{rest(now), live}, earlier, before, nil)); len(got) != 2 {
		t.Error("a running claude of an archived session's earlier transcript went")
	}
}
