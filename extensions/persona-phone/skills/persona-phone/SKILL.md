---
name: persona-phone
description: 远程操控已配对的安卓手机执行多步界面任务，支持后台虚拟屏运行、小屏预览、短信验证码自动填入与只读截屏核验；敏感操作与支付保留手机端确认。
---

# Persona 手机操控

通过已配对的 Persona Android App 远程操控安卓手机，复用 Persona Hub 的模型供应商配置执行多步任务。

## 多设备路由与 `device` 参数规则（重要）

- **默认省略 `device` 参数**：除非用户明确点名某台特定手机（例如「在 ExamplePhone Alpha 上测」「在 ExamplePhone Beta 上截屏」），否则调用 `personaphone_run_task`、`personaphone_screenshot`、`personaphone_device_state` 等工具时**必须省略 `device` 参数**，交由扩展按统一 4 级优先级自动路由：
  1. 显式点名（用户明确指定设备 ID、型号或名称）；
  2. 发起消息的在线可操控安卓机（支持发起端设备透传时优先操控发消息的那台手机）；
  3. 扩展设置中的「默认操控设备（`default_device`）」（支持精确设备 ID 如 `dev_xxx` 或型号/名称关键词，若离线则清晰提示并安全回退）；
  4. 在线首位就绪设备。
- **严禁盲传列表首位**：禁止看到 `personaphone_list_devices` 列表第一位就将硬编码设备 ID 传入 `device` 参数，以免在多台安卓机在线时误控测试机。
- **配置默认操控设备**：可在「设置 › 扩展 › Persona 手机操控」中填写 `default_device`，或在「手机操控控制台」一键设为默认。

## 常用工具

- **发现与检查**：`personaphone_list_devices`、`personaphone_doctor`、`personaphone_device_state`、`personaphone_screenshot`（只读抓屏核验当前界面与画面亮度）。
- **执行与跟踪**：`personaphone_run_task`（建议传小写 UUID `request_id` 防重；可选传 `max_steps` 覆盖步数上限，范围 `5–60`，优先级：`入参 max_steps > 扩展配置 default_max_steps > 默认 40`，跨月日历或长列表任务可适当调大）、`personaphone_wait_task`（显式传 `timeout_s: 25`）、`personaphone_task_status`、`personaphone_answer`、`personaphone_steer_task`、`personaphone_cancel_task`。
- **历史与复盘**：`personaphone_list_tasks`、`personaphone_export_task`。

## 模型与安全边界

- **模型与步数配置**：全局模型切换路径为「设置 › 模型 › 模型配置 › `extension.persona-phone`」；也可在「设置 › 扩展 › Persona 手机操控」中填写 `preferred_models` 指定优先模型列表，或调整 `default_max_steps`（`10–60`，默认 `40`）。常规步骤采用纯文本无障碍树低延迟执行，遇到同屏停滞、自定义日历/日期选择器、复杂 WebView/稀疏无障碍树，或无障碍树只剩系统状态栏/导航栏时会自动按需截取最高 1440px 截图交由支持视觉的模型定位（无可用 @eN 锚点时按截图像素坐标规划，由扩展确定性换算到物理屏幕）；若绑定模型不支持图片输入则自动回退纯文本模式并在步骤摘要留痕。
- **手机端门禁与非侵入介入**：通知验证码自动登录、真实付款拦截由手机端「设置 › 连接器 › 这台手机」本地控制；遇到滑块验证码、生物识别或支付确认时绝不自动强切前台，而是通过边缘胶囊脉冲与高优通知提醒用户在原地虚拟屏浮层或主动切全屏完成，完成后点「已完成，交回控制」自动归位续跑。
- **截图被省略或遮挡**：屏幕上有已取出的验证码时，手机端会遮挡验证码或整张省略截图（如 `verification_code_on_screen`）。工具结果写明「No screenshot this time」时，只依据无障碍树判断，不要声称看到了截图。
- **导航方式**：始终使用自然语言描述目标 App 与正常点击路径，不构造应用内部跳转链接。
- **安全粘贴（paste）**：普通输入框仍优先 `input_text` 一次写入；只有自定义 View 等非敏感输入框拒绝 `input_text` 时，且本次 `personaphone_run_task` 由调用方传入了 `clipboard_sha256`（与经 Persona 剪贴板工具写入手机剪贴板的文案逐字节对应的小写 SHA-256），规划提示词才会出现「Verified clipboard paste is ARMED」，此时才允许 `action="paste"`。扩展与手机会双重核验剪贴板哈希、目标聚焦与字段类型；密码、PIN、验证码、滑块/CAPTCHA 字段一律禁止粘贴。不要自己长按点系统「粘贴」、不要点输入法剪贴板候选或键盘按键；没有 ARMED 提示或设备不支持 `safe_paste` 时直接 `hand_to_user`。
