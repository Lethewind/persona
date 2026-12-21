package assistantrecovery

// SameModelRetry is the one same-model continuation budget per model key. It
// reports whether the retry is still available and spends it on the first use.
// A key already retried returns false.
func SameModelRetry(retried map[string]bool, key string) bool {
	if retried[key] {
		return false
	}
	retried[key] = true
	return true
}

// SpendRetry marks key's same-model continuation as spent. The node chain owns
// the availability predicate (one retry per model key); this is the shared
// write for the ordinary retry and the safeguards/route branches.
func SpendRetry(retried map[string]bool, key string) { retried[key] = true }

// ToolSearchRetry is the chain's single tool-search-forced same-model resend.
// It reports whether this call spends the one retry.
func ToolSearchRetry(spent *bool) bool {
	if *spent {
		return false
	}
	*spent = true
	return true
}
