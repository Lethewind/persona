package main

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

// uiTexts holds localized UI strings for the Home Assistant page.
// Empty locale defaults to Simplified Chinese to preserve existing behavior;
// non-Chinese locales fall back to English.
type uiTexts struct {
	lang string // "zh" or "en"
	isZH bool

	// Navigation & page chrome
	homeTitle      string
	allHomeTab     string
	activityTab    string
	automationsTab string
	currentBadge   string
	back           string
	retry          string
	refresh        string
	refreshed      string
	updatedPrefix  string

	// Search & filter
	searchPlaceholder string
	searchLabel       string
	searchFieldHint   string
	searchButton      string
	filterAreaTitle   string
	filterAllAreas    string
	filterTypeTitle   string
	filterAllTypes    string

	// Kind selector (devices / sensors / all)
	kindDevices string
	kindSensors string
	kindAll     string

	// Overview stats & sections
	statOn           string
	statAllOff       string
	statTemp         string
	statHumidity     string
	statOutside      string
	statAttention    string
	statDevices      string
	statOffline      string
	attentionTitle   string
	devicesTitle     string
	controlsTitle    string
	areasTitle       string
	typesTitle       string
	otherAreasTitle  string
	otherTypesTitle  string
	otherLooseArea   string
	allDevicesTitle  string
	allDevicesSub    string
	showActiveOnly   string
	hideOffline      string
	hideQuietAreas   string
	noAreasTitle     string
	noAreasDetail    string
	allOffPrefix     string
	tapToToggle      string
	tapToOpen        string
	tapDeviceTitle   string
	tapOpensRow      string
	tapTogglesRow    string
	switchBackToggle string
	tapCurrentlyOpen string
	adjustSettings   string
	tapHereToOpen    string

	// Scenes row & all-off
	allOffTitle     string
	allOffWhereHome string
	newTileTitle    string
	newTileSub      string

	// Remote tiles & pins
	remotePrefix      string
	remoteUnknown     string
	remotePowerOn     string
	remotePowerOff    string
	remoteMarkOff     string
	remoteMarkedToast string

	// Room & search pages
	noDevicesTitle   string
	noDevicesDetail  string
	useSearchDetail  string
	noMatchesTitle   string
	noMatchesDetail  string
	includeOffline   string
	showMoreOffline  string
	hideOfflineShort string

	// Entity page
	statusLabel      string
	controlsSection  string
	offlineNoControl string
	factType         string
	factArea         string
	factChanged      string
	changedPrefix    string
	attrNameCol      string
	attrValueCol     string
	hideAttrs        string
	thisDevice       string
	cfgPrefix        string
	diagPrefix       string
	collapse         string
	modeLabel        string
	setModeBtn       string
	optionLabel      string
	applyOptionBtn   string
	applyNumberBtn   string
	last24Hours      string
	historyErrPrefix string
	timeCol          string
	stateCol         string

	// Progress & detail labels
	labelBrightness string
	labelSpeed      string
	labelHumidity   string
	labelTarget     string
	labelRoom       string
	labelPosition   string
	labelVolume     string
	labelBattery    string

	// Activity (logbook) page
	logDevices       string
	logAll           string
	logShowAllRow    string
	logDevicesOnly   string
	logErrPrefix     string
	logSwitchToAll   string
	today            string
	yesterday        string
	weekdays         [7]string
	logActionRun     string
	logActionLoc     string
	logActionUpdated string
	logAutoTriggered string
	logScriptStart   string
	logScriptFinish  string
	logManual        string

	// Automations page
	autoFooter       string
	scriptSceneFoot  string
	noAutoTitle      string
	noAutoDetail     string
	tapToRunScript   string
	tapToRunScene    string
	badgeOffline     string
	badgeEnabled     string
	badgeDisabled    string
	badgeRunning     string
	autoSectionNames map[string]string

	// Shortcuts
	scNewTitle       string
	scEditTitle      string
	scEditAction     string
	scDeleteAction   string
	scRunning        string
	scOfflineSuffix  string
	scHeaderSub      string
	scFormFooter     string
	scNameLabel      string
	scNameHint       string
	scOffLabel       string
	scOnLabel        string
	scPressLabel     string
	scPressDetail    string
	scNoDevices      string
	scSaveBtn        string
	scDeleteBtn      string
	scModifiedDetail string
	scModifiedErr    string
	scNeedPermsErr   string
	scNeedNameErr    string
	scEmptySelErr    string
	scMissingErr     string
	scRunModifiedErr string
	scSummaryOff     string
	scSummaryOn      string
	scSummaryRemote  string

	// 3D scene
	sceneAltBase string
	sceneOnWord  string
	sceneOffWord string

	// Action toasts & validation errors
	errUnknownOp   string
	errOpenFirst   string
	errPickOption  string
	errEnterNumber string
	errPickMode    string
	errNotAdmin    string
	errNotConfig   string
	errUnauth      string
	errNoEntity    string
	errBadURL      string
	errWSAuth      string
	listSep        string

	// Maps
	domainNames  map[string]string
	stateNames   map[string]string
	weatherNames map[string]string
	scanRooms    map[string]string
}

var zhTexts = &uiTexts{
	lang: "zh",
	isZH: true,

	homeTitle:      "家",
	allHomeTab:     "全屋",
	activityTab:    "动态",
	automationsTab: "自动化",
	currentBadge:   "正在看",
	back:           "返回",
	retry:          "重试",
	refresh:        "刷新",
	refreshed:      "已刷新",
	updatedPrefix:  "Home Assistant · 读于 ",

	searchPlaceholder: "搜设备、传感器：客厅灯、空调、温度",
	searchLabel:       "搜索",
	searchFieldHint:   "客厅灯、空调、温度",
	searchButton:      "搜索",
	filterAreaTitle:   "区域",
	filterAllAreas:    "全部区域",
	filterTypeTitle:   "类型",
	filterAllTypes:    "全部类型",

	kindDevices: "设备",
	kindSensors: "传感器",
	kindAll:     "全部",

	statOn:           "开着",
	statAllOff:       "都关着",
	statTemp:         "温度",
	statHumidity:     "湿度",
	statOutside:      "室外",
	statAttention:    "需注意",
	statDevices:      "设备",
	statOffline:      "离线",
	attentionTitle:   "需要注意",
	devicesTitle:     "设备",
	controlsTitle:    "调节",
	areasTitle:       "区域",
	typesTitle:       "类型",
	otherAreasTitle:  "其他区域",
	otherTypesTitle:  "其他类型",
	otherLooseArea:   "其他",
	allDevicesTitle:  "全部设备",
	allDevicesSub:    "现在列的是开着的和前几个",
	showActiveOnly:   "只看开着的和前几个",
	hideOffline:      "收起离线的设备",
	hideQuietAreas:   "收起没开东西的区域",
	noAreasTitle:     "还没有区域",
	noAreasDetail:    "在 Home Assistant 里给设备分好区域，这里就按区域列出",
	allOffPrefix:     "都关着：",
	tapToToggle:      "点按开关",
	tapToOpen:        "点按查看",
	tapDeviceTitle:   "点按设备",
	tapOpensRow:      "点设备是打开它",
	tapTogglesRow:    "点设备是开关它",
	switchBackToggle: "改回点一下就开关",
	tapCurrentlyOpen: "现在点设备是打开它",
	adjustSettings:   "调亮度、看设备的设置",
	tapHereToOpen:    "点这里，再点设备就是打开它",

	allOffTitle:     "全关",
	allOffWhereHome: "全屋",
	newTileTitle:    "新建",
	newTileSub:      "快捷",

	remotePrefix:      "遥控",
	remoteUnknown:     "不知道开没开",
	remotePowerOn:     "开机",
	remotePowerOff:    "关机",
	remoteMarkOff:     "标记为已关",
	remoteMarkedToast: "已标记为关，没有发送信号",

	noDevicesTitle:   "这里没有设备",
	noDevicesDetail:  "看看「传感器」「全部」，或者搜索",
	useSearchDetail:  "用上面的搜索找别的",
	noMatchesTitle:   "没找到对得上的",
	noMatchesDetail:  "换个名字、区域或类型试试",
	includeOffline:   "也搜离线的",
	showMoreOffline:  "点一下也列出来",
	hideOfflineShort: "不列离线的",

	statusLabel:      "状态",
	controlsSection:  "操作",
	offlineNoControl: "设备离线，现在操作不了",
	factType:         "类型",
	factArea:         "区域",
	factChanged:      "变更",
	changedPrefix:    "变于 ",
	attrNameCol:      "名称",
	attrValueCol:     "值",
	hideAttrs:        "收起属性",
	thisDevice:       "这台设备",
	cfgPrefix:        "设置 · ",
	diagPrefix:       "诊断 · ",
	collapse:         "收起",
	modeLabel:        "模式",
	setModeBtn:       "设成这个模式",
	optionLabel:      "选项",
	applyOptionBtn:   "设成这个",
	applyNumberBtn:   "设成这个数",
	last24Hours:      "最近 24 小时",
	historyErrPrefix: "读不到历史：",
	timeCol:          "时间",
	stateCol:         "状态",

	labelBrightness: "亮度",
	labelSpeed:      "风速",
	labelHumidity:   "湿度",
	labelTarget:     "设定",
	labelRoom:       "室温",
	labelPosition:   "开度",
	labelVolume:     "音量",
	labelBattery:    "电量",

	logDevices:       "设备",
	logAll:           "全部",
	logShowAllRow:    "看全部变化",
	logDevicesOnly:   "只看设备",
	logErrPrefix:     "读不到日志：",
	logSwitchToAll:   "切到「全部」看看传感器和人",
	today:            "今天",
	yesterday:        "昨天",
	weekdays:         [7]string{"周日", "周一", "周二", "周三", "周四", "周五", "周六"},
	logActionRun:     "运行",
	logActionLoc:     "位置更新",
	logActionUpdated: "更新",
	logAutoTriggered: "被触发",
	logScriptStart:   "开始运行",
	logScriptFinish:  "运行结束",
	logManual:        "有人操作",

	autoFooter:      "点开可以停用、启用或手动触发一次",
	scriptSceneFoot: "点一下就运行，会先问一句",
	noAutoTitle:     "还没有自动化、脚本和场景",
	noAutoDetail:    "在 Home Assistant 里建，或者让助手帮你写一个",
	tapToRunScript:  "点一下运行",
	tapToRunScene:   "点一下执行",
	badgeOffline:    "离线",
	badgeEnabled:    "开着",
	badgeDisabled:   "停用了",
	badgeRunning:    "运行中",
	autoSectionNames: map[string]string{
		"automation": "自动化",
		"script":     "脚本",
		"scene":      "场景",
	},

	scNewTitle:       "新建快捷",
	scEditTitle:      "编辑快捷",
	scEditAction:     "编辑",
	scDeleteAction:   "删除",
	scRunning:        "执行中",
	scOfflineSuffix:  "（离线）",
	scHeaderSub:      "点一下就把选的设备一起关掉、打开",
	scFormFooter:     "先关、再开、最后按遥控。存在 Home Assistant 里，是一个脚本：助手也能运行它",
	scNameLabel:      "名字",
	scNameHint:       "回家、睡觉、看电视",
	scOffLabel:       "关掉",
	scOnLabel:        "打开",
	scPressLabel:     "按遥控",
	scPressDetail:    "红外遥控只管发信号，不知道空调、电视收没收到；按几个时，一个隔一秒",
	scNoDevices:      "家里还没有能一键开关的设备：灯、开关、风扇和红外遥控接进 Home Assistant 后就能放进快捷",
	scSaveBtn:        "保存",
	scDeleteBtn:      "删除",
	scModifiedDetail: "这个快捷在 Home Assistant 里被改过，这里改不了了：到 Home Assistant 的脚本里改它，或者在「自动化」里运行它",
	scModifiedErr:    "这个快捷在 Home Assistant 里被改过，这里改不了了",
	scNeedPermsErr:   "建快捷要能写脚本：扩展设置的可操作类型里要有 script，令牌要是 Home Assistant 管理员的",
	scNeedNameErr:    "先起个名字",
	scEmptySelErr:    "至少选一个要关、要开的设备或者遥控按钮",
	scMissingErr:     "没有这个快捷了",
	scRunModifiedErr: "这个快捷在 Home Assistant 里被改过：到「自动化」里运行它",
	scSummaryOff:     "关",
	scSummaryOn:      "开",
	scSummaryRemote:  "遥控",

	sceneAltBase: "家的三维视图",
	sceneOnWord:  "开",
	sceneOffWord: "关",

	errUnknownOp:   "不认识的操作",
	errOpenFirst:   "先打开一个设备",
	errPickOption:  "先选一个",
	errEnterNumber: "填一个数",
	errPickMode:    "先选一个模式",
	errNotAdmin:    errNotAdmin.Error(),
	errNotConfig:   errNotConfigured.Error(),
	errUnauth:      errUnauthorized.Error(),
	errNoEntity:    errNoEntity.Error(),
	errBadURL:      "Home Assistant 的地址要写成 http://主机:8123 这样",
	errWSAuth:      errWSAuth.Error(),
	listSep:        "、",

	domainNames:  domainNames,
	stateNames:   stateNames,
	weatherNames: weatherNames,
	scanRooms: map[string]string{
		"livingroom": "客厅", "living": "客厅",
		"bedroom": "卧室", "masterbedroom": "卧室",
		"kitchen":  "厨房",
		"bathroom": "卫生间", "restroom": "卫生间", "washroom": "卫生间", "toilet": "卫生间",
		"diningroom": "餐厅", "dining": "餐厅",
		"study": "书房", "office": "书房",
		"corridor": "玄关", "hallway": "玄关", "entryway": "玄关", "foyer": "玄关",
		"laundry": "洗衣房", "laundryroom": "洗衣房",
		"closet": "储物间", "storage": "储物间", "pantry": "储物间",
		"balcony": "阳台", "patio": "阳台", "terrace": "阳台",
		"stairs": "楼梯", "stairway": "楼梯",
	},
}

var enTexts = &uiTexts{
	lang: "en",
	isZH: false,

	homeTitle:      "Home",
	allHomeTab:     "All",
	activityTab:    "Activity",
	automationsTab: "Automations",
	currentBadge:   "Current",
	back:           "Back",
	retry:          "Retry",
	refresh:        "Refresh",
	refreshed:      "Refreshed",
	updatedPrefix:  "Home Assistant · Updated ",

	searchPlaceholder: "Search devices and sensors: lights, AC, temp",
	searchLabel:       "Search",
	searchFieldHint:   "Lights, AC, temperature",
	searchButton:      "Search",
	filterAreaTitle:   "Area",
	filterAllAreas:    "All areas",
	filterTypeTitle:   "Type",
	filterAllTypes:    "All types",

	kindDevices: "Devices",
	kindSensors: "Sensors",
	kindAll:     "All",

	statOn:           "On",
	statAllOff:       "All off",
	statTemp:         "Temp",
	statHumidity:     "Humidity",
	statOutside:      "Outside",
	statAttention:    "Attention",
	statDevices:      "Devices",
	statOffline:      "Offline",
	attentionTitle:   "Attention",
	devicesTitle:     "Devices",
	controlsTitle:    "Controls",
	areasTitle:       "Areas",
	typesTitle:       "Types",
	otherAreasTitle:  "Other areas",
	otherTypesTitle:  "Other types",
	otherLooseArea:   "Other",
	allDevicesTitle:  "All devices",
	allDevicesSub:    "Showing active and first devices",
	showActiveOnly:   "Show active and first devices only",
	hideOffline:      "Hide offline devices",
	hideQuietAreas:   "Hide quiet areas",
	noAreasTitle:     "No areas yet",
	noAreasDetail:    "Assign devices to areas in Home Assistant to see them grouped here",
	allOffPrefix:     "All off: ",
	tapToToggle:      "Tap: toggle",
	tapToOpen:        "Tap: open",
	tapDeviceTitle:   "Tap device",
	tapOpensRow:      "Tap opens device",
	tapTogglesRow:    "Tap toggles device",
	switchBackToggle: "Switch back to tap to toggle",
	tapCurrentlyOpen: "Tapping currently opens devices",
	adjustSettings:   "Adjust brightness or view settings",
	tapHereToOpen:    "Tap here so tapping opens devices",

	allOffTitle:     "All off",
	allOffWhereHome: "the home",
	newTileTitle:    "New",
	newTileSub:      "Shortcut",

	remotePrefix:      "Remote",
	remoteUnknown:     "Unknown",
	remotePowerOn:     "Power on",
	remotePowerOff:    "Power off",
	remoteMarkOff:     "Mark as off",
	remoteMarkedToast: "Marked as off (no signal sent)",

	noDevicesTitle:   "No devices here",
	noDevicesDetail:  "Try Sensors, All, or search",
	useSearchDetail:  "Use search above for others",
	noMatchesTitle:   "No matches found",
	noMatchesDetail:  "Try another name, area, or type",
	includeOffline:   "Include offline",
	showMoreOffline:  "Tap to show",
	hideOfflineShort: "Hide offline",

	statusLabel:      "State",
	controlsSection:  "Controls",
	offlineNoControl: "Device is offline and cannot be controlled",
	factType:         "Type",
	factArea:         "Area",
	factChanged:      "Changed",
	changedPrefix:    "Changed ",
	attrNameCol:      "Name",
	attrValueCol:     "Value",
	hideAttrs:        "Hide attributes",
	thisDevice:       "This device",
	cfgPrefix:        "Config · ",
	diagPrefix:       "Diagnostic · ",
	collapse:         "Collapse",
	modeLabel:        "Mode",
	setModeBtn:       "Set mode",
	optionLabel:      "Option",
	applyOptionBtn:   "Apply",
	applyNumberBtn:   "Apply",
	last24Hours:      "Last 24 hours",
	historyErrPrefix: "Could not load history: ",
	timeCol:          "Time",
	stateCol:         "State",

	labelBrightness: "Brightness",
	labelSpeed:      "Speed",
	labelHumidity:   "Humidity",
	labelTarget:     "Target",
	labelRoom:       "Room",
	labelPosition:   "Position",
	labelVolume:     "Volume",
	labelBattery:    "Battery",

	logDevices:       "Devices",
	logAll:           "All",
	logShowAllRow:    "Show all activity",
	logDevicesOnly:   "Devices only",
	logErrPrefix:     "Could not load logbook: ",
	logSwitchToAll:   "Switch to All to see sensors and people",
	today:            "Today",
	yesterday:        "Yesterday",
	weekdays:         [7]string{"Sun", "Mon", "Tue", "Wed", "Thu", "Fri", "Sat"},
	logActionRun:     "Activated",
	logActionLoc:     "Location updated",
	logActionUpdated: "Updated",
	logAutoTriggered: "Triggered",
	logScriptStart:   "Started",
	logScriptFinish:  "Finished",
	logManual:        "Manual action",

	autoFooter:      "Tap to enable, disable, or trigger once",
	scriptSceneFoot: "Tap to run (asks for confirmation first)",
	noAutoTitle:     "No automations, scripts, or scenes",
	noAutoDetail:    "Create them in Home Assistant or ask the assistant to write one",
	tapToRunScript:  "Tap to run",
	tapToRunScene:   "Tap to run",
	badgeOffline:    "Offline",
	badgeEnabled:    "Enabled",
	badgeDisabled:   "Disabled",
	badgeRunning:    "Running",
	autoSectionNames: map[string]string{
		"automation": "Automations",
		"script":     "Scripts",
		"scene":      "Scenes",
	},

	scNewTitle:       "New shortcut",
	scEditTitle:      "Edit shortcut",
	scEditAction:     "Edit",
	scDeleteAction:   "Delete",
	scRunning:        "Running",
	scOfflineSuffix:  " (offline)",
	scHeaderSub:      "Turn selected devices off and on in one tap",
	scFormFooter:     "Turns off first, then turns on, then presses remotes. Saved as a Home Assistant script so the assistant can run it too.",
	scNameLabel:      "Name",
	scNameHint:       "Home, Sleep, Movie",
	scOffLabel:       "Turn off",
	scOnLabel:        "Turn on",
	scPressLabel:     "Press remote",
	scPressDetail:    "IR remotes only send signals and cannot confirm whether the device responded; multiple presses are sent 1 second apart.",
	scNoDevices:      "No switchable devices yet. Add lights, switches, fans, or IR remotes to Home Assistant to build shortcuts.",
	scSaveBtn:        "Save",
	scDeleteBtn:      "Delete",
	scModifiedDetail: "This shortcut was edited in Home Assistant and can no longer be edited here. Edit it in Home Assistant scripts or run it under Automations.",
	scModifiedErr:    "This shortcut was modified in Home Assistant and cannot be edited here",
	scNeedPermsErr:   "Creating shortcuts requires script write permission (include script in Controllable types) and an administrator token",
	scNeedNameErr:    "Enter a name first",
	scEmptySelErr:    "Select at least one device or remote button",
	scMissingErr:     "Shortcut no longer exists",
	scRunModifiedErr: "This shortcut was modified in Home Assistant; run it under Automations",
	scSummaryOff:     "Off",
	scSummaryOn:      "On",
	scSummaryRemote:  "Remote",

	sceneAltBase: "3D view of home",
	sceneOnWord:  "On",
	sceneOffWord: "Off",

	errUnknownOp:   "Unknown action",
	errOpenFirst:   "Open a device first",
	errPickOption:  "Choose an option first",
	errEnterNumber: "Enter a number",
	errPickMode:    "Choose a mode first",
	errNotAdmin:    "This token is not for a Home Assistant administrator, so areas could not be loaded (areas use the template API, which requires admin). Showing devices by type instead; create a token with an admin account to group by area.",
	errNotConfig:   "Set the Home Assistant address and token in extension settings first",
	errUnauth:      "Home Assistant rejected this token (401): create a long-lived access token in Home Assistant under Profile › Security and paste it into the extension secret",
	errNoEntity:    "Entity not found in Home Assistant",
	errBadURL:      "Home Assistant address must look like http://host:8123",
	errWSAuth:      "Home Assistant WebSocket rejected this token",
	listSep:        ", ",

	domainNames: map[string]string{
		"light": "Light", "switch": "Switch", "fan": "Fan", "cover": "Cover", "climate": "Climate", "media_player": "Media player",
		"vacuum": "Vacuum", "humidifier": "Humidifier", "water_heater": "Water heater", "lock": "Lock", "alarm_control_panel": "Alarm",
		"scene": "Scene", "script": "Script", "input_boolean": "Helper switch", "valve": "Valve", "lawn_mower": "Mower", "siren": "Siren",
		"remote": "Remote", "sensor": "Sensor", "binary_sensor": "Sensor", "weather": "Weather", "person": "Person", "device_tracker": "Location",
		"number": "Number", "select": "Select", "button": "Button", "input_number": "Helper number", "input_select": "Helper select", "camera": "Camera",
		"automation": "Automation", "update": "Update", "event": "Event",
	},
	stateNames: map[string]string{
		"on": "On", "off": "Off", "open": "Open", "opening": "Opening", "closed": "Closed", "closing": "Closing", "stopped": "Stopped",
		"playing": "Playing", "paused": "Paused", "idle": "Idle", "standby": "Standby", "buffering": "Buffering",
		"locked": "Locked", "unlocked": "Unlocked", "locking": "Locking", "unlocking": "Unlocking", "jammed": "Jammed",
		"heat": "Heat", "cool": "Cool", "heat_cool": "Auto", "auto": "Auto", "dry": "Dry", "fan_only": "Fan",
		"cleaning": "Cleaning", "docked": "Docked", "returning": "Returning", "error": "Error",
		"home": "Home", "not_home": "Away", "unavailable": "Offline", "unknown": "Unknown",
		"armed_home": "Armed home", "armed_away": "Armed away", "armed_night": "Armed night", "disarmed": "Disarmed", "triggered": "Triggered",
		"scening": "", "above_horizon": "Day", "below_horizon": "Night",
	},
	weatherNames: map[string]string{
		"clear-night": "Clear", "cloudy": "Cloudy", "exceptional": "Severe", "fog": "Fog", "hail": "Hail",
		"lightning": "Lightning", "lightning-rainy": "Storm", "partlycloudy": "Partly cloudy", "pouring": "Heavy rain",
		"rainy": "Rain", "snowy": "Snow", "snowy-rainy": "Sleet", "sunny": "Sunny", "windy": "Windy", "windy-variant": "Cloudy & windy",
	},
	scanRooms: map[string]string{
		"livingroom": "Living room", "living": "Living room",
		"bedroom": "Bedroom", "masterbedroom": "Bedroom",
		"kitchen":  "Kitchen",
		"bathroom": "Bathroom", "restroom": "Bathroom", "washroom": "Bathroom", "toilet": "Bathroom",
		"diningroom": "Dining room", "dining": "Dining room",
		"study": "Study", "office": "Study",
		"corridor": "Entryway", "hallway": "Entryway", "entryway": "Entryway", "foyer": "Entryway",
		"laundry": "Laundry", "laundryroom": "Laundry",
		"closet": "Storage", "storage": "Storage", "pantry": "Storage",
		"balcony": "Balcony", "patio": "Balcony", "terrace": "Balcony",
		"stairs": "Stairs", "stairway": "Stairs",
	},
}

func textsFor(locale string) *uiTexts {
	l := strings.ToLower(strings.TrimSpace(locale))
	if l == "" || l == "zh" || strings.HasPrefix(l, "zh-") || strings.HasPrefix(l, "zh_") {
		return zhTexts
	}
	return enTexts
}

// locErr carries both Chinese (returned by Error(), keeping assistant tools and existing callers unchanged)
// and English text for localized UI display.
type locErr struct {
	zh, en string
	cause  error
}

func (e *locErr) Error() string { return e.zh }
func (e *locErr) Unwrap() error { return e.cause }

func (t *uiTexts) errText(err error) string {
	if err == nil {
		return ""
	}
	if t.isZH {
		return err.Error()
	}
	var le *locErr
	if errors.As(err, &le) && le.en != "" {
		return le.en
	}
	switch {
	case errors.Is(err, errNotConfigured):
		return t.errNotConfig
	case errors.Is(err, errNoEntity):
		return t.errNoEntity
	case errors.Is(err, errUnknownOp):
		return t.errUnknownOp
	case errors.Is(err, errUnauthorized):
		return t.errUnauth
	case errors.Is(err, errWSAuth):
		return t.errWSAuth
	}
	return err.Error()
}

func (t *uiTexts) domainName(d string) string {
	if n, ok := t.domainNames[d]; ok {
		return n
	}
	return d
}

func (t *uiTexts) stateText(s State) string {
	if s.Domain() == "scene" || s.Domain() == "script" || s.Domain() == "button" || s.Domain() == "input_button" {
		if s.Domain() == "script" && s.State == "on" {
			return t.badgeRunning
		}
		return ""
	}
	if n, ok := t.stateNames[s.State]; ok {
		if s.Domain() == "binary_sensor" && (s.State == "on" || s.State == "off") {
			return t.binaryText(s)
		}
		return n
	}
	if f, err := strconv.ParseFloat(s.State, 64); err == nil {
		v := tidy(f)
		if u := s.attr("unit_of_measurement"); u != "" {
			v += " " + u
		}
		return v
	}
	return clip(s.State, 40)
}

func (t *uiTexts) binaryText(s State) string {
	on := s.State == "on"
	pick := func(a, b string) string {
		if on {
			return a
		}
		return b
	}
	if t.isZH {
		switch s.attr("device_class") {
		case "door", "window", "opening", "garage_door":
			return pick("开着", "关着")
		case "motion", "occupancy", "presence":
			return pick("有人", "没人")
		case "moisture":
			return pick("有水", "干")
		case "battery":
			return pick("电量低", "正常")
		case "connectivity":
			return pick("在线", "离线")
		case "lock":
			return pick("没锁", "已上锁")
		case "smoke", "gas", "carbon_monoxide", "problem", "safety":
			return pick("报警", "正常")
		}
		return pick("开", "关")
	}
	switch s.attr("device_class") {
	case "door", "window", "opening", "garage_door":
		return pick("Open", "Closed")
	case "motion", "occupancy", "presence":
		return pick("Detected", "Clear")
	case "moisture":
		return pick("Wet", "Dry")
	case "battery":
		return pick("Low battery", "Normal")
	case "connectivity":
		return pick("Online", "Offline")
	case "lock":
		return pick("Unlocked", "Locked")
	case "smoke", "gas", "carbon_monoxide", "problem", "safety":
		return pick("Alert", "Normal")
	}
	return pick("On", "Off")
}

func (t *uiTexts) detail(s State) string {
	var parts []string
	switch s.Domain() {
	case "light":
		if b, ok := s.num("brightness"); ok && s.State == "on" {
			parts = append(parts, fmt.Sprintf("%s %d%%", t.labelBrightness, int(math.Round(b/255*100))))
		}
	case "climate":
		if v, ok := s.num("current_temperature"); ok {
			parts = append(parts, t.labelRoom+" "+tidy(v)+"°")
		}
		if v, ok := s.num("temperature"); ok && s.State != "off" {
			parts = append(parts, t.labelTarget+" "+tidy(v)+"°")
		}
	case "cover":
		if p, ok := s.num("current_position"); ok {
			parts = append(parts, t.labelPosition+" "+tidy(p)+"%")
		}
	case "media_player":
		if title := s.attr("media_title"); title != "" {
			parts = append(parts, clip(title, 30))
		}
		if v, ok := s.num("volume_level"); ok && s.State != "off" {
			parts = append(parts, fmt.Sprintf("%s %d%%", t.labelVolume, int(math.Round(v*100))))
		}
	case "vacuum", "humidifier", "fan":
		if b, ok := s.num("battery_level"); ok {
			parts = append(parts, t.labelBattery+" "+tidy(b)+"%")
		}
		if p, ok := s.num("percentage"); ok && s.State == "on" {
			parts = append(parts, t.labelSpeed+" "+tidy(p)+"%")
		}
	}
	return strings.Join(parts, " · ")
}

func (t *uiTexts) controls(s State) []control {
	if t.isZH {
		return controls(s)
	}
	on := s.State == "on"
	toggle := func() []control {
		if on {
			return []control{{Title: "Turn off", Service: "turn_off"}}
		}
		return []control{{Title: "Turn on", Service: "turn_on"}}
	}
	switch s.Domain() {
	case "light":
		cs := toggle()
		modes := s.list("supported_color_modes")
		if len(modes) > 0 && !(len(modes) == 1 && modes[0] == "onoff") {
			for _, pct := range []int{20, 50, 100} {
				cs = append(cs, control{Title: fmt.Sprintf("Brightness %d%%", pct), Service: "turn_on", Data: map[string]any{"brightness_pct": pct}})
			}
		}
		return cs
	case "switch", "fan", "humidifier", "input_boolean", "siren", "remote":
		return toggle()
	case "automation":
		cs := []control{{Title: "Enable", Service: "turn_on"}}
		if on {
			cs = []control{{Title: "Disable", Service: "turn_off"}}
		}
		return append(cs, control{Title: "Trigger once", Service: "trigger"})
	case "cover", "valve":
		verb := "cover"
		if s.Domain() == "valve" {
			verb = "valve"
		}
		return []control{{Title: "Open", Service: "open_" + verb}, {Title: "Close", Service: "close_" + verb}, {Title: "Stop", Service: "stop_" + verb}}
	case "climate":
		var cs []control
		if s.State == "off" {
			cs = append(cs, control{Title: "Turn on", Service: "turn_on"})
		} else {
			cs = append(cs, control{Title: "Turn off", Service: "turn_off"})
		}
		if temp, ok := s.num("temperature"); ok {
			step := 1.0
			if st, ok := s.num("target_temp_step"); ok && st > 0 {
				step = st
			}
			lo, hi := s.attrNum("min_temp", 7), s.attrNum("max_temp", 35)
			if temp-step >= lo {
				cs = append(cs, control{Title: "Set to " + tidy(temp-step) + "°", Service: "set_temperature", Data: map[string]any{"temperature": temp - step}})
			}
			if temp+step <= hi {
				cs = append(cs, control{Title: "Set to " + tidy(temp+step) + "°", Service: "set_temperature", Data: map[string]any{"temperature": temp + step}})
			}
		}
		return cs
	case "media_player":
		if s.State == "off" {
			return []control{{Title: "Turn on", Service: "turn_on"}}
		}
		return []control{{Title: "Play / Pause", Service: "media_play_pause"}, {Title: "Volume +", Service: "volume_up"},
			{Title: "Volume −", Service: "volume_down"}, {Title: "Turn off", Service: "turn_off"}}
	case "vacuum":
		return []control{{Title: "Start cleaning", Service: "start"}, {Title: "Pause", Service: "pause"}, {Title: "Dock", Service: "return_to_base"}}
	case "lawn_mower":
		return []control{{Title: "Start", Service: "start_mowing"}, {Title: "Pause", Service: "pause"}, {Title: "Dock", Service: "dock"}}
	case "lock":
		if s.State == "locked" {
			return []control{{Title: "Unlock", Service: "unlock", Role: "destructive"}}
		}
		return []control{{Title: "Lock", Service: "lock"}}
	case "alarm_control_panel":
		if s.State == "disarmed" {
			return []control{{Title: "Arm home", Service: "alarm_arm_home"}, {Title: "Arm away", Service: "alarm_arm_away"}}
		}
		return []control{{Title: "Disarm", Service: "alarm_disarm", Role: "destructive"}}
	case "scene":
		return []control{{Title: "Run", Service: "turn_on"}}
	case "script":
		if on {
			return []control{{Title: "Stop", Service: "turn_off"}}
		}
		return []control{{Title: "Run", Service: "turn_on"}}
	case "button", "input_button":
		return []control{{Title: "Press", Service: "press"}}
	case "water_heater":
		return toggle()
	}
	return nil
}

func (t *uiTexts) tabChoices() []wire.Choice {
	return []wire.Choice{
		{Value: "home", Title: t.homeTitle},
		{Value: "log", Title: t.activityTab},
		{Value: "auto", Title: t.automationsTab},
	}
}

func (t *uiTexts) kindChoices() []wire.Choice {
	return []wire.Choice{
		{Value: "devices", Title: t.kindDevices},
		{Value: "sensors", Title: t.kindSensors},
		{Value: "all", Title: t.kindAll},
	}
}

func (t *uiTexts) kindTitle(k string) string {
	for _, c := range t.kindChoices() {
		if c.Value == k {
			return c.Title
		}
	}
	return k
}

// Formatting helpers

func (t *uiTexts) areasReadErr(msg string) string {
	if t.isZH {
		return "读不到区域：" + msg
	}
	return "Could not load areas: " + msg
}

func (t *uiTexts) areaCount(n int) string {
	if t.isZH {
		return fmt.Sprintf("%d 个区域", n)
	}
	return fmt.Sprintf("%d areas", n)
}

func (t *uiTexts) countOn(n int) string {
	if t.isZH {
		return fmt.Sprintf("%d 开着", n)
	}
	return fmt.Sprintf("%d on", n)
}

func (t *uiTexts) countOnUnits(n int) string {
	if t.isZH {
		return fmt.Sprintf("%d 个开着", n)
	}
	return fmt.Sprintf("%d on", n)
}

func (t *uiTexts) roomGridTitle(name string, n int) string {
	if n > 0 {
		return fmt.Sprintf("%s · %s", name, t.countOn(n))
	}
	return name
}

func (t *uiTexts) deviceCount(n int) string {
	if t.isZH {
		return fmt.Sprintf("%d 个设备", n)
	}
	if n == 1 {
		return "1 device"
	}
	return fmt.Sprintf("%d devices", n)
}

func (t *uiTexts) alertGroupCount(group string, n int) string {
	if t.isZH {
		return fmt.Sprintf("%d %s", n, group)
	}
	switch group {
	case "报警":
		if n == 1 {
			return "1 alert"
		}
		return fmt.Sprintf("%d alerts", n)
	case "门窗":
		return fmt.Sprintf("%d open", n)
	case "门锁":
		return fmt.Sprintf("%d unlocked", n)
	case "电量":
		return fmt.Sprintf("%d low battery", n)
	}
	return fmt.Sprintf("%d %s", n, group)
}

func (t *uiTexts) offlineCountShort(n int) string {
	if t.isZH {
		return fmt.Sprintf("%d 离线", n)
	}
	return fmt.Sprintf("%d offline", n)
}

func (t *uiTexts) offlineDevicesTitle(n int) string {
	if t.isZH {
		return fmt.Sprintf("%d 个设备离线", n)
	}
	return fmt.Sprintf("%d devices offline", n)
}

func (t *uiTexts) moreOfflineTitle(n int) string {
	if t.isZH {
		return fmt.Sprintf("还有 %d 个离线的", n)
	}
	return fmt.Sprintf("%d more offline", n)
}

func (t *uiTexts) areaAlertCount(n int) string {
	if t.isZH {
		return fmt.Sprintf("%d 项", n)
	}
	return fmt.Sprintf("%d items", n)
}

func (t *uiTexts) foldedCount(n int) string {
	if t.isZH {
		return fmt.Sprintf("另有 %d 项", n)
	}
	return fmt.Sprintf("%d more", n)
}

func (t *uiTexts) alertsTruncFooter(n int) string {
	if t.isZH {
		return fmt.Sprintf("只列前 %d 条，其余的在各区域里", n)
	}
	return fmt.Sprintf("Showing first %d; check areas for the rest", n)
}

func (t *uiTexts) offlineTruncFooter(n int) string {
	if t.isZH {
		return fmt.Sprintf("只列前 %d 个离线的，用搜索找别的", n)
	}
	return fmt.Sprintf("Showing first %d offline; use search for others", n)
}

func (t *uiTexts) devicesTruncFooter(n int) string {
	if t.isZH {
		return fmt.Sprintf("只列前 %d 个，其余的在各区域里", n)
	}
	return fmt.Sprintf("Showing first %d; check areas for the rest", n)
}

func (t *uiTexts) dialsTruncFooter(n int) string {
	if t.isZH {
		return fmt.Sprintf("只列前 %d 个，其余的点开设备调", n)
	}
	return fmt.Sprintf("Showing first %d; open a device for others", n)
}

func (t *uiTexts) areasTruncFooter(n int) string {
	if t.isZH {
		return fmt.Sprintf("只列前 %d 个，用上面的区域筛选或搜索找别的", n)
	}
	return fmt.Sprintf("Showing first %d; use the area filter or search for others", n)
}

func (t *uiTexts) listTruncFooter(n int) string {
	if t.isZH {
		return fmt.Sprintf("只列前 %d 个，用搜索找别的", n)
	}
	return fmt.Sprintf("Showing first %d; use search for others", n)
}

func (t *uiTexts) searchTruncFooter(n int) string {
	if t.isZH {
		return fmt.Sprintf("只列前 %d 个，写得具体些", n)
	}
	return fmt.Sprintf("Showing first %d; refine your search", n)
}

func (t *uiTexts) searchSectionTitle(q string, n int) string {
	if t.isZH {
		return fmt.Sprintf("搜索「%s」· %d", q, n)
	}
	return fmt.Sprintf("Search \"%s\" · %d", q, n)
}

func (t *uiTexts) searchCrumb(q string) string {
	if t.isZH {
		return "搜索「" + q + "」"
	}
	return fmt.Sprintf("Search \"%s\"", q)
}

func (t *uiTexts) emptyKindTitle(kind string) string {
	if t.isZH {
		return "这里没有" + t.kindTitle(kind)
	}
	switch kind {
	case "sensors":
		return "No sensors here"
	case "all":
		return "No entities here"
	default:
		return "No devices here"
	}
}

func (t *uiTexts) diagFooter(n int) string {
	if t.isZH {
		return fmt.Sprintf("另有 %d 个诊断项（信号、IP 之类）在「全部」里", n)
	}
	if n == 1 {
		return "1 diagnostic entity (signal, IP, etc.) is under All"
	}
	return fmt.Sprintf("%d diagnostic entities (signal, IP, etc.) are under All", n)
}

func (t *uiTexts) attrsTitle(n int) string {
	if t.isZH {
		return fmt.Sprintf("属性 · %d", n)
	}
	return fmt.Sprintf("Attributes · %d", n)
}

func (t *uiTexts) deviceSectionTitle(dev string, n int) string {
	if t.isZH {
		if dev == "" {
			dev = t.thisDevice
		} else {
			dev = "「" + clip(dev, 30) + "」"
		}
		return fmt.Sprintf("%s的设置和其他项 · %d", dev, n)
	}
	if dev == "" {
		return fmt.Sprintf("Device settings & more · %d", n)
	}
	return fmt.Sprintf("%s settings & more · %d", clip(dev, 30), n)
}

func (t *uiTexts) controlConfirm(actionTitle, name string) string {
	if t.isZH {
		return clip(actionTitle+"「"+name+"」？", 200)
	}
	return clip(fmt.Sprintf("%s \"%s\"?", actionTitle, name), 200)
}

func (t *uiTexts) numberFieldLabel(lo, hi, step float64) string {
	if t.isZH {
		return fmt.Sprintf("数值（%s–%s，步长 %s）", tidy(lo), tidy(hi), tidy(step))
	}
	return fmt.Sprintf("Value (%s–%s, step %s)", tidy(lo), tidy(hi), tidy(step))
}

func (t *uiTexts) notWritableHint(err error) string {
	if t.isZH {
		return err.Error() + "：在扩展设置里加上才能操作"
	}
	return t.errText(err) + ": add it in extension settings to control it"
}

func (t *uiTexts) allOffConfirm(where string, n int) string {
	if t.isZH {
		return clip(fmt.Sprintf("关掉%s开着的 %d 个灯和开关？", where, n), 200)
	}
	if n == 1 {
		return clip(fmt.Sprintf("Turn off 1 light or switch on in %s?", where), 200)
	}
	return clip(fmt.Sprintf("Turn off %d lights and switches on in %s?", n, where), 200)
}

func (t *uiTexts) allOffDone(n int) string {
	if t.isZH {
		return fmt.Sprintf("关掉了 %d 个", n)
	}
	return fmt.Sprintf("Turned off %d", n)
}

func (t *uiTexts) buttonSentToast(word string) string {
	if t.isZH {
		return "已发送「" + word + "」"
	}
	return fmt.Sprintf("Sent \"%s\"", word)
}

func (t *uiTexts) rangeErr(lo, hi float64) error {
	if t.isZH {
		return fmt.Errorf("要在 %s 到 %s 之间", tidy(lo), tidy(hi))
	}
	return fmt.Errorf("Must be between %s and %s", tidy(lo), tidy(hi))
}

func (t *uiTexts) doneToast(now string) string {
	if t.isZH {
		return "好了：" + clip(now, 80)
	}
	if now == "" {
		return "Done"
	}
	return "Done: " + clip(now, 80)
}

func (t *uiTexts) logChangedTitle(name string, n int) string {
	if t.isZH {
		return fmt.Sprintf("%s 变化了 %d 次", name, n)
	}
	return fmt.Sprintf("%s changed %d times", name, n)
}

func (t *uiTexts) logLastState(st string) string {
	if t.isZH {
		return "最后是" + orDash(st)
	}
	return "Last: " + orDash(st)
}

func (t *uiTexts) logEmptyTitle(hours int, all bool) string {
	if t.isZH {
		if all {
			return fmt.Sprintf("最近 %d 小时家里没有变化", hours)
		}
		return fmt.Sprintf("最近 %d 小时设备没有变化", hours)
	}
	if all {
		return fmt.Sprintf("No activity in the last %d hours", hours)
	}
	return fmt.Sprintf("No device activity in the last %d hours", hours)
}

func (t *uiTexts) logTruncFooter(n int) string {
	if t.isZH {
		return fmt.Sprintf("只列最近 %d 条；更早的、某个区域的，问助手", n)
	}
	return fmt.Sprintf("Showing last %d entries; ask the assistant for earlier or per-area history", n)
}

func (t *uiTexts) logByDomain(domain, name string) string {
	if t.isZH {
		return "由" + t.domainName(domain) + "「" + orDash(name) + "」"
	}
	return fmt.Sprintf("by %s \"%s\"", t.domainName(domain), orDash(name))
}

func (t *uiTexts) logByService(domain, svc string) string {
	if t.isZH {
		return "有人调用了 " + domain + "." + svc
	}
	return "Triggered " + domain + "." + svc
}

func (t *uiTexts) dayTitle(day, now time.Time) string {
	y, m, d := day.Date()
	if ny, nm, nd := now.Date(); y == ny && m == nm && d == nd {
		return t.today
	}
	if yy, ym, yd := now.AddDate(0, 0, -1).Date(); y == yy && m == ym && d == yd {
		return t.yesterday
	}
	return day.Format("01-02") + " " + t.weekdays[day.Weekday()]
}

func (t *uiTexts) autoSectionTitle(domain string, n int) string {
	name := t.autoSectionNames[domain]
	if name == "" {
		name = t.domainName(domain)
	}
	return fmt.Sprintf("%s · %d", name, n)
}

func (t *uiTexts) confirmRunScene(name string) string {
	if t.isZH {
		return clip("执行场景「"+name+"」？", 200)
	}
	return clip(fmt.Sprintf("Run scene \"%s\"?", name), 200)
}

func (t *uiTexts) confirmStopScript(name string) string {
	if t.isZH {
		return clip("停下脚本「"+name+"」？", 200)
	}
	return clip(fmt.Sprintf("Stop script \"%s\"?", name), 200)
}

func (t *uiTexts) confirmRunScript(name string) string {
	if t.isZH {
		return clip("运行脚本「"+name+"」？", 200)
	}
	return clip(fmt.Sprintf("Run script \"%s\"?", name), 200)
}

func (t *uiTexts) confirmDeleteShortcut(name string) string {
	if t.isZH {
		return clip("删除快捷「"+name+"」？", 200)
	}
	return clip(fmt.Sprintf("Delete shortcut \"%s\"?", name), 200)
}

func (t *uiTexts) scNameTooLongErr(maxLen int) error {
	if t.isZH {
		return fmt.Errorf("名字最多 %d 个字", maxLen)
	}
	return fmt.Errorf("Name must be at most %d characters", maxLen)
}

func (t *uiTexts) scDuplicateErr(name string) error {
	if t.isZH {
		return fmt.Errorf("已经有叫「%s」的快捷了", name)
	}
	return fmt.Errorf("A shortcut named \"%s\" already exists", name)
}

func (t *uiTexts) scNotOfferedErr(eid string) error {
	if t.isZH {
		return fmt.Errorf("「%s」不是这里能放进快捷的设备", clip(eid, 80))
	}
	return fmt.Errorf("\"%s\" cannot be added to a shortcut", clip(eid, 80))
}

func (t *uiTexts) scBothOffOnErr(title string) error {
	if t.isZH {
		return fmt.Errorf("「%s」不能既关又开", title)
	}
	return fmt.Errorf("\"%s\" cannot be both turned off and turned on", title)
}

func (t *uiTexts) scTooManyErr(most int) error {
	if t.isZH {
		return fmt.Errorf("一个快捷最多 %d 个设备和按钮", most)
	}
	return fmt.Errorf("A shortcut can include at most %d devices and buttons", most)
}

func (t *uiTexts) scSavedToast(name string) string {
	if t.isZH {
		return "已保存「" + name + "」"
	}
	return fmt.Sprintf("Saved \"%s\"", name)
}

func (t *uiTexts) scDeletedToast(name string) string {
	if t.isZH {
		return "已删除「" + name + "」"
	}
	return fmt.Sprintf("Deleted \"%s\"", name)
}

func (t *uiTexts) scUnusableErr(name string) error {
	if t.isZH {
		return fmt.Errorf("「%s」现在不能从这里开关了：先编辑这个快捷", clip(name, 40))
	}
	return fmt.Errorf("\"%s\" is no longer controllable here; edit this shortcut first", clip(name, 40))
}

func (t *uiTexts) scRunningToast(name string) string {
	if t.isZH {
		return "开始执行「" + name + "」"
	}
	return fmt.Sprintf("Running \"%s\"", name)
}

func (t *uiTexts) sceneLightsCaption(n int) string {
	if n <= 0 {
		return ""
	}
	if t.isZH {
		return fmt.Sprintf("%d 盏灯开着", n)
	}
	if n == 1 {
		return "1 light on"
	}
	return fmt.Sprintf("%d lights on", n)
}

func (t *uiTexts) sceneAlt(roomNames []string) string {
	if len(roomNames) == 0 {
		return t.sceneAltBase
	}
	if t.isZH {
		return clip(t.sceneAltBase+"："+strings.Join(roomNames, "、"), 200)
	}
	return clip(t.sceneAltBase+": "+strings.Join(roomNames, ", "), 200)
}

func (t *uiTexts) kindLabel(s State, n int) string {
	if t.isZH {
		return kindOf(s)
	}
	pick := func(sing, plur string) string {
		if n == 1 {
			return sing
		}
		return plur
	}
	if s.Domain() == "cover" {
		switch s.attr("device_class") {
		case "garage":
			return pick("garage door", "garage doors")
		case "door", "gate":
			return pick("door", "doors")
		case "window":
			return pick("window", "windows")
		}
	}
	switch s.Domain() {
	case "light":
		return pick("light", "lights")
	case "switch", "input_boolean":
		return pick("switch", "switches")
	case "fan":
		return pick("fan", "fans")
	case "climate":
		return pick("AC", "ACs")
	case "cover":
		return pick("curtain", "curtains")
	case "media_player":
		return pick("player", "players")
	case "humidifier":
		return pick("humidifier", "humidifiers")
	case "vacuum":
		return pick("vacuum", "vacuums")
	case "water_heater":
		return pick("water heater", "water heaters")
	case "valve":
		return pick("valve", "valves")
	case "lawn_mower":
		return pick("mower", "mowers")
	case "lock":
		return pick("lock", "locks")
	case "alarm_control_panel":
		return pick("alarm", "alarms")
	case "siren":
		return pick("siren", "sirens")
	case "remote":
		return pick("remote", "remotes")
	}
	return strings.ToLower(t.domainName(s.Domain()))
}

func (t *uiTexts) kindCounts(ss []State, sep string) string {
	if t.isZH {
		return kindCounts(ss, sep)
	}
	type bucket struct {
		sample State
		n      int
	}
	byKey := map[string]*bucket{}
	var order []string
	for _, d := range deviceDomains {
		for _, s := range ss {
			if s.Domain() != d {
				continue
			}
			k := kindOf(s) // stable grouping key
			if b, ok := byKey[k]; ok {
				b.n++
			} else {
				byKey[k] = &bucket{sample: s, n: 1}
				order = append(order, k)
			}
		}
	}
	var parts []string
	for _, k := range order {
		b := byKey[k]
		parts = append(parts, fmt.Sprintf("%d %s", b.n, t.kindLabel(b.sample, b.n)))
	}
	return strings.Join(parts, sep)
}

func (t *uiTexts) areaOnSummary(ss []State) string {
	if t.isZH {
		return kindCounts(ss, "、") + "开着"
	}
	return t.kindCounts(ss, ", ") + " on"
}

func (t *uiTexts) alertOf(s State) (alert, bool) {
	if t.isZH {
		return alertOf(s)
	}
	if s.Unavailable() {
		return alert{}, false
	}
	if stateTone(s) == "danger" {
		return alert{s: s, what: clip(orDash(t.stateText(s)), 12), tone: "danger", group: "报警"}, true
	}
	dc := s.attr("device_class")
	switch s.Domain() {
	case "siren":
		if s.State == "on" {
			return alert{s: s, what: "Sounding", tone: "danger", group: "报警"}, true
		}
	case "lock":
		switch s.State {
		case "unlocked", "unlocking", "open", "opening":
			return alert{s: s, what: t.stateText(s), tone: "caution", group: "门锁"}, true
		}
	case "binary_sensor":
		switch {
		case s.State != "on":
		case dc == "door" || dc == "window" || dc == "garage_door" || dc == "opening":
			return alert{s: s, what: "Open", tone: "caution", group: "门窗"}, true
		case dc == "battery":
			return alert{s: s, what: "Low battery", tone: "caution", group: "电量"}, true
		}
	case "cover":
		if (dc == "garage" || dc == "door" || dc == "gate") && (s.State == "open" || s.State == "opening") {
			return alert{s: s, what: t.stateText(s), tone: "caution", group: "门窗"}, true
		}
	case "sensor":
		if dc == "battery" && s.attr("unit_of_measurement") == "%" {
			if v, err := strconv.ParseFloat(s.State, 64); err == nil && v >= 0 && v <= lowBattery {
				return alert{s: s, what: "Battery " + tidy(math.Round(v)) + "%", tone: "caution", group: "电量"}, true
			}
		}
	}
	return alert{}, false
}

func (t *uiTexts) airText(temp, humid []float64) string {
	switch {
	case len(temp) > 0 && len(humid) > 0:
		return tempText(avg(temp)) + " · " + humidText(avg(humid))
	case len(temp) > 0:
		return tempText(avg(temp))
	case len(humid) > 0:
		return t.labelHumidity + " " + humidText(avg(humid))
	}
	return ""
}
