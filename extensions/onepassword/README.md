# 1Password

Connect a dedicated vault using a 1Password service account or the 1Password CLI (`op`) on a selected computer. The three read-only query tools list vaults, search items by title, tag or website, and describe fields with their `op://` references. The extension keeps metadata for five minutes in memory and in a bounded, encrypted Hub snapshot across restarts. Neither contains field values, notes or live codes.

**Version 0.5.0** supports [phone or web approved writes](../../docs/extensions/onepassword.md#phone-approved-writes) through either connection. To avoid desktop authorization prompts, clear the computer selection and use a service account token. Grant **Read** for queries or **Read & Write** for creating items, editing fields and storing native one-time passwords. Each write still requires a separate approval card. A selected computer always takes precedence.

It is also Persona's source for `op://` references. Another extension's secret or a model provider's key can hold a reference instead of a pasted value (**Use a reference** in Persona's settings), and a value can be handed to one Agent run after you approve it on your phone. The extension resolves the reference when Persona needs the value and gives it to Persona's manager alone; Persona keeps no copy on disk. The connection page lists the recent uses.

The service account token is the extension's secret, encrypted on the hub and checked with 1Password before it is saved. Instead of a token you can pick one of your computers in the extension's settings: Persona then runs the extension's program there, which uses `op` as signed in through the 1Password app (Settings › Developer › Integrate with 1Password CLI), and the app asks you to approve it. Settings › Extensions › 1Password › Connection shows whether 1Password answers and which vaults it can read.

References need a Persona hub with secret providers ([nwverse/persona#3962](https://github.com/nwverse/persona/issues/3962)); an older hub installs the extension and leaves that part unused.

- [Extension guide](../../docs/extensions/onepassword.md)
- [Installation](../../docs/installation.md)
- [Development and tests](../../docs/development.md)
- [Manifest](persona-extension.json)


Version 0.4.4 writes `OTP` fields with 1Password's native `TOTP_` field identity, both when creating a field and
when converting an existing one (the converted field gets a new ID; use the returned `op://` reference). A write
reports success only when the saved field reads back as type `OTP` with a live one-time code; a CLI downgrade to
`CONCEALED` now fails instead of passing silently.

Version 0.4.3 never prompts on everyday asks when `op` runs on a computer: an ask with an earlier answer (a value
Persona keeps, metadata kept here, a description) checks `op whoami` first and answers from what it had while the
1Password app's authorization has lapsed, so only something new needs the user to authorize `op` once. See
[authorized once](../../docs/extensions/onepassword.md#authorized-once-never-prompted-on-everyday-asks).

Version 0.4.1 adds native `OTP` field support (raw base32 or `otpauth://`), built-in `LOGIN` `username`/`password`
mapping without duplicate custom fields, and `edit` field deletion and in-place type conversion (including passkey-free
`LOGIN` items). See [phone-approved writes](../../docs/extensions/onepassword.md#phone-approved-writes) for local file
input, supported categories, restrictions and authorization expiry. The metadata query tools remain read-only.

Version 0.4.11 makes desktop authorization an explicit node action: **Check again** always calls `op.authorize` for
the current resident process, an already valid lease is idempotent, a cold process runs one prompt-capable vault-list
probe, and an unanswered prompt returns `awaiting_approval` without seeding a lease. Store gates distinguish a cold or
lapsed lease (`authorization_required` with structured `legacy_code: locked` data) from a known lock, while quiet reads
and `store describe` still never prompt. See the [extension guide](../../docs/extensions/onepassword.md#authorized-once-never-prompted-on-everyday-asks).

Version 0.4.10 fixes desktop app integration CLIs where `op whoami --format json` returns `account is not signed in`
even while the resident `onepassword node` process is authorized: after the first successful `op` data call, the node
probes `op whoami` once and, when unsupported, tracks its own bounded per-process authorization lease (9m idle / 12h
hard cap, invalidated on lock/error) for quiet metadata refreshes and `op.store` (`secret_store`) pre-checks, and
refreshes keepalive with `op vault list --format json` instead of `op whoami`.

Version 0.4.8 resolves the desktop `op` authorization deadlock and misreported errors: cached metadata tool reads stay
quiet while cold cache misses (`onepassword_item`) can trigger a bounded desktop authorization prompt (25s, below the
30s host RPC timeout); `secrets.describe` and `secrets.resolve` report `locked` instead of `not_signed_in` when `op`
lacks desktop authorization (and `secrets.describe` accepts optional `quiet: false`); the Connection page surfaces an
unauthorized warning instead of falsely showing Connected from cached vaults; and failure/fallback paths emit
secret-free diagnostic logs to stderr.

Version 0.4.5 preserves previously authorized metadata across Hub restarts in the connector's encrypted secret
storage, including original acquisition times and the private name index. A different computer/token or **Check
again** clears it. Failed or corrupt records are never used as an authorized answer. No field values, CLI sessions
or service-account tokens are copied into this metadata record.
