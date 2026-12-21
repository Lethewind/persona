package peer

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"time"
)

// IsHTTPRequestLine reports whether the socket's first line is an HTTP request
// (the plugin's), not a JSON request.
func IsHTTPRequestLine(line []byte) bool {
	return bytes.HasPrefix(line, []byte("POST /")) || bytes.HasPrefix(line, []byte("GET /"))
}

// OwnerInputExact reports whether params carry the owner mark exactly as the
// devices manager writes it, "owner_input": true, and no other key that
// encoding/json would also read as it (OWNER_INPUT, Owner_Input…: its field
// match ignores case). The devices manager strips every such key a caller sent;
// this keeps a node from honouring a variant that reached it some other way.
func OwnerInputExact(params json.RawMessage) bool {
	decoder := json.NewDecoder(bytes.NewReader(params))
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		return false
	}
	owner := false
	for decoder.More() {
		token, err := decoder.Token()
		key, ok := token.(string)
		var value json.RawMessage
		if err != nil || !ok || decoder.Decode(&value) != nil {
			return false
		}
		if equalFold(key, "owner_input") {
			if owner || key != "owner_input" || string(value) != "true" {
				return false
			}
			owner = true
		}
	}
	if _, err := decoder.Token(); err != nil {
		return false
	}
	_, err := decoder.Token()
	return owner && err == io.EOF
}

func equalFold(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := 0; i < len(a); i++ {
		x, y := a[i], b[i]
		if x >= 'A' && x <= 'Z' {
			x += 'a' - 'A'
		}
		if y >= 'A' && y <= 'Z' {
			y += 'a' - 'A'
		}
		if x != y {
			return false
		}
	}
	return true
}

// WriteHTTP writes one plugin HTTP response with a JSON body and closes the
// exchange. The body is already marshalled by the caller (the node keeps its
// typed response shapes at the adapter boundary).
func WriteHTTP(c net.Conn, status int, body []byte) {
	_ = c.SetWriteDeadline(time.Now().Add(5 * time.Second))
	_, _ = fmt.Fprintf(c, "HTTP/1.1 %d %s\r\nContent-Type: application/json\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s",
		status, http.StatusText(status), len(body), body)
}

// NewHTTPRequestReader builds the bounded request reader the plugin handler
// uses: the already-read first line plus the buffered remainder, capped at the
// whole-request limit.
func NewHTTPRequestReader(first []byte, rest *bufio.Reader, requestMost int64) *bufio.Reader {
	return bufio.NewReader(io.LimitReader(io.MultiReader(bytes.NewReader(first), rest), requestMost))
}
