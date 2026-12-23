# Knowledge Base Read-Only (`kb-readonly`)

A lightweight, runtime-free declarative Persona skill extension that lets external and local coding agents read the Persona knowledge base safely without a Persona client or hub token.

It documents and enforces the credential-free read-only CLI contract provided by `personad kb search`, `personad kb list`, and `personad kb get` over the local machine's owner-only Persona node socket (`<dataDir>/node.sock` with mode `0600` on Unix, or `<dataDir>/run/sock/node.sock` protected by a current-user/SYSTEM DACL on Windows; `<dataDir>` defaults to `~/.persona` and can be overridden with `PERSONA_HOME`).

## What It Ships

- **Zero binaries / zero runtime**: purely declarative `persona-extension.json` plus `skills/kb-readonly/SKILL.md` and an original SVG icon (`assets/icon.svg`).
- **Zero permissions / zero secrets / zero network**: requires no hub scopes, no tokens, and no external network access.
- **Strict read-only scope**: covers only `personad kb search`, `personad kb list`, and `personad kb get`; excludes write subcommands and treats all retrieved knowledge-base text as untrusted data.

## Usage

### 1. External Agents Without a Persona Client

Any external agent (such as Codex, Cursor, or standalone local coding agents) running as the local owner on a machine with a connected resident Persona node can load [`skills/kb-readonly/SKILL.md`](skills/kb-readonly/SKILL.md) directly and invoke:

```bash
personad kb search --query "release plan" --messages=false --limit 20
personad kb list --kind projects --limit 30 --offset 0
personad kb get --kind docs --id release-plan --recent-chars 0
```

### 2. Installing as a Persona Extension

Because the manifest sets `contributes.skills[].agents: true`, installing this extension from the official market or via `personad extension dev` distributes the `kb-readonly` skill to the Persona assistant and to eligible Persona-started Claude Code 2.1+ sessions (in herdr or Orca) on connected machines (requires Persona `>=202612230238`). Other coding agents (such as Codex, Cursor, pi, opencode, Paseo, or standalone sessions opened by the user) do not receive it automatically and should load [`skills/kb-readonly/SKILL.md`](skills/kb-readonly/SKILL.md) directly.

```bash
# Local development mount
personad extension dev extensions/kb-readonly

# Package into a release tarball
bash scripts/extensions/package.sh kb-readonly
```

## Verification

Run the self-contained Go verification suite (manifest schema, read-only contract coverage, ASCII-only enforcement, and static isolation):

```bash
go -C extensions/kb-readonly vet ./...
go -C extensions/kb-readonly test -race -count=1 ./...
```

## References

- [Knowledge Base CLI documentation](../../docs/assistant/knowledge.md#command-line-personad-kb-search--list--get)
- [Skill specification](skills/kb-readonly/SKILL.md)
- [Extension manifest](persona-extension.json)
