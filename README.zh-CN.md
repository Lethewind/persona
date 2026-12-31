<div align="center">

# Persona

**你的 SuperAgent，一个入口解决所有问题。**

[English](README.md) · 简体中文

**Persona 是运行在你自己电脑上的 AI 助手。** 你可以用手机问问今天有哪些事要处理，看看回复草稿，或批准一份计划。

[体验演示](#开始使用) · [安装 Persona](docs/operations/getting-started.md) · [视频介绍](#视频介绍) · [扩展](#扩展) · [文档](docs/README.md)

</div>

## 视频介绍

https://github.com/user-attachments/assets/5ef97ffd-f6d8-4136-834c-ffcddbf56846

[高清视频与字幕](https://github.com/nwverse/persona/releases/tag/promo-v1) · [Persona 扩展视频介绍](https://github.com/nwverse/persona-extensions/blob/main/README.zh-CN.md#视频介绍) · 部分画面来自早期版本。

## 主要功能

- **[助手](docs/assistant/assistant.md)** 可以帮你规划旅行、起草回复。
- **[收件箱](docs/assistant/inbox.md)** 汇总消息和待审批的请求。
- **[知识库](docs/assistant/knowledge.md)** 让助手能参考以往的对话。
- **[手机工具](docs/apple/phone-tools.md)** 让你在手机上查看日历、确认修改。
- **[Siri 和快捷指令](docs/apple/siri.md)** 支持语音提问。
- **[实时活动](docs/apple/live-activity.md)** 在锁屏上显示任务进度。
- **[聊天应用扩展](docs/extensions/channels.md)** 让你在微信等应用里与 Persona 对话。
- **[Agents](docs/integrations/runtimes.md)** 实时显示 Claude Code 和 Codex 的进度，你可以用手机回答它们的问题。

## 开始使用

- **在 iPhone 上体验。** 安装 [TestFlight 测试版](https://testflight.apple.com/join/vsjfy3hE)，在欢迎页点「体验演示」。回复是模拟的，无需服务器。
- **部署自己的服务器。** 在一台常开的电脑上运行[官网安装命令](https://personaside.com/#start)。按[入门指南](docs/operations/getting-started.md)用手机扫码配对，接入执行任务的电脑并选择模型。
- **源码构建和 Docker 部署。** [配置](docs/operations/config.md) · [部署](docs/server/server.md) · [Docker](docs/operations/docker.md) · [从源码构建 HarmonyOS 7 客户端](harmony/README.md)

## 怎么工作

你的设备连接到自己的 Persona 服务器（hub），聊天记录保存在服务器上。Agent 在你的电脑上运行。请妥善保管配对码，开启远程访问前先阅读[网络与安全指南](docs/operations/network.md)。

## 扩展

打开 **设置 → 扩展 → 扩展市场**，安装 [Persona 扩展](https://github.com/nwverse/persona-extensions)。如果找不到官方市场，可手动添加 `github:nwverse/persona-extensions`。

[连接数据源](docs/extensions/connectors.md) · [扩展源码](extensions/README.md) · [开发扩展](docs/extensions/extensions.md)

## 文档

[全部指南](docs/README.md#docs-index) · [架构](docs/server/architecture.md) · [协议](docs/protocol/protocol.md) · [参与开发](CONTRIBUTING.md) · [Agent 指南](CLAUDE.md)

<details>
<summary>客户端、Agent 和引擎</summary>

- **客户端：** [iPhone](docs/apple/ios.md) · [iPad](docs/apple/ios.md) · [Web](docs/web/web.md) · [Android](docs/android/android.md) · [Apple Watch](docs/apple/ios.md) · [Vision Pro](docs/apple/vision.md) · [Mac](docs/desktop/desktop.md) · [CarPlay voice](docs/apple/carplay.md)
- **Agent：** [Claude Code](docs/integrations/claude-integration.md) · [Codex](docs/integrations/codex.md) · [opencode](docs/integrations/opencode.md) · [pi](docs/integrations/pi.md) · [DSH](docs/integrations/dsh.md) · [Antigravity CLI](docs/integrations/runtimes.md#antigravity-cli)
- **引擎：** [herdr](docs/integrations/engines.md) · [Orca](docs/integrations/engines.md) · [Herdr App](docs/integrations/engines.md) · [Paseo](docs/integrations/paseo.md) · [Cindy](docs/integrations/engines.md)

[HarmonyOS](docs/harmony/harmony.md) · [启用 CarPlay](docs/apple/carplay.md#enabling-it) · [Agent 运行时](docs/integrations/runtimes.md) · [引擎能力](docs/integrations/engines.md#capabilities-by-engine)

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

[MIT 许可证](LICENSE) · [第三方许可声明](THIRD_PARTY_NOTICES.md)
