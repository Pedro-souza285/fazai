package tools

import (
	"context"
	"fmt"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/mcp"
)

func launchAppDef() *toolDef {
	return &toolDef{
		name: "launch_app",
		desc: "Launch an installed application by program name (e.g. \"notepad\", \"msedge\", \"code\"; found through App Paths, the Windows folder or PATH) " +
			"or by Store app ID (e.g. \"Microsoft.WindowsCalculator_8wekyb3d8bbwe!App\"). No paths, arguments or other file types. " +
			"It starts the app; use windows afterwards to find its window. Fails if Windows cannot find it.",
		args: append([]argSpec{
			{name: "app", typ: "string", required: true, desc: "Program name or Store app ID, e.g. \"notepad\" or \"Microsoft.WindowsCalculator_8wekyb3d8bbwe!App\""},
		}, metaArgs()...),
		mutates: true,
		prepare: func(r *Registry, _ context.Context, args map[string]any) (Prepared, error) {
			app, err := parseWinApp(argStr(args, "app"))
			if err != nil {
				return Prepared{}, err
			}
			// A program is resolved now so the approval names the exact file that will run.
			target, actual := app.shellTarget(), "launch Store app "+app.name
			if !app.store {
				if target, err = resolveLaunchProgram(app.name, winOS); err != nil {
					return Prepared{}, err
				}
				actual = "launch program " + target
			}
			label := argStr(args, "label")
			if label == "" {
				label = app.name
			}
			gen := r.generation()
			step := core.Step{Tool: "launch_app", Title: fmt.Sprintf("Launching “%s”", label), Detail: stepDetail(actual, args)}
			return Prepared{Step: step, Run: func(ctx context.Context) (mcp.CallResult, error) {
				if err := ctx.Err(); err != nil {
					return mcp.CallResult{}, err
				}
				if err := r.verifyTarget(ctx, ground{gen: gen}); err != nil {
					return mcp.CallResult{}, err
				}
				if !app.store {
					// The name may resolve elsewhere by now (an App Paths entry or a PATH folder
					// changed since the approval): then nothing runs.
					now, err := resolveLaunchProgram(app.name, winOS)
					if err != nil {
						return mcp.CallResult{}, err
					}
					if now != target {
						return mcp.CallResult{}, fmt.Errorf("tools: launch_app: %s now resolves to %s, not the approved %s; nothing was started", app.name, now, target)
					}
					// The lookup reads the registry and the disk and may be slow: a takeover or
					// reset during it must still stop the launch.
					if err := r.verifyTarget(ctx, ground{gen: gen}); err != nil {
						return mcp.CallResult{}, err
					}
				}
				err := r.shellOpenTarget(ctx, "launch_app", target, app.name, "; check that "+app.name+" is installed")
				if err != nil {
					return mcp.CallResult{}, err
				}
				return textResult(fmt.Sprintf("Launched %s.", app.name)), nil
			}}, nil
		},
	}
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
			s, u, err := validateShellURL(argStr(args, "url"))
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
				// s is an http(s) URL in the shell-safe alphabet: the shell hands it to the
				// default browser's http/https association and to nothing else.
				err := r.shellOpenTarget(ctx, "open_url", s, "the page", "; check that a default browser is configured")
				if err != nil {
					return mcp.CallResult{}, err
				}
				return textResult(fmt.Sprintf("Opened %s in the default browser.", s)), nil
			}}, nil
		},
	}
}
