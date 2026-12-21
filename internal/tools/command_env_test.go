package tools

import (
	"strings"
	"testing"
)

// Secret-looking names are refused in any case and however often they repeat, on every
// platform: the allowlist must not admit "github_Token" because it is spelled differently.
func TestSanitizeEnvRefusesCaseVariedAndRepeatedSecrets(t *testing.T) {
	got := sanitizeEnv([]string{
		"HOME=/h",
		"GITHUB_TOKEN=a", "github_token=b", "Github_Token=c",
		"anthropic_api_key=k", "Anthropic_Api_Key=k2",
		"fazai_session_capability=cap", "Fazai_Socket=/s",
		"claudecode=1", "my_Password=p", "aws_secret_access_key=s", "Lc_Api_Key=x",
		"LC_ALL=C", "XDG_SESSION_TOKEN=t", "xdg_session_token=t2",
		"PATH=/bin",
	})
	for _, kv := range got {
		k, _, _ := strings.Cut(kv, "=")
		u := strings.ToUpper(k)
		for _, s := range envSecretish {
			if strings.Contains(u, s) {
				t.Fatalf("secret-looking %q passed: %q", kv, got)
			}
		}
	}
	if strings.Join(got, ",") != "HOME=/h,LC_ALL=C,PATH=/bin" {
		t.Fatalf("env %q", got)
	}
}

// The registry hands the runner the sanitized environment, whatever the daemon's held.
func TestRunCommandSecretsNeverReachTheRunner(t *testing.T) {
	c := newConvDeps(t)
	c.environ = []string{
		"PATH=/bin", "Anthropic_Api_Key=sk", "ANTHROPIC_API_KEY=sk2", "github_token=t",
		"Fazai_Session_Capability=cap", "HOME=/home/u",
	}
	c.run(t, "run_command", `{"command":"set"}`)
	if got := strings.Join(c.cmds.Calls()[0].Env, ","); got != "PATH=/bin,HOME=/home/u" {
		t.Fatalf("env %q", got)
	}
}

// The description names the platform's shell and what a timeout ends.
func TestRunCommandDescriptionNamesTheShell(t *testing.T) {
	d := runCommandDef().desc
	if !strings.Contains(d, "Run a shell command with "+shellName+" ") || !strings.Contains(d, commandScope) {
		t.Fatalf("description %q", d)
	}
}

// Prepare resolves the shell argv the approval stands for, and Run hands the runner exactly
// that argv, directory and line: nothing is rebuilt between approval and execution.
func TestRunCommandApprovedLineRunsExactly(t *testing.T) {
	c := newConvDeps(t)
	line := `echo "a & b" | x ^& %PATH% $HOME 'q' ; y`
	p := c.prepare(t, "run_command", jsonArgs(t, map[string]any{"command": line}))
	if !p.MandatoryApproval || !strings.HasPrefix(p.Step.Detail, line+"\n(in "+testWorkDir+", ") {
		t.Fatalf("prepared %+v", p)
	}
	if n := len(c.cmds.Calls()); n != 0 {
		t.Fatalf("%d commands ran before approval", n)
	}
	if _, err := p.Run(t.Context()); err != nil {
		t.Fatal(err)
	}
	calls := c.cmds.Calls()
	if len(calls) != 1 {
		t.Fatalf("%d calls", len(calls))
	}
	wantArgv(t, calls[0], wantShellArgv(t, line)...)
	if calls[0].Dir != testWorkDir || !calls[0].ReapGroup || calls[0].Detached {
		t.Fatalf("cmd %+v", calls[0])
	}
}
