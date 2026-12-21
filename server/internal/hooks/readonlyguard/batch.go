package readonlyguard

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// ToolMessages is a bounded snapshot of assistant messages from one Claude transcript.
type ToolMessages struct {
	byUse  map[string]string
	latest string
}

// ReadToolMessages opens the transcript for the executor that called the hook.
func ReadToolMessages(path, session, agent, use string) ToolMessages {
	if !filepath.IsAbs(path) || session == "" || use == "" {
		return ToolMessages{}
	}
	base := filepath.Base(path)
	if agent != "" {
		agent = strings.TrimPrefix(agent, "agent-")
		if agent == "" || strings.ContainsAny(agent, "/.\\:") {
			return ToolMessages{}
		}
		child := "agent-" + agent + ".jsonl"
		if base == child && filepath.Base(filepath.Dir(path)) == "subagents" {
			return toolMessagesIn(path)
		}
		if base == session+".jsonl" {
			dir := filepath.Join(strings.TrimSuffix(path, ".jsonl"), "subagents")
			if messages := toolMessagesIn(filepath.Join(dir, child)); messages.latest != "" {
				return messages
			}
			// Some hooks name an agent whose exact tool call is in the session transcript.
			// Only use the exact match in this case, keeping its other messages out of inference.
			message := toolMessagesIn(path).byUse[use]
			return ToolMessages{byUse: map[string]string{use: message}}
		}
	}
	if base == session+".jsonl" {
		return toolMessagesIn(path)
	}
	return ToolMessages{}
}

func toolMessagesIn(path string) ToolMessages {
	st, err := os.Stat(path)
	if err != nil || !st.Mode().IsRegular() {
		return ToolMessages{}
	}
	f, err := os.Open(path)
	if err != nil {
		return ToolMessages{}
	}
	defer f.Close()
	const tailBytes = 256 << 10
	start := max(0, st.Size()-tailBytes)
	data, err := io.ReadAll(io.NewSectionReader(f, start, st.Size()-start))
	if err != nil {
		return ToolMessages{}
	}
	lines := bytes.Split(data, []byte{'\n'})
	if start > 0 {
		lines = lines[1:] // the first record may start outside the window
	}
	messages := ToolMessages{byUse: make(map[string]string)}
	for _, line := range lines {
		var row struct {
			Type    string `json:"type"`
			Message struct {
				ID      string `json:"id"`
				Content []struct {
					Type string `json:"type"`
					ID   string `json:"id"`
				} `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal(line, &row) != nil || row.Type != "assistant" || row.Message.ID == "" {
			continue
		}
		messages.latest = row.Message.ID
		for _, block := range row.Message.Content {
			if block.Type == "tool_use" && block.ID != "" {
				messages.byUse[block.ID] = row.Message.ID
			}
		}
	}
	return messages
}
