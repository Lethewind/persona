# Node repository adapters

This guide serves operators who connect a code host to Persona and developers who write its adapter.

A repository adapter is a short-lived command on a computer running a Persona Node. It can reuse the Node service
account's sign-in to the code host. The Hub sees the adapter's registration and repository answers. The executable,
its arguments and the code host credentials stay on the computer. The existing repository APIs, delivery gate,
background review polling and Web Git panel use the same protocol. The integration adds zero MCP tools.

The Manager routes a host to an online Node adapter or an installed repository provider. Computers advertising the
same adapter ID form one provider named `node:<id>`. The Manager prefers the caller's computer, then the task's
computer, then eligible online computers in machine ID order. It matches the address against the computer's
registered hosts. A disconnected computer stops receiving calls. Saved links remain visible, and polling keeps the
last successful observation while a source is unavailable.

The Git panel reads the branch's tracked remote and then `origin`. A matching adapter with `pr_status` runs on the
computer that holds the checkout. The panel gets its PR by branch name and, with `pr_read`, the first page of up to
30 unresolved comments. The regular GitHub path uses `gh`. Adapter reads also work with `gh` absent. To create or
merge a PR on an adapter-backed host, use that host's own tools.

## Configure the Node

The Node reads its configuration at startup. Set `PERSONA_REPO_ADAPTER_CONFIG` to an absolute file path in the
Node service environment to override the default. Otherwise it looks for `~/.persona/repo-adapters.json`, or
`repo-adapters.json` under the Node's configured `PERSONA_HOME`. A missing default file or an empty adapter list
leaves adapters disabled. An invalid file or entry rejects the entire registration and leaves the Node running.
Restart the resident Node after editing the file. See [Persona Link](link.md) for the service names.

| Field | Meaning |
| --- | --- |
| `version` | Configuration format, currently `1`. |
| `adapters` | Array of local adapter registrations. |
| `id` | Unique, stable identifier of 1–32 characters. Use lowercase letters, digits, underscores and hyphens, starting with a letter or digit. |
| `name` | Single-line display name of 1–80 characters, such as `Acme Code`. |
| `hosts` | 1–16 exact lowercase DNS hostnames per entry. Use bare names with no ports, wildcards or IP addresses. A hostname can appear in one local registration. See the reserved hosts below. |
| `command` | Fixed argument array with 1–32 entries. Start with the absolute path to an existing trusted executable. The remaining entries are fixed arguments. |
| `timeout_seconds` | Optional timeout for each invocation. Omit it or use `0` for 10 seconds. An explicit timeout can be 1–15 seconds. |
| `capabilities` | Optional array of unique capability names. Advertise `pr_status` for `pr.get` and `pr_read` for `pr.comments`. |
| `link_kinds` | Optional display labels. Each object has a unique `kind` of `pull_request` or `issue` and a single-line `label` of 1–24 characters. |

### File and process limits

- Registration uses Unix file ownership and permission checks. The config must be a regular file owned by the
  Node account or root, with a maximum size of 64 KiB. It cannot be a symlink, group writable or world writable.
  The Node checks the opened file against the path and compares file metadata before and after reading.
- Use a trusted executable and directories owned by the Node account or root. Group or world writable paths are
  rejected, with an exception for a root-owned sticky ancestor directory. The executable's own directory cannot
  be world writable. The Node rechecks the executable when it runs it.
- Adapters cannot claim `github.com`, `www.github.com`, `api.github.com`, `ssh.github.com`, `gitlab.com` or
  `altssh.gitlab.com`.
- The Node starts the configured argument array directly, with the config directory as the working directory.
  It passes request data on stdin and invokes no shell. The child runs as the Node account. Forward fixed arguments
  and keep platform sign-in in the account's credential store.
- The Node bounds stdout at 512 KiB and cleans up the child process group when the call finishes or is canceled.
  The caller can have a shorter deadline than the configured timeout. Keep stdout for the JSON reply and use
  stderr for local diagnostics. The Node omits stderr from the response.

## Version 1 JSON protocol

The adapter receives one UTF-8 JSON object on stdin, followed by a newline. It writes one JSON object on stdout
and exits with status zero for both success and structured application errors.

```json
{"version":1,"op":"repo.get","params":{"url":"https://code.example.com/team/app","check":false}}
```

```json
{"ok":true,"data":{"instance_url":"https://code.example.com","path":"team/app","canonical_url":"https://code.example.com/team/app"}}
```

```json
{"ok":false,"error":{"code":"not_signed_in","message":"Sign in on the computer that reads this repository."}}
```

Every operation with a `repo` parameter takes the normalized identity:

```json
{
  "provider": "node:acme-code",
  "instance_url": "https://code.example.com",
  "path": "team/app",
  "canonical_url": "https://code.example.com/team/app"
}
```

Use a canonical HTTPS instance URL on a registered host, a slash-separated repository path, and a canonical URL
equal to the instance URL followed by `/` and the path. A canonical issue or review link sits beneath that
repository URL and has no query or fragment. The Node and Manager validate returned identities and links.
Link and review numbers are positive decimal strings without leading zeros. Use RFC 3339 UTC for timestamps.

### Operations

| Operation | Capability | Parameters and result |
| --- | --- | --- |
| `repo.get` | Always | Takes `url` and `check`. Normalize a repository URL, clone remote or issue/PR link to its repository. With `check: true`, also verify repository access using the local sign-in. Return `instance_url`, `path`, and `canonical_url`. Optional fields are `clone_url`, `display_name`, `default_branch`, `head_sha`, `visibility` and `archived`. A clone URL must be credential-free and use a registered host. |
| `link.resolve` | Always | Takes `repo` and either a plain `url` or `kind` and `number`. Return `kind` (`issue` or `pull_request`), `number`, `canonical_url`, optional `title`, and `state` when available. Valid states are `open`, `closed` and `merged`. The delivery gate and poller use this state when the serving adapter has no `pr_status`. |
| `pr.get` | `pr_status` | Takes `repo` and selectors `url`, `number` or `head_ref`. Support each form and return the PR that matches the supplied selectors. The panel sends the current branch as `head_ref`. Delivery reads use the canonical PR URL and number from `link.resolve`. Return the metadata described below. |
| `pr.comments` | `pr_read` | Takes `repo`, `number`, and optional `unresolved_only`, `limit` and `cursor`. Return `items` as an array, even when empty, and optionally `next_cursor` for more. Respect the unresolved filter and the requested page size. |

A `pr.get` answer carries `number`, `canonical_url` and `state` (`open`, `closed` or `merged`). Supply details
when available:

- `title`, `body` and `truncated`. The body is limited to 4 KiB of UTF-8. Set `truncated` when shortening it.
- `draft`, `author`, `viewer_is_author`, `head_ref`, `head_sha`, `base_ref`, `merge_commit`, `updated_at` and
  `merged_at`. If queried by `head_ref`, return that head in the result. Supply the merge commit and merge time for
  merged PRs when known.
- `mergeable` (`mergeable`, `conflicting` or `unknown`), `review_state` (`approved`, `changes_requested`,
  `required` or `pending`) and `ci_state` (`none`, `pending`, `success` or `failure`).
- `ci_checks` is an array of checks with `name`, `status` (`pending`, `success`, `failure` or `skipped`) and an
  optional `url`. Supply individual checks to show them in the Git panel. Optional `stats` has `additions`,
  `deletions`, `files_changed` and `comments_count`.

A comment item has `id`, `kind` (`comment`, `review` or `review_inline`), `author`, `body`, `truncated` and
optional `path`, `line`, `resolved` (`resolved` or `unresolved`), `created_at` and `url`. Limit each body to
2 KiB of UTF-8 and mark truncation. The protocol sends flat entries. Each unresolved item appears as an entry
in the panel, with a file and line when the host supplies them.

### Reserved operations

The following names are reserved for additional operations. The integrations in this guide need only the four
operations above.

| Capability | Reserved operation names |
| --- | --- |
| `pr_read` | `pr.list` |
| `branches` | `branch.list`, `branch.get` |
| `commits` | `commit.list`, `commit.get` |
| `issues` | `issue.list`, `issue.get`, `issue.comments` |
| `files` | `tree.list`, `file.get` |
| `worktree` | `worktree.prepare` |

### Error codes

Use a short, single-line message that an operator can act on. Keep credentials, local paths and raw CLI output out of it.

| Code | Meaning |
| --- | --- |
| `not_found` | The repository, link or review does not exist or is hidden from the current account. For the panel's branch lookup, it means there is no PR for that branch. |
| `not_signed_in` | The Node's local CLI session is missing or expired. |
| `refused` | The local account lacks permission or the adapter's policy denies the address or operation. |
| `unsupported` | The adapter does not implement the requested operation. |
| `invalid_params` | The request is missing required fields or a selector is malformed. |
| `failed` | The host or command could not provide an answer. The Node also uses this for process failures, timeouts, output limits and invalid replies. |

## Try a sample adapter

The example `acme-cli` below serves synthetic data for one repo. Use it to test registration and protocol locally.
For a real host, replace the fixture lookups with calls to the authenticated CLI or SDK on the Node. For
`repo.get` with `check: true`, require a successful access check before replying. Translate platform auth failures
into the structured codes above.

Save this configuration in the Node's adapter config file. Save the Python script as `acme-cli` at the configured
path, or change `command` to the absolute path of your copy. Make it executable, for example `chmod 0755 acme-cli`.

```json
{
  "version": 1,
  "adapters": [
    {
      "id": "acme-code",
      "name": "Acme Code",
      "hosts": ["code.example.com"],
      "command": ["/usr/local/bin/acme-cli"],
      "timeout_seconds": 10,
      "capabilities": ["pr_status", "pr_read"],
      "link_kinds": [
        {"kind": "pull_request", "label": "MR"},
        {"kind": "issue", "label": "Issue"}
      ]
    }
  ]
}
```

```python
#!/usr/bin/env python3
import json
import sys

INSTANCE = "https://code.example.com"
REPO_PATH = "team/app"
ROOT = f"{INSTANCE}/{REPO_PATH}"
CLONE = f"git@code.example.com:{REPO_PATH}.git"
REPO = {"provider": "node:acme-code", "instance_url": INSTANCE, "path": REPO_PATH, "canonical_url": ROOT}
MR = f"{ROOT}/reviews/12"
ISSUE = f"{ROOT}/issues/7"
HEAD = "fix/check-app"
HEAD_SHA = "0123456789abcdef0123456789abcdef01234567"
TIMESTAMP = "2026-12-04T06:30:00Z"
LINKS = {
    MR: dict(kind="pull_request", number="12", canonical_url=MR, title="Check the app", state="open"),
    ISSUE: dict(kind="issue", number="7", canonical_url=ISSUE, title="Handle empty input", state="open"),
}


class AdapterError(Exception):
    def __init__(self, code, message):
        self.code = code
        super().__init__(message)


def dispatch(op, params):
    if op == "repo.get":
        if type(params.get("check")) is not bool or not isinstance(params.get("url"), str):
            raise AdapterError("invalid_params", "Provide a repository address and a check flag.")
        addresses = (ROOT, ROOT + ".git", CLONE, f"ssh://git@code.example.com/{REPO_PATH}.git", MR, ISSUE)
        if params["url"] not in addresses:
            raise AdapterError("not_found", "That address is outside the example repository.")
        return {"instance_url": INSTANCE, "path": REPO_PATH, "canonical_url": ROOT,
                "clone_url": CLONE, "display_name": "Team App", "default_branch": "main",
                "head_sha": HEAD_SHA, "visibility": "private", "archived": False}

    if op not in ("link.resolve", "pr.get", "pr.comments"):
        raise AdapterError("unsupported", "This adapter does not support that operation.")
    if params.get("repo") != REPO:
        raise AdapterError("refused", "Use the example repository identity.")

    if op == "link.resolve":
        if "url" in params:
            matches = (link for url, link in LINKS.items() if params["url"] == url)
        elif "kind" in params and "number" in params:
            matches = (link for link in LINKS.values()
                       if (link["kind"], link["number"]) == (params["kind"], params["number"]))
        else:
            raise AdapterError("invalid_params", "Provide a URL, or a kind and number.")
        match = next(matches, None)
        if match is None:
            raise AdapterError("not_found", "No matching link was found.")
        return match

    if op == "pr.get":
        selectors = {"url": MR, "number": "12", "head_ref": HEAD}
        supplied = selectors.keys() & params.keys()
        if not supplied:
            raise AdapterError("invalid_params", "Provide a URL, number or head branch.")
        if any(params[key] != selectors[key] for key in supplied):
            raise AdapterError("not_found", "No matching review was found.")
        return {
            "number": "12", "canonical_url": MR, "title": "Check the app", "body": "Handle empty input.",
            "truncated": False, "state": "open", "draft": False, "author": "alice", "viewer_is_author": True,
            "head_ref": HEAD, "head_sha": HEAD_SHA, "base_ref": "main", "mergeable": "mergeable",
            "review_state": "required", "ci_state": "success", "updated_at": TIMESTAMP,
            "ci_checks": [{"name": "unit-test", "status": "success", "url": "https://ci.example.com/run/1"}],
        }

    if "number" not in params:
        raise AdapterError("invalid_params", "Provide a review number.")
    if params["number"] != "12":
        raise AdapterError("not_found", "No matching review was found.")
    limit = params.get("limit", 30)
    if type(limit) is not int or limit < 1 or params.get("cursor") not in (None, ""):
        raise AdapterError("invalid_params", "Use a positive limit and omit the cursor for this fixture.")
    return {"items": [{
        "id": "1", "kind": "review_inline", "author": "alice", "body": "Add a test for empty input.",
        "truncated": False, "path": "src/app.go", "line": 7, "resolved": "unresolved",
        "created_at": TIMESTAMP, "url": f"{MR}#discussion-1",
    }]}


def main():
    try:
        request = json.load(sys.stdin)
        if not isinstance(request, dict) or type(request.get("version")) is not int or request["version"] != 1:
            raise AdapterError("invalid_params", "Use protocol version 1.")
        op, params = request.get("op"), request.get("params")
        if not isinstance(op, str) or not isinstance(params, dict):
            raise AdapterError("invalid_params", "Provide an operation and a params object.")
        reply = {"ok": True, "data": dispatch(op, params)}
    except AdapterError as exc:
        reply = {"ok": False, "error": {"code": exc.code, "message": str(exc)}}
    except (json.JSONDecodeError, UnicodeError):
        reply = {"ok": False, "error": {"code": "invalid_params", "message": "Send one UTF-8 JSON request."}}
    print(json.dumps(reply))


if __name__ == "__main__":
    main()
```

Run this check as the Node service account before restarting the service:

```sh
printf '%s\n' '{"version":1,"op":"repo.get","params":{"url":"https://code.example.com/team/app","check":true}}' |
  /usr/local/bin/acme-cli
```

After restart and reconnection, check that the repository source is listed as `node:acme-code`. Open the Git panel
on a local checkout whose tracked remote or origin names `team/app` at `code.example.com`, on branch `fix/check-app`.
The sample reply shows review 12, a passing `unit-test` check and one unresolved comment. Link the sample review
as task delivery to exercise polling and the merge gate.

## Delivery gate verifiers

The review-time delivery evidence check can ask a Node for a gate result bound to an exact commit. This is separate
from code-host adapters because the gate network may be reachable from the computer that runs the Node but not from
the Hub. It is opt-in: without a configured verifier, the gate check is reported as `unverified`.

Set `PERSONA_DELIVERY_VERIFIER_CONFIG` in the Node service environment to an absolute trusted JSON file and restart
the Node. The file uses the same ownership, permission, regular-file and executable checks as the repository adapter
configuration. The Hub never sends an executable or arguments; it sends only the repository and commit.

```json
{
  "version": 1,
  "verifiers": [
    {
      "repository": "team/app",
      "command": ["/usr/local/bin/delivery-gate-status"],
      "timeout_seconds": 15
    }
  ]
}
```

`repository` is `owner/name`, `host/owner/name`, or a canonical HTTP(S) repository URL. A path entry also matches a
host-qualified request. `timeout_seconds` defaults to 15 and may be 1–20, within the manager's bounded node-call budget.

The fixed command receives one JSON object on stdin:

```json
{"version":1,"repository":"team/app","commit":"0123456789abcdef0123456789abcdef01234567"}
```

It must exit zero and write one JSON object on stdout:

```json
{
  "state": "passed",
  "summary": "All required groups passed for this commit.",
  "output": "exit=0",
  "url": "https://ci.example.com/runs/123"
}
```

`state` is `passed`, `failed`, `pending` or `unknown`. `summary` is one short line; `output` is an optional excerpt,
clipped by the Node and again by the manager and always treated as untrusted text. A nonzero exit, timeout, invalid
response or unavailable executable is an observation failure and becomes `unverified`, not `failed` and not a pass.

The same Node RPC set includes `delivery.commit_exists`, which needs no verifier configuration. It resolves a claimed
7–40 character SHA in the Agent's task checkout with local Git and returns the full SHA and current HEAD when
available. An old Node answers both methods as unknown; the manager records `unverified` and continues the review.

When `delivery.commit_exists` cannot use the task checkout, its error code says why: `checkout_not_absolute` (the
path is relative), `no_folder` (the folder is not there or cannot be resolved), `checkout_off_limits` (the folder or
its repository root is off limits to the Node) or `not_git` (not a readable Git repository; this includes Git refusing
a repository that another account owns). The commit check reports them as the `unverified` reasons
`checkout_not_absolute`, `checkout_missing`, `checkout_off_limits` and `checkout_not_git`. A Node from before these
codes answers each of them `invalid_params`, which the commit check reports as `commit_unavailable`.

## Troubleshoot

- **Source is missing.** Restart the resident Node after changes, confirm the computer is online, and check
  which config path the Node service sees. On Linux and macOS, `persona-link node status` shows the service state.
- **Configuration was rejected.** Look for `repository adapter configuration rejected` in the Node log. Check the
  file owner, every parent directory and the executable. A user-owned config commonly uses mode `0600` and a
  user-owned executable uses `0755`. Check for duplicate or reserved hosts and unknown fields.
- **`not_signed_in`.** Sign in to the code host on the Node as the account that runs the service. Check that a
  noninteractive invocation can read the repo under that account's environment, then retry.
- **Review or comments are missing.** Check the tracked remote and branch, the registered host, and the advertised
  `pr_status` and `pr_read` capabilities. A status-only adapter can still supply checks. Inspect the JSON reply
  with the same request selectors if a result is missing or invalid.
- **A reply fails or times out.** Run the same request locally and inspect its exit status, stdout and stderr.
  Keep the request within the deadline and return a single compact result or structured error.
