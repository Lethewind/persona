package main

// pingData is the safe subset of the ping response used by the connector status probe.
// ExpiresAt is a pointer because null is the normal long-lived, revocable token state.
type pingData struct {
	OK         bool    `json:"ok"`
	APIVersion string  `json:"api_version"`
	Scope      string  `json:"scope"`
	ExpiresAt  *string `json:"expires_at"`
}

type space struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	Archived       bool   `json:"archived"`
	CreatedAt      string `json:"created_at"`
	UpdatedAt      string `json:"updated_at"`
	LastActivityAt string `json:"last_activity_at"`
}

type session struct {
	ID             string  `json:"id"`
	SpaceID        string  `json:"space_id"`
	Title          *string `json:"title"`
	Channel        string  `json:"channel"`
	CreatedAt      string  `json:"created_at"`
	UpdatedAt      string  `json:"updated_at"`
	LastActivityAt string  `json:"last_activity_at"`
}

type message struct {
	ID              string `json:"id"`
	Role            string `json:"role"`
	Text            string `json:"text"`
	Truncated       bool   `json:"truncated"`
	AttachmentCount int    `json:"attachment_count"`
	CreatedAt       string `json:"created_at"`
}

type cursorPage[T any] struct {
	Items      []T     `json:"items"`
	NextCursor *string `json:"next_cursor"`
}

func (p cursorPage[T]) validate() error {
	if len(p.Items) > maxPageItems {
		return errTooManyItems
	}
	if p.NextCursor != nil && !validCursor(*p.NextCursor) {
		return errInvalidResponse
	}
	return nil
}

func (p cursorPage[T]) next() string {
	if p.NextCursor == nil {
		return ""
	}
	return *p.NextCursor
}

type messagesPage struct {
	SessionID  string    `json:"session_id"`
	Items      []message `json:"items"`
	HasMore    bool      `json:"has_more"`
	NextBefore *string   `json:"next_before"`
}

type searchResult struct {
	MessageID    string  `json:"message_id"`
	SessionID    string  `json:"session_id"`
	SpaceID      string  `json:"space_id"`
	SpaceName    string  `json:"space_name"`
	SessionTitle *string `json:"session_title"`
	Role         string  `json:"role"`
	CreatedAt    string  `json:"created_at"`
	Snippet      string  `json:"snippet"`
}

type searchPage struct {
	Items []searchResult `json:"items"`
}

func (p messagesPage) validate(requestedSessionID string) error {
	if len(p.Items) > maxPageItems {
		return errTooManyItems
	}
	if p.SessionID != requestedSessionID {
		return errInvalidResponse
	}
	if p.NextBefore != nil && !validCursor(*p.NextBefore) {
		return errInvalidResponse
	}
	if p.HasMore && (p.NextBefore == nil || *p.NextBefore == "") {
		return errInvalidResponse
	}
	return nil
}

func (p searchPage) validate() error {
	if len(p.Items) > maxPageItems {
		return errTooManyItems
	}
	return nil
}

func (p messagesPage) next() string {
	if !p.HasMore || p.NextBefore == nil {
		return ""
	}
	return *p.NextBefore
}
