package todolist

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"strconv"
	"time"
)

const (
	PageLimitDefault = 50
	PageLimitMax     = 200
	CursorMaxLen     = 512
	CursorMaxIDLen   = 200
)

var (
	ErrPageLimit   = errors.New("limit must be an integer from 1 to 200")
	ErrPageCursor  = errors.New("cursor is invalid")
	ErrClosedLimit = errors.New("closed_limit must be an integer from 1 to 200")
)

// Cursor is the validated created_at/id position in the to-do list's order.
type Cursor struct {
	createdAt string
	id        string
}

type cursorWire struct {
	CreatedAt string `json:"created_at"`
	ID        string `json:"id"`
}

// ListPageQuery reads limit/cursor. paged is false when neither parameter is present.
func ListPageQuery(v url.Values) (limit int, cursor *Cursor, paged bool, err error) {
	limit = PageLimitDefault
	if v.Has("limit") {
		n, convErr := strconv.Atoi(v.Get("limit"))
		if convErr != nil || n < 1 || n > PageLimitMax {
			return 0, nil, true, ErrPageLimit
		}
		limit, paged = n, true
	}
	if v.Has("cursor") {
		c, decodeErr := DecodePageCursor(v.Get("cursor"))
		if decodeErr != nil {
			return 0, nil, true, decodeErr
		}
		cursor, paged = &c, true
	}
	return limit, cursor, paged, nil
}

// ClosedLimitQuery reads the opt-in bound for the unpaged list.
func ClosedLimitQuery(v url.Values) (limit int, bounded bool, err error) {
	if !v.Has("closed_limit") {
		return 0, false, nil
	}
	n, convErr := strconv.Atoi(v.Get("closed_limit"))
	if convErr != nil || n < 1 || n > PageLimitMax {
		return 0, true, ErrClosedLimit
	}
	return n, true, nil
}

// DecodePageCursor validates a cursor written by EncodePageCursor.
func DecodePageCursor(raw string) (Cursor, error) {
	invalid := Cursor{}
	if raw == "" || len(raw) > CursorMaxLen {
		return invalid, ErrPageCursor
	}
	body, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		return invalid, ErrPageCursor
	}
	var c cursorWire
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		return invalid, ErrPageCursor
	}
	if err := dec.Decode(new(any)); !errors.Is(err, io.EOF) {
		return invalid, ErrPageCursor
	}
	if c.ID == "" || len(c.ID) > CursorMaxIDLen {
		return invalid, ErrPageCursor
	}
	if _, err := time.Parse(time.RFC3339Nano, c.CreatedAt); err != nil {
		return invalid, ErrPageCursor
	}
	return Cursor{createdAt: c.CreatedAt, id: c.ID}, nil
}

// EncodePageCursor encodes the created_at/id sort key.
func EncodePageCursor(createdAt, id string) string {
	raw, _ := json.Marshal(cursorWire{CreatedAt: createdAt, ID: id})
	return base64.RawURLEncoding.EncodeToString(raw)
}

// AfterCursor reports whether a row sorts after cursor in created_at descending, id ascending order.
func AfterCursor(createdAt time.Time, id string, cursor Cursor) bool {
	at, err := time.Parse(time.RFC3339Nano, cursor.createdAt)
	if err != nil {
		return false
	}
	switch createdAt.Compare(at) {
	case -1:
		return true
	case 1:
		return false
	}
	return id > cursor.id
}

// listStart sorts before every row in the list's order, so a cursor at it continues from the top.
var listStart = time.Date(9999, 12, 31, 23, 59, 59, 0, time.UTC)

// ContinueAfter encodes the cursor of the row at (createdAt, id). An empty id means no row precedes the
// continuation point, so the cursor names the top of the list and every row follows it.
func ContinueAfter(createdAt time.Time, id string) string {
	if id == "" {
		return EncodePageCursor(listStart.Format(time.RFC3339Nano), "-")
	}
	return EncodePageCursor(createdAt.UTC().Format(time.RFC3339Nano), id)
}
