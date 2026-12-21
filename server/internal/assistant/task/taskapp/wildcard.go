package taskapp

// WildcardTracked reports whether a to-do belongs to a wildcard ("*") supervision sweep. A row with
// an origin is a conversation task. An origin-less row is normally a personal note the conversation
// sweep excludes, but once it carries a supervision ledger (a supervisor or review) a missed wake
// must not hide it behind the missing origin (#silent-wait).
func WildcardTracked(origin string, supervised bool) bool {
	return origin != "" || supervised
}
