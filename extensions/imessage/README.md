# Messages (iMessage) (信息（iMessage）)

[简体中文](README.zh-CN.md) · [Extension development](../../docs/development.md) · [Installation](../../docs/installation.md)

Reads SMS and iMessage from Apple’s Messages app on **one picked Mac** (strictly read-only, never sends) for the Persona Inbox, knowledge base and assistant. This is the official first-party package of Persona’s built-in `imessage` connector (nwverse/persona#16271): the same id, picked-Mac configuration, status and setup guide, Inbox items, knowledge-base archive and assistant read tools, packaged as one standalone Go binary per platform (`imessage` for the hub connector program, `imessage node` for the macOS reader).

| Extension point | Contribution | Behavior |
| --- | --- | --- |
| `connectors` | `imessage` | Read-only Messages connector (`status`, `tools`, `events`, `inbox`, `archive`, `machines`, `catalog`; kinds `dm`, `group`). Provides the assistant’s `imessage_chats`, `imessage_read` and `imessage_search` tools and the read-only subscription catalog (`chats`, `read`, `search`, `inbox_things`). |

Only one Mac can be turned on at a time (`maxItems: 1`): Macs signed in to the same Apple ID hold the same Messages history.

## Requirements

- **Persona hub** at build `202612060546` or later (`engines.persona: ">=202612060546"`, including nwverse/persona#23281). Older hubs do not offer this package.
- **Official marketplace installation**: the hub grants built-in hand-off and Mac node reader execution only to the `imessage` package installed from the signed official marketplace.
- **Up-to-date Mac node**: the picked Mac must run a `personad` node build that supports `builtin_handoffs` for `imessage`. An older node keeps serving through its built-in reader and reports that `personad` needs an update.
- **Full Disk Access on the picked Mac**: grant Full Disk Access to the program the Persona node runs as (the same grant the built-in reader already used). Because the Mac reader runs as a child process of the node, macOS attributes it to the node’s existing Full Disk Access grant—no separate macOS privacy prompt is required.

## Hand to Persona

Picking a Mac lets Persona check connection status and show your own Messages in the app, but it does not by itself share message contents with the Inbox, knowledge base or assistant.

Sharing content is controlled by **Hand to Persona** (managed in Settings › Connectors › Messages or on this extension’s page, using the same `imessage.ai` setting as the built-in). The Persona host enforces it independently of the extension:

1. **Connector hold**: while Hand to Persona is off, the host holds the connector out of Inbox collection, knowledge-base archiving, subscription snapshots and assistant tools, while keeping the connector’s status visible.
2. **Scoped node reads**: the host’s `nodes.call` gate blocks all package content reads (`not_handed`) while Hand to Persona is off, and restricts package content reads to conversations with people in your Contacts (`keep=contacts`) on the picked Mac only.
3. **Archive fence and deletion**: turning Hand to Persona off engages the archive fence so in-flight batches cannot write new archive rows; deleting stored data requires Hand to Persona to be off first.

## Upgrading from the built-in

On a hub currently using the built-in `imessage` extension with an enabled Mac saved in extension settings, upgrading to this official package hands off in place:

- **Settings and data carry over**: extension id `imessage`, the picked Mac (`machines`), enabled switch, Hand to Persona (`imessage.ai`), archive cursor and fence, Inbox items, and knowledge-base chats and people all remain intact with no duplicate entries.
- **Legacy `manager.json` fallback**: if your hub still reads `imessage.machine` only from `manager.json` (with no enabled Mac saved in the extension’s settings), the upgrade is withheld so the reader is not disrupted; pick your Mac in **Settings › Extensions › Messages** first, then upgrade.
- **Roll back**: on a hub build that includes the built-in module, you can roll back to the built-in from **Settings › Extensions › Messages** at any time; your picked Mac and settings carry back cleanly. On builds compiled without the built-in module (`persona_without_imessage` / `persona_core_only`), this official package can adopt a dormant built-in row or run on a fresh install, and rollback is unavailable.

## Privacy and permissions

This extension is strictly read-only and never sends messages or marks conversations read.

| Scope | Permission | What it is used for |
| --- | --- | --- |
| Hub | `machines.read` | Resolves the picked Mac’s display name for status text. |
| Mac node (`darwin` only) | `files`, `macos_privacy` | Reads `~/Library/Messages/chat.db` and the local Address Book database read-only through `/usr/bin/sqlite3`. |

- **No network, secrets or node HTTP**: neither the hub program nor the Mac reader requests outbound network access, secrets or an HTTP listener.
- **No data written on the Mac**: the Mac reader writes nothing to Messages, Contacts or its own data directory, and logs no message text, phone numbers, email addresses or contact names.
- **Bounded data flow**: nothing leaves the picked Mac except status checks, your own Messages view in Persona, and—only while Hand to Persona is on—contact conversations allowed by the host’s scope gate.

## How the port is kept honest

`port.json` pins the upstream `nwverse/persona` source commit and lists every verbatim-copied reader file alongside the ported hub connector files. Synthetic macOS Messages and Address Book fixtures (`testdata/home`) and built-in parity goldens (`testdata/parity`) hold both the Mac reader and the hub connector to byte-level parity with the built-in implementation.

## Development

```sh
# Requires sqlite3 >= 3.33 with -json on PATH so no reader tests skip
go -C extensions/imessage test -count=1 -race ./...
scripts/package.sh imessage
```
