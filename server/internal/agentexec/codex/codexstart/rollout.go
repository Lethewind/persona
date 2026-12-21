package codexstart

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"os"
	"strings"
	"time"
)

// RolloutOpener opens a (possibly zstd-compressed) rollout file for reading and
// returns a close function. The node binds its own compression opener; the
// library cannot import the node package's zstd helper.
type RolloutOpener func(f *os.File) (io.Reader, func(), error)

// LineTime reads the timestamp a rollout line names in its session_meta event.
// It is the node's lineTime rule, moved verbatim: the last timestamp marker on
// the line, parsed as RFC3339 with fractional seconds.
func LineTime(line []byte) time.Time {
	key := []byte(`"timestamp":"`)
	i := bytes.LastIndex(line, key)
	if i < 0 {
		return time.Time{}
	}
	rest := line[i+len(key):]
	j := bytes.IndexByte(rest, '"')
	if j < 0 {
		return time.Time{}
	}
	t, _ := time.Parse(time.RFC3339Nano, string(rest[:j]))
	return t
}

// ThreadStart reports when a rollout's thread began (its session_meta) and the
// text of its first user message ("" when there is none yet). It scans at most
// the first 200 lines; a missing or unreadable file yields the zero time and
// empty text, matching the node's previous behaviour.
func ThreadStart(path string, open RolloutOpener) (time.Time, string) {
	f, err := os.Open(path)
	if err != nil {
		return time.Time{}, ""
	}
	defer f.Close()
	if open == nil {
		open = func(f *os.File) (io.Reader, func(), error) { return f, func() {}, nil }
	}
	reader, closeReader, err := open(f)
	if err != nil {
		return time.Time{}, ""
	}
	defer closeReader()
	sc := bufio.NewScanner(reader)
	sc.Buffer(make([]byte, 64<<10), 8<<20)
	var began time.Time
	for lines := 0; sc.Scan() && lines < 200; lines++ {
		line := sc.Bytes()
		if lines == 0 {
			began = LineTime(line)
		}
		if !strings.Contains(string(line), `"UserMessage"`) {
			continue
		}
		var l struct {
			Type    string `json:"type"`
			Payload struct {
				Type string `json:"type"`
				Item struct {
					Type    string `json:"type"`
					Content []struct {
						Text string `json:"text"`
					} `json:"content"`
				} `json:"item"`
			} `json:"payload"`
		}
		if json.Unmarshal(line, &l) != nil || l.Payload.Type != "item_completed" || l.Payload.Item.Type != "UserMessage" {
			continue
		}
		var b strings.Builder
		for _, c := range l.Payload.Item.Content {
			b.WriteString(c.Text)
		}
		return began, b.String()
	}
	return began, ""
}
