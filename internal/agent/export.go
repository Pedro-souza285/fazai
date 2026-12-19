package agent

// SanitizedEnv is the environment Claude Code runs with (see sanitizedEnv). Exported so setup
// checks that run the CLI use the same allowlist and never pass an API key or provider override.
func SanitizedEnv(base []string) []string { return sanitizedEnv(base) }

// SanitizeDiag strips terminal escapes, redacts credentials and long encoded blobs, and bounds the
// length of text that came from a child process or a remote service before it is shown to the user.
func SanitizeDiag(raw string, secrets ...string) string { return sanitizeDiag(raw, secrets...) }
