---
name: google-tasks
description: 查看和管理用户的 Google Tasks 清单与待办任务（查询、创建、修改、完成、删除）。
---

# Google Tasks

使用 `gtasks_*` 工具管理 Google Tasks（共 5 个工具：`gtasks_list` 只读查询，`gtasks_create`、`gtasks_update`、`gtasks_complete`、`gtasks_delete` 写操作）。
- `due` 仅精确到日期（`YYYY-MM-DD`，无具体时分）。
- `tools.list` / `tools.call` 严格只读（仅暴露 `gtasks_list`，`tools.call` 显式拒绝所有写操作）。
- 所有写操作（`gtasks_create` 新建、`gtasks_update` 修改/移动、`gtasks_complete` 标记完成/重开、`gtasks_delete` 永久删除）统一通过 `actions.list` / `actions.describe` / `actions.do` 执行，走 Hub 写确认门禁并带持久化 `request_id` 幂等回执；永久不可逆删除（`gtasks_delete`）保留 `confirm_always`。
- 收到后台主动提醒事件时只温和提醒并征询用户意愿，绝不私自自动修改任务。
- 扩展已接入原生 `routine_facts`（早报/晚间回顾自动注入今日到期与逾期任务摘要）及零 token 后台主动提醒（可在扩展设置调整 `proactive_reminders`、`poll_interval_minutes` 与 `quiet_hours`）。
- 如尚未连接账号，引导用户在扩展详情原生登录卡或「Google 任务」页面按 Google Auth Platform Personal 模式粘贴 `client_secret_*.json` 并完成授权（支持桌面端本机回环 OAuth 自动完成授权，远程/旧客户端自动降级为回调粘贴；新建项目默认不会自动启用 Google Tasks API，按引导启用直链开启即可，已获令牌不会丢失）。
