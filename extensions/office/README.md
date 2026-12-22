# Office files (Office 文件)

[简体中文](README.zh-CN.md) · [Extension development](../../docs/development.md) · [Installation](../../docs/installation.md)

Word, PowerPoint and Excel files from Markdown, JSON and CSV, and a look at what an Office file holds, on the computer where the work happens: no Office, Python or Node needed there. This is the official package of the generator behind `personad office` and the hub's built-in `persona-office` skill (nwverse/persona#16265): the same skill name, the same instructions and the same program, which the skill now carries itself instead of calling `personad`.

| Extension point | Contribution | Behavior |
| --- | --- | --- |
| `skills` | `persona-office` | The skill (`skills/persona-office/SKILL.md`) and its program `office`, one build per platform; `agents: true`. |

## Who gets it

- **The assistant**, on the computer that runs it.
- **The Claude Code Agents Persona starts on every computer** (`skills[].agents`): each node writes the skill into the plugin it loads for those Agents.
- Not Codex, nor the other runtimes: Persona has no per-session skills directory for them yet. Sessions you open yourself are not touched either; nothing is written into your own Claude Code or Codex skills directories.

## Requirements

- A Persona hub with nwverse/persona#20936, build `202612021428` or later (`engines.persona`); an older hub does not offer the package.
- **Installed from the official market**, the package's skill takes the built-in `persona-office`'s place for the assistant and the Agents, and its program runs without an approval card, but only at the exact path the node wrote it to and only while that copy still matches the digest the hub granted (`Bash(<skill>/bin/office *)`, the program run directly with no shell in between). A changed, moved or linked copy asks like any other command.
- **Installed from anywhere else** (a local upload, a private market) or under `personad extension dev`, the package is not granted: the built-in skill keeps the name `persona-office`, and this package's skill stays out (the name is reserved).
- Switching the package or its skill off, or uninstalling it, ends the grant, and the built-in comes back on the next sync. `personad office` stays in the hub during the cutover, so the built-in keeps working wherever the grant has not reached.
- Existing hubs do not install the package by themselves; install it from the market.

## Commands

The program is `<skill dir>/bin/office` (`bin/office.exe` on Windows; write the path with forward slashes there, `C:/…`, since Git Bash eats backslashes), with the same commands and flags as `personad office`:

| Command | What it does |
| --- | --- |
| `office docx <file.md> [-o out.docx] [--title T]` | Word document, A4 |
| `office pptx <file.md> [-o out.pptx] [--title T]` | 16:9 presentation |
| `office xlsx <file.json\|file.csv> [-o out.xlsx]` | Excel workbook; formulas are computed into the file so previews show them |
| `office check <file.docx\|.xlsx\|.pptx>` | Reads the structure back: title, sheets, slide titles, tables, formula counts |

Without `-o` the output goes next to the input. After writing it prints JSON with `file` (the absolute path), `bytes` and `check`. It never writes over its input, `-o` can only name a file of the same kind, and a failed write leaves the earlier file as it was. Exit codes: 0 success, 1 failure (one line on stderr), 2 bad usage. What the Markdown, JSON and CSV may contain is in `SKILL.md`.

## Size and platforms

Each build is about 4.5 MB. The package holds six (macOS, Linux and Windows, each on amd64 and arm64), and each computer gets only its own platform's, at `bin/office` in the skill. The Windows builds are cross-compiled and have not been run on Windows yet; if Claude Code does not match the Windows approval rule, the command shows an approval card like any other.

## Network and data

None. The program reads only the files it is given (and the images its Markdown names), writes only the output file, and makes no network request: a remote image is not downloaded, only its caption kept. The package has no secrets, no settings and no hub program (`runtime` is absent), so nothing of it runs on the hub.

## How the port is kept honest

The program is the hub's generator, unchanged. `internal/office` is the hub's `server/internal/modules/office/office` and `internal/lazyre` the hub's `server/internal/lazyre`, at the Persona commit in `port.json`, copied byte for byte except `check.go`'s import of `lazyre`, rewritten to this module's copy. `port.json` lists every copied file, their tests come along unchanged, and a parity test over the fixtures in `testdata/parity` holds the program to `personad office` at that commit.

## Development

```sh
go -C extensions/office test -race ./...
scripts/package.sh office
```
