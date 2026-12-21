package health

import (
	"errors"
	"io/fs"
	"strings"

	"github.com/nathabonfim59/fazai/internal/agent"
	"github.com/nathabonfim59/fazai/internal/winsys"
)

// linkCodexAuth makes the user's login visible in codexHome through the helper Codex sessions use
// (agent.LinkCodexLogin): a private copy of a verified, private, regular auth.json, since Windows
// symlinks need a privilege ordinary users lack. finish must run after the Codex children exited
// and before codexHome is removed: it writes a login Codex refreshed back to the user's file,
// only while that file still holds the bytes copied in. A missing login is not a failure
// (hasFileAuth false): the status check reports it.
//
// Details are fixed phrases: the helper's errors name the user's profile folder, and nothing of
// the login file's contents ever reaches a Result.
func linkCodexAuth(base []string, codexHome string) (hasFileAuth bool, finish func() error, failed *Result) {
	const label = "Codex CLI"
	login, err := agent.LinkCodexLogin(base, codexHome)
	if err == nil {
		return true, login.Finish, nil
	}
	if errors.Is(err, agent.ErrCodexNotLoggedIn) {
		return false, nil, nil
	}
	r := codexAuthFailure(label, err)
	return false, nil, &r
}

func codexAuthFailure(label string, err error) Result {
	const permFix = "Check permissions on your Codex auth file, then run codex login status in a terminal."
	switch {
	case errors.Is(err, winsys.ErrNotPrivate):
		return agentResult(label, Failed, "Codex login file can be read by other accounts",
			"Make your Codex auth file readable only by your account, or run codex login again, then check again.",
			"auth.json is not private to this user")
	case errors.Is(err, winsys.ErrReparse), strings.Contains(err.Error(), "not a regular file"):
		return agentResult(label, Failed, "Codex login file isn't a regular file",
			"Run codex login and sign in with ChatGPT.", "auth.json is not a regular file")
	case errors.Is(err, fs.ErrPermission):
		return agentResult(label, Failed, "Couldn't read Codex login state", permFix, "permission denied")
	case strings.Contains(err.Error(), "isn't valid"):
		return agentResult(label, Failed, "Codex login file isn't valid",
			"Run codex login and sign in with ChatGPT.", "auth.json is not a JSON object")
	case strings.Contains(err.Error(), "neither CODEX_HOME nor"):
		return agentResult(label, Failed, "Couldn't find the Codex login folder",
			"Set USERPROFILE or CODEX_HOME to an absolute path, then check again.", "no Codex home")
	}
	return agentResult(label, Failed, "Couldn't read Codex login state", permFix, "could not use the login file")
}
