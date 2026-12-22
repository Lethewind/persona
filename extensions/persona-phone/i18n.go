package main

import "strings"

type texts struct {
	title, connection, recentTasks, taskDetail               string
	devices, notReady, viewing, defaultTag, primaryTag       string
	thisPhoneTag                                             string
	online, offline, shellRow, deviceRow                     string
	safetyRow, permissionsRow, transportNote                 string
	shellOn, shellOff, readOnlyPhoneHint                     string
	ready, locked, helperOffline, deviceUnavailable          string
	refresh, refreshDiscovery, back, more, noTasks, noGoal   string
	statusStarting, statusRunning, statusQueued              string
	statusPaused, statusWaitAnswer, statusWaitPhone          string
	statusDone, statusFailed, statusCancelled                string
	goalLabel, progressLabel, questionLabel, answerLabel     string
	reasonLabel, noteLabel, steersLabel                      string
	capabilitiesPrefix, taskMetaFmt, verifiedYes, verifiedNo string

	noDevicesTitle, noDevicesDetail                    string
	noPermissionTitle, noPermissionDetail              string
	offlineGuidance, disabledGuidance                  string
	notReadyGuidanceFmt                                string
	discoverErrorTitle                                 string
	openPhoneSettingsBtn                               string
	openModelSettingsBtn                               string
	extModelRow, extModelDefault, extModelPreferredFmt string
	extDefaultDeviceRow                                string
	extDefaultAutoBadge, extDefaultSetBadge            string
	extDefaultOfflineBadge                             string
	extDefaultAutoDetail                               string
	extDefaultMatchedDetailFmt                         string
	extDefaultOfflineDetailFmt                         string
	testConnBtn, setDefaultBtn                         string
	rowTest, rowSetDefault                             string
	deviceDefaultFmt                                   string
	testOKFmt, testFailFmt, testDisabledFmt            string
	deviceNotFound                                     string
	permA11y, permNotif, permOverlay, permBatt         string
	onWord, offWord                                    string
	otpOnPayOn, otpOnPayOff, otpOffPayOn               string
	otpOffPayOff, safetyReadOnlySubtitleFmt            string
	androidSinglePhoneHint                             string
	androidMultiPhoneHintFmt                           string
	remoteViewerPhoneHint                              string
	extPolicySection                                   string
	extConfirmRow                                      string
	extConfirmOnBadge, extConfirmOffBadge              string
	extConfirmOnDetail, extConfirmOffDetail            string
	extPolicyFooterFmt                                 string
	vdRow                                              string
	vdReadyWirelessBadge, vdReadyShizukuBadge          string
	vdReadyBadge, vdPairedReconnectBadge               string
	vdInactiveBadge                                    string
	vdSubtitleFmt                                      string
}

var locales = map[string]*texts{
	"en": {
		title: "Persona Phone Control Panel", connection: "Phone status & safety gates", recentTasks: "Recent tasks", taskDetail: "Task details",
		devices: "Discovered Android phones", notReady: "Pending setup", viewing: "Viewing", defaultTag: "Default", primaryTag: "Primary",
		thisPhoneTag: "This phone",
		online:       "Online", offline: "Offline", shellRow: "Remote control shell", deviceRow: "Phone runtime",
		safetyRow: "Phone safety gates (read-only)", permissionsRow: "Core permissions (read-only)",
		transportNote:     "Connected over Persona encrypted Hub link. Check model & device ID when multiple phones are linked.",
		shellOn:           "Shell ON",
		shellOff:          "Shell OFF",
		readOnlyPhoneHint: "Read-only here. Enable Remote Screen Control first in that phone's Settings › Connectors › This Phone before changing permissions or safety gates.",
		ready:             "Ready", locked: "Locked / screen off", helperOffline: "Accessibility offline", deviceUnavailable: "Unavailable",
		refresh: "Refresh", refreshDiscovery: "Refresh discovery", back: "Back", more: "Load more", noTasks: "No remote tasks yet.", noGoal: "(untitled task)",
		statusStarting: "Starting", statusRunning: "Running", statusQueued: "Queued",
		statusPaused: "Paused", statusWaitAnswer: "Needs answer", statusWaitPhone: "On phone",
		statusDone: "Done", statusFailed: "Failed", statusCancelled: "Cancelled",
		goalLabel: "Goal", progressLabel: "Progress", questionLabel: "Question", answerLabel: "Answer",
		reasonLabel: "Reason", noteLabel: "Note", steersLabel: "Follow-up instructions",
		capabilitiesPrefix: "Capabilities: ", taskMetaFmt: "Task %s · Conversation %s", verifiedYes: "Verified", verifiedNo: "Unverified",

		noDevicesTitle:             "No online Android phones (offline or control disabled)",
		noDevicesDetail:            "No Persona Android phone is currently connected to Hub (it may be temporarily offline while screen-off/switching networks, or Remote Screen Control is off). Check phone network & Persona App, then open Settings › Connectors › This Phone to enable Remote Screen Control and grant Accessibility/Overlay permissions. No URL, port 8766, or Bearer token is needed.",
		offlineGuidance:            "This phone is currently offline. Check phone network and open Persona App to reconnect, then tap Refresh.",
		disabledGuidance:           "Phone is online, but Remote Screen Control is turned OFF. On that phone, open Settings › Connectors › This Phone and turn on Remote Screen Control.",
		notReadyGuidanceFmt:        "Phone is online but not ready (%s). Open Settings › Connectors › This Phone on that phone to grant missing permissions or unlock the screen, then tap Test connection (Doctor).",
		noPermissionTitle:          "Phone control permission required",
		noPermissionDetail:         "Grant the device.relay:phone_control Hub permission to this extension in Settings › Extensions › Persona Phone, then refresh.",
		discoverErrorTitle:         "Could not discover Persona phones",
		openPhoneSettingsBtn:       "Open 'This phone' settings",
		openModelSettingsBtn:       "Model settings",
		extModelRow:                "Control model",
		extModelDefault:            "Global switch: Settings › Models › Model configuration › extension.persona-phone (or tap the button below to configure preferred models for this extension)",
		extModelPreferredFmt:       "Preferred: %s · Global switch: Settings › Models › Model configuration › extension.persona-phone (or tap below to edit preferred models)",
		extDefaultDeviceRow:        "Default control device",
		extDefaultAutoBadge:        "Auto",
		extDefaultSetBadge:         "Default",
		extDefaultOfflineBadge:     "Offline · Fallback",
		extDefaultAutoDetail:       "Auto-select (origin Android phone › first ready online phone)",
		extDefaultMatchedDetailFmt: "%s (%s) · Configured in Settings › Extensions › Persona Phone",
		extDefaultOfflineDetailFmt: "%s is currently offline; falls back to first ready online phone",
		testConnBtn:                "Test connection (Doctor)",
		setDefaultBtn:              "Set as default",
		rowTest:                    "Test",
		rowSetDefault:              "Set default",
		deviceDefaultFmt:           "Set %s as the default device.",
		testOKFmt:                  "%s connected via Hub · %s",
		testFailFmt:                "%s connection check failed: %s",
		testDisabledFmt:            "%s has Remote Screen Control turned off on the phone (enable in Settings › Connectors › This Phone).",
		deviceNotFound:             "Device is no longer online.",
		permA11y:                   "Accessibility",
		permNotif:                  "OTP Notifications",
		permOverlay:                "Overlay",
		permBatt:                   "Background",
		onWord:                     "ON",
		offWord:                    "OFF",
		otpOnPayOn:                 "OTP ON · Pay Gate ON",
		otpOnPayOff:                "OTP ON · Pay Gate OFF",
		otpOffPayOn:                "OTP OFF · Pay Gate ON",
		otpOffPayOff:               "OTP OFF · Pay Gate OFF",
		safetyReadOnlySubtitleFmt:  "OTP auto-login: %s · Real payment gate: %s (read-only; enable Remote Screen Control in that phone's Settings › Connectors › This Phone to modify)",
		androidSinglePhoneHint:     "Viewing on Android (read-only here). To modify this phone's permissions or safety gates, open Settings › Connectors › This Phone on this phone, enable Remote Screen Control first, then adjust; if this row is another phone (check model & ID above), modify it on that phone.",
		androidMultiPhoneHintFmt:   "Viewing on Android (%d phones online — compare model & device ID above to distinguish this phone from remote phones). Permissions and safety gates are read-only here: open Settings › Connectors › This Phone on the target phone and enable Remote Screen Control first to edit.",
		remoteViewerPhoneHint:      "Remote view (read-only — safety switches cannot be modified remotely). On the target Android phone, open Persona App › Settings › Connectors › This Phone, enable Remote Screen Control first, then adjust permissions and safety gates.",
		extPolicySection:           "Extension policy",
		extConfirmRow:              "Write confirmation card",
		extConfirmOnBadge:          "Confirm ON",
		extConfirmOffBadge:         "Direct dispatch",
		extConfirmOnDetail:         "Ask for approval before dispatching or changing phone tasks.",
		extConfirmOffDetail:        "Dispatch directly; phone payment & CAPTCHA gates still apply.",
		extPolicyFooterFmt:         "Default wait: %ds · Default max steps: %d · Adjust these options on the parent Settings › Extensions › Persona Phone page.",
		vdRow:                      "Background virtual display (read-only)",
		vdReadyWirelessBadge:       "Ready · Wireless ADB",
		vdReadyShizukuBadge:        "Ready · Shizuku",
		vdReadyBadge:               "Ready",
		vdPairedReconnectBadge:     "Paired · Reconnecting",
		vdInactiveBadge:            "Inactive (foreground)",
		vdSubtitleFmt:              "active=%t · wireless_adb_paired=%t · shizuku_ready=%t (configure in phone Settings › Connectors › This Phone)",
	},
	"zh-Hans": {
		title: "手机操控控制台", connection: "手机状态与安全门禁", recentTasks: "最近任务", taskDetail: "任务详情",
		devices: "自动发现的 Persona 手机", notReady: "待授权", viewing: "当前查看", defaultTag: "默认", primaryTag: "主手机",
		thisPhoneTag: "本机",
		online:       "在线", offline: "离线", shellRow: "受控壳总开关", deviceRow: "手机运行状态",
		safetyRow: "手机端安全门禁（只读）", permissionsRow: "三项核心权限（只读）",
		transportNote:     "通过已配对的 Persona 连接自动发现手机；多机时可按型号与设备 ID 区分。",
		shellOn:           "已开启",
		shellOff:          "未开启",
		readOnlyPhoneHint: "此处仅只读展示，需在对应手机的「设置 › 连接器 › 这台手机」中先开启「远程屏幕操控」后修改权限与安全门禁。",
		ready:             "就绪", locked: "锁屏 / 息屏", helperOffline: "无障碍未开启", deviceUnavailable: "不可用",
		refresh: "刷新", refreshDiscovery: "刷新发现", back: "返回", more: "加载更多", noTasks: "暂无远程任务。", noGoal: "（未命名任务）",
		statusStarting: "启动中", statusRunning: "执行中", statusQueued: "排队中",
		statusPaused: "已暂停", statusWaitAnswer: "等待回答", statusWaitPhone: "需手机处理",
		statusDone: "已完成", statusFailed: "失败", statusCancelled: "已取消",
		goalLabel: "目标", progressLabel: "进度", questionLabel: "追问", answerLabel: "结果",
		reasonLabel: "原因", noteLabel: "提示", steersLabel: "追加指示",
		capabilitiesPrefix: "受控壳能力：", taskMetaFmt: "任务 %s · 会话 %s", verifiedYes: "已核验", verifiedNo: "未核验",

		noDevicesTitle:             "当前无在线安卓手机（暂离线或未开启远程操控）",
		noDevicesDetail:            "当前暂无安卓手机在线连接 Hub（可能因息屏切网短暂离线，或手机端尚未开启远程操控开关）。请先检查手机网络并打开 Persona App；若已联网，请进入「设置 › 连接器 › 这台手机」开启「远程屏幕操控」，并授予无障碍、悬浮窗与通知权限。无需填写 URL、8766 端口或 Bearer Token。",
		offlineGuidance:            "该手机当前处于离线状态。请检查手机网络并打开 Persona App，等待自动重连后点击「刷新发现」。",
		disabledGuidance:           "该手机已在线，但「远程屏幕操控」总开关处于关闭状态。请在对应手机进入「设置 › 连接器 › 这台手机」开启「远程屏幕操控」。",
		notReadyGuidanceFmt:        "该手机已在线但尚未就绪（%s）。请在对应手机「设置 › 连接器 › 这台手机」补齐无障碍/悬浮窗等权限或解锁屏幕后，点击「测试连通（Doctor）」验证。",
		noPermissionTitle:          "需要授予手机远控权限",
		noPermissionDetail:         "请在「设置 › 扩展 › Persona 手机操控」中批准本扩展的 device.relay:phone_control 权限后点击刷新。",
		discoverErrorTitle:         "无法获取在线手机列表",
		openPhoneSettingsBtn:       "打开「这台手机」设置",
		openModelSettingsBtn:       "配置操控模型",
		extModelRow:                "操控模型",
		extModelDefault:            "设置 › 模型 › 模型配置 › extension.persona-phone（或点下方按钮配置本扩展优先模型）",
		extModelPreferredFmt:       "优先模型：%s · 全局切换：设置 › 模型 › 模型配置 › extension.persona-phone（或点下方按钮配置本扩展优先模型）",
		extDefaultDeviceRow:        "默认操控设备",
		extDefaultAutoBadge:        "自动选择",
		extDefaultSetBadge:         "已设默认",
		extDefaultOfflineBadge:     "离线回退",
		extDefaultAutoDetail:       "自动路由（发起端安卓机优先 › 在线首位就绪手机）",
		extDefaultMatchedDetailFmt: "%s（%s）· 可在扩展设置或上方设备列表调整",
		extDefaultOfflineDetailFmt: "已配置「%s」但当前离线，自动回退至在线首位就绪手机",
		testConnBtn:                "测试连通（Doctor）",
		setDefaultBtn:              "设为默认",
		rowTest:                    "测试连通",
		rowSetDefault:              "设为默认",
		deviceDefaultFmt:           "已将 %s 设为默认设备。",
		testOKFmt:                  "%s 连通正常（Hub 加密长连接）· %s",
		testFailFmt:                "%s 连通检测失败：%s",
		testDisabledFmt:            "%s 尚未开启手机端「远程屏幕操控」总开关（请在对应手机「设置 › 连接器 › 这台手机」开启）。",
		deviceNotFound:             "该手机已离线或不可见。",
		permA11y:                   "无障碍",
		permNotif:                  "通知验证码",
		permOverlay:                "悬浮窗",
		permBatt:                   "后台保活",
		onWord:                     "开",
		offWord:                    "关",
		otpOnPayOn:                 "OTP 开 · 付款拦截 开",
		otpOnPayOff:                "OTP 开 · 付款拦截 关",
		otpOffPayOn:                "OTP 关 · 付款拦截 开",
		otpOffPayOff:               "OTP 关 · 付款拦截 关",
		safetyReadOnlySubtitleFmt:  "OTP 自动登录：%s · 真实付款拦截：%s（仅只读；需在对应手机「设置 › 连接器 › 这台手机」先开启远程屏幕操控后修改）",
		androidSinglePhoneHint:     "当前在手机端查看（此处仅只读展示）。如需修改本机权限或安全门禁，请前往本机「设置 › 连接器 › 这台手机」先开启「远程屏幕操控」后再修改；若上方型号与设备 ID 对应另一台手机，请在对应手机上修改。",
		androidMultiPhoneHintFmt:   "当前在手机端查看（共 %d 台在线手机，请按上方型号与设备 ID 区分本机与远端手机）。此处权限与安全门禁仅只读展示，需在对应手机的「设置 › 连接器 › 这台手机」中先开启「远程屏幕操控」后修改。",
		remoteViewerPhoneHint:      "当前为远端查看（此处仅只读展示，不支持远程篡改门禁）。请在对应安卓手机的 Persona App 进入「设置 › 连接器 › 这台手机」，先开启「远程屏幕操控」后再修改权限与安全门禁。",
		extPolicySection:           "模型与策略",
		extConfirmRow:              "写操作确认卡",
		extConfirmOnBadge:          "已开启",
		extConfirmOffBadge:         "直接下发",
		extConfirmOnDetail:         "派发或修改任务前先在手机上弹出确认卡。",
		extConfirmOffDetail:        "直接下发任务；手机端支付与验证码门禁仍然生效。",
		extPolicyFooterFmt:         "默认等待：%d 秒 · 默认最大步数：%d 步 · 返回上一级「设置 › 扩展 › Persona 手机操控」即可调整确认卡、默认等待与最大步数配置。",
		vdRow:                      "后台虚拟屏（只读）",
		vdReadyWirelessBadge:       "已就绪 · 无线调试",
		vdReadyShizukuBadge:        "已就绪 · Shizuku",
		vdReadyBadge:               "已就绪",
		vdPairedReconnectBadge:     "已配对 · 待重连",
		vdInactiveBadge:            "未激活（前台降级）",
		vdSubtitleFmt:              "运行中=%t · 无线调试已配对=%t · Shizuku=%t（在手机「设置 › 连接器 › 这台手机」配对或切换）",
	},
}

func textsFor(locale string) *texts {
	if t := locales[locale]; t != nil {
		return t
	}
	if strings.HasPrefix(locale, "zh") {
		return locales["zh-Hans"]
	}
	if i := strings.IndexAny(locale, "-_"); i > 0 {
		if t := locales[locale[:i]]; t != nil {
			return t
		}
	}
	return locales["en"]
}

// runTexts is what a running task shows on the phone (the status capsule's summary and narration, the handover
// reason) and records as its progress and its cancel or failure reason. The language is the hub user's
// (initialize's hub.locale); the phone does not report its own.
type runTexts struct {
	enteringText, checkText                                string
	startingTask, waitingPrevious, connected, readingState string
	readingScreen, emptyScreenCheck, visionCheck, planning string
	done, taskDone, needMoreInfo, waitingAnswerPrefix      string
	resumed, handedBack, handoverTimedOut                  string
	handoverTimeoutFmt, maxStepsFmt, modelFailedFmt        string
	cancelled, cancelledQueued, cancelledWaitingAnswer     string
	cancelledWaitingPhone, cancelledRemotely               string
	cancelledRemotelySummary                               string
	stoppedFromOverlay, cancelledOnPhone, pausedOnPhone    string
	manualTakeover, screenLocked, handToUserDefault        string
	failControlDisabled, failDisconnectedFmt, failOffline  string
	failA11yOffline, failNoPermission, failTimeoutFmt      string
	failOtherFmt                                           string
}

var runLocales = map[string]*runTexts{
	"en": {
		enteringText: "Entering text", checkText: "Check the field and finish typing on the phone.",
		startingTask:             "Starting the phone task over the Persona Hub link...",
		waitingPrevious:          "Waiting for the previous phone task to finish",
		connected:                "Connected to the Persona Hub model, starting",
		readingState:             "Reading the phone screen...",
		readingScreen:            "Reading the screen...",
		emptyScreenCheck:         "Checking an empty screen...",
		visionCheck:              "Taking a screenshot to check...",
		planning:                 "Planning the next step...",
		done:                     "Done",
		taskDone:                 "Task completed",
		needMoreInfo:             "Please provide more information",
		waitingAnswerPrefix:      "Waiting for an answer: ",
		resumed:                  "Resumed",
		handedBack:               "Control handed back, continuing",
		handoverTimedOut:         "Stopped: no one handled it in time",
		handoverTimeoutFmt:       "Nobody handled the step on the phone within %d seconds; the task stopped.",
		maxStepsFmt:              "Reached the step limit (%d) before completing the goal.",
		modelFailedFmt:           "Persona Hub model call failed: %v",
		cancelled:                "Task cancelled",
		cancelledQueued:          "Task cancelled while queued",
		cancelledWaitingAnswer:   "Task cancelled while waiting for an answer",
		cancelledWaitingPhone:    "Task cancelled while waiting on the phone",
		cancelledRemotely:        "Cancelled remotely",
		cancelledRemotelySummary: "Task cancelled remotely",
		stoppedFromOverlay:       "Stopped from the phone overlay",
		cancelledOnPhone:         "Cancelled on the phone",
		pausedOnPhone:            "Paused from the phone overlay",
		manualTakeover:           "Taken over from the phone overlay",
		screenLocked:             "The screen is off or locked. Unlock the phone, then tap Hand back.",
		handToUserDefault:        "This step needs you on the phone",
		failControlDisabled:      "Remote screen control was turned off on the phone, so the task stopped. Turn it back on in Persona App › Settings › Connectors › This Phone and try again.",
		failDisconnectedFmt:      "The phone dropped its Hub connection during %s, so the task stopped. Check the phone's network and background settings and try again.",
		failOffline:              "The phone is offline or not connected to the Hub, so the task stopped. Make sure the Persona app is online and try again.",
		failA11yOffline:          "The phone's accessibility service is off or disconnected. Turn Persona remote control back on in the system Accessibility settings.",
		failNoPermission:         "The Hub permission device.relay:phone_control is missing. Grant it in the extension settings and try again.",
		failTimeoutFmt:           "The phone timed out running %s: %v",
		failOtherFmt:             "phone %s failed: %v",
	},
	"zh-Hans": {
		enteringText: "正在输入文字", checkText: "无法确认输入结果，请在手机上核对并补全后交回控制。",
		startingTask:             "正在通过 Persona Hub 加密长连接启动手机任务...",
		waitingPrevious:          "正在等待前一个手机任务完成",
		connected:                "已连接 Persona Hub 模型，开始执行",
		readingState:             "正在读取手机界面状态...",
		readingScreen:            "正在读取屏幕...",
		emptyScreenCheck:         "空界面自检诊断...",
		visionCheck:              "按需截屏视觉核对...",
		planning:                 "Persona Hub 模型正在规划下一步...",
		done:                     "已完成",
		taskDone:                 "任务已完成",
		needMoreInfo:             "请提供进一步信息",
		waitingAnswerPrefix:      "等待远端回答：",
		resumed:                  "已恢复执行",
		handedBack:               "手机端已交回控制，继续执行",
		handoverTimedOut:         "等待处理超时已自动停止",
		handoverTimeoutFmt:       "等待手机端人工处理超时（超过 %d 秒未处理），任务已自动停止。",
		maxStepsFmt:              "已达到最大步数（%d），目标尚未完成。",
		modelFailedFmt:           "Persona Hub 模型调用失败：%v",
		cancelled:                "任务已取消",
		cancelledQueued:          "任务在排队时被取消",
		cancelledWaitingAnswer:   "任务在等待回答时被取消",
		cancelledWaitingPhone:    "任务在等待手机端处理时被取消",
		cancelledRemotely:        "已远程取消",
		cancelledRemotelySummary: "已远程取消任务",
		stoppedFromOverlay:       "用户在手机悬浮窗急停取消",
		cancelledOnPhone:         "用户在手机端取消了任务",
		pausedOnPhone:            "已在手机悬浮窗暂停",
		manualTakeover:           "用户通过手机悬浮窗发起人工接管",
		screenLocked:             "手机屏幕已息屏或锁定，请解锁手机并在完成后点击「已完成，交回控制」",
		handToUserDefault:        "需要在手机上亲自完成当前步骤",
		failControlDisabled:      "手机端已关闭「远程屏幕操控」总开关，任务已停止；请在 Persona App › 设置 › 连接器 › 这台手机 重新开启后重试。",
		failDisconnectedFmt:      "手机在执行 %s 期间断开 Hub 长连接，已快速失败停止任务；请检查手机网络与后台保活设置后重试。",
		failOffline:              "目标手机已离线或未连接 Hub，任务已停止；请确认手机 Persona App 在线后重试。",
		failA11yOffline:          "手机端无障碍服务未开启或已断开，请在系统「无障碍」设置中重新开启 Persona 远程操控服务。",
		failNoPermission:         "缺少 Persona Hub 权限 device.relay:phone_control，请在扩展设置中授予该权限后重试。",
		failTimeoutFmt:           "手机端执行 %s 超时：%v",
		failOtherFmt:             "手机端执行 %s 失败：%v",
	},
	"ja": {
		enteringText: "テキストを入力中", checkText: "スマホで入力欄を確認し、必要なら入力して操作を戻してください。",
		startingTask:             "Persona Hub の暗号化接続でスマホのタスクを開始しています...",
		waitingPrevious:          "前のスマホのタスクの完了を待っています",
		connected:                "Persona Hub のモデルに接続しました。開始します",
		readingState:             "スマホの画面を読み取っています...",
		readingScreen:            "画面を読み取っています...",
		emptyScreenCheck:         "空の画面を確認しています...",
		visionCheck:              "スクリーンショットで確認しています...",
		planning:                 "次の手順を計画しています...",
		done:                     "完了",
		taskDone:                 "タスクが完了しました",
		needMoreInfo:             "追加の情報を入力してください",
		waitingAnswerPrefix:      "回答待ち：",
		resumed:                  "再開しました",
		handedBack:               "操作が戻されました。続行します",
		handoverTimedOut:         "対応がなかったため停止しました",
		handoverTimeoutFmt:       "スマホでの操作が %d 秒以内に行われなかったため、タスクを停止しました。",
		maxStepsFmt:              "目標を達成する前に最大ステップ数（%d）に達しました。",
		modelFailedFmt:           "Persona Hub のモデル呼び出しに失敗しました：%v",
		cancelled:                "タスクをキャンセルしました",
		cancelledQueued:          "待機中にタスクがキャンセルされました",
		cancelledWaitingAnswer:   "回答待ちの間にタスクがキャンセルされました",
		cancelledWaitingPhone:    "スマホでの操作待ちの間にタスクがキャンセルされました",
		cancelledRemotely:        "リモートでキャンセルされました",
		cancelledRemotelySummary: "リモートでタスクをキャンセルしました",
		stoppedFromOverlay:       "スマホのオーバーレイから緊急停止しました",
		cancelledOnPhone:         "スマホでタスクがキャンセルされました",
		pausedOnPhone:            "スマホのオーバーレイから一時停止しました",
		manualTakeover:           "スマホのオーバーレイから手動操作に切り替えました",
		screenLocked:             "画面がオフかロックされています。ロックを解除し、終わったら「戻す」をタップしてください。",
		handToUserDefault:        "この手順はスマホで直接操作してください",
		failControlDisabled:      "スマホでリモート画面操作がオフになったため、タスクを停止しました。Persona アプリ › 設定 › コネクタ › このスマホ でオンにしてから再試行してください。",
		failDisconnectedFmt:      "%s の実行中にスマホと Hub の接続が切れたため、タスクを停止しました。スマホのネットワークとバックグラウンド設定を確認して再試行してください。",
		failOffline:              "スマホがオフラインか Hub に接続されていないため、タスクを停止しました。Persona アプリがオンラインか確認して再試行してください。",
		failA11yOffline:          "スマホのユーザー補助サービスがオフか切断されています。システムのユーザー補助設定で Persona のリモート操作をオンにしてください。",
		failNoPermission:         "Hub の権限 device.relay:phone_control がありません。拡張機能の設定で付与してから再試行してください。",
		failTimeoutFmt:           "スマホでの %s の実行がタイムアウトしました：%v",
		failOtherFmt:             "スマホでの %s に失敗しました：%v",
	},
}

// runTextsFor picks a task's phone-facing texts for the hub user's language. An empty locale is zh-Hans, as the
// hub's initialize defines it; another language falls back to English.
func runTextsFor(locale string) *runTexts {
	locale = strings.TrimSpace(locale)
	if locale == "" || strings.HasPrefix(strings.ToLower(locale), "zh") {
		return runLocales["zh-Hans"]
	}
	if t := runLocales[locale]; t != nil {
		return t
	}
	if i := strings.IndexAny(locale, "-_"); i > 0 {
		if t := runLocales[strings.ToLower(locale[:i])]; t != nil {
			return t
		}
	}
	return runLocales["en"]
}
