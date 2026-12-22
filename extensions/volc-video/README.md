# Volcengine Video

[中文](README.zh-CN.md)

Generate Seedance videos from the assistant with a Volcengine Ark API key: the assistant asks for confirmation, submits a billed task, and hands back the video link. The extension also lists every recent task on its status page, where a task can be checked again.

## What it adds

| Contribution | Id | What it does |
| --- | --- | --- |
| Assistant tool (write) | `volcvideo_generate_video` | The video generation tool (`video.generate`). Creates a task from a prompt and the saved settings, waits a bounded while, and answers the video link or the task id. The hub shows the owner a confirmation card first, because the task is billed. |
| Assistant tool (read) | `volcvideo_check_task` | Reads one task: `queued`, `running`, `succeeded` (with the video link) or `failed` (with the reason). |
| UI page | `status` (`extension_page`) | The connection, the last API key check, and the recent tasks with links. Buttons check the key (no quota) and refresh unfinished tasks. |
| Settings check | — | On save, the proposed key is tried against `GET /api/v3/models`, which only reads the model list and spends no generation quota. |

The SDK requires an assistant tool's id to start with the extension id without its dash and an underscore, so on the wire the generation tool is `volcvideo_generate_video`; `video.generate` is the same tool's short name in this guide.

## Setup

1. Open the [Volcengine Ark console](https://console.volcengine.com/ark), enable the Seedance model you want, and create an API key under API Key Management.
2. Save the key in this extension's settings. The settings check reads the model list; a refused key says so and is not saved.
3. Pick the default model, resolution, ratio, duration and whether to generate audio.

The assistant calls `volcvideo_generate_video` with a prompt. A generation call waits `wait_seconds` (20 by default, at most 25) for the task; a task still running answers its id, and `volcvideo_check_task` reads it later. Seedance usually needs a minute or more, so this two-step flow is the normal one.

## Models and limits

The default model is `doubao-seedance-2-5-260628`. The allowlist is closed: another model id is refused before a request is sent.

| Model | Duration | Resolutions | Audio |
| --- | --- | --- | --- |
| `doubao-seedance-2-5-260628` (default) | 4–30 s | 480p, 720p, 1080p | yes |
| `doubao-seedance-2-5-flash-261115` | 4–30 s | 480p, 720p | yes |
| `doubao-seedance-2-0-260128` | 4–15 s | 480p, 720p | yes |
| `doubao-seedance-2-0-fast-260128` | 4–15 s | 480p, 720p | yes |
| `doubao-seedance-2-0-mini-260615` | 4–15 s | 480p, 720p | yes |
| `doubao-seedance-1-0-pro-fast-251015` | 2–12 s | 480p, 720p, 1080p | no |

Ratios: `16:9`, `9:16`, `1:1`, `4:3`, `3:4`, `21:9`, `adaptive`. Seedance writes 24 fps; another frame rate is refused. A seed is 0 to 2147483647. Every value is checked against its model before a request is sent, and a task's state is a closed set (`queued`, `running`, `succeeded`, `failed`); `cancelled` and `expired` end a task as `failed`.

## Settings

| Field | Default | Meaning |
| --- | --- | --- |
| Default model | `doubao-seedance-2-5-260628` | The model a task uses unless the assistant names one. |
| Resolution | `720p` | 480p, 720p or 1080p, where the model makes it. |
| Aspect ratio | `16:9` | `adaptive` follows a reference image's shape. |
| Duration | 5 s | The model's range still applies. |
| Generate synchronized audio | off | 2.x models only; off is sent as `false`, so no audio (1.0 has none). |
| Wait before answering | 20 s | 0 submits and answers the id immediately; at most 25 s, under the hub's call timeout. |
| Service URL | empty | The public `https://ark.cn-beijing.volces.com`; only a loopback stand-in for tests. |

## Privacy and safety

- The API key is a hub secret, sealed in the hub's database and handed to the program at start; it is never written to disk, the page, the log or an error.
- Every log line and error message is redacted: the key and any URL's query and fragment (where signed video links carry their credentials) are removed. The video link the owner asked for keeps its signed query; it is the result.
- Only `ark.cn-beijing.volces.com` is contacted, unless a loopback service URL is configured for a test; a non-loopback `http://` address is refused.
- Tasks and prompts stay in the extension's data directory on the hub (`history.json`, the newest 50). Signed video links expire after a while.
- Tests use `httptest` mocks only: no test calls Volcengine, and no test carries a real key.

## Development

```sh
go -C extensions/volc-video test -count=1 ./...
python3 -I scripts/check-layout.py
python3 -I scripts/test-manifest.py
python3 -I scripts/test-config-form.py
bash scripts/ci.sh
```

`PERSONA_VOLC_VIDEO_SERVICE` points the program at a mock API (`http://127.0.0.1:port`) instead of Volcengine; the hub never sets it. The Ark client also honours the settings' `service_url`, which is limited to https or a loopback http address.

See [CONTRIBUTING.md](../../CONTRIBUTING.md) before opening a pull request.
