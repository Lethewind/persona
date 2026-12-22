---
name: ats-todo
description: 查待办背后 ATS 任务的进度、卡点和验收证据，或替用户派 ATS 任务。用于「做到哪了」「真做完了吗」「为什么卡住」「ATS 在跑什么」「交给 ATS 做」。
---

# ATS 待办任务

ATS 在所选电脑的独立 git 工作目录运行 Agent 并验收，结论写回待办。

直接用裸命令 `ats METHOD PATH [JSON | @文件]` 或已加载的 gate 工具 `ats_api`。别用 `work_tools_search("ats")` 判断可用性。GET 直读，每条 `POST /tasks` 由 gate 发一张确认卡。

- `ats GET '/tasks?todo_id=<待办 id>'`：列任务，可加 `state=`（逗号分隔，取值见第 1 条）、`priority=p0..p3`、`limit=`（默认 20）；有 `next` 就加 `after=<next>` 翻页。列表省略默认值（p2、只读、`claude`、首次尝试），仓库、验收命令见单个任务
- `ats GET /tasks/<id>`：单个任务（长 `prompt` 只给开头，全文加 `?view=full`）；`ats GET /tasks/<id>/evidence`：证据
- 单独执行裸命令 `ats POST /tasks '<JSON>'`（可用 `@/绝对路径` 发文件）。不加 `/.../assistant-bin/ats` 等路径前缀，不包进脚本、循环或 `$(...)`。

1. 进度按 `state`：`queued` 排队（有 `not_before` 是等重试，`hold_reason` 见排队原因）；`running`，`phase` 为 `preparing` 准备、`working` 在做、`accepting` 跑验收；`needs_input` 要用户去该 Agent 会话回答或批准（等什么见 `waiting`）；`succeeded`、`failed`、`canceled`。列表的 `scheduler` 含档位、额度与 `machines`（各机在线/降级/槽位）。
2. 做完没只看 `/evidence`：`verified` 为 true（`succeeded` 且 `verdict` 为 `pass`）才算通过验收；`succeeded` 但 `verdict` 为 `unverified` 只能说「跑完了、没验收」。`last_report` 含验收退出码、Agent 总结 `summary`、分支和提交、输出末尾 `message`；第 N 次的完整报告加 `?attempt=N`。
3. 失败或卡住：说第几次尝试、`failure_reason`、报告原话、一句下一步建议。自动重试：`task_failed`（没过验收或 Agent 出错）、`timeout`、`infra_error`（电脑或环境）、`rate_limited`（额度或限流）、`lost`（会话丢失）、`gateway_unreachable`/`machine_repo_error`（自动换机）、`gateway_error`；不重试、要用户先改设置或任务：`config_error`（模型或配置不可用）、`auth_expired`（Agent 登录失效）、`rejected`（全部电脑缺仓或 ref 不对）。重试会接着上一次尝试的提交做，并带上上次的失败原因和验收输出。别自己重派，别因单机失败改锁机；「再试一次」和「取消」由用户在「ATS 自动做待办」页点开任务后点。
4. 报错直说，不编进度：`too_many_queued`、`too_many_for_todo`、`repos_not_configured`/`repo_not_allowed`（请用户在「设置 › 扩展 › ATS 自动做待办」的「允许它动哪些文件夹」加上）、`unknown_machine`、`not_found`。建单返回 `warning` 时也要说明。
5. 只派明确授权的任务。用户或未关闭待办的 `brief` / 授权明确要求 ATS 多人或多轮只读评审、仲裁时，主动逐条派单，别停在本地核对流程。同一待办最多 5 个未结束任务。先报标题、仓库、读写权限和验收命令。确认卡上只有这条命令的原文。
   - 必填 `todo_id`（写回结论）、`prompt`（Agent 看不到对话，写清目标、范围和完成标准）、`repo`（允许目录内的绝对或 `~/` 路径）
   - `acceptance` 的 shell 命令在工作目录运行，退出码 0 通过。尽量给，否则只说「跑完了」
   - `permission_profile` 默认 `readonly`（只读）。可写或破坏性任务须用户明确要求，改代码才传 `default` 并说明可写。改动提交到 `ats/<任务>-<次数>` 分支，未提交的由 ATS 提交，不 push
   - 只读会话默认 `plan`，由用户在扩展设置选择 `readonly_permission_mode`
   - 可选 `ref`（默认 `HEAD`，分支/标签/提交）、`agent_type`（默认 `claude`，用户指定才传，如 `codex` 或 `agy`）、`model`（覆盖模型）、`launcher`（覆盖设置才传，如 `default,m4=local`，留空继承全局、`agy`/`codex` 用原生入口时省略）、`priority`（`p0` 紧急、`p1` 高、`p2` 默认、`p3` 后台）、`difficulty`（`easy`/`medium` 默认/`hard`/`extreme`，影响调度和 Claude 模型档）、`machine`（硬锁单机不溢出，用户未指定务必省略）、`title`（页上标题）、`idempotency_key`（同 key 只建一个任务）
