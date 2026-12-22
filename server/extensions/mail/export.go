package mail

import (
	"encoding/json"
	"errors"
	"strings"
)

// Moving an account to another manager (docs/extensions/mail.md, "Moving an account"): the other manager has its own
// secret.key, so the account goes as a whole with its secrets in plaintext (over the bus only) and is sealed again on
// arrival.

// exportedAccount is an account with its secrets, as ExportAccount gives it and ImportAccount takes it. The outer
// Password and OAuth win over MailAccount's (which never marshal).
type exportedAccount struct {
	MailAccount
	Password string      `json:"password,omitempty"`
	OAuth    *OAuthCreds `json:"oauth,omitempty"`
}

// EncodeTransfer is only for the direct manager-to-manager handoff. Its
// result contains plaintext secrets and must never be stored or logged.
func EncodeTransfer(a MailAccount) ([]byte, error) {
	a.Error = ""
	a.WebURL = ""
	return json.Marshal(exportedAccount{MailAccount: a, Password: a.Password, OAuth: a.OAuth})
}

// DecodeTransfer restores the original identity and credentials for sealing
// by the receiving manager. Never include input bytes in a parse error.
func DecodeTransfer(data []byte) (*MailAccount, error) {
	var e exportedAccount
	if err := json.Unmarshal(data, &e); err != nil {
		return nil, errors.New("mail: the account to import is not valid JSON") // not err: it could quote the secrets
	}
	a := e.MailAccount
	a.Password, a.OAuth, a.Error, a.WebURL = e.Password, e.OAuth, "", ""
	a.ID, a.Email = MailAccountID(strings.TrimSpace(a.ID.String())), strings.TrimSpace(a.Email)
	if a.ID == "" || a.Email == "" {
		return nil, errors.New("mail: the account to import needs an id and an email")
	}
	if a.Auth == AuthOAuth2 && a.OAuth == nil {
		return nil, errors.New("mail: the account to import signs in with OAuth but has no credentials")
	}
	if a.Status == "" {
		a.Status = MailAccountStatusOK
	}

	return &a, nil
}
