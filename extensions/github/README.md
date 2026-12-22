# GitHub

GitHub in Persona: the inbox, the knowledge base's archive of your PRs and issues, the assistant's GitHub tools, a page of what needs you on GitHub, and a card on Overview that sums it up.

- [Extension guide and configuration](../../docs/extensions/github.md)
- [Installation](../../docs/installation.md)
- [Development and tests](../../docs/development.md)
- [Manifest](persona-extension.json)

The extension data directory keeps the Inbox snapshot in `inbox.json` and message cursors in `message-cursors.json`. Cursor records are scoped to the verified GitHub account and expire after eight days without being observed. Hosts that supply a data directory migrate legacy cursors from the sealed sign-in store after verifying the account. Hosts without a data directory keep using the sealed store for cursors.
