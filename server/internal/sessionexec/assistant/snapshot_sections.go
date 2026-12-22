package assistant

import "strings"

// sectionKey is a line's subject: up to the first full-width colon, ASCII colon-space, or parenthesis, cut before the word "today" and
// without a count at its end, so a section is the same one whatever it says: "Lark calendar today next:" and "Lark
// calendar: no more meetings today", "Following (3):" and "Following: nothing", "Lark unread chats 3 (…)" and
// "Lark unread chats 4 (…)" (all in Chinese).
func sectionKey(line string) string {
	if head, _, ok := strings.Cut(line, ": "); ok && (head == "- Projects" || head == "- Space activity") {
		return head
	}
	if strings.HasPrefix(line, "- Memory (") {
		return "- Memory"
	}
	if strings.HasPrefix(line, englishTopicsSection+" (") {
		return englishTopicsSection
	}
	if strings.HasPrefix(line, englishLeaderDecisionsSection+" (") {
		return englishLeaderDecisionsSection
	}
	if strings.HasPrefix(line, quotaSection+" (") { // its header note may change wording; the subject does not
		return quotaSection
	}
	k, _, _ := strings.Cut(line, "：")
	k, _, _ = strings.Cut(k, ": ")
	k, _, _ = strings.Cut(k, "（")
	k, _, _ = strings.Cut(k, "今天")
	return sectionCount.ReplaceAllString(strings.TrimSpace(k), "")
}
