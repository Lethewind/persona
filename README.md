<div align="center">

# Persona

**Your SuperAgent. One place for every task.**

English · [简体中文](README.zh-CN.md)

**Persona is an AI assistant you run on your own computer.** Ask what needs your attention today, review a draft or approve a plan from your phone.

[Try the demo](#get-started) · [Install Persona](docs/operations/getting-started.md) · [Video tour](#video-tour) · [Extensions](#extensions) · [Docs](docs/README.md)

</div>

## Video tour

https://github.com/user-attachments/assets/1c16db32-72e3-4d74-8cbf-1976d27b0b78

[HD video and subtitles](https://github.com/nwverse/persona/releases/tag/promo-v1) · [Persona Extensions video tour](https://github.com/nwverse/persona-extensions#video-tour) · Some screens show an earlier version.

## Features

- **[Assistant](docs/assistant/assistant.md)** can plan a trip or draft a reply.
- **[Inbox](docs/assistant/inbox.md)** brings messages and requests for approval together.
- **[Knowledge](docs/assistant/knowledge.md)** gives your assistant context from past conversations.
- **[Phone tools](docs/apple/phone-tools.md)** let you check your calendar and approve changes on your phone.
- **[Siri and Shortcuts](docs/apple/siri.md)** let you ask by voice.
- **[Live Activities](docs/apple/live-activity.md)** show progress on your Lock Screen.
- **[Chat apps](docs/extensions/channels.md)** like WeChat can connect to Persona through extensions.
- **[The Agents view](docs/integrations/runtimes.md)** lets you follow Claude Code and Codex sessions and answer questions from your phone.

## Get started

- **Try it on iPhone.** Install the [TestFlight beta](https://testflight.apple.com/join/vsjfy3hE) and tap **Explore demo** on the welcome screen. Replies are simulated. No server required.
- **Host Persona.** Run the [installer](https://personaside.com/#start) on an always-on computer. Follow the [setup guide](docs/operations/getting-started.md) to pair your phone by QR code, connect a computer and choose a model.
- **Source builds and Docker.** [Configuration](docs/operations/config.md) · [Deployment](docs/server/server.md) · [Docker](docs/operations/docker.md) · [Build for HarmonyOS 7](harmony/README.md)

## How it works

Your devices connect to your own Persona server (the hub), which stores your chats. Agents run on your computers. Keep pairing codes private and read the [network and security guide](docs/operations/network.md) before enabling remote access.

## Extensions

Open **Settings → Extensions → Extension Market** to install tools from [Persona Extensions](https://github.com/nwverse/persona-extensions). If the official market is missing, add `github:nwverse/persona-extensions`.

[Connect data sources](docs/extensions/connectors.md) · [Extension source](extensions/README.md) · [Build an extension](docs/extensions/extensions.md)

## Docs

[All guides](docs/README.md#docs-index) · [Architecture](docs/server/architecture.md) · [Protocol](docs/protocol/protocol.md) · [Contributing](CONTRIBUTING.md) · [Agent guide](CLAUDE.md)

<details>
<summary>Clients, Agents and engines</summary>

- **Clients:** [iPhone](docs/apple/ios.md) · [iPad](docs/apple/ios.md) · [Web](docs/web/web.md) · [Android](docs/android/android.md) · [Apple Watch](docs/apple/ios.md) · [Vision Pro](docs/apple/vision.md) · [Mac](docs/desktop/desktop.md) · [CarPlay voice](docs/apple/carplay.md)
- **Agents:** [Claude Code](docs/integrations/claude-integration.md) · [Codex](docs/integrations/codex.md) · [opencode](docs/integrations/opencode.md) · [pi](docs/integrations/pi.md) · [DSH](docs/integrations/dsh.md) · [Antigravity CLI](docs/integrations/runtimes.md#antigravity-cli)
- **Engines:** [herdr](docs/integrations/engines.md) · [Orca](docs/integrations/engines.md) · [Herdr App](docs/integrations/engines.md) · [Paseo](docs/integrations/paseo.md) · [Cindy](docs/integrations/engines.md)

[HarmonyOS](docs/harmony/harmony.md) · [CarPlay setup](docs/apple/carplay.md#enabling-it) · [Agent runtimes](docs/integrations/runtimes.md) · [Engine capabilities](docs/integrations/engines.md#capabilities-by-engine)

</details>

<a name="star-history"></a>
<details>
<summary>Star History</summary>

<a href="https://www.star-history.com/#nwverse/persona&Date">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="https://api.star-history.com/svg?repos=nwverse/persona&type=Date&theme=dark" />
    <source media="(prefers-color-scheme: light)" srcset="https://api.star-history.com/svg?repos=nwverse/persona&type=Date" />
    <img alt="Star History Chart" src="https://api.star-history.com/svg?repos=nwverse/persona&type=Date" />
  </picture>
</a>

</details>

## License

[MIT License](LICENSE) · [Third-party notices](THIRD_PARTY_NOTICES.md)
