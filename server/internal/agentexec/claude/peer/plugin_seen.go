package peer

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"os"
	"strings"
)

// PluginName is the plugin's name as Claude Code writes it in a prompt's origin.
const PluginName = "persona"

// PluginNeedle is the first words of text: at most 40 runes, to the end of its
// first line. It is intentionally the plugin bridge's own needle, which does
// not apply the peer envelope tag unescaping that Needle applies.
func PluginNeedle(text string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(text), "\n")
	r := []rune(strings.TrimSpace(line))
	if len(r) > 40 {
		r = r[:40]
	}
	return string(r)
}

// PluginLineSeen reports whether l is the Persona plugin's prompt with needle,
// or a queue entry whose text has it.
func PluginLineSeen(l []byte, needle string) bool {
	if !bytes.Contains(l, []byte(`"queue-operation"`)) && !bytes.Contains(l, []byte(`"plugin"`)) {
		return false
	}
	var e struct {
		Type      string `json:"type"`
		Operation string `json:"operation"`
		Content   string `json:"content"`
		Message   struct {
			Content json.RawMessage `json:"content"`
		} `json:"message"`
		Origin *struct {
			Kind   string `json:"kind"`
			Name   string `json:"name"`
			AsUser bool   `json:"asUser"`
		} `json:"origin"`
	}
	if json.Unmarshal(l, &e) != nil {
		return false
	}
	switch {
	case e.Type == "queue-operation":
		return e.Operation == "enqueue" && strings.Contains(e.Content, needle)
	case e.Type == "user" && e.Origin != nil && e.Origin.Kind == "plugin" && e.Origin.Name == PluginName && e.Origin.AsUser:
		var said string
		_ = json.Unmarshal(e.Message.Content, &said)
		return strings.Contains(said, needle)
	}
	return false
}

// PluginSeen reports whether a line past offset is the plugin's prompt with
// needle, or the queue entry Claude Code writes when it takes it.
func PluginSeen(path string, offset int64, needle string) bool {
	if needle == "" {
		return false
	}
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return false
	}
	br := bufio.NewReaderSize(f, 64<<10)
	for {
		l, err := Line(br)
		if PluginLineSeen(l, needle) {
			return true
		}
		if err != nil {
			return false
		}
	}
}
