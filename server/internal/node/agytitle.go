package node

import (
	"context"
	"path/filepath"

	"github.com/nwverse/persona/server/internal/agentexec/agy/panebind"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
)

// An agy pane's row is herdr's agent (sessions.go), titled with the terminal's title. agy sets none, so the row kept the
// shell's ("user@host: /path") or nothing, and the apps showed herdr's tab name ("agent-2") even once the node read the
// pane's conversation (#13639). Once the node knows that conversation (agyConversation, agypane.go), the row is titled
// after it, as the companion titles the conversation's own row (integrations/antigravity, listSessions):
//   - the companion's title for it, unless that is its stand-in for a conversation agy has not titled (agyStandInTitle);
//   - else agy's own title: the summary the CLI keeps for each conversation in cache/conversation_metadata.json. agy
//     does not record whether a person or its model chose it, so its provenance stays unknown and Persona's automatic
//     naming leaves it as it is;
//   - else the first message the user typed into it, clipped like any untitled row's (promptTitle), with title_source
//     "prompt", which Persona's automatic naming may replace.
// With none of them yet, and while the conversation is not known, the terminal's title stands.

// agyStandIn is the title the companion gives a conversation agy has not titled and that has no folder.
const agyStandIn = "Antigravity"

// agyMetadataFile is where agy's CLI keeps a summary of each of its conversations, under its data directory.
var agyMetadataFile = filepath.Join("cache", "conversation_metadata.json")

// agyMetadataMax bounds the metadata file read for titles: a conversation's summary is under 2 KiB.
const agyMetadataMax = 16 << 20

type agyTitleBook = panebind.AgyTitleBook

// agyPaneTitle titles s, the row of an agy pane, after conversation, the pane's conversation ("" while not known).
// Persona's own sourced agent-start-*.sh shell title is always cleared, and a Persona-started pane falls back to its
// start's first prompt while agy has not provided a companion, metadata or transcript title yet.
func (n *Node) agyPaneTitle(s *proto.Session, conversation string) {
	n.agyPaneTitleIn(s, conversation, nil)
}

func (n *Node) agyPaneTitleIn(s *proto.Session, conversation string, pass *codexListPass) bool {
	if isStartScriptTitle(s.Title) {
		s.Title = ""
	}
	if conversation != "" {
		if r, _, ok := n.runtimes.rowOf(agyAgent + "-" + conversation); ok && r.Title != "" && (r.TitleManual || !agyStandInTitle(r)) {
			s.Title, s.TitleManual, s.TitleSource = r.Title, r.TitleManual, r.TitleSource
			return true
		}
		if title := n.agyNativeTitleIn(conversation, pass); title != "" {
			s.Title, s.TitleManual, s.TitleSource = title, false, proto.TitleSourceUnknown
			return true
		}
		if u, ok := n.agyTranscriptMetaForList(conversation, pass); ok {
			if title := promptTitle(u.First()); title != "" {
				s.Title, s.TitleManual, s.TitleSource = title, false, proto.TitleSourcePrompt
				return true
			}
		}
	}
	if n.state != nil {
		if st, ok := n.state.get(s.SessionID); ok && st.StartTitle != "" &&
			(s.Title == "" || s.Title == agyAgent || (s.Cwd != "" && s.Title == filepath.Base(s.Cwd))) {
			s.Title, s.TitleManual, s.TitleSource = st.StartTitle, false, proto.TitleSourcePrompt
			return true
		}
	}
	return false
}

// syncAgyHerdrTitle propagates a resolved non-stand-in Antigravity conversation or manual title to Herdr via
// agent.rename so Herdr displays readable names for agy panes (which emit no OSC terminal title).
func (n *Node) syncAgyHerdrTitle(id, pane, conversation string, s proto.Session) {
	ref := host.ParsePane(pane)
	if pane == "" || ref.Kind != host.Herdr {
		return
	}
	title := panebind.AgyHerdrSyncTitle(s, agyStandIn, agyAgent, isStartScriptTitle)
	if title == "" {
		return
	}
	h, _, err := n.paneHost(pane)
	launch, ok := h.(host.Launcher)
	if err != nil || !ok {
		return
	}
	n.agyHerdrTitles.SyncAsync(pane, id, conversation, title, func(curID, curConv string) bool {
		a, ok := n.agent(curID)
		return ok && a.Agent == agyAgent && a.PaneID == pane && (curConv == "" || n.agyConversation(curID, pane) == curConv)
	}, func(ctx context.Context, name string) error {
		return launch.NameAgent(ctx, ref, name)
	})
}

// agyStandInTitle: the companion lists r under the name it gives a conversation agy has not titled (its folder's name,
// else agyStandIn), not a title of the conversation's.
func agyStandInTitle(r proto.Session) bool {
	return r.Title == agyStandIn || r.Cwd != "" && r.Title == filepath.Base(r.Cwd)
}

// agyNativeTitle is agy's own title for conversation, "" while it has none or its metadata cannot be read. agy rewrites
// the file as its conversations go on and the list is built every second, so it is parsed again only when it changed.
func (n *Node) agyNativeTitle(conversation string) string {
	return n.agyNativeTitleIn(conversation, nil)
}

func (n *Node) agyNativeTitleIn(conversation string, pass *codexListPass) string {
	var passBooks *map[string]*agyTitleBook
	if pass != nil {
		passBooks = &pass.agyTitleBooks
	}
	return panebind.AgyResolveNativeTitle(
		filepath.Join(n.agyRootKnownFor(conversation), agyMetadataFile), conversation, agyMetadataMax, passBooks,
		func(path string) *agyTitleBook { n.mu.Lock(); defer n.mu.Unlock(); return n.agyTitles[path] },
		func(path string, book *agyTitleBook) {
			n.mu.Lock()
			if n.agyTitles == nil {
				n.agyTitles = map[string]*agyTitleBook{}
			}
			n.agyTitles[path] = book
			n.mu.Unlock()
		}, sameAgyFile,
	)
}
