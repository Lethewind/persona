# persona-alipan

A Persona connector for [Aliyun Drive (阿里云盘 / Alipan)](https://www.alipan.com/).
It logs in with a QR code, lists directories, creates directories, uploads
folders recursively (chunked, with rapid-upload pre-check) and creates private
permanent shares with extraction codes — all through the **official Alibaba web
protocol implemented inside this extension**.

## Protocol status (read this)

This is the same public web protocol the Aliyun Drive web app uses
(`passport/auth/api/user.aliyundrive.com`), **not** the formal Aliyun Drive Open
Platform OAuth flow. It does not require registering an app or an App Secret.

There is **no runtime dependency on the `aliyunpan` CLI and no third-party
token relay** (the earlier `tickstep` relay/CLI design was removed per owner
direction). Every runtime host is an Alibaba domain:

- `passport.aliyundrive.com` — QR generate/query
- `api.aliyundrive.com` — token refresh, file list/create/upload/complete,
  share create/list, user info
- `auth.aliyundrive.com` / `user.aliyundrive.com` — auth/user support
- `*.aliyundrive.net` — signed OSS upload data-plane host returned by
  `create_with_proof` (e.g. `cn-beijing-data.aliyundrive.net`)
- `www.alipan.com` / `www.aliyundrive.com` — share URL normalization / referer

> **Signed-PUT detail (verified live):** the OSS `upload_url` is pre-signed with
> an empty `Content-Type`. The uploader must not send `Content-Type` on the PUT;
> setting `application/octet-stream` changes the OSS `StringToSign` and yields
> `403 SignatureDoesNotMatch`. Go sends no `Content-Type` for a
> `*bytes.Reader` request when the header is unset.

## Share-create drive dimension (root-caused 2026-12-18)

On a real owner account, login / whoami / ls / mkdir / recursive chunked
upload / share **list** all work. Early probes hit
`403 Forbidden` / `请升级至最新版本使用此功能` on `/adrive/v2/share_link/create`
across many client fingerprints (raw Bearer, secp256k1 device sessions with
multiple public app ids, the current web-bundle signature/canary, an OAuth
exchange carrying `SHARE.ALL`, bound `SESSIONID`/`cna` cookies, HTTP/2 and
full browser headers); the gateway echoes `X-Canary: ...label=deskgray...`.

A controlled same-token/same-headers experiment then isolated the real
dimension: the token's `default_drive_id` is the account's **backup drive**
(`backup_drive_id`, returned by `user.aliyundrive.com/v2/user/get`), and the
gate denies share creation on that drive. The same request against the
account's **resource drive** (`resource_drive_id` — the drive behind the web
app's "All files" view and the owner's existing permanent shares) returns
`200` with `expiration:""` and a working 4-char code; anonymous
`get_share_token` accepts the code and rejects a wrong one. A fresh folder on
the backup drive reproduces the 403, ruling out folder age or fingerprint.

Since 0.3.1 the client discovers and prefers `resource_drive_id` (persisted in
the 0600 token record) and falls back to `default_drive_id`. If the resource
drive itself is gated, the tool returns a structured `share_drive_gate`
instead of retrying header variants. The legacy `/adrive/v1/share/create`
"fast share" endpoint still succeeds but forces a ~24 h expiry and does not
reliably honor `share_pwd`, so it does not meet the private
permanent-with-code requirement. The formal Aliyun Drive Open Platform route
remains the supported fallback for accounts where the web route is blocked.

## Formal Open Platform route (for permanent private shares)

The extension also implements the official **Aliyun Drive Open Platform**
OAuth route (`https://openapi.alipan.com`), the supported way to create
permanent password shares:

1. Register an application at the Aliyun Drive Open Platform console
   (`open.alipan.com`), complete the developer verification the console
   requires, and enable `user:base`, `file:all:read`, `file:all:write`,
   `file:share:write` (the console is authoritative for scope approval).
2. Set the hub secrets `alipan_app_id` (AppId/client_id) and
   `alipan_app_secret` (AppSecret, when the app type requires it). They stay
   in the encrypted secret store; never committed or logged.
3. Call `personaalipan_open_login_start`, scan the returned QR with the
   Aliyun Drive app, confirm, then poll `personaalipan_open_login_poll`.
   The PKCE (`plain`) auth-code flow exchanges the code at
   `/oauth/access_token`; the Open Platform token is stored separately as
   `open-token.json` (`0600`) and auto-refreshed.
4. `personaalipan_share_create` prefers `/adrive/v1.0/openFile/createShare`
   (camelCase `driveId/fileIdList/sharePwd`, empty `expiration` = permanent)
   when Open Platform credentials + token exist, otherwise the web route.

`openapi.alipan.com` is in the network allow-list. App registration,
real-name verification and scope approval are manual and must be done by the
account owner; the extension cannot create the app or bypass review. The
web-protocol login/file/upload path works without an Open Platform app.

The secp256k1 device-signature session used by some third-party CLI clients is
not required for the v2 file endpoints this extension calls (verified against
Apache-2.0 reference clients); it can be added if the live account triggers risk
control.

## Tools

| Tool | Kind | Description |
| --- | --- | --- |
| `personaalipan_doctor` | read | Login/backend health (native web API) |
| `personaalipan_login_start` | read/start | Generate an official QR PNG + challenge |
| `personaalipan_login_poll` | read | Poll QR status; store official tokens on CONFIRMED |
| `personaalipan_whoami` | read | Account nickname / user id / drive id |
| `personaalipan_ls` | read | Parsed native directory listing |
| `personaalipan_share_list` | read | Existing shares (URL, name, expiry, code) |
| `personaalipan_audit` | read | Recent audit records (no tokens/codes) |
| `personaalipan_mkdir` | write | Create a remote directory (idempotent path) |
| `personaalipan_upload` | write | Recursive folder upload; counts + bytes + rapid stats |
| `personaalipan_share_create` | write | Private, permanent share with 4-char code |

There is deliberately **no delete/move/rename/overwrite tool** in v1. Upload uses
`check_name_mode=auto_rename` and never overwrites; it does not move files to the
recycle bin.

## Login and token storage

- `login_start` calls the official passport QR endpoints directly and renders
  `codeContent` to a local PNG (`0600`).
- `login_poll` polls the official query endpoint. On `CONFIRMED` it decodes
  `bizExt` (`pds_login_result`, UTF-8 with GB18030 fallback) and stores the
  official tokens in `official-token.json` (`0600`) under the data directory.
- The web client refreshes via `POST https://api.aliyundrive.com/token/refresh`
  when the access token is near expiry, with one retry on token-expired errors.
- Tokens never appear in tool results or audit records. Audit stores metadata,
  argv shape, output byte count and SHA-256 only.
- Share extraction codes are returned in create/list results only; they are
  never written to the JSONL audit log.

## Upload

`create_with_proof` (with SHA-1 of the first 1 MiB as `pre_hash`) → PUT each
8 MiB part to the signed URL → `complete`. Rapid upload is honored when the
server reports `rapid_upload`. Recursive directory upload recreates subdirectories
and preserves relative structure; per-file failures are collected rather than
aborting the whole tree.

## Configuration

Only `require_confirmation` (default `true`) is shipped. Write tools use the
connector actions/approval-card flow; disabling cards still records every call.

## Development

```sh
go test -run 'TestNative|TestUpload|TestOfficial|TestShare|TestToken|TestMask|TestTools' .
gofmt -l .
go vet .
python3 -I scripts/manifest.py check
python3 -I scripts/check-layout.py
python3 -I scripts/test-icons.py
python3 -I scripts/catalog_l10n.py check
python3 -I scripts/check-docs.py
scripts/package.sh persona-alipan
```

Full repository tests and `scripts/ci.sh` are left to CI.

## License / attribution

Extension code is MIT as part of `nwverse/persona-extensions`. The web protocol
implementation was informed by the Apache-2.0 projects
[`ImYrS/aliyundrive-qr-login`](https://github.com/ImYrS/aliyundrive-qr-login)
and [`chyroc/go-aliyundrive`](https://github.com/chyroc/go-aliyundrive); no code
was copied, and their licenses are respected. The icon is an original flat
geometric cloud/upload drawing; it is not the mark of Alibaba or Alipan.
