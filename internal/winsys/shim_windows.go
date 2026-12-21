package winsys

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"
)

// maxShimBytes bounds how much of a .cmd shim is read: npm's shims are well under 1 KiB.
const maxShimBytes = 16 << 10

// ErrUnsupportedShim is returned for a .cmd file that is not an npm cmd-shim fazai can run
// without cmd.exe.
var ErrUnsupportedShim = errors.New("unsupported command shim")

// AgentCommand is an agent CLI resolved to a native program. Path is an absolute .exe; Args are
// fixed leading arguments (the Node script of an npm shim) that go before the caller's own.
// Running it never involves cmd.exe, so arguments are passed with ordinary argv quoting and are
// never read as shell syntax.
type AgentCommand struct {
	Path string
	Args []string
}

// Argv returns the full argument vector for args, starting with Path.
func (a AgentCommand) Argv(args ...string) []string {
	out := make([]string, 0, 1+len(a.Args)+len(args))
	out = append(out, a.Path)
	out = append(out, a.Args...)
	return append(out, args...)
}

// ResolveAgent finds an agent CLI. name is an absolute path or a bare program name looked up in
// the PATH of env (the environment the agent will run with, not the daemon's); the current
// directory and relative PATH entries are never searched. In each PATH directory name.exe is
// tried before name.cmd. An .exe runs as is. A .cmd must be an npm cmd-shim: it is read, never
// run, and turned into node.exe plus the script it names, or the .exe it wraps.
func ResolveAgent(name string, env []string) (AgentCommand, error) {
	if name == "" {
		return AgentCommand{}, errors.New("resolve agent: no executable")
	}
	var path string
	if strings.ContainsAny(name, `/\:`) {
		if !filepath.IsAbs(name) {
			return AgentCommand{}, fmt.Errorf("resolve agent %s: path is not absolute", name)
		}
		p, err := agentCandidate(filepath.Clean(name))
		if err != nil {
			return AgentCommand{}, fmt.Errorf("resolve agent %s: %w", name, err)
		}
		path = p
	} else {
		p, err := lookAgentPath(name, envValue(env, "PATH"))
		if err != nil {
			return AgentCommand{}, fmt.Errorf("resolve agent %s: %w", name, err)
		}
		path = p
	}
	if strings.EqualFold(filepath.Ext(path), ".exe") {
		return AgentCommand{Path: path}, nil
	}
	cmd, err := resolveShim(path, env)
	if err != nil {
		return AgentCommand{}, fmt.Errorf("resolve agent %s: %w", name, err)
	}
	return cmd, nil
}

// agentCandidate accepts an explicit .exe or .cmd that is a regular file.
func agentCandidate(path string) (string, error) {
	ext := strings.ToLower(filepath.Ext(path))
	if ext != ".exe" && ext != ".cmd" {
		return "", fmt.Errorf("%s is not an .exe or .cmd file", filepath.Base(path))
	}
	if err := regularFile(path); err != nil {
		return "", err
	}
	return path, nil
}

// lookAgentPath searches the absolute entries of pathVar for name.exe, then name.cmd. A name that
// already ends in .exe or .cmd is looked up as is.
func lookAgentPath(name, pathVar string) (string, error) {
	exts := []string{".exe", ".cmd"}
	if e := strings.ToLower(filepath.Ext(name)); e == ".exe" || e == ".cmd" {
		exts = []string{""}
	}
	for _, dir := range filepath.SplitList(pathVar) {
		dir = strings.Trim(dir, `"`)
		if dir == "" || !filepath.IsAbs(dir) {
			continue
		}
		for _, ext := range exts {
			p := filepath.Join(dir, name+ext)
			if regularFile(p) == nil {
				return p, nil
			}
		}
	}
	return "", fmt.Errorf("%s not found in PATH: %w", name, os.ErrNotExist)
}

// envValue returns the last value of key in env, matched case-insensitively as Windows does;
// os/exec keeps the last of duplicate keys too.
func envValue(env []string, key string) string {
	v := ""
	for _, kv := range env {
		k, val, ok := strings.Cut(kv, "=")
		// Windows keeps per-drive variables like "=C:=C:\" whose name starts with '='.
		if ok && k != "" && strings.EqualFold(k, key) {
			v = val
		}
	}
	return v
}

func regularFile(path string) error {
	st, err := os.Stat(path)
	if err != nil {
		return err
	}
	if !st.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", path)
	}
	return nil
}

// resolveShim reads an npm cmd-shim and returns the program it would run.
func resolveShim(path string, env []string) (AgentCommand, error) {
	f, err := os.Open(path)
	if err != nil {
		return AgentCommand{}, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxShimBytes+1))
	if err != nil {
		return AgentCommand{}, fmt.Errorf("read %s: %w", path, err)
	}
	if len(b) > maxShimBytes {
		return AgentCommand{}, fmt.Errorf("%s: %w: larger than %d bytes", path, ErrUnsupportedShim, maxShimBytes)
	}
	target, useNode, err := parseShim(string(b))
	if err != nil {
		return AgentCommand{}, fmt.Errorf("%s: %w", path, err)
	}
	dir := filepath.Dir(path)
	script := filepath.Join(dir, target)
	if err := regularFile(script); err != nil {
		return AgentCommand{}, fmt.Errorf("%s: shim target: %w", path, err)
	}
	if !useNode {
		return AgentCommand{Path: script}, nil
	}
	// The shim prefers a node.exe next to itself, then node on PATH; .exe only, never node.cmd.
	node := filepath.Join(dir, "node.exe")
	if regularFile(node) != nil {
		node, err = lookAgentPath("node.exe", envValue(env, "PATH"))
		if err != nil {
			return AgentCommand{}, fmt.Errorf("%s needs Node.js: %w", path, err)
		}
	}
	return AgentCommand{Path: node, Args: []string{script}}, nil
}

// Command lines of the npm cmd-shim layouts fazai understands. Each must be the whole line: a
// shim that adds interpreter flags or anything else is unsupported rather than half-emulated.
var (
	// Current layout: `... & "%_prog%"  "%dp0%\<script>" %*`, with _prog set to node.
	shimProgLine = regexp.MustCompile(`(?i)(?:^|&)\s*"%_prog%"\s+"%dp0%\\([^"]+)"\s+%\*\s*$`)
	// Older layout: `"%~dp0\node.exe"  "%~dp0\<script>" %*`, and `node  "%~dp0\<script>" %*`.
	shimNodeExeLine  = regexp.MustCompile(`(?i)^\s*@?"%~dp0\\node\.exe"\s+"%~dp0\\([^"]+)"\s+%\*\s*$`)
	shimNodePathLine = regexp.MustCompile(`(?i)^\s*@?node\s+"%~dp0\\([^"]+)"\s+%\*\s*$`)
	// Direct layout for native targets: `"%dp0%\<program>.exe"   %*` (or %~dp0).
	shimDirectLine = regexp.MustCompile(`(?i)^\s*@?"(?:%dp0%|%~dp0)\\([^"]+\.exe)"\s+%\*\s*$`)
	// The current layout's _prog must be the bundled node.exe or node on PATH, not sh or pwsh.
	shimProgNode = regexp.MustCompile(`(?im)^\s*SET\s+"_prog=%dp0%\\node\.exe"\s*$`)
	shimProgAny  = regexp.MustCompile(`(?im)^\s*SET\s+"_prog=([^"]*)"\s*$`)
)

// parseShim returns the target of an npm cmd-shim, relative to the shim's directory, and whether
// it is a Node script. Every line that passes the caller's arguments (%*) must match one known
// layout and name the same target; anything else is unsupported: fazai does not emulate cmd.exe.
func parseShim(text string) (target string, node bool, err error) {
	found := false
	for _, line := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		if !strings.Contains(line, "%*") {
			continue
		}
		var t string
		var n bool
		if m := shimProgLine.FindStringSubmatch(line); m != nil {
			if err := progIsNode(text); err != nil {
				return "", false, err
			}
			t, n = m[1], true
		} else if m := shimNodeExeLine.FindStringSubmatch(line); m != nil {
			t, n = m[1], true
		} else if m := shimNodePathLine.FindStringSubmatch(line); m != nil {
			t, n = m[1], true
		} else if m := shimDirectLine.FindStringSubmatch(line); m != nil {
			t, n = m[1], false
		} else {
			return "", false, fmt.Errorf("%w: unrecognized command line", ErrUnsupportedShim)
		}
		if found && (!strings.EqualFold(t, target) || n != node) {
			return "", false, fmt.Errorf("%w: command lines disagree", ErrUnsupportedShim)
		}
		target, node, found = t, n, true
	}
	if !found {
		return "", false, fmt.Errorf("%w: no command line", ErrUnsupportedShim)
	}
	if err := safeRelative(target); err != nil {
		return "", false, err
	}
	return target, node, nil
}

// progIsNode checks every assignment of _prog: the bundled node.exe or plain "node".
func progIsNode(text string) error {
	sets := shimProgAny.FindAllStringSubmatch(text, -1)
	if len(sets) == 0 || !shimProgNode.MatchString(text) {
		return fmt.Errorf("%w: interpreter is not node", ErrUnsupportedShim)
	}
	for _, s := range sets {
		if v := strings.ToLower(s[1]); v != `%dp0%\node.exe` && v != "node" {
			return fmt.Errorf("%w: interpreter is not node", ErrUnsupportedShim)
		}
	}
	return nil
}

// safeRelative refuses targets fazai would have to expand like cmd.exe, rooted or drive paths,
// alternate data streams (any ':'), control characters and wildcards. ".." is allowed:
// node_modules\.bin shims point at "..\pkg\bin\cli.js", and the result must still be a regular
// file.
func safeRelative(rel string) error {
	if rel == "" || filepath.IsAbs(rel) || filepath.VolumeName(rel) != "" ||
		strings.HasPrefix(rel, `\`) || strings.HasPrefix(rel, "/") || strings.Contains(rel, ":") {
		return fmt.Errorf("%w: target %q is not relative to the shim", ErrUnsupportedShim, rel)
	}
	for _, r := range rel {
		if unicode.IsControl(r) {
			return fmt.Errorf("%w: target %q has a control character", ErrUnsupportedShim, rel)
		}
	}
	if strings.ContainsAny(rel, "%!^&|<>\"*?") {
		return fmt.Errorf("%w: target %q needs cmd.exe expansion", ErrUnsupportedShim, rel)
	}
	return nil
}
