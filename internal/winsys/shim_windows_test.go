package winsys

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// Shims as npm's cmd-shim writes them (CRLF line endings).
const (
	shimCurrentNode = "@ECHO off\r\n" +
		"GOTO start\r\n" +
		":find_dp0\r\n" +
		"SET dp0=%~dp0\r\n" +
		"EXIT /b\r\n" +
		":start\r\n" +
		"SETLOCAL\r\n" +
		"CALL :find_dp0\r\n" +
		"\r\n" +
		"IF EXIST \"%dp0%\\node.exe\" (\r\n" +
		"  SET \"_prog=%dp0%\\node.exe\"\r\n" +
		") ELSE (\r\n" +
		"  SET \"_prog=node\"\r\n" +
		"  SET PATHEXT=%PATHEXT:;.JS;=;%\r\n" +
		")\r\n" +
		"\r\n" +
		"endLocal & goto #_undefined_# 2>NUL || title %COMSPEC% & \"%_prog%\"  \"%dp0%\\node_modules\\@openai\\codex\\bin\\codex.js\" %*\r\n"

	shimOldNode = "@IF EXIST \"%~dp0\\node.exe\" (\r\n" +
		"  \"%~dp0\\node.exe\"  \"%~dp0\\..\\opencode-ai\\bin\\opencode\" %*\r\n" +
		") ELSE (\r\n" +
		"  @SETLOCAL\r\n" +
		"  @SET PATHEXT=%PATHEXT:;.JS;=;%\r\n" +
		"  node  \"%~dp0\\..\\opencode-ai\\bin\\opencode\" %*\r\n" +
		")\r\n"

	shimDirect = "@ECHO off\r\n" +
		"GOTO start\r\n" +
		":find_dp0\r\n" +
		"SET dp0=%~dp0\r\n" +
		"EXIT /b\r\n" +
		":start\r\n" +
		"SETLOCAL\r\n" +
		"CALL :find_dp0\r\n" +
		"\"%dp0%\\node_modules\\agent\\bin\\agent.exe\"   %*\r\n"
)

func TestParseShimLayouts(t *testing.T) {
	cases := []struct {
		name, text, target string
		node               bool
	}{
		{"current node", shimCurrentNode, `node_modules\@openai\codex\bin\codex.js`, true},
		{"current node LF", strings.ReplaceAll(shimCurrentNode, "\r\n", "\n"), `node_modules\@openai\codex\bin\codex.js`, true},
		{"old node", shimOldNode, `..\opencode-ai\bin\opencode`, true},
		{"direct exe", shimDirect, `node_modules\agent\bin\agent.exe`, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			target, node, err := parseShim(tc.text)
			if err != nil {
				t.Fatalf("parseShim: %v", err)
			}
			if target != tc.target || node != tc.node {
				t.Fatalf("got (%q, %v), want (%q, %v)", target, node, tc.target, tc.node)
			}
		})
	}
}

func TestParseShimRejects(t *testing.T) {
	withTarget := func(rel string) string {
		return strings.Replace(shimCurrentNode, `node_modules\@openai\codex\bin\codex.js`, rel, 1)
	}
	cases := map[string]string{
		"sh interpreter": strings.NewReplacer(`%dp0%\node.exe"`, `%dp0%\sh.exe"`, `"_prog=node"`, `"_prog=sh"`).
			Replace(shimCurrentNode),
		"pwsh else branch":  strings.Replace(shimCurrentNode, `"_prog=node"`, `"_prog=pwsh"`, 1),
		"interpreter flags": strings.Replace(shimCurrentNode, `"%_prog%"  "%dp0%`, `"%_prog%" --inspect "%dp0%`, 1),
		"extra command": shimCurrentNode +
			"\"%dp0%\\other\\evil.exe\" %*\r\n",
		"lines disagree": strings.Replace(shimOldNode, `node  "%~dp0\..\opencode-ai\bin\opencode"`,
			`node  "%~dp0\..\other\bin\other"`, 1),
		"no command line":   "@ECHO off\r\nEXIT /b\r\n",
		"direct non-exe":    strings.Replace(shimDirect, `agent.exe"`, `agent.js"`, 1),
		"arguments rewired": strings.Replace(shimDirect, `%*`, `--x %*`, 1),
		"pipe after args":   strings.Replace(shimDirect, `%*`, `%* | more`, 1),
		"variable target":   withTarget(`%APPDATA%\x.js`),
		"delayed expansion": withTarget(`!X!\x.js`),
		"caret":             withTarget(`a^b.js`),
		"ampersand":         withTarget(`a&calc.js`),
		"slash-rooted":      withTarget(`/x/cli.js`),
		"backslash-rooted":  withTarget(`\x\cli.js`),
		"drive":             withTarget(`C:\x\cli.js`),
		"stream":            withTarget(`cli.js:evil`),
		"control":           withTarget("cli\x01.js"),
		"wildcard":          withTarget(`cli*.js`),
	}
	for name, text := range cases {
		t.Run(name, func(t *testing.T) {
			if target, _, err := parseShim(text); !errors.Is(err, ErrUnsupportedShim) {
				t.Fatalf("parseShim = %q, %v; want ErrUnsupportedShim", target, err)
			}
		})
	}
}

// writeFile creates dir/rel with content, making parent directories.
func writeFile(t *testing.T, dir, rel, content string) string {
	t.Helper()
	p := filepath.Join(dir, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestResolveAgentShimWithBundledNode(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "npm prefix")
	writeFile(t, dir, "codex.cmd", shimCurrentNode)
	script := writeFile(t, dir, `node_modules\@openai\codex\bin\codex.js`, "")
	node := writeFile(t, dir, "node.exe", "")
	got, err := ResolveAgent("codex", []string{"Path=" + dir})
	if err != nil {
		t.Fatal(err)
	}
	want := AgentCommand{Path: node, Args: []string{script}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	if argv := got.Argv("-p", "a b"); !reflect.DeepEqual(argv, []string{node, script, "-p", "a b"}) {
		t.Fatalf("Argv = %q", argv)
	}
}

func TestResolveAgentShimUsesNodeExeOnPath(t *testing.T) {
	root := t.TempDir()
	shims := filepath.Join(root, "shims")
	nodeDir := filepath.Join(root, "node js")
	writeFile(t, shims, "opencode.cmd", shimOldNode)
	script := writeFile(t, root, `opencode-ai\bin\opencode`, "")
	writeFile(t, nodeDir, "node.cmd", "@echo decoy\r\n") // never node.cmd
	nodeExe := writeFile(t, filepath.Join(root, "later"), "node.exe", "")
	env := []string{"PATH=" + strings.Join([]string{shims, nodeDir, filepath.Dir(nodeExe)}, ";")}
	got, err := ResolveAgent("opencode", env)
	if err != nil {
		t.Fatal(err)
	}
	if got.Path != nodeExe || len(got.Args) != 1 || got.Args[0] != filepath.Clean(script) {
		t.Fatalf("got %+v, want node %s and script %s", got, nodeExe, script)
	}
}

func TestResolveAgentLookup(t *testing.T) {
	root := t.TempDir()
	first, second := filepath.Join(root, "first"), filepath.Join(root, "second dir")
	exe := writeFile(t, second, "agent.exe", "")
	writeFile(t, second, "agent.cmd", shimDirect) // .exe wins in the same directory

	t.Run("exe before cmd, mixed-case key, quoted entry", func(t *testing.T) {
		got, err := ResolveAgent("agent", []string{`pAtH=` + first + `;"` + second + `"`})
		if err != nil || got.Path != exe || len(got.Args) != 0 {
			t.Fatalf("got %+v, %v; want %s", got, err, exe)
		}
	})
	t.Run("last duplicate PATH wins", func(t *testing.T) {
		env := []string{"PATH=" + second, "Path=" + first}
		if _, err := ResolveAgent("agent", env); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("err = %v, want not found", err)
		}
	})
	t.Run("relative and empty entries skipped, no cwd", func(t *testing.T) {
		t.Chdir(second) // agent.exe is right here; it must still not be found
		if _, err := ResolveAgent("agent", []string{`PATH=;.;second dir;` + first}); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("err = %v, want not found", err)
		}
	})
	t.Run("explicit absolute exe", func(t *testing.T) {
		got, err := ResolveAgent(exe, nil)
		if err != nil || got.Path != exe {
			t.Fatalf("got %+v, %v", got, err)
		}
	})
	t.Run("explicit relative path refused", func(t *testing.T) {
		if _, err := ResolveAgent(`second dir\agent.exe`, nil); err == nil {
			t.Fatal("relative path accepted")
		}
	})
	t.Run("explicit bat refused", func(t *testing.T) {
		bat := writeFile(t, root, "x.bat", "@echo hi\r\n")
		if _, err := ResolveAgent(bat, nil); err == nil {
			t.Fatal(".bat accepted")
		}
	})
	t.Run("missing", func(t *testing.T) {
		if _, err := ResolveAgent("nope", []string{"PATH=" + first}); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("err = %v, want not found", err)
		}
	})
	t.Run("empty name", func(t *testing.T) {
		if _, err := ResolveAgent("", nil); err == nil {
			t.Fatal("empty name accepted")
		}
	})
}

func TestResolveAgentShimFailures(t *testing.T) {
	t.Run("missing script", func(t *testing.T) {
		dir := t.TempDir()
		writeFile(t, dir, "codex.cmd", shimCurrentNode)
		writeFile(t, dir, "node.exe", "")
		if _, err := ResolveAgent("codex", []string{"PATH=" + dir}); err == nil {
			t.Fatal("missing script accepted")
		}
	})
	t.Run("no node", func(t *testing.T) {
		dir := t.TempDir()
		writeFile(t, dir, "codex.cmd", shimCurrentNode)
		writeFile(t, dir, `node_modules\@openai\codex\bin\codex.js`, "")
		if _, err := ResolveAgent("codex", []string{"PATH=" + dir}); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("err = %v, want node not found", err)
		}
	})
	t.Run("oversized", func(t *testing.T) {
		dir := t.TempDir()
		writeFile(t, dir, "codex.cmd", strings.Repeat("REM\r\n", maxShimBytes/5+1)+shimCurrentNode)
		if _, err := ResolveAgent("codex", []string{"PATH=" + dir}); !errors.Is(err, ErrUnsupportedShim) {
			t.Fatalf("err = %v, want ErrUnsupportedShim", err)
		}
	})
	t.Run("unsupported", func(t *testing.T) {
		dir := t.TempDir()
		writeFile(t, dir, "codex.cmd", "@echo off\r\ncmd /c %*\r\n")
		if _, err := ResolveAgent("codex", []string{"PATH=" + dir}); !errors.Is(err, ErrUnsupportedShim) {
			t.Fatalf("err = %v, want ErrUnsupportedShim", err)
		}
	})
}

// End to end: a shim resolves to a real program (this test binary as node.exe), started in a job,
// and arguments full of cmd.exe syntax reach it verbatim: nothing was interpreted by a shell.
func TestResolvedShimRunsWithoutShell(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "npm prefix")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	writeFile(t, dir, "codex.cmd", shimCurrentNode)
	script := writeFile(t, dir, `node_modules\@openai\codex\bin\codex.js`, "")
	copyHelper(t, dir, "node.exe")
	ac, err := ResolveAgent("codex", []string{"PATH=" + dir})
	if err != nil {
		t.Fatal(err)
	}
	args := []string{"-p", `& calc`, `| whoami`, `%PATH%`, `!X!`, `"quoted"`, `^`, "a b"}
	argv := ac.Argv(args...)
	c := helperCmdAt(argv[0], "args", argv[1:]...)
	var out bytes.Buffer
	c.Stdout = &out
	p := startInJob(t, c, Contained)
	if err := p.WaitExit(); err != nil {
		t.Fatal(err)
	}
	reap(t, c)
	var got []string
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatalf("decode %q: %v", out.String(), err)
	}
	want := append([]string{script}, args...)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("child got %q, want %q", got, want)
	}
}
