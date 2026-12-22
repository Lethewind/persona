package mail

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// Accounts is the committed set. The host synchronizes it with its connections.
type Accounts map[string]*MailAccount

func (accounts Accounts) List(health map[string]string) []MailAccount {
	out := make([]MailAccount, 0, len(accounts))
	for id, a := range accounts {
		cp := PublicAccount(a)
		if reason, ok := health[id]; ok {
			cp.Status, cp.Error = MailAccountStatusError, reason
		}
		out = append(out, *cp)
	}
	slices.SortFunc(out, func(a, b MailAccount) int { return strings.Compare(strings.ToLower(a.Email), strings.ToLower(b.Email)) })
	return out
}

func (accounts Accounts) ByEmail(email string) *MailAccount {
	for _, a := range accounts {
		if strings.EqualFold(a.Email, email) {
			return a
		}
	}
	return nil
}

// Replacement retains the identity and display name when repairing a grant.
func (accounts Accounts) Replacement(candidate *MailAccount) *MailAccount {
	a := CloneAccount(candidate)
	if prev := accounts.ByEmail(a.Email); prev != nil {
		a.ID, a.Name = prev.ID, prev.Name
	}
	return a
}

func (accounts Accounts) Snapshot() []*MailAccount {
	out := make([]*MailAccount, 0, len(accounts))
	for _, a := range accounts {
		out = append(out, CloneAccount(a))
	}
	return out
}

func (accounts Accounts) With(id string, a *MailAccount) []*MailAccount {
	out := make([]*MailAccount, 0, len(accounts)+1)
	for key, other := range accounts {
		if key != id {
			out = append(out, CloneAccount(other))
		}
	}
	if a != nil {
		out = append(out, CloneAccount(a))
	}
	return out
}

func CloneAccount(a *MailAccount) *MailAccount {
	cp := *a
	if a.OAuth != nil {
		creds := *a.OAuth
		cp.OAuth = &creds
	}
	return &cp
}

// PublicAccount returns a copy without secrets.
func PublicAccount(a *MailAccount) *MailAccount {
	cp := *a
	cp.Password, cp.OAuth = "", nil
	cp.WebURL = AccountWebURL(&cp)
	return &cp
}

// PreparePassword checks duplicates before starting any connection.
func PreparePassword(ctx context.Context, req AddAccountRequest, check func(string) error, verify Verify) (*MailAccount, error) {
	if req.Auth == AuthOAuth2 {
		return nil, errors.New("invalid auth \"oauth2\": use Sign in with Google")
	}
	a, err := BuildAccount(req)
	if err != nil {
		return nil, err
	}

	if err := check(a.Email); err != nil {
		return nil, err
	}
	if a.Provider == ProviderFeishu {
		err = pickFeishuServers(ctx, a, verify)
	} else {
		err = verify(ctx, a)
	}
	if err != nil {
		return nil, err
	}
	return a, nil
}

// newAccountID returns a fresh account identifier, "acc_" + 12 hex chars.
func newAccountID() MailAccountID {
	var b [6]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err) // crypto/rand never fails on supported platforms
	}
	return FormatAccountID(b)
}

// normalizeEmail lowercases the address and trims spaces.
func normalizeEmail(s string) string {
	return strings.ToLower(strings.TrimSpace(s))
}

// BuildAccount normalizes a request, applying the domain preset for any field
// the request leaves empty.
func BuildAccount(req AddAccountRequest) (*MailAccount, error) {
	email := normalizeEmail(req.Email)
	if email == "" || !strings.Contains(email, "@") {
		return nil, errors.New("email is required")
	}
	a := &MailAccount{
		ID:           newAccountID(),
		Name:         strings.TrimSpace(req.Name),
		Email:        email,
		Username:     strings.TrimSpace(req.Username),
		IMAPHost:     strings.TrimSpace(req.IMAPHost),
		IMAPPort:     req.IMAPPort,
		IMAPSecurity: strings.ToLower(strings.TrimSpace(req.IMAPSecurity)),
		SMTPHost:     strings.TrimSpace(req.SMTPHost),
		SMTPPort:     req.SMTPPort,
		SMTPSecurity: strings.ToLower(strings.TrimSpace(req.SMTPSecurity)),
		Password:     req.Password,
		Status:       MailAccountStatusOK,
	}
	if a.Name == "" {
		a.Name = email
	}
	if a.Username == "" {
		a.Username = email
	}

	preset := PresetFor(email)
	// Providers with fixed servers (Feishu) win over the email domain, which is the company's own.
	if req.Provider == ProviderFeishu {
		preset = FeishuServers()[0]
		a.IMAPHost, a.IMAPPort, a.SMTPHost, a.SMTPPort, a.SMTPSecurity = "", 0, "", 0, ""
	}
	// A verified Google Workspace address can have a custom domain.
	if req.Auth == AuthOAuth2 && req.Provider == ProviderGmail {
		gmail := gmailPreset()
		preset = &gmail
	}
	// A Microsoft sign-in decides the provider: the presets for outlook.com and friends are the IMAP ones.
	if req.Auth == AuthOAuth2 && req.Provider == ProviderOutlook {
		a.Provider = ProviderOutlook
	}
	if preset != nil {
		if a.Provider == "" {
			a.Provider = preset.Provider
		}
		if a.IMAPHost == "" {
			a.IMAPHost = preset.IMAPHost
		}
		if a.IMAPPort == 0 {
			a.IMAPPort = preset.IMAPPort
		}
		if a.SMTPHost == "" {
			a.SMTPHost = preset.SMTPHost
		}
		if a.SMTPPort == 0 {
			a.SMTPPort = preset.SMTPPort
		}
		if a.SMTPSecurity == "" {
			a.SMTPSecurity = preset.SMTPSecurity
		}
	}
	if a.Provider == "" {
		a.Provider = req.Provider
	}
	if a.Provider == "" {
		a.Provider = ProviderIMAP
	}
	if a.Provider != ProviderGmail && a.Provider != ProviderIMAP && a.Provider != ProviderFeishu && a.Provider != ProviderOutlook {
		return nil, fmt.Errorf("invalid provider %q", a.Provider)
	}

	switch a.Auth = req.Auth; a.Auth {
	case "", AuthPassword:
		a.Auth = AuthPassword
		if a.Password == "" {
			return nil, errors.New("password is required")
		}
	case AuthOAuth2:
		if a.Provider != ProviderGmail && a.Provider != ProviderOutlook {
			return nil, errors.New("invalid auth \"oauth2\": only Gmail and Outlook sign in with their accounts")
		}
	default:
		return nil, fmt.Errorf("invalid auth %q", a.Auth)
	}

	if a.IMAPHost == "" || a.IMAPPort == 0 {
		return nil, fmt.Errorf("unknown mail provider for %s: provide imap_host and imap_port", email)
	}
	if a.SMTPHost == "" || a.SMTPPort == 0 {
		return nil, fmt.Errorf("unknown mail provider for %s: provide smtp_host and smtp_port", email)
	}
	if a.SMTPSecurity == "" {
		switch a.SMTPPort {
		case 465:
			a.SMTPSecurity = "tls"
		case 587, 25:
			a.SMTPSecurity = "starttls"
		default:
			a.SMTPSecurity = "tls"
		}
	}
	return a, nil
}
