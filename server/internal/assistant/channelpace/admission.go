package channelpace

import "slices"

// SeenKeep is the maximum number of receipt ids retained per channel.
const SeenKeep = 300

// RememberSeen records message id in a channel's seen receipt window. It
// reports duplicate when the message id is empty or already present; in that
// case the window is returned unchanged. Otherwise it appends the id and
// trims the window to the most recent keep entries.
func RememberSeen(seen []string, msgID string, keep int) (next []string, duplicate bool) {
	if msgID == "" || slices.Contains(seen, msgID) {
		return seen, true
	}
	next = append(slices.Clone(seen), msgID)
	if keep > 0 && len(next) > keep {
		next = next[len(next)-keep:]
	}
	return next, false
}

// TrimSeen bounds a seen window to its most recent keep entries.
func TrimSeen(seen []string, keep int) []string {
	if keep <= 0 || len(seen) <= keep {
		return seen
	}
	return seen[len(seen)-keep:]
}
