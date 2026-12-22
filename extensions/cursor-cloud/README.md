# Cursor Cloud Agents

Launch and follow [Cursor](https://cursor.com) cloud agents from Persona: the assistant, the
**Cursor 云端代理** page and an Overview card. A cloud agent clones a GitHub repository on
Cursor's machines, works on a task (code changes, fixes, translation and i18n work) and can
push a branch and open a pull request when it is done.

This Go extension uses the public [Cloud Agents API v1](https://cursor.com/docs/cloud-agent/api/endpoints)
([OpenAPI](https://cursor.com/docs/cloud-agents-openapi.yaml)) at `https://api.cursor.com` and the Persona SDK.
v1 separates a durable agent (`ACTIVE` or `ARCHIVED`) from its runs: each prompt creates a run, and execution
status, the final reply, pushed branches and PRs live on the run. See the [guide](../../docs/extensions/cursor-cloud.md)
for tools, settings, safety boundaries and verification.

## Set up

The settings page shows a four-step setup guide (`setup_guide`) with direct links:

1. Create a user API key in the [Cursor dashboard](https://cursor.com/dashboard?tab=integrations) under
   **API Keys** (a fine-grained key needs the Cloud Agents API permission and the repositories to work on), or use a
   team service account key. It is shown once.
2. In the same dashboard, connect GitHub and grant access to the repositories the agents should work on.
3. Paste the key into **Settings › Extensions › Cursor Cloud Agents › Connection › Cursor API Key** and save.
   Keep it out of chat and tool arguments.
4. Optionally set the default model, base branch, automatic pull request, or a proxy (under **Advanced**).

Saving runs a `settings.check` first: a new key, or a new proxy for the saved key, is tried with one read-only
`GET /v1/me` (8-second timeout), and the hub saves nothing when Cursor refuses the key (401: invalid or revoked;
403: a fine-grained key without Cloud Agents API access, or a plan or feature that is not enabled), the proxy is
malformed or unreachable, or the request times out. Changing only the other settings never calls Cursor. Until a
key is saved, the page and the Overview card show the same steps with links to the dashboard and the
[API docs](https://cursor.com/docs/cloud-agent/api/endpoints), and the connector status carries a `guide`.

The key reaches the program through the hub's encrypted extension-secret flow and is sent
only as `Authorization: Bearer <key>` to `https://api.cursor.com`. Redirects are refused, and the key (also in its
Bearer and Basic forms) and proxy credentials are scrubbed from errors, status and page text.

## Verify

```sh
go -C extensions/cursor-cloud test -race -count=1 ./...
python3 scripts/manifest.py check
bash scripts/package.sh cursor-cloud
personad extension test extensions/cursor-cloud
```

Tests run against an `httptest` fake of the v1 API, including its run event stream, with synthetic fixtures only.
