package meetingroom

import (
	"encoding/base64"
	"encoding/json"
	"strings"
)

// messageImage is one parsed meeting message image (base64 wire form).
type messageImage struct {
	Mime string `json:"mime"`
	Data string `json:"data"`
}

// MeetingMessage is the parsed POST .../just-me|followup body.
type meetingMessage struct {
	ID     string
	Text   string
	Images []imageInput
}

// MeetingMessage is the exported alias.
type MeetingMessage = meetingMessage

// ParseMeetingMessage parses and validates the shared meeting send body,
// porting parseMeetingMessage exactly: UUID id, trimmed text cap 8000 runes,
// at most 4 images each valid base64 non-empty with image/ mime and at most
// 3 MiB decoded, and at least text or one image.
func ParseMeetingMessage(raw []byte) (meetingMessage, error) {
	var in struct {
		ID     json.RawMessage `json:"id"`
		Text   json.RawMessage `json:"text"`
		Images json.RawMessage `json:"images"`
	}
	var m meetingMessage
	if err := json.Unmarshal(raw, &in); err != nil {
		return m, wrapInvalid("bad_json")
	}
	var id string
	if json.Unmarshal(in.ID, &id) != nil || !validID(id) {
		return m, ErrInvalidRequest
	}
	m.ID = strings.ToLower(strings.TrimSpace(id))
	if given(in.Text) {
		if json.Unmarshal(in.Text, &m.Text) != nil {
			return m, wrapInvalid("text")
		}
	}
	m.Text = strings.TrimSpace(m.Text)
	if runeCount(m.Text) > maxMeetingTextRunes {
		return m, ErrInvalidRequest
	}
	if given(in.Images) {
		var imgs []messageImage
		if json.Unmarshal(in.Images, &imgs) != nil {
			return m, wrapInvalid("images")
		}
		if len(imgs) > maxMeetingImages {
			return m, ErrInvalidRequest
		}
		for _, img := range imgs {
			n, err := base64.StdEncoding.DecodeString(img.Data)
			if err != nil || len(n) == 0 || !strings.HasPrefix(img.Mime, "image/") {
				return m, wrapInvalid("images")
			}
			if len(n) > maxMeetingImageBytes {
				return m, ErrInvalidRequest
			}
			m.Images = append(m.Images, imageInput{Mime: img.Mime, Data: img.Data})
		}
	}
	if m.Text == "" && len(m.Images) == 0 {
		return m, wrapInvalid("no_text")
	}
	return m, nil
}

// given reports whether a raw JSON field was present and not null.
func given(raw json.RawMessage) bool {
	return len(raw) > 0 && string(raw) != "null"
}

type invalidField struct{ field string }

func (e *invalidField) Error() string { return "meetingroom: invalid field: " + e.field }

func wrapInvalid(field string) error { return &invalidField{field: field} }

// InvalidField reports the validated field name for host error mapping.
func InvalidField(err error) string {
	var e *invalidField
	if asInvalid(err, &e) {
		return e.field
	}
	return ""
}

func asInvalid(err error, target **invalidField) bool {
	for err != nil {
		if e, ok := err.(*invalidField); ok {
			*target = e
			return true
		}
		type unwrapper interface{ Unwrap() error }
		u, ok := err.(unwrapper)
		if !ok {
			return false
		}
		err = u.Unwrap()
	}
	return false
}
