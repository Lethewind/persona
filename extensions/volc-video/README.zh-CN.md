# 火山视频

[English](README.md)

用火山方舟（Volcengine Ark）的 API Key 让助手生成 Seedance 视频：助手先请你确认，再提交计费任务，完成后把视频链接给你。最近的任务也在「火山视频」页上列着，随时能再查一次。

## 加什么

| 贡献 | ID | 做什么 |
| --- | --- | --- |
| 助手工具（写） | `volcvideo_generate_video` | 视频生成工具（`video.generate`）。按提示词和保存的设置创建任务，最多等一小会儿，返回视频链接或任务 ID。任务会计费，所以 hub 先给 Owner 看确认卡片。 |
| 助手工具（读） | `volcvideo_check_task` | 查一个任务：`queued`、`running`、`succeeded`（给视频链接）或 `failed`（给原因）。 |
| 页面 | `status`（`extension_page`） | 连接、最近一次 Key 检查、最近任务和链接。按钮可以检查 Key（不耗额度）和刷新未完成的任务。 |
| 设置检查 | — | 保存时用新 Key 读 `GET /api/v3/models`，只读模型列表，不消耗生成额度。 |

SDK 要求助手工具的 ID 以扩展 ID 去掉连字符加下划线开头，所以线上生成工具叫 `volcvideo_generate_video`；`video.generate` 是本文里它的简称。

## 设置

1. 打开[火山方舟控制台](https://console.volcengine.com/ark)，开通要用的 Seedance 模型，在「API Key 管理」里建一个 Key。
2. 把 Key 填进这个扩展的设置。保存时会读模型列表检查：Key 被拒绝会直接说出来，不保存。
3. 选默认模型、分辨率、画幅比例、时长，以及要不要生成声音。

助手用 `volcvideo_generate_video` 提交提示词。一次生成调用最多等 `wait_seconds`（默认 20 秒，最多 25 秒）；还没完成就回任务 ID，之后用 `volcvideo_check_task` 再查。Seedance 一般要一两分钟，所以这个两步流程是常态。

## 模型和限制

默认模型是 `doubao-seedance-2-5-260628`。模型是封闭列表：别的 ID 在发请求前就拒绝。

| 模型 | 时长 | 分辨率 | 声音 |
| --- | --- | --- | --- |
| `doubao-seedance-2-5-260628`（默认） | 4–30 秒 | 480p、720p、1080p | 有 |
| `doubao-seedance-2-5-flash-261115` | 4–30 秒 | 480p、720p | 有 |
| `doubao-seedance-2-0-260128` | 4–15 秒 | 480p、720p | 有 |
| `doubao-seedance-2-0-fast-260128` | 4–15 秒 | 480p、720p | 有 |
| `doubao-seedance-2-0-mini-260615` | 4–15 秒 | 480p、720p | 有 |
| `doubao-seedance-1-0-pro-fast-251015` | 2–12 秒 | 480p、720p、1080p | 无 |

画幅比例：`16:9`、`9:16`、`1:1`、`4:3`、`3:4`、`21:9`、`adaptive`。Seedance 固定 24 fps，别的帧率直接拒绝。seed 是 0 到 2147483647。每个值发请求前都按模型检查，任务状态是封闭集合（`queued`、`running`、`succeeded`、`failed`）；`cancelled` 和 `expired` 都归为 `failed`。

## 设置项

| 字段 | 默认 | 意思 |
| --- | --- | --- |
| 默认模型 | `doubao-seedance-2-5-260628` | 助手没指定时用的模型。 |
| 分辨率 | `720p` | 480p、720p 或 1080p，看模型支持。 |
| 画幅比例 | `16:9` | `adaptive` 跟着参考图的形状走。 |
| 时长 | 5 秒 | 模型的范围仍然生效。 |
| 生成同期声音 | 关 | 只有 2.x 模型有；关掉会明确传 `false`，不生成声音（1.0 本来也没有）。 |
| 生成时最多等多久 | 20 秒 | 填 0 就只提交、马上回 ID；最多 25 秒，在 hub 的调用超时之内。 |
| 服务地址 | 空 | 公开地址 `https://ark.cn-beijing.volces.com`；只有测试才填回环地址。 |

## 隐私和安全

- API Key 是 hub 的秘密，加密存在 hub 的数据库里，启动时交给程序；不会写进磁盘、页面、日志或错误里。
- 每条日志和错误都脱敏：Key、以及任何 URL 的查询串和片段（签名视频链接的凭证在那里）都去掉。给 Owner 的视频链接保留签名查询串，那就是结果本身。
- 只连 `ark.cn-beijing.volces.com`；除非配置了回环测试地址。非回环的 `http://` 地址会被拒绝。
- 任务和提示词留在 hub 上这个扩展的数据目录里（`history.json`，最新 50 条）。签名视频链接过一段时间会失效。
- 测试只用 `httptest` 模拟：没有测试真的调用火山引擎，也没有测试带真 Key。

## 开发

```sh
go -C extensions/volc-video test -count=1 ./...
python3 -I scripts/check-layout.py
python3 -I scripts/test-manifest.py
python3 -I scripts/test-config-form.py
bash scripts/ci.sh
```

`PERSONA_VOLC_VIDEO_SERVICE` 让程序连一个模拟 API（`http://127.0.0.1:port`）而不是火山引擎；hub 不会设它。Ark 客户端也认设置里的 `service_url`，只接受 https 或回环 http。

提 PR 之前请看 [CONTRIBUTING.md](../../CONTRIBUTING.md)。
