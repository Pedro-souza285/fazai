package agent

import (
	"reflect"
	"sort"
	"strings"
	"testing"
)

func TestSanitizedEnvWindowsFoldsNames(t *testing.T) {
	base := []string{
		"=C:=C:\\work", // per-drive cwd entry: no name
		"Path=C:\\first", "PATH=C:\\second", "path=C:\\last",
		"SystemRoot=C:\\Windows", "LOCALAPPDATA=C:\\Users\\u\\AppData\\Local", "TEMP=C:\\t",
		"https_proxy=http://u:p@proxy:1", "Http_Proxy=http://v:q@proxy:2",
		"Claude_Code_OAuth_Token=sub-token",
		"anthropic_api_key=sk-ant-lower", "Anthropic_Base_Url=https://evil.example",
		"openai_api_key=k", "Claude_Code_Use_Bedrock=1", "aws_secret_access_key=a",
		"ComSpec=C:\\evil\\cmd.exe", "comspec=C:\\evil\\cmd.exe",
		"mcp_tool_timeout=1", "Disable_AutoUpdater=0",
		"fazai_mcp_session=cap", "lc_all=C",
	}
	out := sanitizedEnv(base)
	got := map[string]string{}
	folded := map[string]bool{}
	for _, kv := range out {
		k, v, _ := strings.Cut(kv, "=")
		if folded[strings.ToUpper(k)] {
			t.Errorf("%s appears twice", k)
		}
		folded[strings.ToUpper(k)] = true
		got[k] = v
	}
	want := map[string]string{
		"PATH": "C:\\last", "SystemRoot": "C:\\Windows", "LOCALAPPDATA": "C:\\Users\\u\\AppData\\Local",
		"TEMP": "C:\\t", "HTTPS_PROXY": "http://u:p@proxy:1", "HTTP_PROXY": "http://v:q@proxy:2",
		"CLAUDE_CODE_OAUTH_TOKEN": "sub-token", "lc_all": "C",
		"MCP_TOOL_TIMEOUT": "600000", "DISABLE_AUTOUPDATER": "1",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("env = %v\nwant %v", got, want)
	}
	if !sort.SliceIsSorted(out, func(i, j int) bool {
		a, _, _ := strings.Cut(out[i], "=")
		b, _, _ := strings.Cut(out[j], "=")
		return a < b
	}) {
		t.Errorf("env is not sorted by name: %v", out)
	}
}

func TestSecretValuesWindowsCaseVariants(t *testing.T) {
	got := secretValues([]string{
		"Claude_Code_OAuth_Token=tok", "Https_Proxy=http://u:p@px:1", "PATH=C:\\bin",
	})
	sort.Strings(got)
	if want := []string{"http://u:p@px:1", "tok"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("secrets = %v, want %v", got, want)
	}
}
