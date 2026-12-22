---
name: macro-radar
description: 查询、同步并维护「宏观经济日历」Persona 扩展中的中美欧港经济数据、央行议息、政策窗口、五市场影响评估与自定义催化订阅。
---

# 宏观经济日历（macro-radar）

## 快速查询（优先用连接器只读工具）

当用户询问未来经济事件、近期已公布数据、五市场趋势或同步状态时，优先使用 Persona 连接器工具（无需审批）：

- `macroradar_upcoming`：查未来 N 天宏观与催化日程（支持 `days`、`region`、`theme`、`min_importance`、`watch_only`、`custom_only`）
- `macroradar_recent`：查近 N 天已公布实际值的宏观数据与美联储官方新闻稿
- `macroradar_detail`：按事件 ID 查单条完整详情
- `macroradar_impact_trend`：按月汇总五市场（美股、美债、金价、港股、A股）消息多空趋势、实盘基准收盘与核心驱动事件
- `macroradar_status`：查数据源健康度、关注地区与关注主题

## 本地管理接口（`macro-radar-api`）

需要**立即同步**、**新增/更新自定义催化事件**、**补充落地结果/备注**、**归档事件**或**管理周期规则**时，使用 `macro-radar-api`：

```bash
# 1. 查看概览与五市场趋势
macro-radar-api GET /summary
macro-radar-api GET '/impact?month=2026-12'

# 2. 按条件查询事件（days/region/theme/watch_only/custom_only/include_past）
macro-radar-api GET '/events?days=30&watch_only=1'
macro-radar-api GET '/releases?days=7&limit=20'
macro-radar-api GET /recurring

# 3. 立即触发一次外部数据源同步（无需确认）
macro-radar-api POST /sync '{}'

# 4. 新增一条自定义催化订阅（不传 id 为新增；传 id 为局部更新）
macro-radar-api POST /events '{
  "title": "美联储 FOMC 季度经济预测与点阵图",
  "date": "2027-03-18",
  "region": "US",
  "kind": "policy",
  "importance": 4,
  "themes": ["美债与利率", "黄金与贵金属"],
  "note": "重点跟踪点阵图利率路径中枢与资产负债表缩表节奏指引。",
  "pinned": true
}'

# 5. 更新已有事件的落地结果或备注
macro-radar-api POST /events '{
  "id": "custom_example_id",
  "actual": "维持利率不变",
  "note": "新闻发布会释放温和偏鸽信号。"
}'

# 6. 归档一条不再关注的事件
macro-radar-api POST /events/custom_example_id/archive '{}'

# 7. 新增或修改月度周期规则（day_of_month: 1-31 或 -1 表示月末最后一日）
macro-radar-api POST /recurring '{
  "title": "美国月度核心 CPI 通胀数据窗口",
  "region": "US",
  "kind": "data",
  "importance": 4,
  "day_of_month": 12,
  "hour": 20,
  "minute": 30,
  "themes": ["美债与利率", "美股与科技", "黄金与贵金属"],
  "note": "每月关注核心服务与房租通胀分项环比斜率。",
  "enabled": true
}'
```

## 默认关注主题标签

默认关注主题包括：`美债与利率`、`美股与科技`、`黄金与贵金属`、`港股与中概`、`A股与内需`、`能源与大宗`。写入自定义事件时可按需打上对应主题，以便触发高优先级收件箱提醒与每日简报注入。
