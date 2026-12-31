package node

import (
	"strings"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy/panebind"
	"github.com/nwverse/persona/server/internal/node/agysubagent"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	sessionassistant "github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	agyDesktopRuntimeID = runtimeextras.AgyDesktopRuntimeID
	agyDesktopPrefix    = runtimeextras.AgyDesktopPrefix
	agyDesktopStandIn   = runtimeextras.AgyDesktopStandIn
)

func isAgyDesktopRow(s proto.Session) bool { return runtimeextras.IsAgyDesktopRow(s) }
func agyDesktopConversation(sessionID string) (string, bool) {
	return runtimeextras.AgyDesktopConversation(sessionID, sessionassistant.UUIDPattern.MatchString)
}
func isAgyDesktopSessionID(sessionID string) bool {
	return runtimeextras.IsAgyDesktopSessionID(sessionID, sessionassistant.UUIDPattern.MatchString)
}

// enrichAgyDesktopSession backfills missing cwd, space metadata, stand-in titles, and context windows for
// Antigravity Desktop runtime rows. Manual titles and non-stand-in titles are always preserved.
func (n *Node) enrichAgyDesktopSession(s *proto.Session, runtimeRows []proto.Session) {
	if s == nil {
		return
	}
	conversation, hasConv := agyDesktopConversation(s.SessionID)
	needCwd := s.Cwd == ""
	needTitle := !s.TitleManual && runtimeextras.AgyDesktopStandInTitle(*s, panebind.StandInTitle)
	needMeta := needCwd || needTitle || agysubagent.DesktopNeedsParent(*s) ||
		s.UpdatedAt.IsZero() || (s.ContextTokens > 0 && s.ContextBreakdown() == nil)

	var meta agySessionMeta
	var hasMeta bool
	if hasConv && needMeta {
		meta, hasMeta = n.agyDesktopTranscriptMeta(conversation)
	}

	if hasMeta {
		agysubagent.ApplyDesktopParent(s, conversation, meta.ParentID(), agyDesktopPrefix)
	}

	if needCwd {
		if hasMeta && meta.Cwd() != "" {
			s.Cwd = meta.Cwd()
		} else if hasMeta && meta.ParentID() != "" {
			s.Cwd = n.agyDesktopParentCwd(meta.ParentID(), runtimeRows)
		}
		if s.Cwd == "" && n.home != "" && n.sessionScope == nil {
			s.Cwd = n.home
		}
	}

	var first, sysPrompt string
	if hasMeta {
		first, sysPrompt = meta.First(), meta.SystemPrompt()
	}
	runtimeextras.ApplyAgyDesktopSpaceAndTitle(s, needTitle, first, sysPrompt, hasMeta, promptTitle)

	n.resolveAgyDesktopContext(s, meta, hasMeta)
}

func (n *Node) agyDesktopParentCwd(parentID string, runtimeRows []proto.Session) string {
	parentSID := agyDesktopPrefix + parentID
	for i := range runtimeRows {
		if strings.EqualFold(runtimeRows[i].SessionID, parentSID) && runtimeRows[i].Cwd != "" {
			return runtimeRows[i].Cwd
		}
	}
	if parentMeta, ok := n.agyDesktopTranscriptMeta(parentID); ok && parentMeta.Cwd() != "" {
		return parentMeta.Cwd()
	}
	return ""
}

func (n *Node) resolveAgyDesktopContext(s *proto.Session, meta agySessionMeta, hasMeta bool) {
	runtimeextras.ApplyAgyDesktopContext(s, hasMeta, meta.ModTime(), meta.ContextTokens(), meta.OutputTokens(),
		func() int { return n.agyContextWindowFor(s, s.Model, 0, int(s.ContextTokens)) },
		func(row *proto.Session, bd *proto.ContextBreakdown) { fillBreakdownDerived(row, bd, 0) },
		func() { setAgyContextBreakdown(s, meta.ContextStats()) })
}
