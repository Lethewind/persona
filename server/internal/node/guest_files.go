package node

import (
	"context"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/localpath"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	assistantguest "github.com/nwverse/persona/server/internal/node/assistant/guest"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	sessionassistant "github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
)

// knowsConversation: the node has conversation id already (a process, or its transcript): a start under it is that
// conversation, not a second one. A state alone is not: a guest's is written before its first process starts, and
// one that failed to start left nothing to resume; its start asked again starts it.
func (n *Node) knowsConversation(id string) bool {
	return n.localSessionProc(id) != nil || n.transcriptPath(id) != ""
}

func (n *Node) localSessionProc(id string) *nodeassistant.Process {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.processes.Session(id)
}

// awaitStateLoaded waits for initial hub state loading to finish before evaluating guest/assistant identity
// on mutating or tool-serving RPCs. If the initial hub state load failed and reloadState is retrying, it fails
// closed until stateReady closes rather than proceeding with empty session state.
func (n *Node) awaitStateLoaded(ctx context.Context) error {
	if n == nil || n.state == nil {
		return nil
	}
	if n.state.IsLoading() {
		if err := n.state.Loaded(ctx); err != nil {
			return err
		}
	}
	return nodekit.AwaitStateChannels(ctx, n.stateReady, n.stateMissed)
}

// sessionFlags reads the same connection generation as the process table.
func (n *Node) sessionFlags() nodeassistant.SessionFlags {
	if n == nil {
		return nodeassistant.SessionFlags{}
	}
	return nodeassistant.NewSessionFlags(n.state, &n.processes, &n.mu, subagentSep)
}

func (n *Node) guestPaths(pass *listRound) assistantguest.Paths {
	r := sessionassistant.DefaultPathResolver()
	var memo *sessionassistant.GuestDirMemo
	if pass != nil {
		fs := pass.files()
		if fs != nil {
			r = sessionassistant.PathResolver{DiskCase: func(path string) string { return localpath.DiskCaseIn(path, &fs.diskNames) }, RealPath: fs.realPath}
		}
		memo = &pass.guests
	}
	return assistantguest.NewPaths(n.home, n.dir, func() ([]string, sessionassistant.ProjectMarkers) {
		own := pass.ownPersona(n)
		return own.dirs, sessionassistant.ProjectMarkers{MeetingProjects: own.meetingProjects, GuestProjects: own.guestProjects}
	}, r, memo)
}

func (n *Node) guests(pass *listRound) assistantguest.Sessions {
	return assistantguest.NewSessions(n.guestPaths(pass), n.state, n.runtimes, n.claudeTranscript, subagentSep)
}

func (b *runtimeRegistry) GuestLocation(id string, checkOwner bool) (string, bool, bool) {
	if row, _, ok := b.rowOf(id); ok {
		return row.Cwd, true, true
	}
	if checkOwner {
		h, _, _ := b.belongs(id)
		return "", false, h != nil
	}
	return "", false, false
}

func (n *Node) deleteRoom(ctx context.Context, params json.RawMessage) (any, error) {
	if err := n.awaitStateLoaded(ctx); err != nil {
		return nil, err
	}
	room, err := n.guests(nil).CheckDeletion(params, runtimeIDRe, n.transcriptPath)
	if err != nil {
		return nil, err
	}
	n.cancelAssistantRecovery(room.SessionID())
	err = room.Remove(func(id string, remote bool) bool {
		if remote {
			if n.runtimes != nil {
				n.runtimes.revokeGuestStartsForSession(nil, id)
				h, _, _ := n.runtimes.belongs(id)
				_ = n.closeUnattestedRuntimeSession(context.Background(), h, id)
			}
			return false
		}
		p := n.takeAssistant(id)
		return p != nil && stopAndWait([]*nodeassistant.Process{p}) > 0
	})
	if err != nil {
		return nil, err
	}
	return map[string]any{"deleted": true}, nil
}

func (n *Node) isolatedSettingsFile(id, cwd, configDir, settings string, personaHooks, visitor bool) (string, error) {
	dir, name, data, err := n.guests(nil).Settings(id, cwd, configDir, settings, personaHooks, visitor, personaHooks && visitor && n.isAssistantSession(id), readLauncherSettings)
	if err != nil {
		return "", err
	}
	return writeSettings(dir, name, data)
}
