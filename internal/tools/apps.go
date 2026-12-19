package tools

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"unicode"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/mcp"
)

const maxURLLen = 2048

// appIDRe is the desktop-file ID alphabet (e.g. "firefox", "org.gnome.Nautilus"): it must start
// with an alphanumeric so an ID can never be read as an option, and has no path separator or
// shell metacharacter. The ID is passed as one argv element anyway; this keeps it meaningful.
var appIDRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]{0,127}$`)

// parseAppID normalizes a desktop-file ID: surrounding space and a ".desktop" suffix are dropped.
func parseAppID(s string) (string, error) {
	id := strings.TrimSuffix(strings.TrimSpace(s), ".desktop")
	if !appIDRe.MatchString(id) {
		return "", fmt.Errorf("tools: launch_app: %q is not a desktop entry ID (letters, digits, \".\", \"_\", \"+\" and \"-\", e.g. \"firefox\" or \"org.gnome.Nautilus\")", s)
	}
	return id, nil
}

func launchAppDef() *toolDef {
	return &toolDef{
		name: "launch_app",
		desc: "Launch an installed application by its desktop entry ID (the .desktop file name without the suffix, e.g. \"firefox\", \"org.gnome.Nautilus\", \"kitty\"). " +
			"It starts the app; use windows afterwards to find its window. Fails if no such entry is installed.",
		args: append([]argSpec{
			{name: "app", typ: "string", required: true, desc: "Desktop entry ID, e.g. \"firefox\" or \"org.gnome.Nautilus.desktop\""},
		}, metaArgs()...),
		mutates: true,
		prepare: func(r *Registry, _ context.Context, args map[string]any) (Prepared, error) {
			id, err := parseAppID(argStr(args, "app"))
			if err != nil {
				return Prepared{}, err
			}
			label := argStr(args, "label")
			if label == "" {
				label = id
			}
			gen := r.generation()
			step := core.Step{Tool: "launch_app", Title: fmt.Sprintf("Launching “%s”", label),
				Detail: stepDetail("launch desktop entry "+id, args)}
			return Prepared{Step: step, Run: func(ctx context.Context) (mcp.CallResult, error) {
				if err := ctx.Err(); err != nil {
					return mcp.CallResult{}, err
				}
				if err := r.verifyTarget(ctx, ground{gen: gen}); err != nil {
					return mcp.CallResult{}, err
				}
				err := r.runHelper(ctx, helper{tool: "launch_app", argv: []string{"gtk-launch", id},
					timeout: helperTimeout, hint: "; check that a desktop entry named " + id + " is installed"})
				if err != nil {
					return mcp.CallResult{}, err
				}
				return textResult(fmt.Sprintf("Launched %s.", id)), nil
			}}, nil
		},
	}
}

// validateURL accepts only plain http and https URLs: no other scheme (file:, javascript:,
// custom handlers that run programs), no embedded credentials, no whitespace or control
// characters, and a bounded length.
func validateURL(raw string) (string, *url.URL, error) {
	s := strings.TrimSpace(raw)
	switch {
	case s == "":
		return "", nil, errors.New("tools: open_url: \"url\" must not be empty")
	case len(s) > maxURLLen:
		return "", nil, fmt.Errorf("tools: open_url: URL is longer than %d bytes", maxURLLen)
	}
	for _, c := range s {
		if unicode.IsSpace(c) || unicode.IsControl(c) {
			return "", nil, errors.New("tools: open_url: URL must not contain spaces or control characters")
		}
	}
	u, err := url.Parse(s)
	if err != nil {
		return "", nil, fmt.Errorf("tools: open_url: invalid URL: %w", err)
	}
	if sc := strings.ToLower(u.Scheme); sc != "http" && sc != "https" {
		return "", nil, errors.New("tools: open_url: only http and https URLs can be opened")
	}
	if u.Hostname() == "" {
		return "", nil, errors.New("tools: open_url: URL has no host")
	}
	if u.User != nil {
		return "", nil, errors.New("tools: open_url: URLs with embedded credentials are not allowed")
	}
	return s, u, nil
}

func openURLDef() *toolDef {
	return &toolDef{
		name: "open_url",
		desc: "Open an http or https URL in the user's default browser. Other schemes are refused.",
		args: append([]argSpec{
			{name: "url", typ: "string", required: true, desc: "The http:// or https:// URL to open"},
		}, metaArgs()...),
		mutates: true,
		prepare: func(r *Registry, _ context.Context, args map[string]any) (Prepared, error) {
			s, u, err := validateURL(argStr(args, "url"))
			if err != nil {
				return Prepared{}, err
			}
			gen := r.generation()
			step := core.Step{Tool: "open_url", Title: fmt.Sprintf("Opening %s", u.Hostname()),
				Detail: stepDetail("open "+s, args)}
			return Prepared{Step: step, Run: func(ctx context.Context) (mcp.CallResult, error) {
				if err := ctx.Err(); err != nil {
					return mcp.CallResult{}, err
				}
				if err := r.verifyTarget(ctx, ground{gen: gen}); err != nil {
					return mcp.CallResult{}, err
				}
				// s starts with "http", so xdg-open cannot read it as an option.
				err := r.runHelper(ctx, helper{tool: "open_url", argv: []string{"xdg-open", s},
					timeout: helperTimeout, hint: "; check that a default browser is configured"})
				if err != nil {
					return mcp.CallResult{}, err
				}
				return textResult(fmt.Sprintf("Opened %s in the default browser.", s)), nil
			}}, nil
		},
	}
}
