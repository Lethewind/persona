# 实时语音

[English](README.md) · [扩展开发](../../docs/development.md) · [安装](../../docs/installation.md)

在 App 里和 Persona 实时语音对话（可选实时数字人），并在 hub 上做会议转写，语音来自**你自己的 GPT-Live 兼容实时服务**。这是 hub 原内置 `voice` 扩展（`personad voice`，hub 的 `server/internal/modules/voice`）的官方扩展包：ID、贡献点、密钥和设置都与内置相同，程序用官方 Go SDK 构建。需要 hub 构建号 `202612101205` 或更新（`engines.persona`）：这样的 hub 会把已用表单配置的内置 `voice` 原地交给本包，给本包它所依赖的具名 hub 权限和 `agent.changed` 事件（nwverse/persona#17859、#17856、#17894），并认识 `style.read` 权限（nwverse/persona#28422）。

1.1.7 就是 nwverse/persona 为本包记录的版本（`port.json` 的 `source` 处的 `server/internal/modules/voice/official_package.json`）：hub 自带的语音代码比已装的包新时，会用内置代替这个包运行，直到包跟上（docs/assistant/voice.md「The official package and this module」）。

**内置正代替旧包运行的 hub 会收到 1.1.7 升级。**让 hub 留在内置的那道检查（设了存档电脑、hub.json 的上游、配额网关或火山引擎语音的上游：见下面第 4、5 条）只管从内置交给本包这一步。已经装了旧版语音包、由内置代替它运行的 hub，收到的 1.1.7 是一次普通的升级，没有这道检查：从 1.0.1 升级要主人同意（见下面「权限」）；从 1.1.1 升级，因为 1.1.7 要的权限和 1.1.1 一样，hub 会自己升级。升级后就改由本包自己的程序运行，本包缺的都会缺：不再写通话存档；网关、火山引擎和 hub.json 的上游都没了（用它们的通话或会议机器人没有上游可用）；通话不再出现在主人各设备的「正在进行的通话」里；专题里的对话不能通话；私密卡不播报，也不能用语音代答。想留在内置：不要确认从 1.0.1 的升级；或者，包是从内置接手的，就在扩展页面上回滚到内置（「回滚」，那里的目标就是内置）：内置不会自己升级，再换回本包要主人在交接时同意，那时这道检查照样生效。已经升级了的，「回滚」回到上一个包版本，由内置再代替它运行；回滚到 1.0.1 前先清空所有 `avatar_*` 设置，因为那个版本不认识这些设置，会显示「需要设置」而不运行。

| 扩展点 | 贡献 | 行为 |
| --- | --- | --- |
| `voice` | `voice` | App 的通话：`GET /ws`（通话协议 1 和 2）、`GET /info`（能力：target、runs、asks、resume、suspend、speak、meeting、meeting_duplex、dictation 等）、`GET /models`、`GET /voices`、`POST /speak`，以及 `GET /avatar/ws`（协商了数字人的通话的画面）。 |
| `transcription` | `gpt-live` | hub 上的会议转写任务（`GET /transcription/gpt-live/ws`、`…/info`），实时与回放。 |
| `events` | `runs` | 订阅 `agent.changed`：不带内容的「这个对话变了 / 这一轮结束了」，让通话里的任务立刻知道。 |

三端 App 按类型找运行中的 `voice` 扩展，不需要改客户端。

## 设置

1. 准备一个 GPT-Live 兼容的实时服务地址（`wss://<主机>/v1/live`；`codex` 和 OpenAI `realtime` 协议也可以）和它的 API Key。
2. 安装扩展，填「服务地址」，把 Key 粘到「API Key」。Key 是必填密钥：没存之前 hub 显示「需要设置」，不启动扩展。
3. 可选：填流式 TTS 地址（`tts_url`，OpenAI 兼容的 `…/v1/audio/speech`）和它自己的 Key（`tts_key`）。
4. 可选：实时数字人（docs/assistant/voice.md「Avatar」）：数字人服务的启动地址（`avatar_url`，LiveKit 数字人参与者服务；`avatar_dialect` 为 `generic`）、它的可选 Key（`avatar_key`）、LiveKit 服务器（`avatar_room_url`，`ws://` 或 `wss://`）及其 API Key 和 Secret（`avatar_room_api_key`、`avatar_room_api_secret`），还可以填 `avatar_id` 和 `avatar_video`（默认 `720@25`）。`avatar_url`、`avatar_room_url` 和两个 LiveKit 密钥都设好时数字人才开；没设，或 App 没要，通话和以前一样。扩展通过 WebRTC 进房间，所以要用数字人就不能在沙箱里运行；云端数字人服务也必须能连到这个 LiveKit 服务器。

每个 Key 只发给它自己的地址：`key` 发给 `url`，`tts_key` 发给 `tts_url`，`avatar_key` 发给 `avatar_url`。LiveKit 的 API Key 和 Secret 从不离开本机：只在本机给每通电话的房间签发进入凭证。

## 权限

不要 hub 完整令牌（`hub_api`）。只要下面 6 个具名权限：

| 权限 | 用途 |
| --- | --- |
| `kb.read` | `search_knowledge`（`GET /api/v1/kb-search`） |
| `agents.read` | 绑定的对话、它的记录、卡片和分诊开关；`agent.changed` 事件 |
| `agents.control` | 发出交代的任务、回答卡片、停止 |
| `machines.read` | 电脑的名字和是否在线 |
| `assistant.ask` | 主对话（在哪台电脑、新开一个） |
| `style.read` | 通话用的语气卡和助手的名字（`GET /api/v1/style/resolve`，只读） |

出网：清单里只列你在 `url`、`tts_url`、`avatar_url` 和 `avatar_room_url` 里写的地址（`config:<字段>:http`：自己网络里的服务可以用 `ws://` 和 `http://`）。这些条目只在扩展于沙箱里运行时才强制执行，那时 hub 的出网代理是它唯一的出口；关了沙箱（数字人就需要关）时没有东西把它限制在这些地址里。数字人的音视频通过 WebRTC 走 LiveKit 服务器，沙箱的出网代理不转发。

1.1.7 要的权限和 1.1.1 完全一样，所以从 1.1.1 升级不用重新同意。1.1.1 比 1.0.1 多要了权限（`style.read` 和两个数字人地址），所以从 1.0.1 升级要主人重新同意。从 1.1.1 起还多了三个密钥，都是可选的，主人填之前都是空的：`avatar_key`、`avatar_room_api_key` 和 `avatar_room_api_secret`（见「设置」第 4 步）。

## 与内置的差异

本包用扩展的令牌运行，看到的和任何扩展一样：

1. 专题（如健康空间）里的对话不能通话；私密卡不播报，也不能用语音代答。
2. 通话发给主对话的话，不再算作你本人的输入来参与「漏回复找回」。
3. 别处来的一轮，只有内置的飞书机器人会说出名字，其余都说「别的渠道」（hub 的渠道列表不对扩展开放）。
4. **不写通话存档。**还没有哪个扩展权限能往电脑上写文件，所以 `archive_machine`、`archive_dir` 两个设置保留在表单里（标注本包还不写存档），升级和回滚都不丢；内置设了存档电脑的 hub 看不到从内置交给本包的入口，继续用内置（内置正代替旧包运行的 hub 不在此列，见上文）。
5. 只认设置表单：hub.json 里的上游、`ssh`、`key_file`、`key_command`、`fake` 协议、配额网关上游和火山引擎语音的实时对话都留在内置（有这些的 hub 看不到从内置交给本包的入口；内置正代替旧包运行的 hub 照样会收到 1.1.7，见上文）。`volc` 协议的代码照原样移植，但本包里没有东西会给出它的上游。
6. 会议通话按会话行判断房间（`origin` 为 `meeting`、`origin_ref` 为录音）；会议已结束的房间（`409 meeting_ended`）按「不是会议房间」结束通话。
7. 变化通过 `agent.changed` 送到通话，内置的 5 秒轮询保留作兜底；别的 manager 的电脑上的对话只靠轮询。
8. 主人的语言取 hub 启动时给的（`initialize` 的 locale）；设置表单是中文（清单自己的文字，简体中文时显示），每个设置和密钥另有英文和日文（`l10n/`），用的是内置的措辞。
9. 没有 Key 时本包显示「需要设置」且不启动；内置是照常运行，在 `/info` 里说明。
10. 通话不会出现在主人各设备的「正在进行的通话」里（助手的 live-calls 登记，nwverse/persona#21362）：没有扩展权限能访问它，所以别的设备既看不到这通电话，也挂不断它。
11. **会议里共享的资料只来自会议机器人。**连续会议通话只从会议机器人在通话上发来的内容（`meeting_context`）知道会议里共享的文档、链接和图片。内置还会在通话开始时、每次新开上游会话时从 hub 读取（`GET /api/v1/recordings/{id}/artifacts`）；没有扩展权限能访问这个接口，所以本包不去读。

## 移植保真

程序就是内置的代码。`tools/portcheck/check.sh` 对照 `port.json` 里记录的 persona 版本检查：87 个文件与 hub 的完全相同（只改 import 路径）；hub 私有包的最小副本（`internal/{channel,transcript,compat,nodeproto,prompts,i18n,lazyre,assistantwire,wireids}`）逐个声明与 hub 的逐字节相同；`internal/hubapi` 是 hub 的 `proto` 类型裁到只剩读到的字段（检查它恰好如此）；模板和词条逐字节复制；其余每个文件都在表里写明改了什么、为什么；`persona-extension.json` 的版本必须正好是该版本 `official_package.json` 记录的那个。`tools/portcheck/extract.sh` 重新生成副本；`tools/portcheck/hub-fixtures.sh` 重新生成 `testdata/hub`（hub 自己编码出的这些类型），由 `TestHubTypesDecodeHubFixtures` 解码检查。

## 开发

```sh
go -C extensions/voice test -race ./...
extensions/voice/tools/portcheck/check.sh   # 按 port.json 的版本取 persona，也可以传一个本地副本
scripts/package.sh voice
```
