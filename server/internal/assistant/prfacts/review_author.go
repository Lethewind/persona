package prfacts

import "strings"

// BotReviewAuthor says whether the author of a review or comment, by login and user type, is a bot.
func BotReviewAuthor(login, userType string) bool {
	return strings.EqualFold(strings.TrimSpace(userType), "Bot") ||
		strings.HasSuffix(strings.ToLower(strings.TrimSpace(login)), "[bot]")
}

// WriteAssociation says whether an author's association with the repository lets them write to it.
func WriteAssociation(assoc string) bool {
	switch strings.ToUpper(strings.TrimSpace(assoc)) {
	case "OWNER", "MEMBER", "COLLABORATOR":
		return true
	default:
		return false
	}
}
