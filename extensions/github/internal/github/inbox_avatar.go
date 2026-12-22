package github

import (
	"cmp"
	"net/url"
	"strings"
)

// An inbox row's picture (nwverse/persona#10931; the hub's docs/assistant/inbox.md "Connector: GitHub"). A pull
// request or an issue has none of its own, so the row answers who is waiting on the user there: the newest move by
// someone other than the user (a comment or a review, else opening the thread). When every move is the user's own, it
// shows the repository owner's picture (the organisation's or the person's); so does a CI failure (GitHub Actions) and
// a thread whose moves are not read (a discussion, a commit, a release). The ref is the conversation page's
// ("avatar:<login>:<version>"), and Media serves it whether or not that page was read.

// rowAvatar is a PR's or an issue's row picture: moves are its comments and reviews, oldest first, author opened it,
// n is its notification and me the account in use.
func (c *Connector) rowAvatar(moves []move, author user, n notification, me string) string {
	for i := len(moves) - 1; i >= 0; i-- {
		if by := moves[i].by; someoneElse(by.Login, me) {
			if ref := c.avatarRef(by.Login, by.AvatarURL); ref != "" {
				return ref
			}
		}
	}
	if someoneElse(author.Login, me) {
		if ref := c.avatarRef(author.Login, author.AvatarURL); ref != "" {
			return ref
		}
	}
	return c.ownerAvatar(n)
}

// ownerAvatar is the picture of n's repository owner, "" when GitHub named none.
func (c *Connector) ownerAvatar(n notification) string {
	o := n.Repository.Owner
	return c.avatarRef(o.Login, o.AvatarURL)
}

// someoneElse: login is a person (or an app), not the user's own account. A deleted account has no login.
func someoneElse(login, me string) bool {
	return login != "" && !strings.EqualFold(login, me)
}

// avatarRef is login's avatar as a media ref ("avatar:<login>:<version>", the version GitHub's avatar address
// carries), "" without a login or an address. The address is kept for Media; one it does not know (dropped at the
// bound below, or the extension restarted since) it asks GitHub for by the login.
func (c *Connector) avatarRef(login, address string) string {
	if login == "" || address == "" {
		return ""
	}
	u, err := url.Parse(address)
	if err != nil {
		return ""
	}
	c.etags.mu.Lock()
	// the connector runs for weeks: like the logs map, the map is dropped whole at the bound
	if c.etags.avatars == nil || len(c.etags.avatars) >= etagKeep {
		c.etags.avatars = map[string]string{}
	}
	c.etags.avatars[login] = address
	c.etags.mu.Unlock()
	return "avatar:" + login + ":" + cmp.Or(u.Query().Get("v"), "1")
}
