# Realtime voice (实时语音)

[简体中文](README.zh-CN.md) · [Extension development](../../docs/development.md) · [Installation](../../docs/installation.md)

Full-duplex voice conversations with Persona in the apps, with an optional live talking-head avatar, and meeting transcription on the hub, over **your own GPT-Live-compatible realtime service**. This is the official package of the hub's former built-in `voice` extension (`personad voice`, the hub's `server/internal/modules/voice`): the same id, contributions, secrets and settings, as a program built with the official Go SDK. It needs a hub at build `202612101205` or later (`engines.persona`): such a hub hands an existing form-configured built-in `voice` over to this package in place, gives the package the scoped hub access and the `agent.changed` event it runs on (nwverse/persona#17859, #17856, #17894), and knows the `style.read` scope (nwverse/persona#28422).

Version 1.1.7 is the module as nwverse/persona records it for the package (`server/internal/modules/voice/official_package.json` at `port.json`'s `source`): a hub whose own voice code is newer than an installed package runs its built-in in the package's place until the package catches up (docs/assistant/voice.md, "The official package and this module").

**A hub whose built-in stands in for an older package is offered 1.1.7.** The guard that keeps a hub on the built-in (a call archive computer, hub.json's upstreams, a quota gateway's or Volcengine Speech's upstream: items 4 and 5 below) applies only to the hand-off from the built-in to the package. A hub that already has an older voice package installed, with its built-in running in that package's place, gets 1.1.7 as an ordinary upgrade, with no such check: from 1.0.1 it asks for the owner's consent (Permissions, below); from 1.1.1, which asks for the same as 1.1.7, the hub upgrades it by itself. Once upgraded, this package's own program runs from then on, with everything it lacks: the call archive is no longer written, the gateway, Volcengine and hub.json upstreams are gone (a call or meeting bot that used them has no upstream), calls are not listed among the calls going on now on the owner's devices, conversations in a space cannot be called, and private cards are neither announced nor answered by voice. To stay on the built-in, do not confirm an upgrade from 1.0.1; or, where the package took over from the built-in, roll back to the built-in on the extension's page (Roll back, whose target there is the built-in): the built-in is not upgraded by itself, and moving to the package again is the owner's choice in the hand-off, where the guard applies. After an upgrade, Roll back returns to the previous package version, which the built-in stands in for again; going back to 1.0.1, clear every `avatar_*` setting first, since that version does not know them and would need setup instead of running.

| Extension point | Contribution | Behavior |
| --- | --- | --- |
| `voice` | `voice` | The apps' calls: `GET /ws` (the call wire, protocol 1 and 2), `GET /info` (its features: target, runs, asks, resume, suspend, speak, meeting, meeting_duplex, dictation…), `GET /models`, `GET /voices`, `POST /speak`, and `GET /avatar/ws` (a call's avatar video, when the call negotiated one). |
| `transcription` | `gpt-live` | Meeting transcription jobs on the hub (`GET /transcription/gpt-live/ws`, `…/info`), live and replay. |
| `events` | `runs` | Subscribes to `agent.changed`: a content-free "this conversation changed, or its turn ended" that wakes a call's runs at once. |

The apps pick the running `voice` extension by kind, so no client changes.

## Setup

1. Have a GPT-Live-compatible realtime endpoint (`wss://<host>/v1/live`; the `codex` and OpenAI `realtime` dialects work too) and its API key.
2. Install the extension, set **服务地址** (the address) and paste the key into **API Key**. The key is a required secret: until it is saved the hub shows the extension as needing setup and does not start it.
3. Optionally set a streaming TTS endpoint (`tts_url`, OpenAI-compatible `…/v1/audio/speech`) and its own key (`tts_key`).
4. Optionally the live avatar (docs/assistant/voice.md, "Avatar"): the avatar service's start endpoint (`avatar_url`, a LiveKit avatar participant service; `avatar_dialect` `generic`), its optional key (`avatar_key`), the LiveKit server (`avatar_room_url`, `ws://` or `wss://`) with its API key and secret (`avatar_room_api_key`, `avatar_room_api_secret`), and optionally `avatar_id` and `avatar_video` (`720@25` by default). The avatar is on when `avatar_url`, `avatar_room_url` and both LiveKit secrets are set; without them, or for an app that does not ask for it, a call is as before. The extension joins the room over WebRTC, so it cannot run in the sandbox for the avatar, and a remote avatar service must reach the LiveKit server too.

Each key goes only to its own address: `key` to `url`, `tts_key` to `tts_url`, `avatar_key` to `avatar_url`. The LiveKit API key and secret never leave the machine: they sign each call's room tokens there.

## Permissions

No full hub token (`hub_api`). The program asks for six named scopes and nothing more:

| Scope | What for |
| --- | --- |
| `kb.read` | `search_knowledge` (`GET /api/v1/kb-search`) |
| `agents.read` | the bound conversation, its transcript, cards and the triage switches; the `agent.changed` event |
| `agents.control` | sending a delegated task, answering a card, Stop |
| `machines.read` | the computer's name and whether it is online |
| `assistant.ask` | the main conversation (where it runs, starting one) |
| `style.read` | the tone card a call speaks with and the assistant's name (`GET /api/v1/style/resolve`, read only) |

Outbound network: the manifest lists only the addresses you write in `url`, `tts_url`, `avatar_url` and `avatar_room_url` (`config:<field>:http`: `ws://` and `http://` allowed for a service on your own network). These entries are enforced only when the extension runs sandboxed, where the hub's egress proxy is its only way out; with the sandbox off (as the avatar needs) nothing holds it to them. The avatar's media goes over WebRTC to the LiveKit server, which the sandbox's egress proxy does not carry.

Version 1.1.7 asks for exactly what 1.1.1 asks for, so an upgrade from 1.1.1 needs no new consent. 1.1.1 asked for more than 1.0.1 (`style.read` and the two avatar addresses), so an upgrade from 1.0.1 needs the owner's consent again. Since 1.1.1 there are also three new secrets, all optional and empty until the owner fills them in: `avatar_key`, `avatar_room_api_key` and `avatar_room_api_secret` (Setup, step 4).

## Differences from the built-in

The package runs on an extension's token, so it sees what every extension sees:

1. Conversations in a space (such as the health space) cannot be called, and private cards are neither announced nor answered by voice.
2. What a call says to the main conversation no longer counts as your own input for recovering a reply that went missing.
3. When a turn arrives from elsewhere, only the built-in Lark bot is named; any other channel is "another channel" (the hub's channel list is not open to extensions).
4. **No call archive.** No extension scope writes a computer's files yet, so `archive_machine` and `archive_dir` stay in the form (marked as not written by this package) so an upgrade and a rollback keep them; a hub whose built-in has an archive computer set is not offered the hand-off from the built-in and keeps it (not so a hub whose built-in stands in for an older package, above).
5. Only the settings form configures it: hub.json's upstreams, `ssh`, `key_file`, `key_command`, the `fake` dialect, a quota gateway's upstream and Volcengine Speech's realtime dialogue stay with the built-in (a hub with any of them is not offered the hand-off from the built-in; one whose built-in stands in for an older package is offered 1.1.7 all the same, above). The `volc` dialect's code is ported as it is, but nothing in the package supplies its upstream.
6. A meeting call checks its room by the session row (`origin` `meeting`, `origin_ref` the recording); a room whose meeting ended (`409 meeting_ended`) ends the call as "not a meeting's room".
7. Changes reach a call through `agent.changed`, with the built-in's 5-second look kept as the fallback; a conversation on another manager's computer is followed by the look alone.
8. The owner's language is the one the hub gave at start (`initialize`'s locale); the settings form is Chinese (the manifest's own text, shown for Simplified Chinese), with every setting and secret also in English and Japanese (`l10n/`), in the built-in's words.
9. Missing key: the package shows "needs setup" and does not start; the built-in ran and said so in `/info`.
10. A call is not listed among the calls going on now on the owner's devices (the assistant's live-calls registry, nwverse/persona#21362): no extension scope opens it, so another device neither shows the call nor ends it.
11. **Shared meeting materials only from the meeting bot.** A continuous meeting call knows the documents, links and images shared in the meeting only from what the meeting bot sends on the call (`meeting_context`). The built-in also reads them from the hub (`GET /api/v1/recordings/{id}/artifacts`) when the call starts and for each new upstream session; no extension scope opens that route, so the package asks for none.

## How the port is kept honest

The program is the built-in's code. `tools/portcheck/check.sh` checks it against the persona revision in `port.json`: 87 files are the hub's as they are (imports rewritten), the minimal copies of the hub's private packages (`internal/{channel,transcript,compat,nodeproto,prompts,i18n,lazyre,assistantwire,wireids}`) are its declarations byte for byte, `internal/hubapi` is the hub's `proto` types cut down to the fields read (checked to be exactly that), the templates and catalogs are copied byte for byte, every other file is listed with what changed and why, and `persona-extension.json`'s version is exactly the one the revision's `official_package.json` records. `tools/portcheck/extract.sh` regenerates the copies; `tools/portcheck/hub-fixtures.sh` regenerates `testdata/hub`, the hub's own encoding of the types read, which `TestHubTypesDecodeHubFixtures` decodes.

## Development

```sh
go -C extensions/voice test -race ./...
extensions/voice/tools/portcheck/check.sh   # fetches persona at port.json's revision, or pass a checkout
scripts/package.sh voice
```
