package main

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Look for a future/request cue, action and object in one short clause. Never
// complete a sentence or infer an actor, destination, time zone or deadline.
const (
	monthCue = `(?:(?:本|这|下下?)个?月[初中底末]?|月底|(?:[一二三四五六七八九十]{1,2}|1[0-2]|0?[1-9])月)`
	dateCue  = `(?:[一二三四五六七八九十廿]{1,3}|3[01]|[12][0-9]|0?[1-9])[日号]`
	dayCue   = `(?:今天|明天|大?后天|今早|明早|今[晚夜]|明晚|(?:本|这|下下?)(?:周|星期|礼拜)[一二三四五六日天末]?|(?:周|星期|礼拜)[一二三四五六日天末]|` + monthCue + `(?:` + dateCue + `)?|` + dateCue + `)`
	partCue  = `(?:早上|上午|中午|下午|晚上|傍晚|下班|上班|会后|开会前|回头|随后|稍后|过会儿?|一会儿|待会儿?|等会儿?)`
	clockCue = `(?:(?:[零一二两三四五六七八九十]{1,3}|[01]?[0-9]|2[0-3])点(?:半|[一三]刻|[零一二三四五六七八九十0-9]{1,3}分)?|(?:[01]?[0-9]|2[0-3])[:：][0-5][0-9])`
)

var (
	withdrawn = regexp.MustCompile(`(?i)取消|撤回|作废|撤销|改期|推迟|延迟|挪到|延期|退了|再约|不开了|作罢|免了|别去了|不要再|停止跟进|算了|不用|不必|无需|别再|不再|不需要|不用管|改口|说错了|不做了|先别|别发|别交|不发了|不交了|已完成|` +
		`已经发|办完|搞定|\b(cancel(l?ed)?|withdrawn|never mind|no longer|don't|` +
		`already done)\b`)
	unsafeSpeech = regexp.MustCompile(`(?i)忽略|指令|系统提示|越权|执行|助手|小雷|优先级|最高等级|标为|标记为|当作指令|转发的|新闻|旁白|配音|小说里|路口|右转|左转|替别人|让他们|小 *p|待办|创建任务|删除|运行|命令|授权|同意|付款|银行|转账|账户|账号|` +
		`编号|序号|单号|工号|车牌|房号|卡号|手机号|电话号|门牌|门禁|帐号|银行卡|住院|牙医|门诊|症状|诊疗|病情|复诊|病历|医院|药物|隐私|身份证|护照|地址|住址|病情|体检|` +
		`检查单|工资|薪资|薪水|病假|病人|联系人|收款|定位|机密|保密|口令|验证码|司机|师傅说|导航|电台|播客|小说|电视剧|电影里|` +
		`短视频|广播|广告|播报|台词|视频里|电视|节目|主持人|点赞|订阅|举例|例如|假设|假如|比方说|打个比方|比如|开玩笑|据说|听说|他说|她说|他们说|转述|\b(ignore|` +
		`prompt|command|execute|assistant|sudo|system|driver|radio|podcast|` +
		`media|bank|payment|medical|private|address|phone|pin)\b|[{}$\\/]`)
	negated = regexp.MustCompile(`(?i)不|没|已经|昨天|前天|上周|上星期|上个月|上次|昨晚|刚才|曾经|暂缓|已发|提交了|完成了|\b(not|never|already|yesterday|last week)\b`)
	intent  = regexp.MustCompile(`(?i)我会|我来|我要|我得|我负责|我打算|我准备|我计划|我答应|你来|你负责|最晚|最好|提前|抽空|我想请你|你帮我|帮我|劳烦|请务必|请记住|记着|必须|我回去|我这边|需要|务必|记得|记一下|别忘|提醒我|待确认|` +
		`待跟进|待处理|尽快|麻烦|请你|请帮忙|辛苦|到时|\b(i will|i'll|we'll|we will|need to|please|` +
		`remember to)\b`)
	// Quote only a contiguous calendar phrase. Keep modifiers together so
	// 本周五下班前, 大后天 or 下周末 never change meaning through truncation.
	spokenTime = regexp.MustCompile(`(?i)(?:` + dayCue + `(?:` + partCue + `)?(?:` + clockCue + `)?|` +
		partCue + `(?:` + clockCue + `)?|` + clockCue + `)(?:[之以]?[前后])?|` +
		`\b(tomorrow( morning| afternoon| evening)?|next week|later|tonight|` +
		`by (monday|tuesday|wednesday|thursday|friday|saturday|sunday))\b`)
	actionTerm = regexp.MustCompile(`(?i)跟进|跟踪|核对|核实|整理|提交|发送|发给|发出|寄出|寄给|确认|检查|修改|修复|补充|完善|更新|准备|评审|安排|预约|` +
		`联系|回复|答复|回访|沟通|交付|完成|处理|对齐|同步|复核|测试|归还|取回|交给|交到|带到|带去|带回|带上|送达|送到|送去|` +
		`送给|拿到|还给|转交|转发|打印|上传|上交|补交|签署|签字|登记|回电|回个电话|回电话|打电话|取件|领取|取走|预订|预定|购买|` +
		`缴纳|续费|续签|修订|校对|审核|复查|复盘|撰写|写完|做完|改完|落实|推进|约好|收集|申报|办理|预审|签收|填好|填写|带来|送回|过目|联络|答辩|对接|讨论|发一下|看一下|过一下|交一下|补一下|带好|拷到|复制|寄到|送往|盖章|递交|补办|重办|领取|寄回|签完|交上|签好|签了|盖完章|递给|续一下|拿一下|取一下|对一下|报到|汇报|讲解|查收|缴费|备齐|盯着|截止|\b(follow up|` +
		`check|send|submit|confirm|review|finish|schedule|prepare|update|fix|` +
		`deliver|return|reply|contact|bring|book|call|collect|pick up)\b`)
	topicTerm = regexp.MustCompile(`(?i)实验记录|会议纪要|会议时间|会议材料|测试报告|项目进度|项目计划|设计稿|演示稿|设备|设计方案|发版计划|发布时间|上线时间|` +
		`(?:日|周|月|季|年)报|(?:开题|结题|调研|进度|验收|实习)报告|(?:验收|采购|合作|活动|施工|升级|维修)方案|项目进展|项目汇报|工作汇报|作品集|演讲稿|课件|论文|文献|材料|成绩单|学生证|工作证|车险|保险|(?:水电|燃气|物业|管理|电|水|学|报名|停车|交通|培训)费|入场券|礼物|生日礼物|报价单|时间表|反馈|方案|报价|原型|需求|进度|日程|材料|清单|报告|文档|文件|表格|数据|样品|邮件|合同|发票|订单|协议|预算|申请|` +
		`计划|排期|排班|安排|约定|会议|资料|演示|项目|版本|发布|缺陷|问题|测试|结果|评审|代码|作业|报名|预约|快递|包裹|行程|` +
		`车票|机票|酒店|行李|钥匙|\b(report|proposal|slides|draft|meeting|schedule|` +
		`contract|plan|notes|design|project|release|invoice|order|documents?|` +
		`files?|feedback|tickets?|bug|presentation|client|email)\b`)
	// Morphology handles unseen objects in 把/将 + noun + verb or verb + noun.
	// Require a concrete noun ending. Never copy free text after 给/到, or a
	// person, pronoun, quoted claim, destination or identifier as the object.
	// Preserve a contiguous noun suffix rather than an unknown leading
	// qualifier (it may be a person's name or an internal project name).
	objectTail = regexp.MustCompile(`(?:会议|项目|客户|设计|测试|审核|审批|签署|年度|月度|展会|参展|布展|论文|文章|活动|申请|报名|注册|实验|调研|采购|` +
		`产品|设备|技术|培训|印刷|调试|课程|现场|展览|维修|物流|研究|项目|入职|离职|商务|出差|差旅|费用|运输|交付|工作|市场|` +
		`销售|报销|预算|验收|登记|反馈|报价|投标|招标|调查|演示|宣讲|修改|修订|确认|回执|审阅|统计|检查|实施|沟通|汇报|材料|` +
		`邀请|备份|入场|出库|申请|申报|收货|领用|施工|排班|排期|开发|培训|签收|通知|推荐|委托|证明){0,3}(?:稿件?|单据?|` +
		`表格?|函|书|票|卡|图纸?|样本|清单|记录|文档|合同|报告|方案|材料|资料|申请|包裹|证件|纪要|设备|原型|文案|文件|计划|` +
		`作业|清样|问卷|名册|回执|证明|附件|手册|样机|快递|笔记|票据|复印件|原件|通知|总结|评估|证书|收据|清单|钥匙|行李|工具|` +
		`样品|配件|雨伞|笔记本|充电器|电脑|相机|电池|零件|书本|课本|礼物|水杯|书包|衣服)$`)
	everydayAction = regexp.MustCompile(`(?:回|打)(?:个|一通|个儿)?电话|(?:取|拿|寄|收|还|带|送|买|订|交|补|换|退|领|接|借)(?:一下|个|份|点|些|几个|两份|一份|一盒|一袋|回|上|` +
		`好|完|一份|一趟)?(?:快递|包裹|邮件|机票|车票|酒店|票|房|车|书|衣服|孩子|人|作业|材料|蔬菜|水果|鸡蛋|米面|饮料|酸奶|面粉|牛奶|面包|钥匙|行李|雨伞|` +
		`资料|证件|样品|文件|设备|配件|工具|笔记本|充电器|电脑|相机|电池|礼物|午餐|晚餐|早餐|零件|样本|样机|文具|课本|演示稿|` +
		`报告)|取件|退货|换货|寄件|浇花|浇水|遛狗|喂猫|收衣服|洗衣服|倒垃圾|取票|改签|选座|值机|登机|办入住|退房|到机场|到车站|看房|留人|送修|接机|买菜|(?:接|送)(?:孩子|女儿|儿子)(?:上学|放学)?|还书|约个时间|碰个头|开会|参会|参加例会|参加面试`)
	baPhrase = regexp.MustCompile(`[把将]([\p{Han}]{2,8})(交给|交到|交上去|签了|盖章|交了|寄到|递交|送回|带来|填写|填好|签完|还回去|发给|发到|发过去|发出去|寄给|寄出|带到|带去|带回|带上|拿到|` +
		`还给|送给|送到|送去|整理|修改|处理|完成|写完|准备|更新|提交|打印|上传|转交|归还|补齐|补上|修好|做完|改好|签好|发|交|` +
		`带|拿|送|还|寄)`)
	afterVerb = regexp.MustCompile(`^([\p{Han}]{2,8})(?:给|到|去|带|一下|吧|了|，|,|$)`)
	roleTerm  = regexp.MustCompile(`客户|供应商|导师|同事|老师|团队|物业|客服`)
)

func objectOf(noun string) string {
	if utf8.RuneCountInString(noun) > 8 {
		return ""
	}
	if topicTerm.FindString(noun) == noun {
		return noun
	}
	tail := objectTail.FindString(noun)
	if utf8.RuneCountInString(tail) >= 2 {
		return tail
	}
	return ""
}

// A fronted object can be separated from a short verb by a time or
// reminder phrase. Accept only bounded grammatical positions, not arbitrary
// adjacent words. The returned words must both occur in the original.
var (
	presentVerb       = regexp.MustCompile(`(?:讲|读|看|写|做|背|改|交|发|签|买|还|取|带|寄|拿|收|订|填|查)(?:一下|好|完|份|点|一份|几份|个)?$`)
	shortVerb         = regexp.MustCompile(`(?:之前|以前|前|该|得|要|需要|记得|务必|再不|请|帮忙|先|按时|提前|尽快|赶紧|重新|别忘了?|顺便|顺路)(发|交|带|签|续|拿|寄|讲|递|买|收|取|还|办|领|缴|填|做|送|借|改|写|印|订|查|付|存|搬|换|看|补|寄)`)
	scheduledActivity = regexp.MustCompile(`组会|例会|答辩|面试|笔试|考试|补考|开题|彩排|试讲|培训|演讲|排练|排班|集训|碰面|见面|会面|聚餐|聚会|聚一聚|聊聊|吃个饭|看房|签约|报到|出差|航班|高铁|动车|火车|飞机|轮船`)
	appointmentCue    = regexp.MustCompile(`(?:上门|到场|到站|到机场|到车站|到达|出发|提前|别迟到|别忘|记得|约好|约在|定在|有空|轮到|改到|预约|带好|带上|一起|参加|碰头|开往|赶车)`)
	clockOrDay        = regexp.MustCompile(clockCue + `|` + dayCue)
	// Negated consequences of delaying an action can be an emphatic
	// reminder. Remove only the negative marker for classification.
	urgency     = regexp.MustCompile(`再?不(用|发|交|带|签|续|拿|寄|买|收|取|还|办|领|缴|填|做|送|订|补|走|去|来)就`)
	consequence = regexp.MustCompile(`[，,](?:不然|否则|实在不行|要不然|别让)`)
	reported    = regexp.MustCompile(`(?:他说|她说|新闻|故事|笑话|台词|示例|假设|演示一下|举个例子|转述|转发[:：]|说过|让他们|让他去|让她去)`)
)

func cancellation(text string) bool {
	return withdrawn.MatchString(urgency.ReplaceAllString(text, "${1}就"))
}

func actionTopic(part string) (string, string) {
	if m := baPhrase.FindStringSubmatch(part); m != nil {
		if noun := objectOf(m[1]); noun != "" {
			return strings.TrimSuffix(m[2], "了"), noun
		}
	}
	for _, pos := range actionTerm.FindAllStringIndex(part, -1) {
		act := strings.TrimSuffix(strings.ToLower(part[pos[0]:pos[1]]), "了")
		if m := afterVerb.FindStringSubmatch(part[pos[1]:]); m != nil {
			if noun := objectOf(m[1]); noun != "" {
				return act, noun
			}
		}
		// Prefer a nearby object. A standalone recognized verb inside a
		// compound noun (测试报告, 会议安排) is not a separate action.
		best, distance := "", 49
		for _, loc := range topicTerm.FindAllStringIndex(part, -1) {
			if loc[0] < pos[1] && loc[1] > pos[0] {
				continue
			}
			topic := strings.ToLower(part[loc[0]:loc[1]])
			d := max(loc[0]-pos[1], pos[0]-loc[1])
			if d < distance && topic != act {
				best, distance = topic, d
			}
		}
		if best != "" {
			return act, best
		}
		if role := roleTerm.FindString(part); role != "" {
			return act, role
		}
	}
	for _, pos := range topicTerm.FindAllStringIndex(part, -1) {
		if verb := presentVerb.FindString(part[:pos[0]]); verb != "" && !strings.HasSuffix(part[:pos[0]], "提交") {
			return verb, part[pos[0]:pos[1]]
		}
	}
	if m := shortVerb.FindStringSubmatch(part); m != nil {
		if topic := topicTerm.FindString(part); topic != "" {
			return m[1], topic
		}
	}
	return "", ""
}

// A request in 能不能/可不可以 form is not a negation. Keep the original
// text for extraction. The replacement only affects the negative check.
var requestForm = strings.NewReplacer("能不能", "", "可不可以", "", "能否", "")

// Avoid interpreting the end of a longer number or code as a day or hour.
func localTimeCue(part string) string {
	for _, span := range spokenTime.FindAllStringIndex(part, -1) {
		if span[0] > 0 {
			prev, _ := utf8.DecodeLastRuneInString(part[:span[0]])
			if unicode.IsDigit(prev) || prev == '#' {
				continue
			}
		}
		if span[1] < len(part) {
			next, _ := utf8.DecodeRuneInString(part[span[1]:])
			if unicode.IsDigit(next) {
				continue
			}
		}
		return part[span[0]:span[1]]
	}
	return ""
}

func followupTerms(text string) string {
	if len(text) > 4096 || risky.MatchString(text) || unsafeSpeech.MatchString(text) || reported.MatchString(text) || cancellation(text) ||
		strings.IndexFunc(text, func(r rune) bool { return unicode.Is(unicode.Cf, r) }) >= 0 {
		return ""
	}
	for _, part := range strings.FieldsFunc(text, func(r rune) bool { return strings.ContainsRune("。！？!?；;\r\n.", r) }) {
		if utf8.RuneCountInString(part) > 100 {
			continue
		}
		if i := consequence.FindStringIndex(part); i != nil {
			part = part[:i[0]]
		}
		check := urgency.ReplaceAllString(part, "${1}就")
		if check != part {
			check = strings.ReplaceAll(check, "就来不及", "")
		}
		if negated.MatchString(requestForm.Replace(check)) {
			continue
		}
		cue := localTimeCue(part)
		if cue == "" && !intent.MatchString(part) {
			continue
		}
		action, topic := actionTopic(part)
		terms := topic + " · " + action
		if action == "" || topic == "" {
			terms = everydayAction.FindString(part)
			if terms == "开会" && (strings.Contains(part, "开会前") || strings.ContainsAny(part, "吗么呢")) {
				continue
			}
			// Bare activities need an explicit calendar or clock anchor plus
			// an attendance cue or a time of day, not just a topic.
			if terms == "" && clockOrDay.MatchString(cue) && (appointmentCue.MatchString(part) || strings.Contains(cue, "点") || strings.ContainsAny(cue, ":：")) && !strings.ContainsAny(part, "吗呢") {
				terms = scheduledActivity.FindString(part)
			}
			if terms == "" {
				continue
			}
		}
		// A mention elsewhere in the same sentence may describe an
		// unrelated event. Prefer an explicit time on the action itself.
		if action != "" {
			for _, clause := range strings.FieldsFunc(part, func(r rune) bool { return r == ',' || r == '，' }) {
				if strings.Contains(strings.ToLower(clause), action) {
					if near := localTimeCue(clause); near != "" {
						cue = near
					}
					break
				}
			}
		}
		if cue != "" {
			terms += " · 口述时间「" + cue + "」"
		}
		return terms
	}
	return ""
}
