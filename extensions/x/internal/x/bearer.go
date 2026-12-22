package x

import (
	"context"
	"fmt"
	"net/url"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/x/internal/connector"
)

// normalizeBearer never URL-decodes percent escapes: they are part of X's token.
func normalizeBearer(raw string) string {
	token := strings.TrimSpace(raw)
	if len(token) >= 7 && strings.EqualFold(token[:7], "Bearer ") {
		token = strings.TrimSpace(token[7:])
	}
	return token
}

func (c *Connector) bearerPrompt(message string) connector.Prompt {
	label := "Bearer Token"
	hint := "Paste your app's Bearer Token to read public accounts."
	if strings.HasPrefix(c.locale, "zh") {
		hint = "粘贴应用的 Bearer Token 以读取公开账号。"
	} else if strings.HasPrefix(c.locale, "ja") {
		hint = "公開アカウントを読むには、アプリの Bearer Token を貼り付けてください。"
	}
	return connector.Prompt{Step: "bearer", Fields: []connector.Field{{Name: "bearer_token", Label: label, Secret: true}}, Hint: hint, Error: message}
}

func (c *Connector) loginBearer(ctx context.Context, step string, values map[string]string) (connector.Prompt, error) {
	if step == "" {
		return c.bearerPrompt(""), nil
	}
	if step != "bearer" {
		return connector.Prompt{}, fmt.Errorf("unknown sign-in step")
	}
	token := normalizeBearer(values["bearer_token"])
	if token == "" || strings.ContainsAny(token, "\r\n\t ") {
		return c.bearerPrompt(c.tx.wrongKeys), nil
	}
	k := Keys{AuthMode: "bearer", BearerToken: token}
	handle := "X"
	if len(c.cfg.Handles) > 0 {
		handle = strings.TrimPrefix(strings.TrimSpace(c.cfg.Handles[0]), "@")
	}
	if !validUsername(handle) {
		return c.bearerPrompt(c.tx.unreachable), nil
	}
	var user oneUser
	if err := c.api.get(ctx, k, "/2/users/by/username/"+url.PathEscape(handle), url.Values{"user.fields": {"id,username"}}, &user); err != nil {
		return c.bearerPrompt(c.connectionError(err)), nil
	}
	if user.Data == nil || !validID(user.Data.ID) {
		return c.bearerPrompt(c.tx.accountNotFound), nil
	}
	return c.keepSignIn(ctx, signIn{Keys: k})
}

func validUsername(handle string) bool {
	if len(handle) < 1 || len(handle) > 15 {
		return false
	}
	for _, r := range handle {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_') {
			return false
		}
	}
	return true
}
