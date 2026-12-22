# Persona 快选模式（Quick Pick）扩展规格说明书

> 适用仓库：[nwverse/persona](https://github.com/nwverse/persona)  
> 落地形态：独立进程扩展（Persona Extension，`sdk/go/ext` + `persona-extension.json`）  
> 版本：v0.1 Draft（2026-11-29）

## 1. 背景与目标

### 1.1 一句话定位

为 Persona 提供一个**由助手主动发起、极简三向决策**的「快选模式（Quick Pick）」：Persona 在后台根据你的日程、收件箱、Agent 状态和历史习惯，主动打包出一组高确定性的行动提案卡；你只需像使用速配 App 一样快速做出**批准 / 跳过 / 稍后详聊**三种选择，把高频低认知负荷的决策压缩到几秒内完成。

### 1.2 为什么做成独立 Extension 而不是改 Core

参照 `nwverse/persona` 的扩展架构（`docs/extensions/core-only-features.md` 与 `docs/extensions/extensions.md`），独立扩展是阻力最小、最贴合仓库演进方向的方案：

| 维度 | 独立 Extension（推荐） | 内置 Core Module |
| --- | --- | --- |
| 修改 Core 代码 | 否（零核心改动，不触碰 `schema/core-paths.txt`） | 是（需改动模块注册与审批路径） |
| 二进制重编译 | 否，直接安装到运行中的 Hub | 是，需重编 `personad` 与客户端 |
| 开关与隔离 | 关闭后入口消失，历史数据保留在 `data_dir` | 与核心构建强耦合 |
| 扩展点覆盖度 | `api`、`ui`、`assistant`、`events`、`data_dir`、`push.localized` 全覆盖 | 原生能力最全但维护成本高 |

### 1.3 可验收目标（Goals）与非目标（Non-Goals）

| 编号 | 目标描述 | 验收方式 |
| --- | --- | --- |
| G1 | **Persona 主动发起，不靠人来问**：每天固定时段（如晨间）或检测到高确定性事件（如 Agent 503 中断、日程冲突）时，自动产出提案卡并汇总推送 | 触发定时任务或模拟事件后，牌堆自动出现新提案并触发 `push.localized` |
| G2 | **极简交互，单卡 5 秒内可决策**：每张卡仅保留 1 句行动标题、≤2 条具体动作预览、1 个风险标签与 3 个固定动作 | 卡片主视图不含长段落、不提供复杂表单；判断依据默认折叠 |
| G3 | **安全可执行与可撤回**：右滑批准后有 5 秒撤销窗口（Undo），且对外发消息或不可逆操作受风险分级约束 | 撤销后不实际执行动作；同一 `decision_id` 重复提交保持幂等 |
| G4 | **越滑越懂你（口味校准）**：每次批准、跳过、微调都更新该类别的偏好权重，连续跳过某类提案时自动降低推送频率 | 连续跳过同类别 3 次后，该类别进入冷静期并在摘要中可见 |
| G5 | **零 Core 侵入**：作为标准 `persona-extension.json` 扩展包，可在 core-only Hub 上完成安装、启用、停用与卸载 | 通过扩展打包与本地测试 Hub 启停验证 |

**非目标（Non-Goals）**：
- 不替代主对话（Secretary）或现有 Inbox / To-dos 列表，仅做高确定性行动提案的「快速分拣层」。
- 第一阶段不修改 iOS / Android / Web 核心代码来新增原生拖拽物理手势组件（先复用声明式 `nav_page` + 三按钮交互，物理滑动手势列为 Phase 2 增强）。
- 不允许在未经明确二次确认的情况下执行高风险/不可逆动作（如删除仓库、大额支付、修改系统凭据）。

---

## 2. 产品与交互设计

### 2.1 主动发起机制（Proactive Triggers）

Persona 通过两类机制向牌堆注入提案卡，并受全局频率上限控制（避免变成噪音源）：

1. **批量时段提案（Batch Digest）**：默认每日早间（如 08:30）或晚间（如 21:00）由助手巡检一次，最多生成 6 张高置信度提案，合并为 1 条推送通知唤起快选。
2. **事件驱动插队（Event-Driven Interrupt）**：监听 Hub 事件（如 `session.all_stopped`、`inbox.changed`、日历冲突或扩展自定义信号），仅当置信度 ≥ 0.85 且具备明确时效性时，将提案插入牌堆顶部。
3. **防打扰护栏（Rate Limit & Cooldown）**：
   - 未处理牌堆上限默认 12 张，超限时优先淘汰低置信度或已过期的旧提案。
   - 同一类提案若被用户连续跳过 3 次，自动触发 7 天冷静期（降低主动打扰频率）。

### 2.2 卡片信息架构（极简原则）

每张提案卡遵循 Persona 设计原则中的「默认优先」与「渐进披露（Progressive Disclosure）」：

| 区域 | 字段 | 约束 |
| --- | --- | --- |
| 顶部标签 | `category` + `confidence` | 如「代码守护 · 96% 匹配」，一眼建立上下文 |
| 触发来源 | `trigger_reason` | 1 行短句，说明 Persona 为何主动发起（如「检测到任务停滞 35 分钟」） |
| 核心标题 | `title` + `subtitle` | 标题 ≤ 18 字，直说动作本身而非背景 |
| 动作预览 | `actions[]` | 1–2 条具象动作清单（「右滑后 Persona 将执行…」） |
| 折叠依据 | `evidence` | 默认折叠，点击「查看判断依据」展开 |
| 底部元信息 | `risk_level` + `saved_mins` | 明确风险等级（极低/低/中）与预计节省时长 |

### 2.3 经典三向交互与状态流转

| 交互方向 / 按钮 | 语义 | 系统行为 | 口味信号 |
| --- | --- | --- | --- |
| **右滑 / `→` / 批准** | 同意执行 | 启动 5 秒可撤销窗口（Undo）；窗口结束后派发给对应工具/助手后台执行，状态流转为 `queued → running → done / failed` | 该类别信任度 `+1` |
| **左滑 / `←` / 跳过** | 忽略拒绝 | 立即移出牌堆，不执行任何动作，记录至历史（可从历史「放回牌堆」） | 该类别打扰度 `-1`；连续 3 次触发冷静期 |
| **上滑 / `↑` / 稍后详聊** | 暂缓或微调 | 移入「稍后列表」，同时支持唤起轻量对话抽屉补充一句条件（如「改到明天下午 4 点」），确认后再执行 | 记录为「需微调」，用于后续优化默认参数 |
| **`Z` / 撤销** | 撤回上一张 | 若处于 5 秒撤销窗内或上一张为跳过/稍后，直接把卡片放回牌堆顶部 | 回滚对应的口味计数 |

---

## 3. Persona 扩展架构与清单

### 3.1 目录结构（对齐 `sdk/examples/quicknotes`）

```text
extensions/quickpick/
├── persona-extension.json   # 扩展清单
├── go.mod                   # 仅依赖 github.com/nwverse/persona/sdk/go/ext 与标准库
├── main.go                  # ext.Serve 入口与生命周期钩子
├── domain.go                # 具名 ID、封闭枚举与严格解码类型
├── store.go                 # data_dir 原子读写（proposals.json / taste.json / audit.jsonl）
├── api.go                   # /api/v1/quickpick/* HTTP 路由
├── page.go                  # 声明式 nav_page 与 overview_card 渲染
├── proposer.go              # 定时巡检 + Hub 事件监听 + 提案去重/限流
├── executor.go              # 撤销窗口、幂等派发与执行状态回写
├── l10n/                    # en.json / zh-Hans.json / ja.json
└── main_test.go             # 单元测试与协议一致性测试
```

### 3.2 `persona-extension.json` 清单草案

```json
{
  "manifest_version": 1,
  "id": "quickpick",
  "name": "Quick Pick",
  "version": "0.1.0",
  "description": "Proactive Tinder-style quick decision deck initiated by Persona with minimal three-way actions.",
  "engines": {
    "extension_protocol": 1,
    "plugin_protocol": 1
  },
  "runtime": {
    "command": {
      "linux-amd64": "bin/quickpick-linux-amd64",
      "linux-arm64": "bin/quickpick-linux-arm64",
      "darwin-amd64": "bin/quickpick-darwin-amd64",
      "darwin-arm64": "bin/quickpick-darwin-arm64"
    },
    "http": true
  },
  "activation_events": ["on_startup"],
  "contributes": {
    "ui": [
      {
        "id": "quickpick.page",
        "title": "Quick Pick",
        "placement": "nav_page",
        "icon": "sparkles"
      },
      {
        "id": "quickpick.overview",
        "title": "Quick Pick",
        "placement": "overview_card"
      }
    ],
    "api": [
      {
        "id": "quickpick",
        "prefix": "quickpick",
        "features": ["quickpick"]
      }
    ],
    "assistant": {
      "skills": ["skills/proactive-proposal.md"],
      "tools": ["quickpick.propose", "quickpick.taste_summary"]
    },
    "events": [
      "inbox.changed",
      "session.all_stopped"
    ]
  }
}
```

### 3.3 客户端 UI 落地策略

- **Phase 1（全端立即可用）**：通过扩展 `ui` 的 `nav_page` 声明式页面渲染当前牌堆顶部卡片 + 三个清晰动作按钮（跳过 / 稍后详聊 / 批准执行）+ 撤销条，Web / iOS / Android / Mac 无需发版即可直接使用。
- **Phase 2（丝滑速配手势）**：在 Web 端（或后续扩展 HTML Card / 原生客户端）为 `features: ["quickpick"]` 提供卡片堆叠拖拽物理手势与键盘快捷键（`←` / `↑` / `→` / `Z`），底层继续复用同一套 `/api/v1/quickpick/*` 接口。

---

## 4. 领域模型与持久化规范

遵循 `docs/extensions/core-only-features.md` 中的强类型约定：**所有状态使用封闭枚举，ID 使用具名类型，JSON 严格解码（拒绝未知字段），禁止在契约层使用裸 `map[string]any`**。

### 4.1 核心类型定义（Go）

```go
type ProposalID string  // 仅由 store 签发，如 "qp_01J..."
type DecisionID string  // 客户端幂等键，防止网络重试导致重复执行

type ProposalStatus string
const (
    StatusPending   ProposalStatus = "pending"
    StatusUndoWait  ProposalStatus = "undo_wait" // 右滑后 5 秒撤销窗
    StatusQueued    ProposalStatus = "queued"
    StatusRunning   ProposalStatus = "running"
    StatusDone      ProposalStatus = "done"
    StatusFailed    ProposalStatus = "failed"
    StatusDeferred  ProposalStatus = "deferred"
    StatusRejected  ProposalStatus = "rejected"
    StatusExpired   ProposalStatus = "expired"
)

type Decision string
const (
    DecisionApprove Decision = "approve"
    DecisionReject  Decision = "reject"
    DecisionDefer   Decision = "defer"
)

type RiskLevel string
const (
    RiskMinimal RiskLevel = "minimal" // 如静音/专注开关
    RiskLow     RiskLevel = "low"     // 如续跑本地测试、归档邮件
    RiskMedium  RiskLevel = "medium"  // 如对外发送群消息、改期日历
)
```

### 4.2 提案实体（`Proposal`）

| 字段 | 类型 | 说明 |
| --- | --- | --- |
| `id` | `ProposalID` | 唯一标识 |
| `category` | `Category` | 封闭枚举（`code_guard`、`calendar`、`inbox_reply`、`agent_resume`、`cleanup`、`focus`、`opportunity`） |
| `trigger_reason` | `string` | 主动触发原因（≤ 40 字） |
| `title` | `string` | 行动标题（≤ 24 字） |
| `subtitle` | `string` | 一行补充上下文 |
| `actions` | `[]string` | 1–2 条具象执行步骤预览 |
| `evidence` | `string` | 折叠展示的判断依据 |
| `risk_level` | `RiskLevel` | 风险分级 |
| `confidence` | `int` | 0–100 匹配置信度 |
| `saved_mins` | `int` | 预计节省分钟数 |
| `exec_spec` | `ExecSpec` | 结构化执行载荷（目标工具名、已校验参数、过期时间 `expires_at`） |
| `status` | `ProposalStatus` | 当前状态 |
| `created_at` / `expires_at` | `time.Time` | 创建与过期时间（过期自动移出待选牌堆） |

### 4.3 存储与降级行为

- **原子持久化**：状态文件位于扩展专属 `data_dir`：
  - `proposals.json`：当前牌堆与近 30 天历史，采用「写临时文件 + `os.Rename`」全量原子替换。
  - `taste.json`：按 `category` 记录批准次数、跳过次数、连续跳过计数与 `cooldown_until`。
  - `audit.jsonl`：每次批准执行与撤回的只追加审计日志。
- **扩展停用 / Manager 离线**：
  - 停用扩展后，`/api/v1/quickpick/*` 由 Hub 返回 `404`，导航入口与首页卡片自动隐藏，`data_dir` 数据保留不动。
  - Manager 短暂离线时，按 Persona 约定返回 `503 assistant_offline`，客户端保留已缓存列表并禁止重复派发。

---

## 5. HTTP API 与助手工具契约

### 5.1 HTTP 路由（前缀 `/api/v1/quickpick`）

| 方法与路径 | 用途 | 关键参数 / 返回 |
| --- | --- | --- |
| `GET /api/v1/quickpick/deck` | 获取当前待速配牌堆与统计 | 返回 `pending[]`（按优先级排序）、`stats`（已批准/稍后/省时）、`taste_signals[]` |
| `POST /api/v1/quickpick/proposals/{id}/decide` | 提交三向决策 | Body：`{ "decision": "approve\|reject\|defer", "decision_id": "...", "note": "可选微调说明" }`；重复 `decision_id` 返回 `200` 幂等结果 |
| `POST /api/v1/quickpick/proposals/{id}/undo` | 撤销决策 | 仅当处于 `undo_wait`（5 秒窗内）或 `rejected` / `deferred` 时允许放回牌堆顶部；已开始执行返回 `409 already_executing` |
| `POST /api/v1/quickpick/proposals/{id}/requeue` | 将稍后/跳过项放回牌堆 | 状态重置为 `pending` 并置顶 |
| `GET /api/v1/quickpick/history` | 查询已处理历史与执行进度 | 支持 `?decision=approve\|reject\|defer&limit=50` |
| `POST /api/v1/quickpick/propose` | 触发一次手动/调试巡检或写入提案 | 仅限本地/助手凭证调用，受去重与牌堆上限约束 |

### 5.2 助手工具契约（`contributes.assistant.tools`）

1. **`quickpick.propose`**：供 Persona 助手在巡检或处理事件时调用，提交一条结构化提案卡。扩展侧负责校验：
   - 必填字段完整且 `actions` 数量为 1–2 条；
   - `risk_level` 不超出允许范围（拒绝高风险/不可逆操作进入快选）；
   - 目标 `category` 未处于冷静期且牌堆未超上限；
   - 基于 `dedupe_key` 去重，避免重复推同一件事。
2. **`quickpick.taste_summary`**：供助手在生成新一轮提案前读取用户的偏好摘要（哪些类别批准率高、哪些类别处于冷静期），让主动提案越来越贴合个人口味。

---

## 6. 安全边界与防误触设计

1. **风险分级门禁**：
   - `minimal` / `low`：右滑后经过 5 秒撤销窗即可自动执行。
   - `medium`（如对外发飞书/邮件、改期他人日历）：卡片必须明文展示完整待发内容或改期对象，且执行层复用 Persona 现有的 `send_id` 幂等发信机制（`Send once`），确保不重复发送。
   - `high`（删除数据、转账、改权限/密钥）：**禁止进入快选牌堆**，必须回落到主对话标准审批流。
2. **过期自失效**：带有时效性的提案（如会议改期、航班改签、短期授权）必须设置 `expires_at`；超时后服务端自动标为 `expired`，即使用户在离线客户端误滑也不会执行过期动作。
3. **全链路审计**：所有批准执行均在执行前先落盘 `audit.jsonl`（含 `proposal_id`、`decision_id`、`exec_spec`、`result`），便于事后追溯。

---

## 7. 分阶段实施与测试计划

### Phase 1：Go 扩展 MVP（核心闭环）
- 基于 `sdk/examples/quicknotes` 搭建 `extensions/quickpick` 骨架与 `persona-extension.json`。
- 完成 `domain.go`、`store.go`（原子写 + 口味权重）、`api.go`（严格解码 + 幂等）与 `executor.go`（5 秒 Undo 窗口）。
- 完成 `page.go` 声明式三按钮页面与 `l10n`（`zh-Hans` / `en` / `ja`）。
- 补齐 `main_test.go`：覆盖严格 JSON 解码、幂等 `decision_id`、5 秒撤销窗竞态、冷静期触发、过期拦截。

### Phase 2：主动巡检与助手联动
- 接入 `quickpick.propose` / `quickpick.taste_summary` 工具与 `skills/proactive-proposal.md` 提示词。
- 订阅 `inbox.changed` 与 `session.all_stopped` 事件，配置晨间定时巡检与 `push.localized` 推送。

### Phase 3：原生级快选手势体验
- 将当前交互 Demo 中的三向拖拽物理手势、键盘快捷键（`←` / `↑` / `→` / `Z`）与「稍后微调抽屉」整合为 Web 端增强视图（通过 `features: ["quickpick"]` 条件启用）。
- 视社区反馈评估是否将卡片滑动手势沉淀为 Persona 通用扩展 UI 组件。
