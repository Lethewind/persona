package transcribeport

import "os"

// envOr reads an environment variable, treating an empty value as unset.
func envOr(key string) string {
	return os.Getenv(key)
}
