package node

import (
	"cmp"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	sessionassistant "github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// The handoff summary of a conversation moving between Claude Code, Codex and Antigravity (#5054, sessionexec/switchflow/move.go):
// what the other engine is given, in front of the user's message, to go on with the conversation. Built by code from
// the conversation's transcripts, bounded, the same for the same transcripts; no model is asked.

// engineHandoff is the handoff text for a switch of the conversation from engine from to engine to ("claude", "codex",
// or "agy"), covering spans, oldest first. delta: the conversation goes back to a session of to that ran it before
// (resumed), which remembers what came before it left, so spans are only what happened meanwhile.
//
// The note (modelswitch.BuildHandoff) names the transcript files of the spans with items in them, for
// the details it leaves out. A span whose transcript cannot be read is left out; an error only when none can be.
func (n *Node) engineHandoff(spans []modelswitch.HandoffSpan, from, to string, delta bool) (string, error) {
	note, err := n.handoffNoteFor(spans, modelswitch.HandoffNote{From: from, To: to, Delta: delta})
	if err != nil {
		return "", err
	}
	return modelswitch.BuildHandoff(note), nil
}

// handoffNoteFor is note (an engine switch's, or a side chat's record of the session it was opened from, fork_side.go)
// with spans' items and transcript files filled in, oldest first. A span whose transcript cannot be read is
// left out; an error only when none can be.
func (n *Node) handoffNoteFor(spans []modelswitch.HandoffSpan, note modelswitch.HandoffNote) (modelswitch.HandoffNote, error) {
	var failed error
	read := 0
	for _, sp := range spans {
		source := n.handoffStretch
		if o, ok := n.cli(sp.Agent).(stretchReader); ok {
			source = o.stretch
		}
		items, session, path, err := source(sp)
		if err != nil {
			failed = cmp.Or(failed, err)
			continue
		}
		read++
		note.Add(sp.Agent, session, path, items)
	}
	if read == 0 && failed != nil {
		return note, failed
	}
	return note, nil
}

func (s switchSessions) Handoff(legs []proto.EngineLeg, after int, id, from, to string) (string, error) {
	return s.n.engineHandoff(modelswitch.HandoffSpans(legs, after, id, from), from, to, after >= 0)
}

// FirstMessage is text behind h, as a switch types it in front of the other CLI.
func (s switchSessions) FirstMessage(h *recordwire.Handoff, text string) string {
	return modelswitch.HandoffMessage(h.Text, h.From, h.To, h.Model, h.Resumed, text)
}

// stretchReader is a CLI whose conversations are not in the transcripts the node lists.
type stretchReader interface {
	stretch(sp modelswitch.HandoffSpan) (items []proto.Item, session, path string, err error)
}

// handoffStretch are sp's items, oldest first, the session its transcript is named by and the transcript's path.
func (n *Node) handoffStretch(sp modelswitch.HandoffSpan) (items []proto.Item, session, path string, err error) {
	f, err := n.file(sp.SessionID)
	if err == nil {
		err = n.refresh(sp.SessionID, f)
	}
	if err != nil {
		return nil, "", "", err
	}
	items = modelswitch.ReadHandoffItems(sp, func(before, limit int) ([]proto.Item, bool) {
		page, more, _ := f.Page(before, limit)
		return page, more
	})
	return items, sp.SessionID, n.transcriptPath(sp.SessionID), nil
}

func (c agyCLI) stretch(sp modelswitch.HandoffSpan) (items []proto.Item, session, path string, err error) {
	conv := c.n.agyHandoffConversation(sp.SessionID)
	if conv == "" {
		conv, _ = modelswitch.AgySessionConversation(sp.SessionID)
	}
	if conv == "" {
		return nil, sp.SessionID, "", nil
	}
	items, err = c.n.agyHandoffItems(conv, sp.After, sp.Until)
	return items, modelswitch.AgyHandoffTranscriptSession(sp.SessionID, conv), c.n.agyTranscriptFilePath(conv), err
}

func (n *Node) agyHandoffConversation(id string) string {
	if h := n.runtimes.ownerOf(id); localAgyCompactionRuntime(h) {
		n.rememberAgyRoot(h.agyDataDir())
		if conv, _, ok := n.agyRuntimeConversation(h, id); ok {
			return conv
		}
	}
	stateLauncher := ""
	if n.state != nil {
		if st, ok := n.state.Get(id); ok {
			stateLauncher = st.Launcher()
		}
	}
	if conv, ok := modelswitch.AgyManagedConversation(id, "", stateLauncher, n.isManagedAgyLauncher); ok {
		return conv
	}
	if a, ok := n.agent(id); ok && a.Agent == agyAgent {
		return n.agyConversation(id, a.PaneID)
	}
	return ""
}

// agyTranscriptFilePath returns the on-disk transcript file path for an Antigravity conversation UUID, or "" when none exists.
func (n *Node) agyTranscriptFilePath(conv string) string {
	if !sessionassistant.UUIDPattern.MatchString(conv) {
		return ""
	}
	dir := n.agyRootFor(conv)
	for _, rel := range []string{agyTranscriptPath, agyFullTranscriptPath} {
		p := filepath.Join(dir, "brain", conv, rel)
		if fileExists(p) {
			return p
		}
	}
	return ""
}

// agyHandoffItems reads Antigravity conversation conv's items within (after, until], oldest first, capped at
// modelswitch.HandoffItemsPerSpan.
func (n *Node) agyHandoffItems(conv string, after, until time.Time) ([]proto.Item, error) {
	dir := n.agyRootFor(conv)
	root, err := agyBrain(dir, conv)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	defer root.Close()
	h, _, err := n.agyRead(root, filepath.Join(dir, conv), conv, nil)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	return modelswitch.PickHandoffItems(h.Items(), after, until, modelswitch.HandoffItemsPerSpan), nil
}
