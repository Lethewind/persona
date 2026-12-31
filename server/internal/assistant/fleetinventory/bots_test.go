package fleetinventory_test

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/archiveread"
	"github.com/nwverse/persona/server/internal/assistant/fleetinventory"
	"github.com/nwverse/persona/server/internal/assistant/sidebar"
	"github.com/nwverse/persona/server/internal/assistant/todo/journey"
	"github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/assistant/todo/timeline/history"
	"github.com/nwverse/persona/server/internal/assistant/todo/timeline/timelinewire"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/proto"
)

// computers is each computer's sessions, by its id.
type computers map[string][]proto.Session

func (c computers) List() []devices.Summary {
	out := make([]devices.Summary, 0, len(c)+1)
	for id := range c {
		out = append(out, devices.Summary{ID: id})
	}
	return append(out, devices.Summary{ID: "gone"}) // listed, but its sessions are no longer there
}

func (c computers) SessionsWhere(id string, keep func(*proto.Session) bool) ([]proto.Session, bool) {
	list, ok := c[id]
	var kept []proto.Session
	for i := range list {
		if keep(&list[i]) {
			kept = append(kept, list[i])
		}
	}
	if len(kept) > 0 {
		panic("ListsBot copied a row out")
	}
	return kept, ok
}

func TestListsBot(t *testing.T) {
	plain := proto.Session{SessionID: "fix-login", Status: proto.StatusWorking}
	home, run, away := proto.Session{SessionID: "home"}, proto.Session{SessionID: "look-around"}, proto.Session{SessionID: "earlier", Status: proto.StatusUnknown}
	home.SetBot(&proto.BotRef{ID: "bot-1", Name: "Garden", Home: true})
	run.SetBot(&proto.BotRef{ID: "bot-1", Name: "Garden"})
	away.SetBot(&proto.BotRef{ID: "bot-1", Name: "Garden", Home: true})
	for name, tc := range map[string]struct {
		computers fleetinventory.Computers
		want      bool
	}{
		"no computers connected yet": {nil, false},
		"no computers":               {computers{}, false},
		"only agents":                {computers{"laptop": {plain}, "studio": {plain}}, false},
		"a bot's own chat":           {computers{"laptop": {plain}, "studio": {plain, home}}, true},
		"another chat of a bot":      {computers{"studio": {run}}, true},
		"its computer is away":       {computers{"studio": {away}}, true},
	} {
		if got := fleetinventory.ListsBot(tc.computers); got != tc.want {
			t.Errorf("%s: %t, want %t", name, got, tc.want)
		}
	}
}

// A card sent to the apps says whose chat asks, as the session's row does now: a card of an older Persona Link, which
// names no bot, and one from before the bot was renamed. A row that does not know the bot's id yet takes nothing from a
// card that does, and the card of any other session names no bot.
func TestNameCardBot(t *testing.T) {
	rows := map[string]proto.Session{"side": {SessionID: "side"}, "early": {SessionID: "early"}, "plain": {SessionID: "plain"}}
	for id, bot := range map[string]proto.BotRef{"side": {ID: "bot-1", Name: "Helper"}, "early": {Name: "Helper"}} {
		row := rows[id]
		row.SetBot(&bot)
		rows[id] = row
	}
	for name, tc := range map[string]struct {
		session   string
		said, get *proto.BotRef
	}{
		"an older Link's card":     {"side", nil, &proto.BotRef{ID: "bot-1", Name: "Helper"}},
		"renamed since":            {"side", &proto.BotRef{ID: "bot-1", Name: "Old"}, &proto.BotRef{ID: "bot-1", Name: "Helper"}},
		"the row has no id yet":    {"early", &proto.BotRef{ID: "bot-1", Name: "Helper"}, &proto.BotRef{ID: "bot-1", Name: "Helper"}},
		"nor has the card":         {"early", nil, &proto.BotRef{Name: "Helper"}},
		"a session that is no bot": {"plain", nil, nil},
		"one that is not listed":   {"gone", &proto.BotRef{ID: "bot-1", Name: "Helper"}, &proto.BotRef{ID: "bot-1", Name: "Helper"}},
	} {
		if got, _ := fleetinventory.NameCardBot(proto.Interaction{MachineID: "mac", SessionID: tc.session, Bot: tc.said}, rows[tc.session], allow("")); !got.Bot.Equal(tc.get) {
			t.Errorf("%s: %+v, want %+v", name, got.Bot, tc.get)
		}
	}
}

// allow is a title policy that gives a card without a title this one, "" none, and leaves any other as it is.
func allow(title string) func(proto.Interaction) proto.Interaction {
	return func(ix proto.Interaction) proto.Interaction {
		if ix.SessionTitle != "" {
			return ix
		}
		return ix.WithOwnTitle(title)
	}
}

// A card of a bot's chat is called what the title policy gives for the chat now (#50569), never what the row says by itself,
// nor what the card was raised with: that may be the chat's title too. Where the policy gives none a generic title stays.
func TestNameCardBotTakesTheTitleFromThePolicy(t *testing.T) {
	row := proto.Session{Title: "The row's own"}
	row.SetBot(&proto.BotRef{ID: "bot-1", Name: "Helper"})
	raised := proto.Interaction{SessionID: "chat", Bot: &proto.BotRef{ID: "bot-1", Name: "Helper", Home: true}}
	lends := func(ix proto.Interaction) proto.Interaction {
		if ix.SessionTitle != "" {
			return ix
		}
		return ix.WithTodoTitle("Ship 2.5", "todo_2")
	}
	for name, tc := range map[string]struct {
		card   proto.Interaction
		policy func(proto.Interaction) proto.Interaction
		want   string
	}{
		"given":                     {raised.WithOwnTitle("Helper"), allow("Release notes"), "Release notes"},
		"given, a to-do's before":   {raised.WithTodoTitle("Ship 2.4", "todo_1"), allow("Release notes"), "Release notes"},
		"none given, a title":       {raised.WithOwnTitle("Release notes"), allow(""), ""},
		"none given, a to-do's":     {raised.WithTodoTitle("Ship 2.4", "todo_1"), allow(""), ""},
		"none given, a generic one": {raised.WithOwnTitle("Persona"), allow(""), "Persona"},
		"none given, no title":      {raised, allow(""), ""},
		"a to-do's lent":            {raised.WithOwnTitle("Helper"), lends, "Ship 2.5"},
	} {
		for listed, row := range map[string]proto.Session{"listed": row, "not listed": {}} {
			got, called := fleetinventory.NameCardBot(tc.card, row, tc.policy)
			if got.SessionTitle != tc.want || (got.Titles.SessionTodo == "todo_2") != (tc.want == "Ship 2.5") || got.Titles.SessionTodo == "todo_1" {
				t.Errorf("%s, %s: %q (%+v), want %q", name, listed, got.SessionTitle, got.Titles, tc.want)
			}
			if known := listed == "listed"; got.Bot.Home == known || (called != (fleetinventory.ChatName{})) != known {
				t.Errorf("%s, %s: %+v, called %+v", name, listed, got.Bot, called)
			}
			if _, again := fleetinventory.NameCardBot(tc.card, row, tc.policy); again != called {
				t.Errorf("%s, %s: called %+v, then %+v", name, listed, called, again)
			}
		}
	}
	plain := proto.Interaction{SessionID: "chat", SessionTitle: "Fix login"}
	if got, called := fleetinventory.NameCardBot(plain, proto.Session{Title: "The row's own"}, allow("Release notes")); called != (fleetinventory.ChatName{}) || got.SessionTitle != "Fix login" {
		t.Errorf("no bot's chat: %q, called %+v", got.SessionTitle, called)
	}
}

// Of the card of a bot in a blocked folder only that it waits is told, and that Orca alone takes the answer; cardbook hears so too. The
// cards of another bot and of the same chat on another computer are whole, and so is this one once the rule is lifted.
func TestPlaceCardOfABlockedBot(t *testing.T) {
	row := proto.Session{SessionID: "home", Cwd: "/bots/helper"}
	row.SetBot(&proto.BotRef{ID: "bot-1", Name: "Helper", Home: true})
	bot := proto.BotRef{ID: "bot-1", Name: "Helper"}
	rule := "/bots/helper"
	blocks := func(machine, session, folder string) (known proto.BotRef, blocked bool) {
		if session == "known" || session == "listed before" {
			known = bot
		}
		return known, machine == "studio" && rule != "" && (known.ID != "" || folder == rule)
	}
	place := func(ix proto.Interaction, listed bool) (proto.Interaction, fleetinventory.ChatName) {
		return fleetinventory.PlaceCard(ix, func(_, session string) (proto.Session, bool) { return row, listed && session == "home" },
			func(ix proto.Interaction) proto.Interaction { return ix }, func(string, string) (string, string, string, string) { return "studio", "home", "side", "" },
			blocks, func() string { return "Answer it in Orca." })
	}
	for _, tc := range []struct {
		what   string
		card   proto.Interaction
		listed bool
		want   bool
	}{
		{"by the folder of its row", proto.Interaction{MachineID: "studio", SessionID: "home"}, true, true},
		{"by its own folder, its row gone", proto.Interaction{MachineID: "studio", SessionID: "home", Bot: &bot, Cwd: "/bots/helper"}, false, true},
		{"by its session", proto.Interaction{MachineID: "studio", SessionID: "known", Bot: &bot}, false, true},
		{"an older computer's, that names no bot and lists the chat no more", proto.Interaction{MachineID: "studio", SessionID: "listed before", Cwd: "/work"}, false, true},
		{"the same chat on another computer", proto.Interaction{MachineID: "laptop", SessionID: "home"}, true, false},
		{"a bot that lives elsewhere", proto.Interaction{MachineID: "studio", SessionID: "other", Bot: &bot, Cwd: "/work"}, false, false},
		{"a chat of nobody's there", proto.Interaction{MachineID: "studio", SessionID: "plain", Cwd: "/bots/helper"}, false, false},
	} {
		tc.card.ID, tc.card.Kind, tc.card.Summary = "ask", proto.IxQuestion, "SECRET"
		got, name := place(tc.card, tc.listed)
		if is := got.TerminalOnly && got.AnswerIn == proto.AnswerAppOrca && fleetinventory.InOrcaOnly(got) && got.Bot.ID == bot.ID; is != tc.want ||
			name.Blocked() != tc.want || got.TerminalOnly != tc.want || (got.Summary == "") != tc.want || got.ID != "ask" || got.FoldedUnder != "home" {
			t.Errorf("%s: %+v (%+v), want %t", tc.what, got, got.Bot, tc.want)
		}
		if again, name := place(got, false); tc.want && (!fleetinventory.InOrcaOnly(again) || !name.Blocked() || !reflect.DeepEqual(again, got)) {
			t.Errorf("%s: placed again: %+v, was %+v", tc.what, again, got)
		}
		raw := func(ix proto.Interaction) (proto.Interaction, fleetinventory.ChatName) { return place(ix, tc.listed) }
		if held := tc.card; held.Bot != nil || tc.card.SessionID == "listed before" {
			if out := fleetinventory.Outgoing(held, raw, blocks); fleetinventory.InOrcaOnly(out) != tc.want || !tc.want && !reflect.DeepEqual(out, held) {
				t.Errorf("%s: outgoing %+v", tc.what, out)
			}
		}
	}
	if bot.Blocked || row.Bot().Blocked {
		t.Error("the card or the row it was made from changed")
	}
	rule = ""
	whole := proto.Interaction{MachineID: "studio", SessionID: "home", Bot: &bot, Kind: proto.IxQuestion, Summary: "SECRET", Cwd: "/bots/helper"}
	if got, name := place(whole, true); got.TerminalOnly || got.AnswerIn != "" || got.Bot.Blocked || name.Blocked() || got.Summary != "SECRET" || got.Cwd != whole.Cwd {
		t.Errorf("the rule is lifted: %+v", got)
	}
}

// Nothing a card can say of its question is told of a blocked bot's: each field has a word of its own here, whoever adds the next one.
// What is told is what the words waits, since when, whose and where need.
func TestABlockedBotsCardSaysNothing(t *testing.T) {
	var card proto.Interaction
	fillWords(reflect.ValueOf(&card).Elem(), 0)
	bot := proto.BotRef{ID: "bot-1", Name: "Helper"}
	for _, kind := range []string{proto.IxQuestion, proto.IxPlan, proto.IxPermission, proto.IxScreen, proto.IxElicitation, "one of tomorrow"} {
		card.Bot, card.Kind, card.CreatedAt, card.ExpiresAt = &bot, kind, time.Unix(1_700_000_000, 0).UTC(), time.Unix(1_700_000_900, 0).UTC()
		got, _ := fleetinventory.PlaceCard(card, func(_, _ string) (proto.Session, bool) { return proto.Session{}, false }, func(ix proto.Interaction) proto.Interaction { return ix },
			func(string, string) (string, string, string, string) { return "", "", "", "" },
			func(string, string, string) (proto.BotRef, bool) { return bot, true }, func() string { return "Answer it in Orca." })
		raw, err := json.Marshal(got)
		if err != nil {
			t.Fatal(err)
		}
		var told map[string]any
		if json.Unmarshal(raw, &told) != nil {
			t.Fatal(string(raw))
		}
		names := map[string]bool{"id": true, "mirror_of": true, "manager": true, "machine_id": true, "session_id": true, "todo_id": true, "agent": true, "agent_label": true}
		for field, v := range told {
			if text, _ := json.Marshal(v); strings.Contains(string(text), "WORD") && !names[field] {
				t.Errorf("a %s says %s: %s", kind, field, text)
			}
		}
		if !strings.Contains(string(raw), "Answer it in Orca.") || got.ID != card.ID || got.SessionID != card.SessionID || !got.CreatedAt.Equal(card.CreatedAt) || !got.ExpiresAt.Equal(card.ExpiresAt) ||
			got.Kind != kind || got.Titles != (proto.CardTitles{}) {
			t.Errorf("a %s: %s", kind, raw)
		}
	}
}

// fillWords puts a word in every string of v, and one element in every list.
func fillWords(v reflect.Value, depth int) {
	if depth > 6 || !v.CanSet() {
		return
	}
	switch v.Kind() {
	case reflect.String:
		v.SetString("WORD")
	case reflect.Bool:
		v.SetBool(true)
	case reflect.Pointer:
		v.Set(reflect.New(v.Type().Elem()))
		fillWords(v.Elem(), depth+1)
	case reflect.Slice:
		if v.Type() == reflect.TypeFor[json.RawMessage]() || v.Type().Elem().Kind() == reflect.Uint8 {
			v.SetBytes([]byte(`{"text":"WORD"}`))
			return
		}
		v.Set(reflect.MakeSlice(v.Type(), 1, 1))
		fillWords(v.Index(0), depth+1)
	case reflect.Struct:
		if v.Type() == reflect.TypeFor[time.Time]() {
			return
		}
		for i := range v.NumField() {
			fillWords(v.Field(i), depth+1)
		}
	}
}

// ruledFolders are devices whose rules block folder on the computer studio, and which had known listed as a bot's chat there.
type ruledFolders struct {
	folder string
	known  []string
	// nobodys are the sessions of the archive that studio has said to be nobody's.
	nobodys []string
}

func (d ruledFolders) UnknownOwners(machine string) func(session, folder string) bool {
	if !d.BlocksAgentFolder(machine, "") {
		return nil
	}
	return func(session, folder string) bool {
		return d.BlocksAgentFolder(machine, folder) && !slices.Contains(d.known, session) && !slices.Contains(d.nobodys, session)
	}
}

func (d ruledFolders) BlocksAgentFolder(machine, folder string) bool {
	return machine == "studio" && d.folder != "" && (folder == "" || folder == d.folder)
}

func (d ruledFolders) BlockedBotChat(machine, session, folder string) (proto.BotRef, bool) {
	return proto.BotRef{}, d.BlocksAgentFolder(machine, cmp.Or(folder, "/nowhere")) || d.BlocksAgentFolder(machine, "") && slices.Contains(d.known, session)
}

func (d ruledFolders) BlockedBotChats(machine string) []string {
	if !d.BlocksAgentFolder(machine, "") {
		return nil
	}
	return d.known
}

func botRow(session, folder, bot string) proto.Session {
	row := proto.Session{MachineID: "studio", SessionID: session, Cwd: folder, Title: "SECRET"}
	if bot != "" {
		row.SetBot(&proto.BotRef{ID: proto.BotID(bot), Name: "Helper"})
	}
	return row
}

// archivedRow is what the archive has of session, which ran in Orca.
func archivedRow(session, folder string) proto.Session {
	row := botRow(session, folder, "")
	row.SourceKind, row.SourceInstanceID, row.Archived = proto.SourceRuntime, proto.EngineOrca, true
	return row
}

func listed(rows []proto.Session) (ids string) {
	for _, row := range rows {
		ids += row.SessionID + " "
	}
	return ids
}

// Nobody is given the row of a chat of a blocked bot: neither one its computer listed last, nor one made of what is kept here, whether
// that says whose chat it is or only the devices know. Sessions of nobody's there, other bots' and the same ids elsewhere are.
func TestWithoutBlockedBots(t *testing.T) {
	list := []proto.Session{botRow("plain", "/bots/helper", ""), botRow("home", "/bots/helper", "bot-1"), botRow("second", "/bots/second", "bot-2"), botRow("kept", "", "")}
	const all = "plain home second kept "
	for _, tc := range []struct {
		what, machine string
		devices       any
		want          string
	}{
		{"its folder blocked", "studio", ruledFolders{folder: "/bots/helper", known: []string{"home", "kept", "of no row"}}, "plain second "},
		{"as far as the rows say it", "studio", ruledFolders{folder: "/bots/helper"}, "plain second kept "},
		{"only one chat of the second bot's", "studio", ruledFolders{folder: "/work", known: []string{"kept"}}, "plain home second "},
		{"no rule", "studio", ruledFolders{known: []string{"kept"}}, all},
		{"on another computer", "laptop", ruledFolders{folder: "/bots/helper", known: []string{"home", "kept"}}, all},
		{"devices that do not know", "studio", nil, all},
	} {
		if got := listed(fleetinventory.WithoutBlockedBots(tc.machine, list, tc.devices)); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.what, got, tc.want)
		}
		if listed(list) != all {
			t.Fatalf("%s: the list itself changed", tc.what)
		}
	}
}

// The rows that the archive alone has are made when they are told. The bots' among them, and those from Orca that nobody knows the owner of,
// are looked at before, and only while a folder is blocked on their computer.
func TestArchivedBots(t *testing.T) {
	part := archiveread.Part{Records: map[string]archiveread.Record{}}
	other := archivedRow("other tool's", "/bots/helper")
	other.SourceInstanceID = "another"
	for _, row := range []proto.Session{botRow("old chat", "/bots/helper", "bot-1"), botRow("no source", "/bots/helper", ""), archivedRow("unknown", "/bots/helper"),
		archivedRow("proven", "/bots/helper"), archivedRow("elsewhere", "/work/site"), other} {
		key := archiveread.RuntimeListID("studio", row.SessionID)
		part.Keys, part.Records[key] = append(part.Keys, key), archiveread.Record{Session: archiveread.KeepSession(archiveread.Snapshot(row)), Archived: true}
	}
	blocked := ruledFolders{folder: "/bots/helper", nobodys: []string{"proven"}}
	rows := fleetinventory.ArchivedBots(blocked, "studio", part)
	if listed(rows) != "old chat unknown " || !rows[0].Archived || rows[0].Bot().ID != "bot-1" {
		t.Errorf("blocked there: %+v", rows)
	}
	if keys := fleetinventory.BlockedBots(blocked, "studio", rows); len(keys) != 2 || !keys[[2]string{"studio", "unknown"}] {
		t.Errorf("given to nobody: %v", keys)
	}
	for what, got := range map[string][]proto.Session{"no rule": fleetinventory.ArchivedBots(ruledFolders{}, "studio", part), "elsewhere": fleetinventory.ArchivedBots(blocked, "laptop", part),
		"nobody knows": fleetinventory.ArchivedBots(nil, "studio", part), "nothing archived": fleetinventory.ArchivedBots(blocked, "studio", archiveread.Part{})} {
		if len(got) != 0 {
			t.Errorf("%s: %+v", what, got)
		}
	}
}

// A row of the archive's from Orca in a blocked folder is given to nobody as long as nobody has said whose chat it is, put back or not. What
// must not lose the session is given it without its words. Everything else is given as it is.
func TestRowsOfUnknownOwners(t *testing.T) {
	back, listedNow, tools, own := archivedRow("row", "/bots/helper"), archivedRow("row", "/bots/helper"), archivedRow("row", "/bots/helper"), archivedRow("row", "/bots/helper")
	at := time.Unix(1_700_000_000, 0)
	back.Archived, back.ArchiveChangedAt = false, &at
	listedNow.Archived, tools.SourceKind, own.Assistant = false, "codex_app_server", true
	rule := ruledFolders{folder: "/bots/helper"}
	for _, tc := range []struct {
		what     string
		row      proto.Session
		machine  string
		devices  any
		withheld bool
	}{
		{"archived", archivedRow("row", "/bots/helper"), "studio", rule, true},
		{"put back", back, "studio", rule, true},
		{"seen to be nobody's", archivedRow("row", "/bots/helper"), "studio", ruledFolders{folder: "/bots/helper", nobodys: []string{"row"}}, false},
		{"known as a bot's that is blocked", archivedRow("row", "/work/site"), "studio", ruledFolders{folder: "/bots/helper", known: []string{"row"}}, true},
		{"a bot's, by itself", botRow("row", "/bots/helper", "bot-1"), "studio", rule, true},
		{"in another folder", archivedRow("row", "/work/site"), "studio", rule, false},
		{"never archived", listedNow, "studio", rule, false},
		{"another tool's", tools, "studio", rule, false},
		{"the assistant's own", own, "studio", rule, false},
		{"on another computer", archivedRow("row", "/bots/helper"), "laptop", rule, false},
		{"no rule", archivedRow("row", "/bots/helper"), "studio", ruledFolders{}, false},
		{"devices that do not know", archivedRow("row", "/bots/helper"), "studio", nil, false},
	} {
		if got := fleetinventory.Withheld(tc.devices, tc.machine, &tc.row); got != tc.withheld {
			t.Errorf("%s: withheld %t", tc.what, got)
		}
		if got := len(fleetinventory.WithoutBlockedBots(tc.machine, []proto.Session{tc.row}, tc.devices)) == 0; got != tc.withheld {
			t.Errorf("%s: out of a list %t", tc.what, got)
		}
		tc.row.LastText, tc.row.State = "SECRET", proto.StateIdle
		got, ok, err := fleetinventory.Unworded(tc.devices, tc.machine)(tc.row, true, nil)
		if raw := fmt.Sprintf("%+v", got); !ok || err != nil || got.SessionID != "row" || got.State != proto.StateIdle || strings.Contains(raw, "SECRET") == tc.withheld || got.Cwd != tc.row.Cwd {
			t.Errorf("%s: without its words: %s, %t, %v", tc.what, raw, ok, err)
		}
	}
	row := archivedRow("row", "/bots/helper")
	if got, ok, err := fleetinventory.Unworded(rule, "studio")(row, false, context.Canceled); ok || err != context.Canceled || got.Title != "SECRET" {
		t.Errorf("a row that was not read: %+v, %t, %v", got, ok, err)
	}
}

// Task and direction titles can outlive a chat's row. Exercise both a cached
// row with an archive mark and a full legacy record loaded on the first read.
func TestWithheldRunProjections(t *testing.T) {
	ctx, now := t.Context(), time.Unix(1700000000, 0).UTC()
	row := archivedRow("run", "/bots/helper")
	row.Activity, row.Asks, row.AttentionReason, row.LastText = "SECRET activity", "SECRET ask", "SECRET reason", "SECRET words"
	row.Work = &proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitExternal, Wait: "SECRET wait", Then: "SECRET next", Line: "SECRET line",
		Closeout: &proto.Closeout{Status: proto.CloseoutBlocked, Waiting: "SECRET waiting", Missing: "SECRET missing"}}
	row.Subagents = []proto.Subagent{{ID: "child", Description: "SECRET child"}}
	row.UpdatedAt, row.ArchiveChangedAt = now, &now
	links := []timelinewire.Agent{{MachineID: "studio", SessionID: "run", Title: "SECRET link", LinkedAt: now}}
	direction := []sidebar.DirectionSession{{MachineID: "studio", SessionID: "run", Title: "SECRET direction"}}
	block := ruledFolders{folder: row.Cwd}
	for _, state := range []string{proto.StateWorking, proto.StateNeedsYou, proto.StateIdle} {
		row.State = state
		for _, listed := range []bool{false, true} {
			row.Archived = !listed
			records := map[string]archiveread.Record{archiveread.RuntimeListID("studio", "run"): {Session: archiveread.KeepSession(row), Archived: row.Archived, ChangedAt: now}}
			var archive archiveread.Publication
			load := func(_ context.Context, machine, id string) (proto.Session, bool, error) {
				archive.Store(&records)
				r, ok := archiveread.RowOf(machine, id, records)
				return r, ok, nil
			}
			want := map[string]bool{"run": true}
			var original []byte
			for i, rules := range []ruledFolders{block, {folder: row.Cwd, nobodys: []string{"run"}}, {}} {
				v := fleetinventory.NewTaskVisibility(rules, &archive, load)
				runs := fleetinventory.VisibleTitles(ctx, v, links, func(a *timelinewire.Agent) (string, string, *string) { return a.MachineID, a.SessionID, &a.Title })
				group := fleetinventory.VisibleTitles(ctx, v, direction, func(a *sidebar.DirectionSession) (string, string, *string) { return a.MachineID, a.SessionID, &a.Title })
				var rows []proto.Session
				if listed {
					rows = []proto.Session{row}
				}
				rows, err := v.Complete(ctx, "studio", want, rows, nil, t.Logf)
				if err != nil || len(rows) != 1 || len(group) != 1 || len(runs) != 1 || rows[0].Cwd != row.Cwd || rows[0].State != state || rows[0].Archived != row.Archived {
					t.Fatalf("run identity or access changed: %+v %v", rows, err)
				}
				task := timelinewire.Todo{ID: "task", CreatedAt: now, Agents: runs}
				timeline := history.Derive(timelinewire.Input{Todo: task, Sessions: rows, Loc: time.UTC})
				in, err := journey.DecodeInput(task)
				if err != nil {
					t.Fatal(err)
				}
				in.Now = now
				facts := []projection.Facts{{ID: task.ID, CreatedAt: now, Loc: time.UTC, Agents: []projection.Agent{{MachineID: "studio", SessionID: "run", Title: runs[0].Title, LinkedAt: &now}}, Sessions: rows}}
				views := projection.Views(facts, now)
				placement, _ := json.Marshal([]any{views[0].Phase, views[0].Section, views[0].Reason, projection.Counts(facts, views)})
				if i == 0 {
					original = placement
				} else if !bytes.Equal(original, placement) {
					t.Errorf("placement changed: %s vs %s", original, placement)
				}
				if i != 0 && (!reflect.DeepEqual(runs, links) || !reflect.DeepEqual(group, direction) || !reflect.DeepEqual(rows[0].Work, row.Work)) {
					t.Error("ordinary chat was not fully restored")
				}
				for name, part := range map[string]any{"rows": rows, "links": runs, "direction": group, "timeline": timeline, "journey": journey.Build(in), "views": views} {
					data, err := json.Marshal(part)
					// Only a working run has a live timeline entry. An archived
					// run does not contribute a working line to the task summary.
					showsWords := name != "timeline" && name != "views" || state == proto.StateWorking && (listed || name == "timeline")
					if err != nil || i == 0 && bytes.Contains(data, []byte("SECRET")) || i != 0 && showsWords && !bytes.Contains(data, []byte("SECRET")) {
						t.Errorf("%s listed=%t blocked=%t %s: %s %v", state, listed, i == 0, name, data, err)
					}
				}
				if links[0].Title != "SECRET link" || direction[0].Title != "SECRET direction" || row.Work.Wait != "SECRET wait" || row.Work.Closeout.Waiting != "SECRET waiting" || row.Subagents[0].Description != "SECRET child" {
					t.Fatal("source history changed")
				}
			}
		}
	}
}
