package main

import (
	"encoding/json"
	"slices"
	"strings"
)

type apiEnvelope[T any] struct {
	Data T `json:"data"`
}

type errorEnvelope struct {
	Error     apiErrorDetail `json:"error"`
	RequestID string         `json:"requestId"`
}

type apiErrorDetail struct {
	Code    string          `json:"code"`
	Message string          `json:"message"`
	Fix     string          `json:"fix"`
	Docs    string          `json:"docs"`
	Details json.RawMessage `json:"details"`
}

type meData struct {
	Key    apiKeyMeta `json:"key"`
	User   userMeta   `json:"user"`
	Limits rateLimits `json:"limits"`
}

type apiKeyMeta struct {
	ID                int64    `json:"id"`
	Name              string   `json:"name"`
	KeyPrefix         string   `json:"keyPrefix"`
	KeySuffix         string   `json:"keySuffix"`
	Scopes            []string `json:"scopes"`
	RateLimit         int      `json:"rateLimit"`
	AllowedIPs        []string `json:"allowedIps"`
	ExpiresAt         string   `json:"expiresAt"`
	CreatedAt         string   `json:"createdAt"`
	AllowedMailboxIDs []int64  `json:"allowedMailboxIds"`
	AllowedDomains    []string `json:"allowedDomains"`
	EffectiveRole     string   `json:"effectiveRole"`
}

func (k apiKeyMeta) hasScope(scope string) bool {
	for _, s := range k.Scopes {
		if s == scope {
			return true
		}
	}
	return false
}

func (k apiKeyMeta) normalizedScopes() []string {
	var out []string
	seen := make(map[string]struct{}, len(k.Scopes))
	for _, raw := range k.Scopes {
		s := strings.TrimSpace(raw)
		if s == "" {
			continue
		}
		if _, ok := seen[s]; ok {
			continue
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}
	slices.Sort(out)
	return out
}

type userMeta struct {
	ID       int64  `json:"id"`
	Username string `json:"username"`
	Role     string `json:"role"`
}

type rateLimits struct {
	UserRequestsPerMinute int `json:"userRequestsPerMinute"`
	WaitPollsPerMinute    int `json:"waitPollsPerMinute"`
}

type mailbox struct {
	ID           int64  `json:"id"`
	MailboxID    int64  `json:"mailboxId"`
	Address      string `json:"address"`
	Domain       string `json:"domain"`
	UserID       int64  `json:"userId"`
	DisplayName  string `json:"displayName"`
	OwnerName    string `json:"ownerUsername"`
	MessageCount int    `json:"messageCount"`
	CreatedAt    string `json:"createdAt"`
	CanSend      bool   `json:"canSend"`
}

func (m mailbox) effectiveID() int64 {
	if m.ID != 0 {
		return m.ID
	}
	return m.MailboxID
}

type messagePage struct {
	Items      []messageSummary `json:"items"`
	NextCursor *string          `json:"nextCursor"`
}

type threadResult struct {
	Items []messageSummary `json:"items"`
}

type waitResult struct {
	Message          *messageDetail `json:"message"`
	ScannedThroughID int64          `json:"scannedThroughId"`
}

type authInfo struct {
	SPF        string `json:"spf"`
	DKIM       string `json:"dkim"`
	DKIMDomain string `json:"dkimDomain"`
	DMARC      string `json:"dmarc"`
	Aligned    bool   `json:"aligned"`
}

func (a *authInfo) failed() bool {
	if a == nil {
		return false
	}
	return !a.Aligned || strings.EqualFold(strings.TrimSpace(a.DMARC), "fail")
}

func (a *authInfo) verified() bool {
	return a != nil && !a.failed()
}

type riskInfo struct {
	PromptInjection bool     `json:"promptInjection"`
	Reasons         []string `json:"reasons"`
}

type messageSummary struct {
	ID               int64     `json:"id"`
	Direction        string    `json:"direction"`
	Address          string    `json:"address"`
	Domain           string    `json:"domain"`
	FromAddress      string    `json:"fromAddress"`
	FromName         string    `json:"fromName"`
	Subject          string    `json:"subject"`
	Preview          string    `json:"preview"`
	VerificationCode string    `json:"verificationCode"`
	VerificationLink string    `json:"verificationLink"`
	Status           string    `json:"status"`
	ErrorDetail      string    `json:"errorDetail"`
	IsRead           bool      `json:"isRead"`
	IsStarred        bool      `json:"isStarred"`
	HasAttachments   bool      `json:"hasAttachments"`
	Size             int64     `json:"size"`
	CreatedAt        string    `json:"createdAt"`
	RecipientsTo     []string  `json:"recipientsTo"`
	Auth             *authInfo `json:"auth"`
}

type messageRecipients struct {
	To  []string `json:"to"`
	Cc  []string `json:"cc"`
	Bcc []string `json:"bcc"`
}

type attachmentMeta struct {
	ID          int64  `json:"id"`
	Filename    string `json:"filename"`
	MimeType    string `json:"mimeType"`
	Size        int64  `json:"size"`
	ContentID   string `json:"contentId"`
	Disposition string `json:"disposition"`
	Inline      bool   `json:"inline"`
	URL         string `json:"url"`
}

type messageDetail struct {
	messageSummary
	Recipients    messageRecipients `json:"recipients"`
	ReplyTo       []string          `json:"replyTo"`
	BodyText      string            `json:"bodyText"`
	BodyHtml      string            `json:"bodyHtml"`
	ExtractedText string            `json:"extractedText"`
	Attachments   []attachmentMeta  `json:"attachments"`
	HasRaw        bool              `json:"hasRaw"`
	Risk          *riskInfo         `json:"risk"`
	ETag          string            `json:"-"`
}

type listMessagesQuery struct {
	Direction      string
	Address        string
	Domain         string
	Query          string
	From           string
	To             string
	Since          string
	Until          string
	UnreadOnly     bool
	StarredOnly    bool
	TrashOnly      bool
	HasCode        bool
	HasAttachments bool
	AfterID        int64
	HasAfterID     bool
	Cursor         string
	Limit          int
}
