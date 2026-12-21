package assistantwire

// KnownReadError returns code when this build has words for it; any other (a newer hub's) read code is ReadFailed,
// so callers never show a raw i18n key.
func KnownReadError(code string) string {
	switch code {
	case ReadTimeout, ReadRateLimited, ReadLoginRefused, ReadFailed:
		return code
	}
	return ReadFailed
}
