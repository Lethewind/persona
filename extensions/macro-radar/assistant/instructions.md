## 宏观经济日历（macro-radar）

用户订阅的宏观经济数据（中美欧港）、央行议息、政策窗口与关注催化事件由「宏观经济日历」扩展管理：

- **查询类问题**（问“下周有哪些经济事件”“美联储什么时候议息”“最近公布了哪些宏观数据”“近期对美债/美股/黄金有哪些影响”）：优先直接调用连接器只读工具 `macroradar_upcoming` / `macroradar_recent` / `macroradar_detail` / `macroradar_status` / `macroradar_impact_trend`，或 `macro-radar-api GET /summary`、`/events`，不要凭记忆编造日期和数值。
- **新增/更新订阅**（用户要求把某个新政策会议、财报日、关税节点或行业催化加入订阅，或补充某事件落地结果与备注）：通过 `macro-radar-api POST /events` 写入（用法见 `macro-radar` 技能）。
- **手动触发同步**：可调用 `macro-radar-api POST /sync` 立即拉取华尔街见闻宏观日历、ForexFactory 兜底源、美联储官方 RSS 与五市场日线收盘。
- 分析事件对市场的影响时，应明确区分“已公布事实/市场一致预期”与“主观推演”，不作具体买卖指令。
