package inboxview

import (
	"strings"

	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/kb"
)

// ConnectorChatID extracts the archive chat ID of a messaging connector item
// from TagChat or standard dm:/group:/<source>:chat: thread shapes.
func ConnectorChatID(source, thread string, tags []connector.Tag) string {
	if source == "" {
		return ""
	}
	for _, tag := range tags {
		if tag.Key == connector.TagChat && strings.TrimSpace(tag.Value) != "" {
			return strings.TrimSpace(tag.Value)
		}
	}
	thread = strings.TrimSpace(thread)
	switch {
	case strings.HasPrefix(thread, "dm:"):
		if id := strings.TrimSpace(strings.TrimPrefix(thread, "dm:")); id != "" && !strings.Contains(id, ":") {
			return id
		}
	case strings.HasPrefix(thread, "group:"):
		rest := strings.TrimPrefix(thread, "group:")
		if id, _, ok := strings.Cut(rest, ":"); ok && strings.TrimSpace(id) != "" {
			return strings.TrimSpace(id)
		}
	case strings.HasPrefix(thread, source+":chat:"):
		if id := strings.TrimSpace(strings.TrimPrefix(thread, source+":chat:")); id != "" {
			return id
		}
	}
	return ""
}

// ConnectorKBChat resolves the knowledge base chat ID for a connector inbox item.
// Subscriptions (isSub=true) use their declared archive mapping; messaging connectors
// resolve via TagChat or standard dm:/group:/<source>:chat: thread shapes.
func ConnectorKBChat(source, thread string, tags []connector.Tag, subChat string, isSub bool) string {
	if isSub {
		if subChat != "" {
			return kb.ChatID(source, subChat)
		}
		return ""
	}
	if chat := ConnectorChatID(source, thread, tags); chat != "" {
		return kb.ChatID(source, chat)
	}
	return ""
}
