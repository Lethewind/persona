# 信息（iMessage）

[English](README.md) · [扩展开发](../../docs/development.md) · [安装](../../docs/installation.md)

只读读取你选定的**一台 Mac** 上苹果「信息」App 里的短信和 iMessage（绝不发送消息），交给 Persona 的收件箱、知识库和助手。这是 Persona 内置 `imessage` 连接器的官方扩展包（nwverse/persona#16271）：保留相同的扩展 ID、选 Mac 配置、状态与权限引导、收件箱条目、知识库归档和助手只读工具，按平台打包为单个独立 Go 程序（默认命令运行 hub 连接器程序，`imessage node` 运行 macOS 读取程序）。

| 扩展点 | 贡献 | 行为 |
| --- | --- | --- |
| `connectors` | `imessage` | 只读「信息」连接器（能力：`status`、`tools`、`events`、`inbox`、`archive`、`machines`、`catalog`；会话类型：`dm`、`group`）。提供助手工具 `imessage_chats`、`imessage_read`、`imessage_search` 以及只读订阅目录（`chats`、`read`、`search`、`inbox_things`）。 |

同一时间只能开启一台 Mac（`maxItems: 1`）：登录同一个 Apple ID 的多台 Mac 里保存的是同一份信息记录。

## 使用要求

- **Persona hub** 版本不低于 `202612060546`（`engines.persona: ">=202612060546"`，包含 nwverse/persona#23281）；更老的 hub 不会提供此扩展包。
- **从官方市场安装**：hub 只向经官方签名密钥校验的官方市场 `imessage` 扩展包开放内置接管和 Mac 读取程序运行资格。
- **Mac 端 node 版本已更新**：所选 Mac 上运行的 `personad` 节点需要支持 `imessage` 的 `builtin_handoffs`。节点版本过旧时，会继续由内置读取程序应答，并在状态中提示更新 `personad`。
- **所选 Mac 的「完全磁盘访问权限」**：需要为该 Mac 上运行 Persona 节点的程序开启「完全磁盘访问权限」（与内置版本的要求完全相同）。由于扩展的 Mac 读取程序作为节点子进程运行，macOS 会继承节点已有的权限归属，不需要额外重新授权。

## 「交给 Persona」

在扩展设置里选中一台 Mac 后，Persona 可以检查连接状态并在 App 中展示你自己的「信息」，但不会自动把消息内容交给收件箱、知识库或助手。

是否共享消息内容由**「交给 Persona」**开关控制（在「设置 › 连接器 › 信息」或本扩展页管理，沿用内置的 `imessage.ai` 设置），并由 Persona 宿主侧独立强制执行，不依赖扩展自律：

1. **连接器暂挂**：关闭「交给 Persona」时，宿主会暂停收件箱收集、知识库归档、订阅快照和助手工具，但保留连接器状态展示。
2. **受限的节点读取**：关闭「交给 Persona」时，宿主的 `nodes.call` 门禁会拒绝所有来自扩展包的内容读取（返回 `not_handed`）；开启时也仅允许扩展包从选定的那台 Mac 读取**通讯录联系人**的对话（`keep=contacts`）。
3. **归档围栏与删除数据**：关闭「交给 Persona」后会立即启用归档围栏，避免在途批次继续写入知识库；删除已存数据时必须先关闭「交给 Persona」。

## 从内置版本升级

如果 hub 当前正在使用内置 `imessage` 扩展，且已在扩展设置中启用并选定了一台 Mac，升级到本官方扩展包会原地无缝接管：

- **设置与数据全部保留**：扩展 ID `imessage`、已选 Mac（`machines`）、启用开关、「交给 Persona」（`imessage.ai`）、归档游标与围栏、收件箱条目以及知识库中的对话和联系人都会原样保留，不会产生重复条目。
- **旧版 `manager.json` 回退配置**：如果 hub 仍仅依赖 `manager.json` 中的 `imessage.machine`（扩展设置里未启用并保存 Mac），系统不会提供升级入口以免中断读取；请先在「设置 › 扩展 › 信息」中选好 Mac，再执行升级。
- **回退到内置**：在仍编入内置模块的 hub 构建上，你可以随时在「设置 › 扩展 › 信息」中回退到内置版本，已选 Mac 和配置会完整带回。在未编入内置模块的构建（`persona_without_imessage` / `persona_core_only`）上，本官方包可接管休眠的内置记录或用于全新安装，此时不支持回退。

## 隐私与权限

本扩展严格只读，绝不发送消息，也不会标记已读。

| 范围 | 权限 | 用途 |
| --- | --- | --- |
| Hub | `machines.read` | 读取所选 Mac 的显示名称，用于状态文案。 |
| Mac 节点（仅 `darwin`） | `files`、`macos_privacy` | 通过 `/usr/bin/sqlite3` 只读访问 `~/Library/Messages/chat.db` 和本机通讯录数据库。 |

- **无出网、无密钥、无节点 HTTP**：hub 程序与 Mac 读取程序均不申请网络访问、密钥或节点 HTTP 服务。
- **不在 Mac 上写任何数据**：Mac 读取程序不修改「信息」、不修改通讯录、不在自身数据目录写入任何文件，也不在日志中输出任何消息正文、手机号、邮箱或联系人姓名。
- **数据流向受控**：除状态检查、你在 Persona 中查看自己的「信息」，以及仅在开启「交给 Persona」时经宿主门禁放行的通讯录对话外，不会有任何数据离开所选 Mac。

## 移植保真

`port.json` 固定记录了上游 `nwverse/persona` 源提交及每个原样复制的读取程序文件和移植的 hub 连接器文件。仓库内的合成 macOS「信息」与通讯录样例库（`testdata/home`）及内置一致性基线（`testdata/parity`）确保 Mac 读取程序与 hub 连接器的输出与内置版本逐项一致。

## 开发与验证

```sh
# 需确保 PATH 中有支持 -json 的 sqlite3（>= 3.33），避免跳过读取程序测试
go -C extensions/imessage test -count=1 -race ./...
scripts/package.sh imessage
```
