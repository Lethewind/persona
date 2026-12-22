---
name: persona-adb
description: 通过局域网内 Persona 节点上的 adb 直接操控安卓手机：高速 shell、截图、UI 树、点击滑动、中文长按粘贴与安装 APK。用于无障碍通道写不进的自绘输入框和需要低延迟直连的场景。
---

# Persona ADB 直连

本扩展通过一台与手机同一局域网、已配对无线调试的 Persona 节点（通常是 Mac）执行**本机 adb**。链路短、延迟低（实测约 40ms），不经过规划模型逐步决策，由你直接组合原子工具。

## 路由规则

- 除非用户明确指定设备，**省略 `serial`**：扩展在唯一一台 `state=device` 的设备上执行；多台在线时会要求显式 serial 或在设置里配 `allowed_serials`。
- 先用 `personaadb_devices` / `personaadb_doctor` 确认节点、adb 与设备状态；`unauthorized` 时让用户在手机上点「允许调试」。
- `adb devices` 为空但手机「无线调试」开着：先调只读的 `personaadb_mdns`（节点主机执行 `adb mdns services`）获取手机自广播的 `_adb-tls-connect._tcp` 端点；有端点则调 `personaadb_connect(address="host:port")` 后再 `personaadb_devices`。mDNS 无结果时，向用户索取「无线调试」页显示的 `IP:端口`。**不要猜端口**；Mac 上的 adbkey 通常已授权，connect 后一般直接 `device`；若 `unauthorized` 再请用户在手机上点允许。若要求重新配对，配对码由用户本人在节点终端执行 `adb pair <ip:配对端口>`（配对码不经过扩展）。
- 节点离线或手机离开局域网时，工具会返回 `node_*` / 不可达错误：此时改用 `personaphone_*`（云端 relay）降级，并告知用户。

## 中文输入（重要，按实测顺序）

对闲鱼这类自绘描述框，`input text` 不支持中文，`keyevent 279`（KEYCODE_PASTE）**实测完全无反应**。已验证成功的路径是：

1. `personaadb_text`（传 `text/x/y`，x/y 是目标输入框中心坐标）。它内部依次：写手机剪贴板 → 点框聚焦 → 同点长按 → `uiautomator dump` 找系统「粘贴」菜单坐标 → 点菜单 → 返回步骤轨迹。
2. 若 `personaadb_text` 返回 `paste_menu_not_found`：先用 `personaadb_ui_tree` 看当前层级，必要时 `personaadb_screenshot` 看菜单是否出现；可调整 `long_press_ms` 或坐标重试一次。
3. **HyperOS OS3.0 / Android 16（实测 23116PN5BC）两个系统限制**：
   - `cmd clipboard set` 退出码为 0 但 stderr 是 `No shell command implementation.`，剪贴板实际没写；扩展现在会把它判为失败（`clipboard_unsupported`），不会再误报成功。此时可让另一通道（如前台 Persona App 的剪贴板工具）先写剪贴板，再对 `personaadb_text` 传 `clipboard_external=true`。
   - 搜狗/系统 IME 的浮动「粘贴 / 常用语 / 自动填充」菜单**不进 `uiautomator dump`**。截图读出「粘贴」中心坐标后，对 `personaadb_text` 传 `paste_x/paste_y`（坐标必须来自当帧截图，不要猜）；返回 `path=menu_coord`。
4. 仍失败：`use_adbkeyboard=true` 走 ADBKeyboard base64 广播（扩展会先检查 `com.android.adbkeyboard` 是否已安装；未安装直接返回 `adbkeyboard_unavailable`，不会被 `result=0` 假成功骗过）；再不行请用户本人粘贴，或改用 persona-phone safe_paste。
5. **粘贴后必须核验**：`personaadb_text` 现在尽量回传 `readback`（聚焦 EditText 文本）并做归一化包含校验；读不到节点时仍必须用 `personaadb_ui_tree` 或截图确认，长文本核对首尾与字数，不要只凭命令退出码判断。

坐标获取：优先 `personaadb_ui_tree` 中目标节点的 `bounds` 中心；自绘控件节点稀疏时用截图按像素估算（注意截图分辨率与 `wm size` 一致）。

## 工具使用纪律

- `personaadb_shell` 是通用通道，**没有命令黑名单**，但你要对命令后果负责：
  - 删除/卸载、`pm clear`、改 `settings put secure`/授权/IME、安装 APK、重启、支付与发布类操作，会触发确认卡；卡片列出完整命令，用户批准前不要换写法绕过。
  - 密码、锁屏 PIN、验证码、人脸/指纹、支付最终确认：**不要尝试读取或代填**，暂停并请用户本人在手机上完成。
- 优先用结构化原子工具（tap/swipe/key/text/screenshot/ui_tree）而不是手写 `input` 命令，减少坐标和转义错误；复杂命令才用 shell。
- 写操作默认串行：扩展对同一 serial 有租约，不要并行发多个写调用。
- 每次操作后用截图或 UI 树确认结果，尤其点击/粘贴/安装后。
- 不要执行 `adb kill-server`、不要把 adb server 暴露到网络、不要读取或外传 `~/.android/adbkey`。

## 与 persona-phone 共存

两者可能同时安装并都能控同一台手机。**一个任务只选一个后端**：ADB 在线且目标是快速/中文输入时用本扩展；需要后台虚拟屏、云端跨网、验证码门禁时用 persona-phone。开始 ADB 写操作前，若不确定 persona-phone 是否有任务在跑，先问用户或查 `personaphone_list_tasks`，避免两边同时操作同一台手机。

## 审计与断开

- 所有工具调用写入本机审计日志（命令 argv、确认方式、结果、输出哈希），可用 `personaadb_audit` 查看。
- 用户要求停止时调用 `personaadb_disconnect`，它会断开无线端点并释放租约。
