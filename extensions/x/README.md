# X

X in Persona, two ways: your own X account through the official X API v2 with your own developer app's keys (mentions in the inbox, an organized digest of your home timeline or lists within a daily post budget), or Grok, the xAI `grok` CLI on the hub machine on your SuperGrok / X Premium+ subscription (no X keys: a digest of the accounts and topics you choose, and live X search). Read-only assistant tools either way.

- [Extension guide and configuration](../../docs/extensions/x.md)
- [Installation](../../docs/installation.md)
- [Development and tests](../../docs/development.md)
- [Manifest](persona-extension.json)

## Authentication and public accounts

Choose `auth_mode` in the extension settings. The default `bearer` mode asks only for the app Bearer Token and checks a public account; it never calls user identity, home timeline, following or mentions endpoints. Tokens are trimmed, including an optional `Bearer ` prefix, but percent escapes are preserved exactly. Existing four-key secrets remain usable as OAuth 1.0a sign-ins after upgrading.

For user data and bookmarks, select `oauth2` for a Native / Single Page public client, or `oauth2_confidential` for a Web / Automated confidential client. The first step asks for Client ID, plus Client Secret only for a confidential client. Register the fixed Redirect URI shown by Persona in the X developer console and open the authorization page. The flow uses S256 PKCE and requests `tweet.read users.read follows.read bookmark.read offline.access`. Access tokens refresh before expiry or once after a 401; refresh token rotation is serialized and saved through the hub's sealed connector secret store. A host without callback support offers a manual redirect URL / code fallback.

Set `feed_source` to `accounts` and list usernames in `handles` to read public author posts. In Bearer mode the default `home` source also reads configured handles. Account lookups and per-author cursors are retained in the extension state; all new public reads reserve the worst expanded resource cost against `daily_post_budget`. Posts join the existing digest, feed and organized page and follow `retention_days`.

- `x_user_posts` looks up a public username and reads recent posts.
- `x_search` uses official recent search when API sign-in is available and the source is `auto` or `x_api`; `grok` retains CLI search.
- `x_bookmarks` reads bookmarks with OAuth 2.0 user authorization. Bearer and OAuth 1.0a modes return a mode-switching instruction.

## Connection checks and API errors

Use **Test connection** on the X page or under **Settings › Extensions › X**. The check makes one identity request (a public account lookup for Bearer mode) with an isolated client. It never saves or rotates credentials, changes the live rate-limit cache, local budget or sync status, or writes posts. X may charge this probe. An expired OAuth access token is reported as invalid credentials; normal API reads handle refresh separately.

Errors distinguish invalid credentials (401), insufficient endpoint permission (403), exhausted credits (402), and request limits (429). Permission guidance recognizes an app outside a Project, endpoints requiring user authorization, and missing scopes such as `bookmark.read`. Rate-limit guidance prefers `Retry-After`, then `x-rate-limit-reset`, and distinguishes `UsageCapExceeded` from ordinary request throttling. Provider error bodies and credentials never appear in the check result.
