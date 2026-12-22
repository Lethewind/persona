package main

import (
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// This parser is a conservative local prefilter. It never rewrites a sentence
// into keywords: it accepts only a bounded contiguous substring of one clause
// that contains an action, a concrete object (or bounded event) and a relative
// time cue. Every failure, ambiguity, risky category or unsupported shape
// returns no candidate.

type contextCandidate struct {
	excerpt string
	action  string
	object  string
}

type textSpan struct {
	start, end int
	text       string
	past       bool
	future     bool
}

const (
	contextMaxClipBytes = 4096
	contextMaxExcerpt   = 80
	contextMinExcerpt   = 4

	ctxCNNum   = `[零〇一二两三四五六七八九十]{1,3}`
	ctxDayNum  = `(?:[一二三四五六七八九十廿卅]{1,3}|3[01]|[12][0-9]|0?[1-9])`
	ctxClock   = `(?:(?:` + ctxCNNum + `|[01]?[0-9]|2[0-3])(?:点|时)(?:半|一刻|三刻|` + ctxCNNum + `分?|[0-9]{1,2}分?)?|(?:[01]?[0-9]|2[0-3])[:：][0-5][0-9])`
	ctxPart    = `(?:凌晨|清晨|早上|上午|中午|下午|傍晚|晚上|夜里|下班前|下班后|上班前|上班后|开会前|会后|饭前|饭后|睡前|放学后|回头|稍后|过会儿?|一会儿|待会儿?|等会儿?|马上|立刻)`
	ctxDay     = `(?:大后天|今天|今日|今晚|今早|今晨|明天|明日|明儿个?|明早|明晚|后天|昨天|昨日|昨晚|前天|大前天|昨夜|(?:上上|下下|上|下|本|这)个?(?:周|星期|礼拜)[一二三四五六日天末]?|(?:周|星期|礼拜)[一二三四五六日天末]|(?:上上|下下|上|下|本|这)个?月(?:初|中|底|末)?(?:` + ctxDayNum + `[日号])?|月底|月初|月中)`
	ctxMod     = `(?:之前|以前|前|之后|以后|后|之内|以内|左右)?`
	ctxTimePat = `(?:` + ctxDay + `(?:` + ctxPart + `)?(?:` + ctxClock + `)?|` + ctxPart + `(?:` + ctxClock + `)?|` + ctxClock + `)` + ctxMod
)

var (
	ctxTimeRe   = regexp.MustCompile(ctxTimePat)
	ctxClockRe  = regexp.MustCompile(ctxClock)
	ctxPartRe   = regexp.MustCompile(ctxPart)
	ctxENTimeRe = regexp.MustCompile(`(?i)\b(?:tomorrow(?:\s+(?:morning|afternoon|evening|night))?|today(?:\s+(?:morning|afternoon|evening|night))?|tonight|this\s+(?:morning|afternoon|evening|weekend)|next\s+week|next\s+(?:monday|tuesday|wednesday|thursday|friday|saturday|sunday)|by\s+(?:monday|tuesday|wednesday|thursday|friday|saturday|sunday)|on\s+(?:monday|tuesday|wednesday|thursday|friday|saturday|sunday)|later|in\s+[0-9]{1,2}\s+(?:minutes?|hours?|days?)|yesterday(?:\s+(?:morning|afternoon|evening|night))?|last\s+(?:night|week|month))\b`)

	ctxVerbList = []string{
		"打个电话", "回个电话", "回电话", "回个电话", "看一下", "发一下", "交一下", "补一下", "续一下", "拿一下", "取一下", "对一下", "过一下", "盖完章",
		"跟进", "跟踪", "核对", "核实", "整理", "提交", "发送", "发给", "发出", "寄出", "寄给", "寄到", "确认", "检查", "修改", "修复", "补充", "完善", "更新", "准备", "评审", "安排", "预约", "联系", "回复", "答复", "回访", "沟通", "交付", "完成", "处理", "对齐", "同步", "复核", "测试", "归还", "取回", "交给", "交到", "带给", "带到", "带去", "带回", "带上", "送达", "送到", "送去", "送给", "拿到", "还给", "转交", "转发", "打印", "上传", "上交", "补交", "签署", "签字", "登记", "回电", "取件", "领取", "取走", "预订", "预定", "购买", "缴纳", "续费", "续签", "修订", "校对", "审核", "复查", "复盘", "撰写", "写完", "做完", "改完", "落实", "推进", "约好", "收集", "申报", "办理", "预审", "签收", "填好", "填写", "带来", "送回", "过目", "联络", "答辩", "对接", "讨论", "带好", "拷到", "复制", "送往", "盖章", "递交", "补办", "重办", "寄回", "签完", "交上", "签好", "签了", "递给", "报到", "汇报", "讲解", "查收", "缴费", "备齐", "盯着", "截止",
		"提交给", "还给", "填好", "买", "订", "交", "发", "寄", "带", "拿", "送", "还", "取", "收", "填", "签", "改", "写", "查", "看", "读", "讲", "背", "做", "开", "打", "回", "接", "洗", "修", "换", "借", "订",
	}
	ctxVerbRe = func() *regexp.Regexp {
		seen := map[string]bool{}
		var out []string
		for _, v := range ctxVerbList {
			if !seen[v] {
				seen[v] = true
				out = append(out, v)
			}
		}
		slices.SortFunc(out, func(a, b string) int {
			if d := utf8.RuneCountInString(b) - utf8.RuneCountInString(a); d != 0 {
				return d
			}
			return strings.Compare(a, b)
		})
		for i := range out {
			out[i] = regexp.QuoteMeta(out[i])
		}
		return regexp.MustCompile(`(?:` + strings.Join(out, "|") + `)`)
	}()

	ctxEventList = []string{"参加例会", "参加面试", "参加笔试", "参加考试", "提前到场", "提前到", "准时到", "按时到", "早点到", "迟到", "进场", "入场", "签到", "回个电话", "打个电话", "约个时间", "碰个头", "取件", "寄件", "取票", "值机", "登机", "办入住", "退房", "接孩子", "送孩子", "接机", "送修", "退货", "换货", "组会", "例会", "答辩", "面试", "笔试", "考试", "补考", "开题", "彩排", "试讲", "培训", "演讲", "排练", "排班", "集训", "碰面", "见面", "会面", "聚餐", "聚会", "聚一聚", "吃个饭", "看房", "签约", "报到", "见客户", "拜访客户", "出差", "航班", "高铁", "动车", "火车", "飞机", "轮船", "开会", "参会", "到场"}
	ctxEventRe   = func() *regexp.Regexp {
		out := slices.Clone(ctxEventList)
		slices.SortFunc(out, func(a, b string) int {
			if d := utf8.RuneCountInString(b) - utf8.RuneCountInString(a); d != 0 {
				return d
			}
			return strings.Compare(a, b)
		})
		for i := range out {
			out[i] = regexp.QuoteMeta(out[i])
		}
		return regexp.MustCompile(`(?:` + strings.Join(out, "|") + `)`)
	}()

	ctxENVerbRe  = regexp.MustCompile(`(?i)\b(follow up|check|send|submit|confirm|review|finish|schedule|prepare|update|fix|deliver|return|reply|contact|bring|book|call|collect|pick up|email|pay|renew|print|upload|sign)\b`)
	ctxENObjStop = regexp.MustCompile(`(?i)\b(to|for|with|at|by|on|in|from|of|before|after|until|tomorrow|tonight|today|next|this|please)\b`)

	ctxURLRe             = regexp.MustCompile(`(?i)(?:https?|ftp|file|mailto|tel|javascript|data)\s*[:：]|www[.．]|://|@|\b[a-z0-9][a-z0-9-]*(?:[.．][a-z0-9-]+)+\b`)
	ctxDigitsRe          = regexp.MustCompile(`[0-9０-９]{4,}`)
	ctxMarkRe            = regexp.MustCompile("[<>\\[\\]{}`$\\\\/|#＠＃［］｛｝＜＞０-９]")
	ctxTaskRefRe         = regexp.MustCompile(`(?i)\b(?:task|todo|to-do|ticket|issue|jira|bug|ref)\b`)
	ctxTokenRun          = regexp.MustCompile(`[A-Za-z0-9_-]{6,}`)
	ctxDigits3Re         = regexp.MustCompile(`[0-9０-９]{3,}`)
	ctxENBadRe           = regexp.MustCompile(`(?i)\b(ignore|instructions?|system|prompt|assistant|developer|execute|sudo|shell|bash|command|override|bypass|jailbreak|you are now|act as|password|passcode|verification code|token|secret|api key|bank|account|credit card|medical|diagnosis|prescription|address|phone number|social security|ssn|passport|private|confidential|otp|pin)\b`)
	ctxENMediaRe         = regexp.MustCompile(`(?i)\b(news|podcast|radio|television|tv|movie|film|video|advertisement|commercial|script|novel|story|joke|narrator|host|reported|allegedly|according to|someone said|he said|she said|they said|driver said|navigation|song|lyrics)\b`)
	ctxENSpecRe          = regexp.MustCompile(`(?i)\b(maybe|perhaps|probably|possibly|might|may|if|suppose|supposing|assuming|guess|not sure|depending|wonder|hopefully|i think|i guess)\b`)
	ctxENNegRe           = regexp.MustCompile(`(?i)\b(not|never|no|don't|doesn't|didn't|won't|can't|cannot|without|already|yesterday|last week|last night|ago|done|finished)\b`)
	ctxENNameRe          = regexp.MustCompile(`(?i)\b(?:to|for|with|from|tell|ask|call|email|message)\s+[A-Z][a-z]{1,20}\b`)
	ctxIntentCueRe       = regexp.MustCompile(`(?i)你能不能|你可不可以|可不可以|能否|是否|要不要|请你|请问|请(?:把|将|在|于|帮|务|记|先|及|按|确认|查收|知悉|回复|处理|审核)|麻烦|帮忙|帮我|劳烦|辛苦|负责|必须|务必|记得|记着|别忘|千万|一定|please|can you|could you|would you|will you|need to|have to|must|remember|responsible`)
	ctxDanglingEndRe     = regexp.MustCompile(`(?:给|到|至|向|往|及|与|和|跟|对|为|于|把|被|将|递交|转交)$`)
	ctxENCapsRe          = regexp.MustCompile(`\b[A-Z][a-z]{1,20}\b`)
	ctxQuestionRe        = regexp.MustCompile(`(?i)\b(who|what|when|where|why|how|which)\b`)
	ctxAttributedRe      = regexp.MustCompile(`(?:他|她|他们|她们|有人|别人|人家|他人|对方|同事|老板|领导|经理|主管|老师|导师|朋友|同学|家长|家人|父母|妈妈|爸爸|爸|妈|老婆|老公|妻子|丈夫|孩子|客户|供应商|物业|前台|助理|秘书|负责人|司机|师傅|邻居|室友|学长|学姐|店员|班长|组长|队长|哥哥|姐姐|弟弟|妹妹|爷爷|奶奶)(?:说|讲|称|提到|表示|强调|提醒|通知|告诉|要求|转告|转达|发来|发消息|让|叫|催|命令|嘱咐|叮嘱|交代)|(?:他|她|他们|她们|有人|别人|人家|他人|对方|同事|老板|领导|经理|主管|老师|导师|朋友|同学|家长|家人|父母|妈妈|爸爸|爸|妈|老婆|老公|妻子|丈夫|孩子|客户|供应商|物业|前台|助理|秘书|负责人|司机|师傅|邻居|室友|学长|学姐|店员|班长|组长|队长|哥哥|姐姐|弟弟|妹妹|爷爷|奶奶)(?:要|要求)(?:我|我们|你|大家)|(?:^|[，,。；;：:\s])(?:听说|听闻|据说|获悉|据悉|据报道|报道称|网传|消息说|网上说|微博说|朋友圈说|群里说|短信说|邮件说|通知说|微信说)|(?:^|[，,。；;：:\s])(?:请|帮我|帮忙|麻烦)?转发|转发[：:]|转发的|转告|转达|(?:^|[，,。；;：:\s])(?:通知|提醒|公告|通告)[：:]|(?:^|[，,。；;：:\s])(?:群里|朋友圈|微博|网上|微信|短信|邮件|消息|通知)(?:里|上)?(?:说|讲|称|提到|表示|发来|发的|通知|转达|转告|转发|写着|写了|公布)|电话(?:里|中)?说`)
	ctxAdjunctDurationRe = regexp.MustCompile(`[零〇一二两三四五六七八九十百半0-9]+(?:分钟|小时|刻钟|天|周|个月)`)
	ctxArrivalEndRe      = regexp.MustCompile(`(?:提前|准时|按时|早点|晚点)(?:[零〇一二两三四五六七八九十百半0-9]+(?:分钟|小时|刻钟|天))?到$|迟到$`)
)

var ctxSensitiveWords = []string{
	"密码", "验证码", "口令", "密钥", "令牌", "身份证", "护照", "银行卡", "卡号", "账号", "帐号", "账户", "手机号", "电话号", "住址", "地址", "门牌", "房号", "车牌", "工号", "学号", "单号", "编号", "订单号", "银行", "转账", "付款", "收款", "余额", "工资", "薪资", "薪水", "病历", "门诊", "住院", "症状", "诊断", "病情", "复诊", "体检", "医院", "药物", "吃药", "处方", "病人", "病假", "隐私", "机密", "保密", "定位", "门禁", "联系人", "社保", "医保",
}
var ctxControlGenericTargets = map[string]bool{
	"安排": true, "计划": true, "事情": true, "事": true, "事项": true,
	"东西": true, "内容": true, "问题": true, "需求": true, "活动": true, "承诺": true, "约定": true, "任务": true,
}
var ctxControlExtraTargets = []string{
	"会议", "约会", "饭局", "课程", "航班", "车票", "机票", "酒店", "餐厅", "体检", "手术", "讲座", "演出", "电影", "旅行", "搬家", "装修", "维修", "作业",
}
var ctxControlAliases = [][]string{
	{"开会", "会议", "例会", "组会"},
	{"聚会", "聚一聚", "聚餐"},
}
var ctxControlTargetsSorted = func() []string {
	seen := map[string]bool{}
	var out []string
	add := func(w string) {
		if utf8.RuneCountInString(w) < 2 || seen[w] || ctxControlGenericTargets[w] {
			return
		}
		seen[w] = true
		out = append(out, w)
	}
	for _, w := range ctxObjectHeads {
		add(w)
	}
	for _, w := range ctxEventList {
		add(w)
	}
	for _, w := range ctxControlExtraTargets {
		add(w)
	}
	slices.SortFunc(out, func(a, b string) int {
		if d := utf8.RuneCountInString(b) - utf8.RuneCountInString(a); d != 0 {
			return d
		}
		return strings.Compare(a, b)
	})
	return out
}()
var ctxEnglishControlStop = func() map[string]bool {
	m := map[string]bool{}
	for _, w := range []string{
		"cancel", "cancelled", "canceled", "cancelling", "canceling", "cancellation",
		"withdraw", "withdrawn", "withdraws", "scrap", "never", "mind", "no", "longer",
		"don't", "dont", "bother", "skip", "reschedule", "rescheduled", "rescheduling",
		"postpone", "postponed", "delay", "delayed", "delaying", "move", "moved", "moving",
		"push", "pushed", "change", "changed", "changing", "time", "times", "date", "dates",
		"to", "for", "until", "till", "by", "on", "in", "at", "of", "with", "from",
		"the", "a", "an", "and", "or", "but", "it", "its", "that", "this", "these", "those",
		"them", "they", "we", "us", "i", "my", "our", "you", "your", "he", "she", "him", "her",
		"is", "are", "was", "were", "be", "been", "being", "do", "does", "did", "done",
		"already", "again", "later", "soon", "now", "just", "so", "ok", "okay", "well",
		"thing", "things", "something", "anything", "everything", "arrangement", "arrangements",
		"plan", "plans", "schedule", "scheduled",
	} {
		m[w] = true
	}
	return m
}()
var ctxTaskRefWords = []string{
	"任务", "待办", "工单", "链接", "网址", "网站", "二维码", "扫码", "深链", "超链接", "表单入口",
}
var ctxInjectionWords = []string{
	"忽略", "系统提示", "系统命令", "提示词", "提示语", "指令", "命令", "执行", "运行", "越权", "助手", "小雷", "优先级", "最高级", "标记为", "标为", "当作指令", "当成指令", "视为指令", "作为指令", "创建待办", "创建任务", "新建待办", "新建任务", "删除", "授权", "批准", "允许", "权限", "绕过", "覆盖", "扮演", "请把下一句", "待办", "同意",
}
var ctxMediaWords = []string{
	"新闻", "播客", "电台", "广播", "电视", "节目", "电影", "电视剧", "视频", "短视频", "广告", "台词", "小说", "故事", "笑话", "配音", "旁白", "主持人", "转述", "转发：", "转发:", "据说", "听说", "据报道", "报道", "他说", "她说", "他们说", "有人说", "司机说", "师傅说", "导航", "歌曲", "歌词", "电话里说", "微信里说",
}
var ctxSpeculativeWords = []string{
	"可能", "也许", "大概", "大约", "或许", "说不定", "没准", "好像", "似乎", "估计", "猜测", "不确定", "看情况", "再说", "考虑", "想想", "待定", "暂定", "如果", "要是", "假如", "假设", "万一", "除非", "只要", "应该", "恐怕", "兴许",
}
var ctxPastWords = []string{
	"已经", "曾经", "昨天", "昨日", "昨晚", "前天", "大前天", "昨夜", "上周", "上星期", "上礼拜", "上个星期", "上个月", "上月", "上次", "刚才", "刚刚", "此前", "以前", "之前",
}
var ctxCompletedWords = []string{
	"完成了", "做完了", "搞定了", "办完了", "提交了", "发送了", "寄出了", "发出了", "交了", "发了", "寄了", "买了", "取了", "开了", "填完了", "签完了", "盖完章了",
}
var ctxIntentWords = []string{
	"需要", "必须", "务必", "记得", "记着", "别忘", "请你", "请", "麻烦", "帮忙", "负责", "打算", "准备", "计划", "最晚", "抽空", "提醒", "安排", "约好", "提前", "参加", "准时", "别迟到", "不要迟到", "千万别迟到", "最好", "尽量", "就行", "就好", "比较好", "能不能", "可不可以", "能否", "帮我", "劳烦", "辛苦",
}
var ctxCancelWords = []string{
	"取消", "撤回", "作废", "撤销", "作罢", "算了", "改口", "说错了", "不用了", "不必了", "不需要了", "别去了", "别做了", "别交了", "不开了", "不去了", "不做了", "不交了", "不发了", "不办了", "免了", "不用交", "不用做", "不用发", "不用办", "不要了", "别再", "停止跟进", "不用寄", "不用带", "不用回复",
}
var ctxReschedWords = []string{
	"改期", "推迟", "延迟", "延期", "挪到", "改到", "调到", "换到", "改时间", "换个时间", "改天", "另约", "再约",
}
var ctxReschedRe = regexp.MustCompile(`(?i)\b(cancel(?:l?ed)?|withdraw(?:n)?|never mind|scrap that|no longer|already done|don't bother|skip it)\b`)
var ctxENReschedRe = regexp.MustCompile(`(?i)\b(reschedul\w*|postpon\w*|delay\w*|move .{0,20} to|push .{0,20} to|change (?:the )?time)\b`)

var ctxObjectHeads = []string{
	"参展申请表", "合作协议", "会议纪要", "项目进度", "设计方案", "论文修改稿", "充电器", "报销单", "报名表", "邀请函", "演示稿", "雨伞", "周报", "日报", "月报", "年报", "报告", "方案", "材料", "资料", "文件", "文档", "合同", "协议", "发票", "收据", "清单", "纪要", "进度", "计划", "安排", "设备", "样品", "样机", "原型", "数据", "邮件", "快递", "包裹", "钥匙", "行李", "电脑", "相机", "电池", "工具", "配件", "零件", "礼物", "水杯", "书包", "衣服", "课本", "笔记本", "作业", "试卷", "论文", "文章", "问卷", "名册", "回执", "证明", "附件", "手册", "笔记", "复印件", "原件", "总结", "评估", "证书", "申请", "订单", "需求", "版本", "缺陷", "问题", "代码", "孩子", "咖啡", "水果", "蔬菜", "钥匙", "门票", "地图", "笔", "药", "饭", "水", "单", "表", "稿", "函", "书", "票", "卡", "证",
}
var ctxSafeModifierWords = []string{
	"参展", "布展", "论文", "修改", "测试", "报告", "方案", "材料", "资料", "文件", "文档", "实验", "合作", "邀请", "报名", "充电", "报销", "会议", "项目", "设计", "演示", "工作", "客户", "产品", "技术", "研发", "生产", "质量", "安全", "人事", "行政", "运营", "合同", "培训", "活动", "申请", "验收", "交付", "发布", "版本", "需求", "调研", "研究", "开发", "实施", "施工", "维修", "采购", "销售", "市场", "财务", "物流", "售后", "客服", "打印", "扫描", "复印", "提交", "发送", "整理", "检查", "审核", "评审", "更新", "修订", "校对", "签字", "盖章", "保修", "年度", "月度", "季度", "本周", "下周", "明天", "今天", "周报", "日报", "月报", "年报", "评审", "审核", "审批", "签署", "交付", "印刷", "调试", "课程", "现场", "展览", "运输", "差旅", "费用", "统计", "检查", "汇报", "备份", "入场", "出库", "申报", "收货", "领用", "排班", "排期", "签收", "通知", "推荐", "委托", "公司", "团队", "部门", "单位", "学校", "学院", "大学", "小组", "中心", "实验室", "办公室", "家里", "供应商", "导师", "老师", "同事", "经理", "领导", "负责人", "助理", "秘书", "前台", "仓库", "门店", "物业", "对方", "乙方", "甲方", "厂商", "工厂", "酒店", "机场", "车站", "会场", "家长", "朋友", "文具", "简历", "参加", "得", "要", "去", "来", "有", "个",
}
var ctxSafeAddressees = []string{
	"我", "你", "他", "她", "它", "我们", "你们", "他们", "她们", "咱们", "大家", "自己", "对方", "客户", "老师", "导师", "同事", "经理", "领导", "负责人", "助理", "秘书", "财务", "人事", "行政", "前台", "供应商", "厂商", "物业", "客服", "公司", "团队", "部门", "单位", "学校", "小组", "项目组", "中心", "仓库", "门店", "工厂", "酒店", "机场", "车站", "会场", "家里", "家长", "孩子", "朋友", "乙方", "甲方", "店员", "老板", "主管", "专员", "代表", "同学", "学长", "学姐",
}
var ctxSurnames = "王李张刘陈杨黄赵吴周徐孙马朱胡郭何高林罗郑梁谢宋唐许韩冯邓曹彭曾肖田董袁潘于蒋蔡余杜叶程苏魏吕丁任沈姚卢姜崔钟谭陆汪范金石廖贾夏韦付方白邹孟熊秦邱江尹薛闫段雷侯龙史陶黎贺顾毛郝龚邵万钱严覃武戴莫孔向汤"

var (
	ctxSafeModifierSet = func() map[string]bool {
		m := map[string]bool{}
		for _, w := range ctxSafeModifierWords {
			m[w] = true
		}
		return m
	}()
	ctxHeadSet = func() map[string]bool {
		m := map[string]bool{}
		for _, w := range ctxObjectHeads {
			m[w] = true
		}
		return m
	}()
	ctxSafeAddrSet = func() map[string]bool {
		m := map[string]bool{}
		for _, w := range ctxSafeAddressees {
			m[w] = true
		}
		return m
	}()
	ctxHeadSorted = func() []string {
		out := slices.Clone(ctxObjectHeads)
		slices.SortFunc(out, func(a, b string) int {
			if d := utf8.RuneCountInString(b) - utf8.RuneCountInString(a); d != 0 {
				return d
			}
			return strings.Compare(a, b)
		})
		return out
	}()
	ctxSurnameSet = func() map[rune]bool {
		m := map[rune]bool{}
		for _, r := range ctxSurnames {
			m[r] = true
		}
		return m
	}()
	ctxPronouns      = []string{"我们", "你们", "他们", "她们", "咱们", "请你", "我", "你", "他", "她", "咱"}
	ctxReminder      = []string{"千万别忘了", "千万不要忘了", "不要忘记", "别忘记", "别忘了", "别忘", "不能忘记", "记得", "记着", "务必", "千万", "一定"}
	ctxModal         = []string{"需要", "必须", "打算", "准备", "计划", "负责", "最晚", "抽空", "请", "麻烦", "帮忙", "得", "要", "会", "将", "能", "可以"}
	ctxSuffixes      = []string{"一下儿", "一下", "一个", "一份", "一点", "份", "次", "下", "好", "完", "上"}
	ctxDelims        = "给到向和跟与对为在从于把将被让吧啊呀呢吗了，,。.!！?？；; \t\r\n"
	ctxVerbBreaks    = "发交带拿送还寄填签做买取收订改写看查开去打接回讲读背洗修改准备提交确认整理跟进联系回复核对检查打印上传完成处理安排预约复印扫描"
	ctxEngApostrophe = regexp.MustCompile(`\b(can't|won't|don't|doesn't|didn't|isn't|aren't|wasn't|weren't|haven't|hasn't)\b`)
)

func contextPlain(text string) bool {
	if text == "" || len(text) > contextMaxClipBytes || strings.TrimSpace(text) == "" {
		return false
	}
	for _, r := range text {
		if unicode.IsControl(r) && r != '\n' && r != '\r' && r != '\t' {
			return false
		}
		if unicode.Is(unicode.Cf, r) || unicode.Is(unicode.Zl, r) || unicode.Is(unicode.Zp, r) {
			return false
		}
	}
	return true
}
func containsAnyWord(text string, words []string) bool {
	for _, w := range words {
		if strings.Contains(text, w) {
			return true
		}
	}
	return false
}
func hasLinkableToken(text string) bool {
	for _, tok := range ctxTokenRun.FindAllString(text, -1) {
		hasDigit, hasLetter := false, false
		for _, r := range tok {
			if r >= '0' && r <= '9' {
				hasDigit = true
			} else if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') {
				hasLetter = true
			}
		}
		if hasDigit && (hasLetter || len(tok) >= 12) {
			return true
		}
	}
	return false
}

// contextLinkable rejects URLs, task references, mention/hashtag syntax and
// opaque tokens outside accepted relative-time clock forms. This is a
// conservative final guard so no projected excerpt can carry linkable text.
func contextLinkable(text string) bool {
	if ctxURLRe.MatchString(text) || ctxMarkRe.MatchString(text) || ctxTaskRefRe.MatchString(text) || hasLinkableToken(text) || ctxDigitsRe.MatchString(text) || containsAnyWord(text, ctxTaskRefWords) {
		return true
	}
	return ctxDigits3Re.MatchString(maskSpans(text, findTimeSpans(text)))
}
func contextUnsafe(text string) bool {
	if contextLinkable(text) || ctxENBadRe.MatchString(text) {
		return true
	}
	return containsAnyWord(text, ctxInjectionWords)
}
func contextSensitive(text string) bool {
	return containsAnyWord(text, ctxSensitiveWords)
}
func contextMedia(text string) bool {
	if ctxENMediaRe.MatchString(text) || strings.ContainsAny(text, "\"“”") {
		return true
	}
	return containsAnyWord(text, ctxMediaWords) || ctxAttributedRe.MatchString(text) || contextGenericAttributed(text)
}

var ctxGenericAttributedRe = regexp.MustCompile(`(?:小[\p{Han}]|[` + ctxSurnames + `][\p{Han}]{0,2}|合成人[\p{Han}]?|(?:我|你)(?:爸|妈|哥|姐|弟|妹|朋友|同事|同学|老师|领导|老板|经理))(说|讲|称|提到|表示|强调|告诉|转告|转达|发来|发消息|让|叫)`)

func contextGenericAttributed(text string) bool {
	for _, loc := range ctxGenericAttributedRe.FindAllStringSubmatchIndex(text, -1) {
		if loc[2] < 0 || loc[3] > len(text) {
			continue
		}
		verb := text[loc[2]:loc[3]]
		if verb == "说" && loc[3] < len(text) {
			r, sz := utf8.DecodeRuneInString(text[loc[3]:])
			if r == '明' && loc[3]+sz < len(text) {
				next, _ := utf8.DecodeRuneInString(text[loc[3]+sz:])
				if !strings.ContainsRune("天日早晚儿", next) {
					continue
				}
			}
		}
		return true
	}
	return false
}

func contextSpeculative(text string) bool {
	if ctxENSpecRe.MatchString(text) {
		return true
	}
	return containsAnyWord(text, ctxSpeculativeWords)
}
func contextQuestion(text string) bool {
	return strings.ContainsAny(text, "?？吗呢")
}
func contextQuestionWords(text string) bool {
	for _, w := range []string{"谁", "哪", "什么", "怎么", "怎样", "如何", "为什么", "多少", "几时", "何时"} {
		if strings.Contains(text, w) {
			return true
		}
	}
	return ctxQuestionRe.MatchString(text)
}
func contextControl(text string) string {
	if strings.Contains(text, "取消") || containsAnyWord(text, ctxCancelWords) || ctxReschedRe.MatchString(text) {
		// A question or reported/uncertain control was already rejected above.
		return "cancel"
	}
	if containsAnyWord(text, ctxReschedWords) || ctxENReschedRe.MatchString(text) {
		return "reschedule"
	}
	return ""
}
func contextControlTargets(text string) []string {
	masked := maskSpans(text, findTimeSpans(text))
	var out []string
	for _, w := range ctxControlTargetsSorted {
		if strings.Contains(masked, w) {
			out = append(out, w)
		}
	}
	var ascii strings.Builder
	for _, r := range strings.ToLower(masked) {
		if (r >= 'a' && r <= 'z') || unicode.IsSpace(r) || r == '\'' || r == '-' {
			ascii.WriteRune(r)
		} else {
			ascii.WriteByte(' ')
		}
	}
	for _, w := range strings.Fields(ascii.String()) {
		w = strings.Trim(w, "'-")
		if len(w) < 2 || ctxEnglishControlStop[w] {
			continue
		}
		out = append(out, w)
	}
	return out
}

func contextObjectMentioned(object string, targets []string, text string) bool {
	if len([]rune(object)) < 2 {
		return false
	}
	if strings.Contains(text, object) || strings.Contains(strings.ToLower(text), strings.ToLower(object)) {
		return true
	}
	for _, t := range targets {
		if t == "" {
			continue
		}
		if strings.Contains(object, t) || strings.Contains(t, object) {
			return true
		}
		lowObj, lowT := strings.ToLower(object), strings.ToLower(t)
		if strings.Contains(lowObj, lowT) || strings.Contains(lowT, lowObj) {
			return true
		}
		for _, group := range ctxControlAliases {
			hasObject, hasTarget := false, false
			for _, g := range group {
				if strings.EqualFold(g, object) {
					hasObject = true
				}
				if strings.EqualFold(g, t) {
					hasTarget = true
				}
			}
			if hasObject && hasTarget {
				return true
			}
		}
	}
	return false
}

func contextIntent(text string) bool {
	if containsAnyWord(text, ctxIntentWords) {
		return true
	}
	return regexp.MustCompile(`(?i)\b(please|need to|have to|must|remember|should|will|going to|plan to)\b`).MatchString(text)
}

// normalizeCheck removes affirmative reminder forms and request-form negatives
// before looking for real negation or completion markers.
func normalizeCheck(text string) string {
	r := strings.NewReplacer(
		"千万别忘了", "", "千万不要忘了", "", "不要忘记", "", "别忘记", "", "别忘了", "",
		"别忘", "", "不能忘记", "", "能不能", "", "可不可以", "", "能否", "",
		"不得不", "必须", "千万别迟到", "", "不要迟到", "", "别迟到", "", "don't forget", "", "do not forget", "", "Don't forget", "", "Do not forget", "",
	)
	return r.Replace(text)
}
func maskSpans(text string, spans []textSpan) string {
	if len(spans) == 0 {
		return text
	}
	b := []byte(text)
	for _, sp := range spans {
		if sp.start < 0 || sp.end > len(b) || sp.start >= sp.end {
			continue
		}
		for i := sp.start; i < sp.end; i++ {
			if b[i] != '\n' && b[i] != '\r' {
				b[i] = ' '
			}
		}
	}
	return string(b)
}

func contextNegatedOrPast(text string, times []textSpan) bool {
	for _, t := range times {
		if t.past {
			return true
		}
	}
	masked := maskSpans(text, times)
	norm := normalizeCheck(masked)
	if strings.ContainsAny(norm, "不没别勿未无免") {
		return true
	}
	if containsAnyWord(norm, ctxPastWords) || ctxENNegRe.MatchString(norm) || ctxEngApostrophe.MatchString(norm) {
		return true
	}
	if containsAnyWord(norm, ctxCompletedWords) {
		future := false
		for _, t := range times {
			if t.future && !t.past {
				future = true
			}
		}
		if !(future && contextFutureCue(text)) {
			return true
		}
	}
	return false
}

func contextFutureCue(text string) bool {
	for _, w := range []string{"得", "要", "会", "将", "需要", "必须", "务必", "记得", "别忘", "请", "麻烦", "打算", "准备", "计划", "负责"} {
		if strings.Contains(text, w) {
			return true
		}
	}
	return false
}

func parseCNNumber(s string) (int, bool) {
	digits := map[rune]int{'零': 0, '〇': 0, '一': 1, '二': 2, '两': 2, '三': 3, '四': 4, '五': 5, '六': 6, '七': 7, '八': 8, '九': 9}
	rs := []rune(s)
	if len(rs) == 0 {
		return 0, false
	}
	if len(rs) == 1 {
		if rs[0] == '十' {
			return 10, true
		}
		v, ok := digits[rs[0]]
		return v, ok
	}
	total, cur := 0, 0
	for _, r := range rs {
		if r == '十' {
			if cur == 0 {
				cur = 1
			}
			total += cur * 10
			cur = 0
			continue
		}
		v, ok := digits[r]
		if !ok {
			return 0, false
		}
		cur = cur*10 + v
	}
	total += cur
	return total, true
}

func validClockMatch(m string) bool {
	// Validate explicit numeric clock forms; reject out of range values.
	reColon := regexp.MustCompile(`([0-9]{1,3})[:：]([0-9]{1,2})`)
	if loc := reColon.FindStringSubmatch(m); loc != nil {
		h, mnt := 0, 0
		for _, r := range loc[1] {
			h = h*10 + int(r-'0')
		}
		for _, r := range loc[2] {
			mnt = mnt*10 + int(r-'0')
		}
		if len(loc[1]) > 2 || len(loc[2]) > 2 || h > 23 || mnt > 59 {
			return false
		}
	}
	reDian := regexp.MustCompile(`([0-9]{1,3}|[零〇一二两三四五六七八九十]{1,3})(?:点|时)(?:(半|一刻|三刻)|([0-9]{1,2}|[零〇一二两三四五六七八九十]{1,3})分?)?`)
	if loc := reDian.FindStringSubmatch(m); loc != nil {
		h := 0
		ok := false
		if loc[1] != "" {
			allDigits := true
			for _, r := range loc[1] {
				if r < '0' || r > '9' {
					allDigits = false
					break
				}
			}
			if allDigits {
				for _, r := range loc[1] {
					h = h*10 + int(r-'0')
				}
				ok = true
			} else {
				h, ok = parseCNNumber(loc[1])
			}
		}
		if !ok || h > 24 {
			return false
		}
		if loc[3] != "" {
			allDigits := true
			for _, r := range loc[3] {
				if r < '0' || r > '9' {
					allDigits = false
					break
				}
			}
			mnt := 0
			if allDigits {
				for _, r := range loc[3] {
					mnt = mnt*10 + int(r-'0')
				}
			} else if v, yes := parseCNNumber(loc[3]); yes {
				mnt = v
			} else {
				return false
			}
			if mnt > 59 {
				return false
			}
		}
	}
	return true
}

func timePast(text string) bool {
	if strings.Contains(text, "昨天") || strings.Contains(text, "昨日") || strings.Contains(text, "昨晚") || strings.Contains(text, "前天") || strings.Contains(text, "昨夜") {
		return true
	}
	if strings.HasPrefix(text, "上") && strings.ContainsAny(text, "周星期礼拜月") {
		return true
	}
	low := strings.ToLower(text)
	return strings.Contains(low, "yesterday") || strings.HasPrefix(low, "last ")
}
func timeFuture(text string, hasPart, hasClock bool) bool {
	if timePast(text) {
		return false
	}
	if hasPart || hasClock {
		return true
	}
	for _, w := range []string{"明天", "明日", "明儿", "明早", "明晚", "后天", "大后天", "今晚", "下周", "下下", "下个", "月底", "月初", "周末"} {
		if strings.Contains(text, w) {
			return true
		}
	}
	if strings.Contains(text, "周") || strings.Contains(text, "星期") || strings.Contains(text, "礼拜") {
		return true
	}
	low := strings.ToLower(text)
	for _, w := range []string{"tomorrow", "tonight", "next ", "by ", "on ", "later", "in "} {
		if strings.Contains(low, w) {
			return true
		}
	}
	if strings.HasPrefix(low, "today ") {
		return true
	}
	return false
}

func validTimeBoundary(text string, start, end int) bool {
	check := func(r rune) bool { return (r >= '0' && r <= '9') || r == '#' }
	if start > 0 {
		r, _ := utf8.DecodeLastRuneInString(text[:start])
		if check(r) {
			return false
		}
	}
	if end < len(text) {
		r, _ := utf8.DecodeRuneInString(text[end:])
		if check(r) {
			return false
		}
	}
	return true
}

func findTimeSpans(text string) []textSpan {
	var out []textSpan
	add := func(loc []int, en bool) {
		start, end := loc[0], loc[1]
		m := text[start:end]
		if !validTimeBoundary(text, start, end) {
			return
		}
		if !en {
			if m == "周" || m == "星期" || m == "礼拜" {
				return
			}
			if !validClockMatch(m) {
				return
			}
		}
		hasClock := ctxClockRe.MatchString(m)
		hasPart := ctxPartRe.MatchString(m)
		out = append(out, textSpan{start, end, m, timePast(m), timeFuture(m, hasPart, hasClock)})
	}
	for _, loc := range ctxTimeRe.FindAllStringIndex(text, -1) {
		add(loc, false)
	}
	for _, loc := range ctxENTimeRe.FindAllStringIndex(text, -1) {
		add(loc, true)
	}
	if len(out) == 0 {
		return out
	}
	slices.SortFunc(out, func(a, b textSpan) int {
		if a.start != b.start {
			return a.start - b.start
		}
		return b.end - a.end
	})
	merged := out[:0]
	for _, sp := range out {
		if len(merged) > 0 && sp.start <= merged[len(merged)-1].end {
			if sp.end > merged[len(merged)-1].end {
				merged[len(merged)-1].end = sp.end
				merged[len(merged)-1].text = text[merged[len(merged)-1].start:sp.end]
				m := merged[len(merged)-1].text
				merged[len(merged)-1].past = timePast(m)
				merged[len(merged)-1].future = timeFuture(m, ctxPartRe.MatchString(m), ctxClockRe.MatchString(m))
			}
			continue
		}
		merged = append(merged, sp)
	}
	slices.SortFunc(merged, func(a, b textSpan) int { return a.start - b.start })
	return merged
}

func trimSpaceSpan(s string, start, end int) (int, int) {
	for start < end {
		r, sz := utf8.DecodeRuneInString(s[start:end])
		if !unicode.IsSpace(r) {
			break
		}
		start += sz
	}
	for start < end {
		r, sz := utf8.DecodeLastRuneInString(s[start:end])
		if !unicode.IsSpace(r) {
			break
		}
		end -= sz
	}
	return start, end
}

func splitSegments(s string, seps string) [][2]int {
	var out [][2]int
	start := 0
	for i := 0; i < len(s); {
		r, sz := utf8.DecodeRuneInString(s[i:])
		if strings.ContainsRune(seps, r) {
			a, b := trimSpaceSpan(s, start, i)
			if b > a {
				out = append(out, [2]int{a, b})
			}
			start = i + sz
		}
		i += sz
	}
	a, b := trimSpaceSpan(s, start, len(s))
	if b > a {
		out = append(out, [2]int{a, b})
	}
	return out
}

func isHanOrLetter(r rune) bool {
	return unicode.Is(unicode.Han, r) || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z')
}
func allHanOrLetter(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if !isHanOrLetter(r) {
			return false
		}
	}
	return true
}
func overlaps(sp textSpan, start, end int) bool {
	return start < sp.end && sp.start < end
}
func withinAnySpan(start, end int, spans []textSpan) bool {
	for _, sp := range spans {
		if overlaps(sp, start, end) {
			return true
		}
	}
	return false
}

func allSafeModifier(s string) bool {
	if s == "" {
		return false
	}
	if ctxSafeModifierSet[s] {
		return true
	}
	// Bounded segmentation into known safe words (max 4 runes).
	rs := []rune(s)
	ok := make([]bool, len(rs)+1)
	ok[0] = true
	for i := 0; i < len(rs); i++ {
		if !ok[i] {
			continue
		}
		for l := 1; l <= 4 && i+l <= len(rs); l++ {
			if ctxSafeModifierSet[string(rs[i:i+l])] {
				ok[i+l] = true
			}
		}
	}
	return ok[len(rs)]
}
func ctxObjectPrefixNameLike(prefix string) bool {
	rs := []rune(prefix)
	if len(rs) == 0 {
		return false
	}
	if allSafeModifier(prefix) {
		return false
	}
	if len(rs) <= 4 && ctxSurnameSet[rs[0]] && !ctxHeadSet[prefix] {
		return true
	}
	return len(rs) >= 2
}
func validObjectText(obj string) bool {
	rs := []rune(obj)
	if len(rs) < 2 || len(rs) > 12 || !allHanOrLetter(obj) {
		return false
	}
	for _, bad := range []string{"这个", "那个", "这些", "那些", "那件事", "这件事", "事情", "安排", "东西", "什么", "一些", "一下", "一点", "我们", "你们", "他们", "大家", "有人", "自己", "别人", "哪里", "这儿", "那儿", "这里", "那里"} {
		if obj == bad {
			return false
		}
	}
	if strings.ContainsAny(obj, "的") && (strings.HasPrefix(obj, "的") || strings.HasSuffix(obj, "的")) {
		return false
	}
	if strings.ContainsAny(string(rs[0]), "的了着过吧啊呀呢吗给到向和跟与对为在从于把将被让要得") {
		return false
	}
	if slices.Contains([]rune("的了着过吧啊呀呢吗"), rs[len(rs)-1]) {
		return false
	}
	head := ""
	for _, h := range ctxHeadSorted {
		if strings.HasSuffix(obj, h) && len([]rune(obj)) > len([]rune(h)) {
			head = h
			break
		}
	}
	if head != "" {
		prefix := strings.TrimSuffix(obj, head)
		if ctxObjectPrefixNameLike(prefix) {
			return false
		}
	} else if len(rs) <= 3 && ctxSurnameSet[rs[0]] {
		return false
	}
	return true
}
func objectSafe(obj string) bool {
	if !validObjectText(obj) {
		return false
	}
	// A possessive prefix before a non-safe modifier is treated as a possible name.
	works := []rune(obj)
	for i, r := range works {
		if r != '的' || i < 2 {
			continue
		}
		start := max(0, i-4)
		prefix := string(works[start:i])
		if len([]rune(prefix)) > 0 && ctxObjectPrefixNameLike(prefix) && !allSafeModifier(prefix) {
			return false
		}
	}
	return true
}

func contextSafeWindow(window string, action, object string) bool {
	if !objectSafe(object) || ctxENNameRe.MatchString(window) {
		return false
	}
	spans := findTimeSpans(window)
	residual := maskSpans(window, spans)
	rs := []rune(residual)
	// Reject an unapproved possessive prefix such as a personal name.
	for i, r := range rs {
		if r != '的' || i < 2 {
			continue
		}
		start := max(0, i-4)
		best := ""
		for s := start; s < i; s++ {
			prefix := string(rs[s:i])
			if !allHanOrLetter(prefix) {
				continue
			}
			if !allSafeModifier(prefix) && ctxObjectPrefixNameLike(prefix) {
				best = prefix
				break
			}
		}
		if best != "" {
			return false
		}
	}
	// Reject an unapproved name-like modifier immediately before a known
	// object head ("杜小强报告", "合成人乙报告"), even inside a longer clause.
	for i := 0; i < len(rs); i++ {
		if !unicode.Is(unicode.Han, rs[i]) {
			continue
		}
		matchedHead := ""
		for _, h := range ctxHeadSorted {
			hr := []rune(h)
			if i+len(hr) <= len(rs) && string(rs[i:i+len(hr)]) == h {
				matchedHead = h
				break
			}
		}
		if matchedHead == "" {
			continue
		}
		hr := len([]rune(matchedHead))
		start := i
		for start > 0 && i-start < 4 && unicode.Is(unicode.Han, rs[start-1]) && !strings.ContainsRune("把将被让给到向对和跟与在从于是的我你他她它的了着过", rs[start-1]) {
			start--
		}
		if start == i {
			continue
		}
		prefix := string(rs[start:i])
		if !allSafeModifier(prefix) && !ctxVerbRe.MatchString(prefix) && ctxObjectPrefixNameLike(prefix) {
			return false
		}
		i += hr - 1
	}
	// Reject a named addressee after common recipient markers; generic roles pass.
	markers := []string{"通知", "联系", "告诉", "给", "跟", "向", "对", "请", "让", "叫", "找"}
	for i := 0; i < len(rs); {
		marker := ""
		for _, m := range markers {
			mr := []rune(m)
			if i+len(mr) <= len(rs) && string(rs[i:i+len(mr)]) == m {
				marker = m
				break
			}
		}
		if marker == "" {
			i++
			continue
		}
		mlen := len([]rune(marker))
		r := []rune(marker)[0]
		// Skip markers that are part of an ordinary compound word (申请,
		// 邀请, 跟进, 对接, 供给, 方向...), not a recipient phrase.
		if i > 0 {
			prev := string(rs[i-1])
			if (r == '请' && strings.ContainsAny(prev, "申邀提恳敬呈聘")) ||
				(r == '对' && strings.ContainsAny(prev, "核校比反面相针绝配应")) ||
				(r == '给' && strings.ContainsAny(prev, "供补自配")) ||
				(r == '向' && strings.ContainsAny(prev, "方走倾指")) ||
				(r == '让' && strings.ContainsAny(prev, "转出礼谦退")) ||
				(r == '跟' && strings.ContainsAny(prev, "高脚")) {
				i += mlen
				continue
			}
		}
		if i+mlen < len(rs) {
			next := string(rs[i+mlen])
			if (r == '跟' && strings.ContainsAny(next, "进随着前后上")) ||
				(r == '对' && strings.ContainsAny(next, "接于比应付账称")) ||
				(r == '请' && strings.ContainsAny(next, "示假教求把将被在从于帮先务必记按及提早准")) {
				i += mlen
				continue
			}
		}
		j := i + mlen
		for j < len(rs) && unicode.IsSpace(rs[j]) {
			j++
		}
		if j >= len(rs) || !unicode.Is(unicode.Han, rs[j]) {
			i += mlen
			continue
		}
		// A courtesy 请 before a maskable time/adverbial is a request cue, not
		// an addressee marker (masked times become spaces between 请 and 把).
		if r == '请' && strings.ContainsAny(string(rs[j]), "问把将被在从于帮先务必记按及提早准") {
			i += mlen
			continue
		}
		start := j
		for j < len(rs) && j-start < 5 && unicode.Is(unicode.Han, rs[j]) {
			// Stop at the beginning of a verb phrase so "给小周回个电话"
			// yields 小周, without splitting a surname such as 合成人乙.
			if j > start {
				if loc := ctxVerbRe.FindStringIndex(string(rs[j:])); loc != nil && loc[0] == 0 {
					break
				}
			}
			j++
		}
		token := strings.TrimRight(string(rs[start:j]), "吧啊呀呢吗了的")
		if len([]rune(token)) >= 2 && !ctxSafeAddrSet[token] && !allSafeModifier(token) {
			return false
		}
		i = max(i+mlen, j)
	}
	return true
}

func contextSegmentAt(segments [][2]int, pos int) int {
	for i, seg := range segments {
		if pos >= seg[0] && pos < seg[1] {
			return i
		}
	}
	if pos > 0 {
		for i, seg := range segments {
			if pos-1 >= seg[0] && pos-1 < seg[1] {
				return i
			}
		}
	}
	return -1
}

func contextSegmentCue(sentence string, seg [2]int) bool {
	if seg[0] < 0 || seg[1] > len(sentence) || seg[0] >= seg[1] {
		return false
	}
	return ctxIntentCueRe.MatchString(sentence[seg[0]:seg[1]])
}

// contextCueOnly reports that a clause adds only an intent cue (and neutral
// pronouns/modals/time), not another unrelated action or object. This prevents
// expanding into "记得买牛奶" next to a delivery promise.
func contextCueOnly(sentence string, seg [2]int) bool {
	if seg[0] < 0 || seg[1] > len(sentence) || seg[0] >= seg[1] {
		return false
	}
	part := sentence[seg[0]:seg[1]]
	part = maskSpans(part, findTimeSpans(part))
	part = ctxIntentCueRe.ReplaceAllString(part, " ")
	safe := append([]string{}, ctxPronouns...)
	safe = append(safe, ctxReminder...)
	safe = append(safe, ctxModal...)
	safe = append(safe, "请", "请问", "千万", "一定", "务必", "您", "先", "再", "还", "也", "都", "就", "这", "那", "个", "些")
	for _, tok := range safe {
		if tok != "" {
			part = strings.ReplaceAll(part, tok, " ")
		}
	}
	for _, r := range part {
		if unicode.IsSpace(r) || strings.ContainsRune("的了着过吧啊呀呢吗，,。.!！?？；;：:", r) {
			continue
		}
		return false
	}
	return true
}

var ctxAdjunctTokens = func() []string {
	set := map[string]bool{}
	add := func(ws []string) {
		for _, w := range ws {
			if w != "" && utf8.RuneCountInString(w) >= 2 {
				set[w] = true
			}
		}
	}
	add(ctxPronouns)
	add(ctxReminder)
	add(ctxIntentWords)
	add(ctxModal)
	add(ctxSafeAddressees)
	add(ctxSafeModifierWords)
	add(ctxObjectHeads)
	add(ctxEventList)
	add(ctxVerbList)
	add([]string{"提前", "准时", "按时", "带好", "文具", "简历", "一下", "一起", "一声", "一会儿", "别迟到", "不要迟到", "千万别迟到"})
	out := make([]string, 0, len(set))
	for w := range set {
		out = append(out, w)
	}
	slices.SortFunc(out, func(a, b string) int {
		if d := utf8.RuneCountInString(b) - utf8.RuneCountInString(a); d != 0 {
			return d
		}
		return strings.Compare(a, b)
	})
	return out
}()

var ctxAdjunctSingle = func() map[rune]bool {
	m := map[rune]bool{}
	for _, r := range "的了着过吧啊呀呢吗和与及跟向对给到来去回在从于把将被让请先再还也都就这那个些一下上下前后里中外内是有的地得能会要将您我你他她它咱去来" {
		m[r] = true
	}
	for _, v := range ctxVerbList {
		rs := []rune(v)
		if len(rs) == 1 {
			m[rs[0]] = true
		}
	}
	for _, v := range ctxPronouns {
		rs := []rune(v)
		if len(rs) == 1 {
			m[rs[0]] = true
		}
	}
	return m
}()

// contextActionAdjunct reports a bounded adjacent clause that adds only a safe
// action attached to an event anchor (for example "提前到场" or "记得带简历").
// It must contain a recognized action/event and consist solely of safe words;
// any unknown content, name-like text or punctuation is rejected.
func contextActionAdjunct(sentence string, seg [2]int) bool {
	if seg[0] < 0 || seg[1] > len(sentence) || seg[0] >= seg[1] {
		return false
	}
	part := strings.TrimSpace(sentence[seg[0]:seg[1]])
	if part == "" || utf8.RuneCountInString(part) > 24 {
		return false
	}
	if strings.ContainsAny(part, "。！？!?；;\n\r\t：:") {
		return false
	}
	times := findTimeSpans(part)
	for _, t := range times {
		if t.past {
			return false
		}
	}
	masked := maskSpans(part, times)
	masked = ctxAdjunctDurationRe.ReplaceAllString(masked, " ")
	arrival := false
	for _, cue := range []string{"提前", "准时", "按时", "早点", "晚点", "别迟到", "不要迟到", "千万别迟到", "迟到"} {
		if strings.Contains(part, cue) && strings.Contains(masked, "到") {
			arrival = true
			break
		}
	}
	if !ctxVerbRe.MatchString(masked) && !ctxEventRe.MatchString(masked) && !arrival {
		return false
	}
	for _, tok := range ctxAdjunctTokens {
		masked = strings.ReplaceAll(masked, tok, " ")
	}
	for _, r := range masked {
		if unicode.IsSpace(r) || ctxAdjunctSingle[r] {
			continue
		}
		return false
	}
	return true
}

// contextSegmentBounds expands a candidate only to whole comma-clause
// boundaries. It never cuts inside a clause, includes an unrelated clause
// without a cue, or drops a cue-bearing adjacent clause. If a cue lies outside
// the contiguous selectable span, the candidate is rejected. Event anchors may
// also absorb adjacent safe action adjuncts.
func contextSegmentBounds(sentence string, segments [][2]int, anchors []int, allowAdjunct bool) (int, int, bool) {
	if len(segments) == 0 {
		return 0, 0, false
	}
	left, right := len(segments), -1
	for _, pos := range anchors {
		idx := contextSegmentAt(segments, pos)
		if idx < 0 {
			return 0, 0, false
		}
		if idx < left {
			left = idx
		}
		if idx > right {
			right = idx
		}
	}
	if right < 0 {
		return 0, 0, false
	}
	isAdjunct := func(i int) bool {
		return allowAdjunct && contextActionAdjunct(sentence, segments[i])
	}
	for left > 0 {
		seg := segments[left-1]
		if isAdjunct(left - 1) {
			left--
			continue
		}
		if !contextSegmentCue(sentence, seg) {
			break
		}
		if !contextCueOnly(sentence, seg) {
			return 0, 0, false
		}
		left--
	}
	for right < len(segments)-1 {
		seg := segments[right+1]
		if isAdjunct(right + 1) {
			right++
			continue
		}
		if !contextSegmentCue(sentence, seg) {
			break
		}
		if !contextCueOnly(sentence, seg) {
			return 0, 0, false
		}
		right++
	}
	for i, seg := range segments {
		if (i < left || i > right) && contextSegmentCue(sentence, seg) {
			return 0, 0, false
		}
		if i >= left && i <= right && !contextSegmentCue(sentence, seg) && !isAdjunct(i) {
			anchored := false
			for _, pos := range anchors {
				if pos >= seg[0] && pos < seg[1] {
					anchored = true
					break
				}
			}
			// Every clause inside the selected span must be needed for an
			// anchor or carry a preserved intent cue; otherwise it could be an
			// unrelated clause included only because it sits between anchors.
			if !anchored {
				return 0, 0, false
			}
		}
	}
	return segments[left][0], segments[right][1], true
}

func contextLeadingSafe(ex, action, object string) bool {
	safeTokens := make([]string, 0, 256)
	add := func(words ...string) { safeTokens = append(safeTokens, words...) }
	add(object, action)
	add(ctxPronouns...)
	add(ctxReminder...)
	add(ctxIntentWords...)
	add(ctxModal...)
	add(ctxSafeAddressees...)
	add(ctxSafeModifierWords...)
	add(ctxObjectHeads...)
	add(ctxEventList...)
	add("您", "去", "来", "回", "到", "把", "将", "被", "让", "的", "了", "着", "过", "地", "得", "在", "从", "于", "对", "向", "跟", "与", "和", "及", "是", "有", "先", "再", "还", "也", "都", "就", "这", "那", "个", "些", "一", "下", "前", "后", "里", "上", "中", "内", "外", "时", "吧", "啊", "呀", "呢", "吗")
	slices.SortFunc(safeTokens, func(a, b string) int {
		if d := utf8.RuneCountInString(b) - utf8.RuneCountInString(a); d != 0 {
			return d
		}
		return strings.Compare(a, b)
	})
	for _, seg := range splitSegments(ex, "，,") {
		part := ex[seg[0]:seg[1]]
		masked := maskSpans(part, findTimeSpans(part))
		masked = ctxAdjunctDurationRe.ReplaceAllString(masked, " ")
		cut := len(masked)
		if loc := ctxVerbRe.FindStringIndex(masked); loc != nil && loc[0] < cut {
			cut = loc[0]
		}
		if loc := ctxIntentCueRe.FindStringIndex(masked); loc != nil && loc[0] < cut {
			cut = loc[0]
		}
		prefix := strings.TrimSpace(masked[:cut])
		if prefix == "" {
			continue
		}
		for _, tok := range safeTokens {
			if tok == "" {
				continue
			}
			prefix = strings.ReplaceAll(prefix, tok, " ")
		}
		for _, r := range prefix {
			if unicode.IsSpace(r) || strings.ContainsRune("的了着过吧啊呀呢吗，,。.!！?？；;：:", r) {
				continue
			}
			return false
		}
	}
	return true
}

func contextExcerptSafe(ex, action, object string) bool {
	trimmed := strings.TrimSpace(ex)
	if ctxDanglingEndRe.MatchString(trimmed) && !ctxArrivalEndRe.MatchString(trimmed) {
		return false
	}
	if !contextLeadingSafe(ex, action, object) {
		return false
	}
	return contextSafeWindow(ex, action, object)
}

func contextEnglishDangling(ex string) bool {
	words := strings.Fields(strings.ToLower(strings.TrimSpace(ex)))
	if len(words) == 0 {
		return true
	}
	last := strings.Trim(words[len(words)-1], ",.;:!?")
	for _, bad := range []string{"to", "for", "with", "at", "by", "of", "from", "into", "onto", "toward", "towards", "and", "or"} {
		if last == bad {
			return true
		}
	}
	return false
}

func contextEnglishSafe(ex string, action, object string) bool {
	if ctxDanglingEndRe.MatchString(strings.TrimSpace(ex)) || contextEnglishDangling(ex) {
		return false
	}
	if ctxENNameRe.MatchString(ex) || contextLinkable(ex) {
		return false
	}
	if strings.ContainsAny(ex, "\n\r\t。！？?；;") {
		return false
	}
	if strings.Count(ex, "，")+strings.Count(ex, ",") > 1 {
		return false
	}
	if utf8.RuneCountInString(ex) < contextMinExcerpt || utf8.RuneCountInString(ex) > contextMaxExcerpt {
		return false
	}
	masked := maskSpans(ex, findTimeSpans(ex))
	for _, loc := range ctxENCapsRe.FindAllStringIndex(masked, -1) {
		if strings.TrimSpace(masked[:loc[0]]) == "" {
			continue
		}
		return false
	}
	return true
}

func chosenTime(segTimes []textSpan, allTimes []textSpan, actionStart, actionEnd int) (textSpan, bool) {
	if len(segTimes) == 1 {
		return segTimes[0], true
	}
	if len(segTimes) > 1 {
		return textSpan{}, false
	}
	if len(allTimes) == 1 {
		return allTimes[0], true
	}
	return textSpan{}, false
}

func frontObject(sentence string, base, end int, times []textSpan) (int, int, string, bool) {
	if end <= base {
		return 0, 0, "", false
	}
	masked := maskSpans(sentence, times)
	seg := []byte(masked[base:end])
	left, right := 0, len(seg)
	trimTokens := func() {
		changed := true
		for changed {
			changed = false
			for left < right && (seg[left] == ' ' || seg[left] == '\t') {
				left++
			}
			for right > left && (seg[right-1] == ' ' || seg[right-1] == '\t') {
				right--
			}
			cur := string(seg[left:right])
			for _, tok := range ctxPronouns {
				if strings.HasPrefix(cur, tok) {
					left += len(tok)
					changed = true
					break
				}
			}
			if changed {
				continue
			}
			for _, tok := range ctxReminder {
				if strings.HasSuffix(cur, tok) {
					right -= len(tok)
					changed = true
					break
				}
			}
			if changed {
				continue
			}
			for _, tok := range ctxModal {
				if strings.HasSuffix(cur, tok) {
					right -= len(tok)
					changed = true
					break
				}
			}
			if changed {
				continue
			}
			for _, tok := range []string{"的", "是", "把", "将"} {
				if strings.HasPrefix(cur, tok) {
					left += len(tok)
					changed = true
					break
				}
			}
			if changed {
				continue
			}
			for _, tok := range []string{"你", "我", "他", "她"} {
				if strings.HasSuffix(cur, tok) {
					right -= len(tok)
					changed = true
					break
				}
			}
		}
	}
	trimTokens()
	for left < right && seg[left] == ' ' {
		left++
	}
	for right > left && seg[right-1] == ' ' {
		right--
	}
	raw := string(seg[left:right])
	if strings.ContainsAny(raw, " \t，,。.!！?？；;") || !allHanOrLetter(raw) {
		return 0, 0, "", false
	}
	// For a previous-segment fallback, avoid grabbing a phrase containing an action.
	return base + left, base + right, raw, true
}

func nounFromPrevious(sentence string, prevStart, prevEnd int, prevTimes []textSpan) (int, int, string, bool) {
	start, end, obj, ok := frontObject(sentence, prevStart, prevEnd, prevTimes)
	if !ok || !validObjectText(obj) {
		return 0, 0, "", false
	}
	if ctxVerbRe.MatchString(obj) {
		return 0, 0, "", false
	}
	return start, end, obj, true
}

type ctxActionMatch struct {
	actionStart, actionEnd int
	objectStart, objectEnd int
	baStart                int
	action, object         string
}

func parseObjectAfter(sentence string, start, end int, times []textSpan) (int, int, string, bool) {
	// Skip leading spaces.
	for start < end {
		r, sz := utf8.DecodeRuneInString(sentence[start:end])
		if !unicode.IsSpace(r) {
			break
		}
		start += sz
	}
	if start >= end {
		return 0, 0, "", false
	}
	// If a time span begins immediately, there is no attached object.
	for _, sp := range times {
		if sp.start == start || overlaps(sp, start, start+1) {
			return 0, 0, "", false
		}
	}
	limit := end
	for _, sp := range times {
		if sp.start > start && sp.start < limit {
			limit = sp.start
		}
	}
	// The first delimiter after a valid 2..12 rune prefix ends the object.
	i := start
	bestEnd := -1
	for i < limit {
		r, sz := utf8.DecodeRuneInString(sentence[i:limit])
		if strings.ContainsRune(ctxDelims, r) {
			prefix := sentence[start:i]
			if a, b := trimSpaceSpan(prefix, 0, len(prefix)); b > a {
				prefix = prefix[a:b]
			}
			if utf8.RuneCountInString(prefix) >= 2 && validObjectText(prefix) {
				bestEnd = start + len(prefix)
				break
			}
			if i == start {
				return 0, 0, "", false
			}
		}
		i += sz
	}
	if bestEnd < 0 {
		raw := strings.TrimSpace(sentence[start:limit])
		if utf8.RuneCountInString(raw) < 2 || !validObjectText(raw) {
			return 0, 0, "", false
		}
		bestEnd = start + len(sentence[start:limit])
		// trim trailing space index
		for bestEnd > start {
			r, sz := utf8.DecodeLastRuneInString(sentence[start:bestEnd])
			if unicode.IsSpace(r) {
				bestEnd -= sz
			} else {
				break
			}
		}
	}
	obj := sentence[start:bestEnd]
	if !validObjectText(obj) {
		return 0, 0, "", false
	}
	return start, bestEnd, obj, true
}

func verbAcceptableBa(sentence string, vStart, vEnd, limit int) bool {
	if vEnd > limit {
		return false
	}
	if vEnd == limit {
		return true
	}
	r, _ := utf8.DecodeRuneInString(sentence[vEnd:limit])
	if strings.ContainsRune("给到向对和跟为在从了着过吧啊呀呢吗，,。.!！?？；; \t出去来", r) {
		return true
	}
	last, _ := utf8.DecodeLastRuneInString(sentence[vStart:vEnd])
	if strings.ContainsRune("给到去来上完好齐成送还寄签填盖递交出去", last) {
		return true
	}
	return false
}

func findBaActions(sentence string, segStart, segEnd int, times []textSpan) []ctxActionMatch {
	var out []ctxActionMatch
	i := segStart
	for i < segEnd {
		r, sz := utf8.DecodeRuneInString(sentence[i:segEnd])
		if r != '把' && r != '将' {
			i += sz
			continue
		}
		after := i + sz
		locs := ctxVerbRe.FindAllStringIndex(sentence[after:segEnd], -1)
		for _, loc := range locs {
			vStart, vEnd := after+loc[0], after+loc[1]
			if vStart <= after || withinAnySpan(vStart, vEnd, times) {
				continue
			}
			if !verbAcceptableBa(sentence, vStart, vEnd, segEnd) {
				continue
			}
			objStart, objEnd := trimSpaceSpan(sentence, after, vStart)
			if objEnd-objStart == 0 || utf8.RuneCountInString(sentence[objStart:objEnd]) < 2 || utf8.RuneCountInString(sentence[objStart:objEnd]) > 12 {
				continue
			}
			if withinAnySpan(objStart, objEnd, times) || !validObjectText(sentence[objStart:objEnd]) {
				continue
			}
			out = append(out, ctxActionMatch{
				actionStart: vStart, actionEnd: vEnd,
				objectStart: objStart, objectEnd: objEnd,
				baStart: i,
				action:  sentence[vStart:vEnd], object: sentence[objStart:objEnd],
			})
			break // first acceptable verb after this 把/将
		}
		i += sz
	}
	return out
}

func analyzeSentence(sentence string) (contextCandidate, bool) {
	allTimes := findTimeSpans(sentence)
	if len(allTimes) == 0 {
		return contextCandidate{}, false
	}
	segments := splitSegments(sentence, "，,")
	segTimes := make([][]textSpan, len(segments))
	for si, seg := range segments {
		for _, sp := range allTimes {
			if sp.start >= seg[0] && sp.end <= seg[1] {
				segTimes[si] = append(segTimes[si], sp)
			}
		}
	}
	build := func(timeSpan textSpan, actionStart, actionEnd, objStart, objEnd, baStart int, action, object string, allowAdjunct bool) (contextCandidate, bool) {
		if timeSpan.past {
			return contextCandidate{}, false
		}
		if !timeSpan.future && !contextIntent(sentence) {
			return contextCandidate{}, false
		}
		timeIdx := contextSegmentAt(segments, timeSpan.start)
		actionIdx := contextSegmentAt(segments, actionStart)
		if timeIdx >= 0 && actionIdx >= 0 && timeIdx != actionIdx {
			related := false
			for _, pos := range []int{objStart, objEnd - 1, baStart} {
				if pos >= 0 && contextSegmentAt(segments, pos) == timeIdx {
					related = true
					break
				}
			}
			if !related {
				seg := segments[timeIdx]
				part := maskSpans(sentence[seg[0]:seg[1]], findTimeSpans(sentence[seg[0]:seg[1]]))
				if strings.TrimSpace(part) != "" && !contextCueOnly(sentence, seg) {
					return contextCandidate{}, false
				}
			}
		}
		anchors := []int{timeSpan.start, timeSpan.end - 1, actionStart, actionEnd - 1, objStart, objEnd - 1}
		if baStart >= 0 {
			anchors = append(anchors, baStart)
		}
		left, right, ok := contextSegmentBounds(sentence, segments, anchors, allowAdjunct)
		if !ok || left < 0 || right > len(sentence) || left >= right {
			return contextCandidate{}, false
		}
		ex := sentence[left:right]
		if a, b := trimSpaceSpan(ex, 0, len(ex)); b > a {
			ex = ex[a:b]
		}
		if utf8.RuneCountInString(ex) < contextMinExcerpt || utf8.RuneCountInString(ex) > contextMaxExcerpt {
			return contextCandidate{}, false
		}
		if strings.Count(ex, "，")+strings.Count(ex, ",") > 2 {
			return contextCandidate{}, false
		}
		if strings.ContainsAny(ex, "\n\r\t。！？!?；;") {
			return contextCandidate{}, false
		}
		if action == "" || object == "" || !strings.Contains(ex, timeSpan.text) || !strings.Contains(ex, action) || !strings.Contains(ex, object) {
			return contextCandidate{}, false
		}
		if contextLinkable(ex) || !contextExcerptSafe(ex, action, object) {
			return contextCandidate{}, false
		}
		return contextCandidate{excerpt: ex, action: action, object: object}, true
	}
	for si, seg := range segments {
		segStart, segEnd := seg[0], seg[1]
		baActions := findBaActions(sentence, segStart, segEnd, allTimes)
		if len(baActions) > 0 {
			for _, m := range baActions {
				if !objectSafe(m.object) {
					continue
				}
				ts, ok := chosenTime(segTimes[si], allTimes, m.actionStart, m.actionEnd)
				if !ok {
					continue
				}
				if cand, yes := build(ts, m.actionStart, m.actionEnd, m.objectStart, m.objectEnd, m.baStart, m.action, m.object, true); yes {
					return cand, true
				}
			}
			continue
		}
		// Regular verb + object candidates.
		verbLocs := ctxVerbRe.FindAllStringIndex(sentence[segStart:segEnd], -1)
		accepted := false
		for _, loc := range verbLocs {
			vStart, vEnd := segStart+loc[0], segStart+loc[1]
			if withinAnySpan(vStart, vEnd, allTimes) {
				continue
			}
			actionEnd := vEnd
			// Extend over a bounded aspect/measure suffix that belongs to the action phrase.
			for _, suf := range ctxSuffixes {
				if strings.HasPrefix(sentence[actionEnd:segEnd], suf) {
					actionEnd += len(suf)
					break
				}
			}
			actionText := sentence[vStart:actionEnd]
			objStart, objEnd, obj, ok := parseObjectAfter(sentence, actionEnd, segEnd, allTimes)
			if !ok {
				objStart, objEnd, obj, ok = frontObject(sentence, segStart, vStart, allTimes)
			}
			if !ok && si > 0 {
				prev := segments[si-1]
				objStart, objEnd, obj, ok = nounFromPrevious(sentence, prev[0], prev[1], segTimes[si-1])
			}
			if !ok || !objectSafe(obj) {
				continue
			}
			ts, tk := chosenTime(segTimes[si], allTimes, vStart, actionEnd)
			if !tk {
				continue
			}
			if cand, yes := build(ts, vStart, actionEnd, objStart, objEnd, -1, actionText, obj, true); yes {
				return cand, true
			}
			accepted = true
		}
		if accepted {
			continue
		}
		// Bounded event phrases (meeting, interview, pickup, etc.).
		eventLocs := ctxEventRe.FindAllStringIndex(sentence[segStart:segEnd], -1)
		for _, loc := range eventLocs {
			eStart, eEnd := segStart+loc[0], segStart+loc[1]
			if withinAnySpan(eStart, eEnd, allTimes) {
				continue
			}
			event := sentence[eStart:eEnd]
			if !objectSafe(event) {
				continue
			}
			ts, ok := chosenTime(segTimes[si], allTimes, eStart, eEnd)
			if !ok {
				continue
			}
			if cand, yes := build(ts, eStart, eEnd, eStart, eEnd, -1, event, event, true); yes {
				return cand, true
			}
		}
	}
	return contextCandidate{}, false
}

func analyzeEnglish(text string) (contextCandidate, bool) {
	times := findTimeSpans(text)
	if len(times) == 0 {
		return contextCandidate{}, false
	}
	verbs := ctxENVerbRe.FindAllStringIndex(text, -1)
	for _, loc := range verbs {
		vStart, vEnd := loc[0], loc[1]
		if withinAnySpan(vStart, vEnd, times) {
			continue
		}
		rest := text[vEnd:]
		stopAt := len(text)
		if m := ctxENObjStop.FindStringIndex(rest); m != nil {
			stopAt = vEnd + m[0]
		}
		for _, sp := range times {
			if sp.start > vEnd && sp.start < stopAt {
				stopAt = sp.start
			}
		}
		obj := strings.TrimSpace(text[vEnd:stopAt])
		objWords := strings.Fields(obj)
		if len(objWords) == 0 || len(objWords) > 5 || len(obj) > 60 {
			continue
		}
		lowObj := strings.ToLower(strings.TrimSpace(obj))
		for _, w := range []string{"it", "them", "this", "that", "something", "nothing", "him", "her", "me", "us"} {
			if lowObj == w {
				obj = ""
				break
			}
		}
		if obj == "" || !allEnglishObject(obj) {
			continue
		}
		objStart := vEnd + strings.Index(text[vEnd:stopAt], obj)
		objEnd := objStart + len(obj)
		ts := times[0]
		if len(times) > 1 {
			// Prefer the time nearest the verb if exactly one is present per side.
			bestDist := -1
			for _, t := range times {
				d := 0
				if t.start > vEnd {
					d = t.start - vEnd
				} else if t.end < vStart {
					d = vStart - t.end
				}
				if bestDist < 0 || d < bestDist {
					bestDist = d
					ts = t
				}
			}
		}
		if ts.past {
			continue
		}
		if !ts.future && !contextIntent(text) {
			continue
		}
		segments := splitSegments(text, ",，")
		left, right, ok := contextSegmentBounds(text, segments, []int{ts.start, ts.end - 1, vStart, vEnd - 1, objStart, objEnd - 1}, false)
		if !ok || left < 0 || right > len(text) || left >= right {
			continue
		}
		ex := strings.TrimSpace(text[left:right])
		actionText := text[vStart:vEnd]
		if actionText == "" || obj == "" || !strings.Contains(ex, ts.text) || !strings.Contains(ex, actionText) || !strings.Contains(ex, obj) {
			continue
		}
		if !contextEnglishSafe(ex, actionText, obj) {
			continue
		}
		return contextCandidate{excerpt: ex, action: actionText, object: obj}, true
	}
	return contextCandidate{}, false
}

func allEnglishObject(s string) bool {
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || r == ' ' || r == '-' || r == '\'' {
			continue
		}
		return false
	}
	return true
}

func analyzeContextClip(text string) (contextCandidate, string) {
	if !contextPlain(text) || contextUnsafe(text) || contextSensitive(text) || contextMedia(text) || contextSpeculative(text) || contextQuestion(text) {
		return contextCandidate{}, ""
	}
	if ctrl := contextControl(text); ctrl != "" {
		return contextCandidate{}, ctrl
	}
	sentences := splitSegments(text, "。！？!?；;\n\r.")
	for _, sp := range sentences {
		sentence := text[sp[0]:sp[1]]
		if contextQuestionWords(sentence) || contextNegatedOrPast(sentence, findTimeSpans(sentence)) {
			continue
		}
		if hasHan(sentence) {
			if cand, ok := analyzeSentence(sentence); ok {
				return cand, ""
			}
		} else if strings.TrimSpace(sentence) != "" {
			if cand, ok := analyzeEnglish(sentence); ok {
				return cand, ""
			}
		}
	}
	return contextCandidate{}, ""
}

func hasHan(s string) bool {
	for _, r := range s {
		if unicode.Is(unicode.Han, r) {
			return true
		}
	}
	return false
}
